package repotest

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

const fakeCurl = `#!/bin/bash
echo "curl $*" >> "$FAKE/log"
out="" post=0 url="" code=0
while (( $# )); do
  case "$1" in
    -o) out="$2"; shift ;;
    -X) [[ $2 == POST ]] && post=1; shift ;;
    -H|--data-urlencode) shift ;;
    -w) code=1; shift ;;
    -*) ;;
    *) url="$1" ;;
  esac
  shift
done
say() { [[ -z $out || $out == /dev/null ]] || echo "$1" > "$out"; }
if [[ $url == */install ]]; then
  cat "$FAKE/install"
elif (( post )); then
  [[ $FAKE_MODE != nothing-works ]] || exit 22
  [[ $FAKE_MODE != older-labd || $url != */deletion ]] || exit 22
  say "<h1>Report deleted</h1>"
elif (( code )); then
  printf 404
elif [[ $url != *token=* && $FAKE_MODE != ok && $FAKE_MODE != older-labd ]]; then
  exit 22
else
  say page
fi
`

const fakeInstall = `mkdir -p "$HOME/.local/bin" "$HOME/.local/share/omarchy-m-test"
ln -s "$FAKE_REPO/cli/omarchy_m_test" "$HOME/.local/share/omarchy-m-test/omarchy_m_test"
cp "$FAKE/cli" "$HOME/.local/bin/omarchy-m-test"
`

const fakeTool = `#!/bin/bash
case "$1" in
  --version) echo "omarchy-m-test 0.2.0" ;;
  --dry-run) echo "omarchy-m-test only runs on Apple Silicon Macs"; exit 2 ;;
  --upload)
    if [[ -e "$FAKE/uploaded" ]]; then
      echo "Already uploaded. Your report: https://lab.test/reports/abc"
    else
      touch "$FAKE/uploaded"
      echo "Uploaded. Your report: https://lab.test/reports/abc"
      echo "Keep this link to delete it later: https://lab.test/reports/abc/deletion?token=s3cret"
    fi ;;
esac
`

// smoke runs release/smoke.sh against a lab that is a curl and an
// omarchy-m-test of the test's own, and returns its exit status, what it
// said and each curl it ran.
func smoke(t *testing.T, mode string) (status int, said string, curls []string) {
	t.Helper()
	for _, tool := range []string{"bash", "python3", "ssh-keygen"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skip("needs " + tool)
		}
	}
	fake := t.TempDir()
	bin := filepath.Join(fake, "bin")
	if err := os.Mkdir(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	for path, text := range map[string]string{filepath.Join(bin, "curl"): fakeCurl, filepath.Join(fake, "install"): fakeInstall, filepath.Join(fake, "cli"): fakeTool} {
		if err := os.WriteFile(path, []byte(text), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	top := root(t)
	cmd := exec.Command("bash", filepath.Join(top, "release", "smoke.sh"))
	cmd.Env = append(os.Environ(), "PATH="+bin+":"+os.Getenv("PATH"), "SITE=https://lab.test", "FAKE="+fake, "FAKE_REPO="+top, "FAKE_MODE="+mode, "TMPDIR="+t.TempDir())
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	err := cmd.Run()
	if exit, ok := err.(*exec.ExitError); ok {
		status = exit.ExitCode()
	} else if err != nil {
		t.Fatal(err)
	}
	log, _ := os.ReadFile(filepath.Join(fake, "log"))
	return status, out.String(), strings.Split(strings.TrimSpace(string(log)), "\n")
}

func confirmations(curls []string) (sent []string) {
	for _, c := range curls {
		if strings.Contains(c, "-X POST") {
			sent = append(sent, c)
		}
	}
	return sent
}

// The smoke test sends the confirmation as a browser sends the page's form:
// to the deletion address, the link's secret in the body and not in the
// address. The page sends no referrer, so the Origin is null and
// Sec-Fetch-Site says the form is the lab's own.
func TestTheSmokeTestConfirmsADeletionAsABrowserDoes(t *testing.T) {
	status, said, curls := smoke(t, "ok")
	if status != 0 || !strings.Contains(said, "smoke ok") {
		t.Fatalf("the smoke test against a lab that works: exit %d\n%s", status, said)
	}
	sent := confirmations(curls)
	if len(sent) != 1 {
		t.Fatalf("confirmations sent: %q", sent)
	}
	for _, want := range []string{"-X POST https://lab.test/reports/abc/deletion ", "-H Origin: null", "-H Sec-Fetch-Site: same-origin", "--data-urlencode token=s3cret "} {
		if !strings.Contains(sent[0]+" ", want) {
			t.Errorf("the confirmation lacks %q: %s", want, sent[0])
		}
	}
	if strings.Contains(sent[0], "?") || strings.Count(sent[0], "s3cret") != 1 || strings.Contains(sent[0], "_method") {
		t.Errorf("the confirmation carries the secret in its address, or a field the page's form has not: %s", sent[0])
	}
}

// A smoke test that fails after its upload leaves no report on the lab: it
// deletes the report on its way out, and says the deletion link when even
// that fails.
func TestAFailedSmokeTestDeletesItsReport(t *testing.T) {
	const link = "https://lab.test/reports/abc/deletion?token=s3cret"
	status, said, curls := smoke(t, "page-down")
	if status == 0 || !strings.Contains(said, "FAIL: report page not reachable") {
		t.Fatalf("the smoke test against a lab whose report page is down: exit %d\n%s", status, said)
	}
	if sent := confirmations(curls); len(sent) != 1 || !strings.Contains(sent[0], "--data-urlencode token=s3cret") || !strings.Contains(sent[0], "-X POST https://lab.test/reports/abc/deletion ") {
		t.Fatalf("the failed run sent these confirmations: %q\n%s", sent, said)
	}
	if strings.Contains(said, link) {
		t.Errorf("a run that deleted its report still says the link:\n%s", said)
	}

	status, said, curls = smoke(t, "nothing-works")
	if status == 0 || len(confirmations(curls)) != 2 {
		t.Fatalf("the smoke test against a lab that fails and deletes nothing: exit %d, confirmations %q\n%s", status, confirmations(curls), said)
	}
	if !strings.Contains(said, link) {
		t.Errorf("the report is left on the lab and its deletion link is not said:\n%s", said)
	}
}

// A lab whose labd is a release older takes the form only where its page
// sends it, at the report's own address, and answers 405 at the deletion
// address. The smoke test fails against it, as it must, and still leaves no
// report there: on its way out it sends the form that way too.
func TestAFailedSmokeTestDeletesItsReportOnAnOlderLabToo(t *testing.T) {
	status, said, curls := smoke(t, "older-labd")
	if status == 0 || strings.Contains(said, "smoke ok") {
		t.Fatalf("the smoke test passed against a lab that refuses the form at the deletion address: exit %d\n%s", status, said)
	}
	sent := confirmations(curls)
	if len(sent) < 2 || !strings.Contains(sent[0], "-X POST https://lab.test/reports/abc/deletion ") || !strings.Contains(sent[0], "/deleted.html ") {
		t.Fatalf("the run did not first send the form as the page does, and then again on its way out: %q\n%s", sent, said)
	}
	last := sent[len(sent)-1] + " "
	for _, want := range []string{"-X POST https://lab.test/reports/abc ", "-H Origin: null", "-H Sec-Fetch-Site: same-origin", "--data-urlencode _method=delete ", "--data-urlencode token=s3cret "} {
		if !strings.Contains(last, want) {
			t.Errorf("the last confirmation lacks %q: %q", want, sent)
		}
	}
	if strings.Contains(said, "still on") || strings.Contains(said, "s3cret") {
		t.Errorf("the report is left on the lab, or the run says its deletion link:\n%s", said)
	}
}

// The local smoke run says nothing leaves the machine: the CLI it installs
// must not ask GitHub for its latest version. Every smoke run there goes
// through a proxy that answers nothing, and the lab on the loopback is
// reached directly.
func TestTheLocalSmokeRunsCLIAsksNoUpdate(t *testing.T) {
	text := read(t, root(t), "release/smoke-local.sh")
	runs := regexp.MustCompile(`(?m)^.*"\$repo/release/smoke\.sh".*$`).FindAllString(text, -1)
	if len(runs) != 2 {
		t.Fatalf("release/smoke-local.sh runs smoke.sh %d times, want 2: %q", len(runs), runs)
	}
	for _, line := range runs {
		if !strings.HasPrefix(line, "offline ") {
			t.Errorf("release/smoke-local.sh runs smoke.sh with the way to GitHub open: %s", line)
		}
	}
	if !strings.Contains(text, `offline() { https_proxy=http://127.0.0.1:1 HTTPS_PROXY=http://127.0.0.1:1 no_proxy=127.0.0.1,localhost NO_PROXY=127.0.0.1,localhost "$@"; }`) {
		t.Error("release/smoke-local.sh has no offline helper that closes https and keeps the loopback")
	}
}
