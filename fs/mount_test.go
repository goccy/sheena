package fs

import (
	"errors"
	iofs "io/fs"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

// hostTree creates a temporary host directory with the given files.
func hostTree(t *testing.T, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	for name, content := range files {
		p := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func TestReadOnlyMount(t *testing.T) {
	root := hostTree(t, map[string]string{"a.txt": "hello", "dir/b.txt": "world"})
	v := ReadOnlyMount(root)

	if data, err := v.ReadFile("/a.txt"); err != nil || string(data) != "hello" {
		t.Fatalf("read = %q, %v", data, err)
	}
	if info, err := v.Stat("/dir"); err != nil || !info.IsDir() {
		t.Fatalf("stat: %v", err)
	}
	if entries, err := v.ReadDir("/dir"); err != nil || len(entries) != 1 {
		t.Fatalf("readdir: %v %v", entries, err)
	}
	f, err := v.Open("dir/b.txt")
	if err != nil {
		t.Fatal(err)
	}
	_ = f.Close()

	// Every mutation is refused, and the host is untouched.
	for _, err := range []error{
		v.WriteFile("/c.txt", []byte("x"), 0o644),
		v.Mkdir("/d", 0o755),
		v.MkdirAll("/d/e", 0o755),
		v.Remove("/a.txt"),
		v.RemoveAll("/dir"),
		v.Rename("/a.txt", "/z.txt"),
	} {
		if !errors.Is(err, iofs.ErrPermission) {
			t.Errorf("mutation should be refused: %v", err)
		}
	}
	if _, err := v.OpenFile("/a.txt", os.O_WRONLY, 0); !errors.Is(err, iofs.ErrPermission) {
		t.Errorf("write open should be refused: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "c.txt")); !errors.Is(err, os.ErrNotExist) {
		t.Error("host must be untouched")
	}
}

// TestOverlayDeleteAndCopyUp covers the copy-on-write semantics: a deleted file
// stays deleted (no resurrection from the lower layer), an append to a host file
// preserves the original bytes, and a lower-only file can be renamed.
func TestOverlayDeleteAndCopyUp(t *testing.T) {
	root := hostTree(t, map[string]string{
		"a.txt":     "LOWER-A",
		"b.txt":     "one\ntwo\n",
		"dir/c.txt": "LOWER-C",
	})
	v := OverlayMount(root)

	// Deleting a shadowed file must not resurrect the lower content.
	if err := v.WriteFile("/a.txt", []byte("UPPER-A"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := v.Remove("/a.txt"); err != nil {
		t.Fatalf("remove: %v", err)
	}
	if _, err := v.Stat("/a.txt"); !errors.Is(err, iofs.ErrNotExist) {
		t.Errorf("deleted file resurfaced from the lower layer: %v", err)
	}

	// Deleting a lower-only file succeeds and hides it.
	if err := v.Remove("/dir/c.txt"); err != nil {
		t.Errorf("remove of a lower-only file should succeed: %v", err)
	}
	if _, err := v.ReadFile("/dir/c.txt"); !errors.Is(err, iofs.ErrNotExist) {
		t.Error("removed lower-only file still readable")
	}

	// Appending to a host file preserves the original contents (copy-up).
	f, err := v.OpenFile("/b.txt", os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		t.Fatalf("open append: %v", err)
	}
	if _, err := f.Write([]byte("three\n")); err != nil {
		t.Fatal(err)
	}
	_ = f.Close()
	if data, _ := v.ReadFile("/b.txt"); string(data) != "one\ntwo\nthree\n" {
		t.Errorf("append lost the original bytes: %q", data)
	}

	// The host is untouched throughout.
	if data, _ := os.ReadFile(filepath.Join(root, "b.txt")); string(data) != "one\ntwo\n" {
		t.Errorf("host file was modified: %q", data)
	}
}

// TestOverlayConcurrentConsistency hammers a contested path with concurrent
// writes and removes: the composite whiteout+upper operations must stay atomic,
// so a name can never end up both whiteouted AND present in the upper layer (an
// unreachable, un-removable byte leak) — the bug the per-helper locking allowed.
func TestOverlayConcurrentConsistency(t *testing.T) {
	root := hostTree(t, map[string]string{"x": "lower"})
	v := OverlayMount(root)
	o := v.base.(*overlayFS)

	var wg sync.WaitGroup
	for i := range 32 {
		wg.Add(1)
		go func(n int) {
			defer wg.Done()
			for j := range 300 {
				if (n+j)%2 == 0 {
					_ = v.WriteFile("/x", []byte("up"), 0o644)
				} else {
					_ = v.Remove("/x")
				}
			}
		}(i)
	}
	wg.Wait()

	o.mu.Lock()
	stuck := o.isWhiteoutLocked("/x") && o.inUpper("/x")
	o.mu.Unlock()
	if stuck {
		t.Error("inconsistent overlay: /x is both whiteouted and in the upper layer")
	}
	// The effective view is self-consistent: present ⇒ readable.
	if _, err := v.Stat("/x"); err == nil {
		if _, rerr := v.ReadFile("/x"); rerr != nil {
			t.Errorf("Stat says present but ReadFile failed: %v", rerr)
		}
	}
}

// TestOverlayRenameAndRemoveEdge covers the rename/remove corner cases: a
// same-path rename is a no-op (not data loss), a directory can be renamed, and a
// non-empty lower-only directory cannot be removed.
func TestOverlayRenameAndRemoveEdge(t *testing.T) {
	root := hostTree(t, map[string]string{
		"dir/a.txt":     "A",
		"dir/sub/b.txt": "B",
		"lonely/c.txt":  "C",
	})
	v := OverlayMount(root)

	// Same-path rename must preserve the file.
	if err := v.WriteFile("/up.txt", []byte("UP"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := v.Rename("/up.txt", "/up.txt"); err != nil {
		t.Fatalf("same-path rename: %v", err)
	}
	if data, err := v.ReadFile("/up.txt"); err != nil || string(data) != "UP" {
		t.Errorf("same-path rename destroyed the file: %q, %v", data, err)
	}
	// Same for a lower-only file.
	if err := v.Rename("/lonely/c.txt", "/lonely/c.txt"); err != nil {
		t.Errorf("same-path rename of a lower file: %v", err)
	}
	if data, _ := v.ReadFile("/lonely/c.txt"); string(data) != "C" {
		t.Error("same-path rename destroyed a lower-only file")
	}

	// Directory rename (a lower subtree) works.
	if err := v.Rename("/dir", "/moved"); err != nil {
		t.Fatalf("dir rename: %v", err)
	}
	if data, _ := v.ReadFile("/moved/sub/b.txt"); string(data) != "B" {
		t.Errorf("dir rename lost a nested file: %q", data)
	}
	if _, err := v.Stat("/dir"); !errors.Is(err, iofs.ErrNotExist) {
		t.Error("source directory still visible after rename")
	}

	// A non-empty lower-only directory cannot be removed.
	if err := v.Remove("/lonely"); err == nil {
		t.Error("removing a non-empty directory should fail")
	}

	// Renaming a directory into its own subtree must be refused, not recurse
	// forever holding the overlay lock (a filesystem-wide deadlock).
	done := make(chan error, 1)
	go func() { done <- v.Rename("/moved", "/moved/inner") }()
	select {
	case err := <-done:
		if err == nil {
			t.Error("rename into own subtree should be refused")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("rename into own subtree hung (overlay deadlock)")
	}
}

// TestMountSymlinkConfinement is the core security guarantee of a host mount: a
// symbolic link inside the mount whose target lies outside it cannot be used to
// read or write beyond the root, while a link that stays inside still resolves.
func TestMountSymlinkConfinement(t *testing.T) {
	// A secret lives outside the mount root.
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "secret.txt"), []byte("TOP SECRET"), 0o644); err != nil {
		t.Fatal(err)
	}

	root := hostTree(t, map[string]string{"real.txt": "inside"})
	// escape -> the outside directory (absolute target); inlink -> a file inside.
	if err := os.Symlink(outside, filepath.Join(root, "escape")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("real.txt", filepath.Join(root, "inlink")); err != nil {
		t.Fatal(err)
	}

	for _, name := range []string{"ReadOnlyMount", "ReadWriteMount", "OverlayMount"} {
		t.Run(name, func(t *testing.T) {
			var v *Volume
			switch name {
			case "ReadOnlyMount":
				v = ReadOnlyMount(root)
			case "ReadWriteMount":
				v = ReadWriteMount(root)
			default:
				v = OverlayMount(root)
			}

			// Reading through the escaping symlink must fail; the secret stays out.
			if data, err := v.ReadFile("/escape/secret.txt"); err == nil {
				t.Errorf("symlink escape leaked %q", data)
			}
			// A ".." climb is likewise contained.
			if _, err := v.ReadFile("/../../etc/hostname"); err == nil {
				t.Error("'..' escape should fail")
			}
			// A link that stays inside the root still resolves.
			if data, err := v.ReadFile("/inlink"); err != nil || string(data) != "inside" {
				t.Errorf("in-root symlink = %q, %v", data, err)
			}
		})
	}

	// A write through the escaping symlink must not reach the outside file.
	rw := ReadWriteMount(root)
	if err := rw.WriteFile("/escape/secret.txt", []byte("pwned"), 0o644); err == nil {
		t.Error("write through escaping symlink should fail")
	}
	if data, _ := os.ReadFile(filepath.Join(outside, "secret.txt")); string(data) != "TOP SECRET" {
		t.Errorf("outside file was modified: %q", data)
	}
}

// TestMountRuleAliasing: a Refuse/Hide rule on a host mount must not be
// bypassable by path aliasing — a case variant (the host FS may be
// case-insensitive) or an in-mount symlink pointing at the protected file.
func TestMountRuleAliasing(t *testing.T) {
	root := hostTree(t, map[string]string{"secret.env": "TOKEN=xyz", "public.txt": "ok"})
	// alias -> secret.env, a second name for the protected file.
	if err := os.Symlink("secret.env", filepath.Join(root, "alias")); err != nil {
		t.Fatal(err)
	}

	for _, name := range []string{"ReadOnlyMount", "OverlayMount"} {
		t.Run(name, func(t *testing.T) {
			var v *Volume
			if name == "ReadOnlyMount" {
				v = ReadOnlyMount(root)
			} else {
				v = OverlayMount(root)
			}
			v = v.Refuse("secret.env")

			// The exact name is denied (baseline).
			if _, err := v.ReadFile("/secret.env"); !errors.Is(err, iofs.ErrPermission) {
				t.Errorf("exact name: err = %v, want permission denied", err)
			}
			// Case variant: on a case-insensitive host it reaches the file, so the
			// rule must deny it. The check runs before the base, so this holds on
			// case-sensitive hosts too (a safe over-approximation).
			if _, err := v.ReadFile("/SECRET.ENV"); !errors.Is(err, iofs.ErrPermission) {
				t.Errorf("case variant: err = %v, want permission denied", err)
			}
			// Symlink alias: resolves to secret.env, so the rule must deny it.
			if data, err := v.ReadFile("/alias"); !errors.Is(err, iofs.ErrPermission) {
				t.Errorf("symlink alias leaked %q (err=%v), want permission denied", data, err)
			}
			// An unrelated file is unaffected.
			if data, err := v.ReadFile("/public.txt"); err != nil || string(data) != "ok" {
				t.Errorf("public read = %q, %v", data, err)
			}

			// A Hidden file and any in-mount alias to it are both omitted from a
			// directory listing (Hidden entries must "appear not to exist").
			hv := v.Hide("secret.env")
			names := map[string]bool{}
			ents, err := hv.ReadDir("/")
			if err != nil {
				t.Fatalf("ReadDir: %v", err)
			}
			for _, e := range ents {
				names[e.Name()] = true
			}
			if names["secret.env"] || names["alias"] {
				t.Errorf("listing leaked a hidden name or its alias: %v", names)
			}
			if !names["public.txt"] {
				t.Error("listing dropped an unrelated file")
			}
		})
	}

	// A case-sensitive in-memory volume keeps exact matching: a distinct file
	// whose name differs only in case is NOT caught by the rule.
	mv := Mem().Seed(map[string]string{"/secret.env": "s", "/SECRET.ENV": "distinct"}).Refuse("secret.env")
	if _, err := mv.ReadFile("/secret.env"); !errors.Is(err, iofs.ErrPermission) {
		t.Errorf("mem exact: err = %v, want permission denied", err)
	}
	if data, err := mv.ReadFile("/SECRET.ENV"); err != nil || string(data) != "distinct" {
		t.Errorf("mem case-sensitive: distinct file should read, got %q, %v", data, err)
	}
}

// TestMountRuleAliasingEdges covers path resolution corners of the host-mount
// rule check: a rule reached through a symlinked parent directory (including a
// not-yet-existing write target, which resolves via the parent chain), and a
// rule present while a path escapes the root (the resolver falls back safely).
func TestMountRuleAliasingEdges(t *testing.T) {
	root := hostTree(t, map[string]string{"private/keep.txt": "x"})
	// linkdir -> private, a symlinked alias for the protected directory.
	if err := os.Symlink("private", filepath.Join(root, "linkdir")); err != nil {
		t.Fatal(err)
	}
	// A secret outside the root, reachable only through an escaping symlink.
	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(root, "escape")); err != nil {
		t.Fatal(err)
	}

	v := ReadWriteMount(root).Refuse("private/**")

	// Reading an existing file through the symlinked directory is denied.
	if _, err := v.ReadFile("/linkdir/keep.txt"); !errors.Is(err, iofs.ErrPermission) {
		t.Errorf("read via symlinked dir: err = %v, want permission denied", err)
	}
	// Creating a NEW file under the symlinked directory is denied too: the leaf
	// does not exist, so resolution follows the parent chain to private/new.txt.
	if err := v.WriteFile("/linkdir/new.txt", []byte("y"), 0o644); !errors.Is(err, iofs.ErrPermission) {
		t.Errorf("write via symlinked dir: err = %v, want permission denied", err)
	}
	// mkdir -p through the symlinked directory with a not-yet-existing
	// intermediate is denied: resolution finds the longest existing prefix
	// (linkdir -> private) and re-appends the tail, so the rule still matches.
	if err := v.MkdirAll("/linkdir/x/y", 0o755); !errors.Is(err, iofs.ErrPermission) {
		t.Errorf("mkdir -p via symlinked dir: err = %v, want permission denied", err)
	}
	if _, err := os.Stat(filepath.Join(root, "private", "x")); err == nil {
		t.Error("mkdir -p leaked a directory into the refused subtree")
	}
	// A path escaping the root resolves outside; the resolver falls back to the
	// requested path and the os.Root layer denies the access itself.
	if _, err := v.ReadFile("/escape/secret.txt"); err == nil {
		t.Error("escaping read should fail")
	}
	// The mount root itself with a rule present is fine to stat.
	if _, err := v.Stat("/"); err != nil {
		t.Errorf("stat root: %v", err)
	}
}

// TestMountAccessHookAliasResolved: an Access hook that denies by a file's real
// path must not be bypassable through an in-mount symlink alias.
func TestMountAccessHookAliasResolved(t *testing.T) {
	root := hostTree(t, map[string]string{"secret.env": "TOKEN", "public.txt": "ok"})
	if err := os.Symlink("secret.env", filepath.Join(root, "alias")); err != nil {
		t.Fatal(err)
	}
	v := ReadOnlyMount(root).Access(func(_ Op, p string) error {
		if p == "/secret.env" {
			return iofs.ErrPermission
		}
		return nil
	})
	if _, err := v.ReadFile("/secret.env"); !errors.Is(err, iofs.ErrPermission) {
		t.Errorf("direct: err = %v, want permission denied", err)
	}
	if _, err := v.ReadFile("/alias"); !errors.Is(err, iofs.ErrPermission) {
		t.Errorf("alias bypassed the Access hook: err = %v", err)
	}
	// A case-variant spelling on a case-insensitive host reaches the same file,
	// so the hook (which sees the canonicalized real name) must deny it too.
	if _, err := v.ReadFile("/SECRET.ENV"); !errors.Is(err, iofs.ErrPermission) {
		t.Errorf("case variant bypassed the Access hook: err = %v", err)
	}
	// An unrelated file the hook allows still reads.
	if data, err := v.ReadFile("/public.txt"); err != nil || string(data) != "ok" {
		t.Errorf("public read = %q, %v", data, err)
	}
}

// TestOverlayLimits: the byte caps apply to the overlay's in-memory upper
// layer, so a sandbox cannot grow host-backed overlay memory without bound.
func TestOverlayLimits(t *testing.T) {
	root := hostTree(t, map[string]string{"a.txt": "lower"})
	v := OverlayMount(root).MaxFileBytes(8).MaxBytes(16)

	// A write within the caps succeeds and shadows the lower file.
	if err := v.WriteFile("/a.txt", []byte("hi"), 0o644); err != nil {
		t.Fatalf("small write: %v", err)
	}
	// A single file over MaxFileBytes is refused (previously silently unbounded).
	if err := v.WriteFile("/big.txt", []byte("0123456789"), 0o644); err == nil {
		t.Error("MaxFileBytes should be enforced on the overlay upper layer")
	}
	// The total cap is enforced too.
	if err := v.WriteFile("/b.txt", []byte("12345678"), 0o644); err != nil {
		t.Fatalf("fill to cap: %v", err)
	}
	if err := v.WriteFile("/c.txt", []byte("12345678"), 0o644); err == nil {
		t.Error("MaxBytes should be enforced on the overlay upper layer")
	}
}

// TestHostMountLimitsPanic: MaxBytes/MaxFileBytes/Seed cannot be honored on a
// host-backed mount, so they panic rather than silently no-op.
func TestHostMountLimitsPanic(t *testing.T) {
	root := hostTree(t, nil)
	cases := map[string]func(){
		"MaxBytes":     func() { ReadWriteMount(root).MaxBytes(1024) },
		"MaxFileBytes": func() { ReadOnlyMount(root).MaxFileBytes(1024) },
		"Seed":         func() { ReadWriteMount(root).Seed(map[string]string{"/x": "y"}) },
	}
	for name, fn := range cases {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("%s on a host mount should panic", name)
				}
			}()
			fn()
		}()
	}
}

// TestMountBadRoot: a mount over a nonexistent directory surfaces the open error
// on first use rather than at construction — for every operation.
func TestMountBadRoot(t *testing.T) {
	v := ReadWriteMount(filepath.Join(t.TempDir(), "does-not-exist"))
	ops := map[string]func() error{
		"Open":      func() error { _, e := v.Open("/x"); return e },
		"Stat":      func() error { _, e := v.Stat("/x"); return e },
		"ReadFile":  func() error { _, e := v.ReadFile("/x"); return e },
		"ReadDir":   func() error { _, e := v.ReadDir("/x"); return e },
		"OpenFile":  func() error { _, e := v.OpenFile("/x", os.O_RDONLY, 0); return e },
		"WriteFile": func() error { return v.WriteFile("/x", nil, 0o644) },
		"Mkdir":     func() error { return v.Mkdir("/x", 0o755) },
		"MkdirAll":  func() error { return v.MkdirAll("/x/y", 0o755) },
		"Remove":    func() error { return v.Remove("/x") },
		"RemoveAll": func() error { return v.RemoveAll("/x") },
		"Rename":    func() error { return v.Rename("/x", "/y") },
	}
	for name, op := range ops {
		if err := op(); err == nil {
			t.Errorf("%s over a bad root should error", name)
		}
	}
}

// TestMountRootPath exercises listing the mount root itself (the "/" -> "."
// mapping).
func TestMountRootPath(t *testing.T) {
	root := hostTree(t, map[string]string{"a.txt": "x", "b.txt": "y"})
	if entries, err := ReadOnlyMount(root).ReadDir("/"); err != nil || len(entries) != 2 {
		t.Errorf("readdir root = %v, %v", entries, err)
	}
}

func TestReadWriteMount(t *testing.T) {
	root := hostTree(t, map[string]string{"a.txt": "A"})
	v := ReadWriteMount(root)
	if err := v.WriteFile("/new.txt", []byte("N"), 0o644); err != nil {
		t.Fatal(err)
	}
	// The write reached the host.
	if data, err := os.ReadFile(filepath.Join(root, "new.txt")); err != nil || string(data) != "N" {
		t.Errorf("host write = %q, %v", data, err)
	}
	if err := v.MkdirAll("/sub/x", 0o755); err != nil {
		t.Fatal(err)
	}
	if err := v.Remove("/new.txt"); err != nil {
		t.Fatal(err)
	}
}

func TestOverlayMount(t *testing.T) {
	root := hostTree(t, map[string]string{"a.txt": "lower", "dir/b.txt": "lowerB"})
	v := OverlayMount(root)

	// Reads fall through to the host.
	if data, _ := v.ReadFile("/a.txt"); string(data) != "lower" {
		t.Errorf("lower read = %q", data)
	}
	// Writes go to the upper layer; the host is untouched.
	if err := v.WriteFile("/a.txt", []byte("upper"), 0o644); err != nil {
		t.Fatal(err)
	}
	if data, _ := v.ReadFile("/a.txt"); string(data) != "upper" {
		t.Errorf("upper shadow = %q", data)
	}
	if data, _ := os.ReadFile(filepath.Join(root, "a.txt")); string(data) != "lower" {
		t.Errorf("host must be unchanged, got %q", data)
	}
	// New file in a lower-only directory (parent copy-up).
	if err := v.WriteFile("/dir/c.txt", []byte("newC"), 0o644); err != nil {
		t.Fatal(err)
	}
	if data, _ := v.ReadFile("/dir/c.txt"); string(data) != "newC" {
		t.Errorf("copy-up write = %q", data)
	}
	// ReadDir merges lower and upper.
	entries, err := v.ReadDir("/dir")
	if err != nil {
		t.Fatal(err)
	}
	names := map[string]bool{}
	for _, e := range entries {
		names[e.Name()] = true
	}
	if !names["b.txt"] || !names["c.txt"] {
		t.Errorf("merged readdir = %v", names)
	}
	// Open read-only falls through; OpenFile create goes to upper.
	rf, err := v.Open("dir/b.txt")
	if err != nil {
		t.Fatal(err)
	}
	_ = rf.Close()
	wf, err := v.OpenFile("/w.txt", os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	_ = wf.Close()
	// Mkdir + Rename + Remove operate on the upper layer.
	if err := v.Mkdir("/newdir", 0o755); err != nil {
		t.Fatal(err)
	}
	if err := v.Rename("/a.txt", "/moved.txt"); err != nil {
		t.Fatal(err)
	}
	if data, _ := v.ReadFile("/moved.txt"); string(data) != "upper" {
		t.Errorf("rename = %q", data)
	}
	if err := v.RemoveAll("/newdir"); err != nil {
		t.Fatal(err)
	}
}
