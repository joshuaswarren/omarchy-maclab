package repotest

import (
	"strings"
	"testing"
)

// labd's page layer is internal/web and the pages internal/server serves
// with it, and it goes when the lab's web replaces it (ADR 0007). What Macs
// and old links depend on has its own packages: they take nothing from
// either, their tests included, so that the page layer can go alone.
func TestWhatOutlivesThePageLayerTakesNothingFromIt(t *testing.T) {
	packages := goPackages(t)
	layer := map[string]bool{"internal/web": true, "internal/server": true}
	var reaches func(dir string, seen map[string]bool) string
	reaches = func(dir string, seen map[string]bool) string {
		p := packages[dir]
		if p == nil || seen[dir] {
			return ""
		}
		seen[dir] = true
		for _, imports := range []map[string]bool{p.imports, p.testImports} {
			for name := range imports {
				rest, ok := strings.CutPrefix(name, module+"/")
				if !ok {
					continue
				}
				if layer[rest] {
					return rest
				}
				if through := reaches(rest, seen); through != "" {
					return through
				}
			}
		}
		return ""
	}
	for _, dir := range []string{"internal/roles", "internal/terms", "internal/linkpages"} {
		if packages[dir] == nil {
			t.Errorf("%s is missing", dir)
		} else if through := reaches(dir, map[string]bool{}); through != "" {
			t.Errorf("%s takes from %s, which goes with the page layer", dir, through)
		}
	}
}
