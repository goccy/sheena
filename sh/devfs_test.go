package sh

import (
	"io"
	iofs "io/fs"
	"strings"
	"testing"

	sfs "github.com/goccy/sheena/fs"
)

// TestDevFSContract exercises the virtual device overlay directly, covering the
// fs.FS surface commands may reach (Open/OpenFile/Read/Seek/Stat/WriteFile) for
// /dev/null, /dev/stdout and /dev/stderr, and confirming other paths delegate.
func TestDevFSContract(t *testing.T) {
	var out, errb strings.Builder
	base := sfs.NewMemFS(sfs.WithFiles(map[string]string{"/real.txt": "data"}))
	d := devFS{FS: base, stdout: &out, stderr: &errb}

	// Open + Read: /dev/null reads as empty EOF; Seek is a no-op.
	f, err := d.Open("/dev/null")
	if err != nil {
		t.Fatalf("Open(/dev/null): %v", err)
	}
	if n, rerr := f.Read(make([]byte, 4)); n != 0 || rerr != io.EOF {
		t.Errorf("read /dev/null = %d, %v", n, rerr)
	}
	if seeker, ok := f.(io.Seeker); ok {
		if off, serr := seeker.Seek(10, io.SeekStart); off != 0 || serr != nil {
			t.Errorf("seek = %d, %v", off, serr)
		}
	} else {
		t.Error("/dev/null handle is not seekable")
	}
	info, err := f.Stat()
	if err != nil {
		t.Fatalf("Stat handle: %v", err)
	}
	if info.Name() != "null" || info.Size() != 0 || info.IsDir() ||
		info.Mode()&iofs.ModeCharDevice == 0 || !info.ModTime().IsZero() || info.Sys() != nil {
		t.Errorf("devInfo = %+v mode=%v", info, info.Mode())
	}
	_ = f.Close()

	// OpenFile write to /dev/stdout routes to the stdout stream.
	w, err := d.OpenFile("/dev/stdout", 0, 0)
	if err != nil {
		t.Fatalf("OpenFile(/dev/stdout): %v", err)
	}
	if _, err := w.Write([]byte("to-stdout")); err != nil {
		t.Errorf("write /dev/stdout: %v", err)
	}
	_ = w.Close()

	// WriteFile: /dev/null discards, /dev/stderr routes to the stderr stream.
	if err := d.WriteFile("/dev/null", []byte("gone"), 0); err != nil {
		t.Errorf("WriteFile(/dev/null): %v", err)
	}
	if err := d.WriteFile("/dev/stderr", []byte("to-stderr"), 0); err != nil {
		t.Errorf("WriteFile(/dev/stderr): %v", err)
	}
	if out.String() != "to-stdout" || errb.String() != "to-stderr" {
		t.Errorf("streams: out=%q err=%q", out.String(), errb.String())
	}

	// ReadFile and Stat on a device.
	if b, err := d.ReadFile("/dev/null"); err != nil || len(b) != 0 {
		t.Errorf("ReadFile(/dev/null) = %q, %v", b, err)
	}
	if si, err := d.Stat("/dev/stderr"); err != nil || si.Name() != "stderr" {
		t.Errorf("Stat(/dev/stderr) = %v, %v", si, err)
	}

	// Non-device paths delegate to the wrapped filesystem.
	if b, err := d.ReadFile("/real.txt"); err != nil || string(b) != "data" {
		t.Errorf("delegated ReadFile = %q, %v", b, err)
	}
	if _, err := d.Open("real.txt"); err != nil { // iofs.Open wants an unrooted path
		t.Errorf("delegated Open: %v", err)
	}
	if _, err := d.OpenFile("/real.txt", 0, 0); err != nil {
		t.Errorf("delegated OpenFile: %v", err)
	}
	if _, err := d.Stat("/real.txt"); err != nil {
		t.Errorf("delegated Stat: %v", err)
	}
	if err := d.WriteFile("/w.txt", []byte("hi"), 0o644); err != nil {
		t.Errorf("delegated WriteFile: %v", err)
	}
	if b, _ := base.ReadFile("/w.txt"); string(b) != "hi" {
		t.Errorf("delegated WriteFile content = %q", b)
	}
	if _, err := d.ReadFile("/missing"); err == nil {
		t.Error("delegated ReadFile of a missing file should error")
	}

	// A write error from the underlying stream propagates through WriteFile.
	failing := devFS{FS: base, stdout: errWriter{}, stderr: errWriter{}}
	if err := failing.WriteFile("/dev/stdout", []byte("x"), 0); err == nil {
		t.Error("WriteFile to a failing /dev/stdout should return the write error")
	}
}

// errWriter fails every write, to exercise device-write error propagation.
type errWriter struct{}

func (errWriter) Write([]byte) (int, error) { return 0, io.ErrClosedPipe }
