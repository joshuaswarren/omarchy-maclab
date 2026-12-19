package server

import (
	"context"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/omacom/omarchy-maclab/internal/api"
)

// Every route says what it asks of a Mac, and the ones that ask something
// ask may: no handler or page decides for itself who may act on a Mac.

// allPatterns is the pattern of every route labd serves, the API's and the
// pages'.
func allPatterns(s *Server) []string {
	var all []string
	for _, routes := range [][]route{s.routes(), s.exportRoutes(), s.macosRoutes(), s.compareRoutes(), s.perfRoutes(), s.perfPublishRoutes(), s.perfRunRoutes()} {
		for _, rt := range routes {
			all = append(all, rt.pattern)
		}
	}
	for _, p := range pageRoutes {
		all = append(all, p.pattern)
	}
	return all
}

// noActOnAMac is every route that is not registered with an act (macActs),
// under why it asks may nothing. A new route is added here, or to macActs
// with the act its handler asks may about.
var noActOnAMac = map[string]string{
	"it only reads what Scope shows the caller: sees and seesJob say which Macs and jobs": `
		GET /api/devices, GET /api/devices/{name}, GET /api/devices/{name}/leases, GET /api/devices/{name}/oob,
		GET /api/devices/{name}/audit, GET /api/devices/{name}/execs, GET /api/devices/{name}/macos, GET /api/devices/{name}/macos-runs,
		GET /api/devices/{name}/sign-in/{id}, GET /api/jobs, GET /api/jobs/{id}, GET /api/jobs/{id}/wait, GET /api/jobs/{id}/files/{name...},
		GET /api/recovery, GET /api/mesa, GET /api/retired, GET /api/gate/{kernel}, GET /api/installed, GET /api/installed/{release},
		GET /jobs, GET /compares, GET /compares/{id}`,
	"its reach is the whole decision: a Maintainer's to do on any Mac, with or without a Lease": `
		PATCH /api/devices/{name}, DELETE /api/devices/{name}, POST /api/devices/{name}/end-enrollment, POST /people/{id}/enrollments/{mac}/end,
		POST /api/devices/{name}/artifact-grants, POST /macs/{name}/handle, POST /api/macos/enroll-tokens,
		POST /api/jobs/{id}/exclude, DELETE /api/jobs/{id}/exclude,
		POST /api/compares/{id}/done, POST /api/compares/{id}/publish, POST /compares/{id}/publish`,
	"the Mac's own agent, its macOS runner, the Builder or a Mac that is joining asks, by its own secret": `
		POST /api/agent/enroll, POST /api/agent/checkin, POST /api/agent/report, GET /api/agent/enrollment, POST /api/agent/left,
		GET /api/agent/artifacts/{sha}, POST /api/agent/leave, GET /api/agent/published, POST /api/agent/screen,
		GET /api/agent/lab-agent, GET /api/agent/lab-agent.sig, POST /api/agent/macos-started, POST /api/agent/performance/{run}/results,
		GET /api/join/lab-agent, GET /api/join/lab-agent.sig, GET /api/join/terms, POST /api/join/check,
		POST /api/lend/start, POST /api/lend/session/proof, GET /api/lend/session,
		POST /api/macos/runner/enroll, GET /api/macos/runner/poll, GET /api/macos/runner/artifacts/{sha}, POST /api/macos/runner/attendance,
		POST /api/macos/runner/performance/{run}/results,
		POST /api/builder/poll, POST /api/builder/builds/{id}/progress, POST /api/builder/builds/{id}/done, POST /api/builder/artifacts,
		POST /api/builder/artifacts/uploads, PUT /api/builder/artifacts/uploads/{sha}/parts/{n}, POST /api/builder/artifacts/uploads/{sha}/close,
		GET /api/builder/artifacts/{sha}, GET /api/builder/self`,
	"the serial console, out of the lab: 410 to everyone": `
		GET /api/devices/{name}/serial, GET /api/devices/{name}/console, POST /api/devices/{name}/console, POST /api/devices/{name}/console/arm`,
	"it asks nothing of a Mac of the lab": `
		GET /api/auth, GET /sign-in, GET /sign-in/mac/{id}, POST /sign-out, GET /healthz, GET /install, GET /install/lab, GET /join,
		POST /api/volunteer, GET /api/volunteer/lab-agent, GET /api/maintainers, POST /api/maintainers, DELETE /api/maintainers/{name},
		POST /api/v1/reports, POST /api/v1/tester_bindings, POST /api/v1/tester_requests, GET /reports/{id}, GET /reports/{id}/deletion, POST /reports/{id},
		GET /api/v1/reports, GET /api/v1/reports.json, GET /api/v1/reports.csv, GET /api/v1/checks, GET /api/v1/checks.csv,
		GET /api/v1/matrix, GET /api/v1/matrix.json, GET /api/v1/benchmarks, GET /api/v1/benchmarks.json,
		GET /api/v1/aurora, GET /api/v1/aurora.json, GET /api/v1/performance.json,
		GET /api/controllers, POST /api/controllers, DELETE /api/controllers/{name}, POST /api/enroll-tokens, DELETE /api/enroll-tokens/{name},
		GET /api/builds, GET /api/builds/{id}, GET /api/builds/{id}/log, GET /api/builds/{id}/files/{name}, POST /api/builds/{id}/cancel,
		GET /api/builders, POST /api/builders, DELETE /api/builders/{name}, POST /api/sets, POST /api/sets/capture, GET /api/sets, GET /api/sets/{name},
		POST /api/installed/{release}/verdict, POST /releases/{release}/verdict,
		GET /{$}, GET /status, GET /terms, GET /data, GET /features, GET /features/{id}, GET /gaps, GET /aurora, GET /matrix,
		GET /models, GET /models/{board}, GET /performance, GET /performance/{board}/{cores}, GET /benchmarks, GET /candidates, GET /candidates/{set},
		GET /reports, POST /reports/{id}/hide, POST /reports/{id}/show, POST /reports/{id}/delete,
		GET /builds, GET /builds/{id}, POST /builds/{id}/cancel, GET /builds/sets, GET /builds/sets/{name},
		GET /lend, POST /lend/request, POST /lend/request/withdraw, GET /lend/confirm, POST /lend/confirm, POST /lend/confirm/approve, POST /lend/confirm/cancel,
		POST /my-macs/accept-terms, GET /me, POST /me/tokens, POST /me/tokens/{token}/revoke, POST /me/tokens/{token}/renew,
		POST /me/sign-out-everywhere, POST /me/end-all-access, POST /me/forget, POST /me/macs/{signin}/sign-out,
		GET /people, POST /people/mark, POST /people/{id}/m-team, POST /people/{id}/m-team/remove, POST /people/{id}/maintainer, POST /people/{id}/maintainer/remove,
		POST /people/{id}/block, POST /people/{id}/unblock, POST /people/{id}/forget, POST /people/{id}/cap,
		POST /people/{id}/request/approve, POST /people/{id}/request/decline, POST /people/{id}/macs/{signin}/sign-out,
		POST /people/{account}/tokens/{token}/revoke, POST /people/{account}/end-all-access`,
}

// namesAMac is whether a route's pattern names a Mac of the lab.
func namesAMac(pattern string) bool {
	for _, named := range []string{"/devices/{name}", "/macs/{name}", "{device}", "{mac}"} {
		if strings.Contains(pattern, named) {
			return true
		}
	}
	return false
}

func TestEveryRouteSaysWhatItAsksOfAMac(t *testing.T) {
	s, err := newWith("ada", "lab_adm_secret", t.Context(), Config{DataDir: t.TempDir()}, log.New(io.Discard, "", 0))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { waitServer(t, s) })
	why := map[string]string{}
	for reason, patterns := range noActOnAMac {
		for _, pattern := range strings.Split(patterns, ",") {
			pattern = strings.TrimSpace(pattern)
			if why[pattern] != "" {
				t.Errorf("%s is listed twice as no act on a Mac", pattern)
			}
			why[pattern] = reason
			if namesAMac(pattern) && strings.HasPrefix(reason, "it asks nothing") {
				t.Errorf("%s names a Mac, and is listed as asking nothing of one", pattern)
			}
		}
	}
	served := map[string]bool{}
	for _, pattern := range allPatterns(s) {
		served[pattern] = true
		_, acts := macActs[pattern]
		switch {
		case strings.Contains(pattern, " /test-only/"):
			// a page the tests add
		case acts && why[pattern] != "":
			t.Errorf("%s is registered with an act and listed as no act on a Mac", pattern)
		case !acts && why[pattern] == "":
			t.Errorf("%s says nothing of what it asks of a Mac: if its handler asks something of one, it asks may, and macActs names the act; if not, noActOnAMac says why", pattern)
		}
	}
	for pattern := range macActs {
		if !served[pattern] {
			t.Errorf("macActs names %s, which labd does not serve", pattern)
		}
	}
	for pattern := range why {
		if !served[pattern] {
			t.Errorf("noActOnAMac names %s, which labd does not serve", pattern)
		}
	}
}

// wmHeard hears what may is asked while people ask through labd's routes:
// for each route that served a request, the acts.
type wmHeard struct {
	mu       sync.Mutex
	patterns *http.ServeMux
	serving  string // the pattern of the request being served
	mac      *dev   // the Mac the requests ask about
	asked    map[string]map[actKind]bool
	// started is that may was asked about a job as the Mac's loop came to
	// start it.
	started bool
}

// hear has l's handler say which route serves each request, and labd's may
// which acts it is asked about meanwhile.
func (h *wmHeard) hear(l *signInLab) {
	h.mu.Lock()
	if h.patterns == nil {
		h.patterns, h.asked = http.NewServeMux(), map[string]map[actKind]bool{}
		for _, pattern := range allPatterns(l.s) {
			h.patterns.HandleFunc(pattern, func(http.ResponseWriter, *http.Request) {})
		}
	}
	h.mu.Unlock()
	served := l.h
	l.h = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, pattern := h.patterns.Handler(r)
		h.mu.Lock()
		h.serving = pattern
		if h.asked[pattern] == nil {
			h.asked[pattern] = map[actKind]bool{}
		}
		h.mu.Unlock()
		defer func() {
			h.mu.Lock()
			h.serving = ""
			h.mu.Unlock()
		}()
		served.ServeHTTP(w, r)
	})
	asked := func(who actor, v *dev, a act) {
		h.mu.Lock()
		defer h.mu.Unlock()
		if a.kind == jobAct && a.job != nil && v == h.mac {
			h.started = true
		}
		// What the lab's own actors ask, and what is asked of another Mac
		// on the way, is not the request's.
		if h.serving != "" && who.lab == "" && (v == nil || h.mac == nil || v == h.mac) {
			h.asked[h.serving][a.kind] = true
		}
	}
	l.s.asked.Store(&asked)
}

// about says which Mac the requests that follow ask about.
func (h *wmHeard) about(v *dev) {
	h.mu.Lock()
	h.mac = v
	h.mu.Unlock()
}

// did is whether a request served by this route asked may about this act.
func (h *wmHeard) did(pattern string, kind actKind) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.asked[pattern][kind]
}

// askedElsewhere are the routes for a Mac that the table of who may act
// does not ask through, and the test that shows each asks may.
var askedElsewhere = map[string]string{
	"GET /api/stream":           "TestTheStreamAsksMayBeforeItShowsAMacLive",
	"GET /auth/github/callback": "TestTheEndOfALabSignInAsksMay",
	"POST /api/agent/upload":    "TestAMacAddingFilesToItsJobAsksMay",
}

// askedTheirActs fails for a route registered with an act that the table
// never asked through, or that served the table's requests without asking
// may about that act; and when no job that came to its start asked may what
// the routes that take a job ask.
func (h *wmHeard) askedTheirActs(t *testing.T) {
	t.Helper()
	h.mu.Lock()
	defer h.mu.Unlock()
	if !h.started {
		t.Errorf("no job asked may about %q as it started: the routes that take a job ask about it, and its start is the same question", jobAct)
	}
	for pattern, kind := range macActs {
		asked, served := h.asked[pattern]
		switch {
		case askedElsewhere[pattern] != "":
			if served {
				t.Errorf("%s is asked through by the table: it needs no test of its own", pattern)
			}
		case !served:
			t.Errorf("%s is registered with %q, and the table of who may act asks nothing through it", pattern, kind)
		case !asked[kind]:
			var others []string
			for k := range asked {
				others = append(others, string(k))
			}
			slices.Sort(others)
			t.Errorf("%s is registered with %q and never asked may about it: it asked about %q", pattern, kind, others)
		}
	}
}

func TestTheStreamAsksMayBeforeItShowsAMacLive(t *testing.T) {
	l := leaseLab(t)
	v := l.lrMac("m1-pro", "j316s", nil)
	token := l.lrMember(lrGrace).makeToken("laptop", "90")
	heard := &wmHeard{}
	heard.hear(l)
	heard.about(v)

	ctx, cancel := context.WithCancel(onTunnel(context.Background()))
	r := httptest.NewRequest("GET", "http://"+labHost+"/api/stream?device=m1-pro", nil).WithContext(ctx)
	r.RemoteAddr = "@"
	r.Header.Set("X-Forwarded-Proto", "https")
	r.Header.Set("CF-Connecting-IP", "203.0.113.9")
	r.Header.Set("Authorization", "Bearer "+token)
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		l.h.ServeHTTP(httptest.NewRecorder(), r)
	}()
	defer func() {
		cancel()
		<-ended
	}()
	// A new screen of the Mac is one of its live views.
	for give := time.Now().Add(10 * time.Second); !heard.did("GET /api/stream", watchAct); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(give) {
			t.Fatal("the stream sent an M team member a Mac's new screen, or held it back, without asking may")
		}
		l.s.hub.publish("screen", "m1-pro", map[string]any{"device": "m1-pro"})
	}
}

func TestTheEndOfALabSignInAsksMay(t *testing.T) {
	l := publishLab(t, nil)
	ravi := l.lrMaintainer()
	v := l.lrMac("m2-max", "j416c", nil)
	l.answersSignIn(v, "m2-max")
	heard := &wmHeard{}
	heard.hear(l)
	heard.about(v)

	ticket := ravi.mustStartSignIn("m2-max", false)
	l.browser().gitHubAt(ticket.URL, maintainerID)
	if !heard.did("GET /auth/github/callback", signInAct) {
		t.Error("a lab sign-in ended in the browser without asking may")
	}
}

func TestAMacAddingFilesToItsJobAsksMay(t *testing.T) {
	l := leaseLab(t)
	v := l.lrMac("m1-pro", "j316s", nil)
	now := l.s.now()
	j := &api.Job{ID: "j1114-000001-0000", Spec: api.JobSpec{Device: "m1-pro"}, DeviceID: v.snapshot().ID, State: api.JobTesting, Created: now, Updated: now}
	jobMu.Lock()
	err := l.s.saveJobLocked(j)
	jobMu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	heard := &wmHeard{}
	heard.hear(l)
	heard.about(v)

	w := l.asMac("POST", "/api/agent/upload?job="+j.ID+"&name=journal", "dev_m1-pro", "a line")
	if !heard.did("POST /api/agent/upload", agentUploadAct) {
		t.Errorf("a Mac added a file to a job without labd asking may: %d %s", w.Code, w.Body)
	}
}

// Every act may is asked about has a rule there: one without is refused to
// everyone.
func TestEveryActHasARule(t *testing.T) {
	parsed, err := parser.ParseFile(token.NewFileSet(), "may.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	var acts []string
	ruled := map[string]bool{}
	ast.Inspect(parsed, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.ValueSpec:
			if kind, ok := n.Type.(*ast.Ident); ok && kind.Name == "actKind" {
				for _, name := range n.Names {
					acts = append(acts, name.Name)
				}
			}
		case *ast.CaseClause:
			for _, e := range n.List {
				if name, ok := e.(*ast.Ident); ok {
					ruled[name.Name] = true
				}
			}
		}
		return true
	})
	if len(acts) == 0 {
		t.Fatal("may.go names no act")
	}
	for _, act := range acts {
		if !ruled[act] {
			t.Errorf("%s has no rule in may", act)
		}
	}
}

// The rules of access to a Mac are applied by may and nowhere else: a
// handler, a page or the runner that calls one has decided for itself.
func TestOnlyMayAppliesTheRulesOfAccessToAMac(t *testing.T) {
	rules := map[string]bool{"fenceLocked": true, "mayDo": true, "mayDoLocked": true, "mayLease": true, "mayFreeze": true,
		"mayCancel": true, "mayPublish": true, "mayHands": true, "maySignIn": true, "mayAtMac": true, "leasesMac": true}
	files, err := filepath.Glob("*.go")
	if err != nil || len(files) == 0 {
		t.Fatalf("labd's own files: %v %v", files, err)
	}
	fset := token.NewFileSet()
	for _, file := range files {
		if file == "may.go" || strings.HasSuffix(file, "_test.go") {
			continue
		}
		parsed, err := parser.ParseFile(fset, file, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, decl := range parsed.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				name := ""
				switch f := call.Fun.(type) {
				case *ast.Ident:
					name = f.Name
				case *ast.SelectorExpr:
					name = f.Sel.Name
				}
				// mayDo is mayDoLocked for a caller that does not hold the Mac's lock.
				if rules[name] && !(fn.Name.Name == "mayDo" && name == "mayDoLocked") {
					t.Errorf("%s: %s calls %s: it asks may, which applies the rule", fset.Position(call.Pos()), fn.Name.Name, name)
				}
				return true
			})
		}
	}
}
