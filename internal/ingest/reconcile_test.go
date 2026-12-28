package ingest_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/sfrieds3/silt/internal/config"
	"github.com/sfrieds3/silt/internal/ingest"
)

const demoID = "box/pi/demo"

func demoTranscript(prompts ...string) string {
	body := line(`{"type":"session","id":"demo","cwd":"/work/demo-app","timestamp":"2026-01-02T03:00:00Z"}`)
	for _, p := range prompts {
		body += line(`{"type":"message","timestamp":"2026-01-02T03:00:01Z","message":{"role":"user","content":"` + p + `"}}`)
	}
	return body
}

func demoConfig(t *testing.T) (*config.Config, string) {
	t.Helper()
	root := t.TempDir()
	return &config.Config{Host: "box", Index: filepath.Join(t.TempDir(), "index.db"),
		Sources: []config.Source{{Name: "pi", Adapter: "pi", Root: root, Include: []string{"*.jsonl"}}}}, root
}

func put(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

// wantOnly asserts the index holds exactly the demo session, read from path, with n events.
func wantOnly(t *testing.T, c *config.Config, path string, n int) {
	t.Helper()
	s := openIndex(t, c)
	var id, file string
	var events int
	if err := s.DB.QueryRow(`SELECT id, file, n_events FROM sessions`).Scan(&id, &file, &events); err != nil {
		t.Fatal(err)
	}
	if got := count(t, s, `SELECT count(*) FROM sessions`); got != 1 || id != demoID || file != path || events != n {
		t.Fatalf("sessions=%d id=%s file=%s events=%d, want 1 %s %s %d", got, id, file, events, demoID, path, n)
	}
	if got := count(t, s, `SELECT count(*) FROM events`); got != n {
		t.Fatalf("events=%d, want %d", got, n)
	}
}

func TestMovedTranscriptKeepsItsSession(t *testing.T) {
	// Both directory orders, since the walk is lexical.
	for _, dirs := range [][2]string{{"a", "z"}, {"z", "a"}} {
		c, root := demoConfig(t)
		old, moved := filepath.Join(root, dirs[0], "s.jsonl"), filepath.Join(root, dirs[1], "s.jsonl")
		put(t, old, demoTranscript("one"))
		runIndex(t, c)
		if err := os.MkdirAll(filepath.Dir(moved), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(old, moved); err != nil {
			t.Fatal(err)
		}
		st := runIndex(t, c)
		if st.Moved != 1 || st.Removed != 0 || st.Duplicates != 0 {
			t.Fatalf("stats=%+v", st)
		}
		wantOnly(t, c, moved, 1)
	}
}

func TestMovedTranscriptWithNewCwdAndMoreEvents(t *testing.T) {
	c, root := demoConfig(t)
	old, moved := filepath.Join(root, "a", "s.jsonl"), filepath.Join(root, "b", "s.jsonl")
	put(t, old, demoTranscript("one"))
	runIndex(t, c)
	if err := os.Remove(old); err != nil {
		t.Fatal(err)
	}
	put(t, moved, line(`{"type":"session","id":"demo","cwd":"/work/elsewhere/demo-app","timestamp":"2026-01-02T03:00:00Z"}`)+
		line(`{"type":"message","timestamp":"2026-01-02T03:00:01Z","message":{"role":"user","content":"one"}}`)+
		line(`{"type":"message","timestamp":"2026-01-02T03:00:01Z","message":{"role":"user","content":"two"}}`))
	if st := runIndex(t, c); st.Moved != 1 {
		t.Fatalf("stats=%+v", st)
	}
	wantOnly(t, c, moved, 2)
}

func TestCopiedTranscriptIsIndexedOnce(t *testing.T) {
	for _, dirs := range [][2]string{{"a", "z"}, {"z", "a"}} {
		c, root := demoConfig(t)
		old, copied := filepath.Join(root, dirs[0], "s.jsonl"), filepath.Join(root, dirs[1], "s.jsonl")
		put(t, old, demoTranscript("one"))
		runIndex(t, c)
		put(t, copied, demoTranscript("one"))
		if st := runIndex(t, c); st.Duplicates != 1 {
			t.Fatalf("stats=%+v", st)
		}
		wantOnly(t, c, copied, 1)
		// Settled: nothing is parsed again.
		if st := runIndex(t, c); st.Changed != 0 || st.Duplicates != 0 {
			t.Fatalf("second pass stats=%+v", st)
		}
		s := openIndex(t, c)
		force := &ingest.Indexer{Store: s, Redact: ingest.NewRedactor(nil), Force: true}
		force.Run(context.Background(), ingest.Targets(c))
		wantOnly(t, c, copied, 1)

		// The older copy is resumed and grows past the indexed one.
		appendTo(t, old, line(`{"type":"message","timestamp":"2026-01-02T03:00:02Z","message":{"role":"user","content":"two"}}`))
		runIndex(t, c)
		wantOnly(t, c, old, 2)

		// Removing the indexed copy brings the other one back.
		if err := os.Remove(old); err != nil {
			t.Fatal(err)
		}
		runIndex(t, c)
		wantOnly(t, c, copied, 1)
	}
}

func TestForceCollapsesIndependentCopies(t *testing.T) {
	c, root := demoConfig(t)
	put(t, filepath.Join(root, "a", "s.jsonl"), demoTranscript("one"))
	put(t, filepath.Join(root, "b", "s.jsonl"), demoTranscript("one", "two"))
	runIndex(t, c)
	wantOnly(t, c, filepath.Join(root, "b", "s.jsonl"), 2)
}

func TestSharedSessionIDWithOtherContentOrNameStaysSeparate(t *testing.T) {
	c, root := demoConfig(t)
	put(t, filepath.Join(root, "a", "s.jsonl"), demoTranscript("one", "two"))
	put(t, filepath.Join(root, "b", "s.jsonl"), demoTranscript("one", "other"))
	put(t, filepath.Join(root, "c", "renamed.jsonl"), demoTranscript("one", "two"))
	st := runIndex(t, c)
	if got := count(t, openIndex(t, c), `SELECT count(*) FROM sessions`); got != 3 || st.Duplicates != 0 || st.Moved != 0 {
		t.Fatalf("sessions=%d stats=%+v", got, st)
	}
}
