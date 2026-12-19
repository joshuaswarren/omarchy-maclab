package minitest

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// holds is what deploy --holds says.
func (m *mini) holds() string {
	m.t.Helper()
	return m.ok("deploy", "--holds")
}

const noHold = "no version is held"

// installed runs a script of the build the mini runs, by the path launchd
// runs the auto-deploy by, and returns what it printed.
func (m *mini) installed(script string, args ...string) string {
	m.t.Helper()
	cmd := exec.Command(m.path("usr/local/lab/current/scripts/mini/"+script), args...)
	cmd.Env = m.env
	cmd.Dir = filepath.Dir(m.tree)
	out, err := cmd.CombinedOutput()
	if err != nil {
		m.t.Fatalf("the Deployed build's %s: %v\n%s", script, err, out)
	}
	return string(out)
}

// ships puts this tree's auto-deploy in a build the mini keeps, as a
// release from now on carries it, with a Deploy that only writes down what
// it was asked.
func (m *mini) ships(tag string) {
	m.t.Helper()
	scripts := m.path("usr/local/lab/builds/" + tag + "/scripts/mini")
	for _, f := range []string{"auto-deploy", "lib.sh"} {
		write(m.t, filepath.Join(scripts, f), read(m.t, filepath.Join(m.tree, "scripts", "mini", f)), 0o755)
	}
	write(m.t, filepath.Join(scripts, "deploy"), "#!/bin/bash\necho \"deploy $*\" >> \"$STUB_LOG\"\n", 0o755)
}

// hold writes a held version's file as a Deploy does, for a mini whose
// Deploy is played: the scripts that only read holds find it.
func (m *mini) hold(tag, why string) {
	m.t.Helper()
	write(m.t, m.path("usr/local/lab/held-versions/"+tag), "since 2026-01-02T03:04:05Z: "+why+"\n", 0o644)
}

// A release whose Deploy fails its check is held as it goes back: the
// auto-deploy would take it again at its next run otherwise.
func TestADeployWhoseCheckFailsHoldsTheReleaseThatFailed(t *testing.T) {
	m, k, r := deployed(t)
	o := m.ops()
	good, bad := "v0.2.0", "v0.2.1"
	bundle(t, k, filepath.Join(r.dir, good), good, true)
	bundle(t, k, filepath.Join(r.dir, bad), bad, false)
	m.ok("deploy", "--from", r.from(good), good)
	o.set(func(o *ops) { o.lines = nil })

	out := m.refused("deploy", "--from", r.from(bad), bad)

	if m.current() != good || !m.loaded() {
		t.Fatalf("the mini runs %q (loaded %v)\n%s", m.current(), m.loaded(), out)
	}
	holds := m.holds()
	if !regexp.MustCompile(regexp.QuoteMeta(bad)+` is held since \d{4}-\d\d-\d\dT\d\d:\d\d:\d\dZ: its Deploy failed its check`).MatchString(holds) || lines(holds) != 1 {
		t.Errorf("--holds after %s failed its check says:\n%s", bad, holds)
	}
	clear := "sudo " + m.path("usr/local/lab/current/scripts/mini/deploy") + " --clear-hold " + bad
	got := o.told()
	if len(got) != 2 || !strings.Contains(got[1], "failed its check: "+good+" is back and answers") || !strings.Contains(got[1], bad+" is held") || !strings.Contains(got[1], clear) {
		t.Errorf("\"Agents\" was told %q\n%s", got, out)
	}
}

// Only a failed check holds a release. A Deploy that stops for another
// reason leaves it to the auto-deploy's next run, as before.
func TestADeployThatEndsWithoutAFailedCheckHoldsNothing(t *testing.T) {
	for _, c := range []struct {
		name string
		stop func(m *mini, o *ops, next string)
		args []string
		said string
	}{
		{"jobs still ran after its wait", func(_ *mini, o *ops, _ string) { o.set(func(o *ops) { o.drain = []string{"2 1"} }) }, []string{"--wait", "0"}, "Nothing was switched"},
		{"it broke part-way through the switch", func(m *mini, _ *ops, next string) { m.breakTheSwitch(next) }, nil, "stopped part-way"},
	} {
		t.Run(c.name, func(t *testing.T) {
			m, k, r := deployed(t)
			o := m.ops()
			good, next := "v0.2.0", "v0.2.1"
			bundle(t, k, filepath.Join(r.dir, good), good, true)
			bundle(t, k, filepath.Join(r.dir, next), next, true)
			m.ok("deploy", "--from", r.from(good), good)
			c.stop(m, o, next)

			out := m.refused("deploy", append(c.args, "--from", r.from(next), next)...)

			if m.current() != good || !m.loaded() || !strings.Contains(out, c.said) {
				t.Fatalf("the mini runs %q (loaded %v)\n%s", m.current(), m.loaded(), out)
			}
			if holds := m.holds(); !strings.Contains(holds, noHold) {
				t.Errorf("a Deploy that never failed its check left a hold:\n%s", holds)
			}
			if strings.Contains(strings.Join(o.told(), "\n"), "is held") {
				t.Errorf("\"Agents\" was told of a hold: %q", o.told())
			}
		})
	}
}

// heldMini is a mini that runs v0.2.22 since the Deploy of v0.2.23 failed
// its check, which holds v0.2.23, and a GitHub whose latest is v0.2.23. The
// build that runs has a Deploy that only writes down what it was asked.
func heldMini(t *testing.T) (*mini, *github) {
	t.Helper()
	need(t, "jq")
	m, k, r := deployed(t)
	m.ops()
	good, bad := "v0.2.22", "v0.2.23"
	bundle(t, k, filepath.Join(r.dir, good), good, true)
	bundle(t, k, filepath.Join(r.dir, bad), bad, false)
	m.ok("deploy", "--from", r.from(good), good)
	m.refused("deploy", "--from", r.from(bad), bad)
	if m.current() != good || !m.loaded() {
		t.Fatalf("the mini runs %q (loaded %v)", m.current(), m.loaded())
	}
	write(t, m.path("usr/local/lab/builds/"+good+"/scripts/mini/deploy"), "#!/bin/bash\necho \"deploy $*\" >> \"$STUB_LOG\"\n", 0o755)
	return m, m.github(bad)
}

var heldLine = regexp.MustCompile(`^auto-deploy: \d{4}-\d\d-\d\dT\d\d:\d\d:\d\dZ v0\.2\.23 is the latest Lab release and is held since \d{4}-\d\d-\d\dT\d\d:\d\d:\d\dZ: its Deploy failed its check\. v0\.2\.22 stays\. To clear the hold: sudo \S+/usr/local/lab/current/scripts/mini/deploy --clear-hold v0\.2\.23\n$`)

// The auto-deploy does not take a held release, and says why in its log at
// each run: at the 200 that names it and at each 304 after.
func TestTheAutoDeploySkipsAHeldReleaseAndSaysWhyAtEachRun(t *testing.T) {
	m, g := heldMini(t)
	for _, answer := range []string{"the 200", "the 304", "another 304"} {
		out := m.ok("auto-deploy")
		if !heldLine.MatchString(out) {
			t.Errorf("at %s, the auto-deploy said:\n%s", answer, out)
		}
	}
	if _, answered := g.log(); fmt.Sprint(answered) != "[200 304 304]" || len(m.autoDeploys()) != 0 {
		t.Errorf("GitHub answered %v; Deployed %v", answered, m.autoDeploys())
	}

	// The dry run says the same, and what it would not do.
	out := m.ok("auto-deploy", "--dry-run")
	if !strings.Contains(out, "would not Deploy v0.2.23 over v0.2.22: it is held since ") || !strings.Contains(out, "its Deploy failed its check") || len(m.autoDeploys()) != 0 {
		t.Errorf("the dry run (%v):\n%s", m.autoDeploys(), out)
	}
}

// A release newer than the held one is Deployed as any other.
func TestTheAutoDeployTakesAReleaseNewerThanTheHeldOne(t *testing.T) {
	m, g := heldMini(t)
	m.ok("auto-deploy")
	g.set(func(g *github) { g.tag, g.etag = "v0.2.24", `W/"two"` })

	out := m.ok("auto-deploy")

	if !strings.Contains(out, "Deploying v0.2.24 over v0.2.22") || !same(m.autoDeploys(), []string{"--if-newer v0.2.24"}) {
		t.Errorf("a release newer than the held one (%v):\n%s", m.autoDeploys(), out)
	}
	if holds := m.holds(); !strings.Contains(holds, "v0.2.23 is held") || lines(holds) != 1 {
		t.Errorf("the holds after it:\n%s", holds)
	}
}

// The owner clears a hold with one command, and the auto-deploy takes the
// release at its next run.
func TestTheAutoDeployTakesAHeldReleaseOnceItsHoldIsCleared(t *testing.T) {
	m, _ := heldMini(t)
	m.ok("auto-deploy")

	out := m.ok("deploy", "--clear-hold", "v0.2.23")

	if !strings.Contains(out, "v0.2.23 is held no more") {
		t.Errorf("clearing the hold said:\n%s", out)
	}
	if holds := m.holds(); !strings.Contains(holds, noHold) {
		t.Errorf("the holds after it:\n%s", holds)
	}
	out = m.ok("auto-deploy")
	if !strings.Contains(out, "Deploying v0.2.23 over v0.2.22") || !same(m.autoDeploys(), []string{"--if-newer v0.2.23"}) {
		t.Errorf("the release once its hold is cleared (%v):\n%s", m.autoDeploys(), out)
	}
}

// --clear-hold clears the one hold it names. A version that is not held is
// refused, with those that are; a dry run clears nothing.
func TestClearHoldClearsOnlyTheVersionItNames(t *testing.T) {
	m, _ := heldMini(t)
	m.hold("v0.2.21", "a Deploy went back from it to v0.2.20")

	out := m.refused("deploy", "--clear-hold", "v0.2.24")
	if !strings.Contains(out, "v0.2.24 is not held: nothing was cleared. Held: v0.2.21 v0.2.23\n") {
		t.Errorf("clearing a version that is not held said:\n%s", out)
	}
	out = m.refused("deploy", "--clear-hold", "latest")
	if !strings.Contains(out, "is not a Lab release's tag") {
		t.Errorf("clearing what is no version said:\n%s", out)
	}
	out = m.ok("deploy", "--dry-run", "--clear-hold", "v0.2.23")
	if !strings.Contains(out, "would clear the hold on v0.2.23, held since ") {
		t.Errorf("the dry run said:\n%s", out)
	}
	if holds := m.holds(); !strings.Contains(holds, "v0.2.21 is held") || !strings.Contains(holds, "v0.2.23 is held") || lines(holds) != 2 {
		t.Errorf("the holds after a refusal and a dry run:\n%s", holds)
	}

	m.ok("deploy", "--clear-hold", "v0.2.23")
	if holds := m.holds(); !strings.Contains(holds, "v0.2.21 is held since 2026-01-02T03:04:05Z: a Deploy went back from it to v0.2.20") || lines(holds) != 1 {
		t.Errorf("the other hold after one was cleared:\n%s", holds)
	}
	out = m.refused("deploy", "--clear-hold", "v0.2.23")
	if !strings.Contains(out, "v0.2.23 is not held: nothing was cleared. Held: v0.2.21\n") {
		t.Errorf("clearing it twice said:\n%s", out)
	}
	m.ok("deploy", "--clear-hold", "v0.2.21")
	out = m.refused("deploy", "--clear-hold", "v0.2.21")
	if !strings.Contains(out, "v0.2.21 is not held: nothing was cleared. Held: no version\n") {
		t.Errorf("with no hold left, clearing said:\n%s", out)
	}
}

// --holds, --clear-hold and --rollback each take only what is theirs: the
// rest is answered with the usage, and nothing is done.
func TestDeployRefusesOptionsThatDoNotGoTogether(t *testing.T) {
	m, _ := heldMini(t)
	before := m.calls()
	for _, args := range [][]string{
		{"--holds", "v0.2.23"},
		{"--holds", "--clear-hold", "v0.2.23"},
		{"--holds", "--rollback"},
		{"--clear-hold"},
		{"--clear-hold", "v0.2.23", "v0.2.22"},
		{"--clear-hold", "v0.2.23", "--rollback"},
		{"--clear-hold", "v0.2.23", "--if-newer"},
		{"--rollback", "--if-newer", "v0.2.21"},
		{"--rollback", "--from", "file:///nowhere", "v0.2.21"},
		{"--rollback"},
	} {
		out, code := m.run("deploy", args...)
		if code != 2 || !strings.Contains(out, "sudo scripts/mini/deploy --rollback") {
			t.Errorf("deploy %v: exit %d, not the usage:\n%s", args, code, out)
		}
	}
	if holds := m.holds(); !strings.Contains(holds, "v0.2.23 is held") || m.calls() != before || m.current() != "v0.2.22" {
		t.Errorf("a refused option changed something: the mini runs %q, and holds:\n%s", m.current(), holds)
	}
}

// A first Deploy that fails is held like any other: nothing takes it while
// no build runs, and the auto-deploy of the build Deployed after it would.
func TestAFirstDeployThatFailsIsHeldToo(t *testing.T) {
	need(t, "jq")
	m, k, r := deployed(t)
	o := m.ops()
	good, bad := "v0.1.9", "v0.2.0"
	bundle(t, k, filepath.Join(r.dir, good), good, true)
	bundle(t, k, filepath.Join(r.dir, bad), bad, false)

	out := m.refused("deploy", "--from", r.from(bad), bad)

	if m.current() != "" || m.loaded() {
		t.Fatalf("the mini runs %q (loaded %v)\n%s", m.current(), m.loaded(), out)
	}
	clear := "sudo scripts/mini/deploy --clear-hold " + bad
	if holds := m.holds(); !strings.Contains(holds, bad+" is held since ") || !strings.Contains(holds, ": its Deploy failed its check. To clear it: "+clear+"\n") {
		t.Errorf("--holds after a first Deploy that failed says:\n%s", holds)
	}
	got := o.told()
	if len(got) != 2 || !strings.Contains(got[1], "There was no build before it, so labd is stopped. "+bad+" is held: once a build runs, its auto-deploy does not take "+bad+" until the hold is cleared ("+clear+").") {
		t.Errorf("\"Agents\" was told %q\n%s", got, out)
	}

	// The owner Deploys the version before it: its auto-deploy leaves the
	// held one alone.
	m.ok("deploy", "--from", r.from(good), good)
	m.ships(good)
	m.github(bad)
	if out := m.installed("auto-deploy"); !strings.Contains(out, bad+" is the latest Lab release and is held since ") || len(m.autoDeploys()) != 0 {
		t.Errorf("the auto-deploy of %s (Deployed %v) said:\n%s", good, m.autoDeploys(), out)
	}
}

// A hold that cannot be written after a failed check is not passed over in
// silence, and is not claimed: "Agents" is told that the auto-deploy takes
// the release again.
func TestAHoldThatCannotBeWrittenAfterAFailedCheckIsSaid(t *testing.T) {
	for _, c := range []struct {
		name string
		make func(m *mini, bad string)
	}{
		{"a file is where the holds' folder goes", func(m *mini, _ string) { write(m.t, m.path("usr/local/lab/held-versions"), "in the way\n", 0o644) }},
		{"a folder has the hold's name", func(m *mini, bad string) {
			if err := os.MkdirAll(m.path("usr/local/lab/held-versions/"+bad), 0o755); err != nil {
				m.t.Fatal(err)
			}
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			m, k, r := deployed(t)
			o := m.ops()
			good, bad := "v0.2.0", "v0.2.1"
			bundle(t, k, filepath.Join(r.dir, good), good, true)
			bundle(t, k, filepath.Join(r.dir, bad), bad, false)
			m.ok("deploy", "--from", r.from(good), good)
			c.make(m, bad)
			o.set(func(o *ops) { o.lines = nil })

			out := m.refused("deploy", "--from", r.from(bad), bad)

			if m.current() != good || !m.loaded() {
				t.Fatalf("the mini runs %q (loaded %v)\n%s", m.current(), m.loaded(), out)
			}
			got := o.told()
			if len(got) != 2 || !strings.Contains(got[1], good+" is back and answers") || !strings.Contains(got[1], bad+" could not be held") || !strings.Contains(got[1], "the auto-deploy takes it again at its next run") {
				t.Errorf("\"Agents\" was told %q\n%s", got, out)
			}
			if holds := m.holds(); !strings.Contains(holds, noHold) {
				t.Errorf("--holds lists a hold that was not written:\n%s", holds)
			}
		})
	}
}

// Going back holds the version it leaves or does not go back: where the
// hold cannot be written it is refused before a job is drained.
func TestGoingBackIsRefusedWhereItsHoldCannotBeWritten(t *testing.T) {
	for _, c := range []struct {
		name string
		make func(m *mini, next string)
	}{
		{"a file is where the holds' folder goes", func(m *mini, _ string) { write(m.t, m.path("usr/local/lab/held-versions"), "in the way\n", 0o644) }},
		{"a folder has the hold's name", func(m *mini, next string) {
			if err := os.MkdirAll(m.path("usr/local/lab/held-versions/"+next), 0o755); err != nil {
				m.t.Fatal(err)
			}
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			m, o, _, old, next := twoDeployed(t)
			c.make(m, next)

			out := m.refused("deploy", "--rollback", old)

			if !strings.Contains(out, "a hold on "+next+" could not be written") || !strings.Contains(out, "nothing was changed") {
				t.Errorf("the refusal says:\n%s", out)
			}
			calls := m.calls()
			if m.current() != next || !m.loaded() || strings.Contains(calls, "launchctl boot") || strings.Contains(calls, "ops ") || len(o.told()) != 0 {
				t.Errorf("the mini runs %q (loaded %v); \"Agents\" told %q\n%s", m.current(), m.loaded(), o.told(), calls)
			}
			if exists(m.path("usr/local/lab/.deploying")) {
				t.Error("the Deploy's lock was left behind")
			}
		})
	}
}

// A hold that could be written as going back began and cannot be once the
// earlier version answers: going back is not done without it, and the
// version that ran runs again.
func TestGoingBackThatCannotWriteItsHoldAtTheEndLeavesThingsAsTheyWere(t *testing.T) {
	m, o, _, old, next := twoDeployed(t)
	write(t, m.bin+"/mv", `#!/bin/bash
[[ "$*" != *"/held-versions/"* ]] || { echo "mv: rename failed" >&2; exit 1; }
exec /bin/mv "$@"
`, 0o755)

	out := m.refused("deploy", "--rollback", old)

	if m.current() != next || !m.loaded() {
		t.Fatalf("the mini runs %q (loaded %v), not %s\n%s", m.current(), m.loaded(), next, out)
	}
	if !strings.Contains(out, next+" could not be held") || !strings.Contains(out, next+" is back and answers") {
		t.Errorf("no word of what happened:\n%s", out)
	}
	if got := m.builds(); fmt.Sprint(got) != fmt.Sprint([]string{old, next}) {
		t.Errorf("builds kept: %v", got)
	}
	if holds := m.holds(); !strings.Contains(holds, noHold) {
		t.Errorf("the holds after it:\n%s", holds)
	}
	if got := o.told(); len(got) != 2 || !strings.Contains(got[1], next+" is back and answers") {
		t.Errorf("\"Agents\" was told %q", got)
	}
	if got := m.sql("labd.db", "SELECT group_concat(what, ', ') FROM seen"); got != "before, after" {
		t.Errorf("labd.db holds %q\n%s", got, out)
	}
}

// A Deploy run from a newer build than the one it goes back to: that build's
// auto-deploy, from before versions were held, reads no hold, and "Agents"
// is told so instead of that it leaves the release alone.
func TestAFailedCheckOverABuildFromBeforeHoldsSaysItsAutoDeployReadsNone(t *testing.T) {
	m, k, r := deployed(t)
	o := m.ops()
	good, bad := "v0.2.0", "v0.2.1"
	bundle(t, k, filepath.Join(r.dir, good), good, true)
	bundle(t, k, filepath.Join(r.dir, bad), bad, false)
	m.ok("deploy", "--from", r.from(good), good)
	write(t, m.path("usr/local/lab/builds/"+good+"/scripts/mini/auto-deploy"), beforeHolds, 0o755)
	o.set(func(o *ops) { o.lines = nil })

	out := m.refused("deploy", "--from", r.from(bad), bad)

	got := o.told()
	if len(got) != 2 || !strings.Contains(got[1], bad+" is held, but "+good+" is from before versions were held: its own auto-deploy and Maintenance run read no hold, and take "+bad+" again when they next run. To keep "+good+", keep the auto-deploy stopped (a restart of the mini or the set-up starts it again): sudo launchctl bootout system/"+autoDeployLabel) || strings.Contains(got[1], "does not take it again") {
		t.Errorf("\"Agents\" was told %q\n%s", got, out)
	}
	if holds := m.holds(); !strings.Contains(holds, bad+" is held") {
		t.Errorf("the hold was not written all the same:\n%s", holds)
	}
}

// The day it is for: a release passed its check and is not wanted. The
// owner goes back, and the auto-deploy of the build that runs then, started
// as launchd starts it, leaves that release alone at each run and takes the
// one after it.
func TestAfterGoingBackTheAutoDeployLeavesTheReleaseAlone(t *testing.T) {
	need(t, "jq")
	m, _, _, old, next := twoDeployed(t)
	m.ships(old)
	m.ok("deploy", "--rollback", old)
	g := m.github(next)

	for range 2 {
		out := m.installed("auto-deploy")
		if lines(out) != 1 || !strings.Contains(out, next+" is the latest Lab release and is held since ") || !strings.Contains(out, ": a Deploy went back from it to "+old+". "+old+" stays.") {
			t.Errorf("the auto-deploy said:\n%s", out)
		}
	}
	if len(m.autoDeploys()) != 0 {
		t.Fatalf("the release the owner went back from was Deployed again: %v", m.autoDeploys())
	}

	g.set(func(g *github) { g.tag, g.etag = "v0.2.2", `W/"two"` })
	m.installed("auto-deploy")
	if !same(m.autoDeploys(), []string{"--if-newer v0.2.2"}) {
		t.Errorf("the release after it: Deployed %v", m.autoDeploys())
	}
}

// --if-newer is the Deploy the mini starts by itself: it takes no held
// version, and downloads nothing of one. The same Deploy by hand goes on,
// and the hold stays until it is cleared.
func TestADeployTheMiniStartsRefusesAHeldVersion(t *testing.T) {
	m, k, r := deployed(t)
	o := m.ops()
	good, next := "v0.2.0", "v0.2.1"
	bundle(t, k, filepath.Join(r.dir, good), good, true)
	bundle(t, k, filepath.Join(r.dir, next), next, true)
	m.ok("deploy", "--from", r.from(good), good)
	m.hold(next, "its Deploy failed its check")
	o.set(func(o *ops) { o.lines = nil })
	asked := r.asked()

	out := m.refused("deploy", "--if-newer", "--from", r.from(next), next)

	if !strings.Contains(out, next+" is held since 2026-01-02T03:04:05Z: its Deploy failed its check: nothing was changed (--if-newer)") || !strings.Contains(out, "--clear-hold "+next) {
		t.Errorf("the refusal says:\n%s", out)
	}
	if m.current() != good || !m.loaded() || r.asked() != asked || len(o.told()) != 0 {
		t.Errorf("the mini runs %q (loaded %v); the release's server was asked %d times; \"Agents\" told %q", m.current(), m.loaded(), r.asked()-asked, o.told())
	}

	m.ok("deploy", "--from", r.from(next), next)
	if m.current() != next || !m.loaded() {
		t.Errorf("by hand, the mini runs %q (loaded %v)", m.current(), m.loaded())
	}
	if holds := m.holds(); !strings.Contains(holds, next+" is held since 2026-01-02T03:04:05Z") {
		t.Errorf("the hold after a Deploy by hand:\n%s", holds)
	}
}

// A Deploy by hand that ends while the mini's own downloads the same
// release can hold it: the mini's own looks again once it holds the lock.
func TestADeployTheMiniStartsLooksForAHoldAgainOnceItHoldsTheLock(t *testing.T) {
	m, k, r := deployed(t)
	m.ops()
	good, bad := "v0.2.0", "v0.2.1"
	bundle(t, k, filepath.Join(r.dir, good), good, true)
	bundle(t, k, filepath.Join(r.dir, bad), bad, false)
	m.ok("deploy", "--from", r.from(good), good)
	curl, err := exec.LookPath("curl")
	if err != nil {
		t.Skip("no curl")
	}
	write(t, m.bin+"/curl", `#!/bin/bash
if [[ "$*" == *"/`+bad+`/"* && ! -f $STUB_STATE/raced ]]; then
  touch "$STUB_STATE/raced"
  `+filepath.Join(m.tree, "scripts", "mini", "deploy")+` --from `+r.from(bad)+` `+bad+` >/dev/null 2>&1
  [[ $? == 1 ]] || exit 9
  : > "$STUB_LOG"
fi
exec `+curl+` "$@"
`, 0o755)

	out := m.refused("deploy", "--if-newer", "--from", r.from(bad), bad)

	if !strings.Contains(out, bad+" was held while this Deploy downloaded it (since ") || !strings.Contains(out, "nothing was changed (--if-newer)") {
		t.Errorf("the refusal says:\n%s", out)
	}
	if calls := m.calls(); m.current() != good || !m.loaded() || strings.Contains(calls, "launchctl boot") || strings.Contains(calls, "ops POST /drain") {
		t.Errorf("the mini runs %q (loaded %v) after a second Deploy of a held release:\n%s", m.current(), m.loaded(), calls)
	}
	if exists(m.path("usr/local/lab/.deploying")) {
		t.Error("the Deploy's lock was left behind")
	}
}
