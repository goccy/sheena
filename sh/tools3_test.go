package sh

import (
	"archive/tar"
	"bytes"
	"strings"
	"testing"
)

// TestTarExtractTraversalBlocked: a member whose name climbs out of the
// extraction directory via ".." is refused and cannot overwrite an unrelated
// file, while a well-formed member in the same archive still extracts.
func TestTarExtractTraversalBlocked(t *testing.T) {
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for _, m := range []struct {
		name, body string
	}{
		{"../../secret.txt", "PWNED"},
		{"safe.txt", "ok"},
	} {
		_ = tw.WriteHeader(&tar.Header{Name: m.name, Mode: 0o644, Size: int64(len(m.body)), Typeflag: tar.TypeReg})
		_, _ = tw.Write([]byte(m.body))
	}
	_ = tw.Close()

	fsys := seed(map[string]string{"/secret.txt": "ORIGINAL", "/work/sub/arch.tar": buf.String()})
	_, errOut, code := runCmd(Tar, fsys, "/", "", "-x", "-f", "/work/sub/arch.tar", "-C", "/work/sub")
	if code != 1 || !strings.Contains(errOut, "refusing") {
		t.Errorf("traversal member should be refused: code=%d err=%q", code, errOut)
	}
	if d, _ := fsys.ReadFile("/secret.txt"); string(d) != "ORIGINAL" {
		t.Errorf("../ member overwrote an unrelated file: %q", d)
	}
	if d, _ := fsys.ReadFile("/work/sub/safe.txt"); string(d) != "ok" {
		t.Errorf("safe member should still extract: %q", d)
	}
}

func TestGzipStreams(t *testing.T) {
	// gzip stdin -> stdout, then gunzip stdin -> stdout (roundtrip).
	comp, _, code := runCmd(Gzip, seed(nil), "/", "hello stream\n")
	if code != 0 || comp == "" {
		t.Fatalf("gzip stdin: code=%d", code)
	}
	out, _, _ := runCmd(Gunzip, seed(nil), "/", comp)
	if out != "hello stream\n" {
		t.Errorf("gunzip stdin = %q", out)
	}
	// zcat from stdin.
	if z, _, _ := runCmd(Zcat, seed(nil), "/", comp); z != "hello stream\n" {
		t.Errorf("zcat stdin = %q", z)
	}
	// gzip -c keeps original and writes to stdout.
	fs := seed(map[string]string{"/f": "body"})
	if _, _, c := runCmd(Gzip, fs, "/", "", "-c", "f"); c != 0 {
		t.Fatal("gzip -c")
	}
	if _, err := fs.Stat("/f"); err != nil {
		t.Error("gzip -c should keep original")
	}
	// Errors.
	if _, _, c := runCmd(Gzip, fs, "/", "", "missing"); c != 1 {
		t.Error("gzip missing file")
	}
	if _, _, c := runCmd(Gzip, fs, "/", "", "-Z"); c != 2 {
		t.Error("gzip bad opt")
	}
	if _, _, c := runCmd(Gunzip, fs, "/", "", "-Z"); c != 2 {
		t.Error("gunzip bad opt")
	}
	if _, _, c := runCmd(Gunzip, fs, "/", "notgzip\n"); c != 1 {
		t.Error("gunzip bad stdin")
	}
	if _, _, c := runCmd(Gzip, seed(nil), "/", "", "-c", "missing"); c != 1 {
		t.Error("gzip -c missing")
	}
}

func TestTarStreamsAndDirs(t *testing.T) {
	fs := seed(map[string]string{"/src/a.txt": "A", "/src/sub/b.txt": "B"})
	// Create to stdout (no -f), then extract from stdin.
	archive, _, code := runCmd(Tar, fs, "/", "", "-c", "src")
	if code != 0 || archive == "" {
		t.Fatalf("tar create stdout: code=%d", code)
	}
	dst := seed(nil)
	if _, e, c := runCmd(Tar, dst, "/", archive, "-x"); c != 0 {
		t.Fatalf("tar extract stdin: %s", e)
	}
	if d, _ := dst.ReadFile("/src/a.txt"); string(d) != "A" {
		t.Errorf("extract from stdin = %q", d)
	}
	// Verbose extract lists names.
	dst2 := seed(nil)
	if out, _, _ := runCmd(Tar, dst2, "/", archive, "-xv"); !strings.Contains(out, "src/a.txt") {
		t.Errorf("tar -xv = %q", out)
	}
	// List from stdin.
	if out, _, _ := runCmd(Tar, fs, "/", archive, "-t"); !strings.Contains(out, "src/sub/b.txt") {
		t.Errorf("tar -t stdin = %q", out)
	}
	// -C changes the base directory for create.
	fs2 := seed(map[string]string{"/base/x.txt": "X"})
	arch2, _, _ := runCmd(Tar, fs2, "/", "", "-c", "-C", "base", "x.txt")
	listFS := seed(map[string]string{"/a.tar": arch2})
	if out, _, _ := runCmd(Tar, listFS, "/", "", "-tf", "a.tar"); !strings.Contains(out, "x.txt") {
		t.Errorf("tar -C create = %q", out)
	}
	// Bad archive for extract/list.
	if _, _, c := runCmd(Tar, fs, "/", "", "-xf", "missing.tar"); c != 1 {
		t.Error("tar extract missing archive")
	}
	if _, _, c := runCmd(Tar, fs, "/", "", "-tf", "missing.tar"); c != 1 {
		t.Error("tar list missing archive")
	}
	if _, _, c := runCmd(Tar, fs, "/", "notatar", "-t"); c != 1 {
		t.Error("tar list bad stdin")
	}
}

func TestSedHelpers(t *testing.T) {
	fs := seed(nil)
	// Groups + backreferences. sed's default dialect is BRE, so groups are
	// \(...\); an -E group is (...). A bare paren is a literal in BRE.
	if out, _, _ := runCmd(Sed, fs, "/", "ab\n", `s/\(a\)\(b\)/\2\1/`); out != "ba\n" {
		t.Errorf("sed BRE backref = %q", out)
	}
	if out, _, _ := runCmd(Sed, fs, "/", "ab\n", "-E", `s/(a)(b)/\2\1/`); out != "ba\n" {
		t.Errorf("sed -E backref = %q", out)
	}
	if out, _, _ := runCmd(Sed, fs, "/", "(a)\n", `s/(a)/X/`); out != "X\n" {
		t.Errorf("sed BRE literal paren = %q", out)
	}
	// Literal $ in replacement.
	if out, _, _ := runCmd(Sed, fs, "/", "a\n", "s/a/$/"); out != "$\n" {
		t.Errorf("sed literal $ = %q", out)
	}
	// Escaped non-digit in replacement -> literal char.
	if out, _, _ := runCmd(Sed, fs, "/", "a\n", `s/a/\z/`); out != "z\n" {
		t.Errorf("sed escaped repl = %q", out)
	}
	// Escaped delimiter in pattern.
	if out, _, _ := runCmd(Sed, fs, "/", "a/b\n", `s/a\/b/X/`); out != "X\n" {
		t.Errorf("sed escaped delim = %q", out)
	}
	// Escaped non-delimiter char in pattern (literal dot).
	if out, _, _ := runCmd(Sed, fs, "/", "a.b\n", `s/\./_/`); out != "a_b\n" {
		t.Errorf("sed escaped dot = %q", out)
	}
	// s with print flag.
	if out, _, _ := runCmd(Sed, fs, "/", "a\n", "-n", "s/a/A/p"); out != "A\n" {
		t.Errorf("sed s///p = %q", out)
	}
	// The p flag fires on a match even when the replacement is identical: GNU
	// sed prints the line once per successful substitution, not per text change.
	if out, _, _ := runCmd(Sed, fs, "/", "a\n", "-n", "s/a/a/p"); out != "a\n" {
		t.Errorf("sed s/a/a/p (match, unchanged) = %q, want %q", out, "a\n")
	}
	// No match: p prints nothing.
	if out, _, _ := runCmd(Sed, fs, "/", "b\n", "-n", "s/a/A/p"); out != "" {
		t.Errorf("sed s///p no match = %q, want empty", out)
	}
	// Global p also prints once on match, unchanged or not.
	if out, _, _ := runCmd(Sed, fs, "/", "aa\n", "-n", "s/a/a/gp"); out != "aa\n" {
		t.Errorf("sed s///gp = %q", out)
	}
	// Address regex that does not match leaves line unchanged.
	if out, _, _ := runCmd(Sed, fs, "/", "keep\n", "/zzz/d"); out != "keep\n" {
		t.Errorf("sed addr no match = %q", out)
	}
	// Two-address ranges: numeric, regex, $, single-line, and open-to-EOF.
	in := "l1\nl2\nl3\nl4\nl5\n"
	for _, c := range []struct{ script, want string }{
		{"2,4p", "l2\nl3\nl4\n"},       // numeric range
		{"/l2/,/l4/p", "l2\nl3\nl4\n"}, // regex range
		{"3,$p", "l3\nl4\nl5\n"},       // to last line
		{"2,2p", "l2\n"},               // single line
		{"4,2p", "l4\n"},               // numeric end before start: just the start
		{"/l3/,/no/p", "l3\nl4\nl5\n"}, // end never matches: open to EOF
	} {
		if out, _, _ := runCmd(Sed, fs, "/", in, "-n", c.script); out != c.want {
			t.Errorf("sed -n %q = %q, want %q", c.script, out, c.want)
		}
	}
	// A range with the delete command removes the whole span.
	if out, _, _ := runCmd(Sed, fs, "/", in, "2,4d"); out != "l1\nl5\n" {
		t.Errorf("sed 2,4d = %q", out)
	}
	// A dangling second address is a parse error (a non-address after ',' and a
	// trailing ',' with nothing after it).
	if _, _, c := runCmd(Sed, fs, "/", "x\n", "1,p"); c != 2 {
		t.Error("sed dangling second address")
	}
	if _, _, c := runCmd(Sed, fs, "/", "x\n", "3,"); c != 2 {
		t.Error("sed trailing comma")
	}

	// -i edits files in place and writes nothing to stdout.
	ifs := seed(map[string]string{"/f": "hello\nworld\n", "/g": "foo\n"})
	if out, _, code := runCmd(Sed, ifs, "/", "", "-i", "s/o/0/g", "f", "g"); out != "" || code != 0 {
		t.Errorf("sed -i stdout = %q code=%d", out, code)
	}
	if d, _ := ifs.ReadFile("/f"); string(d) != "hell0\nw0rld\n" {
		t.Errorf("sed -i f = %q", d)
	}
	if d, _ := ifs.ReadFile("/g"); string(d) != "f00\n" {
		t.Errorf("sed -i g = %q", d)
	}
	// -i on a missing file reports an error.
	if _, _, code := runCmd(Sed, ifs, "/", "", "-i", "s/x/y/", "nope.txt"); code != 2 {
		t.Error("sed -i missing file")
	}
	// -i with no file operand is an error.
	if _, _, code := runCmd(Sed, ifs, "/", "", "-i", "s/x/y/"); code != 2 {
		t.Error("sed -i no files")
	}

	// y/// transliterates characters positionally.
	if out, _, _ := runCmd(Sed, fs, "/", "cab\n", "y/abc/xyz/"); out != "zxy\n" {
		t.Errorf("sed y = %q", out)
	}
	// Mismatched y set lengths are a parse error.
	if _, _, c := runCmd(Sed, fs, "/", "x\n", "y/abc/xy/"); c != 2 {
		t.Error("sed y length mismatch")
	}

	// { ... } command groups apply all inner commands under the group's address.
	if out, _, _ := runCmd(Sed, fs, "/", "a\nA1\nA2\nb\n", "-n", "/A1/,/A2/{s/A/Z/g;p}"); out != "Z1\nZ2\n" {
		t.Errorf("sed range block = %q", out)
	}
	if out, _, _ := runCmd(Sed, fs, "/", "a\nb\nc\n", "/b/{s/b/B/;s/$/!/}"); out != "a\nB!\nc\n" {
		t.Errorf("sed block multi = %q", out)
	}
	if out, _, _ := runCmd(Sed, fs, "/", "a\nb\nc\n", "2{d};3{s/./Z/}"); out != "a\nZ\n" {
		t.Errorf("sed two blocks = %q", out)
	}
	if out, _, _ := runCmd(Sed, fs, "/", "a\nb\n", "1{q}"); out != "a\n" {
		t.Errorf("sed block q = %q", out)
	}
	// An unmatched brace is a parse error.
	if _, _, c := runCmd(Sed, fs, "/", "x\n", "/a/{p"); c != 2 {
		t.Error("sed unmatched brace")
	}
	// A stray trailing } (no opening {) is rejected, not silently ignored.
	for _, bad := range []string{"p}", "2p}", "s/a/X/}", "d}"} {
		if _, _, c := runCmd(Sed, fs, "/", "a\n", "-n", bad); c != 2 {
			t.Errorf("sed %q should be a parse error", bad)
		}
	}
	// An unknown s/// flag is rejected.
	if _, _, c := runCmd(Sed, fs, "/", "a\n", "s/a/X/z"); c != 2 {
		t.Error("sed unknown s flag")
	}
	// The s///N occurrence flag replaces the Nth match (and Nth-onward with g).
	for _, c := range []struct{ script, in, want string }{
		{"s/,/;/3", "a,b,c,d\n", "a,b,c;d\n"},
		{"s/a/X/2", "aaaa\n", "aXaa\n"},
		{"s/a/X/2g", "aaaa\n", "aXXX\n"},
		{"s/a/X/3g", "aaaa\n", "aaXX\n"},
		{"s/a/X/9", "aaaa\n", "aaaa\n"}, // fewer than 9 matches: unchanged
	} {
		if out, _, _ := runCmd(Sed, fs, "/", c.in, c.script); out != c.want {
			t.Errorf("sed %q = %q, want %q", c.script, out, c.want)
		}
	}
	// s///0 is an error.
	if _, _, c := runCmd(Sed, fs, "/", "a\n", "s/a/X/0"); c != 2 {
		t.Error("sed s///0 should error")
	}

	// GNU 0,/re/ lets the end regex match on the first line (1,/re/ does not).
	if out, _, _ := runCmd(Sed, fs, "/", "a\nb\nc\n", "-n", "0,/a/p"); out != "a\n" {
		t.Errorf("sed 0,/a/ = %q", out)
	}
	if out, _, _ := runCmd(Sed, fs, "/", "a\nb\nc\n", "-n", "1,/a/p"); out != "a\nb\nc\n" {
		t.Errorf("sed 1,/a/ = %q", out)
	}
	if out, _, _ := runCmd(Sed, fs, "/", "a\nb\nc\nb\n", "-n", "0,/b/p"); out != "a\nb\n" {
		t.Errorf("sed 0,/b/ = %q", out)
	}
	// Bad s command.
	if _, _, c := runCmd(Sed, fs, "/", "x\n", "s/a"); c != 2 {
		t.Error("sed bad s")
	}
	// Unterminated address regex.
	if _, _, c := runCmd(Sed, fs, "/", "x\n", "/abc"); c != 2 {
		t.Error("sed unterminated addr")
	}
}

func TestDiffMultilineRange(t *testing.T) {
	fs := seed(map[string]string{
		"/a": "1\n2\n3\n4\n",
		"/b": "1\nX\nY\n4\n",
	})
	out, _, _ := runCmd(Diff, fs, "/", "", "a", "b")
	if !strings.HasPrefix(out, "2,3c2,3\n") {
		t.Errorf("diff multiline range = %q", out)
	}
}

func TestCutRangeErrors(t *testing.T) {
	fs := seed(map[string]string{"/c": "a,b,c\n"})
	if _, _, code := runCmd(Cut, fs, "/", "", "-d,", "-f1-x", "c"); code != 2 {
		t.Error("cut bad range hi")
	}
	if _, _, code := runCmd(Cut, fs, "/", "", "-d,", "-fx-2", "c"); code != 2 {
		t.Error("cut bad range lo")
	}
	// Leading -M range and to-end.
	if out, _, _ := runCmd(Cut, fs, "/", "", "-d,", "-f-2", "c"); out != "a,b\n" {
		t.Errorf("cut -f-2 = %q", out)
	}
}

func TestTrSqueezeDelete(t *testing.T) {
	// -d with -s: delete set1, then squeeze set1 too.
	fs := seed(nil)
	if out, _, _ := runCmd(Tr, fs, "/", "aabbcc", "-ds", "a", "b"); out == "" {
		t.Errorf("tr -ds = %q", out)
	}
}

func TestTrComplement(t *testing.T) {
	fs := seed(nil)
	// -cd: delete the characters NOT in the set.
	if out, _, _ := runCmd(Tr, fs, "/", "a1b2c3", "-cd", "0-9"); out != "123" {
		t.Errorf("tr -cd = %q", out)
	}
	// -c translate: every character not in SET1 maps to SET2's last character.
	if out, _, _ := runCmd(Tr, fs, "/", "ab12cd", "-c", "a-z", "*"); out != "ab**cd" {
		t.Errorf("tr -c translate = %q", out)
	}
	// -cs: translate the complement, then squeeze the runs.
	if out, _, _ := runCmd(Tr, fs, "/", "foo, bar; baz", "-cs", "a-zA-Z", "\n"); out != "foo\nbar\nbaz" {
		t.Errorf("tr -cs = %q", out)
	}
	// -C is an accepted spelling of -c.
	if out, _, _ := runCmd(Tr, fs, "/", "a1b", "-Cd", "a-z"); out != "ab" {
		t.Errorf("tr -Cd = %q", out)
	}
}

func TestGatherInputDash(t *testing.T) {
	// A "-" operand reads stdin and mixes with files.
	fs := seed(map[string]string{"/f": "file\n"})
	if out, _, _ := runCmd(Cat, fs, "/", "in\n", "-", "f"); out != "in\nfile\n" {
		t.Errorf("cat - f = %q", out)
	}
	// stringLines on empty input yields nothing.
	if out, _, _ := runCmd(Sort, seed(nil), "/", ""); out != "" {
		t.Errorf("sort empty = %q", out)
	}
}
