package repotest

import (
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// The paths of the spec's repository table (section 11).
const present = `
cmd
internal
internal/reports
internal/web/templates
internal/web/static
internal/terms/terms.txt
builder
specs
tools
cli
schema
catalogue
installer
release
deploy
scripts/mini
scripts/cloud
scripts/cutover
scripts/boot-test
scripts/workflow
docs/adr
docs/acceptance
docs/spec
docs/history
GLOSSARY.md
LICENSE
THIRD_PARTY_NOTICES.md
AGENTS.md
scripts/ci-local
`

// Docker and Kubernetes went with the fork, maclab's single-page interface
// when every page got the one header, lab shell with the serial console,
// from internal/web the terms' text and the deletion link's pages when they
// got their own packages, and the Rails site with its parity gate once the
// gate was green (docs/acceptance/2026-12-19-parity-gate.md); the rest are
// the paths the two trees were joined under. The Rails site is named by its
// Gemfile: the folder itself may still be there, with what the site never
// tracked.
const gone = `
Dockerfile
.dockerignore
deploy/k8s
deploy/labd.service
.github/workflows/image.yml
.github/workflows/publish.yml
.github/scripts/image-smoke.sh
CONTEXT.md
docs/tickets
internal/web/static/index.html
internal/web/static/manifest.json
internal/web/static/vendor
internal/web/texts
internal/web/templates/reports/deletion.html
internal/web/templates/reports/deleted.html
cmd/lab/shell.go
scripts/fonts.py
.held
site/Gemfile
scripts/parity-gate
`

func TestLayout(t *testing.T) {
	top := root(t)
	for _, p := range lines(present) {
		if !exists(top, p) {
			t.Errorf("%s is missing", p)
		}
	}
	for _, p := range lines(gone) {
		if exists(top, p) {
			t.Errorf("%s is back", p)
		}
	}
}

// A checkout that ran the Rails site may still hold what the site never
// tracked: its bundle, logs, caches, keys. None of it is offered for a
// commit now; a folder named site anywhere else is none of it.
func TestWhatTheRailsSiteLeftBehindIsNotOfferedForACommit(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("needs git")
	}
	const elsewhere = "docs/site/index.html"
	left := []string{
		"site/.bundle/config",
		"site/vendor/bundle/ruby/gems.rb",
		"site/log/development.log",
		"site/tmp/pids/server.pid",
		"site/storage/development.sqlite3",
		"site/config/master.key",
		"site/config/credentials/production.key",
		"site/.env",
	}
	repo := t.TempDir()
	git(t, repo, "init", "--quiet")
	for _, name := range append([]string{elsewhere}, left...) {
		path := filepath.Join(repo, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("left\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(repo, ".gitignore"), []byte(read(t, root(t), ".gitignore")), 0o644); err != nil {
		t.Fatal(err)
	}
	offered := git(t, repo, "status", "--porcelain", "--untracked-files=all")
	for _, name := range left {
		if strings.Contains(offered, name) {
			t.Errorf("%s would be offered for a commit", name)
		}
	}
	if !strings.Contains(offered, "?? "+elsewhere) {
		t.Errorf("%s is not offered for a commit:\n%s", elsewhere, offered)
	}
}

func TestNoDockerFileAtTheRoot(t *testing.T) {
	top := root(t)
	entries, err := os.ReadDir(top)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		name := strings.ToLower(e.Name())
		if strings.Contains(name, "docker") || strings.HasPrefix(name, "compose.") || name == "containerfile" {
			t.Errorf("%s at the root: the lab ships no image", e.Name())
		}
	}
}

func TestThreeWorkflows(t *testing.T) {
	top := root(t)
	got, err := filepath.Glob(filepath.Join(top, ".github", "workflows", "*"))
	if err != nil {
		t.Fatal(err)
	}
	for i := range got {
		got[i] = filepath.Base(got[i])
	}
	sort.Strings(got)
	want := "catalogue-drift.yml release.yml tests.yml"
	if strings.Join(got, " ") != want {
		t.Errorf("workflows: %s, want %s", strings.Join(got, " "), want)
	}
}

func TestLicenceKeepsBothCopyrightLines(t *testing.T) {
	licence := read(t, root(t), "LICENSE")
	for _, line := range []string{
		"MIT License",
		"Copyright (c) 2026 Chris Kearney",
		"Copyright (c) 2026 Marcelo Alcantara and contributors",
	} {
		if !strings.Contains(licence, line+"\n") {
			t.Errorf("LICENSE lost %q", line)
		}
	}
}

func TestReadmeSaysWhereTheCodeBegan(t *testing.T) {
	if !strings.Contains(read(t, root(t), "README.md"), "The code began as [maclab](https://github.com/chriskearney/maclab)") {
		t.Error("README.md no longer says the code began as maclab")
	}
}
