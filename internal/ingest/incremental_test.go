package ingest_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/sfrieds3/silt/internal/config"
	"github.com/sfrieds3/silt/internal/ingest"
	"github.com/sfrieds3/silt/internal/store"
)

func line(s string) string { return s + "\n" }

func appendTo(t *testing.T, path, body string) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(body); err != nil {
		f.Close()
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
}

func openIndex(t *testing.T, c *config.Config) *store.Store {
	t.Helper()
	s, err := store.Open(c.Index)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func runIndex(t *testing.T, c *config.Config) ingest.Stats {
	t.Helper()
	s := openIndex(t, c)
	ix := &ingest.Indexer{Store: s, Redact: ingest.NewRedactor(nil)}
	return ix.Run(context.Background(), ingest.Targets(c))
}

func count(t *testing.T, s *store.Store, q string, args ...any) int {
	t.Helper()
	var n int
	if err := s.DB.QueryRow(q, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func textBySeq(t *testing.T, s *store.Store) map[int]string {
	t.Helper()
	rows, err := s.DB.Query(`SELECT seq, text FROM events`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	out := map[int]string{}
	for rows.Next() {
		var seq int
		var text string
		if err := rows.Scan(&seq, &text); err != nil {
			t.Fatal(err)
		}
		out[seq] = text
	}
	return out
}

// TestIncrementalAppend indexes a transcript, appends complete and partial lines, and checks
// that re-indexing adds only the new events, keeps the old ones, merges session metadata, and
// picks up a partial line once it is completed.
func TestIncrementalAppend(t *testing.T) {
	root := t.TempDir()
	src := filepath.Join(root, "sessions")
	if err := os.MkdirAll(src, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(src, "s1.jsonl")
	initial := line(`{"type":"session","id":"sess-1","timestamp":"2026-01-02T03:04:05.000Z","cwd":"/work/demo-app"}`) +
		line(`{"type":"message","id":"m1","timestamp":"2026-01-02T03:04:06.000Z","message":{"role":"user","content":[{"type":"text","text":"first prompt"}]}}`) +
		line(`{"type":"message","id":"m2","timestamp":"2026-01-02T03:04:07.000Z","message":{"role":"assistant","model":"demo-model","content":[{"type":"text","text":"first answer"}]}}`)
	if err := os.WriteFile(path, []byte(initial), 0o600); err != nil {
		t.Fatal(err)
	}
	c := &config.Config{Host: "box", Index: filepath.Join(root, "index.db"),
		Sources: []config.Source{{Name: "pi", Adapter: "pi", Root: src, Include: []string{"*.jsonl"}}}}

	if st := runIndex(t, c); st.Events != 2 || st.Changed != 1 || len(st.Errors) > 0 {
		t.Fatalf("first index: %+v", st)
	}
	s := openIndex(t, c)
	before := textBySeq(t, s)
	nBefore := count(t, s, `SELECT n_events FROM sessions WHERE native_id='sess-1'`)
	if nBefore != 2 || before[1] != "first prompt" || before[2] != "first answer" {
		t.Fatalf("initial rows: n=%d %+v", nBefore, before)
	}

	// Two complete lines plus an unterminated one that is still being written.
	partial := `{"type":"message","id":"m5","timestamp":"2026-01-02T03:04:10.000Z","message":{"role":"user","content":[{"type":"text","text":"partial line"}]}}`
	appendTo(t, path, line(`{"type":"message","id":"m3","timestamp":"2026-01-02T03:05:00.000Z","message":{"role":"assistant","model":"demo-model-2","content":[{"type":"text","text":"second answer"}]}}`)+
		line(`{"type":"message","id":"m4","timestamp":"2026-01-02T03:06:00.000Z","message":{"role":"user","content":[{"type":"text","text":"third prompt"}]}}`)+
		partial)

	if st := runIndex(t, c); st.Events != 2 || st.Changed != 1 || len(st.Errors) > 0 {
		t.Fatalf("append index: %+v", st)
	}
	after := textBySeq(t, s)
	if len(after) != len(before)+2 {
		t.Fatalf("events after append: %d want %d (%+v)", len(after), len(before)+2, after)
	}
	for seq, text := range before {
		if after[seq] != text {
			t.Fatalf("old event %d changed: %q -> %q", seq, text, after[seq])
		}
	}
	if after[3] != "second answer" || after[4] != "third prompt" {
		t.Fatalf("appended events: %+v", after)
	}
	if n := count(t, s, `SELECT count(*) FROM events WHERE text LIKE '%partial%'`); n != 0 {
		t.Fatalf("partial line indexed: %d", n)
	}
	var models, ended string
	var nEvents int
	if err := s.DB.QueryRow(`SELECT models, ended_at, n_events FROM sessions WHERE native_id='sess-1'`).Scan(&models, &ended, &nEvents); err != nil {
		t.Fatal(err)
	}
	if nEvents != 4 || models != "demo-model,demo-model-2" || ended != "2026-01-02T03:06:00.000Z" {
		t.Fatalf("merged session: models=%q ended=%q n=%d", models, ended, nEvents)
	}

	// Completing the partial line makes it a complete line that the next run consumes.
	appendTo(t, path, "\n")
	if st := runIndex(t, c); st.Events != 1 || len(st.Errors) > 0 {
		t.Fatalf("complete partial: %+v", st)
	}
	final := textBySeq(t, s)
	if final[5] != "partial line" {
		t.Fatalf("completed partial missing: %+v", final)
	}
	if n := count(t, s, `SELECT count(*) FROM events`); n != 5 || n != count(t, s, `SELECT count(DISTINCT seq) FROM events`) {
		t.Fatalf("duplicate or missing events: %d", n)
	}

	// A shrunk file cannot be appended to, so it falls back to a full re-parse.
	if err := os.WriteFile(path, []byte(initial), 0o600); err != nil {
		t.Fatal(err)
	}
	if st := runIndex(t, c); st.Events != 2 || len(st.Errors) > 0 {
		t.Fatalf("shrink fallback: %+v", st)
	}
	s = openIndex(t, c)
	if n := count(t, s, `SELECT count(*) FROM events`); n != 2 {
		t.Fatalf("events after shrink: %d want 2", n)
	}
	if n := count(t, s, `SELECT n_events FROM sessions WHERE native_id='sess-1'`); n != 2 {
		t.Fatalf("n_events after shrink: %d", n)
	}
	if n := count(t, s, `SELECT count(*) FROM sessions`); n != 1 {
		t.Fatalf("sessions after shrink: %d", n)
	}
}

// A generic file with real per-record session ids must still be able to append a brand-new
// session to a file that already holds one.
func TestIncrementalAppendNewSession(t *testing.T) {
	root := t.TempDir()
	src := filepath.Join(root, "logs")
	if err := os.MkdirAll(src, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(src, "a.jsonl")
	if err := os.WriteFile(path, []byte(line(`{"session":"s1","role":"user","text":"alpha"}`)), 0o600); err != nil {
		t.Fatal(err)
	}
	c := &config.Config{Host: "box", Index: filepath.Join(root, "index.db"),
		Sources: []config.Source{{Name: "demo", Adapter: "generic-jsonl", Root: src, Include: []string{"*.jsonl"}}}}
	if st := runIndex(t, c); st.Events != 1 {
		t.Fatalf("first index: %+v", st)
	}
	appendTo(t, path, line(`{"session":"s2","role":"user","text":"beta"}`))
	if st := runIndex(t, c); st.Events != 1 || len(st.Errors) > 0 {
		t.Fatalf("append index: %+v", st)
	}
	s := openIndex(t, c)
	if n := count(t, s, `SELECT count(*) FROM sessions`); n != 2 {
		t.Fatalf("sessions: %d want 2", n)
	}
	if n := count(t, s, `SELECT count(*) FROM events WHERE text IN ('alpha','beta')`); n != 2 {
		t.Fatalf("events lost: %d", n)
	}
}

func TestOffsetAdvancesPastCompleteLines(t *testing.T) {
	// The stored offset must end at the last complete line, so a later run reads only the tail.
	root := t.TempDir()
	src := filepath.Join(root, "sessions")
	if err := os.MkdirAll(src, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(src, "a.jsonl")
	body := line(`{"type":"session","id":"s","timestamp":"2026-01-02T03:04:05.000Z"}`) +
		line(`{"type":"message","id":"m1","timestamp":"2026-01-02T03:04:06.000Z","message":{"role":"user","content":[{"type":"text","text":"hi"}]}}`)
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	c := &config.Config{Host: "box", Index: filepath.Join(root, "index.db"),
		Sources: []config.Source{{Name: "pi", Adapter: "pi", Root: src, Include: []string{"*.jsonl"}}}}
	runIndex(t, c)
	s := openIndex(t, c)
	var off, size int64
	if err := s.DB.QueryRow(`SELECT offset, size FROM files`).Scan(&off, &size); err != nil {
		t.Fatal(err)
	}
	if off != size || off == 0 {
		t.Fatalf("offset %d size %d", off, size)
	}
}

// TestLastPromptTracksLatestUserMessage checks the sessions.last_prompt cache: a full
// parse records the last real user message, an append only moves it forward when the
// tail carries a newer one, tool results never count, and a full re-parse recomputes it.
func TestLastPromptTracksLatestUserMessage(t *testing.T) {
	root := t.TempDir()
	src := filepath.Join(root, "sessions")
	if err := os.MkdirAll(src, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(src, "s1.jsonl")
	initial := line(`{"type":"session","id":"sess-1","timestamp":"2026-01-02T03:04:05.000Z","cwd":"/work/demo-app"}`) +
		line(`{"type":"message","id":"m1","timestamp":"2026-01-02T03:04:06.000Z","message":{"role":"user","content":[{"type":"text","text":"first prompt"}]}}`) +
		line(`{"type":"message","id":"m2","timestamp":"2026-01-02T03:04:07.000Z","message":{"role":"assistant","model":"demo-model","content":[{"type":"text","text":"first answer"}]}}`)
	if err := os.WriteFile(path, []byte(initial), 0o600); err != nil {
		t.Fatal(err)
	}
	c := &config.Config{Host: "box", Index: filepath.Join(root, "index.db"),
		Sources: []config.Source{{Name: "pi", Adapter: "pi", Root: src, Include: []string{"*.jsonl"}}}}
	lastPrompt := func(s *store.Store) string {
		t.Helper()
		var p string
		if err := s.DB.QueryRow(`SELECT coalesce(last_prompt,'') FROM sessions WHERE native_id='sess-1'`).Scan(&p); err != nil {
			t.Fatal(err)
		}
		return p
	}

	runIndex(t, c)
	s := openIndex(t, c)
	if got := lastPrompt(s); got != "first prompt" {
		t.Fatalf("last_prompt after first index = %q", got)
	}

	// A tail with only an assistant answer, a tool result, and a bash execution (role
	// "user" but kind tool_result) must not move the last prompt.
	appendTo(t, path, line(`{"type":"message","id":"m3","timestamp":"2026-01-02T03:05:00.000Z","message":{"role":"assistant","model":"demo-model-2","content":[{"type":"text","text":"second answer"}]}}`)+
		line(`{"type":"message","id":"m4","timestamp":"2026-01-02T03:05:01.000Z","message":{"role":"toolResult","toolName":"bash","content":[{"type":"text","text":"FAIL"}],"isError":true}}`)+
		line(`{"type":"message","id":"m5","timestamp":"2026-01-02T03:05:02.000Z","message":{"role":"bashExecution","command":"ls","output":"demo"}}`))
	runIndex(t, c)
	if got := lastPrompt(s); got != "first prompt" {
		t.Fatalf("last_prompt after non-user append = %q, want the old prompt", got)
	}

	appendTo(t, path, line(`{"type":"message","id":"m6","timestamp":"2026-01-02T03:06:00.000Z","message":{"role":"user","content":[{"type":"text","text":"second prompt"}]}}`))
	runIndex(t, c)
	if got := lastPrompt(s); got != "second prompt" {
		t.Fatalf("last_prompt after user append = %q", got)
	}

	// A shrunk file is re-parsed from scratch, so the prompt goes back with it.
	if err := os.WriteFile(path, []byte(initial), 0o600); err != nil {
		t.Fatal(err)
	}
	runIndex(t, c)
	s = openIndex(t, c)
	if got := lastPrompt(s); got != "first prompt" {
		t.Fatalf("last_prompt after full re-parse = %q", got)
	}
}
