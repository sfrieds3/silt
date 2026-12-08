package ingest

import (
	"context"
	"os"
	"path/filepath"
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
