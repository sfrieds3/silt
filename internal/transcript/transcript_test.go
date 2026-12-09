package transcript

import (
	"bytes"
	"compress/gzip"
	"os"
	"path/filepath"
	"testing"
)

func TestCompressionByMagic(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "rotated.jsonl")
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	if _, err := zw.Write([]byte("{\"session\":\"s1\",\"role\":\"user\"}\n")); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, buf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if kind, err := compressionOf(path, f); err != nil || kind != gzipCompressed {
		t.Fatalf("compressionOf = %v, %v; want gzip", kind, err)
	}
	raw, err := ReadRaw(path, 0, 10)
	if err != nil || raw != `{"session"` {
		t.Fatalf("ReadRaw = %q, %v", raw, err)
	}
}
