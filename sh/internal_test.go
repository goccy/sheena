package sh

import (
	"bytes"
	"compress/gzip"
	"errors"
	iofs "io/fs"
	"strings"
	"testing"
)

func TestReadCapped(t *testing.T) {
	// At or below the limit: returned intact.
	if got, err := readCapped(strings.NewReader("hello"), 5); err != nil || string(got) != "hello" {
		t.Errorf("at limit = %q, %v", got, err)
	}
	if got, err := readCapped(strings.NewReader("hi"), 5); err != nil || string(got) != "hi" {
		t.Errorf("below limit = %q, %v", got, err)
	}
	// Over the limit: rejected as a possible bomb, without buffering it all.
	if _, err := readCapped(strings.NewReader("toolong"), 5); err == nil {
		t.Error("over limit should error")
	}
}

func TestGzDecompressBombGuard(t *testing.T) {
	// A gzip stream that decompresses to more than the backstop is refused
	// rather than buffered into host memory. Build one just over a small stand-in
	// by compressing highly-repetitive data and checking the guard mechanism via
	// readCapped; the production path uses maxDecompressedBytes.
	var b bytes.Buffer
	w := gzip.NewWriter(&b)
	_, _ = w.Write(bytes.Repeat([]byte("A"), 1024))
	_ = w.Close()

	r, err := gzip.NewReader(bytes.NewReader(b.Bytes()))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = r.Close() }()
	if _, err := readCapped(r, 512); err == nil {
		t.Error("decompression past the cap should be refused")
	}
}

func TestAsPathError(t *testing.T) {
	// A PathError is returned unchanged.
	pe := &iofs.PathError{Op: "open", Path: "/x", Err: iofs.ErrNotExist}
	if got := asPathError("stat", "/x", pe); got != error(pe) {
		t.Errorf("PathError not passed through: %v", got)
	}
	// A plain error is wrapped so interp does not treat it as fatal.
	plain := errors.New("boom")
	got := asPathError("readdir", "/y", plain)
	var wrapped *iofs.PathError
	if !errors.As(got, &wrapped) || !errors.Is(got, plain) {
		t.Errorf("plain error not wrapped: %v", got)
	}
	if wrapped.Op != "readdir" || wrapped.Path != "/y" {
		t.Errorf("wrapped fields = %+v", wrapped)
	}
}
