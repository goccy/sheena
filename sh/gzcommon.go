package sh

import (
	"bytes"
	"compress/gzip"
	"fmt"
	"io"
)

// maxDecompressedBytes is a backstop against decompression/extraction bombs: a
// tiny gzip or tar can expand to gigabytes, and the expansion is buffered before
// any per-file cap can see it. Reads through readCapped stop here rather than
// letting a crafted archive exhaust host memory. It is a deliberately generous
// ceiling for a lightweight sandbox; genuine larger payloads are out of scope.
const maxDecompressedBytes = 256 << 20 // 256 MiB

// readCapped reads all of r but fails if it would exceed limit, bounding memory
// to limit+1 bytes rather than trusting the source's advertised or actual size.
func readCapped(r io.Reader, limit int64) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("decompressed output exceeds %d bytes (possible decompression bomb)", limit)
	}
	return data, nil
}

func gzCompress(data []byte) ([]byte, error) {
	var b bytes.Buffer
	w := gzip.NewWriter(&b)
	if _, err := w.Write(data); err != nil {
		return nil, err
	}
	if err := w.Close(); err != nil {
		return nil, err
	}
	return b.Bytes(), nil
}

func gzDecompress(data []byte) ([]byte, error) {
	r, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	defer func() { _ = r.Close() }()
	return readCapped(r, maxDecompressedBytes)
}
