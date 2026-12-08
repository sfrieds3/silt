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

func writeLog(t *testing.T, dir, name, id, text string) {
	t.Helper()
	body := line(`{"session":"` + id + `","role":"user","text":"` + text + `"}`)
	if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

// runDry opens the index read-only, so a dry run that tries to write fails loudly.
func runDry(t *testing.T, c *config.Config, force bool) ingest.Stats {
	t.Helper()
	s, err := store.OpenReadOnly(c.Index)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ix := &ingest.Indexer{Store: s, Redact: ingest.NewRedactor(nil), DryRun: true, Force: force}
	return ix.Run(context.Background(), ingest.Targets(c))
}

func TestDryRunReportsChangesWithoutWriting(t *testing.T) {
	root := t.TempDir()
	src := filepath.Join(root, "logs")
	if err := os.MkdirAll(src, 0o700); err != nil {
		t.Fatal(err)
	}
	writeLog(t, src, "a.jsonl", "s1", "alpha")
	writeLog(t, src, "b.jsonl", "s2", "beta")
	c := &config.Config{Host: "box", Index: filepath.Join(root, "index.db"),
		Sources: []config.Source{{Name: "demo", Adapter: "generic-jsonl", Root: src, Include: []string{"*.jsonl"}}}}
	if st := runIndex(t, c); st.Changed != 2 || st.Events != 2 {
		t.Fatalf("first index: %+v", st)
	}

	// One file grows, one is new, one disappears.
	appendTo(t, filepath.Join(src, "a.jsonl"), line(`{"session":"s1","role":"user","text":"delta"}`))
	writeLog(t, src, "c.jsonl", "s3", "gamma")
	if err := os.Remove(filepath.Join(src, "b.jsonl")); err != nil {
		t.Fatal(err)
	}

	st := runDry(t, c, false)
	if st.Files != 2 || st.Changed != 2 || st.Removed != 1 || st.Sessions != 0 || st.Events != 0 {
		t.Fatalf("dry run: %+v, want 2 files, 2 changed, 1 removed, nothing parsed", st)
	}

	s := openIndex(t, c)
	if n := count(t, s, `SELECT count(*) FROM files`); n != 2 {
		t.Fatalf("dry run wrote file state: %d rows", n)
	}
	if n := count(t, s, `SELECT count(*) FROM events`); n != 2 {
		t.Fatalf("dry run wrote events: %d", n)
	}
	if n := count(t, s, `SELECT count(*) FROM events WHERE text='delta'`); n != 0 {
		t.Fatalf("dry run indexed the changed file")
	}

	// A forced dry run would re-index every file that is still present.
	if st := runDry(t, c, true); st.Changed != 2 || st.Removed != 1 {
		t.Fatalf("forced dry run: %+v", st)
	}

	// The real pass then applies exactly what the dry runs reported.
	if st := runIndex(t, c); st.Changed != 2 || st.Removed != 1 {
		t.Fatalf("real index: %+v", st)
	}
	s = openIndex(t, c)
	if n := count(t, s, `SELECT count(*) FROM files`); n != 2 {
		t.Fatalf("files after real index: %d want 2", n)
	}
	if n := count(t, s, `SELECT count(*) FROM events WHERE text IN ('delta','gamma')`); n != 2 {
		t.Fatalf("events after real index: %d want 2", n)
	}
}
