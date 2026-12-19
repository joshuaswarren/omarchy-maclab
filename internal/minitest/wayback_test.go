package minitest

import (
	"bytes"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"syscall"
	"testing"
	"time"
)

// breakTheSwitch makes the copy of tag's LaunchDaemon file fail, as on a
// full disk: by then labd is stopped and the mini points at tag.
func (m *mini) breakTheSwitch(tag string) {
	m.t.Helper()
	write(m.t, m.bin+"/cp", `#!/bin/bash
if [[ "$*" == *"/`+tag+`/deploy/`+labdLabel+`.plist "* ]]; then
  echo "cp: No space left on device" >&2
  exit 1
fi
exec /bin/cp "$@"
`, 0o755)
}

func TestADeployThatBreaksPartWayPutsThePreviousBuildBack(t *testing.T) {
	m, k, r := deployed(t)
	good, next := "v0.2.0-rc.1", "v0.2.0-rc.2"
	bundle(t, k, filepath.Join(r.dir, good), good, true)
	bundle(t, k, filepath.Join(r.dir, next), next, true)
	m.ok("deploy", "--from", r.from(good), good)
	m.breakTheSwitch(next)

	out := m.refused("deploy", "--from", r.from(next), next)

	if m.current() != good || !m.loaded() {
		t.Fatalf("the mini runs %q, labd loaded %v: the lab is Dark\n%s", m.current(), m.loaded(), out)
	}
	if got := read(t, m.path("Library/LaunchDaemons/"+labdLabel+".plist")); !strings.Contains(got, good) {
		t.Errorf("labd's LaunchDaemon file is not the previous build's: %q", got)
	}
	if !reflect.DeepEqual(m.builds(), []string{good}) {
		t.Errorf("builds kept: %v", m.builds())
	}
	if !strings.Contains(out, "stopped part-way") || !strings.Contains(out, good+" is back and answers") {
		t.Errorf("no word of what happened:\n%s", out)
	}
	if out, code := m.run("deploy", "--from", r.from(good), good); code != 0 || !strings.Contains(out, "already") {
		t.Errorf("the build put back does not answer: exit %d\n%s", code, out)
	}
}

func TestAFirstDeployThatBreaksPartWayLeavesLabdStopped(t *testing.T) {
	m, k, r := deployed(t)
	tag := "v0.2.0-rc.1"
	bundle(t, k, filepath.Join(r.dir, tag), tag, true)
	m.breakTheSwitch(tag)

	out := m.refused("deploy", "--from", r.from(tag), tag)

	if m.current() != "" || len(m.builds()) != 0 || m.loaded() {
		t.Errorf("left behind: current %q, builds %v, labd loaded %v\n%s", m.current(), m.builds(), m.loaded(), out)
	}
	if exists(m.path("usr/local/lab/.deploying")) {
		t.Error("the Deploy's lock was left behind")
	}
}

// A Deploy that is cut off while it waits for the new build's answer (the
// owner's terminal closes) goes back too.
func TestADeployCutOffAfterTheSwitchPutsThePreviousBuildBack(t *testing.T) {
	m, k, r := deployed(t)
	good, bad := "v0.2.0-rc.1", "v0.2.0-rc.2"
	bundle(t, k, filepath.Join(r.dir, good), good, true)
	bundle(t, k, filepath.Join(r.dir, bad), bad, false)
	m.ok("deploy", "--from", r.from(good), good)

	var out bytes.Buffer
	cmd := exec.Command(filepath.Join(m.tree, "scripts", "mini", "deploy"), "--from", r.from(bad), bad)
	cmd.Env = append(append([]string{}, m.env...), "LAB_VERIFY_TRIES=120")
	cmd.Dir = filepath.Dir(m.tree)
	cmd.Stdout, cmd.Stderr = &out, &out
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	// Cut off as soon as it switched: a signal taken around labd's start is
	// the one bash alone did not turn into the way back.
	for end := time.Now().Add(30 * time.Second); m.current() != bad || !m.loaded(); time.Sleep(time.Millisecond) {
		if time.Now().After(end) {
			cmd.Process.Kill()
			t.Fatalf("the Deploy never switched\n%s", out.String())
		}
	}
	cmd.Process.Signal(syscall.SIGTERM)
	if err := cmd.Wait(); err == nil {
		t.Errorf("a Deploy cut off ended well\n%s", out.String())
	}

	if m.current() != good || !m.loaded() {
		t.Fatalf("the mini runs %q (loaded: %v), not %s\n%s", m.current(), m.loaded(), good, out.String())
	}
	if !reflect.DeepEqual(m.builds(), []string{good}) {
		t.Errorf("builds kept: %v", m.builds())
	}
	if !strings.Contains(out.String(), good+" is back") {
		t.Errorf("no word that %s is back:\n%s", good, out.String())
	}
	// Cut off is not a failed check: the release is not held.
	if holds := m.holds(); !strings.Contains(holds, noHold) {
		t.Errorf("a Deploy cut off left a hold:\n%s", holds)
	}
}

// waitsThere is shell for a stub: it says the Deploy has come there, and
// waits to be let on.
const waitsThere = `touch "$STUB_STATE/there"; while [[ ! -e $STUB_STATE/go-on ]]; do /bin/sleep 0.01; done`

// stoppedThere runs a Deploy, sends it a stop (a kill, the owner's terminal
// closing) once a stub made of waitsThere says it has come there, and lets
// it go on. It returns what the Deploy printed and its exit status.
func (m *mini) stoppedThere(args ...string) (string, int) {
	m.t.Helper()
	state := filepath.Join(filepath.Dir(m.root), "state")
	var out bytes.Buffer
	cmd := exec.Command(filepath.Join(m.tree, "scripts", "mini", "deploy"), args...)
	cmd.Env = m.env
	cmd.Dir = filepath.Dir(m.tree)
	cmd.Stdout, cmd.Stderr = &out, &out
	if err := cmd.Start(); err != nil {
		m.t.Fatal(err)
	}
	for end := time.Now().Add(30 * time.Second); !exists(filepath.Join(state, "there")); time.Sleep(time.Millisecond) {
		if time.Now().After(end) {
			cmd.Process.Kill()
			m.t.Fatalf("the Deploy never came there\n%s", out.String())
		}
	}
	cmd.Process.Signal(syscall.SIGTERM)
	write(m.t, filepath.Join(state, "go-on"), "", 0o644)
	cmd.Wait()
	return out.String(), cmd.ProcessState.ExitCode()
}

// A Deploy that failed its check and is cut off while it goes back does not
// leave the mini half-way: the way back runs to its end, and says so.
func TestAStopDuringTheWayBackDoesNotCutItShort(t *testing.T) {
	m, k, r := deployed(t)
	o := m.ops()
	good, bad := "v0.2.0", "v0.2.1"
	bundle(t, k, filepath.Join(r.dir, good), good, true)
	bundle(t, k, filepath.Join(r.dir, bad), bad, false)
	m.ok("deploy", "--from", r.from(good), good)
	o.set(func(o *ops) { o.lines = nil })
	// The previous build's LaunchDaemon file is copied again only on the
	// way back.
	m.onSwitch(good, waitsThere)

	out, code := m.stoppedThere("--from", r.from(bad), bad)

	if code != 1 || m.current() != good || !m.loaded() {
		t.Fatalf("exit %d; the mini runs %q (loaded %v), not %s\n%s", code, m.current(), m.loaded(), good, out)
	}
	got := o.told()
	if len(got) != 2 || !strings.Contains(got[1], "failed its check: "+good+" is back and answers") || !strings.Contains(got[1], bad+" is held") {
		t.Errorf("\"Agents\" was told %q\n%s", got, out)
	}
	if holds := m.holds(); !strings.Contains(holds, bad+" is held") {
		t.Errorf("the holds after it:\n%s", holds)
	}
	if exists(m.path("usr/local/lab/.deploying")) {
		t.Error("the Deploy's lock was left behind")
	}
}

// A Deploy cut off once the new build answers is done all the same: the
// build that runs is not removed, and "Agents" is told it is Deployed.
func TestAStopAfterTheNewBuildAnswersDoesNotUndoTheDeploy(t *testing.T) {
	m, k, r := deployed(t)
	o := m.ops()
	good, next := "v0.2.0", "v0.2.1"
	bundle(t, k, filepath.Join(r.dir, good), good, true)
	bundle(t, k, filepath.Join(r.dir, next), next, true)
	m.ok("deploy", "--from", r.from(good), good)
	o.set(func(o *ops) { o.lines = nil })
	// The builds are listed by age once the new one answers, to remove the
	// oldest.
	write(t, m.bin+"/ls", `#!/bin/bash
if [[ "$*" == "-1t "*"/usr/local/lab/builds" ]]; then
  `+waitsThere+`
fi
exec /bin/ls "$@"
`, 0o755)

	out, code := m.stoppedThere("--from", r.from(next), next)

	if code != 0 || m.current() != next || !m.loaded() {
		t.Fatalf("exit %d; the mini runs %q (loaded %v), not %s\n%s", code, m.current(), m.loaded(), next, out)
	}
	if !reflect.DeepEqual(m.builds(), []string{good, next}) {
		t.Errorf("builds kept: %v", m.builds())
	}
	got := o.told()
	if len(got) != 2 || !strings.Contains(got[1], "Deployed "+next+" on the mini") {
		t.Errorf("\"Agents\" was told %q\n%s", got, out)
	}
}
