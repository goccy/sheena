package sh

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestSort(t *testing.T) {
	fs := seed(map[string]string{"/n": "3\n1\n2\n1\n", "/w": "Banana\napple\nCherry\n"})
	if out, _, _ := runCmd(Sort, fs, "/", "", "n"); out != "1\n1\n2\n3\n" {
		t.Errorf("sort = %q", out)
	}
	if out, _, _ := runCmd(Sort, fs, "/", "", "-n", "-u", "n"); out != "1\n2\n3\n" {
		t.Errorf("sort -nu = %q", out)
	}
	if out, _, _ := runCmd(Sort, fs, "/", "", "-r", "n"); out != "3\n2\n1\n1\n" {
		t.Errorf("sort -r = %q", out)
	}
	if out, _, _ := runCmd(Sort, fs, "/", "", "-f", "w"); out != "apple\nBanana\nCherry\n" {
		t.Errorf("sort -f = %q", out)
	}
	if out, _, _ := runCmd(Sort, fs, "/", "c\na\nb\n"); out != "a\nb\nc\n" {
		t.Errorf("sort stdin = %q", out)
	}
	// -b ignores leading blanks when comparing.
	if out, _, _ := runCmd(Sort, fs, "/", "  b\n a\nc\n", "-b"); out != " a\n  b\nc\n" {
		t.Errorf("sort -b = %q", out)
	}
	if _, _, code := runCmd(Sort, fs, "/", "", "-Z"); code != 2 {
		t.Error("sort bad opt")
	}
}

func TestSortKeys(t *testing.T) {
	fs := seed(map[string]string{
		"/csv":  "carol,30\nalice,10\nbob,20\ndave,10\n",
		"/cols": "a 3\nb 1\nc 2\n",
	})
	cases := []struct {
		name string
		args []string
		want string
	}{
		{"field sep by name", []string{"-t,", "-k1", "/csv"}, "alice,10\nbob,20\ncarol,30\ndave,10\n"},
		{"field sep numeric", []string{"-t,", "-k2", "-n", "/csv"}, "alice,10\ndave,10\nbob,20\ncarol,30\n"},
		{"per-key numeric reverse", []string{"-t,", "-k2,2nr", "/csv"}, "carol,30\nbob,20\nalice,10\ndave,10\n"},
		{"whitespace default sep", []string{"-k2", "-n", "/cols"}, "b 1\nc 2\na 3\n"},
		{"key beyond fields falls back to line", []string{"-k3", "/cols"}, "a 3\nb 1\nc 2\n"},
		{"char offset accepted and ignored", []string{"-t,", "-k1.2", "/csv"}, "alice,10\nbob,20\ncarol,30\ndave,10\n"},
	}
	for _, c := range cases {
		out, _, code := runCmd(Sort, fs, "/", "", c.args...)
		if code != 0 {
			t.Errorf("%s: exit %d", c.name, code)
		}
		if out != c.want {
			t.Errorf("%s: got %q, want %q", c.name, out, c.want)
		}
	}

	// Invalid key definitions are usage errors.
	for _, bad := range [][]string{
		{"-k0", "/csv"},   // field number must be >= 1
		{"-kx", "/csv"},   // no field number
		{"-k2z", "/csv"},  // bad ordering option
		{"-k2,x", "/csv"}, // bad end field
		{"-k", "/csv"},    // -k requires an argument (consumes /csv, then no operand still parses)
	} {
		if _, _, code := runCmd(Sort, fs, "/", "", bad...); code == 0 {
			t.Errorf("expected error for args %v", bad)
		}
	}
}

func TestCut(t *testing.T) {
	fs := seed(map[string]string{"/c": "a,b,c,d\ne,f,g,h\n", "/t": "x\ty\tz\n", "/plain": "nodelim\n"})
	if out, _, _ := runCmd(Cut, fs, "/", "", "-d,", "-f2", "c"); out != "b\nf\n" {
		t.Errorf("cut -f2 = %q", out)
	}
	if out, _, _ := runCmd(Cut, fs, "/", "", "-d,", "-f2,4", "c"); out != "b,d\nf,h\n" {
		t.Errorf("cut list = %q", out)
	}
	if out, _, _ := runCmd(Cut, fs, "/", "", "-d,", "-f2-", "c"); out != "b,c,d\nf,g,h\n" {
		t.Errorf("cut range-open = %q", out)
	}
	if out, _, _ := runCmd(Cut, fs, "/", "", "-c1-3", "c"); out != "a,b\ne,f\n" {
		t.Errorf("cut -c = %q", out)
	}
	// Tab default delim.
	if out, _, _ := runCmd(Cut, fs, "/", "", "-f1", "t"); out != "x\n" {
		t.Errorf("cut default delim = %q", out)
	}
	// No delimiter -> whole line.
	if out, _, _ := runCmd(Cut, fs, "/", "", "-d,", "-f2", "plain"); out != "nodelim\n" {
		t.Errorf("cut nodelim = %q", out)
	}
	// -s suppresses lines that have no delimiter.
	if out, _, _ := runCmd(Cut, fs, "/", "a,b\nnodelim\nc,d\n", "-d,", "-f1", "-s"); out != "a\nc\n" {
		t.Errorf("cut -s = %q", out)
	}
	// A multi-character delimiter is rejected.
	if _, _, code := runCmd(Cut, fs, "/", "a::b\n", "-d::", "-f2"); code != 2 {
		t.Error("cut multi-char delim")
	}
	// -d and -s are meaningful only with fields, not -c.
	if _, _, code := runCmd(Cut, fs, "/", "x\n", "-c1", "-d,"); code != 2 {
		t.Error("cut -d with -c")
	}
	if _, _, code := runCmd(Cut, fs, "/", "x\n", "-c1", "-s"); code != 2 {
		t.Error("cut -s with -c")
	}
	if _, _, code := runCmd(Cut, fs, "/", "", "c"); code != 2 {
		t.Error("cut needs -f or -c")
	}
	if _, _, code := runCmd(Cut, fs, "/", "", "-fx", "c"); code != 2 {
		t.Error("cut invalid list")
	}
}

func TestTr(t *testing.T) {
	fs := seed(nil)
	if out, _, _ := runCmd(Tr, fs, "/", "hello", "a-z", "A-Z"); out != "HELLO" {
		t.Errorf("tr = %q", out)
	}
	if out, _, _ := runCmd(Tr, fs, "/", "hello", "-d", "l"); out != "heo" {
		t.Errorf("tr -d = %q", out)
	}
	if out, _, _ := runCmd(Tr, fs, "/", "aaabbb", "-s", "a-z"); out != "ab" {
		t.Errorf("tr -s = %q", out)
	}
	// SET2 shorter than SET1: extra chars map to last of SET2.
	if out, _, _ := runCmd(Tr, fs, "/", "abc", "abc", "x"); out != "xxx" {
		t.Errorf("tr short set2 = %q", out)
	}
	// Escapes: \n, \t.
	if out, _, _ := runCmd(Tr, fs, "/", "a\nb\nc", "-d", "\\n"); out != "abc" {
		t.Errorf("tr -d escape = %q", out)
	}
	if out, _, _ := runCmd(Tr, fs, "/", "a\tb", "\\t", " "); out != "a b" {
		t.Errorf("tr \\t = %q", out)
	}
	// POSIX classes: case conversion.
	if out, _, _ := runCmd(Tr, fs, "/", "Hello World", "[:upper:]", "[:lower:]"); out != "hello world" {
		t.Errorf("tr [:upper:] [:lower:] = %q", out)
	}
	if out, _, _ := runCmd(Tr, fs, "/", "a1b2c3", "-d", "[:digit:]"); out != "abc" {
		t.Errorf("tr -d [:digit:] = %q", out)
	}
	// Octal escape (\101 == 'A').
	if out, _, _ := runCmd(Tr, fs, "/", "A", "\\101", "z"); out != "z" {
		t.Errorf("tr octal = %q", out)
	}
	if _, _, code := runCmd(Tr, fs, "/", "", "abc"); code != 1 {
		t.Error("tr missing set2")
	}
}

func TestUniq(t *testing.T) {
	fs := seed(map[string]string{"/u": "a\na\nb\nc\nc\nc\n", "/i": "X\nx\ny\n"})
	if out, _, _ := runCmd(Uniq, fs, "/", "", "u"); out != "a\nb\nc\n" {
		t.Errorf("uniq = %q", out)
	}
	if out, _, _ := runCmd(Uniq, fs, "/", "", "-c", "u"); out != "      2 a\n      1 b\n      3 c\n" {
		t.Errorf("uniq -c = %q", out)
	}
	if out, _, _ := runCmd(Uniq, fs, "/", "", "-d", "u"); out != "a\nc\n" {
		t.Errorf("uniq -d = %q", out)
	}
	if out, _, _ := runCmd(Uniq, fs, "/", "", "-u", "u"); out != "b\n" {
		t.Errorf("uniq -u = %q", out)
	}
	if out, _, _ := runCmd(Uniq, fs, "/", "", "-i", "i"); out != "X\ny\n" {
		t.Errorf("uniq -i = %q", out)
	}
	// -f N skips leading fields before comparing.
	if out, _, _ := runCmd(Uniq, fs, "/", "1 a\n2 a\n3 b\n", "-f1"); out != "1 a\n3 b\n" {
		t.Errorf("uniq -f1 = %q", out)
	}
	// -s N skips leading characters.
	if out, _, _ := runCmd(Uniq, fs, "/", "xa\nya\nzb\n", "-s1"); out != "xa\nzb\n" {
		t.Errorf("uniq -s1 = %q", out)
	}
	// -w N compares at most N characters.
	if out, _, _ := runCmd(Uniq, fs, "/", "abx\naby\nzzz\n", "-w2"); out != "abx\nzzz\n" {
		t.Errorf("uniq -w2 = %q", out)
	}
	if _, _, code := runCmd(Uniq, fs, "/", "", "-fx"); code != 2 {
		t.Error("uniq bad -f")
	}
	if _, _, code := runCmd(Uniq, fs, "/", "", "-Z"); code != 2 {
		t.Error("uniq bad opt")
	}
}

func TestRevTac(t *testing.T) {
	fs := seed(map[string]string{"/f": "abc\ndef\n"})
	if out, _, _ := runCmd(Rev, fs, "/", "", "f"); out != "cba\nfed\n" {
		t.Errorf("rev = %q", out)
	}
	if out, _, _ := runCmd(Tac, fs, "/", "", "f"); out != "def\nabc\n" {
		t.Errorf("tac = %q", out)
	}
}

func TestNl(t *testing.T) {
	fs := seed(map[string]string{"/f": "a\n\nb\n"})
	out, _, _ := runCmd(Nl, fs, "/", "", "f")
	if !strings.Contains(out, "     1\ta") || !strings.Contains(out, "     2\tb") {
		t.Errorf("nl = %q", out)
	}
	if out, _, _ := runCmd(Nl, fs, "/", "", "-b", "a", "f"); !strings.Contains(out, "     2\t\n") {
		t.Errorf("nl -ba = %q", out)
	}
	if _, _, code := runCmd(Nl, fs, "/", "", "-Z"); code != 2 {
		t.Error("nl bad opt")
	}
}

func TestSeqOverflow(t *testing.T) {
	// A huge step from near max-int must stop on overflow, not loop forever.
	last := strconv.Itoa(int(^uint(0) >> 1)) // maxint
	out, _, code := runCmd(Seq, seed(nil), "/", "", last, "1000000000", last)
	if code != 0 {
		t.Errorf("seq overflow: code=%d", code)
	}
	if strings.Count(out, "\n") > 2 {
		t.Errorf("seq overflow should print at most a couple of values, got %d lines", strings.Count(out, "\n"))
	}
}

// TestSeqEqualWidthInterruptible: `seq -w` with a huge LAST must not pre-allocate
// a slice of every term (a single command could otherwise exhaust host memory)
// and must honor the context deadline like the plain path. With an already-
// canceled context it must return promptly instead of buffering gigabytes.
func TestSeqEqualWidthInterruptible(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	var out, errb strings.Builder
	ec := &ExecContext{
		Ctx:    ctx,
		Args:   []string{"seq", "-w", "1", "2000000000"},
		Dir:    "/",
		Stdin:  strings.NewReader(""),
		Stdout: &out,
		Stderr: &errb,
		FS:     seed(nil),
	}
	done := make(chan struct{})
	go func() { _ = Seq.Run(ec); close(done) }()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("seq -w did not honor the canceled context (pre-allocated or non-interruptible)")
	}
}

func TestSeq(t *testing.T) {
	fs := seed(nil)
	if out, _, _ := runCmd(Seq, fs, "/", "", "3"); out != "1\n2\n3\n" {
		t.Errorf("seq LAST = %q", out)
	}
	if out, _, _ := runCmd(Seq, fs, "/", "", "2", "4"); out != "2\n3\n4\n" {
		t.Errorf("seq FIRST LAST = %q", out)
	}
	if out, _, _ := runCmd(Seq, fs, "/", "", "1", "2", "5"); out != "1\n3\n5\n" {
		t.Errorf("seq step = %q", out)
	}
	if out, _, _ := runCmd(Seq, fs, "/", "", "3", "-1", "1"); out != "3\n2\n1\n" {
		t.Errorf("seq negative = %q", out)
	}
	if _, _, code := runCmd(Seq, fs, "/", "", "a"); code != 2 {
		t.Error("seq bad int")
	}
	if _, _, code := runCmd(Seq, fs, "/", "", "1", "0", "3"); code != 2 {
		t.Error("seq zero step")
	}
	if _, _, code := runCmd(Seq, fs, "/", ""); code != 2 {
		t.Error("seq no operand")
	}
	// Floating-point operands set the output precision.
	if out, _, _ := runCmd(Seq, fs, "/", "", "1", "0.5", "2"); out != "1.0\n1.5\n2.0\n" {
		t.Errorf("seq float = %q", out)
	}
	// -s SEP joins with a custom separator and a trailing newline.
	if out, _, _ := runCmd(Seq, fs, "/", "", "-s", ",", "1", "3"); out != "1,2,3\n" {
		t.Errorf("seq -s = %q", out)
	}
	// -w pads to equal width with leading zeros.
	if out, _, _ := runCmd(Seq, fs, "/", "", "-w", "8", "10"); out != "08\n09\n10\n" {
		t.Errorf("seq -w = %q", out)
	}
	// A negative first operand is an operand, not an option; -w keeps the sign.
	if out, _, _ := runCmd(Seq, fs, "/", "", "-w", "-1", "1"); out != "-1\n00\n01\n" {
		t.Errorf("seq -w negative = %q", out)
	}
	// Combined short options (-w and -s together).
	if out, _, _ := runCmd(Seq, fs, "/", "", "-ws:", "9", "10"); out != "09:10\n" {
		t.Errorf("seq -ws = %q", out)
	}
	// An empty sequence (wrong direction) prints nothing, for either step sign.
	if out, _, code := runCmd(Seq, fs, "/", "", "3", "1"); out != "" || code != 0 {
		t.Errorf("seq empty = %q code=%d", out, code)
	}
	if out, _, _ := runCmd(Seq, fs, "/", "", "1", "-1", "3"); out != "" {
		t.Errorf("seq negative-step wrong direction = %q", out)
	}
	if _, _, code := runCmd(Seq, fs, "/", "", "-Z", "3"); code != 2 {
		t.Error("seq bad opt")
	}
	if _, _, code := runCmd(Seq, fs, "/", "", "-s"); code != 2 {
		t.Error("seq -s missing value")
	}
}

func TestTee(t *testing.T) {
	fs := seed(nil)
	out, _, _ := runCmd(Tee, fs, "/", "data\n", "a.txt", "b.txt")
	if out != "data\n" {
		t.Errorf("tee stdout = %q", out)
	}
	if d, _ := fs.ReadFile("/a.txt"); string(d) != "data\n" {
		t.Errorf("tee file = %q", d)
	}
	// Append.
	runCmd(Tee, fs, "/", "more\n", "-a", "a.txt")
	if d, _ := fs.ReadFile("/a.txt"); string(d) != "data\nmore\n" {
		t.Errorf("tee -a = %q", d)
	}
	// Error opening a directory as a file.
	_ = fs.Mkdir("/d", 0o755)
	if _, _, code := runCmd(Tee, fs, "/", "x", "d"); code != 1 {
		t.Error("tee dir target")
	}
	if _, _, code := runCmd(Tee, fs, "/", "", "-Z"); code != 2 {
		t.Error("tee bad opt")
	}
}

func TestBase64(t *testing.T) {
	fs := seed(map[string]string{"/f": "data"})
	if out, _, _ := runCmd(Base64, fs, "/", "", "f"); out != "ZGF0YQ==\n" {
		t.Errorf("base64 = %q", out)
	}
	if out, _, _ := runCmd(Base64, fs, "/", "", "-w", "0", "f"); out != "ZGF0YQ==\n" {
		t.Errorf("base64 -w0 = %q", out)
	}
	if out, _, _ := runCmd(Base64, fs, "/", "ZGF0YQ==\n", "-d"); out != "data" {
		t.Errorf("base64 -d = %q", out)
	}
	// Wrapping at small width.
	if out, _, _ := runCmd(Base64, fs, "/", "aaaaaa", "-w", "4"); !strings.Contains(out, "\n") {
		t.Errorf("base64 wrap = %q", out)
	}
	if _, _, code := runCmd(Base64, fs, "/", "!!!notb64", "-d"); code != 1 {
		t.Error("base64 bad decode")
	}
	if _, _, code := runCmd(Base64, fs, "/", "", "-w", "x"); code != 1 {
		t.Error("base64 bad wrap")
	}
}

func TestBasenameDirname(t *testing.T) {
	fs := seed(nil)
	if out, _, _ := runCmd(Basename, fs, "/", "", "/a/b/c.txt"); out != "c.txt\n" {
		t.Errorf("basename = %q", out)
	}
	if out, _, _ := runCmd(Basename, fs, "/", "", "/a/b/c.txt", ".txt"); out != "c\n" {
		t.Errorf("basename suffix = %q", out)
	}
	// -a treats every operand as a path.
	if out, _, _ := runCmd(Basename, fs, "/", "", "-a", "/a/b", "/c/d.txt"); out != "b\nd.txt\n" {
		t.Errorf("basename -a = %q", out)
	}
	// -s SUFFIX strips the suffix from each operand (and implies -a).
	if out, _, _ := runCmd(Basename, fs, "/", "", "-s", ".txt", "/x/y.txt", "z.txt"); out != "y\nz\n" {
		t.Errorf("basename -s = %q", out)
	}
	// The default form rejects a third operand.
	if _, _, code := runCmd(Basename, fs, "/", "", "a", "b", "c"); code != 1 {
		t.Error("basename extra operand")
	}
	if _, _, code := runCmd(Basename, fs, "/", ""); code != 1 {
		t.Error("basename missing")
	}
	if out, _, _ := runCmd(Dirname, fs, "/", "", "/a/b/c.txt"); out != "/a/b\n" {
		t.Errorf("dirname = %q", out)
	}
	// POSIX dirname strips trailing slashes before removing the last component.
	for _, c := range []struct{ in, want string }{
		{"/a/b/", "/a\n"},
		{"/usr/", "/\n"},
		{"dir/", ".\n"},
		{"/", "/\n"},
		{"a", ".\n"},
	} {
		if out, _, _ := runCmd(Dirname, fs, "/", "", c.in); out != c.want {
			t.Errorf("dirname %q = %q, want %q", c.in, out, c.want)
		}
	}
	// Multiple operands each print their directory.
	if out, _, _ := runCmd(Dirname, fs, "/", "", "/a/b/", "x/y"); out != "/a\nx\n" {
		t.Errorf("dirname multi = %q", out)
	}
	if _, _, code := runCmd(Dirname, fs, "/", ""); code != 1 {
		t.Error("dirname missing")
	}
}

func TestChecksums(t *testing.T) {
	fs := seed(map[string]string{"/f": "abc"})
	if out, _, _ := runCmd(Md5sum, fs, "/", "", "f"); out != "900150983cd24fb0d6963f7d28e17f72  f\n" {
		t.Errorf("md5sum = %q", out)
	}
	if out, _, _ := runCmd(Sha1sum, fs, "/", "", "f"); out != "a9993e364706816aba3e25717850c26c9cd0d89d  f\n" {
		t.Errorf("sha1sum = %q", out)
	}
	if out, _, _ := runCmd(Sha256sum, fs, "/", "", "f"); !strings.HasPrefix(out, "ba7816bf8f01cfea414140de5dae2223") {
		t.Errorf("sha256sum = %q", out)
	}
	if out, _, _ := runCmd(Md5sum, fs, "/", "abc"); !strings.HasSuffix(out, "  -\n") {
		t.Errorf("md5sum stdin = %q", out)
	}
	if _, _, code := runCmd(Sha256sum, fs, "/", "", "missing"); code != 1 {
		t.Error("checksum missing file")
	}
}

func TestGzipRoundtrip(t *testing.T) {
	fs := seed(map[string]string{"/f.txt": "hello gzip\n"})
	// Compress replaces file with file.gz.
	if _, _, code := runCmd(Gzip, fs, "/", "", "f.txt"); code != 0 {
		t.Fatal("gzip")
	}
	if _, err := fs.Stat("/f.txt"); err == nil {
		t.Error("original should be removed")
	}
	// zcat decompresses to stdout.
	if out, _, _ := runCmd(Zcat, fs, "/", "", "f.txt.gz"); out != "hello gzip\n" {
		t.Errorf("zcat = %q", out)
	}
	// gunzip restores the original.
	if _, _, code := runCmd(Gunzip, fs, "/", "", "f.txt.gz"); code != 0 {
		t.Fatal("gunzip")
	}
	if d, _ := fs.ReadFile("/f.txt"); string(d) != "hello gzip\n" {
		t.Errorf("gunzip restore = %q", d)
	}
}

func TestGzipStreamAndFlags(t *testing.T) {
	fs := seed(map[string]string{"/k.txt": "keep\n"})
	// -c writes to stdout and -k keeps the input.
	out, _, _ := runCmd(Gzip, fs, "/", "", "-k", "k.txt")
	if _, err := fs.Stat("/k.txt"); err != nil {
		t.Error("-k should keep original")
	}
	_ = out
	// Stdin -> stdout compress then decompress via gunzip -c requires a stream;
	// verify gzip stdin then gunzip stdin roundtrip through the helpers.
	comp, _ := gzCompress([]byte("stream\n"))
	fs2 := seed(map[string]string{"/a.gz": string(comp)})
	if o, _, _ := runCmd(Gunzip, fs2, "/", "", "-c", "a.gz"); o != "stream\n" {
		t.Errorf("gunzip -c = %q", o)
	}
	// Unknown suffix error.
	if _, _, code := runCmd(Gunzip, fs2, "/", "", "a.gz.x"); code != 1 {
		t.Error("gunzip missing file")
	}
	fs3 := seed(map[string]string{"/plain": string(comp)})
	if _, _, code := runCmd(Gunzip, fs3, "/", "", "plain"); code != 1 {
		t.Error("gunzip unknown suffix")
	}
	if _, _, code := runCmd(Zcat, seed(map[string]string{"/bad": "notgzip"}), "/", "", "bad"); code != 1 {
		t.Error("zcat bad gzip")
	}
}

func TestTar(t *testing.T) {
	fs := seed(map[string]string{"/src/a.txt": "A", "/src/sub/b.txt": "B"})
	// Create.
	if _, e, code := runCmd(Tar, fs, "/", "", "-cf", "arch.tar", "src"); code != 0 {
		t.Fatalf("tar create: %s", e)
	}
	// List.
	out, _, _ := runCmd(Tar, fs, "/", "", "-tf", "arch.tar")
	if !strings.Contains(out, "src/a.txt") || !strings.Contains(out, "src/sub/b.txt") {
		t.Errorf("tar list = %q", out)
	}
	// Extract into a fresh location.
	_ = fs.RemoveAll("/src")
	if _, e, code := runCmd(Tar, fs, "/", "", "-xf", "arch.tar"); code != 0 {
		t.Fatalf("tar extract: %s", e)
	}
	if d, _ := fs.ReadFile("/src/sub/b.txt"); string(d) != "B" {
		t.Errorf("tar extract content = %q", d)
	}
	// Gzip variant + traditional cluster form.
	if _, _, code := runCmd(Tar, fs, "/", "", "czf", "a.tgz", "src"); code != 0 {
		t.Fatal("tar czf")
	}
	if out, _, _ := runCmd(Tar, fs, "/", "", "tzf", "a.tgz"); !strings.Contains(out, "src/a.txt") {
		t.Errorf("tar tzf = %q", out)
	}
	// Errors.
	if _, _, code := runCmd(Tar, fs, "/", ""); code != 2 {
		t.Error("tar no mode")
	}
	if _, _, code := runCmd(Tar, fs, "/", "", "-cf", "x.tar", "nonexistent"); code != 1 {
		t.Error("tar missing member")
	}
	if _, _, code := runCmd(Tar, fs, "/", "", "-Qf", "x"); code != 2 {
		t.Error("tar bad opt")
	}
}

func TestSed(t *testing.T) {
	fs := seed(map[string]string{"/f": "hello world\nhello there\ngoodbye\n"})
	if out, _, _ := runCmd(Sed, fs, "/", "", "s/hello/hi/", "f"); out != "hi world\nhi there\ngoodbye\n" {
		t.Errorf("sed s = %q", out)
	}
	if out, _, _ := runCmd(Sed, fs, "/", "", "s/l/L/g", "f"); !strings.Contains(out, "heLLo worLd") {
		t.Errorf("sed g = %q", out)
	}
	if out, _, _ := runCmd(Sed, fs, "/", "", "s/HELLO/hi/i", "f"); !strings.HasPrefix(out, "hi world") {
		t.Errorf("sed i = %q", out)
	}
	// -n with p prints only matched.
	if out, _, _ := runCmd(Sed, fs, "/", "", "-n", "/goodbye/p", "f"); out != "goodbye\n" {
		t.Errorf("sed -n /re/p = %q", out)
	}
	// delete by line number.
	if out, _, _ := runCmd(Sed, fs, "/", "", "2d", "f"); out != "hello world\ngoodbye\n" {
		t.Errorf("sed 2d = %q", out)
	}
	// $ address.
	if out, _, _ := runCmd(Sed, fs, "/", "", "-n", "$p", "f"); out != "goodbye\n" {
		t.Errorf("sed $p = %q", out)
	}
	// backreference & and \1.
	if out, _, _ := runCmd(Sed, fs, "/", "abc\n", "s/b/[&]/"); out != "a[b]c\n" {
		t.Errorf("sed & = %q", out)
	}
	// q quits.
	if out, _, _ := runCmd(Sed, fs, "/", "", "2q", "f"); out != "hello world\nhello there\n" {
		t.Errorf("sed q = %q", out)
	}
	// -e.
	if out, _, _ := runCmd(Sed, fs, "/", "", "-e", "s/o/0/g", "f"); !strings.Contains(out, "hell0 w0rld") {
		t.Errorf("sed -e = %q", out)
	}
	// Multiple -e scripts are all applied (previously only the last ran).
	if out, _, _ := runCmd(Sed, fs, "/", "", "-e", "s/hello/hi/", "-e", "s/world/earth/", "f"); !strings.HasPrefix(out, "hi earth") {
		t.Errorf("sed multiple -e = %q", out)
	}
	// A ';' inside the pattern/replacement is not a command separator.
	if out, _, _ := runCmd(Sed, fs, "/", "a;b\n", "s/;/,/"); out != "a,b\n" {
		t.Errorf("sed ';' in pattern = %q", out)
	}
	if out, _, _ := runCmd(Sed, fs, "/", "a;b\nc\n", "-n", "/;/p"); out != "a;b\n" {
		t.Errorf("sed /;/ address = %q", out)
	}
	// ';'-separated commands still split at the top level.
	if out, _, _ := runCmd(Sed, fs, "/", "ab\n", "s/a/x/;s/b/y/"); out != "xy\n" {
		t.Errorf("sed ';'-separated = %q", out)
	}
	// Errors.
	if _, _, code := runCmd(Sed, fs, "/", ""); code != 2 {
		t.Error("sed no script")
	}
	if _, _, code := runCmd(Sed, fs, "/", "", "Z", "f"); code != 2 {
		t.Error("sed unknown command")
	}
	if _, _, code := runCmd(Sed, fs, "/", "", "s/[/x/", "f"); code != 2 {
		t.Error("sed bad regex")
	}
}

func TestDiffTooLarge(t *testing.T) {
	// Two large files whose n*m exceeds the cap are refused rather than allowed
	// to allocate a multi-GB LCS table.
	var a, b strings.Builder
	for i := range 5000 {
		fmt.Fprintf(&a, "a%d\n", i)
		fmt.Fprintf(&b, "b%d\n", i) // fully dissimilar -> worst case
	}
	fs := seed(map[string]string{"/a": a.String(), "/b": b.String()})
	if _, e, code := runCmd(Diff, fs, "/", "", "a", "b"); code != 2 || !strings.Contains(e, "too large") {
		t.Errorf("large diff should be refused: code=%d err=%q", code, e)
	}
}

func TestDiff(t *testing.T) {
	fs := seed(map[string]string{
		"/a": "one\ntwo\nthree\n",
		"/b": "one\n2\nthree\n",
		"/c": "one\ntwo\nthree\n",
		"/d": "one\nthree\n",
		"/e": "one\ntwo\nextra\nthree\n",
	})
	// Identical -> exit 0, no output.
	if out, _, code := runCmd(Diff, fs, "/", "", "a", "c"); code != 0 || out != "" {
		t.Errorf("diff identical: code=%d out=%q", code, out)
	}
	// Change.
	out, _, code := runCmd(Diff, fs, "/", "", "a", "b")
	if code != 1 || out != "2c2\n< two\n---\n> 2\n" {
		t.Errorf("diff change = %q code=%d", out, code)
	}
	// Delete.
	if out, _, _ := runCmd(Diff, fs, "/", "", "a", "d"); out != "2d1\n< two\n" {
		t.Errorf("diff delete = %q", out)
	}
	// Add.
	if out, _, _ := runCmd(Diff, fs, "/", "", "a", "e"); out != "2a3\n> extra\n" {
		t.Errorf("diff add = %q", out)
	}
	// Unified.
	if out, _, _ := runCmd(Diff, fs, "/", "", "-u", "a", "b"); !strings.Contains(out, "--- a") || !strings.Contains(out, "-two") || !strings.Contains(out, "+2") {
		t.Errorf("diff -u = %q", out)
	}
	// Errors.
	if _, _, code := runCmd(Diff, fs, "/", "", "a"); code != 2 {
		t.Error("diff missing operand")
	}
	if _, _, code := runCmd(Diff, fs, "/", "", "a", "missing"); code != 2 {
		t.Error("diff missing file")
	}
}
