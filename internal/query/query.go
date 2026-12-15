// Package query implements the retrieval operations shared by the CLI and MCP server:
// sessions, search, grep, read, and read-only SQL.
package query

import (
	"context"
	"database/sql"
	"fmt"
	"math"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/sfrieds3/silt/internal/ingest"
	"github.com/sfrieds3/silt/internal/store"
	"github.com/sfrieds3/silt/internal/transcript"
)

// Q runs queries against an index.
type Q struct{ DB *sql.DB }

// Filter narrows sessions and search results.
type Filter struct {
	Project string `json:"project,omitempty" jsonschema:"project directory (worktrees fold into their repo); 'all' or empty for every project"`
	Host    string `json:"host,omitempty" jsonschema:"machine label, e.g. a remote name"`
	Source  string `json:"source,omitempty" jsonschema:"source name, e.g. pi, claude, codex"`
	Kind    string `json:"kind,omitempty" jsonschema:"session kind: main, subagent, side"`
	Tool    string `json:"tool,omitempty" jsonschema:"event tool, e.g. bash or edit (when listing sessions, only sessions that used it)"`
	Model   string `json:"model,omitempty" jsonschema:"model id from the session's model list"`
	Branch  string `json:"branch,omitempty" jsonschema:"git branch the session ran on"`
	Cwd     string `json:"cwd,omitempty" jsonschema:"working directory the session started in, e.g. one worktree"`
	Since   string `json:"since,omitempty" jsonschema:"only after this time: RFC3339 date or relative like 7d, 12h, 2w"`
	Until   string `json:"until,omitempty" jsonschema:"only before this time (same formats as since)"`
	Session string `json:"session,omitempty" jsonschema:"restrict to one session id (or unique prefix of its native id)"`
	Exclude string `json:"exclude_session,omitempty" jsonschema:"omit this session id, e.g. the caller's own live session"`
}

// SessionRow is one listed session.
type SessionRow struct {
	ID          string   `json:"id"`
	Host        string   `json:"host"`
	Source      string   `json:"source"`
	Kind        string   `json:"kind"`
	Project     string   `json:"project,omitempty"`
	Branch      string   `json:"branch,omitempty"`
	Title       string   `json:"title,omitempty"`
	FirstPrompt string   `json:"first_prompt,omitempty"`
	LastPrompt  string   `json:"last_prompt,omitempty"`
	Models      []string `json:"models,omitempty"`
	StartedAt   string   `json:"started_at,omitempty"`
	EndedAt     string   `json:"ended_at,omitempty"`
	Events      int      `json:"events"`
	File        string   `json:"file"`
}

// Sessions lists sessions newest first.
func (q Q) Sessions(ctx context.Context, f Filter, limit int) ([]SessionRow, error) {
	where, args, err := f.sessionWhere("s")
	if err != nil {
		return nil, err
	}
	rows, err := q.DB.QueryContext(ctx, `SELECT s.id, s.host, s.source, s.kind, coalesce(s.project,''), coalesce(s.branch,''), coalesce(s.title,''), coalesce(s.first_prompt,''),
		coalesce(s.last_prompt,''), coalesce(s.models,''), coalesce(s.started_at,''), coalesce(s.ended_at,''), s.n_events, s.file FROM sessions s`+where+` ORDER BY s.ended_at DESC LIMIT ?`, append(args, clamp(limit, 20, 500))...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []SessionRow
	for rows.Next() {
		var r SessionRow
		var models string
		if err := rows.Scan(&r.ID, &r.Host, &r.Source, &r.Kind, &r.Project, &r.Branch, &r.Title, &r.FirstPrompt, &r.LastPrompt, &models, &r.StartedAt, &r.EndedAt, &r.Events, &r.File); err != nil {
			return nil, err
		}
		r.FirstPrompt = short(r.FirstPrompt, 200)
		r.LastPrompt = short(r.LastPrompt, 200)
		r.Models = splitModels(models)
		out = append(out, r)
	}
	return out, rows.Err()
}

// splitModels turns the sessions table's comma-separated model list into a slice.
func splitModels(s string) []string {
	var out []string
	for _, m := range strings.Split(s, ",") {
		if m = strings.TrimSpace(m); m != "" {
			out = append(out, m)
		}
	}
	return out
}

// ProjectRow is one project's share of the index: how many sessions and events
// it holds, and when it was last active.
type ProjectRow struct {
	Project      string `json:"project"`
	Sessions     int    `json:"sessions"`
	Events       int    `json:"events"`
	LastActivity string `json:"last_activity,omitempty"`
}

// Projects summarizes sessions by project, most recently active first.
func (q Q) Projects(ctx context.Context, f Filter, limit int) ([]ProjectRow, error) {
	where, args, err := f.where("s")
	if err != nil {
		return nil, err
	}
	where += andOrWhere(where) + "coalesce(s.project,'') != ''"
	rows, err := q.DB.QueryContext(ctx, `SELECT coalesce(s.project,''), count(*), coalesce(sum(s.n_events),0), coalesce(max(s.ended_at),'')
		FROM sessions s`+where+` GROUP BY coalesce(s.project,'') ORDER BY coalesce(max(s.ended_at),'') DESC, 1 LIMIT ?`, append(args, clamp(limit, 50, 1000))...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ProjectRow
	for rows.Next() {
		var r ProjectRow
		if err := rows.Scan(&r.Project, &r.Sessions, &r.Events, &r.LastActivity); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// BranchRow is one project branch's share of the index.
type BranchRow struct {
	Project      string `json:"project"`
	Branch       string `json:"branch"`
	Sessions     int    `json:"sessions"`
	Events       int    `json:"events"`
	LastActivity string `json:"last_activity,omitempty"`
}

// Branches summarizes sessions by project and branch, most recently active first.
// Sessions without a branch are omitted; Projects covers every session.
func (q Q) Branches(ctx context.Context, f Filter, limit int) ([]BranchRow, error) {
	where, args, err := f.where("s")
	if err != nil {
		return nil, err
	}
	where += andOrWhere(where) + "coalesce(s.branch,'') != ''"
	rows, err := q.DB.QueryContext(ctx, `SELECT coalesce(s.project,''), coalesce(s.branch,''), count(*), coalesce(sum(s.n_events),0), coalesce(max(s.ended_at),'')
		FROM sessions s`+where+` GROUP BY coalesce(s.project,''), coalesce(s.branch,'') ORDER BY coalesce(max(s.ended_at),'') DESC, 1, 2 LIMIT ?`, append(args, clamp(limit, 50, 1000))...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []BranchRow
	for rows.Next() {
		var r BranchRow
		if err := rows.Scan(&r.Project, &r.Branch, &r.Sessions, &r.Events, &r.LastActivity); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// TreeNode is one session in a tree of a parent run and its subagent/side children.
type TreeNode struct {
	ID          string      `json:"id"`
	Host        string      `json:"host,omitempty"`
	Source      string      `json:"source,omitempty"`
	Kind        string      `json:"kind,omitempty"`
	Project     string      `json:"project,omitempty"`
	Branch      string      `json:"branch,omitempty"`
	Title       string      `json:"title,omitempty"`
	FirstPrompt string      `json:"first_prompt,omitempty"`
	StartedAt   string      `json:"started_at,omitempty"`
	EndedAt     string      `json:"ended_at,omitempty"`
	Events      int         `json:"events"`
	Current     bool        `json:"current,omitempty"`
	Missing     bool        `json:"missing,omitempty"`
	Children    []*TreeNode `json:"children,omitempty"`
}

const nodeColumns = `id, host, source, kind, coalesce(project,''), coalesce(branch,''), coalesce(title,''),
	coalesce(first_prompt,''), coalesce(started_at,''), coalesce(ended_at,''), n_events`

type rowScanner interface{ Scan(dest ...any) error }

func scanNode(row rowScanner) (*TreeNode, error) {
	var n TreeNode
	err := row.Scan(&n.ID, &n.Host, &n.Source, &n.Kind, &n.Project, &n.Branch, &n.Title,
		&n.FirstPrompt, &n.StartedAt, &n.EndedAt, &n.Events)
	if err != nil {
		return nil, err
	}
	n.FirstPrompt = short(n.FirstPrompt, 200)
	return &n, nil
}

func (q Q) sessionNode(ctx context.Context, id string) (*TreeNode, bool, error) {
	n, err := scanNode(q.DB.QueryRowContext(ctx, `SELECT `+nodeColumns+` FROM sessions WHERE id=?`, id))
	if err == sql.ErrNoRows {
		return nil, false, nil
	}
	return n, err == nil, err
}

func (q Q) childNodes(ctx context.Context, parent string) ([]*TreeNode, error) {
	rows, err := q.DB.QueryContext(ctx, `SELECT `+nodeColumns+` FROM sessions WHERE parent_id=? ORDER BY coalesce(started_at,''), id`, parent)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*TreeNode
	for rows.Next() {
		n, err := scanNode(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, n)
	}
	return out, rows.Err()
}

// Tree returns the topmost parent of a session together with every descendant subagent
// and side session, so a large run can be seen before reading any of it. The requested
// session is marked Current. A referenced parent that is not indexed appears as Missing.
func (q Q) Tree(ctx context.Context, session string) (*TreeNode, error) {
	id, err := q.resolve(ctx, session)
	if err != nil {
		return nil, err
	}
	// Climb to the root, stopping on a missing parent or a cycle.
	seen := map[string]bool{id: true}
	top, missing := id, ""
	for {
		var parent sql.NullString
		if err := q.DB.QueryRowContext(ctx, `SELECT parent_id FROM sessions WHERE id=?`, top).Scan(&parent); err != nil && err != sql.ErrNoRows {
			return nil, err
		}
		if !parent.Valid || parent.String == "" || seen[parent.String] {
			break
		}
		seen[parent.String] = true
		if _, ok, err := q.sessionNode(ctx, parent.String); err != nil {
			return nil, err
		} else if !ok {
			missing = parent.String
			break
		}
		top = parent.String
	}
	root, ok, err := q.sessionNode(ctx, top)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, fmt.Errorf("no session matches %q", session)
	}
	if missing != "" {
		root = &TreeNode{ID: missing, Missing: true, Children: []*TreeNode{root}}
	}
	// Build the subtree, guarding against parent/child cycles.
	path := map[string]bool{}
	var build func(*TreeNode) error
	build = func(n *TreeNode) error {
		n.Current = n.ID == id
		if n.Missing {
			for _, c := range n.Children {
				if err := build(c); err != nil {
					return err
				}
			}
			return nil
		}
		path[n.ID] = true
		defer delete(path, n.ID)
		children, err := q.childNodes(ctx, n.ID)
		if err != nil {
			return err
		}
		for _, c := range children {
			if path[c.ID] {
				continue
			}
			if err := build(c); err != nil {
				return err
			}
			n.Children = append(n.Children, c)
		}
		return nil
	}
	if err := build(root); err != nil {
		return nil, err
	}
	return root, nil
}

// Hit is one search result.
type Hit struct {
	Session string `json:"session"`
	Seq     int    `json:"seq"`
	TS      string `json:"ts,omitempty"`
	Kind    string `json:"kind"`
	Role    string `json:"role,omitempty"`
	Tool    string `json:"tool,omitempty"`
	Snippet string `json:"snippet"`
	Title   string `json:"title,omitempty"`
	Project string `json:"project,omitempty"`
	// Score is the final relevance score for Search; Grep leaves it zero.
	Score float64 `json:"score,omitempty"`
	// Duplicates is how many near-duplicate hits Search collapsed into this one:
	// same session with an adjacent seq or an identical snippet.
	Duplicates int `json:"duplicates,omitempty"`
	// Breakdown explains Score for Search hits; Grep leaves it nil.
	Breakdown *ScoreBreakdown `json:"breakdown,omitempty"`
	// Context inlines nearby events when Search or Grep is called with Context > 0.
	Context []ContextEvent `json:"context,omitempty"`
}

// ScoreBreakdown explains why a search hit ranks where it does: the raw bm25
// relevance plus each rerank signal's contribution, in the same units as Score.
// The final score is -BM25 + Role + Tool + Recency + Session, so a caller can
// check the arithmetic instead of trusting an opaque number.
type ScoreBreakdown struct {
	BM25    float64 `json:"bm25"`    // raw FTS5 bm25; more negative is more relevant
	Role    float64 `json:"role"`    // user/assistant favored, tool output penalized
	Tool    float64 `json:"tool"`    // edits and tool calls favored
	Recency float64 `json:"recency"` // newer events nudged up, decaying with age
	Session float64 `json:"session"` // repeat-session penalty, always <= 0
}

// ContextEvent is one event inlined around a hit, with Hit marking the matching event.
type ContextEvent struct {
	Seq  int    `json:"seq"`
	TS   string `json:"ts,omitempty"`
	Kind string `json:"kind"`
	Role string `json:"role,omitempty"`
	Tool string `json:"tool,omitempty"`
	Text string `json:"text"`
	Hit  bool   `json:"hit,omitempty"`
}

// SearchOpts tunes search.
type SearchOpts struct {
	Filter
	Role    string `json:"role,omitempty" jsonschema:"only events with this role: user, assistant, tool, system"`
	Limit   int    `json:"limit,omitempty" jsonschema:"max hits (default 10, max 200)"`
	Context int    `json:"context,omitempty" jsonschema:"inline this many events before/after each hit (default 0; max 10)"`
	Raw     bool   `json:"raw_fts,omitempty" jsonschema:"treat query as raw FTS5 syntax (AND/OR/NOT, NEAR, \"phrases\", prefix*); default quotes each word"`
}

// snippetTokens is the FTS5 snippet window, in tokens. It is deliberately wide:
// one hit should carry enough surrounding text to answer without a follow-up read.
const snippetTokens = 48

// Search runs FTS5 over event text, then reranks the bm25 candidates with role,
// tool, recency, and session-diversity signals.
func (q Q) Search(ctx context.Context, text string, o SearchOpts) ([]Hit, error) {
	hits, err := q.searchText(ctx, text, o)
	if err != nil {
		return nil, err
	}
	return hits, q.attachContext(ctx, hits, o.Context)
}

func (q Q) searchText(ctx context.Context, text string, o SearchOpts) ([]Hit, error) {
	if o.Raw {
		return q.search(ctx, text, o)
	}
	terms := ftsTerms(text)
	if len(terms) == 0 {
		return nil, fmt.Errorf("empty query")
	}
	// One OR pass is enough: bm25 already ranks rows matching more terms higher, so a
	// strict AND pass would only add a second scan on every miss.
	return q.search(ctx, strings.Join(terms, " OR "), o)
}

func (q Q) search(ctx context.Context, match string, o SearchOpts) ([]Hit, error) {
	where, args, err := o.Filter.where("s")
	if err != nil {
		return nil, err
	}
	if o.Role != "" {
		where += andOrWhere(where) + "e.role = ?"
		args = append(args, o.Role)
	}
	if o.Tool != "" {
		where += andOrWhere(where) + "e.tool = ?"
		args = append(args, o.Tool)
	}
	limit := clamp(o.Limit, defaultHitLimit, 200)
	// Reranking needs more than the requested page: a boosted hit may start just
	// outside the bm25 top N.
	candidates := clamp(limit*20, 200, 2000)
	sqlq := fmt.Sprintf(`SELECT e.session_id, e.seq, coalesce(e.ts, s.ended_at, s.started_at, ''), e.kind, coalesce(e.role,''), coalesce(e.tool,''),
		snippet(events_fts, 0, '«', '»', ' … ', %d), coalesce(s.title,''), coalesce(s.project,''), bm25(events_fts) AS score`, snippetTokens) + `
		FROM events_fts JOIN events e ON e.rowid = events_fts.rowid JOIN sessions s ON s.id = e.session_id
		WHERE events_fts MATCH ?` + strings.Replace(where, " WHERE ", " AND ", 1) + ` ORDER BY score LIMIT ?`
	args = append([]any{match}, args...)
	args = append(args, candidates)
	rows, err := q.DB.QueryContext(ctx, sqlq, args...)
	if err != nil {
		return nil, ftsError(err)
	}
	defer rows.Close()
	var out []Hit
	for rows.Next() {
		var h Hit
		if err := rows.Scan(&h.Session, &h.Seq, &h.TS, &h.Kind, &h.Role, &h.Tool, &h.Snippet, &h.Title, &h.Project, &h.Score); err != nil {
			return nil, err
		}
		h.Snippet = strings.Join(strings.Fields(h.Snippet), " ")
		// Name the tool that produced the event unless the text already does, so a
		// hit is self-describing without a follow-up read.
		if h.Tool != "" && !strings.Contains(h.Snippet, h.Tool) {
			h.Snippet = "[" + h.Tool + "] " + h.Snippet
		}
		out = append(out, h)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return rankHits(out, limit, store.Now().UTC()), nil
}

// Ranking weights are in bm25 score units, where a more negative bm25 is more
// relevant, so relevance is -bm25 and a positive boost improves the rank.
const (
	roleUserBoost        = 0.8
	roleAssistantBoost   = 0.2
	roleToolPenalty      = -0.3
	editToolBoost        = 0.6
	toolCallBoost        = 0.15
	recencyMaxBoost      = 0.5
	recencyHalfLife      = 45.0 // days
	sessionRepeatPenalty = 0.25
)

// rankHits turns bm25 candidates into the final page. Boosts favor prompts and
// edits over repeated tool output, nudge newer events up, and mildly penalize
// several hits from one session so a single chatty session cannot fill the page.
// Each hit keeps a Breakdown of the bm25 base and every signal's contribution.
func rankHits(hits []Hit, limit int, now time.Time) []Hit {
	for i := range hits {
		h := &hits[i]
		b := &ScoreBreakdown{
			BM25:    h.Score,
			Role:    roleBoost(h.Role),
			Tool:    toolBoost(h.Kind, h.Tool),
			Recency: recencyBoost(h.TS, now),
		}
		h.Score = -b.BM25 + b.Role + b.Tool + b.Recency
		h.Breakdown = b
	}
	sortHits(hits)
	counts := map[string]int{}
	for i := range hits {
		counts[hits[i].Session]++
		if n := counts[hits[i].Session]; n > 1 {
			penalty := sessionRepeatPenalty * float64(n-1)
			hits[i].Score -= penalty
			hits[i].Breakdown.Session -= penalty
		}
	}
	sortHits(hits)
	hits = dedupeHits(hits)
	if len(hits) > limit {
		hits = hits[:limit]
	}
	return hits
}

// dedupeHits collapses near-duplicate hits, in ranked order, into the strongest
// one and records how many it absorbed. Two hits are near-duplicates when they
// come from the same session and their seqs are adjacent (a transcript region
// usually answers one thing) or their snippets are identical (the same output
// repeated). Groups grow transitively, so seqs 5, 6, 7 become one hit. Hits from
// different sessions never collapse: their repeated text is separate evidence.
func dedupeHits(hits []Hit) []Hit {
	type group struct {
		minSeq, maxSeq int
		snippets       map[string]struct{}
		out            int // index in out of the hit that represents the group
	}
	var out []Hit
	bySession := map[string][]*group{}
	for _, h := range hits {
		var match *group
		for _, g := range bySession[h.Session] {
			_, same := g.snippets[h.Snippet]
			if (same && h.Snippet != "") || (h.Seq >= g.minSeq-1 && h.Seq <= g.maxSeq+1) {
				match = g
				break
			}
		}
		if match != nil {
			out[match.out].Duplicates++
			match.minSeq = min(match.minSeq, h.Seq)
			match.maxSeq = max(match.maxSeq, h.Seq)
			match.snippets[h.Snippet] = struct{}{}
			continue
		}
		g := &group{minSeq: h.Seq, maxSeq: h.Seq, snippets: map[string]struct{}{h.Snippet: {}}, out: len(out)}
		bySession[h.Session] = append(bySession[h.Session], g)
		out = append(out, h)
	}
	return out
}

// Why renders the breakdown as one compact line for text output.
func (b ScoreBreakdown) Why() string {
	return fmt.Sprintf("bm25 %+.3f · role %+.2f · tool %+.2f · recency %+.3f · session %+.2f",
		b.BM25, b.Role, b.Tool, b.Recency, b.Session)
}

func roleBoost(role string) float64 {
	switch role {
	case "user":
		return roleUserBoost
	case "assistant":
		return roleAssistantBoost
	case "tool":
		return roleToolPenalty
	default:
		return 0
	}
}

func toolBoost(kind, tool string) float64 {
	if kind != "tool_call" {
		return 0
	}
	switch tool {
	case "edit", "write", "multi_edit", "Edit", "Write", "MultiEdit":
		return editToolBoost
	}
	return toolCallBoost
}

func recencyBoost(ts string, now time.Time) float64 {
	t, err := time.Parse(time.RFC3339, ts)
	if err != nil {
		return 0
	}
	days := now.Sub(t).Hours() / 24
	if days < 0 {
		days = 0
	}
	return recencyMaxBoost * math.Exp(-days/recencyHalfLife)
}

func sortHits(hits []Hit) {
	sort.SliceStable(hits, func(i, j int) bool {
		a, b := hits[i], hits[j]
		if a.Score != b.Score {
			return a.Score > b.Score
		}
		if a.TS != b.TS {
			return a.TS > b.TS
		}
		if a.Session != b.Session {
			return a.Session < b.Session
		}
		return a.Seq < b.Seq
	})
}

// GrepOpts tunes regex search.
type GrepOpts struct {
	Filter
	Role    string `json:"role,omitempty" jsonschema:"only events with this role: user, assistant, tool, system"`
	Limit   int    `json:"limit,omitempty" jsonschema:"max hits (default 10, max 200)"`
	Context int    `json:"context,omitempty" jsonschema:"inline this many events before/after each hit (default 0; max 10)"`
}

// Grep runs a Go regular expression over event text, reusing Search's filters and
// hit shape. Results are newest first, and the scan stops after the hit limit or
// the same 20s timeout as SQL so a pathological pattern cannot hang the caller.
func (q Q) Grep(ctx context.Context, pattern string, o GrepOpts) ([]Hit, error) {
	if pattern == "" {
		return nil, fmt.Errorf("empty pattern")
	}
	re, err := regexp.Compile(pattern)
	if err != nil {
		return nil, fmt.Errorf("bad pattern: %w", err)
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	where, args, err := o.Filter.where("s")
	if err != nil {
		return nil, err
	}
	if o.Role != "" {
		where += andOrWhere(where) + "e.role = ?"
		args = append(args, o.Role)
	}
	if o.Tool != "" {
		where += andOrWhere(where) + "e.tool = ?"
		args = append(args, o.Tool)
	}
	limit := clamp(o.Limit, defaultHitLimit, 200)
	rows, err := q.DB.QueryContext(ctx, `SELECT e.session_id, e.seq, coalesce(e.ts,''), e.kind, coalesce(e.role,''), coalesce(e.tool,''),
		e.text, coalesce(s.title,''), coalesce(s.project,'')
		FROM events e JOIN sessions s ON s.id = e.session_id`+where+` ORDER BY coalesce(e.ts,'') DESC, e.seq DESC`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Hit
	for rows.Next() {
		var h Hit
		var text string
		if err := rows.Scan(&h.Session, &h.Seq, &h.TS, &h.Kind, &h.Role, &h.Tool, &text, &h.Title, &h.Project); err != nil {
			return nil, err
		}
		snip := grepSnippet(re, text)
		if snip == "" {
			continue
		}
		h.Snippet = snip
		out = append(out, h)
		if len(out) >= limit {
			break
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, q.attachContext(ctx, out, o.Context)
}

// attachContext fills each hit's Context with the events around it, so one search
// call can replace a follow-up read per hit. Context is capped to keep results small.
func (q Q) attachContext(ctx context.Context, hits []Hit, n int) error {
	if n <= 0 || len(hits) == 0 {
		return nil
	}
	if n > 10 {
		n = 10
	}
	for i := range hits {
		w, err := q.window(ctx, hits[i].Session, hits[i].Seq, n)
		if err != nil {
			return err
		}
		hits[i].Context = w
	}
	return nil
}

// seqWindow finds the first and last seq within c events of around, counting events
// rather than raw seq numbers (seq skips lines that were not indexed).
func (q Q) seqWindow(ctx context.Context, session string, around, c int) (from, to int) {
	_ = q.DB.QueryRowContext(ctx, `SELECT coalesce(min(seq), ?) FROM (SELECT seq FROM events WHERE session_id=? AND seq<=? ORDER BY seq DESC LIMIT ?)`, around, session, around, c+1).Scan(&from)
	_ = q.DB.QueryRowContext(ctx, `SELECT coalesce(max(seq), ?) FROM (SELECT seq FROM events WHERE session_id=? AND seq>=? ORDER BY seq LIMIT ?)`, around, session, around, c+1).Scan(&to)
	return from, to
}

// window returns the events around a hit, marking the hit itself. Non-hit text is
// truncated harder so a huge tool result cannot dominate the response.
func (q Q) window(ctx context.Context, session string, around, c int) ([]ContextEvent, error) {
	from, to := q.seqWindow(ctx, session, around, c)
	rows, err := q.DB.QueryContext(ctx, `SELECT seq, coalesce(ts,''), kind, coalesce(role,''), coalesce(tool,''), text FROM events WHERE session_id=? AND seq BETWEEN ? AND ? ORDER BY seq`, session, from, to)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ContextEvent
	for rows.Next() {
		var e ContextEvent
		if err := rows.Scan(&e.Seq, &e.TS, &e.Kind, &e.Role, &e.Tool, &e.Text); err != nil {
			return nil, err
		}
		e.Hit = e.Seq == around
		if e.Hit {
			e.Text = short(e.Text, 8000)
		} else {
			e.Text = short(e.Text, 2000)
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// grepSnippet renders the first regex match in s with «» around it and a window of
// context on each side, flattened to one line like the FTS5 snippet() output.
func grepSnippet(re *regexp.Regexp, s string) string {
	loc := re.FindStringIndex(s)
	if loc == nil {
		return ""
	}
	const window = 160
	start, end := loc[0]-window, loc[1]+window
	if start < 0 {
		start = 0
	}
	for start > 0 && !utf8.RuneStart(s[start]) {
		start--
	}
	if i := strings.LastIndexAny(s[start:loc[0]], " \n\t"); i >= 0 {
		start += i + 1 // start at a word boundary instead of mid-word
	}
	if end > len(s) {
		end = len(s)
	}
	for end < len(s) && !utf8.RuneStart(s[end]) {
		end++
	}
	match := s[loc[0]:loc[1]]
	if utf8.RuneCountInString(match) > 200 {
		match = short(match, 200)
	}
	var b strings.Builder
	if start > 0 {
		b.WriteString("… ")
	}
	b.WriteString(s[start:loc[0]])
	b.WriteString("«")
	b.WriteString(match)
	b.WriteString("»")
	b.WriteString(s[loc[1]:end])
	if end < len(s) {
		b.WriteString(" …")
	}
	return flat(b.String())
}

func flat(s string) string { return strings.Join(strings.Fields(s), " ") }

// ReadOpts selects a window of a session.
type ReadOpts struct {
	From     int  `json:"from_seq,omitempty" jsonschema:"first seq to include (default: start, or around if set)"`
	To       int  `json:"to_seq,omitempty" jsonschema:"last seq to include"`
	Around   int  `json:"around,omitempty" jsonschema:"center the window on this seq (e.g. a search hit)"`
	Context  int  `json:"context,omitempty" jsonschema:"events before/after 'around' (default 6)"`
	Raw      bool `json:"raw,omitempty" jsonschema:"include each event's verbatim JSON line from the transcript"`
	MaxBytes int  `json:"max_bytes,omitempty" jsonschema:"output cap (default 40000)"`
}

// Read renders consecutive events of one session as readable text.
func (q Q) Read(ctx context.Context, session string, o ReadOpts) (string, error) {
	id, err := q.resolve(ctx, session)
	if err != nil {
		return "", err
	}
	var title, file, project, started string
	_ = q.DB.QueryRowContext(ctx, `SELECT coalesce(title,''), file, coalesce(project,''), coalesce(started_at,'') FROM sessions WHERE id=?`, id).Scan(&title, &file, &project, &started)
	from, to := o.From, o.To
	if o.Around > 0 {
		c := o.Context
		if c <= 0 {
			c = 6
		}
		from, to = q.seqWindow(ctx, id, o.Around, c)
	}
	if to <= 0 {
		to = 1 << 30
	}
	rows, err := q.DB.QueryContext(ctx, `SELECT seq, coalesce(ts,''), kind, coalesce(role,''), coalesce(tool,''), text, off, len FROM events WHERE session_id=? AND seq BETWEEN ? AND ? ORDER BY seq`, id, from, to)
	if err != nil {
		return "", err
	}
	defer rows.Close()
	max := clamp(o.MaxBytes, 40000, 400000)
	var b strings.Builder
	fmt.Fprintf(&b, "session %s\ntitle: %s\nproject: %s\nstarted: %s\nfile: %s\n", id, title, project, started, file)
	n, last := 0, from
	for rows.Next() {
		var seq int
		var ts, kind, role, tool, text string
		var off int64
		var ln int
		if err := rows.Scan(&seq, &ts, &kind, &role, &tool, &text, &off, &ln); err != nil {
			return "", err
		}
		label := role
		if tool != "" {
			label += " " + tool
		}
		if o.Around == 0 || seq != o.Around {
			text = short(text, max/4) // keep one huge tool result from eating the window
		}
		chunk := fmt.Sprintf("\n── #%d %s [%s] %s\n%s\n", seq, shortTS(ts), kind, label, text)
		if o.Raw {
			if raw, err := transcript.ReadRaw(file, off, ln); err == nil {
				chunk += "raw: " + short(raw, 8000) + "\n"
			}
		}
		if b.Len()+len(chunk) > max && (n > 0 || seq > o.Around) {
			fmt.Fprintf(&b, "\n[truncated at #%d; continue with from_seq=%d]\n", last, seq)
			return b.String(), nil
		}
		b.WriteString(chunk)
		n++
		last = seq
	}
	if n == 0 {
		b.WriteString("\n(no events in range)\n")
	}
	return b.String(), rows.Err()
}

// window resolves a seq range for Read and Export. Around centers on a seq by
// event count, not raw seq, because seqs skip non-indexed lines.
func (q Q) exportWindow(ctx context.Context, id string, from, to, around, contextN int) (int, int) {
	if around > 0 {
		c := contextN
		if c <= 0 {
			c = 6
		}
		_ = q.DB.QueryRowContext(ctx, `SELECT coalesce(min(seq), ?) FROM (SELECT seq FROM events WHERE session_id=? AND seq<=? ORDER BY seq DESC LIMIT ?)`, around, id, around, c+1).Scan(&from)
		_ = q.DB.QueryRowContext(ctx, `SELECT coalesce(max(seq), ?) FROM (SELECT seq FROM events WHERE session_id=? AND seq>=? ORDER BY seq LIMIT ?)`, around, id, around, c+1).Scan(&to)
	}
	if to <= 0 {
		to = 1 << 30
	}
	return from, to
}

// ExportOpts selects a window and format for Export.
type ExportOpts struct {
	From     int    `json:"from_seq,omitempty" jsonschema:"first seq to include"`
	To       int    `json:"to_seq,omitempty" jsonschema:"last seq to include"`
	Around   int    `json:"around,omitempty" jsonschema:"center the window on this seq"`
	Context  int    `json:"context,omitempty" jsonschema:"events before/after 'around' (default 6)"`
	MaxBytes int    `json:"max_bytes,omitempty" jsonschema:"output cap (default 40000)"`
	Format   string `json:"format,omitempty" jsonschema:"output format: md (default)"`
}

// Export renders a session window as a compact Markdown digest for handoff. It
// keeps user/assistant messages, tool calls, error tool results, summaries, and
// timestamps; successful tool output and harness bookkeeping (notes, tasks) are
// dropped as noise.
func (q Q) Export(ctx context.Context, session string, o ExportOpts) (string, error) {
	switch strings.ToLower(strings.TrimSpace(o.Format)) {
	case "", "md", "markdown":
	default:
		return "", fmt.Errorf("unsupported format %q (use md)", o.Format)
	}
	id, err := q.resolve(ctx, session)
	if err != nil {
		return "", err
	}
	var title, first, project, branch, host, source, kind, started, ended string
	var nEvents int
	err = q.DB.QueryRowContext(ctx, `SELECT coalesce(title,''), coalesce(first_prompt,''), coalesce(project,''), coalesce(branch,''),
		host, source, kind, coalesce(started_at,''), coalesce(ended_at,''), n_events FROM sessions WHERE id=?`, id).
		Scan(&title, &first, &project, &branch, &host, &source, &kind, &started, &ended, &nEvents)
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(title) == "" {
		title = flat(first)
	}
	if strings.TrimSpace(title) == "" {
		title = id
	}
	from, to := q.exportWindow(ctx, id, o.From, o.To, o.Around, o.Context)
	rows, err := q.DB.QueryContext(ctx, `SELECT seq, coalesce(ts,''), kind, coalesce(role,''), coalesce(tool,''), text
		FROM events WHERE session_id=? AND seq BETWEEN ? AND ? ORDER BY seq`, id, from, to)
	if err != nil {
		return "", err
	}
	defer rows.Close()

	var b strings.Builder
	fmt.Fprintf(&b, "# %s\n\n", flat(title))
	meta := []string{"`" + id + "`"}
	if source != "" {
		meta = append(meta, source)
	}
	if kind != "" {
		meta = append(meta, kind)
	}
	if project != "" {
		meta = append(meta, "`"+project+"`")
	}
	if branch != "" {
		meta = append(meta, "branch `"+branch+"`")
	}
	if started != "" {
		ts := shortTS(started)
		if ended != "" && shortTS(ended) != ts {
			ts += " → " + shortTS(ended)
		}
		meta = append(meta, ts)
	}
	meta = append(meta, pluralEvents(nEvents))
	if o.Around > 0 {
		meta = append(meta, fmt.Sprintf("around #%d", o.Around))
	} else {
		switch {
		case o.From > 0 && o.To > 0:
			meta = append(meta, fmt.Sprintf("window #%d–#%d", o.From, o.To))
		case o.From > 0:
			meta = append(meta, fmt.Sprintf("from #%d", o.From))
		case o.To > 0:
			meta = append(meta, fmt.Sprintf("through #%d", o.To))
		}
	}
	fmt.Fprintf(&b, "%s\n\n---\n\n", strings.Join(meta, " · "))

	max := clamp(o.MaxBytes, 40000, 400000)
	n, last := 0, from
	for rows.Next() {
		var seq int
		var ts, evKind, role, tool, text string
		if err := rows.Scan(&seq, &ts, &evKind, &role, &tool, &text); err != nil {
			return "", err
		}
		label, body := markdownEvent(evKind, role, tool, text)
		if body == "" {
			continue
		}
		head := "**" + label + "**"
		if ts != "" {
			head += " · " + shortTS(ts)
		}
		chunk := head + "\n\n" + body + "\n\n"
		if b.Len()+len(chunk) > max && n > 0 {
			fmt.Fprintf(&b, "_[truncated at #%d; continue with --from %d]_\n", last, seq)
			return b.String(), nil
		}
		b.WriteString(chunk)
		n++
		last = seq
	}
	if n == 0 {
		b.WriteString("_(no events in range)_\n")
	}
	return b.String(), rows.Err()
}

// markdownEvent maps one indexed event to a digest label and body. It returns an
// empty body for noise the digest should omit.
func markdownEvent(kind, role, tool, text string) (string, string) {
	text = strings.TrimSpace(text)
	if text == "" {
		return "", ""
	}
	switch role {
	case "user":
		return "User", text
	case "assistant":
		if kind == "tool_call" {
			return "Tool call", text
		}
		return "Assistant", text
	case "tool":
		// Successful tool output is the bulk of a transcript and rarely needed for
		// handoff; errors are the signal worth keeping.
		if kind != "tool_result" || !strings.HasPrefix(text, "[error]") {
			return "", ""
		}
		label := "Tool result"
		if tool != "" {
			label += " `" + tool + "`"
		}
		return label, quoteLines(short(text, 800))
	case "system":
		if kind == "summary" {
			return "Summary", quoteLines(text)
		}
		return "", ""
	}
	if kind == "tool_call" {
		return "Tool call", text
	}
	return "Event", text
}

// quoteLines renders text as a Markdown blockquote, keeping multi-line content intact.
func quoteLines(s string) string {
	lines := strings.Split(strings.TrimRight(s, "\n"), "\n")
	for i, l := range lines {
		lines[i] = "> " + l
	}
	return strings.Join(lines, "\n")
}

func pluralEvents(n int) string {
	if n == 1 {
		return "1 event"
	}
	return fmt.Sprintf("%d events", n)
}

// SQLResult is a read-only query result.
type SQLResult struct {
	Columns   []string `json:"columns"`
	Rows      [][]any  `json:"rows"`
	Truncated bool     `json:"truncated,omitempty"`
}

// SQL runs a read-only statement with a timeout and row cap. Use OpenReadOnly's DB.
func (q Q) SQL(ctx context.Context, stmt string, limit int) (*SQLResult, error) {
	if !store.IsReadOnlySQL(stmt) {
		return nil, fmt.Errorf("only SELECT/WITH/EXPLAIN statements are allowed")
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	cols, rows, trunc, err := store.QueryMaps(ctx, q.DB, clamp(limit, 200, 2000), stmt)
	if err != nil {
		return nil, err
	}
	for _, r := range rows {
		for i, v := range r {
			if s, ok := v.(string); ok {
				// Keep one row from dominating the response, but leave room for a
				// full raw() transcript line (the old read --raw cap was 8000).
				r[i] = short(s, 8000)
			}
		}
	}
	return &SQLResult{Columns: cols, Rows: rows, Truncated: trunc}, nil
}

// Schema is the description agents get for SQL.
const Schema = `Tables (SQLite, read-only):
  sessions(id TEXT PK 'host/source/native_id (file-qualified if shared)', host, source, native_id, kind 'main|subagent|side',
           parent_id, cwd, project, branch, title, first_prompt, last_prompt 'most recent user message', started_at, ended_at (ISO-8601 UTC),
           models 'comma-separated', n_events, file)
  events(rowid, session_id → sessions.id, seq 'line index in transcript', entry_id, parent_id, ts,
         kind 'message|tool_call|tool_result|summary|task|note', role 'user|assistant|tool|system',
         tool, text 'flattened, truncated, secrets redacted')
  events_fts(text, tool) FTS5, porter stemming; join events_fts.rowid = events.rowid;
         use: WHERE events_fts MATCH 'term*' ; rank with bm25(events_fts); snippet(events_fts,0,'«','»','…',48)
Views (read-only, pre-joined to session metadata):
  v_user_messages / v_assistant_messages(session_id, seq, ts, text, project, branch, kind, title, cwd, ended_at)
  v_tool_calls(session_id, seq, ts, tool, call, project, branch, kind, title, cwd, ended_at)
  v_tool_results(session_id, seq, ts, tool, result, project, branch, kind, title, cwd, ended_at)
  v_edits(session_id, seq, ts, tool, edit, project, branch, kind, title, cwd, ended_at)
  v_files(id, host, source, path, size, mtime, indexed_at, sessions, events)
Tips: tool calls show as "→ toolname: args" in text; edits are tool IN ('edit','write','Edit','Write','multi_edit').
      Prefer the v_* views over re-joining events to sessions by hand.
Recipes (silt_sql replaces the old silt_sessions and silt_read MCP tools):
  -- browse sessions newest first; drop filters you do not need
  SELECT id, project, branch, title, models, last_prompt, started_at, ended_at, n_events FROM sessions
  WHERE project = '/path/to/repo' AND substr(ended_at,1,10) >= date('now','-7 days')
  ORDER BY ended_at DESC LIMIT 20;
  -- resolve a session id or unique native-id prefix
  SELECT id, title, file FROM sessions WHERE id = 'pre' OR native_id LIKE 'pre%';
  -- page a session by seq (seqs skip non-indexed lines); cap long rows with substr
  SELECT seq, ts, kind, coalesce(role,'') AS role, coalesce(tool,'') AS tool, substr(text,1,4000) AS text
  FROM events WHERE session_id = 'host/source/native_id' AND seq BETWEEN 100 AND 140 ORDER BY seq;
  -- raw transcript JSON is not indexed: read it verbatim with raw(file, off, len)
  SELECT e.seq, raw(s.file, e.off, e.len) AS raw
  FROM events e JOIN sessions s ON s.id = e.session_id
  WHERE e.session_id = 'host/source/native_id' AND e.seq BETWEEN 100 AND 110 ORDER BY e.seq;`

// PruneOpts selects sessions to drop from the index. OlderThan is required and accepts
// the same formats as Filter.Since (7d, 2w, 2026-01-31, RFC3339). A session is old when its
// ended_at (or started_at when it never ended) is before the cutoff.
type PruneOpts struct {
	Filter
	OlderThan string `json:"older_than" jsonschema:"required; drop sessions older than this: 90d, 2w, or 2026-01-31"`
	DryRun    bool   `json:"dry_run,omitempty" jsonschema:"report what would be pruned without changing the index"`
}

// PruneResult summarizes one prune pass.
type PruneResult struct {
	Sessions int      `json:"sessions"`
	Events   int      `json:"events"`
	Files    int      `json:"files"`
	Paths    []string `json:"paths,omitempty"` // transcript files fully removed from the index
}

// Prune deletes matching old sessions and their events from the index. A file is
// removed only once none of its sessions remain, so a transcript that also holds a
// newer session keeps that session. The index is a cache and rebuilds from the
// transcripts, so this never touches the source files.
func (q Q) Prune(ctx context.Context, o PruneOpts) (*PruneResult, error) {
	if strings.TrimSpace(o.OlderThan) == "" {
		return nil, fmt.Errorf("older-than is required")
	}
	before, err := ParseTime(o.OlderThan)
	if err != nil {
		return nil, err
	}
	where, args, err := o.Filter.where("s")
	if err != nil {
		return nil, err
	}
	age := `coalesce(nullif(s.ended_at,''), nullif(s.started_at,'')) < ?`
	if where == "" {
		where = " WHERE " + age
	} else {
		where += " AND " + age
	}
	args = append(args, before)

	tx, err := q.DB.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()

	// Remember the files behind matching sessions before deleting them, so a file is
	// dropped only when it has no sessions left.
	for _, stmt := range []string{
		`DROP TABLE IF EXISTS temp.prune_files`,
		`CREATE TEMP TABLE prune_files(id INTEGER PRIMARY KEY, path TEXT NOT NULL)`,
	} {
		if _, err := tx.ExecContext(ctx, stmt); err != nil {
			return nil, err
		}
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO prune_files(id, path) SELECT file_id, min(file) FROM sessions s`+where+` GROUP BY file_id`, args...); err != nil {
		return nil, err
	}

	res := &PruneResult{}
	if res.Events, err = execCount(ctx, tx, `DELETE FROM events WHERE session_id IN (SELECT s.id FROM sessions s`+where+`)`, args...); err != nil {
		return nil, err
	}
	if res.Sessions, err = execCount(ctx, tx, `DELETE FROM sessions WHERE id IN (SELECT s.id FROM sessions s`+where+`)`, args...); err != nil {
		return nil, err
	}

	orphan := `SELECT p.id, p.path FROM prune_files p WHERE NOT EXISTS (SELECT 1 FROM sessions s WHERE s.file_id = p.id) ORDER BY p.path`
	rows, err := tx.QueryContext(ctx, orphan)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var id int64
		var path string
		if err := rows.Scan(&id, &path); err != nil {
			rows.Close()
			return nil, err
		}
		res.Paths = append(res.Paths, path)
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if res.Files, err = execCount(ctx, tx, `DELETE FROM files WHERE id IN (SELECT p.id FROM prune_files p WHERE NOT EXISTS (SELECT 1 FROM sessions s WHERE s.file_id = p.id))`); err != nil {
		return nil, err
	}
	if _, err := tx.ExecContext(ctx, `DROP TABLE IF EXISTS temp.prune_files`); err != nil {
		return nil, err
	}
	if o.DryRun {
		return res, nil // deferred rollback leaves the index untouched
	}
	return res, tx.Commit()
}

// execCount runs a write statement and returns how many rows it changed.
func execCount(ctx context.Context, tx *sql.Tx, stmt string, args ...any) (int, error) {
	r, err := tx.ExecContext(ctx, stmt, args...)
	if err != nil {
		return 0, err
	}
	n, err := r.RowsAffected()
	return int(n), err
}

// Stats reports index size per source.
func (q Q) Stats(ctx context.Context) (*SQLResult, error) {
	cols, rows, _, err := store.QueryMaps(ctx, q.DB, 1000, `SELECT host, source, count(*) AS sessions, sum(n_events) AS events, min(started_at) AS oldest, max(ended_at) AS newest FROM sessions GROUP BY host, source ORDER BY host, source`)
	if err != nil {
		return nil, err
	}
	return &SQLResult{Columns: cols, Rows: rows}, nil
}

func (q Q) resolve(ctx context.Context, s string) (string, error) {
	s = strings.TrimSpace(s)
	var id string
	if err := q.DB.QueryRowContext(ctx, `SELECT id FROM sessions WHERE id=?`, s).Scan(&id); err == nil {
		return id, nil
	}
	rows, err := q.DB.QueryContext(ctx, `SELECT id FROM sessions WHERE native_id LIKE ? || '%' OR id LIKE '%/' || ? || '%' LIMIT 3`, s, s)
	if err != nil {
		return "", err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		_ = rows.Scan(&id)
		ids = append(ids, id)
	}
	switch len(ids) {
	case 0:
		return "", fmt.Errorf("no session matches %q", s)
	case 1:
		return ids[0], nil
	}
	return "", fmt.Errorf("session %q is ambiguous: %s", s, strings.Join(ids, ", "))
}

// sessionWhere adds session-level filters, including "used this tool" for the
// tool filter. Event queries apply the tool filter to the matching event instead.
func (f Filter) sessionWhere(alias string) (string, []any, error) {
	where, args, err := f.where(alias)
	if err != nil || f.Tool == "" {
		return where, args, err
	}
	where += andOrWhere(where) + "EXISTS (SELECT 1 FROM events ev WHERE ev.session_id = " + alias + ".id AND ev.tool = ?)"
	return where, append(args, f.Tool), nil
}

func (f Filter) where(alias string) (string, []any, error) {
	var conds []string
	var args []any
	add := func(c string, a ...any) { conds = append(conds, c); args = append(args, a...) }
	if f.Project != "" && f.Project != "all" {
		p := ingest.ProjectOf(f.Project)
		if abs, err := filepath.Abs(p); err == nil && strings.HasPrefix(f.Project, ".") {
			p = abs
		}
		add(alias+".project = ?", p)
	}
	if f.Host != "" {
		add(alias+".host = ?", f.Host)
	}
	if f.Source != "" {
		add(alias+".source = ?", f.Source)
	}
	if f.Kind != "" {
		add(alias+".kind = ?", f.Kind)
	}
	if f.Model != "" {
		add("instr(',' || coalesce("+alias+".models,'') || ',', ',' || ? || ',') > 0", f.Model)
	}
	if f.Branch != "" {
		add(alias+".branch = ?", f.Branch)
	}
	if f.Cwd != "" {
		cwd := f.Cwd
		if abs, err := filepath.Abs(cwd); err == nil {
			cwd = abs
		}
		add(alias+".cwd = ?", cwd)
	}
	if f.Session != "" {
		add("("+alias+".id = ? OR "+alias+".native_id LIKE ? || '%')", f.Session, f.Session)
	}
	if f.Exclude != "" {
		add("("+alias+".id != ? AND "+alias+".native_id != ?)", f.Exclude, f.Exclude)
	}
	for _, t := range []struct{ v, op string }{{f.Since, ">="}, {f.Until, "<="}} {
		if t.v == "" {
			continue
		}
		ts, err := ParseTime(t.v)
		if err != nil {
			return "", nil, err
		}
		col := alias + ".ended_at"
		if t.op == "<=" {
			col = alias + ".started_at"
		}
		add(col+" "+t.op+" ?", ts)
	}
	if len(conds) == 0 {
		return "", nil, nil
	}
	return " WHERE " + strings.Join(conds, " AND "), args, nil
}

var relRE = regexp.MustCompile(`^(\d+)([hdwmy])$`)

// ParseTime accepts RFC3339, YYYY-MM-DD, or relative durations (7d, 12h, 2w, 3m, 1y).
func ParseTime(s string) (string, error) {
	s = strings.TrimSpace(s)
	if m := relRE.FindStringSubmatch(s); m != nil {
		var n int
		fmt.Sscan(m[1], &n)
		d := map[string]time.Duration{"h": time.Hour, "d": 24 * time.Hour, "w": 7 * 24 * time.Hour, "m": 30 * 24 * time.Hour, "y": 365 * 24 * time.Hour}[m[2]]
		return store.Now().Add(-time.Duration(n) * d).UTC().Format("2006-01-02T15:04:05.000Z"), nil
	}
	for _, l := range []string{time.RFC3339, "2006-01-02T15:04", "2006-01-02"} {
		if t, err := time.ParseInLocation(l, s, time.Local); err == nil {
			return t.UTC().Format("2006-01-02T15:04:05.000Z"), nil
		}
	}
	return "", fmt.Errorf("bad time %q (use 2026-01-31, RFC3339, or 7d/12h/2w)", s)
}

var wordRE = regexp.MustCompile(`[\p{L}\p{N}_][\p{L}\p{N}_.\-/]*`)

var stopwords = map[string]bool{}

func init() {
	for _, w := range strings.Fields(`a an and are as at be but by did do does for from had has have how i if in into is it its
		me my of on or our so that the their them then there these this to was we were what when where which who why will
		with you your can could should would about again any all just not no yes`) {
		stopwords[w] = true
	}
}

// ftsTerms turns free text into quoted FTS5 terms (so punctuation never breaks the syntax),
// dropping stopwords unless that would leave nothing.
func ftsTerms(s string) []string {
	var all, kept []string
	for _, w := range wordRE.FindAllString(s, -1) {
		w = strings.Trim(w, ".-/")
		if w == "" {
			continue
		}
		t := `"` + strings.ReplaceAll(w, `"`, `""`) + `"`
		all = append(all, t)
		if !stopwords[strings.ToLower(w)] {
			kept = append(kept, t)
		}
	}
	if len(kept) == 0 {
		return all
	}
	return kept
}

func ftsError(err error) error {
	if strings.Contains(err.Error(), "fts5") {
		return fmt.Errorf("%v (check FTS5 syntax, or drop raw_fts)", err)
	}
	return err
}

func andOrWhere(where string) string {
	if where == "" {
		return " WHERE "
	}
	return " AND "
}

// defaultHitLimit is how many search and grep hits a caller gets when it asks
// for none. MCP clients cut oversized tool results mid-document, and refining a
// query is cheap, so a small page beats a large one.
const defaultHitLimit = 10

func clamp(v, def, max int) int {
	if v <= 0 {
		return def
	}
	if v > max {
		return max
	}
	return v
}

// short clips s to n runes for display, keeping the start and the end so a
// trailing error or panic line is not lost.
func short(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	if n < 0 {
		n = 0
	}
	head := (n + 1) / 2
	tail := n - head
	return string(r[:head]) + "…" + string(r[len(r)-tail:])
}

func shortTS(ts string) string {
	if len(ts) >= 16 {
		return strings.Replace(ts[:16], "T", " ", 1)
	}
	return ts
}
