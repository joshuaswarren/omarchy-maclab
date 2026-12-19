package repotest

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"
)

const testsWorkflow = ".github/workflows/tests.yml"

// testsWorkflowJobs is the tests workflow's jobs in its order, and each
// job's text by its id.
func testsWorkflowJobs(t *testing.T) (ids []string, text map[string]string) {
	t.Helper()
	_, jobs, ok := strings.Cut(read(t, root(t), testsWorkflow), "\njobs:\n")
	if !ok {
		t.Fatal("the tests workflow has no jobs")
	}
	text = map[string]string{}
	starts := regexp.MustCompile(`(?m)^  ([a-z][a-z0-9-]*):\n`).FindAllStringSubmatchIndex(jobs, -1)
	for i, m := range starts {
		end := len(jobs)
		if i+1 < len(starts) {
			end = starts[i+1][0]
		}
		id := jobs[m[2]:m[3]]
		ids = append(ids, id)
		text[id] = jobs[m[0]:end]
	}
	return ids, text
}

// CI result is the one check main requires of a pull request. It waits for
// every other job of the tests workflow and fails when one of them did: a
// job it does not wait for could fail and the pull request still merge.
func TestCIResultWaitsForEveryOtherJob(t *testing.T) {
	ids, text := testsWorkflowJobs(t)
	result := text["result"]
	if !strings.Contains(result, "    name: CI result\n") || !strings.Contains(result, "    if: always()\n") {
		t.Fatal("the tests workflow has no CI result job that runs whatever the others did")
	}
	needs := regexp.MustCompile(`(?m)^    needs: \[(.*)\]$`).FindStringSubmatch(result)
	if needs == nil {
		t.Fatal("CI result names no job it waits for")
	}
	var want []string
	for _, id := range ids {
		if id != "result" {
			want = append(want, id)
		}
	}
	got := strings.Split(needs[1], ", ")
	sort.Strings(got)
	sort.Strings(want)
	if strings.Join(got, " ") != strings.Join(want, " ") {
		t.Errorf("CI result waits for %q, and the workflow's other jobs are %q", got, want)
	}
	if !strings.Contains(result, "RESULTS: ${{ join(needs.*.result, ' ') }}") || !strings.Contains(result, "case \"$r\" in success|skipped) ;; *) exit 1 ;; esac") {
		t.Error("CI result does not fail when a job it waits for failed or was cancelled")
	}
}

// No workflow needs Ruby since the Rails site went.
func TestNoWorkflowNeedsRuby(t *testing.T) {
	top := root(t)
	workflows, err := filepath.Glob(filepath.Join(top, ".github", "workflows", "*"))
	if err != nil || len(workflows) == 0 {
		t.Fatalf("no workflows (%v)", err)
	}
	for _, path := range workflows {
		rel, _ := filepath.Rel(top, path)
		text := strings.ToLower(read(t, top, filepath.ToSlash(rel)))
		for _, gone := range []string{"ruby", "rails"} {
			if strings.Contains(text, gone) {
				t.Errorf("%s still says %q", rel, gone)
			}
		}
	}
}

// What the Rails site's job ran that outlives it, the import's reader
// against a real Postgres, has a job of its own. That test is skipped when
// no Postgres is named, and a skip passes: so the job asks for the line
// that says the test ran.
func TestTheImportsReaderMeetsARealPostgresInCI(t *testing.T) {
	top := root(t)
	const test = "TestTheReaderReadsARealPostgres"
	_, text := testsWorkflowJobs(t)
	for _, want := range []string{
		"    if: needs.changes.outputs.import == 'true'\n",
		"        image: postgres:",
		"          LAB_TEST_POSTGRES: postgres://",
		"-run '^" + test + "$' ./internal/oldsite/pg",
		"grep -q '^--- PASS: " + test + " '",
	} {
		if !strings.Contains(text["import"], want) {
			t.Errorf("the import's job lacks %q", want)
		}
	}
	if !strings.Contains(read(t, top, "internal/oldsite/pg/pg_test.go"), "\nfunc "+test+"(t *testing.T) {\n") {
		t.Errorf("internal/oldsite/pg has no %s for the job to run", test)
	}
	if !strings.Contains(read(t, top, "scripts/ci-local"), "-run '^"+test+"$' ./internal/oldsite/pg") {
		t.Errorf("scripts/ci-local does not run %s as the job does", test)
	}
}

// The import's step keeps what go test said by way of a pipe, and GitHub
// runs a step's lines with bash -e, under which a pipe ends as its last
// command did. So the step's lines are run here as GitHub runs them, with a
// stand-in for go: the step passes only when the test ran and passed.
func TestTheImportsStepPassesOnlyWhenItsTestRanAndPassed(t *testing.T) {
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("needs bash")
	}
	_, text := testsWorkflowJobs(t)
	if strings.Contains(text["import"], "shell:") {
		t.Fatal("the import's job names a shell, and this test runs its step under GitHub's own choice")
	}
	runs := regexp.MustCompile(`(?m)^        run: \|\n((?:          .*\n)+)`).FindAllStringSubmatch(text["import"], -1)
	if len(runs) != 1 {
		t.Fatalf("the import's job has %d steps of lines to run, want its one", len(runs))
	}
	dir := t.TempDir()
	step, said := filepath.Join(dir, "step"), filepath.Join(dir, "said")
	lines := regexp.MustCompile(`(?m)^          `).ReplaceAllString(runs[0][1], "")
	if err := os.WriteFile(step, []byte(lines), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "go"), []byte("#!/bin/sh\ncat \"$GO_SAYS\"\nexit \"$GO_ENDS\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	const (
		test = "TestTheReaderReadsARealPostgres"
		ran  = "=== RUN   " + test + "\n"
		pkg  = "\tgithub.com/omacom/omarchy-maclab/internal/oldsite/pg\t0.255s\n"
	)
	for _, c := range []struct {
		when, says string
		ends       int
		passes     bool
	}{
		{"the test ran and passed", ran + "--- PASS: " + test + " (0.09s)\nPASS\nok  " + pkg, 0, true},
		{"the test was skipped", ran + "    pg_test.go:479: no Postgres\n--- SKIP: " + test + " (0.00s)\nPASS\nok  " + pkg, 0, false},
		{"the test failed", ran + "    pg_test.go:497: the reader read 19 reports, want 20\n--- FAIL: " + test + " (0.09s)\nFAIL\nFAIL" + pkg + "FAIL\n", 1, false},
		{"the test passed and go test failed all the same", ran + "--- PASS: " + test + " (0.09s)\nFAIL\nFAIL" + pkg + "FAIL\n", 1, false},
	} {
		if err := os.WriteFile(said, []byte(c.says), 0o644); err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command("bash", "-e", step)
		cmd.Env = append(os.Environ(), "PATH="+dir+string(os.PathListSeparator)+os.Getenv("PATH"), "RUNNER_TEMP="+dir, "GO_SAYS="+said, "GO_ENDS="+strconv.Itoa(c.ends))
		out, err := cmd.CombinedOutput()
		if _, ended := err.(*exec.ExitError); err != nil && !ended {
			t.Fatal(err)
		}
		if passed := err == nil; passed != c.passes {
			t.Errorf("when %s, the step ended with status %d:\n%s", c.when, cmd.ProcessState.ExitCode(), out)
		}
	}
}

// The changes job hands the script's answers to GitHub by way of a pipe,
// and under bash -e a pipe ends as its last command did. A script that
// failed would leave no answer, every job that asks for one would be
// skipped, and a skip passes. So the step's lines are run here as GitHub
// runs them, with a stand-in for the script: the step fails when the script
// does.
func TestTheChangesStepFailsWhenItsScriptDoes(t *testing.T) {
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("needs bash")
	}
	_, text := testsWorkflowJobs(t)
	if strings.Contains(text["changes"], "shell:") {
		t.Fatal("the changes job names a shell, and this test runs its step under GitHub's own choice")
	}
	var lines string
	if m := regexp.MustCompile(`(?m)^        run: \|\n((?:          .*\n)+)`).FindAllStringSubmatch(text["changes"], -1); len(m) == 1 {
		lines = regexp.MustCompile(`(?m)^          `).ReplaceAllString(m[0][1], "")
	} else if m := regexp.MustCompile(`(?m)^        run: ([^|\n].*)\n`).FindAllStringSubmatch(text["changes"], -1); len(m) == 1 {
		lines = m[0][1] + "\n"
	} else {
		t.Fatal("the changes job does not have one step of lines to run")
	}
	if !strings.Contains(lines, ".github/scripts/changes ") || !strings.Contains(lines, `"$GITHUB_OUTPUT"`) {
		t.Fatalf("the changes job's step does not hand the script's answers to GitHub:\n%s", lines)
	}
	// GitHub puts its own values in before bash sees the lines.
	lines = regexp.MustCompile(`\$\{\{[^}]*\}\}`).ReplaceAllString(lines, "0000000")
	dir := t.TempDir()
	step, answers := filepath.Join(dir, "step"), filepath.Join(dir, "answers")
	if err := os.WriteFile(step, []byte(lines), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, ".github", "scripts"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".github", "scripts", "changes"), []byte("#!/bin/sh\nprintf '%s' \"$CHANGES_SAYS\"\nexit \"$CHANGES_ENDS\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		when, says string
		ends       int
		passes     bool
	}{
		{"the script answered", "go=true\nscripts=false\n", 0, true},
		{"the script failed with no answer", "", 128, false},
		{"the script failed after its first answer", "go=true\n", 1, false},
	} {
		if err := os.WriteFile(answers, nil, 0o644); err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command("bash", "-e", step)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GITHUB_OUTPUT="+answers, "CHANGES_SAYS="+c.says, "CHANGES_ENDS="+strconv.Itoa(c.ends))
		out, err := cmd.CombinedOutput()
		if _, ended := err.(*exec.ExitError); err != nil && !ended {
			t.Fatal(err)
		}
		if passed := err == nil; passed != c.passes {
			t.Errorf("when %s, the step ended with status %d:\n%s", c.when, cmd.ProcessState.ExitCode(), out)
		}
		if got := read(t, dir, "answers"); c.passes && got != c.says {
			t.Errorf("when %s, GitHub was handed %q, want %q", c.when, got, c.says)
		}
	}
}

// changes runs .github/scripts/changes in dir against base and returns the
// names it answered true for, in its order, and every name it answered.
func changes(t *testing.T, dir, base string) (needed string, names []string) {
	t.Helper()
	cmd := exec.Command("bash", filepath.Join(root(t), ".github", "scripts", "changes"), base)
	cmd.Dir = dir
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf(".github/scripts/changes: %v", err)
	}
	var trues []string
	for _, line := range strings.Fields(string(out)) {
		name, value, _ := strings.Cut(line, "=")
		names = append(names, name)
		switch value {
		case "true":
			trues = append(trues, name)
		case "false":
		default:
			t.Fatalf(".github/scripts/changes answered %q", line)
		}
	}
	return strings.Join(trues, " "), names
}

// .github/scripts/changes says which jobs a pull request's files need. A
// job that asks for an answer the script does not give gets nothing and is
// skipped, and a skip passes: so the workflow asks for exactly the answers
// the script gives, and with no base, as on main, every answer is true.
func TestTheWorkflowAsksChangesOnlyForWhatItAnswers(t *testing.T) {
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("needs bash")
	}
	needed, answered := changes(t, t.TempDir(), "")
	if needed != strings.Join(answered, " ") || len(answered) == 0 {
		t.Errorf("with no base the script answers true for %q of %q", needed, answered)
	}
	workflow := read(t, root(t), testsWorkflow)
	asked := map[string]bool{}
	for _, m := range regexp.MustCompile(`needs\.changes\.outputs\.([a-z]+)`).FindAllStringSubmatch(workflow, -1) {
		asked[m[1]] = true
	}
	passedOn := map[string]bool{}
	for _, m := range regexp.MustCompile(`(?m)^      ([a-z]+): \$\{\{ steps\.changes\.outputs\.([a-z]+) \}\}$`).FindAllStringSubmatch(workflow, -1) {
		if m[1] != m[2] {
			t.Errorf("the changes job passes on %s as %s", m[2], m[1])
		}
		passedOn[m[1]] = true
	}
	for _, name := range answered {
		if !asked[name] || !passedOn[name] {
			t.Errorf("the script answers %s: asked for by a job %v, passed on by the changes job %v", name, asked[name], passedOn[name])
		}
		delete(asked, name)
		delete(passedOn, name)
	}
	for name := range asked {
		t.Errorf("a job asks for %s, which the script does not answer", name)
	}
	for name := range passedOn {
		t.Errorf("the changes job passes on %s, which the script does not answer", name)
	}
}

// With a base, as in a pull request, a change runs what its files can break
// and no more: the import's real Postgres only for the import's reader, the
// golden reports its corpus is made of, the modules or the workflow.
func TestAPullRequestRunsWhatItsFilesCanBreak(t *testing.T) {
	for _, tool := range []string{"git", "bash"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("needs %s", tool)
		}
	}
	repo := t.TempDir()
	git(t, repo, "init", "--quiet")
	git(t, repo, "commit", "--quiet", "--allow-empty", "-m", "the base")
	for _, c := range []struct{ file, needs string }{
		{"internal/server/server.go", "go"},
		{"internal/oldsite/pg/pg.go", "go import"},
		{"internal/oldsite/oldsitetest/oldsitetest.go", "go import"},
		{"schema/golden/production/reports.json", "go import"},
		{"go.sum", "go scripts import"},
		{".github/workflows/tests.yml", "go scripts import"},
		{"cmd/labd/import.go", "go scripts"},
		{"scripts/mini/deploy", "go scripts"},
		{"cli/omarchy_m_test/network.py", "cli"},
		{"docs/spec/spec.md", ""},
		{"README.md", ""},
	} {
		base := git(t, repo, "rev-parse", "HEAD")
		path := filepath.Join(repo, filepath.FromSlash(c.file))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("changed\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		git(t, repo, "add", c.file)
		git(t, repo, "commit", "--quiet", "-m", c.file)
		if needed, _ := changes(t, repo, base); needed != c.needs {
			t.Errorf("a change to %s needs %q, want %q", c.file, needed, c.needs)
		}
	}
}

// scripts/ci-local runs what the workflow runs: it has no step for the
// Rails site any more, and one for the import, which it skips, saying what
// it needs, where no Postgres is named.
func TestTheLocalRunHasAStepForTheImportAndNoneForRails(t *testing.T) {
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("needs bash")
	}
	top := root(t)
	local := func(step string) (said string, status int) {
		cmd := exec.Command("bash", filepath.Join(top, "scripts", "ci-local"), step)
		for _, v := range os.Environ() {
			if !strings.HasPrefix(v, "LAB_TEST_POSTGRES=") {
				cmd.Env = append(cmd.Env, v)
			}
		}
		out, err := cmd.CombinedOutput()
		if _, ended := err.(*exec.ExitError); err != nil && !ended {
			t.Fatal(err)
		}
		return string(out), cmd.ProcessState.ExitCode()
	}
	if said, status := local("site"); status != 2 || !strings.Contains(said, "unknown step: site") {
		t.Errorf("scripts/ci-local site ended with status %d and said:\n%s", status, said)
	}
	said, status := local("import")
	if status != 0 || !regexp.MustCompile(`(?m)^skip  import .*LAB_TEST_POSTGRES`).MatchString(said) || !strings.Contains(said, "ci-local: 0 passed, 1 skipped") {
		t.Errorf("scripts/ci-local import, with no Postgres named, ended with status %d and said:\n%s", status, said)
	}
}

// The Postgres a developer names is the import's step's alone, as only the
// import's job has one in the workflow. The steps run side by side and the
// test makes its tables anew: two runs of it in one database break each
// other.
func TestTheLocalRunGivesThePostgresToTheImportsStepAlone(t *testing.T) {
	var unit []string
	for _, line := range strings.Split(read(t, root(t), "scripts/ci-local"), "\n") {
		if strings.Contains(line, "$(.github/scripts/go-packages unit)") {
			unit = append(unit, line)
		}
	}
	if len(unit) != 1 || !strings.Contains(unit[0], " env -u LAB_TEST_POSTGRES go test ") {
		t.Errorf("scripts/ci-local tests the packages, the import's reader among them, with the Postgres still named: %q", unit)
	}
}
