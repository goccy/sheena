package python

import (
	"errors"
	"os"
	"testing"

	gopythonfs "github.com/goccy/go-python/fs"

	sfs "github.com/goccy/sheena/fs"
)

func TestCopySheenaToBase(t *testing.T) {
	src := sfs.Mem().Seed(map[string]string{"/a.txt": "A", "/dir/b.txt": "B"})
	dst, err := gopythonfs.NewStdlibMemFS()
	if err != nil {
		t.Fatal(err)
	}
	if err := copySheenaToBase(src, dst); err != nil {
		t.Fatalf("copy in: %v", err)
	}
	f, oerr := dst.OpenFile("/dir/b.txt", os.O_RDONLY, 0)
	if oerr != nil {
		t.Fatalf("nested file not copied: %v", oerr)
	}
	_ = f.Close()
}

func TestWalkSheenaError(t *testing.T) {
	// A Refused subtree is skipped, not fatal: copy-in succeeds and the refused
	// files simply are not copied into the guest.
	dst, _ := gopythonfs.NewStdlibMemFS()
	// Refuse both a directory (skipped during the walk's ReadDir) and a top-level
	// file (skipped during the per-file ReadFile).
	skipped := sfs.Mem().
		Seed(map[string]string{"/sub/x": "1", "/topsecret": "s", "/ok": "y"}).
		Refuse("sub", "topsecret")
	if err := copySheenaToBase(skipped, dst); err != nil {
		t.Errorf("refused paths should be skipped, got %v", err)
	}
	for _, p := range []string{"/sub/x", "/topsecret"} {
		if _, err := dst.Stat(p); err == nil {
			t.Errorf("refused path %s was copied into the guest", p)
		}
	}
	if _, err := dst.Stat("/ok"); err != nil {
		t.Errorf("allowed file should be copied: %v", err)
	}

	// A non-permission read error still propagates (aborts the run).
	failErr := errors.New("boom")
	bad := sfs.Mem().Seed(map[string]string{"/f": "1"}).Access(func(op sfs.Op, _ string) error {
		if op == sfs.OpRead {
			return failErr
		}
		return nil
	})
	dst2, _ := gopythonfs.NewStdlibMemFS()
	if err := copySheenaToBase(bad, dst2); err == nil {
		t.Error("a non-permission read error should propagate")
	}

	// A non-permission directory-listing error also propagates.
	badDir := sfs.Mem().Seed(map[string]string{"/a/b": "1"}).Access(func(op sfs.Op, _ string) error {
		if op == sfs.OpList {
			return failErr
		}
		return nil
	})
	dst3, _ := gopythonfs.NewStdlibMemFS()
	if err := copySheenaToBase(badDir, dst3); err == nil {
		t.Error("a non-permission ReadDir error should propagate")
	}
}

// failFS is a base.FS whose OpenFile always fails, to exercise the walk's
// error handling.
type failFS struct{}

var errFail = errors.New("fail")

func (failFS) OpenFile(string, int, os.FileMode) (gopythonfs.File, error) { return nil, errFail }
func (failFS) Mkdir(string, os.FileMode) error                            { return errFail }
func (failFS) Remove(string) error                                        { return errFail }
func (failFS) Rename(string, string) error                                { return errFail }
func (failFS) Stat(string) (os.FileInfo, error)                           { return nil, errFail }
func (failFS) Lstat(string) (os.FileInfo, error)                          { return nil, errFail }
func (failFS) Symlink(string, string) error                               { return errFail }
func (failFS) Readlink(string) (string, error)                            { return "", errFail }
func (failFS) Link(string, string) error                                  { return errFail }

func TestWalkBaseError(t *testing.T) {
	if err := walkBase(failFS{}, "/", func(string, bool) error { return nil }); !errors.Is(err, errFail) {
		t.Errorf("walkBase should propagate the open error, got %v", err)
	}
	if _, err := snapshotFiles(failFS{}); err == nil {
		t.Error("snapshotFiles should fail")
	}
	if err := copyBaseToSheena(failFS{}, sfs.Mem(), nil); err == nil {
		t.Error("copyBaseToSheena should fail")
	}
}

// partialFailFS delegates to a real MemFS but fails to open one specific file,
// to exercise copyBaseToSheena's per-file open-error path.
type partialFailFS struct {
	*gopythonfs.MemFS

	badPath string
}

func (f partialFailFS) OpenFile(name string, flag int, perm os.FileMode) (gopythonfs.File, error) {
	if name == f.badPath {
		return nil, errFail
	}
	return f.MemFS.OpenFile(name, flag, perm)
}

func TestCopyBaseToSheenaOpenError(t *testing.T) {
	mem, err := gopythonfs.NewStdlibMemFS()
	if err != nil {
		t.Fatal(err)
	}
	stdlib, err := snapshotFiles(mem)
	if err != nil {
		t.Fatal(err)
	}
	if err := mem.WriteFile("/bad.txt", []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	src := partialFailFS{MemFS: mem, badPath: "/bad.txt"}
	if err := copyBaseToSheena(src, sfs.Mem(), stdlib); !errors.Is(err, errFail) {
		t.Errorf("expected open error, got %v", err)
	}
}

func TestCopyBaseToSheenaWriteError(t *testing.T) {
	stdfs, err := gopythonfs.NewStdlibMemFS()
	if err != nil {
		t.Fatal(err)
	}
	stdlib, err := snapshotFiles(stdfs)
	if err != nil {
		t.Fatal(err)
	}
	if err := stdfs.WriteFile("/new.txt", []byte("N"), 0o644); err != nil {
		t.Fatal(err)
	}
	// A destination that refuses writes makes the copy-back fail.
	errDeny := errors.New("write denied")
	dst := sfs.Mem().Access(func(op sfs.Op, _ string) error {
		if op == sfs.OpWrite {
			return errDeny
		}
		return nil
	})
	if err := copyBaseToSheena(stdfs, dst, stdlib); err == nil {
		t.Error("expected a write-back error")
	}
}
