package jq_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/goccy/sheena/fs"
	"github.com/goccy/sheena/sh"
	"github.com/goccy/sheena/sh/jq"
)

func run(fsys fs.FS, stdin string, args ...string) (string, string, int) {
	var out, errb strings.Builder
	ec := &sh.ExecContext{
		Ctx:    context.Background(),
		Args:   append([]string{"jq"}, args...),
		Dir:    "/",
		Stdin:  strings.NewReader(stdin),
		Stdout: &out,
		Stderr: &errb,
		FS:     fsys,
	}
	err := jq.Jq.Run(ec)
	code := 0
	var ee *sh.ExitError
	if errors.As(err, &ee) {
		code = ee.Code
	} else if err != nil {
		code = 1
	}
	return out.String(), errb.String(), code
}

func TestJqName(t *testing.T) {
	if jq.Jq.Name() != "jq" {
		t.Fatalf("name = %q", jq.Jq.Name())
	}
}

func TestJqBasic(t *testing.T) {
	// Field access, pretty output.
	if out, _, _ := run(nil, `{"a":{"b":1}}`, ".a"); out != "{\n  \"b\": 1\n}\n" {
		t.Errorf("field = %q", out)
	}
	// Compact.
	if out, _, _ := run(nil, `{"a":1,"b":2}`, "-c", "."); out != `{"a":1,"b":2}`+"\n" {
		t.Errorf("compact = %q", out)
	}
	// Raw string.
	if out, _, _ := run(nil, `{"name":"bob"}`, "-r", ".name"); out != "bob\n" {
		t.Errorf("raw = %q", out)
	}
	// Array iteration produces multiple outputs.
	if out, _, _ := run(nil, `[1,2,3]`, "-c", ".[]"); out != "1\n2\n3\n" {
		t.Errorf("iterate = %q", out)
	}
	// Null input.
	if out, _, _ := run(nil, "", "-n", "1+2"); out != "3\n" {
		t.Errorf("null input = %q", out)
	}
	// Slurp: multiple inputs into an array, then length.
	if out, _, _ := run(nil, "1 2 3", "-s", "length"); out != "3\n" {
		t.Errorf("slurp = %q", out)
	}
}

func TestJqFile(t *testing.T) {
	fsys := fs.Mem().Seed(map[string]string{"/data.json": `{"items":["x","y"]}`})
	if out, _, _ := run(fsys, "", "-c", ".items", "data.json"); out != `["x","y"]`+"\n" {
		t.Errorf("file = %q", out)
	}
}

func TestJqErrors(t *testing.T) {
	if _, _, code := run(nil, "{}"); code != 2 {
		t.Error("jq no filter")
	}
	if _, _, code := run(nil, "{}", "-Z", "."); code != 2 {
		t.Error("jq bad option")
	}
	if _, _, code := run(nil, "{}", ".["); code != 3 {
		t.Error("jq parse error")
	}
	if _, _, code := run(nil, "not json", "."); code != 2 {
		t.Error("jq invalid input")
	}
	// Runtime error (indexing a number) → exit 5.
	if _, _, code := run(nil, "1", ".foo"); code != 5 {
		t.Error("jq runtime error")
	}
}
