package server

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/omacom/omarchy-maclab/internal/api"
	"github.com/omacom/omarchy-maclab/internal/contract"
	"github.com/omacom/omarchy-maclab/internal/web"
)

var update = flag.Bool("update", false, "write api/openapi.yaml again from labd")

const (
	contractFile  = "../../api/openapi.yaml"
	writeItAgain  = "go test ./internal/server -run TestTheContract -update"
	refusalAnswer = "#/components/responses/Refusal"
)

// labdSays is what labd says of itself, which the contract is written from.
type labdSays struct {
	routes []route     // its route table
	web    []webRoute  // the routes marked for the web
	pages  []pageRoute // its page table
	today  []pageToday // what takes each page route's place
}

// areas are the contract's groups, in its order, and what each holds.
var areas = []struct {
	name  area
	holds string
}{
	{inFleet, "The Macs: what the lab keeps of each, its Lease and what is done to it."},
	{inJobs, "Jobs, their files and their reports."},
	{inReports, "The public results: the Published reports, the compatibility matrix and Aurora."},
	{inPerformance, "Performance values and Compares."},
	{inPeople, "People and their roles."},
	{inAccount, "A person's own account."},
	{inLending, "Lending a Mac, and the terms."},
	{inReleases, "Builds, package sets, Releases and their Promotion."},
	{inStatus, "The lab's status."},
	{inLive, "What is read from a Mac as it happens: the stream, its screen and its logs."},
}

// credentials are the contract's four words for a credential, and what
// each means. The rule of the Web pass binds every later route: see
// browserOnly.
var credentials = []struct {
	name  credential
	means string
}{
	{withNothing, "No credential: anyone may call."},
	{withLabToken, "A Lab token, and no Web pass."},
	{withWebPass, "A Web pass, which the lab's web makes for a signed-in person, and never a Lab token. What only a browser session reaches today is reached this way: making a Lab token, approving a request to lend, marking a person and the like."},
	{withEither, "A Lab token or a Web pass."},
}

// notPages are labd's routes outside /api/ that are no page: programs read
// them, and labd keeps them.
var notPages = []string{"GET /healthz", "GET /install", "GET /install/lab", "GET /join"}

func saysOf(s *Server) labdSays {
	// Two pages are registered by labd's own tests alone (pages_test.go): no
	// labd that ships serves them, so the contract does not list them.
	pages := slices.DeleteFunc(slices.Clone(pageRoutes), func(p pageRoute) bool {
		return strings.Contains(p.pattern, " /test-only/")
	})
	return labdSays{s.apiRoutes(), slices.Clone(webRoutes), pages, slices.Clone(pagesToday)}
}

func whatLabdSays(t *testing.T) labdSays {
	t.Helper()
	s, err := newWith("ada", "lab_adm_secret", t.Context(), Config{DataDir: t.TempDir()}, log.New(io.Discard, "", 0))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { waitServer(t, s) })
	return saysOf(s)
}

// kindsFrom are the kinds of viewer from one on, in the order of their rank.
func kindsFrom(from web.Kind) []string {
	var kinds []string
	for _, k := range web.Kinds[from:] {
		kinds = append(kinds, k.String())
	}
	return kinds
}

// viewersOf are the kinds of viewer a reach lets in, nil for a reach that
// is no person's.
func viewersOf(r reach) []string {
	switch r {
	case anyone:
		return kindsFrom(web.SignedOut)
	case scoped, macNamed, jobNamed:
		return kindsFrom(web.External)
	case team, teamBuilds:
		return kindsFrom(web.MTeam)
	case maintainers:
		return kindsFrom(web.Maintainer)
	}
	return nil
}

// accessWords are the page table's words for who may open a page, by which
// of the six kinds each lets in.
var accessWords = map[string]string{
	"111111": "Anyone", "011111": "SignedIn", "010000": "NoRoleOnly", "001000": "Volunteers",
	"000111": "MTeamUp", "000011": "Maintainers", "000001": "Admins",
}

func accessWord(who web.Access) string {
	var in strings.Builder
	for _, k := range web.Kinds {
		in.WriteString(map[bool]string{true: "1", false: "0"}[who.Allows(k)])
	}
	return accessWords[in.String()]
}

// inFile is a route as the contract's file has it: a path of OpenAPI has no
// "..." for the rest of a path.
func inFile(pattern string) string { return strings.ReplaceAll(pattern, "...}", "}") }

var pathValue = regexp.MustCompile(`\{([a-z]+)(\.\.\.)?\}`)

// written is the contract as labd gives it.
type written struct {
	doc     *contract.Node
	named   *contract.Node
	answers map[string]*contract.Node // by route: the shape of its JSON answer
}

func (l labdSays) write() (*written, error) {
	reaches := map[string]reach{}
	for _, rt := range l.routes {
		reaches[rt.pattern] = rt.reach
	}
	var shapes contract.Shapes
	w := &written{answers: map[string]*contract.Node{}}
	paths, areaOf, withOf := contract.Map(), map[string]area{}, map[string]credential{}
	tags := contract.List()
	for _, a := range areas {
		tags.Add(contract.Map("name", string(a.name), "description", a.holds))
		first := true
		for _, m := range l.web {
			if m.area != a.name {
				continue
			}
			r, served := reaches[m.route]
			if !served {
				return nil, fmt.Errorf("%s is marked for the web, and labd does not serve it", m.route)
			}
			if _, twice := withOf[m.route]; twice {
				return nil, fmt.Errorf("%s is marked for the web twice", m.route)
			}
			op, with, err := l.operation(m, r, &shapes, w)
			if err != nil {
				return nil, fmt.Errorf("%s: %w", m.route, err)
			}
			withOf[m.route] = with
			method, path, _ := strings.Cut(inFile(m.route), " ")
			if of, ok := areaOf[path]; ok && of != a.name {
				return nil, fmt.Errorf("%s is in %s and in %s: one path is in one area", path, of, a.name)
			}
			if paths.Get(path) == nil {
				paths.Set(path, contract.Map())
				if first {
					paths.Above(path, string(a.name))
					first = false
				}
			}
			areaOf[path] = a.name
			paths.Get(path).Set(strings.ToLower(method), op)
		}
	}
	for _, m := range l.web {
		if _, ok := withOf[m.route]; !ok {
			return nil, fmt.Errorf("%s is in %q, which is no area of the contract", m.route, m.area)
		}
	}
	pages, err := l.pagesList(reaches, withOf)
	if err != nil {
		return nil, err
	}
	means := contract.Map()
	for _, c := range credentials {
		means.Set(string(c.name), c.means)
	}
	w.named = shapes.Named()
	w.doc = contract.Map(
		"openapi", "3.1.0",
		"info", contract.Map(
			"title", "labd, as the lab's web calls it",
			"version", "1",
			"description", "Every route of labd that the lab's web calls, with what it takes and what it answers. It is written from labd and held to it by a test: change labd, then write this file again with `"+writeItAgain+"`. Each route says which kinds of viewer may call it (x-lab-viewers), with which credential (x-lab-credential), and whether the web's read relay passes it on for a browser (x-lab-relay). x-lab-pages is every page route labd serves today, each with what takes its place.",
		),
		"x-lab-viewers", contract.Flow(kindsFrom(web.SignedOut)...),
		"x-lab-credentials", means,
		"tags", tags,
		"paths", paths,
		"components", contract.Map(
			"responses", contract.Map("Refusal", contract.Map(
				"description", "A refusal: one sentence that says why, as text.",
				"content", contract.Map("text/plain", contract.Map("schema", contract.Map("type", "string"))),
			)),
			"schemas", w.named,
		),
		"x-lab-pages", pages,
	)
	return w, nil
}

// operation is what the contract says of one marked route, and the
// credential it is called with.
func (l labdSays) operation(m webRoute, r reach, shapes *contract.Shapes, w *written) (*contract.Node, credential, error) {
	method, _, _ := strings.Cut(m.route, " ")
	viewers := viewersOf(r)
	if viewers == nil {
		return nil, "", fmt.Errorf("its reach is for no viewer of the web")
	}
	if m.refuses != "" {
		at := slices.Index(viewers, m.refuses)
		if at < 0 {
			return nil, "", fmt.Errorf("it refuses %q, which its reach does not let in", m.refuses)
		}
		viewers = slices.Delete(slices.Clone(viewers), at, at+1)
	}
	with := m.with
	switch {
	case with == "" && r == anyone:
		with = withNothing
	case with == "":
		with = withEither
	case (with == withNothing) != (r == anyone):
		return nil, "", fmt.Errorf("it is called with %q, which is not what its reach asks", with)
	case !slices.Contains([]credential{withNothing, withLabToken, withWebPass, withEither}, with):
		return nil, "", fmt.Errorf("%q is no credential of the contract", with)
	}
	op := contract.Map("tags", contract.Flow(string(m.area)), "summary", m.says,
		"x-lab-viewers", contract.Flow(viewers...), "x-lab-credential", string(with))
	if m.relay {
		if method != "GET" {
			return nil, "", fmt.Errorf("the web's read relay passes on a GET only")
		}
		op.Set("x-lab-relay", true)
	}
	parameters := contract.List()
	for _, v := range pathValue.FindAllStringSubmatch(m.route, -1) {
		p := contract.Map("name", v[1], "in", "path", "required", true, "schema", contract.Map("type", "string"))
		if v[2] != "" {
			p.Set("description", "The rest of the path, its slashes with it.")
		}
		parameters.Add(p)
	}
	for _, q := range m.query {
		parameters.Add(contract.Map("name", q, "in", "query", "schema", contract.Map("type", "string")))
	}
	if len(parameters.Items()) > 0 {
		op.Set("parameters", parameters)
	}
	if m.takes != nil {
		shape, err := shapes.Of(m.takes)
		if err != nil {
			return nil, "", err
		}
		op.Set("requestBody", contract.Map("required", true, "content", contract.Map("application/json", contract.Map("schema", shape))))
	}
	answer := contract.Map()
	switch gives := m.gives.(type) {
	case nil:
		return nil, "", fmt.Errorf("it says nothing of its answer")
	case media:
		switch {
		case gives == anyJSON:
			answer.Set("schema", contract.Map())
		case strings.HasPrefix(string(gives), "text/"):
			answer.Set("schema", contract.Map("type", "string"))
		}
		answer = contract.Map(string(gives), answer)
	default:
		shape, err := shapes.Of(gives)
		if err != nil {
			return nil, "", err
		}
		w.answers[m.route] = shape
		answer = contract.Map("application/json", contract.Map("schema", shape))
	}
	op.Set("responses", contract.Map(
		"200", contract.Map("description", "The answer.", "content", answer),
		"default", contract.Map("$ref", refusalAnswer),
	))
	return op, with, nil
}

// pagesList is the contract's list of today's page routes: every page
// route of labd, with who may reach it today and what takes its place.
func (l labdSays) pagesList(reaches map[string]reach, withOf map[string]credential) (*contract.Node, error) {
	access := map[string]string{}
	for _, p := range l.pages {
		access[p.pattern] = accessWord(p.who)
		if access[p.pattern] == "" {
			return nil, fmt.Errorf("the page route %s is for a set of viewers the page table has no word for", p.pattern)
		}
	}
	listed := map[string]bool{}
	list := contract.List()
	for _, p := range l.today {
		who, served := access[p.route]
		if r, ok := reaches[p.route]; !served && ok && r == anyone {
			who, served = "Anyone", true
		}
		switch {
		case !served:
			return nil, fmt.Errorf("the list of today's page routes has %s, which labd does not serve as a page", p.route)
		case listed[p.route]:
			return nil, fmt.Errorf("the list of today's page routes has %s twice", p.route)
		case len(p.calls) == 0 && len(p.tickets) == 0 && p.note == "":
			return nil, fmt.Errorf("the list of today's page routes says nothing of what takes the place of %s", p.route)
		}
		listed[p.route] = true
		row := contract.Map("route", p.route, "access", who)
		for _, call := range p.calls {
			with, marked := withOf[call]
			switch {
			case !marked:
				return nil, fmt.Errorf("%s is to take the place of %s, and is not marked for the web", call, p.route)
			case p.browserOnly && with != withWebPass:
				return nil, fmt.Errorf("only a browser session reaches %s today, so what takes its place is called with a Web pass and never a Lab token: %s is called with %q", p.route, call, with)
			}
		}
		if len(p.calls) > 0 {
			row.Set("json", p.calls)
		}
		if len(p.tickets) > 0 {
			row.Set("tickets", contract.Flow(p.tickets...))
		}
		if p.browserOnly {
			row.Set("credential", string(withWebPass))
		}
		if p.note != "" {
			row.Set("note", p.note)
		}
		list.Add(row.Set("page", p.page))
	}
	for _, p := range l.pages {
		if !listed[p.pattern] {
			return nil, fmt.Errorf("labd serves the page route %s, and the list of today's page routes (pagesToday) does not have it", p.pattern)
		}
	}
	for _, rt := range l.routes {
		_, path, _ := strings.Cut(rt.pattern, " ")
		if !strings.HasPrefix(path, "/api/") && !listed[rt.pattern] && !slices.Contains(notPages, rt.pattern) {
			return nil, fmt.Errorf("labd serves %s outside /api/, and the list of today's page routes (pagesToday) does not have it", rt.pattern)
		}
	}
	return list, nil
}

// parts are what the contract's file is read back for: its routes, the
// shapes it tells by name and the page routes it lists. The file is kept
// to the one way contract.Node writes it, so it is read line by line.
type parts struct {
	routes []string
	shapes map[string]string
	pages  []string
}

func partsOf(text string) parts {
	p := parts{shapes: map[string]string{}}
	var section, under, path, shape string
	for _, line := range strings.SplitAfter(text, "\n") {
		said := strings.TrimSpace(line)
		indent := len(line) - len(strings.TrimLeft(line, " "))
		key := strings.TrimSuffix(said, ":")
		switch {
		case said == "" || strings.HasPrefix(said, "#"):
		case indent == 0:
			section, _, _ = strings.Cut(said, ":")
			under, shape = "", ""
		case section == "paths" && indent == 2:
			path = key
		case section == "paths" && indent == 4:
			p.routes = append(p.routes, strings.ToUpper(key)+" "+path)
		case section == "components" && indent == 2:
			under = key
		case section == "components" && under == "schemas" && indent == 4:
			shape = key
		case section == "components" && under == "schemas":
			p.shapes[shape] += line
		case section == "x-lab-pages" && strings.HasPrefix(line, "  - route: "):
			if route, err := strconv.Unquote(strings.TrimPrefix(said, "- route: ")); err == nil {
				p.pages = append(p.pages, route)
			}
		}
	}
	return p
}

// disagreements are the ways the contract's file and labd differ, none
// when the file is what labd gives.
func disagreements(file string, l labdSays) []string {
	var out []string
	has := partsOf(file)
	served := map[string]bool{}
	for _, rt := range l.routes {
		served[inFile(rt.pattern)] = true
	}
	for _, r := range has.routes {
		if !served[r] {
			out = append(out, fmt.Sprintf("api/openapi.yaml has %s, which labd does not serve", r))
		}
	}
	for _, p := range l.pages {
		served[p.pattern] = true
	}
	for _, p := range has.pages {
		if !served[p] {
			out = append(out, fmt.Sprintf("api/openapi.yaml lists the page route %s, which labd does not serve", p))
		}
	}
	w, err := l.write()
	if err != nil {
		return append(out, err.Error())
	}
	text := w.doc.YAML()
	gives := partsOf(text)
	for _, r := range gives.routes {
		if !slices.Contains(has.routes, r) {
			out = append(out, fmt.Sprintf("labd marks %s for the web, and api/openapi.yaml does not have it", r))
		}
	}
	names := make([]string, 0, len(gives.shapes))
	for name := range gives.shapes {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		if in, ok := has.shapes[name]; ok && in != gives.shapes[name] {
			out = append(out, fmt.Sprintf("api/openapi.yaml tells %s in another shape than labd's type has", name))
		}
	}
	for _, p := range gives.pages {
		if !slices.Contains(has.pages, p) {
			out = append(out, fmt.Sprintf("labd serves the page route %s, and api/openapi.yaml's list of today's page routes does not have it", p))
		}
	}
	if len(out) == 0 && file != text {
		in, from := strings.Split(file, "\n"), strings.Split(text, "\n")
		at := 0
		for at < len(in) && at < len(from) && in[at] == from[at] {
			at++
		}
		line := func(lines []string) string {
			if at < len(lines) {
				return strconv.Quote(lines[at])
			}
			return "the end"
		}
		out = append(out, fmt.Sprintf("api/openapi.yaml is not what labd gives: line %d is %s, and labd gives %s", at+1, line(in), line(from)))
	}
	return out
}

// The contract is one file, written from labd: the routes marked for the
// web, the shapes of labd's Go types and the page routes of today. It
// fails when the file and labd say different things, and -update writes
// the file again.
func TestTheContractIsWhatLabdGives(t *testing.T) {
	l := whatLabdSays(t)
	if *update {
		w, err := l.write()
		if err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Dir(contractFile), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(contractFile, []byte(w.doc.YAML()), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	file, err := os.ReadFile(contractFile)
	if err != nil {
		t.Fatalf("%v: write it with %s", err, writeItAgain)
	}
	for _, d := range disagreements(string(file), l) {
		t.Error(d)
	}
	if t.Failed() {
		t.Logf("when labd is right, write the file again: %s", writeItAgain)
	}
}

// Each way labd and the contract's file may part is told: a route of the
// file that labd lost, a shape that changed, a route marked for the web or
// a page route that the file does not have.
func TestTheContractTellsEachWayItPartsFromLabd(t *testing.T) {
	file, err := os.ReadFile(contractFile)
	if err != nil {
		t.Fatal(err)
	}
	l := whatLabdSays(t)
	if d := disagreements(string(file), l); len(d) > 0 {
		t.Fatalf("the file and labd already differ: %s", d)
	}
	type screenFile struct {
		Name   string `json:"name"`
		Pixels int    `json:"pixels"`
	}
	for _, c := range []struct {
		when   string
		change func(l *labdSays, file *string)
		told   string
	}{
		{"labd no longer serves a route of the contract", func(l *labdSays, _ *string) {
			l.routes = slices.DeleteFunc(l.routes, func(rt route) bool { return rt.pattern == "GET /api/jobs/{id}/files/{name...}" })
		}, "api/openapi.yaml has GET /api/jobs/{id}/files/{name}, which labd does not serve"},
		{"an answer's Go type changes", func(l *labdSays, _ *string) {
			at := slices.IndexFunc(l.web, func(m webRoute) bool { return m.route == "GET /api/devices/{name}/screens" })
			l.web[at].gives = []screenFile{}
		}, "api/openapi.yaml tells ScreenFile in another shape than labd's type has"},
		{"a route is marked for the web", func(l *labdSays, _ *string) {
			l.web = append(l.web, webRoute{route: "GET /api/retired", area: inFleet, says: "The Retired Macs.", gives: anyJSON})
		}, "labd marks GET /api/retired for the web, and api/openapi.yaml does not have it"},
		{"a mark names a route labd does not serve", func(l *labdSays, _ *string) {
			l.web = append(l.web, webRoute{route: "GET /api/nothing", area: inFleet, says: "Nothing.", gives: anyJSON})
		}, "GET /api/nothing is marked for the web, and labd does not serve it"},
		{"labd serves a new page route", func(l *labdSays, _ *string) {
			l.pages = append(l.pages, pageRoute{pattern: "GET /new-page", who: l.pages[0].who})
		}, "labd serves the page route GET /new-page, and the list of today's page routes (pagesToday) does not have it"},
		{"labd serves a new page outside its page table", func(l *labdSays, _ *string) {
			l.routes = append(l.routes, route{pattern: "GET /new-page", reach: anyone})
		}, "labd serves GET /new-page outside /api/, and the list of today's page routes (pagesToday) does not have it"},
		{"the file loses a page route", func(_ *labdSays, file *string) {
			*file = strings.Replace(*file, "  - route: \"GET /macs\"\n", "  - route: \"GET /gone\"\n", 1)
		}, "labd serves the page route GET /macs, and api/openapi.yaml's list of today's page routes does not have it"},
		{"the list keeps a page route labd no longer serves", func(l *labdSays, _ *string) {
			l.pages = slices.DeleteFunc(l.pages, func(p pageRoute) bool { return p.pattern == "GET /macs" })
		}, "api/openapi.yaml lists the page route GET /macs, which labd does not serve"},
		{"what takes a browser-only page's place takes a Lab token", func(l *labdSays, _ *string) {
			at := slices.IndexFunc(l.today, func(p pageToday) bool { return p.route == "POST /me/tokens" })
			l.today[at] = browserOnly("POST /me/tokens", 137, "POST /api/jobs")
		}, `only a browser session reaches POST /me/tokens today, so what takes its place is called with a Web pass and never a Lab token: POST /api/jobs is called with "either"`},
		{"a relayed route is no GET", func(l *labdSays, _ *string) {
			at := slices.IndexFunc(l.web, func(m webRoute) bool { return m.route == "POST /api/jobs" })
			l.web[at].relay = true
		}, "POST /api/jobs: the web's read relay passes on a GET only"},
		{"anything else of the file changes", func(_ *labdSays, file *string) {
			*file = strings.Replace(*file, "x-lab-relay: true", "x-lab-relay: false", 1)
		}, "api/openapi.yaml is not what labd gives: line "},
	} {
		changed, text := saysOfCopy(l), string(file)
		c.change(&changed, &text)
		if d := disagreements(text, changed); !slices.ContainsFunc(d, func(s string) bool { return strings.Contains(s, c.told) }) {
			t.Errorf("when %s, the test says %q, not %q", c.when, d, c.told)
		}
	}
}

func saysOfCopy(l labdSays) labdSays {
	return labdSays{slices.Clone(l.routes), slices.Clone(l.web), slices.Clone(l.pages), slices.Clone(l.today)}
}

// What labd answers on its listener has the shape the contract tells: the
// mark of a route names the type its handler writes, and says truly
// whether the answer may be null.
func TestTheContractsShapesAreWhatLabdAnswers(t *testing.T) {
	l := pagesLab(t, nil)
	l.addMac("m1", 0)
	l.pjJob("j1", "m1", 0, "ada", time.Now().Add(-time.Hour), nil)
	w, err := saysOf(l.s).write()
	if err != nil {
		t.Fatal(err)
	}
	var answered []string
	for _, m := range webRoutes {
		method, path, _ := strings.Cut(m.route, " ")
		shape := w.answers[m.route]
		if method != "GET" || shape == nil {
			continue
		}
		path = strings.NewReplacer("{name}", "m1", "{id}", "j1").Replace(path)
		got := l.asProgram("lab/0.2.0", "lab_adm_secret", method, path)
		if got.Code != 200 {
			if !strings.Contains(m.route, "{") {
				t.Errorf("%s answers %d: %s", m.route, got.Code, got.Body)
			}
			continue
		}
		var v any
		if err := json.Unmarshal(got.Body.Bytes(), &v); err != nil {
			t.Errorf("%s answers %s: %v", m.route, got.Body, err)
			continue
		}
		if err := contract.Conforms(shape, w.named, v); err != nil {
			t.Errorf("%s answers %s, which is not the shape the contract tells: %v", m.route, got.Body, err)
		}
		answered = append(answered, m.route)
	}
	for _, route := range []string{"GET /api/devices", "GET /api/devices/{name}", "GET /api/devices/{name}/leases", "GET /api/devices/{name}/execs", "GET /api/devices/{name}/screens",
		"GET /api/jobs", "GET /api/jobs/{id}", "GET /api/builds", "GET /api/sets", "GET /api/installed"} {
		if !slices.Contains(answered, route) {
			t.Errorf("%s did not answer, so its shape went unchecked", route)
		}
	}
}

// The three answers that were given a name for the contract are written
// as they were before they had one.
func TestTheContractsNamedAnswersAreWrittenAsBefore(t *testing.T) {
	view := DeviceView{Tier: 2, Alive: true}
	view.Name = "m1"
	events := []api.KernelEvent{{Kind: "oops", Source: "kmsg", Line: "Oops: 0"}}
	for _, c := range []struct{ now, before any }{
		{compareHandsDone{Hands: "done", Job: "j1"}, map[string]string{"job": "j1", "hands": "done"}},
		{publishedReport{"https://lab.example/reports/1"}, map[string]string{"report_url": "https://lab.example/reports/1"}},
		{deviceWithEvents{view, events}, struct {
			DeviceView
			Events []api.KernelEvent `json:"recent_events"`
		}{view, events}},
		{deviceWithEvents{}, struct {
			DeviceView
			Events []api.KernelEvent `json:"recent_events"`
		}{}},
	} {
		now, err := json.Marshal(c.now)
		if err != nil {
			t.Fatal(err)
		}
		before, err := json.Marshal(c.before)
		if err != nil {
			t.Fatal(err)
		}
		if string(now) != string(before) {
			t.Errorf("%T is written as %s; it was %s", c.now, now, before)
		}
	}
}
