package sh

import (
	"io"
	iofs "io/fs"
	"time"

	sfs "github.com/goccy/sheena/fs"
)

// The virtual special files Sheena provides. The host has no /dev, and these
// must never reach it, so they are served synthetically both as redirection
// targets and as command operands.
const (
	devNullPath   = "/dev/null"
	devStdoutPath = "/dev/stdout"
	devStderrPath = "/dev/stderr"
)

// openDev returns the virtual handle for name if it is one of the special device
// files, routing /dev/stdout and /dev/stderr writes to the given streams.
func openDev(name string, stdout, stderr io.Writer) (devFile, bool) {
	switch sfs.Clean(name) {
	case devNullPath:
		return devFile{name: "null", w: io.Discard}, true
	case devStdoutPath:
		return devFile{name: "stdout", w: stdout}, true
	case devStderrPath:
		return devFile{name: "stderr", w: stderr}, true
	}
	return devFile{}, false
}

// devFile is the virtual handle for /dev/null, /dev/stdout and /dev/stderr. It
// reads as empty and routes writes to w (io.Discard for /dev/null, the command's
// stdout/stderr for the others). It satisfies both io.ReadWriteCloser (for
// redirection opens) and sfs.File (for command operands).
type devFile struct {
	name string
	w    io.Writer
}

func (devFile) Read([]byte) (int, error)       { return 0, io.EOF }
func (f devFile) Write(p []byte) (int, error)  { return f.w.Write(p) }
func (devFile) Close() error                   { return nil }
func (devFile) Seek(int64, int) (int64, error) { return 0, nil }
func (f devFile) Stat() (iofs.FileInfo, error) { return devInfo{f.name}, nil }

// devInfo describes a virtual character device: zero bytes, no modification time.
type devInfo struct{ name string }

func (i devInfo) Name() string      { return i.name }
func (devInfo) Size() int64         { return 0 }
func (devInfo) Mode() iofs.FileMode { return iofs.ModeDevice | iofs.ModeCharDevice | 0o666 }
func (devInfo) ModTime() time.Time  { return time.Time{} }
func (devInfo) IsDir() bool         { return false }
func (devInfo) Sys() any            { return nil }

// devFS overlays the three virtual device files on a filesystem so they work as
// command operands (cat /dev/null, wc -l /dev/null, grep x file /dev/null, cp
// f /dev/stdout), mirroring their virtualization as redirection targets. Writes
// to /dev/stdout and /dev/stderr go to the command's own streams. Every other
// path delegates to the wrapped FS.
type devFS struct {
	sfs.FS

	stdout, stderr io.Writer
}

// device returns the virtual handle for name if it is one of the special files.
func (d devFS) device(name string) (devFile, bool) {
	return openDev(name, d.stdout, d.stderr)
}

func (d devFS) Open(name string) (iofs.File, error) {
	if f, ok := d.device(name); ok {
		return f, nil
	}
	return d.FS.Open(name)
}

func (d devFS) OpenFile(name string, flag int, perm iofs.FileMode) (sfs.File, error) {
	if f, ok := d.device(name); ok {
		return f, nil
	}
	return d.FS.OpenFile(name, flag, perm)
}

func (d devFS) ReadFile(name string) ([]byte, error) {
	if _, ok := d.device(name); ok {
		return []byte{}, nil // all three read as empty
	}
	return d.FS.ReadFile(name)
}

func (d devFS) Stat(name string) (iofs.FileInfo, error) {
	if f, ok := d.device(name); ok {
		return devInfo{f.name}, nil
	}
	return d.FS.Stat(name)
}

func (d devFS) WriteFile(name string, data []byte, perm iofs.FileMode) error {
	if dev, ok := d.device(name); ok {
		_, err := dev.w.Write(data)
		return err
	}
	return d.FS.WriteFile(name, data, perm)
}
