// Package fs defines the write-capable, io/fs-compatible virtual filesystem
// used by Sheena's sandbox. Every filesystem access by bash commands (and by
// python and user tools) goes through an FS implementation so
// it can be confined to a namespace and accounted for.
package fs

import (
	"io"
	iofs "io/fs"
)

// FS is a write-capable filesystem that is also a standard io/fs.FS. Embedding
// io/fs.FS means the read side composes with fs.WalkDir, fs.ReadFile, http.FS,
// and testing/fstest; the additional methods add writes and the standard read
// extension interfaces (StatFS, ReadDirFS, ReadFileFS).
type FS interface {
	iofs.FS

	Stat(name string) (iofs.FileInfo, error)
	ReadDir(name string) ([]iofs.DirEntry, error)
	ReadFile(name string) ([]byte, error)

	OpenFile(name string, flag int, perm iofs.FileMode) (File, error)
	Mkdir(name string, perm iofs.FileMode) error
	MkdirAll(name string, perm iofs.FileMode) error
	Remove(name string) error
	RemoveAll(name string) error
	Rename(oldpath, newpath string) error
	WriteFile(name string, data []byte, perm iofs.FileMode) error
}

// File is an open file. Its read side matches io/fs.File; writing and seeking
// are additive so the same handle can back shell redirections.
type File interface {
	iofs.File
	io.Writer
	io.Seeker
}

// Limits bounds how many bytes an FS may hold. A zero field means unlimited.
type Limits struct {
	// MaxTotalBytes caps the sum of all file contents in the filesystem.
	MaxTotalBytes int64
	// MaxFileBytes caps the size of any single file.
	MaxFileBytes int64
}
