package store_test

import (
	"path/filepath"
	"testing"

	"github.com/sfrieds3/silt/internal/store"
)

func TestOptimizeKeepsFTSQueryable(t *testing.T) {
	s, err := store.Open(filepath.Join(t.TempDir(), "index.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	mustExec := func(q string, args ...any) {
		t.Helper()
		if _, err := s.DB.Exec(q, args...); err != nil {
			t.Fatal(err)
		}
	}
	mustExec(`INSERT INTO files(host, source, path, size, mtime, indexed_at) VALUES('box','pi','/demo.jsonl',1,1,'2026-01-01')`)
	mustExec(`INSERT INTO sessions(id, host, source, native_id, file_id, file, kind) VALUES('box/pi/demo','box','pi','demo',1,'/demo.jsonl','main')`)
	for i := 1; i <= 3; i++ {
		mustExec(`INSERT INTO events(session_id, seq, kind, text, off, len) VALUES('box/pi/demo',?,'message','hello world',0,1)`, i)
	}

	if err := s.Optimize(); err != nil {
		t.Fatal(err)
	}

	var n int
	if err := s.DB.QueryRow(`SELECT count(*) FROM events_fts WHERE events_fts MATCH 'hello'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 3 {
		t.Fatalf("after optimize, FTS returned %d rows, want 3", n)
	}
}
