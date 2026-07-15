package yq_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/goccy/sheena/fs"
	"github.com/goccy/sheena/sh"
	"github.com/goccy/sheena/sh/yq"
)

func run(fsys fs.FS, stdin string, args ...string) (string, string, int) {
	var out, errb strings.Builder
	ec := &sh.ExecContext{
		Ctx:    context.Background(),
		Args:   append([]string{"yq"}, args...),
		Dir:    "/",
		Stdin:  strings.NewReader(stdin),
		Stdout: &out,
		Stderr: &errb,
		FS:     fsys,
	}
	err := yq.Yq.Run(ec)
	code := 0
	var ee *sh.ExitError
	if errors.As(err, &ee) {
		code = ee.Code
	} else if err != nil {
		code = 1
	}
	return out.String(), errb.String(), code
}

func TestYqName(t *testing.T) {
	if yq.Yq.Name() != "yq" {
		t.Fatalf("name = %q", yq.Yq.Name())
	}
}

func TestYqBasic(t *testing.T) {
	doc := "name: bob\nage: 30\ntags:\n  - a\n  - b\n"
	// Scalar field → YAML output.
	if out, _, _ := run(nil, doc, ".name"); strings.TrimSpace(out) != "bob" {
		t.Errorf("field = %q", out)
	}
	// JSON output of a sub-tree.
	if out, _, _ := run(nil, doc, "-j", ".tags"); out != "[\n  \"a\",\n  \"b\"\n]\n" {
		t.Errorf("json = %q", out)
	}
	// Mapping output as YAML.
	out, _, _ := run(nil, doc, "{name}")
	if !strings.Contains(out, "name: bob") {
		t.Errorf("map yaml = %q", out)
	}
}

func TestYqFileAndMultiDoc(t *testing.T) {
	fsys := fs.Mem().Seed(map[string]string{"/c.yaml": "port: 8080\n"})
	if out, _, _ := run(fsys, "", ".port", "c.yaml"); strings.TrimSpace(out) != "8080" {
		t.Errorf("file = %q", out)
	}
	// Multiple YAML documents.
	multi := "a: 1\n---\na: 2\n"
	if out, _, _ := run(nil, multi, "-j", ".a"); out != "1\n2\n" {
		t.Errorf("multidoc = %q", out)
	}
}

func TestYqErrors(t *testing.T) {
	if _, _, code := run(nil, "a: 1"); code != 2 {
		t.Error("yq no expression")
	}
	if _, _, code := run(nil, "a: 1", "-Z", "."); code != 2 {
		t.Error("yq bad option")
	}
	if _, _, code := run(nil, "a: 1", ".["); code != 3 {
		t.Error("yq parse error")
	}
	if _, _, code := run(nil, "a: [1, 2", "."); code != 2 {
		t.Error("yq invalid yaml")
	}
	if _, _, code := run(nil, "1", ".foo"); code != 5 {
		t.Error("yq runtime error")
	}
}
