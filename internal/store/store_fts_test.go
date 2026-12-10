package store_test

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sfrieds3/silt/internal/store"
)

func openTemp(t testing.TB) *store.Store {
	t.Helper()
	s, err := store.Open(filepath.Join(t.TempDir(), "index.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func mustExec(t testing.TB, s *store.Store, q string, args ...any) {
	t.Helper()
	if _, err := s.DB.Exec(q, args...); err != nil {
		t.Fatalf("%s: %v", q, err)
	}
}

// seed inserts one file/session and the given event texts.
func seed(t testing.TB, s *store.Store, texts []string) {
	t.Helper()
	res, err := s.DB.Exec(`INSERT INTO files(host, source, path, size, mtime, indexed_at)
		VALUES('box', 'demo', '/tmp/demo.jsonl', 0, 0, '2026-01-01T00:00:00Z')`)
	if err != nil {
		t.Fatal(err)
	}
	fileID, err := res.LastInsertId()
	if err != nil {
		t.Fatal(err)
	}
	mustExec(t, s, `INSERT INTO sessions(id, host, source, native_id, file_id, file, kind, n_events)
		VALUES('box/demo/s1', 'box', 'demo', 's1', ?, '/tmp/demo.jsonl', 'main', ?)`, fileID, len(texts))
	for i, text := range texts {
		mustExec(t, s, `INSERT INTO events(session_id, seq, kind, role, text, off, len)
			VALUES('box/demo/s1', ?, 'message', 'user', ?, 0, ?)`, i, text, len(text))
	}
}

func ftsDDL(t testing.TB, s *store.Store) string {
	t.Helper()
	var ddl string
	if err := s.DB.QueryRow(`SELECT sql FROM sqlite_master WHERE name='events_fts'`).Scan(&ddl); err != nil {
		t.Fatal(err)
	}
	return ddl
}

func TestFTSPrefixIndex(t *testing.T) {
	s := openTemp(t)
	if ddl := ftsDDL(t, s); !strings.Contains(ddl, "prefix='2 3'") {
		t.Fatalf("events_fts has no prefix index: %s", ddl)
	}
	seed(t, s, []string{"parser panic on empty input", "unrelated chat"})
	for _, q := range []string{`pars*`, `pa*`} {
		var n int
		if err := s.DB.QueryRow(`SELECT count(*) FROM events_fts WHERE events_fts MATCH ?`, q).Scan(&n); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
		if n != 1 {
			t.Fatalf("%s matched %d events, want 1", q, n)
		}
	}
}

func TestSchemaVersionBumpResetsIndex(t *testing.T) {
	path := filepath.Join(t.TempDir(), "index.db")
	s, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	seed(t, s, []string{"old event"})
	var want string
	if err := s.DB.QueryRow(`SELECT value FROM meta WHERE key='schema_version'`).Scan(&want); err != nil {
		t.Fatal(err)
	}
	mustExec(t, s, `UPDATE meta SET value='2' WHERE key='schema_version'`)
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}

	s2, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s2.Close()
	var n int
	if err := s2.DB.QueryRow(`SELECT count(*) FROM events`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatalf("old index not reset: %d events", n)
	}
	var v string
	if err := s2.DB.QueryRow(`SELECT value FROM meta WHERE key='schema_version'`).Scan(&v); err != nil {
		t.Fatal(err)
	}
	if v != want {
		t.Fatalf("schema_version = %q, want %s", v, want)
	}
	if ddl := ftsDDL(t, s2); !strings.Contains(ddl, "prefix='2 3'") {
		t.Fatalf("recreated events_fts has no prefix index: %s", ddl)
	}
}

// BenchmarkFTSPrefixQuery compares a prefix MATCH with and without the prefix index over a
// wide vocabulary, where a prefix must otherwise scan every term.
func BenchmarkFTSPrefixQuery(b *testing.B) {
	const n = 20000
	texts := make([]string, n)
	for i := range texts {
		texts[i] = fmt.Sprintf("common words here term%05d and more filler text for the index", i)
	}
	for _, tc := range []struct {
		name   string
		prefix bool
	}{
		{"prefix-index", true},
		{"no-prefix", false},
	} {
		b.Run(tc.name, func(b *testing.B) {
			s := openTemp(b)
			seed(b, s, texts)
			if !tc.prefix {
				mustExec(b, s, `DROP TABLE events_fts`)
				mustExec(b, s, `CREATE VIRTUAL TABLE events_fts USING fts5(
					text, tool, content='events', content_rowid='rowid', tokenize='porter unicode61')`)
				mustExec(b, s, `INSERT INTO events_fts(events_fts) VALUES('rebuild')`)
			}
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				rows, err := s.DB.Query(`SELECT rowid FROM events_fts WHERE events_fts MATCH 'term1999*' LIMIT 100`)
				if err != nil {
					b.Fatal(err)
				}
				for rows.Next() {
					var id int64
					if err := rows.Scan(&id); err != nil {
						b.Fatal(err)
					}
				}
				if err := rows.Close(); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
