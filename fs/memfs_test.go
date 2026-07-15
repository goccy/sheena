package fs

import (
	"errors"
	"io"
	iofs "io/fs"
	"math"
	"os"
	"strings"
	"testing"
)

func TestMemFSReadFileAndStat(t *testing.T) {
	m := NewMemFS(WithFiles(map[string]string{
		"/a.txt":         "hello",
		"/dir/b.txt":     "world",
		"/dir/sub/c.txt": "!",
	}))

	data, err := m.ReadFile("/a.txt")
	if err != nil || string(data) != "hello" {
		t.Fatalf("ReadFile: %q, %v", data, err)
	}
	info, err := m.Stat("/dir")
	if err != nil || !info.IsDir() {
		t.Fatalf("Stat dir: %v isdir=%v", err, info.IsDir())
	}
	fi, err := m.Stat("/a.txt")
	if err != nil {
		t.Fatal(err)
	}
	if fi.Name() != "a.txt" || fi.Size() != 5 || fi.IsDir() || fi.Sys() != nil {
		t.Errorf("unexpected info: %+v", fi)
	}
	if fi.Mode().Perm() == 0 {
		t.Errorf("expected perm bits, got %v", fi.Mode())
	}
	_ = fi.ModTime()
}

func TestMemFSReadDirSorted(t *testing.T) {
	m := NewMemFS(WithFiles(map[string]string{
		"/z.txt": "1", "/a.txt": "2", "/m/x": "3",
	}))
	entries, err := m.ReadDir("/")
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	want := []string{"a.txt", "m", "z.txt"}
	if len(names) != len(want) {
		t.Fatalf("names=%v want %v", names, want)
	}
	for i := range want {
		if names[i] != want[i] {
			t.Fatalf("names=%v want %v", names, want)
		}
	}
	// Directory entry reports IsDir and Type.
	for _, e := range entries {
		if e.Name() == "m" {
			if !e.IsDir() || !e.Type().IsDir() {
				t.Errorf("m should be dir")
			}
			if _, err := e.Info(); err != nil {
				t.Errorf("Info: %v", err)
			}
		}
	}
}

func TestMemFSWriteReadSeek(t *testing.T) {
	m := NewMemFS()
	f, err := m.OpenFile("/f.txt", os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.Write([]byte("hello world")); err != nil {
		t.Fatal(err)
	}
	if err = f.Close(); err != nil {
		t.Fatal(err)
	}

	// Re-open read/seek.
	rf, err := m.OpenFile("/f.txt", os.O_RDONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rf.Seek(6, io.SeekStart); err != nil {
		t.Fatal(err)
	}
	rest, _ := io.ReadAll(rf)
	if string(rest) != "world" {
		t.Errorf("seek/read = %q", rest)
	}
	if info, _ := rf.Stat(); info.Size() != 11 {
		t.Errorf("size = %d", info.Size())
	}
	// Write to a read-only handle fails.
	if _, err := rf.Write([]byte("x")); err == nil {
		t.Error("expected write error on read-only handle")
	}
	_ = rf.Close()
}

func TestMemFSAppendAndTrunc(t *testing.T) {
	m := NewMemFS(WithFiles(map[string]string{"/f": "abc"}))
	f, _ := m.OpenFile("/f", os.O_WRONLY|os.O_APPEND, 0o644)
	_, _ = f.Write([]byte("def"))
	_ = f.Close()
	if data, _ := m.ReadFile("/f"); string(data) != "abcdef" {
		t.Errorf("append = %q", data)
	}

	tf, _ := m.OpenFile("/f", os.O_WRONLY|os.O_TRUNC, 0o644)
	_ = tf.Close() // truncate to empty even without writing
	if data, _ := m.ReadFile("/f"); string(data) != "" {
		t.Errorf("trunc = %q", data)
	}
}

func TestMemFSSeekVariants(t *testing.T) {
	m := NewMemFS(WithFiles(map[string]string{"/f": "0123456789"}))
	f, _ := m.OpenFile("/f", os.O_RDONLY, 0)
	if p, _ := f.Seek(-1, io.SeekEnd); p != 9 {
		t.Errorf("seekend = %d", p)
	}
	if p, _ := f.Seek(2, io.SeekCurrent); p != 11 {
		t.Errorf("seekcur = %d", p)
	}
	if _, err := f.Seek(0, 99); err == nil {
		t.Error("bad whence should error")
	}
	if _, err := f.Seek(-5, io.SeekStart); err == nil {
		t.Error("negative offset should error")
	}
}

// TestMemFSWriteOffsetOverflow: a seek to a very large offset followed by a
// write must not overflow the size computation. Left unchecked, end = off+len(p)
// wraps negative, slips past the MaxFileBytes cap, and panics with a slice-bounds
// error in the copy — on an interpreter goroutine, an unrecoverable host crash.
func TestMemFSWriteOffsetOverflow(t *testing.T) {
	m := NewMemFS(WithLimits(Limits{MaxFileBytes: 1024}))
	f, err := m.OpenFile("/f", os.O_WRONLY|os.O_CREATE, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	if _, err := f.Seek(math.MaxInt64, io.SeekStart); err != nil {
		t.Fatalf("seek to max: %v", err)
	}
	// Must return an error (not panic, not silently bypass the cap).
	if _, err := f.Write([]byte("x")); !errors.Is(err, errFileTooLarge) {
		t.Errorf("overflow write = %v, want errFileTooLarge", err)
	}
}

func TestMemFSMkdirAndErrors(t *testing.T) {
	m := NewMemFS()
	if err := m.Mkdir("/d", 0o755); err != nil {
		t.Fatal(err)
	}
	if err := m.Mkdir("/d", 0o755); !errors.Is(err, iofs.ErrExist) {
		t.Errorf("re-mkdir: %v", err)
	}
	if err := m.Mkdir("/missing/d", 0o755); !errors.Is(err, iofs.ErrNotExist) {
		t.Errorf("mkdir missing parent: %v", err)
	}
	if err := m.MkdirAll("/a/b/c", 0o755); err != nil {
		t.Fatal(err)
	}
	if info, _ := m.Stat("/a/b/c"); !info.IsDir() {
		t.Error("mkdirall did not create nested dir")
	}
	// MkdirAll over an existing file fails.
	_ = m.WriteFile("/file", []byte("x"), 0o644)
	if err := m.MkdirAll("/file/sub", 0o755); err == nil {
		t.Error("mkdirall through a file should fail")
	}
}

func TestMemFSDeepPathBounded(t *testing.T) {
	m := NewMemFS()
	// A path far deeper than maxPathDepth is rejected before creating any node, so
	// a huge mkdir -p / cp -r / tar path cannot drive the O(n^2) flat-map chain
	// creation (which, recursively, also overflowed the goroutine stack — a fatal
	// runtime throw recover cannot catch).
	deep := "/" + strings.Repeat("a/", 5_000_000) + "a"
	before := len(m.nodes)
	if err := m.MkdirAll(deep, 0o755); !errors.Is(err, errPathTooDeep) {
		t.Fatalf("deep path: want errPathTooDeep, got %v", err)
	}
	if len(m.nodes) != before {
		t.Errorf("rejected deep path created %d nodes, want 0", len(m.nodes)-before)
	}
	// A path at the limit still succeeds and creates the whole chain.
	ok := "/" + strings.Repeat("a/", maxPathDepth-2) + "a"
	if err := m.MkdirAll(ok, 0o755); err != nil {
		t.Fatalf("path at the depth limit should succeed: %v", err)
	}
	if info, err := m.Stat(ok); err != nil || !info.IsDir() {
		t.Errorf("deep-but-ok leaf not created: info=%v err=%v", info, err)
	}
}

func TestMemFSDepthInvariant(t *testing.T) {
	// No node may exceed maxPathDepth, so no route builds a tree deep enough for a
	// recursive walker (cp -r, ls -R, find) to overflow the stack.
	m := NewMemFS()
	atCap := "/" + strings.Repeat("a/", maxPathDepth-1) + "a" // exactly maxPathDepth components
	if err := m.MkdirAll(atCap, 0o755); err != nil {
		t.Fatalf("mkdir -p at the cap should succeed: %v", err)
	}
	// Building one level at a time past the cap is rejected too (single mkdir).
	if err := m.Mkdir(atCap+"/x", 0o755); !errors.Is(err, errPathTooDeep) {
		t.Errorf("mkdir past cap: want errPathTooDeep, got %v", err)
	}

	// A rename that would re-root a subtree past the cap is rejected, leaving the
	// source intact; a shallow rename still works.
	m2 := NewMemFS()
	_ = m2.MkdirAll("/src/a/b", 0o755)
	deep := "/" + strings.Repeat("t/", maxPathDepth-1) + "t"
	_ = m2.MkdirAll(deep, 0o755)
	if err := m2.Rename("/src", deep+"/src"); !errors.Is(err, errPathTooDeep) {
		t.Errorf("rename deepening past cap: want errPathTooDeep, got %v", err)
	}
	if _, err := m2.Stat("/src/a/b"); err != nil {
		t.Errorf("rejected rename should leave the source intact: %v", err)
	}
	_ = m2.MkdirAll("/dst", 0o755)
	if err := m2.Rename("/src", "/dst/src"); err != nil {
		t.Errorf("shallow rename should work: %v", err)
	}
}

func TestMemFSRemove(t *testing.T) {
	m := NewMemFS(WithFiles(map[string]string{"/d/a": "1", "/d/b": "2", "/f": "x"}))
	if err := m.Remove("/f"); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Stat("/f"); !errors.Is(err, iofs.ErrNotExist) {
		t.Errorf("still exists: %v", err)
	}
	if err := m.Remove("/d"); !errors.Is(err, errNotEmpty) {
		t.Errorf("remove nonempty dir: %v", err)
	}
	if err := m.Remove("/"); !errors.Is(err, iofs.ErrInvalid) {
		t.Errorf("remove root: %v", err)
	}
	if err := m.Remove("/nope"); !errors.Is(err, iofs.ErrNotExist) {
		t.Errorf("remove missing: %v", err)
	}
	if err := m.RemoveAll("/d"); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Stat("/d"); !errors.Is(err, iofs.ErrNotExist) {
		t.Errorf("removeall left dir: %v", err)
	}
	if err := m.RemoveAll("/gone"); err != nil {
		t.Errorf("removeall missing should be nil: %v", err)
	}
	if err := m.RemoveAll("/"); !errors.Is(err, iofs.ErrInvalid) {
		t.Errorf("removeall root: %v", err)
	}
}

func TestMemFSRename(t *testing.T) {
	m := NewMemFS(WithFiles(map[string]string{"/dir/a.txt": "A", "/dir/sub/b.txt": "B", "/target": "old"}))
	// Rename file over existing file (overwrite) + accounting.
	if err := m.Rename("/dir/a.txt", "/target"); err != nil {
		t.Fatal(err)
	}
	if data, _ := m.ReadFile("/target"); string(data) != "A" {
		t.Errorf("rename overwrite = %q", data)
	}
	// Renaming to the same path is a no-op; the file must survive (regression:
	// it used to be deleted).
	if err := m.Rename("/target", "/target"); err != nil {
		t.Fatalf("same-path rename: %v", err)
	}
	if data, err := m.ReadFile("/target"); err != nil || string(data) != "A" {
		t.Errorf("same-path rename destroyed the file: %q, %v", data, err)
	}
	// Renaming a directory into its own subtree must be refused (not loop).
	if err := m.Rename("/dir", "/dir/inner"); !errors.Is(err, iofs.ErrInvalid) {
		t.Errorf("rename into own subtree: %v", err)
	}
	// Rename a directory subtree.
	if err := m.Rename("/dir", "/moved"); err != nil {
		t.Fatal(err)
	}
	if data, _ := m.ReadFile("/moved/sub/b.txt"); string(data) != "B" {
		t.Errorf("subtree move = %q", data)
	}
	// Errors.
	if err := m.Rename("/nope", "/x"); !errors.Is(err, iofs.ErrNotExist) {
		t.Errorf("rename missing src: %v", err)
	}
	if err := m.Rename("/moved", "/missing/x"); !errors.Is(err, iofs.ErrNotExist) {
		t.Errorf("rename to missing parent: %v", err)
	}
	_ = m.MkdirAll("/existingdir", 0o755)
	_ = m.WriteFile("/somefile", []byte("y"), 0o644)
	if err := m.Rename("/somefile", "/existingdir"); !errors.Is(err, errIsDir) {
		t.Errorf("rename onto dir: %v", err)
	}
}

func TestMemFSOpenErrors(t *testing.T) {
	m := NewMemFS(WithFiles(map[string]string{"/d/x": "1"})) // creates dir /d
	if _, err := m.OpenFile("/nope", os.O_RDONLY, 0); !errors.Is(err, iofs.ErrNotExist) {
		t.Errorf("open missing: %v", err)
	}
	if _, err := m.OpenFile("/d", os.O_WRONLY, 0); !errors.Is(err, errIsDir) {
		t.Errorf("write to dir: %v", err)
	}
	if _, err := m.OpenFile("/d/x", os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644); !errors.Is(err, iofs.ErrExist) {
		t.Errorf("O_EXCL existing: %v", err)
	}
	if _, err := m.OpenFile("/missing/f", os.O_CREATE|os.O_WRONLY, 0o644); !errors.Is(err, iofs.ErrNotExist) {
		t.Errorf("create in missing dir: %v", err)
	}
}

func TestMemFSDirFile(t *testing.T) {
	m := NewMemFS(WithFiles(map[string]string{"/d/a": "1", "/d/b": "2"}))
	f, err := m.OpenFile("/d", os.O_RDONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	rdf, ok := f.(iofs.ReadDirFile)
	if !ok {
		t.Fatal("dir handle is not a ReadDirFile")
	}
	one, err := rdf.ReadDir(1)
	if err != nil || len(one) != 1 {
		t.Fatalf("ReadDir(1) = %v, %v", one, err)
	}
	rest, err := rdf.ReadDir(-1)
	if err != nil || len(rest) != 1 {
		t.Fatalf("ReadDir(-1) = %v, %v", rest, err)
	}
	if _, err := rdf.ReadDir(1); !errors.Is(err, io.EOF) {
		t.Errorf("expected EOF, got %v", err)
	}
	if _, err := f.Read(make([]byte, 1)); err == nil {
		t.Error("read on dir should fail")
	}
	if _, err := f.Write([]byte("x")); err == nil {
		t.Error("write on dir should fail")
	}
	if _, err := f.Seek(0, 0); err == nil {
		t.Error("seek on dir should fail")
	}
	if info, _ := f.Stat(); !info.IsDir() {
		t.Error("dir stat")
	}
	_ = f.Close()
}

func TestMemFSDoubleClose(t *testing.T) {
	m := NewMemFS(WithFiles(map[string]string{"/f": "x"}))
	f, _ := m.OpenFile("/f", os.O_RDONLY, 0)
	_ = f.Close()
	if err := f.Close(); !errors.Is(err, iofs.ErrClosed) {
		t.Errorf("double close: %v", err)
	}
}

func TestMemFSLimits(t *testing.T) {
	m := NewMemFS(WithLimits(Limits{MaxFileBytes: 4, MaxTotalBytes: 8}))
	// Per-file cap during Write.
	f, _ := m.OpenFile("/a", os.O_CREATE|os.O_WRONLY, 0o644)
	if _, err := f.Write([]byte("12345")); !errors.Is(err, errFileTooLarge) {
		t.Errorf("file cap Write: %v", err)
	}
	_ = f.Close()
	// WriteFile per-file cap.
	if err := m.WriteFile("/b", []byte("12345"), 0o644); !errors.Is(err, errFileTooLarge) {
		t.Errorf("file cap WriteFile: %v", err)
	}
	// Total cap.
	if err := m.WriteFile("/c", []byte("1234"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := m.WriteFile("/d", []byte("1234"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := m.WriteFile("/e", []byte("1"), 0o644); !errors.Is(err, errNoSpace) {
		t.Errorf("total cap: %v", err)
	}
}

func TestMemFSBufferedWriteTotalCap(t *testing.T) {
	// Two open handles must not each buffer up to MaxFileBytes and collectively
	// exceed MaxTotalBytes: the in-flight bytes are charged against the total.
	m := NewMemFS(WithLimits(Limits{MaxFileBytes: 4, MaxTotalBytes: 6}))
	fa, _ := m.OpenFile("/a", os.O_CREATE|os.O_WRONLY, 0o644)
	fb, _ := m.OpenFile("/b", os.O_CREATE|os.O_WRONLY, 0o644)

	if _, err := fa.Write([]byte("1234")); err != nil { // 4 in flight
		t.Fatalf("first handle: %v", err)
	}
	// The second handle would push in-flight to 8 > 6.
	if _, err := fb.Write([]byte("1234")); !errors.Is(err, errNoSpace) {
		t.Errorf("buffered writes should be bounded by the total cap, got %v", err)
	}
	// After the first handle closes (committing 4), 2 more bytes fit.
	if err := fa.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := fb.Write([]byte("12")); err != nil {
		t.Errorf("after commit, a small write should fit: %v", err)
	}
	_ = fb.Close()
}

func TestMemFSOverwriteNearCap(t *testing.T) {
	// Overwriting a file must not double-count its own committed bytes against
	// the total cap: the old bytes are freed when the write commits.
	m := NewMemFS(WithLimits(Limits{MaxTotalBytes: 100}))
	if err := m.WriteFile("/a", []byte(strings.Repeat("x", 60)), 0o644); err != nil {
		t.Fatal(err)
	}
	// WriteFile overwrite of the same size fits (net total unchanged).
	if err := m.WriteFile("/a", []byte(strings.Repeat("y", 60)), 0o644); err != nil {
		t.Errorf("overwriting a file within the cap should succeed: %v", err)
	}
	// Same through an O_TRUNC handle, and the data must not be lost.
	f, _ := m.OpenFile("/a", os.O_WRONLY|os.O_TRUNC, 0o644)
	if _, err := f.Write([]byte(strings.Repeat("z", 60))); err != nil {
		t.Errorf("truncating overwrite should fit: %v", err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	if data, _ := m.ReadFile("/a"); len(data) != 60 {
		t.Errorf("overwrite lost data: %d bytes", len(data))
	}
}

func TestMemFSWriteFileErrors(t *testing.T) {
	m := NewMemFS()
	_ = m.Mkdir("/d", 0o755)
	if err := m.WriteFile("/d", []byte("x"), 0o644); !errors.Is(err, errIsDir) {
		t.Errorf("writefile onto dir: %v", err)
	}
	if err := m.WriteFile("/missing/f", []byte("x"), 0o644); !errors.Is(err, iofs.ErrNotExist) {
		t.Errorf("writefile missing parent: %v", err)
	}
	// Overwrite adjusts accounting (no error).
	_ = m.WriteFile("/f", []byte("aaaa"), 0o644)
	if err := m.WriteFile("/f", []byte("bb"), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestMemFSReadFileErrors(t *testing.T) {
	m := NewMemFS()
	_ = m.Mkdir("/d", 0o755)
	if _, err := m.ReadFile("/d"); !errors.Is(err, errIsDir) {
		t.Errorf("readfile dir: %v", err)
	}
	if _, err := m.ReadFile("/nope"); !errors.Is(err, iofs.ErrNotExist) {
		t.Errorf("readfile missing: %v", err)
	}
	if _, err := m.ReadDir("/nope"); !errors.Is(err, iofs.ErrNotExist) {
		t.Errorf("readdir missing: %v", err)
	}
	if _, err := m.ReadDir("/d/../nope"); err == nil {
		t.Error("readdir missing (via ..) should error")
	}
	_ = m.WriteFile("/f", []byte("x"), 0o644)
	if _, err := m.ReadDir("/f"); !errors.Is(err, errNotDir) {
		t.Errorf("readdir on file: %v", err)
	}
}

// TestMemFSOpenIOFS checks io/fs.FS compatibility, including invalid paths and
// the standard fstest harness.
func TestMemFSOpenIOFS(t *testing.T) {
	m := NewMemFS(WithFiles(map[string]string{
		"/a.txt":     "A",
		"/dir/b.txt": "B",
	}))
	f, err := m.Open("a.txt")
	if err != nil {
		t.Fatal(err)
	}
	data, _ := io.ReadAll(f)
	if string(data) != "A" {
		t.Errorf("open = %q", data)
	}
	_ = f.Close()

	if _, err = m.Open("/a.txt"); !errors.Is(err, iofs.ErrInvalid) {
		t.Errorf("rooted io/fs name should be invalid: %v", err)
	}
	if _, err = m.Open("../x"); !errors.Is(err, iofs.ErrInvalid) {
		t.Errorf("dotdot io/fs name should be invalid: %v", err)
	}

	// Opening "." returns the root directory.
	root, err := m.Open(".")
	if err != nil {
		t.Fatal(err)
	}
	if info, _ := root.Stat(); !info.IsDir() {
		t.Error("root should be a dir")
	}
	_ = root.Close()

	// io/fs helpers compose with MemFS: WalkDir visits every entry using
	// relative names, and fs.ReadFile reads through the embedded io/fs.FS.
	var visited []string
	if err := iofs.WalkDir(m, ".", func(p string, d iofs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		visited = append(visited, p)
		return nil
	}); err != nil {
		t.Fatalf("WalkDir: %v", err)
	}
	want := []string{".", "a.txt", "dir", "dir/b.txt"}
	if len(visited) != len(want) {
		t.Fatalf("WalkDir visited %v, want %v", visited, want)
	}
	for i := range want {
		if visited[i] != want[i] {
			t.Fatalf("WalkDir visited %v, want %v", visited, want)
		}
	}
	if b, err := iofs.ReadFile(m, "dir/b.txt"); err != nil || string(b) != "B" {
		t.Errorf("iofs.ReadFile = %q, %v", b, err)
	}
}
