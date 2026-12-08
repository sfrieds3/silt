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
)

// Stats summarizes one index run.
type Stats struct {
	Files, Changed, Removed, Sessions, Events int
	Errors                                    []string
}

func (st *Stats) add(o Stats) {
	st.Files += o.Files
	st.Changed += o.Changed
	st.Removed += o.Removed
	st.Sessions += o.Sessions
	st.Events += o.Events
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
		if d.IsDir() || !matches(t.Source, t.Root, p) {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			st.Errors = append(st.Errors, fmt.Sprintf("%s: %v", p, err))
			return nil
		}
		seen[p] = true
		st.Files++
		ix.progress(t, *st, false)
		id, size, mtime, ok := ix.Store.FileState(t.Host, t.Source.Name, p)
		if ok && !ix.Force && size == info.Size() && mtime == info.ModTime().UnixNano() {
			return nil
		}
		f, err := os.Open(p)
		if err != nil {
			st.Errors = append(st.Errors, err.Error())
			return nil
		}
		parsed, perr := ad.Parse(p, f)
		f.Close()
		if perr != nil {
			st.Errors = append(st.Errors, fmt.Sprintf("%s: %v", p, perr))
			return nil
		}
		if parsed.Skipped > 0 {
			st.Errors = append(st.Errors, fmt.Sprintf("%s: %d malformed JSONL line(s) skipped", p, parsed.Skipped))
		}
		if !ok {
			id = 0
		}
		if err := ix.write(t, p, id, info.Size(), info.ModTime().UnixNano(), parsed.Parsed, st); err != nil {
			st.Errors = append(st.Errors, fmt.Sprintf("%s: %v", p, err))
		}
		ix.progress(t, *st, false)
		return nil
	})
	if walkErr != nil && walkErr != filepath.SkipAll && ctx.Err() == nil {
		st.Errors = append(st.Errors, walkErr.Error())
	}
	if ctx.Err() != nil {
		return
	}
	for p, id := range known {
		if !seen[p] {
			if err := ix.Store.DeleteFile(id); err == nil {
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
	id, size, mtime, ok := ix.Store.FileState(t.Host, t.Source.Name, virt)
	if ok && !ix.Force && size == int64(len(out)) && mtime == sig {
		return
	}
	g, _ := adapter.NewGeneric(t.Source.Fields)
	parsed, err := g.Parse(virt, bytes.NewReader(out))
	if err != nil {
		st.Errors = append(st.Errors, err.Error())
		return
	}
	if parsed.Skipped > 0 {
		st.Errors = append(st.Errors, fmt.Sprintf("source %s: %d malformed NDJSON line(s) skipped", t.Source.Name, parsed.Skipped))
	}
	if !ok {
		id = 0
	}
	if err := ix.write(t, virt, id, int64(len(out)), sig, parsed.Parsed, st); err != nil {
		st.Errors = append(st.Errors, err.Error())
	}
}

// write replaces everything derived from one file in a single transaction, so readers never
// see a file half-indexed and a crash leaves the previous version intact.
func (ix *Indexer) write(t Target, path string, oldID, size, mtime int64, parsed []model.Parsed, st *Stats) error {
	tx, err := ix.Store.DB.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if oldID != 0 {
		if err := store.DeleteFileTx(tx, oldID); err != nil {
			return err
		}
	}
	res, err := tx.Exec(`INSERT INTO files(host, source, path, size, mtime, indexed_at) VALUES(?,?,?,?,?,?)`,
		t.Host, t.Source.Name, path, size, mtime, store.Now().UTC().Format(time.RFC3339))
	if err != nil {
		return err
	}
	fileID, _ := res.LastInsertId()
	// Plain INSERTs: ids built below are unique per file, and a conflict should fail the file
	// loudly instead of silently replacing a row (for sessions, REPLACE also cascades to its
	// events and deletes another file's data).
	sessStmt, err := tx.Prepare(`INSERT INTO sessions(id, host, source, native_id, file_id, file, kind, parent_id, cwd, project, branch, title, first_prompt, started_at, ended_at, models, n_events)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`)
	if err != nil {
		return err
	}
	evStmt, err := tx.Prepare(`INSERT INTO events(session_id, seq, entry_id, parent_id, ts, kind, role, tool, text, off, len) VALUES(?,?,?,?,?,?,?,?,?,?,?)`)
	if err != nil {
		return err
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
			return err
		}
		_, err := sessStmt.Exec(sid, t.Host, t.Source.Name, s.NativeID, fileID, path, s.Kind, nullable(parent),
			s.Cwd, ProjectOf(s.Cwd), s.Branch, ix.Redact.Apply(s.Title), ix.Redact.Apply(s.FirstPrompt),
			s.StartedAt, s.EndedAt, strings.Join(s.Models, ","), len(p.Events))
		if err != nil {
			return err
		}
		for _, e := range p.Events {
			if _, err := evStmt.Exec(sid, e.Seq, nullable(e.EntryID), nullable(e.ParentID), e.TS, e.Kind, nullable(e.Role), nullable(e.Tool), ix.Redact.Apply(e.Text), e.Off, e.Len); err != nil {
				return err
			}
		}
		st.Sessions++
		st.Events += len(p.Events)
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	st.Changed++
	return nil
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

// matches reports whether the file at p should be indexed. Include and exclude patterns are
// matched against the path relative to root: a pattern without a slash matches the basename
// at any depth, a pattern with a slash is anchored at the root, and ** spans directories.
// Exclude wins over include.
func matches(s config.Source, root, p string) bool {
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

// ReadRaw returns the verbatim transcript line for an event.
func ReadRaw(path string, off int64, n int) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	buf := make([]byte, n)
	if _, err := f.ReadAt(buf, off); err != nil && err != io.EOF {
		return "", err
	}
	return string(buf), nil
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
