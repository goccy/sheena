package sheena_test

import (
	"os/exec"
	"strings"
	"testing"
)

// TestDependencyIsolation guards the sub-package isolation: commands backed by a
// heavy dependency live in their own package, so that dependency must not appear
// in the dependency graph of the core packages. This keeps binaries that do not
// use those commands from compiling or linking the dependency (verified for
// go-python earlier: importing it but not using it lets DCE strip ~28 MB, but a
// separate package keeps it out of the build entirely).
func TestDependencyIsolation(t *testing.T) {
	// Heavy dependencies live in their own sub-packages, so they must not appear
	// in the dependency graph of the core or the shell.
	heavy := []string{"goawk", "gojq", "go-yaml", "modernc.org/sqlite", "html-to-markdown", "pythonwasm2go", "spidermonkeywasm2go"}
	for _, pkg := range []string{"github.com/goccy/sheena", "github.com/goccy/sheena/sh"} {
		graph := deps(t, pkg)
		for _, banned := range heavy {
			if strings.Contains(graph, banned) {
				t.Errorf("%s must not depend on %q, but it does", pkg, banned)
			}
		}
	}

	// Sanity checks: each sub-package really does pull in its dependency, so the
	// guard above is meaningful.
	for _, c := range []struct{ pkg, dep string }{
		{"github.com/goccy/sheena/sh/awk", "goawk"},
		{"github.com/goccy/sheena/sh/jq", "gojq"},
		{"github.com/goccy/sheena/sh/yq", "go-yaml"},
		{"github.com/goccy/sheena/sh/sqlite", "modernc.org/sqlite"},
		{"github.com/goccy/sheena/sh/htmlmd", "html-to-markdown"},
		{"github.com/goccy/sheena/sh/python", "pythonwasm2go"},
		{"github.com/goccy/sheena/sh/js", "spidermonkeywasm2go"},
	} {
		if !strings.Contains(deps(t, c.pkg), c.dep) {
			t.Errorf("%s should depend on %q", c.pkg, c.dep)
		}
	}
}

func deps(t *testing.T, pkg string) string {
	t.Helper()
	out, err := exec.CommandContext(t.Context(), "go", "list", "-deps", pkg).CombinedOutput()
	if err != nil {
		t.Fatalf("go list -deps %s: %v\n%s", pkg, err, out)
	}
	return string(out)
}
