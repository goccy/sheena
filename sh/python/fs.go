package python

import (
	"errors"
	"io"
	iofs "io/fs"
	"os"
	"path"

	gopythonfs "github.com/goccy/go-python/fs"

	sfs "github.com/goccy/sheena/fs"
)

// The Python interpreter runs against an in-memory filesystem pre-loaded with
// the standard library. To share the sandbox filesystem with the guest without
// giving CPython host access, the sandbox files are copied into that in-memory
// FS before the run and the non-stdlib files are copied back afterwards. This
// mirrors the sqlite approach: never touch the host, but let the guest see and
// modify the sandbox's files.

// copySheenaToBase copies every file in the sandbox filesystem into dst. A file
// or directory the policy refuses (Refuse) is skipped rather than aborting the
// run: the guest simply does not see it, which is the intended confinement — a
// single Refuse rule must not make python3 unusable.
func copySheenaToBase(src sfs.FS, dst *gopythonfs.MemFS) error {
	return walkSheena(src, "/", func(p string, e iofs.DirEntry) error {
		if e.IsDir() {
			if p == "/" {
				return nil
			}
			return dst.MkdirAll(p, 0o755)
		}
		data, err := src.ReadFile(p)
		if errors.Is(err, iofs.ErrPermission) {
			return nil // refused: keep it out of the guest
		}
		if err != nil {
			return err
		}
		return dst.WriteFile(p, data, 0o644)
	})
}

func walkSheena(fsys sfs.FS, dir string, fn func(string, iofs.DirEntry) error) error {
	entries, err := fsys.ReadDir(dir)
	if errors.Is(err, iofs.ErrPermission) {
		return nil // refused directory: skip its subtree
	}
	if err != nil {
		return err
	}
	for _, e := range entries {
		p := path.Join(dir, e.Name())
		if err := fn(p, e); err != nil {
			return err
		}
		if e.IsDir() {
			if err := walkSheena(fsys, p, fn); err != nil {
				return err
			}
		}
	}
	return nil
}

// snapshotFiles records the set of regular-file paths currently in fsys (used to
// capture the stdlib so it can be excluded from the copy-back).
func snapshotFiles(fsys gopythonfs.FS) (map[string]bool, error) {
	set := map[string]bool{}
	err := walkBase(fsys, "/", func(p string, isDir bool) error {
		if !isDir {
			set[p] = true
		}
		return nil
	})
	return set, err
}

// copyBaseToSheena copies files from src back into the sandbox filesystem,
// skipping any path in exclude (the stdlib snapshot).
func copyBaseToSheena(src gopythonfs.FS, dst sfs.FS, exclude map[string]bool) error {
	return walkBase(src, "/", func(p string, isDir bool) error {
		if isDir || exclude[p] {
			return nil
		}
		f, err := src.OpenFile(p, os.O_RDONLY, 0)
		if err != nil {
			return err
		}
		data, rerr := io.ReadAll(f)
		_ = f.Close()
		if rerr != nil {
			return rerr
		}
		_ = dst.MkdirAll(path.Dir(p), 0o755)
		return dst.WriteFile(p, data, 0o644)
	})
}

func walkBase(fsys gopythonfs.FS, dir string, fn func(path string, isDir bool) error) error {
	f, err := fsys.OpenFile(dir, os.O_RDONLY, 0)
	if err != nil {
		return err
	}
	entries, rerr := f.ReadDir(-1)
	_ = f.Close()
	if rerr != nil {
		return rerr
	}
	for _, e := range entries {
		p := path.Join(dir, e.Name())
		isDir := e.IsDir()
		if err := fn(p, isDir); err != nil {
			return err
		}
		if isDir {
			if err := walkBase(fsys, p, fn); err != nil {
				return err
			}
		}
	}
	return nil
}
