package ingest

import (
	"bytes"
	"compress/gzip"
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/klauspost/compress/zstd"
	"github.com/sfrieds3/silt/internal/config"
	"github.com/sfrieds3/silt/internal/store"
)

func encoded(t *testing.T, kind compression, body string) []byte {
	t.Helper()
	var buf bytes.Buffer
	var w io.WriteCloser
	switch kind {
	case gzipCompressed:
		w = gzip.NewWriter(&buf)
	case zstdCompressed:
		zw, err := zstd.NewWriter(&buf)
		if err != nil {
			t.Fatal(err)
		}
		w = zw
	default:
		return []byte(body)
	}
	if _, err := io.WriteString(w, body); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func writeCompressed(t *testing.T, path string, kind compression, body string) {
	t.Helper()
	if err := os.WriteFile(path, encoded(t, kind, body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func compressedIndex(t *testing.T, src string, include ...string) (*config.Config, *store.Store) {
	t.Helper()
	c := &config.Config{Host: "box", Index: filepath.Join(t.TempDir(), "index.db"),
		Sources: []config.Source{{Name: "demo", Adapter: "generic-jsonl", Root: src, Include: include}}}
	s, err := store.Open(c.Index)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	ix := &Indexer{Store: s, Redact: NewRedactor(nil)}
	st := ix.Run(context.Background(), Targets(c))
	if len(st.Errors) > 0 {
		t.Fatalf("index errors: %v", st.Errors)
	}
	return c, s
}

const twoLines = `{"session":"s1","role":"user","text":"compressed hello"}` + "\n" +
	`{"session":"s1","role":"assistant","text":"compressed answer"}` + "\n"

func TestIndexCompressedTranscripts(t *testing.T) {
	src := t.TempDir()
	writeCompressed(t, filepath.Join(src, "a.jsonl.gz"), gzipCompressed, twoLines)
	writeCompressed(t, filepath.Join(src, "b.jsonl.zst"), zstdCompressed, twoLines)
	writeCompressed(t, filepath.Join(src, "c.jsonl"), uncompressed, twoLines)

	c, s := compressedIndex(t, src, "*.jsonl", "*.jsonl.gz", "*.jsonl.zst")

	stats := (&Indexer{Store: s, Redact: NewRedactor(nil)}).Run(context.Background(), Targets(c))
	if stats.Files != 3 || stats.Changed != 0 || stats.Sessions != 0 {
		t.Fatalf("second run = %+v, want 3 unchanged files", stats)
	}
	var n int
	if err := s.DB.QueryRow(`SELECT count(*) FROM events`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 6 {
		t.Fatalf("events = %d, want 6", n)
	}
	rows, err := s.DB.Query(`SELECT s.file, e.off, e.len FROM events e JOIN sessions s ON s.id = e.session_id ORDER BY s.file, e.seq`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	seen := 0
	for rows.Next() {
		var file string
		var off int64
		var ln int
		if err := rows.Scan(&file, &off, &ln); err != nil {
			t.Fatal(err)
		}
		raw, err := ReadRaw(file, off, ln)
		if err != nil {
			t.Fatalf("ReadRaw(%s, %d, %d): %v", file, off, ln, err)
		}
		if !strings.HasPrefix(raw, `{"session":"s1"`) || !strings.Contains(raw, "compressed") || strings.HasSuffix(raw, "\n") {
			t.Fatalf("raw line = %q, want the stored line without its newline", raw)
		}
		seen++
	}
	if seen != 6 {
		t.Fatalf("read %d raw lines, want 6", seen)
	}
}

func TestCompressedFileIsNeverResumed(t *testing.T) {
	src := t.TempDir()
	path := filepath.Join(src, "a.jsonl.gz")
	writeCompressed(t, path, gzipCompressed, twoLines)
	c, s := compressedIndex(t, src, "*.jsonl.gz")

	fi, ok := s.FileState("box", "demo", path)
	if !ok || fi.Offset != -1 {
		t.Fatalf("file state = %+v (ok %v), want a -1 offset", fi, ok)
	}

	// Append a second gzip member with one more line, then re-index.
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Write(encoded(t, gzipCompressed, `{"session":"s1","role":"user","text":"appended"}`+"\n")); err != nil {
		t.Fatal(err)
	}
	f.Close()

	st := (&Indexer{Store: s, Redact: NewRedactor(nil)}).Run(context.Background(), Targets(c))
	if st.Changed != 1 || st.Events != 3 || len(st.Errors) > 0 {
		t.Fatalf("re-index = %+v, want one changed file with three events total", st)
	}
	if fi, _ := s.FileState("box", "demo", path); fi.Offset != -1 {
		t.Fatalf("offset after re-index = %d, want -1", fi.Offset)
	}
}

func TestCompressionByMagic(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "rotated.jsonl")
	writeCompressed(t, path, gzipCompressed, twoLines)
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
