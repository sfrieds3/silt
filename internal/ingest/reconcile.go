package ingest

// A transcript that moves (a renamed project directory) or is left behind as a copy (a
// remote mirror never deletes) would otherwise be indexed again under a file-qualified
// session id. Reconciliation keeps one indexed copy under the original id. The other file,
// if it is still on disk, keeps its files row with no sessions and a duplicates row naming
// the file that stands in for it, so it is not parsed again until it changes.

import (
	"database/sql"
	"path/filepath"
	"strings"

	"github.com/sfrieds3/silt/internal/model"
)

// candidate is an indexed file that may hold the same transcript as the one being written.
type candidate struct {
	id    int64
	path  string
	mtime int64
}

// reconciliation says what to do with the file being written.
type reconciliation struct {
	duplicateOf int64       // nonzero: an indexed file already covers this one
	supersedes  []candidate // indexed files this one replaces
}

// reconcile compares a fully parsed file with indexed files of the same source that share a
// session id and file name. Two files hold the same transcript when every session in one has
// its events as a prefix of a session in the other. isNew marks a path with no previous row,
// which wins a tie against an older or equally old copy, since a move keeps the mtime.
func (ix *Indexer) reconcile(tx *sql.Tx, t Target, path string, mtime int64, isNew bool, parsed []model.Parsed, present map[string]bool) (reconciliation, error) {
	var out reconciliation
	cands, err := candidates(tx, t, path, parsed)
	if err != nil {
		return out, err
	}
	for _, c := range cands {
		covered, covers, err := ix.compare(tx, c.id, parsed)
		if err != nil {
			return out, err
		}
		if !covered && !covers {
			continue
		}
		// covered: the parsed file has everything c has. covers: c has everything it has.
		wins := !present[c.path] || (covered && (!covers || (isNew && mtime >= c.mtime)))
		if !wins {
			return reconciliation{duplicateOf: c.id}, nil
		}
		out.supersedes = append(out.supersedes, c)
	}
	return out, nil
}

// transcriptName is a file's name without a compression suffix, so rotating a transcript to
// .zst counts as moving it.
func transcriptName(path string) string {
	name := filepath.Base(path)
	switch ext := filepath.Ext(name); strings.ToLower(ext) {
	case ".gz", ".gzip", ".zst", ".zstd":
		return strings.TrimSuffix(name, ext)
	}
	return name
}

func candidates(tx *sql.Tx, t Target, path string, parsed []model.Parsed) ([]candidate, error) {
	var out []candidate
	seen := map[int64]bool{}
	name := transcriptName(path)
	for _, p := range parsed {
		rows, err := tx.Query(`SELECT f.id, f.path, f.mtime FROM sessions s JOIN files f ON f.id = s.file_id
			WHERE s.native_id=? AND s.host=? AND s.source=? AND f.path<>? ORDER BY f.id`,
			p.Session.NativeID, t.Host, t.Source.Name, path)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var c candidate
			if err := rows.Scan(&c.id, &c.path, &c.mtime); err != nil {
				rows.Close()
				return nil, err
			}
			if !seen[c.id] && transcriptName(c.path) == name {
				seen[c.id] = true
				out = append(out, c)
			}
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// eventKey is what must match for two events to be the same. Byte offsets are left out, so a
// transcript whose header was rewritten on the move (a new cwd) still matches.
type eventKey struct {
	seq                  int
	ts, kind, role, text string
}

// compare reports whether parsed holds everything indexed for fileID (covered), and whether
// fileID holds everything in parsed (covers). A session without events matches nothing.
func (ix *Indexer) compare(tx *sql.Tx, fileID int64, parsed []model.Parsed) (covered, covers bool, err error) {
	indexed, err := indexedEvents(tx, fileID)
	if err != nil {
		return false, false, err
	}
	incoming := map[string][]eventKey{}
	for _, p := range parsed {
		for _, e := range p.Events {
			id := p.Session.NativeID
			incoming[id] = append(incoming[id], eventKey{e.Seq, e.TS, e.Kind, e.Role, ix.Redact.Apply(e.Text)})
		}
	}
	return isPrefixOf(indexed, incoming), isPrefixOf(incoming, indexed), nil
}

func indexedEvents(tx *sql.Tx, fileID int64) (map[string][]eventKey, error) {
	rows, err := tx.Query(`SELECT s.native_id, e.seq, coalesce(e.ts,''), e.kind, coalesce(e.role,''), e.text
		FROM sessions s JOIN events e ON e.session_id = s.id WHERE s.file_id=? ORDER BY s.id, e.seq`, fileID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string][]eventKey{}
	for rows.Next() {
		var id string
		var k eventKey
		if err := rows.Scan(&id, &k.seq, &k.ts, &k.kind, &k.role, &k.text); err != nil {
			return nil, err
		}
		out[id] = append(out[id], k)
	}
	return out, rows.Err()
}

func isPrefixOf(a, b map[string][]eventKey) bool {
	if len(a) == 0 {
		return false
	}
	for id, events := range a {
		other := b[id]
		if len(events) > len(other) {
			return false
		}
		for i, e := range events {
			if e != other[i] {
				return false
			}
		}
	}
	return true
}

// markDuplicate records that fileID's content is indexed through keeper. The offset is
// cleared so a later change re-parses the whole file rather than appending to nothing.
func markDuplicate(tx *sql.Tx, fileID, keeper int64) error {
	for _, q := range []string{
		`DELETE FROM events WHERE session_id IN (SELECT id FROM sessions WHERE file_id=?)`,
		`DELETE FROM sessions WHERE file_id=?`,
		`UPDATE files SET offset=-1 WHERE id=?`,
	} {
		if _, err := tx.Exec(q, fileID); err != nil {
			return err
		}
	}
	_, err := tx.Exec(`INSERT OR REPLACE INTO duplicates(file_id, of_file_id) VALUES(?,?)`, fileID, keeper)
	return err
}

func duplicatesOf(tx *sql.Tx, fileID int64) ([]int64, error) {
	rows, err := tx.Query(`SELECT file_id FROM duplicates WHERE of_file_id=?`, fileID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}
