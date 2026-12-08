package store

import (
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func openRaw(t *testing.T, path string) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	return db
}

func mustExec(t *testing.T, db *sql.DB, q string, args ...any) {
	t.Helper()
	if _, err := db.Exec(q, args...); err != nil {
		t.Fatalf("%s: %v", q, err)
	}
}

// TestOpenResetsOldSchema checks that an index from another schema version is rebuilt
// automatically. The old sessions table deliberately lacks ended_at: applying the current
// schema before checking the version would fail while creating the sessions_ended index.
func TestOpenResetsOldSchema(t *testing.T) {
	path := filepath.Join(t.TempDir(), "index.db")
	db := openRaw(t, path)
	mustExec(t, db, `CREATE TABLE meta (key TEXT PRIMARY KEY, value TEXT)`)
	mustExec(t, db, `INSERT INTO meta VALUES ('schema_version', '1')`)
	mustExec(t, db, `CREATE TABLE sessions (id TEXT PRIMARY KEY)`)
	mustExec(t, db, `INSERT INTO sessions VALUES ('old/session')`)
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	s, err := Open(path)
	if err != nil {
		t.Fatalf("Open() with an old schema = %v, want an automatic reset", err)
	}
	defer s.Close()

	var v string
	if err := s.DB.QueryRow(`SELECT value FROM meta WHERE key='schema_version'`).Scan(&v); err != nil {
		t.Fatal(err)
	}
	if v != fmt.Sprint(schemaVersion) {
		t.Fatalf("schema_version = %q, want %d", v, schemaVersion)
	}
	var n int
	if err := s.DB.QueryRow(`SELECT count(*) FROM sessions`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatalf("sessions after reset = %d, want 0", n)
	}
}

func TestOpenKeepsCurrentSchema(t *testing.T) {
	path := filepath.Join(t.TempDir(), "index.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	mustExec(t, s.DB, `INSERT INTO meta(key, value) VALUES ('marker', 'keep')`)
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}

	s, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	var marker string
	if err := s.DB.QueryRow(`SELECT value FROM meta WHERE key='marker'`).Scan(&marker); err != nil {
		t.Fatalf("marker after reopening a current index: %v", err)
	}
	if marker != "keep" {
		t.Fatalf("marker = %q, want keep", marker)
	}
}

// newIndex creates an index with one transcript recorded exactly as the indexer would.
func newIndex(t *testing.T) (index, transcript string) {
	t.Helper()
	dir := t.TempDir()
	index = filepath.Join(dir, "index.db")
	transcript = filepath.Join(dir, "a.jsonl")
	if err := os.WriteFile(transcript, []byte("one\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(transcript)
	if err != nil {
		t.Fatal(err)
	}
	s, err := Open(index)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, err := s.DB.Exec(`INSERT INTO files(host, source, path, size, mtime, offset, next_seq, indexed_at)
		VALUES('box', 'pi', ?, ?, ?, 0, 0, '2026-01-01T00:00:00Z')`, transcript, fi.Size(), fi.ModTime().UnixNano()); err != nil {
		t.Fatal(err)
	}
	return index, transcript
}

func openWarnings(t *testing.T, index string) []string {
	t.Helper()
	s, err := OpenReadOnly(index)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	return s.Warnings()
}

func wantWarning(t *testing.T, warnings []string, substr string) {
	t.Helper()
	for _, w := range warnings {
		if strings.Contains(w, substr) {
			return
		}
	}
	t.Fatalf("no warning containing %q in %q", substr, warnings)
}

func TestOpenReadOnlyFreshIndexHasNoWarnings(t *testing.T) {
	warnings := openWarnings(t, mustIndex(t))
	if len(warnings) != 0 {
		t.Fatalf("fresh index warned: %q", warnings)
	}
}

func mustIndex(t *testing.T) string {
	t.Helper()
	index, _ := newIndex(t)
	return index
}

func TestOpenReadOnlyWarnsOnOldSchema(t *testing.T) {
	index, _ := newIndex(t)
	s, err := Open(index)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB.Exec(`UPDATE meta SET value='1' WHERE key=?`, metaSchemaVersion); err != nil {
		t.Fatal(err)
	}
	s.Close()

	wantWarning(t, openWarnings(t, index), "schema v1 does not match")
}

func TestOpenReadOnlyWarnsOnMissingSchema(t *testing.T) {
	index, _ := newIndex(t)
	s, err := Open(index)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB.Exec(`DELETE FROM meta WHERE key=?`, metaSchemaVersion); err != nil {
		t.Fatal(err)
	}
	s.Close()

	wantWarning(t, openWarnings(t, index), "no schema version")
}

func TestOpenReadOnlyWarnsOnDifferentBinaryVersion(t *testing.T) {
	old := Version
	defer func() { Version = old }()

	Version = "1.2.3"
	index := mustIndex(t)
	Version = "2.0.0"
	wantWarning(t, openWarnings(t, index), "written by silt 1.2.3, this is silt 2.0.0")
}

func TestOpenReadOnlyWarnsWhenTranscriptIsNewer(t *testing.T) {
	index, transcript := newIndex(t)
	if err := os.WriteFile(transcript, []byte("one\ntwo\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	warnings := openWarnings(t, index)
	wantWarning(t, warnings, "index is older than its transcripts")
	wantWarning(t, warnings, transcript)
}

func TestOpenReadOnlyIgnoresCommandSources(t *testing.T) {
	index := mustIndex(t)
	s, err := Open(index)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB.Exec(`INSERT INTO files(host, source, path, size, mtime, offset, next_seq, indexed_at)
		VALUES('box', 'cmd', 'command:cmd', 10, 20, 0, 0, '2026-01-01T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	s.Close()

	if warnings := openWarnings(t, index); len(warnings) != 0 {
		t.Fatalf("command source warned: %q", warnings)
	}
}
