package store

import (
	"database/sql"
	"fmt"
	"path/filepath"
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
