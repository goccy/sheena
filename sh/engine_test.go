package sh_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	sfs "github.com/goccy/sheena/fs"
	"github.com/goccy/sheena/sh"
)

func newEngine(files map[string]string, dir string, env map[string]string) (*sh.Engine, sfs.FS) {
	fsys := sfs.NewMemFS(sfs.WithFiles(files))
	reg := sh.NewRegistry()
	reg.Register(sh.Core()...)
	return sh.New(sh.Config{FS: fsys, Reg: reg, WorkDir: dir, Env: env}), fsys
}

func run(t *testing.T, e *sh.Engine, cmd string) (string, string, int) {
	t.Helper()
	var out, errb strings.Builder
	code, err := e.Run(context.Background(), cmd, strings.NewReader(""), &out, &errb)
	if err != nil {
		t.Fatalf("Run(%q) unexpected error: %v", cmd, err)
	}
	return out.String(), errb.String(), int(code)
}

func TestEngineDevNull(t *testing.T) {
	e, _ := newEngine(nil, "/", nil)
	// The ubiquitous 2>/dev/null idiom must work (not error on a missing file).
	if out, _, code := run(t, e, "cat /missing 2>/dev/null; echo after"); code != 0 || out != "after\n" {
		t.Errorf("2>/dev/null = %q code=%d", out, code)
	}
	if out, _, _ := run(t, e, "echo hi > /dev/null; echo done"); out != "done\n" {
		t.Errorf("> /dev/null = %q", out)
	}
	// /dev/stdout and /dev/stderr route to the respective streams.
	if out, _, _ := run(t, e, "echo out > /dev/stdout"); out != "out\n" {
		t.Errorf("> /dev/stdout = %q", out)
	}
	if _, errOut, _ := run(t, e, "echo err > /dev/stderr"); errOut != "err\n" {
		t.Errorf("> /dev/stderr = %q", errOut)
	}
}

// TestEngineDevAsOperand: the virtual device files must also work when passed as
// command operands (not only as redirection targets) and be visible to test/[.
func TestEngineDevAsOperand(t *testing.T) {
	e, _ := newEngine(map[string]string{"/f.txt": "hi\n"}, "/", nil)

	// Reading /dev/null as an operand yields nothing; the shell keeps going.
	if out, _, code := run(t, e, "cat /dev/null; echo after"); out != "after\n" || code != 0 {
		t.Errorf("cat /dev/null = %q code=%d", out, code)
	}
	// wc counts an empty file and prints the operand name.
	if out, _, _ := run(t, e, "wc -l /dev/null"); out != "0 /dev/null\n" {
		t.Errorf("wc -l /dev/null = %q", out)
	}
	// The classic `grep PATTERN file /dev/null` trick forces filename prefixes.
	if out, _, _ := run(t, e, "grep hi f.txt /dev/null"); out != "f.txt:hi\n" {
		t.Errorf("grep …/dev/null = %q", out)
	}
	// cp to /dev/stdout streams a file to standard output.
	if out, _, _ := run(t, e, "cp f.txt /dev/stdout"); out != "hi\n" {
		t.Errorf("cp f.txt /dev/stdout = %q", out)
	}
	// test/[ sees the device files as existing character devices, not regular.
	if out, _, _ := run(t, e, "[ -e /dev/null ] && [ -c /dev/null ] && [ ! -f /dev/null ] && echo ok"); out != "ok\n" {
		t.Errorf("test on /dev/null = %q", out)
	}
}

func TestEngineEnvNotLeaked(t *testing.T) {
	e, _ := newEngine(nil, "/", nil)
	// $HOME/$USER/$UID default to sandbox values, not the host's.
	for _, c := range []struct{ cmd, want string }{
		{"echo $HOME", "/\n"},
		{"echo $USER", "sandbox\n"},
		{"echo $UID", "1000\n"},
	} {
		if out, _, _ := run(t, e, c.cmd); out != c.want {
			t.Errorf("%q = %q, want %q (host env leaked?)", c.cmd, out, c.want)
		}
	}
	// A caller-provided value overrides the default.
	e2, _ := newEngine(nil, "/", map[string]string{"HOME": "/home/x"})
	if out, _, _ := run(t, e2, "echo $HOME"); out != "/home/x\n" {
		t.Errorf("Env override not applied: %q", out)
	}
}

func TestEngineProcSubstRejected(t *testing.T) {
	e, _ := newEngine(map[string]string{"/a": "1", "/b": "2"}, "/", nil)
	for _, c := range []string{"cat <(echo hi)", "diff <(cat a) <(cat b)", "echo x > >(cat)"} {
		out, errOut, code := run(t, e, c)
		if code == 0 {
			t.Errorf("%q should be rejected", c)
		}
		if !strings.Contains(errOut, "not supported") || out != "" {
			t.Errorf("%q: out=%q err=%q", c, out, errOut)
		}
	}
	// A normal command substitution $(...) still works (no host fifo).
	if out, _, _ := run(t, e, "echo $(cat a)"); out != "1\n" {
		t.Errorf("command substitution should work: %q", out)
	}
}

// TestEngineEvalProcSubstNoHostFifo: process substitution reached at RUNTIME via
// eval (which the static parse-tree walk cannot see) must not create a host FIFO
// or leak a goroutine. $TMPDIR points at a non-directory so mvdan/sh's mkfifo
// fails before it creates any host artifact or spawns the feeder goroutine.
//
// The mkfifo failure surfaces as an expansion error ("cannot create fifo: ...")
// on stderr; mvdan/sh's expansion-error semantics do not turn that into a
// non-zero exit (only unset-parameter errors are fatal), so the enclosing
// command continues with an empty operand. That is acceptable: the security
// guarantee is that the escape never reaches the host, not the exit code.
func TestEngineEvalProcSubstNoHostFifo(t *testing.T) {
	e, _ := newEngine(nil, "/", nil)
	pattern := filepath.Join(os.TempDir(), "sh-interp-*")
	before, _ := filepath.Glob(pattern)
	base := runtime.NumGoroutine()
	for range 20 {
		_, errOut, _ := run(t, e, `eval 'cat <(cat)'`)
		// The mkfifo must have been attempted and failed (proving proc-subst
		// never opened a host FIFO), reported as a fifo-creation error.
		if !strings.Contains(errOut, "fifo") {
			t.Errorf("expected a fifo-creation error, got %q", errOut)
		}
	}
	if after, _ := filepath.Glob(pattern); len(after) > len(before) {
		t.Errorf("eval proc-subst leaked host FIFOs: %v", after)
	}
	time.Sleep(100 * time.Millisecond)
	if g := runtime.NumGoroutine(); g > base+5 {
		t.Errorf("eval proc-subst leaked goroutines: %d -> %d", base, g)
	}
}

// TestEngineProcSubstTMPDIRNotOverridable: the guest must not be able to
// re-enable the FIFO escape by pointing $TMPDIR at a writable host directory at
// runtime. mvdan/sh computes its temp dir once from the initial Env, so a later
// `export TMPDIR=...` (or a command-scoped assignment) cannot move the FIFO back
// onto the host.
func TestEngineProcSubstTMPDIRNotOverridable(t *testing.T) {
	e, _ := newEngine(nil, "/", nil)
	realTmp := os.TempDir()
	pattern := filepath.Join(realTmp, "sh-interp-*")
	before, _ := filepath.Glob(pattern)
	for _, cmd := range []string{
		`export TMPDIR=` + realTmp + `; eval 'cat <(echo pwned)'`,
		`TMPDIR=` + realTmp + ` eval 'cat <(echo pwned)'`,
	} {
		if _, errOut, _ := run(t, e, cmd); !strings.Contains(errOut, "fifo") {
			t.Errorf("guest overrode TMPDIR to escape: cmd=%q err=%q", cmd, errOut)
		}
	}
	if after, _ := filepath.Glob(pattern); len(after) > len(before) {
		t.Errorf("guest-set TMPDIR leaked host FIFOs: %v", after)
	}
}

// TestEngineCrashingConstructsContained: constructs that make the interpreter
// panic — an empty-name function ("()0"), an unimplemented ${var@X} operator, a
// malformed arithmetic form, an empty variable name — must not crash the host,
// even on the background-job / pipeline goroutines that no embedder recover can
// reach. The goccy/sh fork recovers every interpreter goroutine (and ExecBash the
// foreground path), so an ill-formed or unsupported script fails gracefully.
// Reaching the end of this test (rather than crashing the test binary) IS the
// assertion — so only the interpreter-goroutine forms (`&`, `|`) are exercised
// here; the foreground path is covered by ExecBash's recover (see the top-level
// package tests).
func TestEngineCrashingConstructsContained(t *testing.T) {
	e, _ := newEngine(map[string]string{"/x.sh": "()0\n", "/bin/u": "echo ${x@u}\n"}, "/",
		map[string]string{"PATH": "/bin"})
	// runContained only requires that cmd returns without crashing the process; a
	// contained panic surfaces as a non-zero exit or a non-nil error, both fine.
	runContained := func(cmd string) {
		var out, errb strings.Builder
		_, _ = e.Run(context.Background(), cmd, strings.NewReader(""), &out, &errb)
	}
	for _, cmd := range []string{
		`eval '()0' & wait`,               // empty-name function (nil deref)
		`eval 'eval "()0"' & wait`,        // nested eval
		`source /x.sh & wait`,             // via source
		`trap '()0' EXIT & wait`,          // via a trap callback
		`(( ++x++ )) & wait`,              // arithmetic type-assertion panic
		`(( ++x++ )) | cat`,               // on a pipeline stage
		`unset -v '' & wait`,              // empty variable name
		`x=hi; echo ${x@u} & wait`,        // unimplemented @u operator
		`x=hi; eval 'echo ${x@u}' & wait`, // @u via eval
		`x=hi; source u & wait`,           // @u via a sourced file
		`shopt -s expand_aliases; alias f='(( ++x++ ))'; f & wait`, // via an alias
	} {
		runContained(cmd)
	}
	// Legitimate eval, source, function declaration, and trap still run.
	if out, _, code := run(t, e, `eval 'echo hi'; f() { echo fn; }; f`); out != "hi\nfn\n" || code != 0 {
		t.Errorf("legit eval/func regressed: out=%q code=%d", out, code)
	}
	e2, _ := newEngine(map[string]string{"/ok.sh": "echo sourced\n"}, "/", nil)
	if out, _, code := run(t, e2, `source /ok.sh`); out != "sourced\n" || code != 0 {
		t.Errorf("legit source regressed: out=%q code=%d", out, code)
	}
	if out, _, code := run(t, e2, `trap 'echo bye' EXIT; echo hi`); out != "hi\nbye\n" || code != 0 {
		t.Errorf("legit trap regressed: out=%q code=%d", out, code)
	}
}

// TestEngineParamCaseOpsWork: the goccy/sh fork implements the ${var@U} and
// ${var@L} case operators, so they must WORK — not be rejected, as they were
// while Sheena guarded against the (now-recovered) interpreter panic.
func TestEngineParamCaseOpsWork(t *testing.T) {
	e, _ := newEngine(nil, "/", nil)
	for _, c := range []struct{ cmd, want string }{
		{`x=hello; echo ${x@U}`, "HELLO\n"},
		{`x=HELLO; echo ${x@L}`, "hello\n"},
		{`x=abc; echo ${x@Q}`, "abc\n"}, // already-implemented operator, unchanged
	} {
		if out, _, _ := run(t, e, c.cmd); out != c.want {
			t.Errorf("%q = %q, want %q", c.cmd, out, c.want)
		}
	}
}

func TestEngineHostProbingBuiltinsBlocked(t *testing.T) {
	e, _ := newEngine(nil, "/", nil)

	// type / command -v would stat the host filesystem; they must be refused
	// rather than disclose whether a host path exists — including when hidden
	// behind quoting, escaping, eval, or a builtin/command wrapper (the check is
	// on the fully-expanded argv, not the source text).
	for _, cmd := range []string{
		"type /bin/sh",
		"type -t /bin/sh",
		"command -v /bin/sh",
		"command -V ls",
		"'type' /bin/sh",
		`"type" /bin/sh`,
		`\type /bin/sh`,
		`ty"pe" /bin/sh`,
		`eval "type /bin/sh"`,
		"builtin type /bin/sh",
		"command type /bin/sh",
		"command command -v ls",
		"'command' -v ls",
	} {
		out, _, code := run(t, e, cmd)
		if code != 127 {
			t.Errorf("%q should be refused (exit 127), got %d", cmd, code)
		}
		if strings.Contains(out, "/bin/sh") || strings.Contains(out, "/bin/ls") || strings.Contains(out, " is ") {
			t.Errorf("%q leaked a host path: %q", cmd, out)
		}
	}

	// The plain `command <cmd>` execution form still works (routes through the
	// registry), and unrelated uses of the words are unaffected.
	e2, _ := newEngine(map[string]string{"/a.txt": "hi"}, "/", nil)
	if out, _, _ := run(t, e2, "command cat /a.txt"); out != "hi" {
		t.Errorf("command <cmd> execution form should work, got %q", out)
	}
	if out, _, _ := run(t, e2, "echo type command hash"); out != "type command hash\n" {
		t.Errorf("the words as arguments should be unaffected, got %q", out)
	}
}

func TestEngineBasics(t *testing.T) {
	e, _ := newEngine(map[string]string{"/work/a.txt": "hello\nworld\n"}, "/work", nil)

	// Builtin echo (handled by interp, not the registry).
	if out, _, _ := run(t, e, "echo hi"); out != "hi\n" {
		t.Errorf("echo = %q", out)
	}
	// Registry command + pipe.
	if out, _, _ := run(t, e, "cat a.txt | grep world"); out != "world\n" {
		t.Errorf("pipe = %q", out)
	}
	// Exit code propagation from a command.
	if _, _, code := run(t, e, "cat missing.txt"); code != 1 {
		t.Errorf("missing exit = %d", code)
	}
	// Command not found.
	if _, errb, code := run(t, e, "definitelynotacommand"); code != 127 || !strings.Contains(errb, "command not found") {
		t.Errorf("notfound: code=%d err=%q", code, errb)
	}
	// grep no-match exit 1 (via bash).
	if _, _, code := run(t, e, "grep zzz a.txt"); code != 1 {
		t.Errorf("grep nomatch = %d", code)
	}
}

func TestEngineRedirect(t *testing.T) {
	e, fsys := newEngine(nil, "/", nil)
	if _, _, code := run(t, e, "echo written > out.txt"); code != 0 {
		t.Fatalf("redirect exit = %d", code)
	}
	if data, _ := fsys.ReadFile("/out.txt"); string(data) != "written\n" {
		t.Errorf("redirect content = %q", data)
	}
	// Append.
	run(t, e, "echo more >> out.txt")
	if data, _ := fsys.ReadFile("/out.txt"); string(data) != "written\nmore\n" {
		t.Errorf("append content = %q", data)
	}
	// Read redirect.
	if out, _, _ := run(t, e, "cat < out.txt"); out != "written\nmore\n" {
		t.Errorf("read redirect = %q", out)
	}
	// Redirect into a missing directory reports an error but does not crash.
	if _, errb, code := run(t, e, "echo x > /nope/f.txt"); code == 0 || errb == "" {
		t.Errorf("bad redirect: code=%d err=%q", code, errb)
	}
}

func TestEngineExpansionAndTest(t *testing.T) {
	e, _ := newEngine(map[string]string{"/work/a.txt": "1", "/work/b.txt": "2", "/work/c.log": "3"}, "/work", map[string]string{"FOO": "bar"})

	// Environment variable expansion uses the isolated env.
	if out, _, _ := run(t, e, "echo $FOO"); out != "bar\n" {
		t.Errorf("env expand = %q", out)
	}
	// Globbing uses the ReadDir handler over the virtual filesystem.
	if out, _, _ := run(t, e, "echo *.txt"); out != "a.txt b.txt\n" {
		t.Errorf("glob = %q", out)
	}
	// test builtin uses the Stat handler.
	if _, _, code := run(t, e, "[ -f a.txt ]"); code != 0 {
		t.Errorf("test -f existing = %d", code)
	}
	if _, _, code := run(t, e, "[ -f nope.txt ]"); code != 1 {
		t.Errorf("test -f missing = %d", code)
	}
	// cd uses the Stat handler; pwd reflects the virtual dir.
	if out, _, _ := run(t, e, "cd / && pwd"); out != "/\n" {
		t.Errorf("cd/pwd = %q", out)
	}
}

func TestEngineParseError(t *testing.T) {
	e, _ := newEngine(nil, "/", nil)
	_, err := e.Run(context.Background(), "echo 'unterminated", strings.NewReader(""), &strings.Builder{}, &strings.Builder{})
	if err == nil {
		t.Error("expected parse error")
	}
}

func TestEngineDefaultDir(t *testing.T) {
	// Empty Dir defaults to "/".
	e, _ := newEngine(map[string]string{"/x": "y"}, "", nil)
	if out, _, _ := run(t, e, "cat x"); out != "y" {
		t.Errorf("default dir = %q", out)
	}
}

func TestEngineCommandError(t *testing.T) {
	// A command returning a non-ExitError error is reported generically with
	// exit code 1.
	fsys := sfs.NewMemFS()
	reg := sh.NewRegistry()
	reg.Register(sh.NewCommandFunc("boom", func(*sh.ExecContext) error {
		return errors.New("bang")
	}))
	e := sh.New(sh.Config{FS: fsys, Reg: reg, WorkDir: "/"})
	if _, errb, code := run(t, e, "boom"); code != 1 || !strings.Contains(errb, "boom: bang") {
		t.Errorf("generic error: code=%d err=%q", code, errb)
	}
}

func TestEngineGlobMissingDir(t *testing.T) {
	// Globbing over a missing directory exercises the readDir handler's error
	// path without crashing.
	e, _ := newEngine(nil, "/", nil)
	if _, _, code := run(t, e, "echo /nope/*.txt"); code != 0 {
		t.Errorf("glob missing dir exit = %d", code)
	}
}

func TestEngineContextCancelled(t *testing.T) {
	e, _ := newEngine(map[string]string{"/a": "x"}, "/", nil)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := e.Run(ctx, "cat a", strings.NewReader(""), &strings.Builder{}, &strings.Builder{})
	if err == nil {
		t.Error("expected error from canceled context")
	}
}

func TestEngineMaxCommandCount(t *testing.T) {
	fsys := sfs.NewMemFS()
	reg := sh.NewRegistry()
	e := sh.New(sh.Config{FS: fsys, Reg: reg, WorkDir: "/", MaxCommandCount: 3})
	_, err := e.Run(context.Background(), "for i in 1 2 3 4 5; do :; done",
		strings.NewReader(""), &strings.Builder{}, &strings.Builder{})
	if !errors.Is(err, sh.ErrCommandLimit) {
		t.Errorf("expected command-count limit, got %v", err)
	}
	// Under the limit: no error.
	e2 := sh.New(sh.Config{FS: fsys, Reg: reg, WorkDir: "/", MaxCommandCount: 100})
	if _, err := e2.Run(context.Background(), "echo hi",
		strings.NewReader(""), &strings.Builder{}, &strings.Builder{}); err != nil {
		t.Errorf("under limit should not error: %v", err)
	}
}

func TestEngineMaxRecursionDepth(t *testing.T) {
	fsys := sfs.NewMemFS()
	reg := sh.NewRegistry()
	// A low limit rejects modestly nested input at parse time, so deeply nested or
	// self-recursive guest input cannot overflow the goroutine stack.
	nested := "echo $((" + strings.Repeat("(", 50) + "1" + strings.Repeat(")", 50) + "))"
	e := sh.New(sh.Config{FS: fsys, Reg: reg, WorkDir: "/", MaxRecursionDepth: 10})
	if _, err := e.Run(context.Background(), nested,
		strings.NewReader(""), &strings.Builder{}, &strings.Builder{}); err == nil {
		t.Error("expected a recursion-depth error at limit 10")
	}
	// The default (limit 0 selects the interpreter's default) parses and runs it.
	e2 := sh.New(sh.Config{FS: fsys, Reg: reg, WorkDir: "/"})
	var out strings.Builder
	if _, err := e2.Run(context.Background(), nested,
		strings.NewReader(""), &out, &strings.Builder{}); err != nil {
		t.Errorf("default limit should run 50-deep nesting: %v", err)
	}
	if strings.TrimSpace(out.String()) != "1" {
		t.Errorf("nested arithmetic = %q, want 1", out.String())
	}
}

func TestEngineMaxMemoryBytes(t *testing.T) {
	fsys := sfs.NewMemFS()
	reg := sh.NewRegistry()
	// A repeated self-concatenation doubles the value each step; without a bound it
	// would allocate terabytes. The cap must fire and be reported, not crash.
	e := sh.New(sh.Config{FS: fsys, Reg: reg, WorkDir: "/", MaxMemoryBytes: 1 << 20})
	var out, errb strings.Builder
	code, err := e.Run(context.Background(), "x=y; "+strings.Repeat("x=$x$x; ", 40)+"echo done",
		strings.NewReader(""), &out, &errb)
	if err != nil {
		t.Fatalf("bounded expansion should not be a Go error: %v", err)
	}
	_ = code
	// The message names the configured 1 MiB cap (1048576), proving the limit was
	// applied rather than the interpreter's much larger default.
	if !strings.Contains(errb.String(), "1048576") {
		t.Errorf("expected the 1 MiB expansion-limit message on stderr, got %q", errb.String())
	}
}

func TestEngineConcurrent(t *testing.T) {
	e, _ := newEngine(map[string]string{"/a.txt": "data\n"}, "/", nil)
	var wg sync.WaitGroup
	for range 20 {
		wg.Go(func() {
			var out strings.Builder
			if _, err := e.Run(context.Background(), "cat a.txt", strings.NewReader(""), &out, &strings.Builder{}); err != nil {
				t.Errorf("concurrent run: %v", err)
			}
			if out.String() != "data\n" {
				t.Errorf("concurrent out = %q", out.String())
			}
		})
	}
	wg.Wait()
}
