package query_test

import (
	"context"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sfrieds3/silt/internal/config"
	"github.com/sfrieds3/silt/internal/ingest"
	"github.com/sfrieds3/silt/internal/query"
	"github.com/sfrieds3/silt/internal/store"
)

func line(s string) string { return s + "\n" }

func writeSession(t *testing.T, dir, name, id, cwd, prompt, answer string) string {
	t.Helper()
	p := filepath.Join(dir, name)
	body := line(`{"type":"session","id":"`+id+`","timestamp":"2026-01-02T03:04:05.000Z","cwd":"`+cwd+`"}`) +
		line(`{"type":"message","id":"m1","timestamp":"2026-01-02T03:04:06.000Z","message":{"role":"user","content":[{"type":"text","text":"`+prompt+`"}]}}`) +
		line(`{"type":"message","id":"m2","timestamp":"2026-01-02T03:04:07.000Z","message":{"role":"assistant","content":[{"type":"text","text":"`+answer+`"}]}}`)
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func setup(t *testing.T) (*config.Config, string, string) {
	t.Helper()
	root := t.TempDir()
	src := filepath.Join(root, "sessions")
	os.MkdirAll(filepath.Join(src, "wt"), 0o700)
	writeSession(t, src, "a.jsonl", "sess-a", "/work/demo-app", "why does the parser panic", "The parser panics on empty input; added a guard.")
	writeSession(t, filepath.Join(src, "wt"), "b.jsonl", "sess-b", "/work/demo-app/.worktrees/feat-x", "deploy to example.com", "Use token=abcdefgh12345678 then deploy.")
	writeSession(t, src, "c.jsonl", "sess-c", "/work/other", "unrelated chat", "nothing here")
	c := &config.Config{Host: "box", Index: filepath.Join(root, "index.db"),
		Sources: []config.Source{{Name: "pi", Adapter: "pi", Root: src, Include: []string{"*.jsonl"}}}}
	return c, src, root
}

func index(t *testing.T, c *config.Config) ingest.Stats {
	t.Helper()
	s, err := store.Open(c.Index)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ix := &ingest.Indexer{Store: s, Redact: ingest.NewRedactor(nil)}
	return ix.Run(context.Background(), ingest.Targets(c))
}

func ro(t *testing.T, c *config.Config) query.Q {
	t.Helper()
	s, err := store.OpenReadOnly(c.Index)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return query.Q{DB: s.DB}
}

func setBranch(t *testing.T, path, branch string) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.WriteString(line(`{"type":"custom","customType":"worktree-selection","data":{"branchLabel":"` + branch + `"}}`)); err != nil {
		t.Fatal(err)
	}
}

func TestProjectsAndBranches(t *testing.T) {
	ctx := context.Background()
	c, src, _ := setup(t)
	setBranch(t, filepath.Join(src, "a.jsonl"), "feat/shared")
	setBranch(t, filepath.Join(src, "wt", "b.jsonl"), "feat/shared")
	index(t, c)
	q := ro(t, c)

	projects, err := q.Projects(ctx, query.Filter{}, 10)
	if err != nil || len(projects) != 2 {
		t.Fatalf("projects %v %+v", err, projects)
	}
	byName := map[string]query.ProjectRow{}
	for _, p := range projects {
		byName[p.Project] = p
	}
	// The worktree session folds into its repo project.
	if p := byName["/work/demo-app"]; p.Sessions != 2 || p.Events != 4 || p.LastActivity == "" {
		t.Fatalf("demo-app summary: %+v", p)
	}
	if p := byName["/work/other"]; p.Sessions != 1 || p.Events != 2 {
		t.Fatalf("other summary: %+v", p)
	}
	if only, _ := q.Projects(ctx, query.Filter{Project: "/work/other"}, 10); len(only) != 1 || only[0].Project != "/work/other" {
		t.Fatalf("filtered projects: %+v", only)
	}

	branches, err := q.Branches(ctx, query.Filter{}, 10)
	if err != nil || len(branches) != 1 {
		t.Fatalf("branches %v %+v", err, branches)
	}
	if b := branches[0]; b.Project != "/work/demo-app" || b.Branch != "feat/shared" || b.Sessions != 2 || b.Events != 4 || b.LastActivity == "" {
		t.Fatalf("branch summary: %+v", b)
	}
	// A session without a branch is not a branch row, and filters still apply.
	if none, _ := q.Branches(ctx, query.Filter{Project: "/work/other"}, 10); len(none) != 0 {
		t.Fatalf("branches should skip branch-less sessions: %+v", none)
	}
}

func TestIndexSearchReadSQL(t *testing.T) {
	ctx := context.Background()
	c, src, _ := setup(t)
	st := index(t, c)
	if st.Changed != 3 || st.Sessions != 3 || len(st.Errors) > 0 {
		t.Fatalf("stats %+v", st)
	}
	if st2 := index(t, c); st2.Changed != 0 || st2.Files != 3 {
		t.Fatalf("second run should be incremental: %+v", st2)
	}
	q := ro(t, c)

	hits, err := q.Search(ctx, "why does the parser panic?", query.SearchOpts{})
	if err != nil || len(hits) == 0 || hits[0].Session != "box/pi/sess-a" {
		t.Fatalf("search %v %+v", err, hits)
	}
	// stemming: "guarding" → "guard"
	if h, _ := q.Search(ctx, "guarding", query.SearchOpts{}); len(h) == 0 {
		t.Fatal("stemmed search found nothing")
	}
	// a term that matches nothing does not suppress hits for the other terms
	if h, _ := q.Search(ctx, "parser zzzunknown", query.SearchOpts{}); len(h) == 0 {
		t.Fatal("OR search found nothing")
	}
	// worktrees fold into the repo project
	rows, _ := q.Sessions(ctx, query.Filter{Project: "/work/demo-app"}, 10)
	if len(rows) != 2 {
		t.Fatalf("project filter: %+v", rows)
	}
	// redaction
	if h, _ := q.Search(ctx, "deploy", query.SearchOpts{Role: "assistant"}); len(h) != 1 || strings.Contains(h[0].Snippet, "abcdefgh") {
		t.Fatalf("redaction: %+v", h)
	}
	text, err := q.Read(ctx, "sess-a", query.ReadOpts{Around: 2, Context: 1, Raw: true})
	if err != nil || !strings.Contains(text, "#1 ") || !strings.Contains(text, "added a guard") || !strings.Contains(text, `raw: {"type":"message"`) {
		t.Fatalf("read %v\n%s", err, text)
	}
	res, err := q.SQL(ctx, "SELECT count(*) FROM events", 10)
	if err != nil || res.Rows[0][0].(int64) != 6 {
		t.Fatalf("sql %v %+v", err, res)
	}
	// raw(file, off, len) restores the verbatim transcript line the old silt_read
	// raw=true returned, without adding another MCP tool.
	res, err = q.SQL(ctx, `SELECT raw(s.file, e.off, e.len) FROM events e JOIN sessions s ON s.id = e.session_id
		WHERE e.session_id = 'box/pi/sess-a' AND e.seq = 1`, 10)
	if err != nil || len(res.Rows) != 1 {
		t.Fatalf("raw sql %v %+v", err, res)
	}
	if raw := res.Rows[0][0].(string); !strings.HasPrefix(raw, `{"type":"message"`) {
		t.Fatalf("raw = %q, want the verbatim transcript line", raw)
	}
	if res, err = q.SQL(ctx, "SELECT raw(NULL, 0, 1)", 10); err != nil || res.Rows[0][0] != nil {
		t.Fatalf("raw(NULL) = %v %+v, want NULL", err, res)
	}
	if _, err := q.SQL(ctx, "SELECT raw('/does/not/exist', 0, 1)", 10); err == nil {
		t.Fatal("raw() on a missing file should fail")
	}
	if _, err := q.SQL(ctx, "SELECT raw('x', 0, 1048577)", 10); err == nil {
		t.Fatal("raw() should enforce the size cap")
	}
	if _, err := q.SQL(ctx, "DELETE FROM events", 10); err == nil {
		t.Fatal("delete allowed")
	}
	if _, err := q.SQL(ctx, "WITH x AS (SELECT 1) DELETE FROM events", 10); err == nil {
		t.Fatal("CTE delete allowed")
	}

	// append to a transcript → only it is re-indexed; delete one → removed
	f, _ := os.OpenFile(filepath.Join(src, "a.jsonl"), os.O_APPEND|os.O_WRONLY, 0)
	f.WriteString(line(`{"type":"message","id":"m3","timestamp":"2026-01-03T00:00:00.000Z","message":{"role":"user","content":[{"type":"text","text":"thanks, now the lexer"}]}}`))
	f.Close()
	os.Remove(filepath.Join(src, "c.jsonl"))
	st3 := index(t, c)
	if st3.Changed != 1 || st3.Removed != 1 {
		t.Fatalf("incremental %+v", st3)
	}
	q = ro(t, c)
	if h, _ := q.Search(ctx, "lexer", query.SearchOpts{}); len(h) != 1 {
		t.Fatal("appended event not found")
	}
	if h, _ := q.Search(ctx, "unrelated", query.SearchOpts{}); len(h) != 0 {
		t.Fatal("removed session still searchable")
	}
}

// One native id shared by several files (rotated logs, a generic-jsonl session split across
// files) must not make the files overwrite each other's events.
func TestMultiFileSessionKeepsEveryFile(t *testing.T) {
	root := t.TempDir()
	src := filepath.Join(root, "logs")
	if err := os.MkdirAll(src, 0o700); err != nil {
		t.Fatal(err)
	}
	write := func(name, body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(src, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("a.jsonl", line(`{"session":"shared","role":"user","text":"alpha from a"}`)+line(`{"session":"shared","role":"assistant","text":"second from a"}`))
	write("b.jsonl", line(`{"session":"shared","role":"user","text":"beta from b"}`))
	c := &config.Config{Host: "box", Index: filepath.Join(root, "index.db"),
		Sources: []config.Source{{Name: "demo", Adapter: "generic-jsonl", Root: src, Include: []string{"*.jsonl"}}}}
	if st := index(t, c); st.Sessions != 2 || st.Events != 3 {
		t.Fatalf("first index: %+v", st)
	}
	// b grows, so only b is re-indexed; everything from a must survive.
	write("b.jsonl", line(`{"session":"shared","role":"user","text":"beta from b"}`)+line(`{"session":"shared","role":"assistant","text":"more from b"}`))
	if st := index(t, c); st.Changed != 1 {
		t.Fatalf("expected only b to be re-indexed: %+v", st)
	}
	q := ro(t, c)
	res, err := q.SQL(context.Background(), "SELECT count(*) FROM events", 10)
	if err != nil || res.Rows[0][0].(int64) != 4 {
		t.Fatalf("events lost after re-index: %v %+v", err, res)
	}
	if h, _ := q.Search(context.Background(), "alpha", query.SearchOpts{}); len(h) != 1 {
		t.Fatalf("event from the untouched file is gone: %+v", h)
	}
}

func TestGrep(t *testing.T) {
	ctx := context.Background()
	c, _, _ := setup(t)
	index(t, c)
	q := ro(t, c)

	// a regex, not stems: matches both "panic" and "panics"
	hits, err := q.Grep(ctx, `parser pan\w+`, query.GrepOpts{})
	if err != nil || len(hits) != 2 {
		t.Fatalf("grep %v %+v", err, hits)
	}
	if !strings.Contains(hits[0].Snippet, "«") || !strings.Contains(hits[0].Snippet, "»") {
		t.Fatalf("snippet not marked: %q", hits[0].Snippet)
	}
	// role and project filters are reused from Filter
	if h, _ := q.Grep(ctx, `parser`, query.GrepOpts{Filter: query.Filter{Project: "/work/demo-app"}, Role: "assistant"}); len(h) != 1 || h[0].Role != "assistant" {
		t.Fatalf("filtered grep: %+v", h)
	}
	if h, _ := q.Grep(ctx, `nothing here`, query.GrepOpts{Filter: query.Filter{Project: "/work/demo-app"}}); len(h) != 0 {
		t.Fatalf("project filter leaked: %+v", h)
	}
	if h, _ := q.Grep(ctx, `e`, query.GrepOpts{Limit: 1}); len(h) != 1 {
		t.Fatalf("limit: %+v", h)
	}
	if _, err := q.Grep(ctx, `(`, query.GrepOpts{}); err == nil {
		t.Fatal("bad pattern accepted")
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := q.Grep(cancelled, `parser`, query.GrepOpts{}); err == nil {
		t.Fatal("cancelled context accepted")
	}
}

// A hit's snippet is wide enough to carry an answer that sits well past the old
// 24-token window, and it names the tool that produced the event.
func TestSearchSnippetIsWideAndNamesTool(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	src := filepath.Join(root, "sessions")
	if err := os.MkdirAll(src, 0o700); err != nil {
		t.Fatal(err)
	}
	// "needle" is token 0; the marker is token 30, outside a 24-token window but
	// inside the 48-token one.
	text := "needle " + strings.Repeat("filler ", 28) + "ZX-4711 " + strings.Repeat("tail ", 10)
	body := line(`{"type":"session","id":"sess-snip","timestamp":"2026-01-02T03:04:05.000Z","cwd":"/work/demo-app"}`) +
		line(`{"type":"message","id":"m1","timestamp":"2026-01-02T03:04:06.000Z","message":{"role":"user","content":[{"type":"text","text":"find the needle"}]}}`) +
		line(`{"type":"message","id":"m2","timestamp":"2026-01-02T03:04:07.000Z","message":{"role":"assistant","content":[{"type":"toolCall","id":"t1","name":"bash","arguments":{"command":"grep -r needle ."}}]}}`) +
		line(`{"type":"message","id":"m3","timestamp":"2026-01-02T03:04:08.000Z","message":{"role":"toolResult","toolCallId":"t1","toolName":"bash","content":[{"type":"text","text":"`+text+`"}]}}`)
	if err := os.WriteFile(filepath.Join(src, "snip.jsonl"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	c := &config.Config{Host: "box", Index: filepath.Join(root, "index.db"),
		Sources: []config.Source{{Name: "pi", Adapter: "pi", Root: src, Include: []string{"*.jsonl"}}}}
	index(t, c)
	q := ro(t, c)

	hits, err := q.Search(ctx, "needle", query.SearchOpts{Filter: query.Filter{Tool: "bash"}, Role: "tool"})
	if err != nil || len(hits) != 1 {
		t.Fatalf("search %v %+v", err, hits)
	}
	h := hits[0]
	if !strings.Contains(h.Snippet, "ZX-4711") {
		t.Fatalf("marker past the narrow window missing from snippet: %q", h.Snippet)
	}
	if !strings.HasPrefix(h.Snippet, "[bash]") {
		t.Fatalf("snippet does not name the tool: %q", h.Snippet)
	}
	if !strings.Contains(h.Snippet, "«needle»") {
		t.Fatalf("match not marked: %q", h.Snippet)
	}
}

// Search and grep return a small page by default so a whole MCP result stays
// under the client's output cap.
func TestDefaultHitLimit(t *testing.T) {
	ctx := context.Background()
	c, src, _ := setup(t)
	for i := range 12 {
		writeSession(t, src, fmt.Sprintf("many-%d.jsonl", i), fmt.Sprintf("sess-many-%d", i), "/work/demo-app", "parser panic again", "parser guard added")
	}
	index(t, c)
	q := ro(t, c)

	hits, err := q.Search(ctx, "parser", query.SearchOpts{})
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) != 10 {
		t.Errorf("search default limit: got %d hits, want 10", len(hits))
	}
	grep, err := q.Grep(ctx, "parser", query.GrepOpts{})
	if err != nil {
		t.Fatal(err)
	}
	if len(grep) != 10 {
		t.Errorf("grep default limit: got %d hits, want 10", len(grep))
	}
}

// Search populates bm25 scores before reranking; Grep leaves Score zero.
func TestSearchRanksByBM25Score(t *testing.T) {
	ctx := context.Background()
	c, _, _ := setup(t)
	index(t, c)
	q := ro(t, c)

	// Adjacent hits from one session collapse, so a single session can yield a
	// single hit; the point here is that ranked hits carry their bm25 score.
	hits, err := q.Search(ctx, "parser", query.SearchOpts{Limit: 20})
	if err != nil || len(hits) == 0 {
		t.Fatalf("want hits to compare ranks: %v %+v", err, hits)
	}
	for _, h := range hits {
		if h.Score == 0 {
			t.Fatalf("search did not populate bm25 scores: %+v", h)
		}
		if h.Breakdown == nil {
			t.Fatalf("search did not populate a breakdown: %+v", h)
		}
		b := *h.Breakdown
		if sum := -b.BM25 + b.Role + b.Tool + b.Recency + b.Session; math.Abs(sum-h.Score) > 1e-9 {
			t.Errorf("breakdown %+v does not sum to score %v", b, h.Score)
		}
	}

	grep, err := q.Grep(ctx, `parser`, query.GrepOpts{})
	if err != nil || len(grep) == 0 {
		t.Fatalf("grep %v %+v", err, grep)
	}
	for _, h := range grep {
		if h.Score != 0 {
			t.Fatalf("grep should leave Score zero, got %v", h.Score)
		}
		if h.Breakdown != nil {
			t.Fatalf("grep should leave Breakdown nil, got %+v", h.Breakdown)
		}
	}
}

// Search collapses near-duplicate hits from one session (adjacent seqs or an
// identical snippet) into the strongest one and counts them, but never merges
// hits from different sessions.
func TestSearchDedupesNearDuplicateHits(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	src := filepath.Join(root, "sessions")
	if err := os.MkdirAll(src, 0o700); err != nil {
		t.Fatal(err)
	}
	msg := func(id, role, text string) string {
		return line(`{"type":"message","id":"` + id + `","timestamp":"2026-01-02T03:04:0` + id[1:] + `.000Z","message":{"role":"` + role + `","content":[{"type":"text","text":"` + text + `"}]}}`)
	}
	chatty := line(`{"type":"session","id":"sess-chatty","timestamp":"2026-01-02T03:04:05.000Z","cwd":"/work/demo-app"}`) +
		msg("m1", "user", "retry the parser read") +
		msg("m2", "assistant", "retry the parser read") + // adjacent seq
		msg("m3", "assistant", "retrying parser read once more") + // adjacent to m2
		msg("m4", "user", "thanks") + // gap: not a hit
		msg("m5", "assistant", "retry the parser read") // identical snippet, far seq
	other := line(`{"type":"session","id":"sess-other","timestamp":"2026-01-02T03:04:05.000Z","cwd":"/work/other"}`) +
		msg("n1", "user", "retry the parser read")
	for name, body := range map[string]string{"chatty.jsonl": chatty, "other.jsonl": other} {
		if err := os.WriteFile(filepath.Join(src, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	c := &config.Config{Host: "box", Index: filepath.Join(root, "index.db"),
		Sources: []config.Source{{Name: "pi", Adapter: "pi", Root: src, Include: []string{"*.jsonl"}}}}
	index(t, c)
	q := ro(t, c)

	hits, err := q.Search(ctx, "retry", query.SearchOpts{})
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) != 2 {
		t.Fatalf("want one hit per session, got %d: %+v", len(hits), hits)
	}
	bySession := map[string]query.Hit{}
	for _, h := range hits {
		bySession[h.Session] = h
	}
	chattyHit, ok := bySession["box/pi/sess-chatty"]
	if !ok || chattyHit.Duplicates != 3 {
		t.Fatalf("chatty session should collapse 4 hits into 1 with duplicates=3: %+v", hits)
	}
	if otherHit := bySession["box/pi/sess-other"]; otherHit.Duplicates != 0 {
		t.Fatalf("same snippet in another session must not collapse: %+v", otherHit)
	}

	// The field stays out of the JSON when nothing collapsed.
	if h, _ := q.Search(ctx, "thanks", query.SearchOpts{}); len(h) != 1 || h[0].Duplicates != 0 {
		t.Fatalf("single hit should carry no duplicates: %+v", h)
	}
}

func TestSearchContext(t *testing.T) {
	ctx := context.Background()
	c, _, _ := setup(t)
	index(t, c)
	q := ro(t, c)

	hits, err := q.Search(ctx, "parser panic", query.SearchOpts{Context: 1})
	if err != nil || len(hits) == 0 {
		t.Fatalf("search %v %+v", err, hits)
	}
	h := hits[0]
	if len(h.Context) == 0 || len(h.Context) > 3 {
		t.Fatalf("context size: %+v", h.Context)
	}
	marked := false
	for _, e := range h.Context {
		if e.Seq == h.Seq {
			marked = e.Hit
		} else if e.Hit {
			t.Fatalf("non-hit event marked: %+v", e)
		}
	}
	if !marked {
		t.Fatalf("hit seq %d missing or unmarked: %+v", h.Seq, h.Context)
	}
	// The option is opt-in: plain search keeps its old shape.
	plain, _ := q.Search(ctx, "parser panic", query.SearchOpts{})
	if len(plain) == 0 || plain[0].Context != nil {
		t.Fatalf("context should be omitted by default: %+v", plain)
	}
	// Grep shares the option.
	gh, err := q.Grep(ctx, "parser", query.GrepOpts{Context: 2})
	if err != nil || len(gh) == 0 || len(gh[0].Context) == 0 {
		t.Fatalf("grep context %v %+v", err, gh)
	}
}

func TestExportMarkdown(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	src := filepath.Join(root, "sessions")
	if err := os.MkdirAll(src, 0o700); err != nil {
		t.Fatal(err)
	}
	body := line(`{"type":"session","id":"sess-x","timestamp":"2026-01-02T03:04:05.000Z","cwd":"/work/demo-app"}`) +
		line(`{"type":"session_info","id":"si","timestamp":"2026-01-02T03:04:05.000Z","name":"Fix the parser"}`) +
		line(`{"type":"message","id":"m1","timestamp":"2026-01-02T03:04:06.000Z","message":{"role":"user","content":[{"type":"text","text":"fix the parser"}]}}`) +
		line(`{"type":"message","id":"m2","timestamp":"2026-01-02T03:04:07.000Z","message":{"role":"assistant","content":[{"type":"text","text":"Looking at it."},{"type":"toolCall","id":"t1","name":"bash","arguments":{"command":"go test ./parser"}}]}}`) +
		line(`{"type":"message","id":"m3","timestamp":"2026-01-02T03:04:08.000Z","message":{"role":"toolResult","toolCallId":"t1","toolName":"bash","content":[{"type":"text","text":"ok"}],"isError":false}}`) +
		line(`{"type":"message","id":"m4","timestamp":"2026-01-02T03:04:09.000Z","message":{"role":"toolResult","toolCallId":"t1","toolName":"bash","content":[{"type":"text","text":"panic: boom"}],"isError":true}}`) +
		line(`{"type":"message","id":"m5","timestamp":"2026-01-02T03:04:10.000Z","message":{"role":"assistant","content":[{"type":"text","text":"Fixed."}]}}`) +
		line(`{"type":"custom_message","id":"n1","timestamp":"2026-01-02T03:04:11.000Z","customType":"timer","content":"timer noise"}`) +
		line(`{"type":"custom_message","id":"n3","timestamp":"2026-01-02T03:04:12.000Z","customType":"hook","content":"a harness note"}`) +
		line(`{"type":"custom","id":"n2","timestamp":"2026-01-02T03:04:13.000Z","customType":"session-task","data":{"task":{"kind":"implement","title":"noise task","step":"do noise"}}}`) +
		line(`{"type":"compaction","id":"s1","timestamp":"2026-01-02T03:04:14.000Z","summary":"Earlier context was compacted."}`)
	if err := os.WriteFile(filepath.Join(src, "x.jsonl"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	c := &config.Config{Host: "box", Index: filepath.Join(root, "index.db"),
		Sources: []config.Source{{Name: "pi", Adapter: "pi", Root: src, Include: []string{"*.jsonl"}}}}
	index(t, c)
	q := ro(t, c)

	md, err := q.Export(ctx, "sess-x", query.ExportOpts{})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"# Fix the parser", "`box/pi/sess-x`", "**User** · 2026-01-02 03:04", "fix the parser",
		"**Assistant** · 2026-01-02 03:04", "Looking at it.", "→ bash:", "**Tool result `bash`** · 2026-01-02 03:04",
		"panic: boom", "**Assistant** · 2026-01-02 03:04", "Fixed.", "**Summary**", "> Earlier context was compacted.",
	} {
		if !strings.Contains(md, want) {
			t.Errorf("export missing %q:\n%s", want, md)
		}
	}
	for _, noise := range []string{"timer noise", "a harness note", "noise task", "> ok"} {
		if strings.Contains(md, noise) {
			t.Errorf("export kept noise %q:\n%s", noise, md)
		}
	}

	win, err := q.Export(ctx, "sess-x", query.ExportOpts{Around: 5, Context: 1})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(win, "fix the parser") || strings.Contains(win, "Looking at it.") {
		t.Errorf("window leaked earlier events:\n%s", win)
	}
	if !strings.Contains(win, "panic: boom") || !strings.Contains(win, "Fixed.") {
		t.Errorf("window missing centered events:\n%s", win)
	}

	if _, err := q.Export(ctx, "sess-x", query.ExportOpts{Format: "pdf"}); err == nil {
		t.Fatal("unsupported format accepted")
	}
}

func TestTree(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	src := filepath.Join(root, "sessions")
	if err := os.MkdirAll(filepath.Join(src, "subagents"), 0o700); err != nil {
		t.Fatal(err)
	}
	write := func(name, id, parent string) {
		t.Helper()
		body := line(`{"type":"session","id":"`+id+`","timestamp":"2026-01-02T03:04:05.000Z","cwd":"/work/demo-app","parentSession":"`+parent+`"}`) +
			line(`{"type":"message","id":"m1","timestamp":"2026-01-02T03:04:06.000Z","message":{"role":"user","content":[{"type":"text","text":"task `+id+`"}]}}`)
		if err := os.WriteFile(filepath.Join(src, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("root.jsonl", "root-1", "")
	write("subagents/a.jsonl", "sub-1", "root-1")
	write("subagents/b.jsonl", "sub-2", "sub-1")
	write("other.jsonl", "other-1", "")
	write("subagents/orphan.jsonl", "orphan-1", "ghost-1")
	c := &config.Config{Host: "box", Index: filepath.Join(root, "index.db"),
		Sources: []config.Source{{Name: "pi", Adapter: "pi", Root: src, Include: []string{"*.jsonl"}}}}
	if st := index(t, c); st.Sessions != 5 {
		t.Fatalf("index: %+v", st)
	}
	q := ro(t, c)
	var find func(n *query.TreeNode, id string) *query.TreeNode
	find = func(n *query.TreeNode, id string) *query.TreeNode {
		if n.ID == id {
			return n
		}
		for _, c := range n.Children {
			if f := find(c, id); f != nil {
				return f
			}
		}
		return nil
	}
	tree, err := q.Tree(ctx, "root-1")
	if err != nil {
		t.Fatal(err)
	}
	if tree.ID != "box/pi/root-1" || !tree.Current || len(tree.Children) != 1 ||
		tree.Children[0].ID != "box/pi/sub-1" || tree.Children[0].Children[0].ID != "box/pi/sub-2" {
		t.Fatalf("tree: %+v", tree)
	}
	// Requesting a child shows the same root with that child marked current.
	tree, err = q.Tree(ctx, "sub-1")
	if err != nil {
		t.Fatal(err)
	}
	sub := find(tree, "box/pi/sub-1")
	if tree.ID != "box/pi/root-1" || tree.Current || sub == nil || !sub.Current {
		t.Fatalf("child tree: %+v", tree)
	}
	// A referenced parent that was not indexed is shown as a missing node.
	tree, err = q.Tree(ctx, "orphan-1")
	if err != nil {
		t.Fatal(err)
	}
	if tree.ID != "box/pi/ghost-1" || !tree.Missing || len(tree.Children) != 1 || !tree.Children[0].Current {
		t.Fatalf("orphan tree: %+v", tree)
	}
	if _, err := q.Tree(ctx, "nope"); err == nil {
		t.Fatal("unknown session should error")
	}
}

func TestParseTime(t *testing.T) {
	for _, s := range []string{"7d", "12h", "2026-01-31", "2026-01-31T10:00:00Z"} {
		if _, err := query.ParseTime(s); err != nil {
			t.Errorf("%s: %v", s, err)
		}
	}
	if _, err := query.ParseTime("yesterday"); err == nil {
		t.Error("want error")
	}
}

// Two processes indexing at once (e.g. `silt index` while an MCP server refreshes) must
// serialize on the lock instead of colliding on the files table.
func TestConcurrentIndexersSerialize(t *testing.T) {
	c, _, _ := setup(t)
	errs := make(chan []string, 2)
	indexOnce := func() []string {
		unlock, err := store.Lock(c.Index, true)
		if err != nil {
			return []string{err.Error()}
		}
		defer unlock()
		s, err := store.Open(c.Index)
		if err != nil {
			return []string{err.Error()}
		}
		defer s.Close()
		ix := &ingest.Indexer{Store: s, Redact: ingest.NewRedactor(nil), Force: true}
		return ix.Run(context.Background(), ingest.Targets(c)).Errors
	}
	for i := 0; i < 2; i++ {
		go func() { errs <- indexOnce() }() // send only after the deferred unlock has run
	}
	for i := 0; i < 2; i++ {
		if e := <-errs; len(e) > 0 {
			t.Fatalf("indexer errors: %v", e)
		}
	}
	if _, err := store.Lock(c.Index, false); err != nil {
		t.Fatalf("lock not released: %v", err)
	}
	q := ro(t, c)
	res, err := q.SQL(context.Background(), "SELECT count(*) FROM sessions", 1)
	if err != nil || res.Rows[0][0].(int64) != 3 {
		t.Fatalf("sessions after concurrent index: %v %+v", err, res)
	}
}

func TestLockNonBlocking(t *testing.T) {
	p := filepath.Join(t.TempDir(), "index.db")
	unlock, err := store.Lock(p, false)
	if err != nil {
		t.Fatal(err)
	}
	// flock is per open file description, so a second open in-process contends like another process.
	if _, err := store.Lock(p, false); err != store.ErrLocked {
		t.Fatalf("want ErrLocked, got %v", err)
	}
	unlock()
	if u, err := store.Lock(p, false); err != nil {
		t.Fatalf("after unlock: %v", err)
	} else {
		u()
	}
}

func TestResume(t *testing.T) {
	ctx := context.Background()
	c, _, _ := setup(t)
	index(t, c)
	q := ro(t, c)

	info, err := q.Resume(ctx, "sess-a")
	if err != nil {
		t.Fatal(err)
	}
	if info.Session != "box/pi/sess-a" || info.Agent != "pi" || info.Cwd != "/work/demo-app" || info.Command != "pi --session sess-a" {
		t.Fatalf("resume: %+v", info)
	}
	// a unique native-id prefix resolves like read
	if info, err := q.Resume(ctx, "sess-b"); err != nil || info.Command != "pi --session sess-b" {
		t.Fatalf("prefix resume: %v %+v", err, info)
	}
	if _, err := q.Resume(ctx, "nope"); err == nil {
		t.Fatal("unknown session should error")
	}

	// an unrecognized source explains itself instead of guessing an agent
	c2, _, _ := setup(t)
	c2.Sources[0].Name = "logs"
	index(t, c2)
	q2 := ro(t, c2)
	info, err = q2.Resume(ctx, "sess-a")
	if err != nil || info.Command != "" || info.Note == "" {
		t.Fatalf("unknown source: %v %+v", err, info)
	}
}

func TestAgentForSource(t *testing.T) {
	for source, want := range map[string]string{
		"pi": "pi", "pi-side": "pi", "claude": "claude", "claude-code": "claude",
		"codex": "codex", "work-claude": "claude", "logs": "", "pipeline": "",
	} {
		if got := query.AgentForSource(source); got != want {
			t.Errorf("AgentForSource(%q) = %q, want %q", source, got, want)
		}
	}
}

func TestResumeCommand(t *testing.T) {
	for _, tc := range []struct{ agent, id, want string }{
		{"pi", "abc-1", "pi --session abc-1"},
		{"claude", "abc-1", "claude --resume abc-1"},
		{"codex", "abc-1", "codex resume abc-1"},
		{"pi", "weird id", "pi --session 'weird id'"},
		{"unknown", "abc", ""},
		{"pi", "", ""},
	} {
		if got := query.ResumeCommand(tc.agent, tc.id); got != tc.want {
			t.Errorf("ResumeCommand(%q, %q) = %q, want %q", tc.agent, tc.id, got, tc.want)
		}
	}
}

// A single OR pass must still rank a row matching every term above rows that match
// only one of them, which is the property the old strict-first pass provided.
func TestSearchORRanksAllTermMatchesFirst(t *testing.T) {
	root := t.TempDir()
	src := filepath.Join(root, "sessions")
	if err := os.MkdirAll(src, 0o700); err != nil {
		t.Fatal(err)
	}
	writeSession(t, src, "both.jsonl", "sess-both", "/work/demo", "alpha beta", "alpha beta again")
	writeSession(t, src, "alpha.jsonl", "sess-alpha", "/work/demo", "alpha alpha alpha", "alpha alpha alpha alpha")
	c := &config.Config{Host: "box", Index: filepath.Join(root, "index.db"),
		Sources: []config.Source{{Name: "pi", Adapter: "pi", Root: src, Include: []string{"*.jsonl"}}}}
	index(t, c)
	q := ro(t, c)

	hits, err := q.Search(context.Background(), "alpha beta", query.SearchOpts{})
	if err != nil || len(hits) < 2 {
		t.Fatalf("search %v %+v", err, hits)
	}
	if hits[0].Session != "box/pi/sess-both" {
		t.Fatalf("row matching both terms did not rank first: %+v", hits)
	}
}

func TestPruneOldSessions(t *testing.T) {
	ctx := context.Background()
	c, _, _ := setup(t)
	index(t, c)
	s, err := store.Open(c.Index)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	q := query.Q{DB: s.DB}

	opts := query.PruneOpts{Filter: query.Filter{Project: "/work/demo-app"}, OlderThan: "2026-02-01"}

	// A dry run reports the same counts but changes nothing.
	opts.DryRun = true
	res, err := q.Prune(ctx, opts)
	if err != nil {
		t.Fatal(err)
	}
	if res.Sessions != 2 || res.Events != 4 || res.Files != 2 || len(res.Paths) != 2 {
		t.Fatalf("dry run = %+v, want 2 sessions, 4 events, 2 files", res)
	}
	if rows, _ := q.Sessions(ctx, query.Filter{}, 10); len(rows) != 3 {
		t.Fatalf("dry run removed rows: %+v", rows)
	}

	opts.DryRun = false
	res, err = q.Prune(ctx, opts)
	if err != nil {
		t.Fatal(err)
	}
	if res.Sessions != 2 || res.Events != 4 || res.Files != 2 {
		t.Fatalf("prune = %+v, want 2 sessions, 4 events, 2 files", res)
	}
	rows, err := q.Sessions(ctx, query.Filter{}, 10)
	if err != nil || len(rows) != 1 || rows[0].ID != "box/pi/sess-c" {
		t.Fatalf("remaining sessions = %+v (%v), want only sess-c", rows, err)
	}
	if h, _ := q.Search(ctx, "parser", query.SearchOpts{}); len(h) != 0 {
		t.Fatalf("pruned events still searchable: %+v", h)
	}
	if h, _ := q.Search(ctx, "unrelated", query.SearchOpts{}); len(h) != 1 {
		t.Fatalf("kept session lost: %+v", h)
	}
	var files int
	if err := s.DB.QueryRow(`SELECT count(*) FROM files`).Scan(&files); err != nil || files != 1 {
		t.Fatalf("files = %d (%v), want 1", files, err)
	}

	// Nothing left for this host, and a missing --older-than is rejected.
	if res, err := q.Prune(ctx, query.PruneOpts{Filter: query.Filter{Host: "other"}, OlderThan: "2026-02-01"}); err != nil || res.Sessions != 0 {
		t.Fatalf("host filter = %+v (%v), want no matches", res, err)
	}
	if _, err := q.Prune(ctx, query.PruneOpts{}); err == nil {
		t.Fatal("missing older-than should fail")
	}
}

// TestSessionRowsCarryModelsAndLastPrompt checks that a session row identifies itself:
// the models it ran and the last thing the user asked, both in the Go row and in SQL.
func TestSessionRowsCarryModelsAndLastPrompt(t *testing.T) {
	ctx := context.Background()
	c, src, _ := setup(t)
	body := line(`{"type":"session","id":"sess-a","timestamp":"2026-01-02T03:04:05.000Z","cwd":"/work/demo-app"}`) +
		line(`{"type":"message","id":"m1","timestamp":"2026-01-02T03:04:06.000Z","message":{"role":"user","content":[{"type":"text","text":"explore the widget"}]}}`) +
		line(`{"type":"message","id":"m2","timestamp":"2026-01-02T03:04:07.000Z","message":{"role":"assistant","model":"demo-model","content":[{"type":"text","text":"found it"}]}}`) +
		line(`{"type":"message","id":"m3","timestamp":"2026-01-02T03:04:08.000Z","message":{"role":"user","content":[{"type":"text","text":"now rename the widget to gadget"}]}}`) +
		line(`{"type":"message","id":"m4","timestamp":"2026-01-02T03:04:09.000Z","message":{"role":"assistant","model":"demo-model-2","content":[{"type":"text","text":"renamed"}]}}`)
	if err := os.WriteFile(filepath.Join(src, "a.jsonl"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	index(t, c)
	q := ro(t, c)

	rows, err := q.Sessions(ctx, query.Filter{Session: "sess-a"}, 10)
	if err != nil || len(rows) != 1 {
		t.Fatalf("sessions %v %+v", err, rows)
	}
	r := rows[0]
	if r.FirstPrompt != "explore the widget" || r.LastPrompt != "now rename the widget to gadget" {
		t.Fatalf("prompts: first=%q last=%q", r.FirstPrompt, r.LastPrompt)
	}
	if strings.Join(r.Models, ",") != "demo-model,demo-model-2" {
		t.Fatalf("models = %v", r.Models)
	}

	res, err := q.SQL(ctx, `SELECT models, last_prompt FROM sessions WHERE native_id='sess-a'`, 10)
	if err != nil || len(res.Rows) != 1 {
		t.Fatalf("sql %v %+v", err, res)
	}
	if res.Rows[0][0] != "demo-model,demo-model-2" || res.Rows[0][1] != "now rename the widget to gadget" {
		t.Fatalf("sql row = %v", res.Rows[0])
	}
}
