package ingest

import (
	"compress/gzip"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/klauspost/compress/zstd"
)

// compression is the on-disk encoding of a transcript file.
type compression int

const (
	uncompressed compression = iota
	gzipCompressed
	zstdCompressed
)

// compressionOf identifies a file's compression from its extension, falling back to
// its magic bytes so a rotated transcript still opens if it lost its suffix.
func compressionOf(path string, f *os.File) (compression, error) {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".gz", ".gzip":
		return gzipCompressed, nil
	case ".zst", ".zstd":
		return zstdCompressed, nil
	}
	var magic [4]byte
	n, err := io.ReadFull(f, magic[:])
	if err != nil && err != io.EOF && err != io.ErrUnexpectedEOF {
		return uncompressed, err
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return uncompressed, err
	}
	switch {
	case n >= 2 && magic[0] == 0x1f && magic[1] == 0x8b:
		return gzipCompressed, nil
	case n == 4 && magic == [4]byte{0x28, 0xb5, 0x2f, 0xfd}:
		return zstdCompressed, nil
	}
	return uncompressed, nil
}

// openTranscript opens path for reading, transparently decompressing gzip and zstd.
// The bool reports whether the file was compressed: adapters then see the decompressed
// stream, so event offsets and lengths refer to that stream rather than the file bytes.
func openTranscript(path string) (io.ReadCloser, bool, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, false, err
	}
	kind, err := compressionOf(path, f)
	if err != nil {
		f.Close()
		return nil, false, err
	}
	switch kind {
	case gzipCompressed:
		zr, err := gzip.NewReader(f)
		if err != nil {
			f.Close()
			return nil, true, fmt.Errorf("gzip: %w", err)
		}
		return &joinedReadCloser{Reader: zr, closers: []io.Closer{zr, f}}, true, nil
	case zstdCompressed:
		zr, err := zstd.NewReader(f)
		if err != nil {
			f.Close()
			return nil, true, fmt.Errorf("zstd: %w", err)
		}
		return &joinedReadCloser{Reader: zr, closers: []io.Closer{zr.IOReadCloser(), f}}, true, nil
	default:
		return f, false, nil
	}
}

// joinedReadCloser closes its underlying layers in order, reporting the first error.
type joinedReadCloser struct {
	io.Reader
	closers []io.Closer
}

func (j *joinedReadCloser) Close() error {
	var first error
	for _, c := range j.closers {
		if err := c.Close(); err != nil && first == nil {
			first = err
		}
	}
	return first
}
