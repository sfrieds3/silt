// Package ingest walks configured sources and refreshes the index for files that changed.
package ingest

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/sfrieds3/silt/internal/adapter"
	"github.com/sfrieds3/silt/internal/config"
	"github.com/sfrieds3/silt/internal/model"
	"github.com/sfrieds3/silt/internal/store"
	"github.com/sfrieds3/silt/internal/transcript"
)

// Stats summarizes one index run.
type Stats struct {
	Files, Changed, Removed, Sessions, Events int
	// Moved counts indexed files replaced by the same transcript at a new path, and
	// Duplicates counts files left unindexed because another copy covers them.
	Moved, Duplicates int
	Errors            []string
}

func (st *Stats) add(o Stats) {
	st.Files += o.Files
	st.Changed += o.Changed
	st.Removed += o.Removed
	st.Sessions += o.Sessions
	st.Events += o.Events
	st.Moved += o.Moved
	st.Duplicates += o.Duplicates
	st.Errors = append(st.Errors, o.Errors...)
}

// Progress is a snapshot of the work done on one target so far. Done marks the
// target's final snapshot, so a display can print it as a completed line.
type Progress struct {
	Host, Source            string
	Files, Changed, Removed int
	Sessions, Events        int
	Done                    bool
}

// progressEvery is the minimum gap between mid-target Progress callbacks.
const progressEvery = 200 * time.Millisecond

// Target is one concrete source to scan: a local source or a remote source's mirror.
type Target struct {
	Host   string
	Source config.Source
	Root   string // resolved directory to walk
}

// Targets expands config into scan targets (local sources + mirrored remotes).
func Targets(c *config.Config) []Target {
	var out []Target
	for _, s := range c.Sources {
		if !s.Disable {
			out = append(out, Target{Host: c.Host, Source: s, Root: s.Root})
		}
	}
	for _, r := range c.Remotes {
		if r.Disable {
			continue
		}
		for _, s := range r.Sources {
			if !s.Disable {
				out = append(out, Target{Host: r.Name, Source: s, Root: filepath.Join(c.Mirror, r.Name, s.Name)})
			}
		}
	}
	return out
}

// Indexer refreshes the store.
type Indexer struct {
	Store  *store.Store
	Redact *Redactor
	Force  bool
	// DryRun reports what would change without parsing, writing, or deleting anything.
	DryRun bool
	Log    func(format string, args ...any)
	// Progress, when set, is called when a target starts, periodically while it is
	// scanned, and once more when it finishes. Long runs (especially Force, which
	// re-parses everything) use it to show they are still working.
	Progress func(Progress)

	now          func() time.Time // test hook; nil means time.Now
	lastProgress time.Time
}

// Run indexes every target, removing files that disappeared.
func (ix *Indexer) Run(ctx context.Context, targets []Target) Stats {
	var total Stats
	for _, t := range targets {
		if ctx.Err() != nil {
			break
		}
		var st Stats
		ix.lastProgress = time.Time{}
		ix.progress(t, st, false)
		if t.Source.Adapter == "command" {
			ix.runCommand(ctx, t, &st)
		} else {
			ix.runFiles(ctx, t, &st)
		}
		ix.progress(t, st, true)
		total.add(st)
	}
	// One pass is the right granularity: per-file transactions leave many small FTS
	// segments, and merging them after the pass keeps search fast without paying the
	// merge cost on every write.
	if ctx.Err() == nil && (total.Changed > 0 || total.Removed > 0 || total.Moved > 0) {
		if err := ix.Store.Optimize(); err != nil {
			total.Errors = append(total.Errors, "optimize index: "+err.Error())
		}
	}
	return total
}

func (ix *Indexer) clock() time.Time {
	if ix.now != nil {
		return ix.now()
	}
	return time.Now()
}

// progress delivers a snapshot, throttling mid-target updates to progressEvery.
func (ix *Indexer) progress(t Target, st Stats, done bool) {
	if ix.Progress == nil {
		return
	}
	if !done {
		now := ix.clock()
		if !ix.lastProgress.IsZero() && now.Sub(ix.lastProgress) < progressEvery {
			return
		}
		ix.lastProgress = now
	}
	ix.Progress(Progress{Host: t.Host, Source: t.Source.Name, Files: st.Files, Changed: st.Changed,
		Removed: st.Removed, Sessions: st.Sessions, Events: st.Events, Done: done})
}

func (ix *Indexer) runFiles(ctx context.Context, t Target, st *Stats) {
	ad, err := adapter.New(t.Source.Adapter, adapter.Options{Fields: t.Source.Fields})
	if err != nil {
		st.Errors = append(st.Errors, err.Error())
		return
	}
	known, err := ix.Store.KnownFiles(t.Host, t.Source.Name)
	if err != nil {
		st.Errors = append(st.Errors, err.Error())
		return
	}
	seen := map[string]bool{}
	type found struct {
		path string
		info fs.FileInfo
	}
	var files []found
	walkErr := filepath.WalkDir(t.Root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			if p == t.Root && os.IsNotExist(err) {
				return filepath.SkipAll
			}
			// Record and keep walking so a partial index is visible instead of silent.
			st.Errors = append(st.Errors, fmt.Sprintf("%s: %v", p, err))
			if d != nil && d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if d.IsDir() || !Matches(t.Source, t.Root, p) {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			st.Errors = append(st.Errors, fmt.Sprintf("%s: %v", p, err))
			return nil
		}
		seen[p] = true
		files = append(files, found{p, info})
		return nil
	})
	if walkErr != nil && walkErr != filepath.SkipAll && ctx.Err() == nil {
		st.Errors = append(st.Errors, walkErr.Error())
	}
	if ctx.Err() != nil {
		return
	}
	// A copy hidden behind a file that is now gone has to be looked at again.
	if !ix.DryRun {
		for p, id := range known {
			if !seen[p] {
				if err := ix.Store.RecheckDuplicates(id); err != nil {
					st.Errors = append(st.Errors, fmt.Sprintf("%s: %v", p, err))
				}
			}
		}
	}
	for _, file := range files {
		if ctx.Err() != nil {
			break
		}
		p, info := file.path, file.info
		st.Files++
		ix.progress(t, *st, false)
		fi, ok := ix.Store.FileState(t.Host, t.Source.Name, p)
		if ok && !ix.Force && fi.Size == info.Size() && fi.Mtime == info.ModTime().UnixNano() {
			continue
		}
		if ix.DryRun {
			st.Changed++
			ix.progress(t, *st, false)
			continue
		}
		f, compressed, err := transcript.Open(p)
		if err != nil {
			st.Errors = append(st.Errors, err.Error())
			continue
		}
		// Append-only transcripts can resume at the byte offset of the last complete line.
		// Anything suspicious (shrink, stale offset, missing state, --force) re-parses fully.
		// A compressed file's stored offset is meaningless against its on-disk size, so it
		// is always parsed whole and its offset is stored as -1 to disable resuming.
		appending := !compressed && ok && !ix.Force && fi.Offset >= 0 && fi.Offset <= info.Size()
		start := adapter.Progress{}
		if appending {
			start = adapter.Progress{Seq: fi.NextSeq, Off: fi.Offset}
			if _, err := f.(io.Seeker).Seek(fi.Offset, io.SeekStart); err != nil {
				appending = false
			}
		}
		var parsed adapter.Result
		var progress adapter.Progress
		var perr error
		if inc, resumable := ad.(adapter.Incremental); resumable {
			parsed, progress, perr = inc.ParseFrom(p, f, start)
		} else {
			if appending {
				appending = false
				if _, err := f.(io.Seeker).Seek(0, io.SeekStart); err != nil {
					f.Close()
					st.Errors = append(st.Errors, err.Error())
					continue
				}
			}
			parsed, perr = ad.Parse(p, f)
			progress = adapter.Progress{Seq: maxSeq(parsed.Parsed) + 1, Off: info.Size()}
		}
		f.Close()
		if compressed {
			progress.Off = -1
		}
		if perr != nil {
			st.Errors = append(st.Errors, fmt.Sprintf("%s: %v", p, perr))
			continue
		}
		oldID := fi.ID
		if parsed.Skipped > 0 {
			st.Errors = append(st.Errors, fmt.Sprintf("%s: %d malformed JSONL line(s) skipped", p, parsed.Skipped))
		}
		if !ok {
			oldID = 0
		}
		dropped, err := ix.write(t, p, oldID, info.Size(), info.ModTime().UnixNano(), progress, parsed.Parsed, appending, seen, st)
		if err != nil {
			st.Errors = append(st.Errors, fmt.Sprintf("%s: %v", p, err))
		}
		// SQLite can reuse a dropped row id, so forget it before the removal pass.
		for _, path := range dropped {
			delete(known, path)
		}
		ix.progress(t, *st, false)
	}
	if ctx.Err() != nil {
		return
	}
	for p, id := range known {
		if !seen[p] {
			if ix.DryRun {
				st.Removed++
			} else if err := ix.Store.DeleteFile(id); err == nil {
				st.Removed++
			}
		}
	}
}

func (ix *Indexer) runCommand(ctx context.Context, t Target, st *Stats) {
	cctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(cctx, config.Expand(t.Source.Command[0]), t.Source.Command[1:]...)
	var errb bytes.Buffer
	cmd.Stderr = &errb
	out, err := cmd.Output()
	if err != nil {
		st.Errors = append(st.Errors, fmt.Sprintf("source %s: %v: %s", t.Source.Name, err, strings.TrimSpace(errb.String())))
		return
	}
	virt := "command:" + t.Source.Name
	sum := sha256.Sum256(out)
	sig := int64(0)
	for _, b := range sum[:8] {
		sig = sig<<8 | int64(b)
	}
	st.Files++
	fi, ok := ix.Store.FileState(t.Host, t.Source.Name, virt)
	if ok && !ix.Force && fi.Size == int64(len(out)) && fi.Mtime == sig {
		return
	}
	if ix.DryRun {
		st.Changed++
		return
	}
	g, _ := adapter.NewGeneric(t.Source.Fields)
	parsed, progress, err := g.ParseFrom(virt, bytes.NewReader(out), adapter.Progress{})
	if err != nil {
		st.Errors = append(st.Errors, err.Error())
		return
	}
	oldID := fi.ID
	if parsed.Skipped > 0 {
		st.Errors = append(st.Errors, fmt.Sprintf("source %s: %d malformed NDJSON line(s) skipped", t.Source.Name, parsed.Skipped))
	}
	if !ok {
		oldID = 0
	}
	if _, err := ix.write(t, virt, oldID, int64(len(out)), sig, progress, parsed.Parsed, false, nil, st); err != nil {
		st.Errors = append(st.Errors, err.Error())
	}
}

// write replaces everything derived from one file in a single transaction, so readers never
// see a file half-indexed and a crash leaves the previous version intact. When appendOnly is
// true the file only grew: existing sessions are merged and the new events appended in place.
// present holds the paths on disk, for reconciling moved and copied transcripts; nil skips
// that. It returns the other paths whose rows were dropped because this file replaced them.
func (ix *Indexer) write(t Target, path string, oldID, size, mtime int64, progress adapter.Progress, parsed []model.Parsed, appendOnly bool, present map[string]bool, st *Stats) ([]string, error) {
	tx, err := ix.Store.DB.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	var dropped []string
	var delta Stats
	if appendOnly && oldID != 0 {
		if err := ix.appendTx(tx, t, path, oldID, size, mtime, progress, parsed, &delta); err != nil {
			return nil, err
		}
	} else {
		var copies []int64
		if oldID != 0 {
			if copies, err = duplicatesOf(tx, oldID); err != nil {
				return nil, err
			}
			if err := store.DeleteFileTx(tx, oldID); err != nil {
				return nil, err
			}
		}
		var rec reconciliation
		if present != nil {
			if rec, err = ix.reconcile(tx, t, path, mtime, oldID == 0, parsed, present); err != nil {
				return nil, err
			}
		}
		// Drop superseded sessions first, so this file can take over their ids.
		var hidden []int64
		for _, c := range rec.supersedes {
			theirs, err := duplicatesOf(tx, c.id)
			if err != nil {
				return nil, err
			}
			copies = append(copies, theirs...)
			if present[c.path] {
				hidden = append(hidden, c.id)
				if _, err := tx.Exec(`DELETE FROM events WHERE session_id IN (SELECT id FROM sessions WHERE file_id=?)`, c.id); err != nil {
					return nil, err
				}
				if _, err := tx.Exec(`DELETE FROM sessions WHERE file_id=?`, c.id); err != nil {
					return nil, err
				}
				delta.Duplicates++
			} else {
				if err := store.DeleteFileTx(tx, c.id); err != nil {
					return nil, err
				}
				dropped = append(dropped, c.path)
				delta.Moved++
			}
		}
		if rec.duplicateOf != 0 {
			fileID, err := insertFile(tx, t, path, size, mtime, progress)
			if err != nil {
				return nil, err
			}
			if err := markDuplicate(tx, fileID, rec.duplicateOf); err != nil {
				return nil, err
			}
			copies, delta.Duplicates = nil, delta.Duplicates+1
		} else {
			fileID, err := ix.replaceTx(tx, t, path, size, mtime, progress, parsed, &delta)
			if err != nil {
				return nil, err
			}
			for _, id := range hidden {
				if err := markDuplicate(tx, id, fileID); err != nil {
					return nil, err
				}
			}
			for _, id := range copies {
				// A superseded copy may itself have been dropped above.
				if _, err := tx.Exec(`INSERT OR REPLACE INTO duplicates(file_id, of_file_id) SELECT id, ? FROM files WHERE id=? AND id<>?`, fileID, id, fileID); err != nil {
					return nil, err
				}
				// The rewritten file may no longer cover its copies. --force reads them all anyway.
				if !ix.Force {
					if _, err := tx.Exec(`UPDATE files SET size=-1 WHERE id=? AND id<>?`, id, fileID); err != nil {
						return nil, err
					}
				}
			}
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	delta.Changed++
	st.add(delta)
	return dropped, nil
}

func insertFile(tx *sql.Tx, t Target, path string, size, mtime int64, progress adapter.Progress) (int64, error) {
	res, err := tx.Exec(`INSERT INTO files(host, source, path, size, mtime, offset, next_seq, indexed_at) VALUES(?,?,?,?,?,?,?,?)`,
		t.Host, t.Source.Name, path, size, mtime, progress.Off, progress.Seq, store.Now().UTC().Format(time.RFC3339))
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

// replaceTx writes a file from scratch: every session and event derived from it is new.
func (ix *Indexer) replaceTx(tx *sql.Tx, t Target, path string, size, mtime int64, progress adapter.Progress, parsed []model.Parsed, st *Stats) (int64, error) {
	fileID, err := insertFile(tx, t, path, size, mtime, progress)
	if err != nil {
		return 0, err
	}
	// Plain INSERTs: ids built below are unique per file, and a conflict should fail the file
	// loudly instead of silently replacing a row (for sessions, REPLACE also cascades to its
	// events and deletes another file's data).
	sessStmt, err := tx.Prepare(`INSERT INTO sessions(id, host, source, native_id, file_id, file, kind, parent_id, cwd, project, branch, title, first_prompt, last_prompt, started_at, ended_at, models, n_events)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`)
	if err != nil {
		return 0, err
	}
	evStmt, err := tx.Prepare(`INSERT INTO events(session_id, seq, entry_id, parent_id, ts, kind, role, tool, text, off, len) VALUES(?,?,?,?,?,?,?,?,?,?,?)`)
	if err != nil {
		return 0, err
	}
	for _, p := range parsed {
		s := p.Session
		if s.NativeID == "" || (len(p.Events) == 0 && s.FirstPrompt == "") {
			continue
		}
		sid := store.SessionID(t.Host, t.Source.Name, s.NativeID)
		parent := ""
		if s.ParentNative != "" {
			parent = store.SessionID(t.Host, t.Source.Name, s.ParentNative)
		}
		// Claude subagent transcripts reuse the parent's sessionId; keep them distinct.
		if t.Source.Adapter == "claude-code" && s.Kind == "subagent" && !strings.Contains(s.NativeID, "agent-") {
			sid = store.SessionID(t.Host, t.Source.Name, s.NativeID+"/"+filepath.Base(path))
		}
		if sid, err = sessionIDFor(tx, sid, path); err != nil {
			return 0, err
		}
		_, err := sessStmt.Exec(sid, t.Host, t.Source.Name, s.NativeID, fileID, path, s.Kind, nullable(parent),
			s.Cwd, ProjectOf(s.Cwd), s.Branch, ix.Redact.Apply(s.Title), ix.Redact.Apply(s.FirstPrompt),
			ix.Redact.Apply(lastUserPrompt(p.Events)),
			s.StartedAt, s.EndedAt, strings.Join(s.Models, ","), len(p.Events))
		if err != nil {
			return 0, err
		}
		for _, e := range p.Events {
			if _, err := evStmt.Exec(sid, e.Seq, nullable(e.EntryID), nullable(e.ParentID), e.TS, e.Kind, nullable(e.Role), nullable(e.Tool), ix.Redact.Apply(e.Text), e.Off, e.Len); err != nil {
				return 0, err
			}
		}
		st.Sessions++
		st.Events += len(p.Events)
	}
	return fileID, nil
}

// appendTx extends the index for a file that only grew. Adapters parsing a tail never see the
// session header, so their sparse metadata is merged into the existing rows rather than
// replacing them, and only the newly appended events are inserted.
func (ix *Indexer) appendTx(tx *sql.Tx, t Target, path string, fileID, size, mtime int64, progress adapter.Progress, parsed []model.Parsed, st *Stats) error {
	if _, err := tx.Exec(`UPDATE files SET size=?, mtime=?, offset=?, next_seq=?, indexed_at=? WHERE id=?`,
		size, mtime, progress.Off, progress.Seq, store.Now().UTC().Format(time.RFC3339), fileID); err != nil {
		return err
	}

	type sessRow struct {
		id, nativeID, cwd, project, branch, title, firstPrompt, lastPrompt, startedAt, endedAt, models, kind, parentID string
		nEvents                                                                                                        int
	}
	rows, err := tx.Query(`SELECT id, native_id, coalesce(cwd,''), coalesce(project,''), coalesce(branch,''), coalesce(title,''),
		coalesce(first_prompt,''), coalesce(last_prompt,''), coalesce(started_at,''), coalesce(ended_at,''), coalesce(models,''), n_events, kind, coalesce(parent_id,'')
		FROM sessions WHERE file_id=? ORDER BY rowid`, fileID)
	if err != nil {
		return err
	}
	var existing []*sessRow
	byNative := map[string]*sessRow{}
	for rows.Next() {
		r := &sessRow{}
		if err := rows.Scan(&r.id, &r.nativeID, &r.cwd, &r.project, &r.branch, &r.title, &r.firstPrompt, &r.lastPrompt, &r.startedAt, &r.endedAt, &r.models, &r.nEvents, &r.kind, &r.parentID); err != nil {
			rows.Close()
			return err
		}
		existing = append(existing, r)
		byNative[r.nativeID] = r
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()

	for _, p := range parsed {
		s := p.Session
		if s.NativeID == "" || (len(p.Events) == 0 && !hasSessionMeta(s)) {
			continue
		}
		row := byNative[s.NativeID]
		if row == nil && len(existing) == 1 && pathDerivedNativeID(t.Source.Adapter) {
			// A tail parse loses the header that carried the real native id (Pi, Codex), so a
			// single-session file is unambiguous. Generic JSONL always reports real ids.
			row = existing[0]
		}
		if row == nil {
			// A new session appearing later in a multi-session file.
			if err := ix.insertSession(tx, t, path, fileID, s, p.Events, st); err != nil {
				return err
			}
			continue
		}
		cwd := pick(s.Cwd, row.cwd)
		project := row.project
		if s.Cwd != "" {
			project = ProjectOf(s.Cwd)
		}
		parent := row.parentID
		if s.ParentNative != "" {
			parent = store.SessionID(t.Host, t.Source.Name, s.ParentNative)
		}
		firstPrompt := row.firstPrompt
		if firstPrompt == "" {
			firstPrompt = ix.Redact.Apply(s.FirstPrompt)
		}
		lastPrompt := row.lastPrompt
		if lp := lastUserPrompt(p.Events); lp != "" {
			lastPrompt = ix.Redact.Apply(lp)
		}
		if _, err := tx.Exec(`UPDATE sessions SET kind=?, parent_id=?, cwd=?, project=?, branch=?, title=?, first_prompt=?, last_prompt=?,
			started_at=?, ended_at=?, models=?, n_events=? WHERE id=?`,
			pick(s.Kind, row.kind), nullable(parent), cwd, project, pick(s.Branch, row.branch),
			pick(ix.Redact.Apply(s.Title), row.title), firstPrompt, lastPrompt,
			minNonEmpty(row.startedAt, s.StartedAt), maxNonEmpty(row.endedAt, s.EndedAt),
			mergeModels(row.models, s.Models), row.nEvents+len(p.Events), row.id); err != nil {
			return err
		}
		for _, e := range p.Events {
			if _, err := tx.Exec(`INSERT INTO events(session_id, seq, entry_id, parent_id, ts, kind, role, tool, text, off, len) VALUES(?,?,?,?,?,?,?,?,?,?,?)`,
				row.id, e.Seq, nullable(e.EntryID), nullable(e.ParentID), e.TS, e.Kind, nullable(e.Role), nullable(e.Tool), ix.Redact.Apply(e.Text), e.Off, e.Len); err != nil {
				return err
			}
		}
		st.Sessions++
		st.Events += len(p.Events)
	}
	return nil
}

// insertSession adds one session and its events for a file that has no row for it yet.
func (ix *Indexer) insertSession(tx *sql.Tx, t Target, path string, fileID int64, s model.Session, events []model.Event, st *Stats) error {
	sid := store.SessionID(t.Host, t.Source.Name, s.NativeID)
	parent := ""
	if s.ParentNative != "" {
		parent = store.SessionID(t.Host, t.Source.Name, s.ParentNative)
	}
	if t.Source.Adapter == "claude-code" && s.Kind == "subagent" && !strings.Contains(s.NativeID, "agent-") {
		sid = store.SessionID(t.Host, t.Source.Name, s.NativeID+"/"+filepath.Base(path))
	}
	var err error
	if sid, err = sessionIDFor(tx, sid, path); err != nil {
		return err
	}
	if _, err := tx.Exec(`INSERT INTO sessions(id, host, source, native_id, file_id, file, kind, parent_id, cwd, project, branch, title, first_prompt, last_prompt, started_at, ended_at, models, n_events)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		sid, t.Host, t.Source.Name, s.NativeID, fileID, path, s.Kind, nullable(parent),
		s.Cwd, ProjectOf(s.Cwd), s.Branch, ix.Redact.Apply(s.Title), ix.Redact.Apply(s.FirstPrompt),
		ix.Redact.Apply(lastUserPrompt(events)),
		s.StartedAt, s.EndedAt, strings.Join(s.Models, ","), len(events)); err != nil {
		return err
	}
	for _, e := range events {
		if _, err := tx.Exec(`INSERT INTO events(session_id, seq, entry_id, parent_id, ts, kind, role, tool, text, off, len) VALUES(?,?,?,?,?,?,?,?,?,?,?)`,
			sid, e.Seq, nullable(e.EntryID), nullable(e.ParentID), e.TS, e.Kind, nullable(e.Role), nullable(e.Tool), ix.Redact.Apply(e.Text), e.Off, e.Len); err != nil {
			return err
		}
	}
	st.Sessions++
	st.Events += len(events)
	return nil
}

func hasSessionMeta(s model.Session) bool {
	return s.Cwd != "" || s.Branch != "" || s.Title != "" || s.FirstPrompt != "" || s.StartedAt != "" || s.EndedAt != "" || len(s.Models) > 0 || s.ParentNative != ""
}

func pathDerivedNativeID(adapterName string) bool {
	switch adapterName {
	case "pi", "claude-code", "claude", "codex":
		return true
	}
	return false
}

func pick(new, old string) string {
	if new != "" {
		return new
	}
	return old
}

func minNonEmpty(a, b string) string {
	if a == "" || (b != "" && b < a) {
		return b
	}
	return a
}

func maxNonEmpty(a, b string) string {
	if b > a {
		return b
	}
	return a
}

// lastPromptCap bounds the stored last prompt the same way adapters bound first_prompt:
// a session row stays small, and listing output truncates it further.
const lastPromptCap = 300

// lastUserPrompt returns the most recent real user message in events. Tool results
// can carry role "user" in some adapters, so only message events count.
func lastUserPrompt(events []model.Event) string {
	for i := len(events) - 1; i >= 0; i-- {
		e := events[i]
		if e.Kind != "message" || e.Role != "user" {
			continue
		}
		if t := strings.TrimSpace(e.Text); t != "" {
			return adapter.Trunc(t, lastPromptCap)
		}
	}
	return ""
}

func mergeModels(old string, add []string) string {
	var out []string
	seen := map[string]bool{}
	for _, m := range strings.Split(old, ",") {
		if m != "" && !seen[m] {
			seen[m] = true
			out = append(out, m)
		}
	}
	for _, m := range add {
		if m != "" && !seen[m] {
			seen[m] = true
			out = append(out, m)
		}
	}
	return strings.Join(out, ",")
}

func maxSeq(parsed []model.Parsed) int {
	max := -1
	for _, p := range parsed {
		for _, e := range p.Events {
			if e.Seq > max {
				max = e.Seq
			}
		}
	}
	return max
}

// sessionIDFor returns base if no session owns it yet, otherwise a file-qualified variant.
// One native id can appear in several files (rotated logs, resumed rollouts, a generic-jsonl
// session field split across files), but events are keyed by (session_id, seq) where seq is a
// line number within one file. Files therefore must not share a session id, or they replace
// each other's events: the first file indexed keeps the plain id and the rest get an id built
// from their name, which stays the same as long as the plain id is taken.
func sessionIDFor(tx *sql.Tx, base, path string) (string, error) {
	file := filepath.Base(path)
	for n := 0; ; n++ {
		id := base
		switch {
		case n == 1:
			id = base + "/" + file
		case n > 1:
			id = fmt.Sprintf("%s/%s-%d", base, file, n-1)
		}
		var one int
		err := tx.QueryRow(`SELECT 1 FROM sessions WHERE id = ?`, id).Scan(&one)
		if err == sql.ErrNoRows {
			return id, nil
		}
		if err != nil {
			return "", err
		}
	}
}

// Matches reports whether the file at p should be indexed. Include and exclude patterns are
// matched against the path relative to root: a pattern without a slash matches the basename
// at any depth, a pattern with a slash is anchored at the root, and ** spans directories.
// Exclude wins over include.
func Matches(s config.Source, root, p string) bool {
	rel, err := filepath.Rel(root, p)
	if err != nil {
		rel = p
	}
	for _, x := range s.Exclude {
		if globMatch(x, rel) {
			return false
		}
	}
	for _, g := range s.Include {
		if globMatch(g, rel) {
			return true
		}
	}
	return false
}

// globMatch matches a slash-separated glob against rel. A pattern without a slash matches
// the basename, so *.jsonl applies at any depth. Otherwise each segment is matched with
// filepath.Match, and a ** segment matches zero or more whole segments.
func globMatch(pattern, rel string) bool {
	pattern = filepath.ToSlash(pattern)
	rel = filepath.ToSlash(rel)
	if !strings.Contains(pattern, "/") {
		ok, _ := filepath.Match(pattern, path.Base(rel))
		return ok
	}
	return matchSegments(strings.Split(pattern, "/"), strings.Split(rel, "/"))
}

func matchSegments(pattern, name []string) bool {
	if len(pattern) == 0 {
		return len(name) == 0
	}
	if pattern[0] == "**" {
		for i := 0; i <= len(name); i++ {
			if matchSegments(pattern[1:], name[i:]) {
				return true
			}
		}
		return false
	}
	if len(name) == 0 {
		return false
	}
	ok, _ := filepath.Match(pattern[0], name[0])
	return ok && matchSegments(pattern[1:], name[1:])
}

func nullable(s string) any {
	if s == "" {
		return nil
	}
	return s
}

// ProjectOf maps a working directory to a project root, folding linked worktrees under
// <repo>/.worktrees/<name> back into <repo> so all worktrees share one project.
func ProjectOf(cwd string) string {
	if cwd == "" {
		return ""
	}
	cwd = filepath.Clean(cwd)
	for _, marker := range []string{"/.worktrees/", "/.claude/worktrees/"} {
		if i := strings.Index(cwd, marker); i > 0 {
			return cwd[:i]
		}
	}
	return cwd
}

// Redactor masks likely secrets before text reaches the index.
type Redactor struct{ res []*regexp.Regexp }

var builtinRedactions = []string{
	`(?i)\b(sk|pk|rk)-[a-z0-9_-]{20,}`,
	`\bgh[pousr]_[A-Za-z0-9]{30,}`,
	`\bgithub_pat_[A-Za-z0-9_]{40,}`,
	`\bglpat-[A-Za-z0-9_-]{20,}`,
	`\bxox[abpors]-[A-Za-z0-9-]{10,}`,
	`\bAKIA[0-9A-Z]{16}\b`,
	`\bAIza[0-9A-Za-z_-]{35}\b`,
	`(?i)\bbearer\s+[a-z0-9._~+/=-]{20,}`,
	`-----BEGIN [A-Z ]*PRIVATE KEY-----[\s\S]*?-----END [A-Z ]*PRIVATE KEY-----`,
	`(?i)\b(api[_-]?key|secret|token|password|passwd)\b(["']?\s*[:=]\s*["']?)[^\s"']{8,}`,
}

// NewRedactor compiles the built-in patterns plus extras.
func NewRedactor(extra []string) *Redactor {
	r := &Redactor{}
	for _, p := range append(append([]string{}, builtinRedactions...), extra...) {
		r.res = append(r.res, regexp.MustCompile(p))
	}
	return r
}

// Apply masks matches.
func (r *Redactor) Apply(s string) string {
	if r == nil || s == "" {
		return s
	}
	for i, re := range r.res {
		if i == len(builtinRedactions)-1 {
			s = re.ReplaceAllString(s, "${1}${2}[redacted]")
			continue
		}
		s = re.ReplaceAllString(s, "[redacted]")
	}
	return s
}
