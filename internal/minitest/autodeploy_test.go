package minitest

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

const autoDeployLabel = "org.omarchy-mac.lab.auto-deploy"

// github plays GitHub's answer for the latest Lab release, as it answers a
// caller that does not sign in: an ETag on each 200, 304 to an If-None-Match
// that names it, and 403 to every question once the hour's are spent.
type github struct {
	mu       sync.Mutex
	tag      string
	etag     string
	limited  bool
	notJSON  bool
	asked    []string
	answered []int
}

func (g *github) set(f func(g *github)) {
	g.mu.Lock()
	defer g.mu.Unlock()
	f(g)
}

func (g *github) log() ([]string, []int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]string{}, g.asked...), append([]int{}, g.answered...)
}

// autoDeployed is a mini that runs v0.2.22, whose Deploy only writes down
// the version it was asked for, and a GitHub whose latest is v0.2.22.
func autoDeployed(t *testing.T) (*mini, *github) {
	t.Helper()
	need(t, "jq")
	m := newMini(t)
	write(t, m.path("usr/local/lab/builds/v0.2.22/scripts/mini/deploy"), "#!/bin/bash\necho \"deploy $*\" >> \"$STUB_LOG\"\n", 0o755)
	if err := os.Symlink("builds/v0.2.22", m.path("usr/local/lab/current")); err != nil {
		t.Fatal(err)
	}
	return m, m.github("v0.2.22")
}

// github starts a GitHub whose latest Lab release is tag, and has the mini
// ask it.
func (m *mini) github(tag string) *github {
	m.t.Helper()
	g := &github{tag: tag, etag: `W/"one"`}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		g.mu.Lock()
		defer g.mu.Unlock()
		g.asked = append(g.asked, r.Header.Get("If-None-Match"))
		status := http.StatusOK
		switch {
		case r.URL.Path != "/repos/omacom/omarchy-maclab/releases/latest":
			status = http.StatusNotFound
		// Without signing in, a 304 counts like any other answer: once the
		// hour's questions are spent, a question with the ETag gets 403 too.
		case g.limited:
			status = http.StatusForbidden
		case r.Header.Get("If-None-Match") == g.etag:
			status = http.StatusNotModified
		}
		g.answered = append(g.answered, status)
		switch status {
		case http.StatusNotModified:
			w.Header().Set("ETag", g.etag)
			w.WriteHeader(status)
		case http.StatusForbidden:
			w.Header().Set("X-RateLimit-Limit", "60")
			w.Header().Set("X-RateLimit-Remaining", "0")
			w.Header().Set("X-RateLimit-Reset", "1765515600")
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(status)
			fmt.Fprint(w, `{"message":"API rate limit exceeded for 203.0.113.7."}`)
		case http.StatusOK:
			w.Header().Set("ETag", g.etag)
			w.Header().Set("Content-Type", "application/json")
			if g.notJSON {
				fmt.Fprint(w, "<html>unicorn</html>")
				return
			}
			fmt.Fprintf(w, `{"tag_name":%q,"draft":false,"prerelease":false,"assets":[]}`, g.tag)
		default:
			w.WriteHeader(status)
		}
	}))
	m.t.Cleanup(srv.Close)
	m.env = append(m.env, "LAB_RELEASES_LATEST="+srv.URL+"/repos/omacom/omarchy-maclab/releases/latest")
	return g
}

func (m *mini) autoDeploys() []string {
	var out []string
	for _, line := range strings.Split(m.calls(), "\n") {
		if v := strings.TrimPrefix(line, "deploy "); v != line {
			out = append(out, v)
		}
	}
	return out
}

func lines(out string) int { return len(strings.Split(strings.TrimRight(out, "\n"), "\n")) }

func TestTheAutoDeployDeploysANewReleaseAndAsksWithItsETag(t *testing.T) {
	m, g := autoDeployed(t)
	g.set(func(g *github) { g.tag, g.etag = "v0.2.23", `W/"two"` })

	out := m.ok("auto-deploy")
	if !strings.Contains(out, "Deploying v0.2.23 over v0.2.22") || !same(m.autoDeploys(), []string{"--if-newer v0.2.23"}) {
		t.Fatalf("a new release was not Deployed (%v):\n%s", m.autoDeploys(), out)
	}
	if got := read(t, m.path("usr/local/lab/auto-deploy.seen")); got != "v0.2.23\nW/\"two\"\n" {
		t.Errorf("what the auto-deploy keeps of the answer: %q", got)
	}

	// The Deploy went well: the next run asks with the ETag, and a 304
	// Deploys nothing and says nothing.
	os.Remove(m.path("usr/local/lab/current"))
	write(t, m.path("usr/local/lab/builds/v0.2.23/scripts/mini/deploy"), "#!/bin/bash\necho \"deploy $*\" >> \"$STUB_LOG\"\n", 0o755)
	if err := os.Symlink("builds/v0.2.23", m.path("usr/local/lab/current")); err != nil {
		t.Fatal(err)
	}
	if out := m.ok("auto-deploy"); out != "" {
		t.Errorf("a 304 for the release that runs said:\n%s", out)
	}
	asked, answered := g.log()
	if !same(asked, []string{"", `W/"two"`}) || fmt.Sprint(answered) != "[200 304]" {
		t.Errorf("GitHub was asked %q and answered %v", asked, answered)
	}
	if !same(m.autoDeploys(), []string{"--if-newer v0.2.23"}) {
		t.Errorf("Deployed %v", m.autoDeploys())
	}
}

func TestTheAutoDeployDeploysNothingForTheReleaseThatRuns(t *testing.T) {
	m, g := autoDeployed(t)
	if out := m.ok("auto-deploy"); out != "" {
		t.Errorf("the release that runs:\n%s", out)
	}
	if out := m.ok("auto-deploy"); out != "" {
		t.Errorf("its 304:\n%s", out)
	}
	if _, answered := g.log(); fmt.Sprint(answered) != "[200 304]" {
		t.Errorf("GitHub answered %v", answered)
	}
	if len(m.autoDeploys()) != 0 {
		t.Errorf("Deployed %v", m.autoDeploys())
	}

	// An older release than what runs, as after a Deploy of a newer one by hand.
	g.set(func(g *github) { g.tag, g.etag = "v0.2.21", `W/"older"` })
	if out := m.ok("auto-deploy"); out != "" || len(m.autoDeploys()) != 0 {
		t.Errorf("an older release (%v):\n%s", m.autoDeploys(), out)
	}
}

// A Deploy that did not go on (jobs still ran after its wait, the download
// failed) leaves the older build running and holds nothing: the 304 that
// follows still names the newer release, which is tried again. A release
// whose Deploy failed its check is held, and is not: holds_test.go.
func TestTheAutoDeployTriesANewReleaseAgainAfterA304(t *testing.T) {
	m, g := autoDeployed(t)
	g.set(func(g *github) { g.tag, g.etag = "v0.2.23", `W/"two"` })
	m.ok("auto-deploy")
	m.ok("auto-deploy")
	if _, answered := g.log(); fmt.Sprint(answered) != "[200 304]" || !same(m.autoDeploys(), []string{"--if-newer v0.2.23", "--if-newer v0.2.23"}) {
		t.Errorf("GitHub answered %v; Deployed %v", answered, m.autoDeploys())
	}
}

// GitHub's 403 once the hour's 60 questions are spent is one line in the
// log, and nothing else is done: no traceback, no Deploy, nothing kept.
func TestTheAutoDeploySaysOneLineForA403(t *testing.T) {
	m, g := autoDeployed(t)
	g.set(func(g *github) { g.tag, g.etag, g.limited = "v0.2.23", `W/"two"`, true })
	out := m.ok("auto-deploy")
	if lines(out) != 1 || !strings.Contains(out, "auto-deploy: ") || !strings.Contains(out, "GitHub answered 403 for the latest release: no question is left this hour, until 05:00:00Z") {
		t.Errorf("a 403:\n%s", out)
	}
	if len(m.autoDeploys()) != 0 || exists(m.path("usr/local/lab/auto-deploy.seen")) {
		t.Error("a 403 Deployed something, or was kept")
	}

	// The same once an answer is kept: the ETag spares no question.
	g.set(func(g *github) { g.limited = false })
	m.ok("auto-deploy")
	g.set(func(g *github) { g.limited = true })
	if out := m.ok("auto-deploy"); lines(out) != 1 || !strings.Contains(out, "GitHub answered 403") {
		t.Errorf("a 403 to a question with the ETag:\n%s", out)
	}
	if asked, answered := g.log(); asked[len(asked)-1] != `W/"two"` || answered[len(answered)-1] != 403 {
		t.Errorf("GitHub was asked %q and answered %v", asked, answered)
	}
	if !same(m.autoDeploys(), []string{"--if-newer v0.2.23"}) {
		t.Errorf("Deployed %v", m.autoDeploys())
	}

	// A 200 that is not JSON, and GitHub not reached at all: one line each.
	os.Remove(m.path("usr/local/lab/auto-deploy.seen"))
	g.set(func(g *github) { g.limited, g.notJSON = false, true })
	if out := m.ok("auto-deploy"); lines(out) != 1 || !strings.Contains(out, "GitHub answered 200 for the latest release with what is not JSON") {
		t.Errorf("a 200 that is not JSON:\n%s", out)
	}
	m.env = append(m.env, "LAB_RELEASES_LATEST=http://127.0.0.1:1/repos/omacom/omarchy-maclab/releases/latest")
	if out := m.ok("auto-deploy"); lines(out) != 1 || !strings.Contains(out, "GitHub was not reached for the latest release") {
		t.Errorf("GitHub not reached:\n%s", out)
	}
	if !same(m.autoDeploys(), []string{"--if-newer v0.2.23"}) {
		t.Errorf("Deployed %v", m.autoDeploys())
	}
}

func TestTheAutoDeployAsksNothingWhileADeployRuns(t *testing.T) {
	m, g := autoDeployed(t)
	if err := os.Mkdir(m.path("usr/local/lab/.deploying"), 0o755); err != nil {
		t.Fatal(err)
	}
	out := m.ok("auto-deploy")
	if asked, _ := g.log(); len(asked) != 0 || !strings.Contains(out, "a Deploy is running") {
		t.Errorf("GitHub was asked %d times while a Deploy ran:\n%s", len(asked), out)
	}
}

// The hold: a link to the pid of what holds it. A run lets go when it ends,
// and keeps it through the Deploy it hands over to, the same process.
func TestTheAutoDeployAsksNothingWhileSomethingElseHoldsIt(t *testing.T) {
	m, g := autoDeployed(t)
	hold := m.path("usr/local/lab/auto-deploy.hold")
	if err := os.Symlink(fmt.Sprint(os.Getpid()), hold); err != nil {
		t.Fatal(err)
	}
	out := m.ok("auto-deploy")
	if asked, _ := g.log(); len(asked) != 0 || !strings.Contains(out, fmt.Sprintf("pid %d holds the auto-deploy", os.Getpid())) {
		t.Errorf("GitHub was asked %d times while the auto-deploy was held:\n%s", len(asked), out)
	}

	// A pid that has ended holds nothing.
	os.Remove(hold)
	if err := os.Symlink("999999", hold); err != nil {
		t.Fatal(err)
	}
	m.ok("auto-deploy")
	if asked, _ := g.log(); len(asked) != 1 || exists(hold) {
		t.Errorf("a hold left by an ended pid: GitHub asked %d times; the hold is left: %v", len(asked), exists(hold))
	}

	// Through a Deploy: the hold names the Deploy's own pid.
	tmp := t.TempDir()
	m.env = append(m.env, "TMPDIR="+tmp)
	write(t, m.path("usr/local/lab/builds/v0.2.22/scripts/mini/deploy"), "#!/bin/bash\necho \"deploy $* held by $(readlink \"$LAB_SYSROOT/usr/local/lab/auto-deploy.hold\") as $$\" >> \"$STUB_LOG\"\n", 0o755)
	g.set(func(g *github) { g.tag, g.etag = "v0.2.23", `W/"two"` })
	m.ok("auto-deploy")
	d := m.autoDeploys()
	if len(d) != 1 || !strings.HasPrefix(d[0], "--if-newer v0.2.23 held by ") || strings.Fields(d[0])[4] != strings.Fields(d[0])[6] {
		t.Errorf("the Deploy did not run under the auto-deploy's hold: %v", d)
	}
	// Its scratch folder is gone before the Deploy: exec runs no EXIT trap.
	if left, _ := filepath.Glob(filepath.Join(tmp, "auto-deploy.*")); len(left) != 0 {
		t.Errorf("left behind: %v", left)
	}
}

// From a Maintenance run's start to the end of its second half: its first
// half holds the auto-deploy, and its second half waits in maintenance/run.
func TestTheAutoDeployAsksNothingWhileAMaintenanceRunWaits(t *testing.T) {
	m, g := autoDeployed(t)
	write(t, m.path("usr/local/lab/maintenance/run"), "deploy -\n", 0o600)
	out := m.ok("auto-deploy")
	if asked, _ := g.log(); len(asked) != 0 || !strings.Contains(out, "a Maintenance run waits for its second half") {
		t.Errorf("GitHub was asked %d times while a Maintenance run waited:\n%s", len(asked), out)
	}
}

func TestTheAutoDeploysDryRunKeepsNothing(t *testing.T) {
	m, g := autoDeployed(t)
	g.set(func(g *github) { g.tag = "v0.2.23" })
	out := m.ok("auto-deploy", "--dry-run")
	if !strings.Contains(out, "would Deploy v0.2.23 over v0.2.22") || len(m.autoDeploys()) != 0 || exists(m.path("usr/local/lab/auto-deploy.seen")) {
		t.Errorf("the dry run (%v):\n%s", m.autoDeploys(), out)
	}
}

func TestTheAutoDeploysLaunchDaemon(t *testing.T) {
	values, arrays := plist(t, filepath.Join(repo(t), "deploy", autoDeployLabel+".plist"))
	if !same(arrays["ProgramArguments"], []string{"/usr/local/lab/current/scripts/mini/auto-deploy"}) {
		t.Errorf("the auto-deploy runs %v, want the Deployed build's script and no argument", arrays["ProgramArguments"])
	}
	// 12 questions an hour at most, of GitHub's 60.
	if values["StartInterval"] != "300" || values["UserName"] != "" || values["KeepAlive"] != "" {
		t.Errorf("the auto-deploy does not run every five minutes as root: %v", values)
	}
	// Root's log is not in /var/lab, which the lab account can write.
	if values["StandardOutPath"] != "/var/log/lab-auto-deploy.log" || values["StandardErrorPath"] != values["StandardOutPath"] {
		t.Errorf("the auto-deploy logs to %q and %q", values["StandardOutPath"], values["StandardErrorPath"])
	}
	if got := shell(t, "AUTO_DEPLOY_LABEL"); got != autoDeployLabel {
		t.Errorf("scripts/mini/lib.sh: AUTO_DEPLOY_LABEL is %q", got)
	}
	if strings.Contains(read(t, filepath.Join(repo(t), "scripts", "mini", "auto-deploy")), "python") {
		t.Error("scripts/mini/auto-deploy runs python")
	}
}

func TestSetupStartsTheAutoDeployAndRemovesTheScriptItRanBefore(t *testing.T) {
	m, k := watched(t)
	old := m.path("usr/local/lab/auto-deploy.sh")
	write(t, old, "#!/bin/bash\n/usr/bin/python3\n", 0o755)

	// A build older than the auto-deploy: nothing is started, nothing removed.
	out := m.ok("setup", "--release-key", k.signers)
	if m.daemonLoaded(autoDeployLabel) || !exists(old) || !strings.Contains(out, "the auto-deploy is not started: the Deployed build has no scripts/mini/auto-deploy") {
		t.Fatalf("with a build older than the auto-deploy:\n%s", out)
	}

	write(t, m.path("usr/local/lab/builds/v0.2.0-rc.1/scripts/mini/auto-deploy"), "#!/bin/bash\n", 0o755)
	// While it runs, a Deploy maybe, it is not stopped.
	write(t, m.path("Library/LaunchDaemons/"+autoDeployLabel+".plist"), "<plist><!-- the one by hand --></plist>\n", 0o644)
	state := filepath.Join(filepath.Dir(m.root), "state")
	write(t, filepath.Join(state, "loaded."+autoDeployLabel), "", 0o644)
	write(t, filepath.Join(state, "pid."+autoDeployLabel), "4242", 0o644)
	out = m.ok("setup")
	if !strings.Contains(out, "the auto-deploy is not replaced now: it runs (pid 4242)") || !exists(old) || strings.Contains(m.calls(), "bootout system/"+autoDeployLabel) {
		t.Fatalf("while it runs:\n%s", out)
	}

	os.Remove(filepath.Join(state, "pid."+autoDeployLabel))

	// Nor while the script before it runs, which keeps a folder in /var/lab/run.
	write(t, m.path("var/lab/run/auto-deploy.lock/.keep"), "", 0o644)
	out = m.ok("setup")
	if !strings.Contains(out, "the auto-deploy is not replaced now: it runs ("+old+")") || strings.Contains(m.calls(), "bootout system/"+autoDeployLabel) {
		t.Fatalf("while the script before it runs:\n%s", out)
	}
	os.RemoveAll(m.path("var/lab/run/auto-deploy.lock"))

	// Nor while anything else holds it, but a Maintenance run that started the set-up.
	hold := m.path("usr/local/lab/auto-deploy.hold")
	if err := os.Symlink(fmt.Sprint(os.Getpid()), hold); err != nil {
		t.Fatal(err)
	}
	out = m.ok("setup")
	if !strings.Contains(out, fmt.Sprintf("the auto-deploy is not replaced now: pid %d holds it", os.Getpid())) || strings.Contains(m.calls(), "bootout system/"+autoDeployLabel) {
		t.Fatalf("while another holds it:\n%s", out)
	}
	held := append([]string{}, m.env...)
	m.env = append(m.env, fmt.Sprintf("AUTO_DEPLOY_HELD_FOR=%d", os.Getpid()))
	out = m.ok("setup", "--dry-run")
	if !strings.Contains(out, "would start the auto-deploy") {
		t.Errorf("held for the Maintenance run that started the set-up:\n%s", out)
	}
	m.env = held
	os.Remove(hold)

	out = m.ok("setup", "--dry-run")
	if !strings.Contains(out, "would start the auto-deploy ("+autoDeployLabel+")") || !strings.Contains(out, "would remove "+old) || !exists(old) {
		t.Errorf("the dry run:\n%s", out)
	}
	out = m.ok("setup")
	if exists(hold) {
		t.Error("the set-up left the auto-deploy held")
	}
	if !m.daemonLoaded(autoDeployLabel) || exists(old) {
		t.Errorf("the auto-deploy is not started, or its old script is left:\n%s", out)
	}
	if read(t, m.path("Library/LaunchDaemons/"+autoDeployLabel+".plist")) != read(t, filepath.Join(repo(t), "deploy", autoDeployLabel+".plist")) {
		t.Error("the auto-deploy's file is not the repository's")
	}
	if out := m.ok("setup"); !strings.Contains(out, "setup: nothing to change") {
		t.Errorf("a second run:\n%s", out)
	}
}

// Callers that all find a hold whose pid has ended: one of them takes it
// over, and none takes it from the one that did.
func TestOneCallerTakesOverAnEndedHold(t *testing.T) {
	m := newMini(t)
	hold := m.path("usr/local/lab/auto-deploy.hold")
	for round := 0; round < 5; round++ {
		os.Remove(hold)
		if err := os.MkdirAll(filepath.Dir(hold), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink("999999", hold); err != nil {
			t.Fatal(err)
		}
		script := `. "$1"; if hold_auto_deploy; then echo took; sleep 1; fi`
		var wg sync.WaitGroup
		var mu sync.Mutex
		took := 0
		for i := 0; i < 12; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				cmd := exec.Command("/bin/bash", "-c", script, "hold", filepath.Join(m.tree, "scripts", "mini", "lib.sh"))
				cmd.Env = m.env
				out, _ := cmd.CombinedOutput()
				if strings.Contains(string(out), "took") {
					mu.Lock()
					took++
					mu.Unlock()
				}
			}()
		}
		wg.Wait()
		if took != 1 {
			t.Fatalf("round %d: %d callers took the hold over", round, took)
		}
	}
}
