package js_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/goccy/sheena/fs"
	"github.com/goccy/sheena/sh"
	"github.com/goccy/sheena/sh/js"
)

func run(fsys fs.FS, mem int64, stdin string, args ...string) (string, string, int) {
	if fsys == nil {
		fsys = fs.Mem()
	}
	return runCtx(context.Background(), fsys, mem, stdin, args...)
}

func runCtx(ctx context.Context, fsys fs.FS, mem int64, stdin string, args ...string) (string, string, int) {
	var out, errb strings.Builder
	ec := &sh.ExecContext{
		Ctx:            ctx,
		Args:           append([]string{"js"}, args...),
		Dir:            "/",
		Stdin:          strings.NewReader(stdin),
		Stdout:         &out,
		Stderr:         &errb,
		FS:             fsys,
		MaxMemoryBytes: mem,
	}
	err := js.JS.Run(ec)
	code := 0
	var ee *sh.ExitError
	if errors.As(err, &ee) {
		code = ee.Code
	} else if err != nil {
		code = 1
	}
	return out.String(), errb.String(), code
}

func TestName(t *testing.T) {
	if js.JS.Name() != "js" {
		t.Fatalf("name = %q", js.JS.Name())
	}
}

func TestSourceModes(t *testing.T) {
	fsys := fs.Mem().Seed(map[string]string{"/hello.js": "print('from file')"})
	if out, e, c := run(fsys, 0, "", "-e", "print(6*7)"); c != 0 || strings.TrimSpace(out) != "42" {
		t.Errorf("-e: out=%q err=%q code=%d", out, e, c)
	}
	if out, _, c := run(fsys, 0, "", "hello.js"); c != 0 || !strings.Contains(out, "from file") {
		t.Errorf("file: out=%q code=%d", out, c)
	}
	if out, _, c := run(nil, 0, "console.log('from stdin')"); c != 0 || !strings.Contains(out, "from stdin") {
		t.Errorf("stdin: out=%q code=%d", out, c)
	}
}

func TestConsoleAndComputation(t *testing.T) {
	src := "const xs=[1,2,3].map(x=>x*2); console.log(xs.join(',')); console.error('a warning')"
	out, errb, code := run(nil, 0, "", "-e", src)
	if code != 0 {
		t.Fatalf("code=%d err=%q", code, errb)
	}
	if strings.TrimSpace(out) != "2,4,6" {
		t.Errorf("stdout = %q", out)
	}
	if !strings.Contains(errb, "a warning") {
		t.Errorf("console.error should reach stderr, got %q", errb)
	}
}

func TestException(t *testing.T) {
	out, errb, code := run(nil, 0, "", "-e", "throw new Error('boom')")
	if code != 1 {
		t.Errorf("exception should exit 1, got %d", code)
	}
	if out != "" {
		t.Errorf("stdout should be empty, got %q", out)
	}
	if !strings.Contains(errb, "boom") {
		t.Errorf("stderr should mention the error, got %q", errb)
	}
}

func TestSyntaxError(t *testing.T) {
	_, errb, code := run(nil, 0, "", "-e", "function (")
	if code != 1 || errb == "" {
		t.Errorf("syntax error: code=%d err=%q", code, errb)
	}
}

func TestArgErrors(t *testing.T) {
	// -e with no argument.
	if _, _, c := run(nil, 0, "", "-e"); c != 2 {
		t.Errorf("-e without arg should exit 2, got %d", c)
	}
	// Missing file.
	if _, e, c := run(nil, 0, "", "nope.js"); c != 2 || !strings.Contains(e, "can't open file") {
		t.Errorf("missing file: code=%d err=%q", c, e)
	}
}

func TestInterrupt(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	// A tight infinite loop must be cut off by the context deadline.
	_, _, code := runCtx(ctx, fs.Mem(), 0, "", "-e", "while(true){}")
	if code == 0 {
		t.Error("infinite loop should be interrupted (non-zero exit)")
	}
}

func TestMemoryCap(t *testing.T) {
	// Allocate past a small heap; the engine should raise a catchable
	// out-of-memory rather than the whole call succeeding.
	src := "const a=[]; try { while(true){ a.push(new Array(100000).fill(0)); } } catch(e) { console.log('caught'); }"
	out, _, code := run(nil, 64<<20, "", "-e", src)
	if code != 0 || !strings.Contains(out, "caught") {
		t.Errorf("memory cap should raise a catchable OOM: out=%q code=%d", out, code)
	}
}

func TestReplState(t *testing.T) {
	// Global state persists across statements within one Eval.
	out, _, code := run(nil, 0, "", "-e", "globalThis.x = 41; globalThis.x += 1; print(globalThis.x)")
	if code != 0 || strings.TrimSpace(out) != "42" {
		t.Errorf("repl state: out=%q code=%d", out, code)
	}
}
