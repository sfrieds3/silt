// Package store owns the derived SQLite index. It is a cache: delete it and `silt index`
// rebuilds it from the transcript files, which remain the source of truth.
package store

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"modernc.org/sqlite"

	"github.com/sfrieds3/silt/internal/transcript"
)

const schemaVersion = 4

// Version is the running binary's version, set by main. It is recorded in the index so a
// read-only open can tell when the index was written by a different silt build.
var Version = "dev"

const (
	metaSchemaVersion = "schema_version"
	metaSiltVersion   = "silt_version"
)

const schema = `
CREATE TABLE IF NOT EXISTS meta (key TEXT PRIMARY KEY, value TEXT);
CREATE TABLE IF NOT EXISTS files (
  id INTEGER PRIMARY KEY,
  host TEXT NOT NULL,
  source TEXT NOT NULL,
  path TEXT NOT NULL,
  size INTEGER NOT NULL,
  mtime INTEGER NOT NULL,
  offset INTEGER NOT NULL DEFAULT 0,   -- bytes consumed up to the last complete line
  next_seq INTEGER NOT NULL DEFAULT 0, -- line index of the next unparsed line
  indexed_at TEXT NOT NULL,
  UNIQUE(host, source, path)
);
-- A file whose transcript is indexed through another copy; see internal/ingest/reconcile.go.
CREATE TABLE IF NOT EXISTS duplicates (
  file_id INTEGER PRIMARY KEY REFERENCES files(id) ON DELETE CASCADE,
  of_file_id INTEGER NOT NULL REFERENCES files(id) ON DELETE CASCADE
);
CREATE TABLE IF NOT EXISTS sessions (
  id TEXT PRIMARY KEY,          -- host/source/native_id
  host TEXT NOT NULL,
  source TEXT NOT NULL,
  native_id TEXT NOT NULL,
  file_id INTEGER NOT NULL REFERENCES files(id) ON DELETE CASCADE,
  file TEXT NOT NULL,
  kind TEXT NOT NULL,
  parent_id TEXT,
  cwd TEXT,
  project TEXT,
  branch TEXT,
  title TEXT,
  first_prompt TEXT,
  last_prompt TEXT,       -- most recent user message, so a session row identifies itself
  started_at TEXT,
  ended_at TEXT,
  models TEXT,
  n_events INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS sessions_project ON sessions(project, ended_at);
CREATE INDEX IF NOT EXISTS sessions_ended ON sessions(ended_at);
CREATE INDEX IF NOT EXISTS sessions_parent ON sessions(parent_id);
CREATE INDEX IF NOT EXISTS sessions_native ON sessions(native_id);
CREATE INDEX IF NOT EXISTS duplicates_of ON duplicates(of_file_id);
CREATE TABLE IF NOT EXISTS events (
  rowid INTEGER PRIMARY KEY,
  session_id TEXT NOT NULL REFERENCES sessions(id) ON DELETE CASCADE,
  seq INTEGER NOT NULL,
  entry_id TEXT,
  parent_id TEXT,
  ts TEXT,
  kind TEXT NOT NULL,
  role TEXT,
  tool TEXT,
  text TEXT NOT NULL,
  off INTEGER NOT NULL,
  len INTEGER NOT NULL,
  UNIQUE(session_id, seq)
);
CREATE INDEX IF NOT EXISTS events_ts ON events(ts);
-- prefix='2 3' indexes 2- and 3-character prefixes so prefix queries (term*) narrow
-- instead of scanning the whole vocabulary.
CREATE VIRTUAL TABLE IF NOT EXISTS events_fts USING fts5(
  text, tool, content='events', content_rowid='rowid', tokenize='porter unicode61',
  prefix='2 3'
);
CREATE TRIGGER IF NOT EXISTS events_ai AFTER INSERT ON events BEGIN
  INSERT INTO events_fts(rowid, text, tool) VALUES (new.rowid, new.text, coalesce(new.tool, ''));
END;
CREATE TRIGGER IF NOT EXISTS events_ad AFTER DELETE ON events BEGIN
  INSERT INTO events_fts(events_fts, rowid, text, tool) VALUES ('delete', old.rowid, old.text, coalesce(old.tool, ''));
END;

-- Convenience views for common agent queries. They pre-join event rows to session
-- metadata so callers do not repeat the same joins.
CREATE VIEW IF NOT EXISTS v_user_messages AS
SELECT e.session_id, e.seq, e.ts, e.text,
       s.project, s.branch, s.kind, s.title, s.cwd, s.ended_at
FROM events e JOIN sessions s ON s.id = e.session_id
WHERE e.kind = 'message' AND e.role = 'user';
CREATE VIEW IF NOT EXISTS v_assistant_messages AS
SELECT e.session_id, e.seq, e.ts, e.text,
       s.project, s.branch, s.kind, s.title, s.cwd, s.ended_at
FROM events e JOIN sessions s ON s.id = e.session_id
WHERE e.kind = 'message' AND e.role = 'assistant';
CREATE VIEW IF NOT EXISTS v_tool_calls AS
SELECT e.session_id, e.seq, e.ts, e.tool, e.text AS call,
       s.project, s.branch, s.kind, s.title, s.cwd, s.ended_at
FROM events e JOIN sessions s ON s.id = e.session_id
WHERE e.kind = 'tool_call';
CREATE VIEW IF NOT EXISTS v_tool_results AS
SELECT e.session_id, e.seq, e.ts, e.tool, e.text AS result,
       s.project, s.branch, s.kind, s.title, s.cwd, s.ended_at
FROM events e JOIN sessions s ON s.id = e.session_id
WHERE e.kind = 'tool_result';
CREATE VIEW IF NOT EXISTS v_edits AS
SELECT e.session_id, e.seq, e.ts, e.tool, e.text AS edit,
       s.project, s.branch, s.kind, s.title, s.cwd, s.ended_at
FROM events e JOIN sessions s ON s.id = e.session_id
WHERE e.kind = 'tool_call' AND e.tool IN ('edit','write','Edit','Write','multi_edit');
CREATE VIEW IF NOT EXISTS v_files AS
SELECT f.id, f.host, f.source, f.path, f.size, f.mtime, f.indexed_at,
       count(s.id) AS sessions, coalesce(sum(s.n_events), 0) AS events
FROM files f LEFT JOIN sessions s ON s.file_id = f.id
GROUP BY f.id;
`

// Store wraps the index database.
type Store struct {
	DB   *sql.DB
	Path string

	warnings []string
}

// Warnings reports index health problems found while opening the index. They are advisory:
// the index is a cache, so callers print them and suggest `silt index` instead of failing.
func (s *Store) Warnings() []string { return s.warnings }

// DefaultPath is $XDG_DATA_HOME/silt/index.db.
func DefaultPath() string {
	base := os.Getenv("XDG_DATA_HOME")
	if base == "" {
		home, _ := os.UserHomeDir()
		base = filepath.Join(home, ".local", "share")
	}
	return filepath.Join(base, "silt", "index.db")
}

// Open opens (creating if needed) a read-write index.
func Open(path string) (*Store, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	// _txlock=immediate takes the write lock at BEGIN, so writers queue on busy_timeout
	// instead of failing a read→write upgrade mid-transaction.
	dsn := sqliteURI(path) + "?_txlock=immediate&_pragma=journal_mode(WAL)&_pragma=busy_timeout(10000)&_pragma=foreign_keys(1)&_pragma=synchronous(NORMAL)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	if err := initSchema(db); err != nil {
		db.Close()
		return nil, err
	}
	_ = os.Chmod(path, 0o600)
	return &Store{DB: db, Path: path}, nil
}

// initSchema creates the index schema, resetting an index written by another schema
// version first. The version check must run before the schema is applied: an old table
// may lack columns that the current indexes or triggers reference, which would otherwise
// fail the open before the mismatch could be handled.
func initSchema(db *sql.DB) error {
	var v string
	// A fresh index has no meta table yet; the scan error just leaves v empty.
	_ = db.QueryRow(`SELECT value FROM meta WHERE key=?`, metaSchemaVersion).Scan(&v)
	if v != "" && v != fmt.Sprint(schemaVersion) {
		// The index is a disposable cache rebuilt from transcripts, so a mismatched schema
		// is reset in place rather than making the user delete the database by hand.
		for _, q := range []string{
			`DROP TABLE IF EXISTS events_fts`,
			`DROP TABLE IF EXISTS events`,
			`DROP TABLE IF EXISTS sessions`,
			`DROP TABLE IF EXISTS duplicates`,
			`DROP TABLE IF EXISTS files`,
			`DROP TABLE IF EXISTS meta`,
		} {
			if _, err := db.Exec(q); err != nil {
				return fmt.Errorf("reset index schema: %w", err)
			}
		}
	}
	if _, err := db.Exec(schema); err != nil {
		return fmt.Errorf("init schema: %w", err)
	}
	_, _ = db.Exec(`INSERT OR REPLACE INTO meta(key, value) VALUES(?, ?)`, metaSchemaVersion, fmt.Sprint(schemaVersion))
	_, _ = db.Exec(`INSERT OR REPLACE INTO meta(key, value) VALUES(?, ?)`, metaSiltVersion, Version)
	return nil
}

// OpenReadOnly opens the index with writes disabled, for user-supplied SQL. It cannot
// migrate or refresh the index, so it records health problems in Warnings instead: an
// index from another schema or binary version, or one older than its transcript files.
func OpenReadOnly(path string) (*Store, error) {
	if _, err := os.Stat(path); os.IsNotExist(err) {
		return nil, fmt.Errorf("no index at %s; run `silt index` first", path)
	} else if err != nil {
		return nil, err
	}
	dsn := sqliteURI(path) + "?mode=ro&_pragma=query_only(1)&_pragma=busy_timeout(10000)"
	// A private driver carries the raw() SQL function into this read-only
	// connection without touching the process-global "sqlite" driver.
	drv := &sqlite.Driver{}
	if err := drv.RegisterScalarFunction("raw", 3, rawSQL); err != nil {
		return nil, fmt.Errorf("register raw(): %w", err)
	}
	db := sql.OpenDB(readOnlyConnector{drv: drv, dsn: dsn})
	s := &Store{DB: db, Path: path}
	s.warnings = s.healthWarnings()
	return s, nil
}

// readOnlyConnector opens connections through one driver instance, so SQL
// functions registered on it reach only these connections.
type readOnlyConnector struct {
	drv *sqlite.Driver
	dsn string
}

func (c readOnlyConnector) Connect(context.Context) (driver.Conn, error) { return c.drv.Open(c.dsn) }
func (c readOnlyConnector) Driver() driver.Driver                        { return c.drv }

// maxRawBytes caps one raw() call so a query cannot ask the process to allocate
// an arbitrary buffer.
const maxRawBytes = 1 << 20

// rawSQL implements raw(file, off, len): the verbatim transcript bytes for an
// event, read from the file at the stored offset and length. It only reads.
func rawSQL(_ *sqlite.FunctionContext, args []driver.Value) (driver.Value, error) {
	if len(args) != 3 {
		return nil, fmt.Errorf("raw(file, off, len) takes 3 arguments")
	}
	for _, a := range args {
		if a == nil {
			return nil, nil
		}
	}
	file, ok := args[0].(string)
	if !ok {
		return nil, fmt.Errorf("raw: file must be text")
	}
	off, ok := args[1].(int64)
	if !ok {
		return nil, fmt.Errorf("raw: off must be an integer")
	}
	n, ok := args[2].(int64)
	if !ok {
		return nil, fmt.Errorf("raw: len must be an integer")
	}
	if off < 0 || n < 0 {
		return nil, fmt.Errorf("raw: off and len must not be negative")
	}
	if n > maxRawBytes {
		return nil, fmt.Errorf("raw: len %d exceeds the %d-byte cap", n, maxRawBytes)
	}
	return transcript.ReadRaw(file, off, int(n))
}

// healthWarnings checks the metadata a reader depends on without touching the index. A
// query error means a table is missing, which the schema warning already explains.
func (s *Store) healthWarnings() []string {
	var out []string
	var schema string
	if err := s.DB.QueryRow(`SELECT value FROM meta WHERE key=?`, metaSchemaVersion).Scan(&schema); err != nil {
		out = append(out, "index has no schema version; run `silt index` to rebuild it")
	} else if schema != fmt.Sprint(schemaVersion) {
		out = append(out, fmt.Sprintf("index schema v%s does not match this silt (v%d); run `silt index` to rebuild it", schema, schemaVersion))
	}
	var written string
	if err := s.DB.QueryRow(`SELECT value FROM meta WHERE key=?`, metaSiltVersion).Scan(&written); err == nil &&
		written != "" && written != Version && written != "dev" && Version != "dev" {
		out = append(out, fmt.Sprintf("index was written by silt %s, this is silt %s; run `silt index` to refresh it", written, Version))
	}
	return append(out, s.staleWarnings()...)
}

// staleWarnings compares each indexed file with the transcript on disk. Size or mtime
// differs exactly when the indexer would re-parse it, so this is the same staleness test
// `silt index` uses. Command sources have virtual paths and are skipped.
func (s *Store) staleWarnings() []string {
	rows, err := s.DB.Query(`SELECT path, size, mtime FROM files ORDER BY path`)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var stale []string
	for rows.Next() {
		var path string
		var size, mtime int64
		if err := rows.Scan(&path, &size, &mtime); err != nil {
			return nil
		}
		if strings.HasPrefix(path, "command:") {
			continue
		}
		fi, err := os.Stat(path)
		if err != nil {
			continue // removed or unreadable files are an index-run concern, not a stale read
		}
		if fi.Size() != size || fi.ModTime().UnixNano() != mtime {
			stale = append(stale, path)
		}
	}
	if err := rows.Err(); err != nil || len(stale) == 0 {
		return nil
	}
	example := stale[0]
	if len(stale) > 1 {
		example = fmt.Sprintf("%s and %d more", stale[0], len(stale)-1)
	}
	return []string{fmt.Sprintf("index is older than its transcripts (%s); run `silt index`", example)}
}

func sqliteURI(path string) string {
	// Escape filename characters that SQLite interprets as URI parameters or fragments.
	return "file:" + (&url.URL{Path: path}).EscapedPath()
}

func (s *Store) Close() error { return s.DB.Close() }

// Optimize merges the FTS index's segments and refreshes SQLite's planner
// statistics. Indexing commits one transaction per file, so this belongs after a
// whole pass rather than after every write.
func (s *Store) Optimize() error {
	if _, err := s.DB.Exec(`INSERT INTO events_fts(events_fts) VALUES('optimize')`); err != nil {
		return err
	}
	_, err := s.DB.Exec(`PRAGMA optimize`)
	return err
}

// FileInfo is the recorded index state for one file.
type FileInfo struct {
	ID      int64
	Size    int64
	Mtime   int64
	Offset  int64 // bytes consumed up to the last complete line
	NextSeq int   // line index of the next unparsed line
}

// FileState returns the recorded state for a file, or ok=false.
func (s *Store) FileState(host, source, path string) (FileInfo, bool) {
	var fi FileInfo
	err := s.DB.QueryRow(`SELECT id, size, mtime, offset, next_seq FROM files WHERE host=? AND source=? AND path=?`, host, source, path).
		Scan(&fi.ID, &fi.Size, &fi.Mtime, &fi.Offset, &fi.NextSeq)
	return fi, err == nil
}

// KnownFiles lists files recorded for a host/source.
func (s *Store) KnownFiles(host, source string) (map[string]int64, error) {
	rows, err := s.DB.Query(`SELECT path, id FROM files WHERE host=? AND source=?`, host, source)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]int64{}
	for rows.Next() {
		var p string
		var id int64
		if err := rows.Scan(&p, &id); err != nil {
			return nil, err
		}
		out[p] = id
	}
	return out, rows.Err()
}

// RecheckDuplicates makes the next pass re-read the copies hidden behind a file.
func (s *Store) RecheckDuplicates(id int64) error {
	_, err := s.DB.Exec(`UPDATE files SET size=-1 WHERE id IN (SELECT file_id FROM duplicates WHERE of_file_id=?)`, id)
	return err
}

// DeleteFile removes a file and everything derived from it.
func (s *Store) DeleteFile(id int64) error {
	tx, err := s.DB.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := DeleteFileTx(tx, id); err != nil {
		return err
	}
	return tx.Commit()
}

// DeleteFileTx is DeleteFile inside an existing transaction.
func DeleteFileTx(tx *sql.Tx, id int64) error {
	for _, q := range []string{
		`DELETE FROM events WHERE session_id IN (SELECT id FROM sessions WHERE file_id=?)`,
		`DELETE FROM sessions WHERE file_id=?`,
		`DELETE FROM files WHERE id=?`,
	} {
		if _, err := tx.Exec(q, id); err != nil {
			return err
		}
	}
	return nil
}

// SessionID builds the global session key.
func SessionID(host, source, native string) string { return host + "/" + source + "/" + native }

// Now is overridable for tests.
var Now = func() time.Time { return time.Now() }

// QueryMaps runs a query and returns rows as ordered column/value maps, capped at limit rows.
func QueryMaps(ctx context.Context, db *sql.DB, limit int, q string, args ...any) ([]string, [][]any, bool, error) {
	rows, err := db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, nil, false, err
	}
	defer rows.Close()
	cols, err := rows.Columns()
	if err != nil {
		return nil, nil, false, err
	}
	var out [][]any
	truncated := false
	for rows.Next() {
		if len(out) >= limit {
			truncated = true
			break
		}
		vals := make([]any, len(cols))
		ptrs := make([]any, len(cols))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			return nil, nil, false, err
		}
		for i, v := range vals {
			if b, ok := v.([]byte); ok {
				vals[i] = string(b)
			}
		}
		out = append(out, vals)
	}
	return cols, out, truncated, rows.Err()
}

// IsReadOnlySQL is a cheap guard in front of the query_only pragma.
func IsReadOnlySQL(q string) bool {
	t := strings.ToLower(strings.TrimSpace(q))
	for strings.HasPrefix(t, "--") {
		if i := strings.IndexByte(t, '\n'); i >= 0 {
			t = strings.TrimSpace(t[i+1:])
		} else {
			return false
		}
	}
	return strings.HasPrefix(t, "select") || strings.HasPrefix(t, "with") || strings.HasPrefix(t, "explain") || strings.HasPrefix(t, "pragma table_info") || strings.HasPrefix(t, "values")
}

// ErrLocked is returned by Lock(false) when another process is indexing.
var ErrLocked = fmt.Errorf("another silt process is indexing")

// Lock takes the index-wide writer lock (an flock on <index>.lock), so only one process
// indexes at a time. With wait=false it returns ErrLocked instead of blocking. The lock is
// released by the returned func or when the process exits.
func Lock(indexPath string, wait bool) (func(), error) {
	if err := os.MkdirAll(filepath.Dir(indexPath), 0o700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(indexPath+".lock", os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	how := syscall.LOCK_EX
	if !wait {
		how |= syscall.LOCK_NB
	}
	if err := syscall.Flock(int(f.Fd()), how); err != nil {
		f.Close()
		if err == syscall.EWOULDBLOCK {
			return nil, ErrLocked
		}
		return nil, err
	}
	return func() { syscall.Flock(int(f.Fd()), syscall.LOCK_UN); f.Close() }, nil
}
