package ingest

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sfrieds3/silt/internal/config"
	"github.com/sfrieds3/silt/internal/store"
)

func writeSession(t *testing.T, dir, name, id string) {
	t.Helper()
	body := `{"type":"session","id":"` + id + `","timestamp":"2026-01-02T03:04:05.000Z","cwd":"/work/demo-app"}` + "\n" +
		`{"type":"message","id":"m1","timestamp":"2026-01-02T03:04:06.000Z","message":{"role":"user","content":[{"type":"text","text":"why does the parser panic"}]}}` + "\n"
	if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func setup(t *testing.T, files int) *config.Config {
	t.Helper()
	root := t.TempDir()
	src := filepath.Join(root, "sessions")
	if err := os.MkdirAll(src, 0o700); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < files; i++ {
		writeSession(t, src, string(rune('a'+i))+".jsonl", string(rune('a'+i)))
	}
	return &config.Config{Host: "box", Index: filepath.Join(root, "index.db"),
		Sources: []config.Source{{Name: "pi", Adapter: "pi", Root: src, Include: []string{"*.jsonl"}}}}
}

func runWithProgress(t *testing.T, c *config.Config, now func() time.Time) (Stats, []Progress) {
	t.Helper()
	s, err := store.Open(c.Index)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var got []Progress
	ix := &Indexer{Store: s, Redact: NewRedactor(nil), Progress: func(p Progress) { got = append(got, p) }, now: now}
	return ix.Run(context.Background(), Targets(c)), got
}

func TestRunProgress(t *testing.T) {
	c := setup(t, 3)
	clock := time.Unix(0, 0)
	st, got := runWithProgress(t, c, func() time.Time { clock = clock.Add(time.Second); return clock })

	if st.Files != 3 || st.Changed != 3 || st.Sessions != 3 {
		t.Fatalf("stats = %+v, want 3 files, 3 changed, 3 sessions", st)
	}
	if len(got) < 3 {
		t.Fatalf("got %d progress snapshots, want start, mid-run, and final", len(got))
	}
	first := got[0]
	if first.Done || first.Files != 0 || first.Host != "box" || first.Source != "pi" {
		t.Fatalf("first snapshot = %+v, want a zero start snapshot for box/pi", first)
	}
	last := got[len(got)-1]
	if !last.Done || last.Files != 3 || last.Changed != 3 || last.Sessions != 3 || last.Events != 3 {
		t.Fatalf("final snapshot = %+v, want the completed target totals", last)
	}
	for i, p := range got[1 : len(got)-1] {
		if p.Done {
			t.Fatalf("mid-run snapshot %d marked Done", i+1)
		}
		if p.Files > last.Files || p.Changed > last.Changed {
			t.Fatalf("mid-run snapshot %d = %+v runs ahead of the final one", i+1, p)
		}
	}
}

func TestRunProgressThrottled(t *testing.T) {
	c := setup(t, 3)
	frozen := time.Unix(0, 0)
	_, got := runWithProgress(t, c, func() time.Time { return frozen })

	// A clock that never advances suppresses every mid-run update.
	if len(got) != 2 || got[0].Done || !got[1].Done {
		t.Fatalf("got %d snapshots (%+v), want exactly start and final", len(got), got)
	}
}

func TestMatches(t *testing.T) {
	root := "/src"
	tests := []struct {
		name string
		src  config.Source
		path string
		want bool
	}{
		{"basename include at depth", config.Source{Include: []string{"*.jsonl"}}, "/src/a/b.jsonl", true},
		{"basename include rejects", config.Source{Include: []string{"*.jsonl"}}, "/src/a/b.txt", false},
		{"basename exclude", config.Source{Include: []string{"*.jsonl"}, Exclude: []string{"skip-*"}}, "/src/a/skip-1.jsonl", false},
		{"exclude wins", config.Source{Include: []string{"*.jsonl"}, Exclude: []string{"a/*.jsonl"}}, "/src/a/b.jsonl", false},
		{"anchored include", config.Source{Include: []string{"sub/*.jsonl"}}, "/src/sub/b.jsonl", true},
		{"anchored include is not suffix", config.Source{Include: []string{"sub/*.jsonl"}}, "/src/other/sub/b.jsonl", false},
		{"double star spans dirs", config.Source{Include: []string{"**/*.jsonl"}}, "/src/a/b/c.jsonl", true},
		{"double star matches zero dirs", config.Source{Include: []string{"**/*.jsonl"}}, "/src/c.jsonl", true},
		{"double star exclude", config.Source{Include: []string{"*.jsonl"}, Exclude: []string{"**/private/**"}}, "/src/a/private/b.jsonl", false},
		{"double star exclude at root", config.Source{Include: []string{"*.jsonl"}, Exclude: []string{"**/private/**"}}, "/src/private/b.jsonl", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := matches(tt.src, root, tt.path); got != tt.want {
				t.Fatalf("matches(%v, %q) = %v, want %v", tt.src.Include, tt.path, got, tt.want)
			}
		})
	}
}

func TestIndexerReportsSkippedLinesAndWalkErrors(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("permission errors do not apply as root")
	}
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "a.jsonl"), []byte(`{"session":"s1","role":"user","text":"hello"}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "b.jsonl"), []byte("not json\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	locked := filepath.Join(root, "locked")
	if err := os.Mkdir(locked, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(locked, "c.jsonl"), []byte(`{"session":"s2","text":"hidden"}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(locked, 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(locked, 0o700) })

	s, err := store.Open(filepath.Join(t.TempDir(), "index.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ix := Indexer{Store: s}
	st := ix.Run(context.Background(), []Target{{
		Host:   "h",
		Source: config.Source{Name: "g", Adapter: "generic-jsonl", Root: root, Include: []string{"*.jsonl"}},
		Root:   root,
	}})
	if st.Files != 2 || st.Sessions != 1 {
		t.Fatalf("stats %+v", st)
	}
	errs := strings.Join(st.Errors, "\n")
	if !strings.Contains(errs, "b.jsonl") || !strings.Contains(errs, "malformed") {
		t.Fatalf("missing skipped-line warning: %q", errs)
	}
	if !strings.Contains(errs, locked) {
		t.Fatalf("missing walk error for %s: %q", locked, errs)
	}
}
