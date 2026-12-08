package query_test

import (
	"context"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/sfrieds3/silt/internal/config"
	"github.com/sfrieds3/silt/internal/ingest"
	"github.com/sfrieds3/silt/internal/pricing"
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

func TestCost(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	src := filepath.Join(root, "sessions")
	if err := os.MkdirAll(src, 0o700); err != nil {
		t.Fatal(err)
	}
	// cost is the provider-reported total; the rest is a model call's token buckets.
	write := func(name, id, cwd, model string, in, out, cacheRead, cacheWrite int64, cost string) {
		t.Helper()
		body := line(`{"type":"session","id":"`+id+`","timestamp":"2026-01-02T03:04:05.000Z","cwd":"`+cwd+`"}`) +
			line(`{"type":"message","id":"a1","timestamp":"2026-01-02T03:04:06.000Z","message":{"role":"assistant","model":"`+model+`","content":[{"type":"text","text":"answer"}],"usage":{"input":`+itoa(in)+`,"output":`+itoa(out)+`,"cacheRead":`+itoa(cacheRead)+`,"cacheWrite":`+itoa(cacheWrite)+cost+`}}}`)
		if err := os.WriteFile(filepath.Join(src, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("a.jsonl", "sess-a", "/work/demo-app", "demo-model", 1000, 100, 200, 0, `,"cost":{"total":0.05}`)
	write("b.jsonl", "sess-b", "/work/demo-app", "other-model", 2000, 200, 0, 0, "")
	write("c.jsonl", "sess-c", "/work/other", "demo-model", 100, 10, 0, 0, `,"cost":{"total":0.01}`)
	c := &config.Config{Host: "box", Index: filepath.Join(root, "index.db"),
		Pricing: []pricing.Rate{{Model: "demo-model", Input: 1000}, {Model: "other-model", Input: 1, Output: 2}},
		Sources: []config.Source{{Name: "pi", Adapter: "pi", Root: src, Include: []string{"*.jsonl"}}}}
	index(t, c)
	q := ro(t, c)

	rows, err := q.Cost(ctx, query.CostOpts{Rates: c.Pricing})
	if err != nil || len(rows) != 3 {
		t.Fatalf("by session: %v %+v", err, rows)
	}
	// Recorded cost wins over the (deliberately huge) demo-model rate, so a.jsonl is 0.05.
	if rows[0].Group != "box/pi/sess-a" || !closeTo(rows[0].CostUSD, 0.05) || rows[0].Total != 1300 || rows[0].Models != "demo-model" {
		t.Fatalf("first session: %+v", rows[0])
	}
	if !closeTo(rows[1].CostUSD, 0.01) || rows[1].Group != "box/pi/sess-c" {
		t.Fatalf("second session: %+v", rows[1])
	}
	if !closeTo(rows[2].CostUSD, 0.0024) {
		t.Fatalf("estimated session: %+v", rows[2])
	}

	byProject, err := q.Cost(ctx, query.CostOpts{By: "project", Rates: c.Pricing})
	if err != nil || len(byProject) != 2 {
		t.Fatalf("by project: %v %+v", err, byProject)
	}
	if byProject[0].Group != "/work/demo-app" || !closeTo(byProject[0].CostUSD, 0.0524) || byProject[0].Sessions != 2 {
		t.Fatalf("demo project: %+v", byProject[0])
	}

	byModel, err := q.Cost(ctx, query.CostOpts{By: "model", Rates: c.Pricing})
	if err != nil || len(byModel) != 2 {
		t.Fatalf("by model: %v %+v", err, byModel)
	}
	if byModel[0].Group != "demo-model" || !closeTo(byModel[0].CostUSD, 0.06) {
		t.Fatalf("demo model: %+v", byModel[0])
	}

	filtered, err := q.Cost(ctx, query.CostOpts{Filter: query.Filter{Project: "/work/other"}, Rates: c.Pricing})
	if err != nil || len(filtered) != 1 || filtered[0].Group != "box/pi/sess-c" {
		t.Fatalf("filtered: %v %+v", err, filtered)
	}
	if _, err := q.Cost(ctx, query.CostOpts{By: "bogus"}); err == nil {
		t.Fatal("bad group accepted")
	}
}

func itoa(n int64) string { return strconv.FormatInt(n, 10) }

func closeTo(a, b float64) bool { return math.Abs(a-b) < 1e-9 }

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

// Search orders hits purely by bm25 score (best match first); it applies no recency
// boost, and Grep leaves Score zero.
func TestSearchRanksByBM25Score(t *testing.T) {
	ctx := context.Background()
	c, _, _ := setup(t)
	index(t, c)
	q := ro(t, c)

	hits, err := q.Search(ctx, "parser", query.SearchOpts{Limit: 20})
	if err != nil || len(hits) < 2 {
		t.Fatalf("want several hits to compare ranks: %v %+v", err, hits)
	}
	if hits[0].Score == 0 {
		t.Fatal("search did not populate bm25 scores")
	}
	for i := 1; i < len(hits); i++ {
		if hits[i].Score < hits[i-1].Score {
			t.Fatalf("hits are not in bm25 order: %v then %v", hits[i-1].Score, hits[i].Score)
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
