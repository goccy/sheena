package sh

import (
	"context"
	"errors"
	iofs "io/fs"
	"strings"
	"testing"

	sfs "github.com/goccy/sheena/fs"
)

// runCmd executes a command directly against a filesystem and returns its
// stdout, stderr and exit code.
func runCmd(cmd Command, fsys sfs.FS, dir, stdin string, args ...string) (string, string, int) {
	var out, errb strings.Builder
	ec := &ExecContext{
		Ctx:    context.Background(),
		Args:   append([]string{cmd.Name()}, args...),
		Dir:    dir,
		Stdin:  strings.NewReader(stdin),
		Stdout: &out,
		Stderr: &errb,
		FS:     fsys,
	}
	err := cmd.Run(ec)
	code := 0
	var ee *ExitError
	if errors.As(err, &ee) {
		code = ee.Code
	} else if err != nil {
		code = 1
	}
	return out.String(), errb.String(), code
}

func seed(files map[string]string) *sfs.MemFS {
	return sfs.NewMemFS(sfs.WithFiles(files))
}

func TestParseOpts(t *testing.T) {
	o, err := parseOpts([]string{"-rf", "-n", "5", "a", "-x"}, "rf", "n")
	if err != nil {
		t.Fatal(err)
	}
	if !o.set['r'] || !o.set['f'] {
		t.Errorf("cluster not set: %+v", o.set)
	}
	if o.vals['n'] != "5" {
		t.Errorf("val = %q", o.vals['n'])
	}
	if len(o.args) != 2 || o.args[0] != "a" || o.args[1] != "-x" {
		t.Errorf("operands = %v", o.args)
	}

	// Attached value.
	o, _ = parseOpts([]string{"-n5", "x"}, "", "n")
	if o.vals['n'] != "5" || o.args[0] != "x" {
		t.Errorf("attached val: %+v", o)
	}

	// "--" terminator.
	o, _ = parseOpts([]string{"--", "-n"}, "", "n")
	if len(o.args) != 1 || o.args[0] != "-n" {
		t.Errorf("terminator: %v", o.args)
	}

	// Missing argument.
	if _, err := parseOpts([]string{"-n"}, "", "n"); err == nil {
		t.Error("expected missing-arg error")
	}
	// Invalid option.
	if _, err := parseOpts([]string{"-z"}, "a", ""); err == nil {
		t.Error("expected invalid-option error")
	}
}

func TestRegistry(t *testing.T) {
	r := NewRegistry()
	r.Register(Core()...)
	if _, ok := r.Lookup("cat"); !ok {
		t.Error("cat not registered")
	}
	if _, ok := r.Lookup("nope"); ok {
		t.Error("nope should not exist")
	}
	names := r.Names()
	if len(names) == 0 || names[0] > names[len(names)-1] {
		t.Errorf("names not sorted: %v", names)
	}
	// Re-register replaces.
	r.Register(NewCommandFunc("cat", func(*ExecContext) error { return nil }))
	if c, _ := r.Lookup("cat"); c.Name() != "cat" {
		t.Error("replace failed")
	}
}

func TestErrMsgAndExit(t *testing.T) {
	if got := errMsg(&iofs.PathError{Err: iofs.ErrNotExist}); got != "No such file or directory" {
		t.Errorf("notexist = %q", got)
	}
	if got := errMsg(&iofs.PathError{Err: iofs.ErrExist}); got != "File exists" {
		t.Errorf("exist = %q", got)
	}
	if got := errMsg(&iofs.PathError{Err: errors.New("boom")}); got != "boom" {
		t.Errorf("patherror = %q", got)
	}
	if got := errMsg(errors.New("plain")); got != "plain" {
		t.Errorf("plain = %q", got)
	}
	if Exit(0) != nil {
		t.Error("Exit(0) should be nil")
	}
	var ee *ExitError
	if !errors.As(Exit(3), &ee) || ee.Code != 3 {
		t.Error("Exit(3)")
	}
	if ee.Error() == "" {
		t.Error("ExitError.Error empty")
	}
}

func TestFuncCommand(t *testing.T) {
	called := false
	f := NewCommandFunc("hi", func(_ *ExecContext) error {
		called = true
		return nil
	})
	if f.Name() != "hi" {
		t.Error("name")
	}
	if _, _, code := runCmd(f, seed(nil), "/", ""); code != 0 || !called {
		t.Error("func run")
	}
}

func TestCat(t *testing.T) {
	fs := seed(map[string]string{"/a": "l1\nl2\n", "/b": "x"})
	if out, _, _ := runCmd(Cat, fs, "/", "", "a"); out != "l1\nl2\n" {
		t.Errorf("cat a = %q", out)
	}
	if out, _, _ := runCmd(Cat, fs, "/", "", "-n", "a"); out != "     1\tl1\n     2\tl2\n" {
		t.Errorf("cat -n = %q", out)
	}
	// Continuous numbering across files.
	if out, _, _ := runCmd(Cat, fs, "/", "", "-n", "a", "a"); !strings.Contains(out, "     3\tl1") {
		t.Errorf("cat -n continuous = %q", out)
	}
	if out, _, _ := runCmd(Cat, fs, "/", "PIPED", "-"); out != "PIPED" {
		t.Errorf("cat - = %q", out)
	}
	if out, _, _ := runCmd(Cat, fs, "/", "STDIN"); out != "STDIN" {
		t.Errorf("cat stdin = %q", out)
	}
	if _, _, code := runCmd(Cat, fs, "/", "", "missing"); code != 1 {
		t.Errorf("cat missing code = %d", code)
	}
	if _, _, code := runCmd(Cat, fs, "/", "", "-Z"); code != 2 {
		t.Errorf("cat bad opt code = %d", code)
	}
}

func TestLs(t *testing.T) {
	fs := seed(map[string]string{"/d/a": "1", "/d/.hidden": "2", "/d/sub/x": "3", "/f": "z"})
	if out, _, _ := runCmd(Ls, fs, "/d", ""); out != "a\nsub\n" {
		t.Errorf("ls = %q", out)
	}
	if out, _, _ := runCmd(Ls, fs, "/d", "", "-a"); !strings.Contains(out, ".hidden") || !strings.HasPrefix(out, ".\n..\n") {
		t.Errorf("ls -a = %q", out)
	}
	if out, _, _ := runCmd(Ls, fs, "/d", "", "-l"); !strings.Contains(out, " a\n") {
		t.Errorf("ls -l = %q", out)
	}
	if out, _, _ := runCmd(Ls, fs, "/", "", "-R", "d"); !strings.Contains(out, "d/sub:") {
		t.Errorf("ls -R = %q", out)
	}
	// File operand.
	if out, _, _ := runCmd(Ls, fs, "/", "", "f"); out != "f\n" {
		t.Errorf("ls file = %q", out)
	}
	if _, _, code := runCmd(Ls, fs, "/", "", "missing"); code != 2 {
		t.Errorf("ls missing code = %d", code)
	}
	if _, _, code := runCmd(Ls, fs, "/", "", "-Z"); code != 2 {
		t.Errorf("ls bad opt = %d", code)
	}
}

func TestMkdir(t *testing.T) {
	fs := seed(nil)
	if _, _, code := runCmd(Mkdir, fs, "/", "", "d"); code != 0 {
		t.Fatal("mkdir d")
	}
	if info, _ := fs.Stat("/d"); !info.IsDir() {
		t.Error("d not created")
	}
	if _, _, code := runCmd(Mkdir, fs, "/", "", "-p", "a/b/c"); code != 0 {
		t.Fatal("mkdir -p")
	}
	if info, _ := fs.Stat("/a/b/c"); !info.IsDir() {
		t.Error("nested not created")
	}
	if _, _, code := runCmd(Mkdir, fs, "/", ""); code != 1 {
		t.Error("missing operand")
	}
	if _, _, code := runCmd(Mkdir, fs, "/", "", "d"); code != 1 {
		t.Error("re-mkdir should fail")
	}
	if _, _, code := runCmd(Mkdir, fs, "/", "", "-Z"); code != 2 {
		t.Error("bad opt")
	}
}

func TestRm(t *testing.T) {
	fs := seed(map[string]string{"/f": "x", "/d/a": "1"})
	if _, _, code := runCmd(Rm, fs, "/", "", "f"); code != 0 {
		t.Fatal("rm f")
	}
	if _, err := fs.Stat("/f"); err == nil {
		t.Error("f still exists")
	}
	if _, _, code := runCmd(Rm, fs, "/", "", "d"); code != 1 {
		t.Error("rm dir without -r should fail")
	}
	if _, _, code := runCmd(Rm, fs, "/", "", "-r", "d"); code != 0 {
		t.Fatal("rm -r d")
	}
	if _, _, code := runCmd(Rm, fs, "/", "", "-f", "gone"); code != 0 {
		t.Error("rm -f missing should succeed")
	}
	if _, _, code := runCmd(Rm, fs, "/", "", "missing"); code != 1 {
		t.Error("rm missing should fail")
	}
	if _, _, code := runCmd(Rm, fs, "/", ""); code != 1 {
		t.Error("rm no operand")
	}
	if _, _, code := runCmd(Rm, fs, "/", "", "-f"); code != 0 {
		t.Error("rm -f no operand should succeed")
	}
}

func TestCp(t *testing.T) {
	fs := seed(map[string]string{"/a": "A", "/b": "B", "/dir/x": "X"})
	_ = fs.Mkdir("/out", 0o755)
	if _, _, code := runCmd(Cp, fs, "/", "", "a", "acopy"); code != 0 {
		t.Fatal("cp file")
	}
	if data, _ := fs.ReadFile("/acopy"); string(data) != "A" {
		t.Error("copy content")
	}
	// Multiple into dir.
	if _, _, code := runCmd(Cp, fs, "/", "", "a", "b", "out"); code != 0 {
		t.Fatal("cp multi")
	}
	if data, _ := fs.ReadFile("/out/b"); string(data) != "B" {
		t.Error("multi copy")
	}
	// Recursive.
	if _, _, code := runCmd(Cp, fs, "/", "", "-r", "dir", "dircopy"); code != 0 {
		t.Fatal("cp -r")
	}
	if data, _ := fs.ReadFile("/dircopy/x"); string(data) != "X" {
		t.Error("recursive copy")
	}
	// Errors.
	if _, _, code := runCmd(Cp, fs, "/", "", "a"); code != 1 {
		t.Error("cp missing operand")
	}
	if _, _, code := runCmd(Cp, fs, "/", "", "a", "b", "acopy"); code != 1 {
		t.Error("cp multi to non-dir")
	}
	if _, _, code := runCmd(Cp, fs, "/", "", "dir", "d2"); code != 1 {
		t.Error("cp dir without -r")
	}
	if _, _, code := runCmd(Cp, fs, "/", "", "missing", "x"); code != 1 {
		t.Error("cp missing src")
	}
	// Copying a directory into itself or a descendant is refused (would recurse
	// forever), while the source is left untouched.
	if _, errb, code := runCmd(Cp, fs, "/", "", "-r", "dir", "dir"); code != 1 || !strings.Contains(errb, "into itself") {
		t.Errorf("cp dir into itself: code=%d err=%q", code, errb)
	}
	_ = fs.Mkdir("/dir/sub", 0o755)
	if _, _, code := runCmd(Cp, fs, "/", "", "-r", "dir", "dir/sub"); code != 1 {
		t.Error("cp dir into descendant should fail")
	}
	if _, err := fs.Stat("/dir/sub/dir"); err == nil {
		t.Error("cp into descendant leaked a nested copy")
	}
	// Copying the root into any target is a self-copy (everything is under root).
	if _, _, code := runCmd(Cp, fs, "/", "", "-r", "/", "/anywhere"); code != 1 {
		t.Error("cp root into a subdir should fail")
	}
}

func TestSedScriptTooLarge(t *testing.T) {
	// A deeply nested { } script would overflow sed's recursive block parser (a
	// fatal stack overflow recover cannot catch); it must be rejected pre-parse.
	big := strings.Repeat("{", 100000) + "p" + strings.Repeat("}", 100000)
	if _, errb, code := runCmd(Sed, seed(nil), "/", "x\n", big); code == 0 || !strings.Contains(errb, "too large") {
		t.Errorf("oversized sed script: code=%d err=%q", code, errb)
	}
	// A normal script still runs.
	if out, _, code := runCmd(Sed, seed(nil), "/", "aaa\n", "s/a/b/"); code != 0 || out != "baa\n" {
		t.Errorf("normal sed: out=%q code=%d", out, code)
	}
}

func TestCpDeepTree(t *testing.T) {
	// copyDir walks the tree with an explicit stack (not recursion), so a deeply
	// nested source cannot overflow the goroutine stack; verify the iterative walk
	// still copies every file at every depth. 1000 levels is well within the FS's
	// path-depth cap and shallow enough to stay fast.
	fs := seed(nil)
	deep := "/src" + strings.Repeat("/a", 1000)
	if err := fs.MkdirAll(deep, 0o755); err != nil {
		t.Fatal(err)
	}
	_ = fs.WriteFile(deep+"/leaf", []byte("Z"), 0o644)
	_ = fs.WriteFile("/src/top", []byte("T"), 0o644) // a file at the shallow level too
	if _, errb, code := runCmd(Cp, fs, "/", "", "-r", "src", "dst"); code != 0 {
		t.Fatalf("cp -r deep tree: code=%d err=%q", code, errb)
	}
	if data, _ := fs.ReadFile("/dst" + strings.Repeat("/a", 1000) + "/leaf"); string(data) != "Z" {
		t.Errorf("deepest leaf not copied")
	}
	if data, _ := fs.ReadFile("/dst/top"); string(data) != "T" {
		t.Errorf("shallow file not copied")
	}
}

func TestMv(t *testing.T) {
	fs := seed(map[string]string{"/a": "A", "/b": "B"})
	_ = fs.Mkdir("/out", 0o755)
	if _, _, code := runCmd(Mv, fs, "/", "", "a", "arenamed"); code != 0 {
		t.Fatal("mv rename")
	}
	if _, err := fs.Stat("/a"); err == nil {
		t.Error("a still exists")
	}
	if _, _, code := runCmd(Mv, fs, "/", "", "b", "out"); code != 0 {
		t.Fatal("mv into dir")
	}
	if _, err := fs.Stat("/out/b"); err != nil {
		t.Error("b not moved into dir")
	}
	if _, _, code := runCmd(Mv, fs, "/", "", "x"); code != 1 {
		t.Error("mv missing operand")
	}
	if _, _, code := runCmd(Mv, fs, "/", "", "missing", "y"); code != 1 {
		t.Error("mv missing src")
	}
	_ = fs.WriteFile("/c", []byte("C"), 0o644)
	_ = fs.WriteFile("/d", []byte("D"), 0o644)
	if _, _, code := runCmd(Mv, fs, "/", "", "c", "d", "arenamed"); code != 1 {
		t.Error("mv multi to non-dir")
	}
}

func TestHead(t *testing.T) {
	fs := seed(map[string]string{"/a": "1\n2\n3\n4\n5\n", "/b": "x\n"})
	if out, _, _ := runCmd(Head, fs, "/", "", "-n", "2", "a"); out != "1\n2\n" {
		t.Errorf("head -n2 = %q", out)
	}
	if out, _, _ := runCmd(Head, fs, "/", "s1\ns2\ns3\n"); out != "s1\ns2\ns3\n" {
		t.Errorf("head stdin = %q", out)
	}
	if out, _, _ := runCmd(Head, fs, "/", "", "-n", "1", "a", "b"); !strings.Contains(out, "==> a <==") {
		t.Errorf("head multi header = %q", out)
	}
	if _, _, code := runCmd(Head, fs, "/", "", "-n", "abc", "a"); code != 2 {
		t.Error("head bad -n")
	}
	if _, _, code := runCmd(Head, fs, "/", "", "missing"); code != 1 {
		t.Error("head missing")
	}
	if _, _, code := runCmd(Head, fs, "/", "", "-Z"); code != 2 {
		t.Error("head bad opt")
	}
	// Bare -N shorthand.
	if out, _, _ := runCmd(Head, fs, "/", "", "-2", "a"); out != "1\n2\n" {
		t.Errorf("head -2 shorthand = %q", out)
	}
	// -n -N: all but the last N lines.
	if out, _, _ := runCmd(Head, fs, "/", "", "-n", "-2", "a"); out != "1\n2\n3\n" {
		t.Errorf("head -n -2 = %q", out)
	}
	// -c N: first N bytes (no trailing newline added).
	if out, _, _ := runCmd(Head, fs, "/", "abcdef", "-c", "3"); out != "abc" {
		t.Errorf("head -c 3 = %q", out)
	}
	// -c -N: all but the last N bytes.
	if out, _, _ := runCmd(Head, fs, "/", "abcdef", "-c", "-2"); out != "abcd" {
		t.Errorf("head -c -2 = %q", out)
	}
	// -c beyond EOF yields the whole input.
	if out, _, _ := runCmd(Head, fs, "/", "ab", "-c", "10"); out != "ab" {
		t.Errorf("head -c past EOF = %q", out)
	}
	if _, _, code := runCmd(Head, fs, "/", "", "-c", "xx", "a"); code != 2 {
		t.Error("head bad -c")
	}
}

func TestTail(t *testing.T) {
	fs := seed(map[string]string{"/a": "1\n2\n3\n4\n5\n", "/b": "x\n"})
	if out, _, _ := runCmd(Tail, fs, "/", "", "-n", "2", "a"); out != "4\n5\n" {
		t.Errorf("tail -n2 = %q", out)
	}
	if out, _, _ := runCmd(Tail, fs, "/", "s1\ns2\ns3\n"); out != "s1\ns2\ns3\n" {
		t.Errorf("tail stdin = %q", out)
	}
	if out, _, _ := runCmd(Tail, fs, "/", "", "a", "b"); !strings.Contains(out, "==> b <==") {
		t.Errorf("tail multi header = %q", out)
	}
	if _, _, code := runCmd(Tail, fs, "/", "", "-n", "x", "a"); code != 2 {
		t.Error("tail bad -n")
	}
	if _, _, code := runCmd(Tail, fs, "/", "", "missing"); code != 1 {
		t.Error("tail missing")
	}
	// Bare -N shorthand.
	if out, _, _ := runCmd(Tail, fs, "/", "", "-2", "a"); out != "4\n5\n" {
		t.Errorf("tail -2 shorthand = %q", out)
	}
	// -n +N: from line N to the end (the common header-skip idiom).
	if out, _, _ := runCmd(Tail, fs, "/", "", "-n", "+2", "a"); out != "2\n3\n4\n5\n" {
		t.Errorf("tail -n +2 = %q", out)
	}
	if out, _, _ := runCmd(Tail, fs, "/", "", "-n", "+1", "a"); out != "1\n2\n3\n4\n5\n" {
		t.Errorf("tail -n +1 = %q", out)
	}
	// -c N: last N bytes.
	if out, _, _ := runCmd(Tail, fs, "/", "abcdef", "-c", "2"); out != "ef" {
		t.Errorf("tail -c 2 = %q", out)
	}
	// -c +N: from byte N (1-based) to the end.
	if out, _, _ := runCmd(Tail, fs, "/", "abcdef", "-c", "+5"); out != "ef" {
		t.Errorf("tail -c +5 = %q", out)
	}
	if _, _, code := runCmd(Tail, fs, "/", "", "-c", "zz", "a"); code != 2 {
		t.Error("tail bad -c")
	}
}

func TestWc(t *testing.T) {
	fs := seed(map[string]string{"/a": "one two\nthree\n", "/b": "x\n"})
	if out, _, _ := runCmd(Wc, fs, "/", "", "a"); out != "2 3 14 a\n" {
		t.Errorf("wc = %q", out)
	}
	if out, _, _ := runCmd(Wc, fs, "/", "", "-l", "a"); out != "2 a\n" {
		t.Errorf("wc -l = %q", out)
	}
	if out, _, _ := runCmd(Wc, fs, "/", "", "-w", "a"); out != "3 a\n" {
		t.Errorf("wc -w = %q", out)
	}
	if out, _, _ := runCmd(Wc, fs, "/", "", "-c", "a"); out != "14 a\n" {
		t.Errorf("wc -c = %q", out)
	}
	// -m counts characters (runes), which differs from bytes for multibyte text.
	if out, _, _ := runCmd(Wc, fs, "/", "héllo", "-m"); out != "5\n" {
		t.Errorf("wc -m = %q", out)
	}
	if out, _, _ := runCmd(Wc, fs, "/", "héllo", "-c"); out != "6\n" {
		t.Errorf("wc -c bytes = %q", out)
	}
	// Combined -mc prints characters then bytes, in GNU's fixed order.
	if out, _, _ := runCmd(Wc, fs, "/", "héllo", "-mc"); out != "5 6\n" {
		t.Errorf("wc -mc = %q", out)
	}
	if out, _, _ := runCmd(Wc, fs, "/", "hi there\n", "-w"); out != "2\n" {
		t.Errorf("wc stdin = %q", out)
	}
	if out, _, _ := runCmd(Wc, fs, "/", "", "-l", "a", "b"); !strings.Contains(out, "total") {
		t.Errorf("wc total = %q", out)
	}
	if _, _, code := runCmd(Wc, fs, "/", "", "missing"); code != 1 {
		t.Error("wc missing")
	}
	if _, _, code := runCmd(Wc, fs, "/", "", "-Z"); code != 2 {
		t.Error("wc bad opt")
	}
}

func TestGrep(t *testing.T) {
	fs := seed(map[string]string{"/a": "apple\nBanana\ncherry\n", "/dir/b": "apple pie\n"})
	if out, _, code := runCmd(Grep, fs, "/", "", "apple", "a"); out != "apple\n" || code != 0 {
		t.Errorf("grep = %q code=%d", out, code)
	}
	if out, _, _ := runCmd(Grep, fs, "/", "", "-i", "banana", "a"); out != "Banana\n" {
		t.Errorf("grep -i = %q", out)
	}
	if out, _, _ := runCmd(Grep, fs, "/", "", "-n", "cherry", "a"); out != "3:cherry\n" {
		t.Errorf("grep -n = %q", out)
	}
	if out, _, _ := runCmd(Grep, fs, "/", "", "-v", "apple", "a"); out != "Banana\ncherry\n" {
		t.Errorf("grep -v = %q", out)
	}
	if out, _, _ := runCmd(Grep, fs, "/", "", "-c", "a", "a"); out != "2\n" {
		t.Errorf("grep -c = %q", out)
	}
	// Recursive with filename prefix.
	if out, _, _ := runCmd(Grep, fs, "/", "", "-r", "apple", "."); !strings.Contains(out, "./a:apple") || !strings.Contains(out, "./dir/b:apple pie") {
		t.Errorf("grep -r = %q", out)
	}
	// Recursive with no file operand defaults to the working directory.
	if out, _, code := runCmd(Grep, fs, "/", "", "-r", "apple"); code != 0 || !strings.Contains(out, "apple pie") {
		t.Errorf("grep -r (no file) = %q code=%d", out, code)
	}
	// Fixed string.
	if out, _, _ := runCmd(Grep, fs, "/", "a.b", "-F", "a.b"); out != "a.b\n" {
		t.Errorf("grep -F = %q", out)
	}
	// Default dialect is BRE: \+ is the operator, a bare + and ( ) are literal.
	if out, _, code := runCmd(Grep, fs, "/", "x111\n", `1\+`); out != "x111\n" || code != 0 {
		t.Errorf("grep BRE \\+ = %q code=%d", out, code)
	}
	if out, _, _ := runCmd(Grep, fs, "/", "a+b\na1b\n", "a+b"); out != "a+b\n" {
		t.Errorf("grep BRE literal + = %q", out)
	}
	if out, _, _ := runCmd(Grep, fs, "/", "(x)\nx\n", `(x)`); out != "(x)\n" {
		t.Errorf("grep BRE literal parens = %q", out)
	}
	if out, _, _ := runCmd(Grep, fs, "/", "ab\ncd\n", `\(ab\)`); out != "ab\n" {
		t.Errorf("grep BRE group = %q", out)
	}
	// -E selects extended: bare + and ( ) are operators.
	if out, _, _ := runCmd(Grep, fs, "/", "x111\ny\n", "-E", "1+"); out != "x111\n" {
		t.Errorf("grep -E + = %q", out)
	}
	if out, _, _ := runCmd(Grep, fs, "/", "ab\ncd\n", "-E", "(ab)"); out != "ab\n" {
		t.Errorf("grep -E group = %q", out)
	}
	// -q: no output, exit status only.
	if out, _, code := runCmd(Grep, fs, "/", "hello\n", "-q", "hello"); out != "" || code != 0 {
		t.Errorf("grep -q match = %q code=%d", out, code)
	}
	if out, _, code := runCmd(Grep, fs, "/", "hello\n", "-q", "zzz"); out != "" || code != 1 {
		t.Errorf("grep -q no-match = %q code=%d", out, code)
	}
	// -o: print only the matched parts, each on its own line.
	if out, _, _ := runCmd(Grep, fs, "/", "foo1bar2\n", "-o", "-E", "[0-9]"); out != "1\n2\n" {
		t.Errorf("grep -o = %q", out)
	}
	// -o with a pattern that can match empty skips the zero-length matches.
	if out, _, _ := runCmd(Grep, fs, "/", "foo\n", "-o", "-E", "o*"); out != "oo\n" {
		t.Errorf("grep -o empty-capable = %q", out)
	}
	// -w: whole-word match.
	if out, _, _ := runCmd(Grep, fs, "/", "foo bar\nfoobar\n", "-w", "foo"); out != "foo bar\n" {
		t.Errorf("grep -w = %q", out)
	}
	// -l: list only the names of files that match, once each.
	if out, _, _ := runCmd(Grep, fs, "/", "", "-l", "apple", "a", "dir/b"); out != "a\ndir/b\n" {
		t.Errorf("grep -l = %q", out)
	}
	// stdin match/no-match exit codes.
	if _, _, code := runCmd(Grep, fs, "/", "hello\n", "hello"); code != 0 {
		t.Error("grep stdin match")
	}
	if _, _, code := runCmd(Grep, fs, "/", "hello\n", "zzz"); code != 1 {
		t.Error("grep no match exit 1")
	}
	// Errors.
	if _, _, code := runCmd(Grep, fs, "/", ""); code != 2 {
		t.Error("grep missing pattern")
	}
	if _, _, code := runCmd(Grep, fs, "/", "", "[", "a"); code != 2 {
		t.Error("grep bad regex")
	}
	if _, _, code := runCmd(Grep, fs, "/", "", "apple", "dir"); code != 2 {
		t.Error("grep dir without -r")
	}
	if _, _, code := runCmd(Grep, fs, "/", "", "apple", "missing"); code != 2 {
		t.Error("grep missing file")
	}
	if _, _, code := runCmd(Grep, fs, "/", "", "-Z", "x"); code != 2 {
		t.Error("grep bad opt")
	}
}

func TestFind(t *testing.T) {
	fs := seed(map[string]string{"/a.txt": "1", "/dir/b.txt": "2", "/dir/c.log": "3"})
	if out, _, _ := runCmd(Find, fs, "/", "", "."); !strings.Contains(out, ".\n") || !strings.Contains(out, "./dir/b.txt") {
		t.Errorf("find = %q", out)
	}
	if out, _, _ := runCmd(Find, fs, "/", "", ".", "-name", "*.txt"); !strings.Contains(out, "./a.txt") || strings.Contains(out, "c.log") {
		t.Errorf("find -name = %q", out)
	}
	if out, _, _ := runCmd(Find, fs, "/", "", ".", "-type", "d"); strings.Contains(out, ".txt") {
		t.Errorf("find -type d = %q", out)
	}
	if out, _, _ := runCmd(Find, fs, "/", "", ".", "-type", "f"); !strings.Contains(out, "./a.txt") {
		t.Errorf("find -type f = %q", out)
	}
	if _, _, code := runCmd(Find, fs, "/", "", "missingroot"); code != 1 {
		t.Error("find missing root")
	}
	if _, _, code := runCmd(Find, fs, "/", "", ".", "-bogus"); code != 1 {
		t.Error("find unknown predicate")
	}
}
