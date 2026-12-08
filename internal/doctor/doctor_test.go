package doctor

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sfrieds3/silt/internal/config"
	"github.com/sfrieds3/silt/internal/ingest"
	"github.com/sfrieds3/silt/internal/store"
)

func requireOK(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	requireOK(t, os.WriteFile(path, []byte(content), 0o600))
}

func wantCheck(t *testing.T, checks []Check, name, status string, details ...string) {
	t.Helper()
	for _, c := range checks {
		if c.Name != name {
			continue
		}
		if c.Status != status {
			t.Fatalf("%s = %+v, want %s", name, c, status)
		}
		for _, detail := range details {
			if !strings.Contains(c.Detail, detail) {
				t.Errorf("%s detail = %q, want %q", name, c.Detail, detail)
			}
		}
		return
	}
	t.Fatalf("missing %q in %+v", name, checks)
}

func TestIndexChecks(t *testing.T) {
	ctx := t.Context()
	root := t.TempDir()
	index := filepath.Join(root, "index.db")
	checks := checkIndex(ctx, index, nil)
	wantCheck(t, checks, "lock", Pass)
	wantCheck(t, checks, "schema", Fail, "run `silt index`")
	for _, path := range []string{index, index + ".lock"} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatalf("doctor created %s: %v", path, err)
		}
	}

	s, err := store.Open(index)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	t.Run("held then unlocked", func(t *testing.T) {
		unlock, err := store.Lock(index, false)
		if err != nil {
			t.Fatal(err)
		}
		checks := checkIndex(ctx, index, nil)
		unlock()
		wantCheck(t, checks, "lock", Fail, "another silt process is indexing")
		wantCheck(t, checks, "schema", Pass)
		wantCheck(t, checks, "events_fts", Skip)
		wantCheck(t, checkIndex(ctx, index, nil), "lock", Pass)
	})
	t.Run("incompatible schema is not migrated", func(t *testing.T) {
		if _, err := s.DB.Exec(`UPDATE meta SET value='999' WHERE key='schema_version'`); err != nil {
			t.Fatal(err)
		}
		wantCheck(t, checkIndex(ctx, index, nil), "schema", Fail, "999", "expected")
		var version string
		if err := s.DB.QueryRow(`SELECT value FROM meta WHERE key='schema_version'`).Scan(&version); err != nil || version != "999" {
			t.Fatalf("schema version = %q, err = %v", version, err)
		}
	})
}

func TestFilesAndFTS(t *testing.T) {
	ctx := t.Context()
	root := t.TempDir()
	index := filepath.Join(root, "index ?#%.db")
	sessions := filepath.Join(root, "sessions")
	requireOK(t, os.MkdirAll(sessions, 0o700))
	const entry = `{"session":"demo","role":"user","text":"hello there"}` + "\n"
	a, b := filepath.Join(sessions, "a.jsonl"), filepath.Join(sessions, "b.jsonl")
	writeFile(t, a, entry)
	writeFile(t, b, entry)
	writeFile(t, filepath.Join(sessions, "excluded.jsonl"), entry)
	c := &config.Config{Host: "demo", Sources: []config.Source{
		{Name: "logs", Adapter: "generic-jsonl", Root: sessions, Include: []string{"*.jsonl"}, Exclude: []string{"excluded.jsonl"}},
	}}
	targets := ingest.Targets(c)
	s, err := store.Open(index)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ix := ingest.Indexer{Store: s}
	if st := ix.Run(ctx, targets); st.Files != 2 || st.Events != 2 || len(st.Errors) > 0 {
		t.Fatalf("index: %+v", st)
	}
	// A command source has a virtual record, not a transcript on disk.
	if _, err := s.DB.Exec(`INSERT INTO files(host, source, path, size, mtime, indexed_at) VALUES('demo','commands','command:commands',0,0,'')`); err != nil {
		t.Fatal(err)
	}
	c.Sources = append(c.Sources, config.Source{Name: "commands", Adapter: "command", Command: []string{"demo-export"}})
	targets = ingest.Targets(c)
	checks := checkIndex(ctx, index, targets)
	wantCheck(t, checks, "events_fts", Pass)
	wantCheck(t, checks, "files", Pass, "1 command source(s) not run")

	writeFile(t, a, entry+entry)
	requireOK(t, os.Remove(b))
	writeFile(t, filepath.Join(sessions, "c.jsonl"), entry)
	wantCheck(t, checkIndex(ctx, index, targets), "files", Fail, `a.jsonl" changed`, `b.jsonl" is missing`, `c.jsonl" is not indexed`)

	// The structural FTS check alone would pass after this change, which bypasses
	// the index's insert/delete triggers. The external-content check must fail.
	if _, err := s.DB.Exec(`UPDATE events SET text='different searchable words'`); err != nil {
		t.Fatal(err)
	}
	wantCheck(t, checkIndex(ctx, index, targets), "events_fts", Fail, "malformed")
}

func TestMirror(t *testing.T) {
	mirror := filepath.Join(t.TempDir(), "mirror")
	c := &config.Config{Mirror: mirror, Remotes: []config.Remote{{Name: "box", Sources: []config.Source{
		{Name: "logs"}, {Name: "optional", Optional: true}, {Name: "disabled", Disable: true},
	}}}}
	check := func(status string, detail ...string) {
		wantCheck(t, []Check{checkMirror(c)}, "mirror", status, detail...)
	}
	check(Fail, "silt sync --remote box")
	logs := filepath.Join(mirror, "box", "logs")
	requireOK(t, os.MkdirAll(logs, 0o700))
	writeFile(t, filepath.Join(logs, "archived.jsonl"), "")
	check(Pass)
	requireOK(t, os.MkdirAll(filepath.Join(mirror, "box", "disabled"), 0o700))
	requireOK(t, os.MkdirAll(filepath.Join(mirror, "retired", "logs"), 0o700))
	check(Fail, "disabled", "source not enabled", "retired", "remote not enabled")
}

func TestTrackerConfig(t *testing.T) {
	path := filepath.Join(t.TempDir(), ".tdo", "config.json")
	requireOK(t, os.MkdirAll(filepath.Dir(path), 0o700))
	check := func(status string, detail string) {
		wantCheck(t, []Check{checkTrackerConfig(path)}, "tracker", status, detail)
	}
	check(Skip, "no .tdo/config.json")
	writeFile(t, path, `{"tracker":`)
	check(Fail, "unexpected end")
	writeFile(t, path, `{"tracker":[]}`)
	check(Fail, "must be an object")
	writeFile(t, path, `{"tracker":{"provider":"unknown"}}`)
	check(Fail, "unsupported tracker provider")
	writeFile(t, path, `{"tracker":{"repo":"demo"}}`)
	check(Fail, "OWNER/REPO")
	writeFile(t, path, `{"tracker":{"repo":"demo/demo-app","mode":"manual"}}`)
	check(Pass, "looks valid")
}

func TestInvalidSiltConfig(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	writeFile(t, path, `[[source]`)
	c, err := config.Load(path)
	checks := Run(context.Background(), c, err)
	wantCheck(t, checks, "config", Fail, path)
	wantCheck(t, checks, "schema", Skip)
}

func TestConfigCheck(t *testing.T) {
	dir := t.TempDir()
	missing := filepath.Join(dir, "missing")
	c := &config.Config{Sources: []config.Source{
		{Name: "present", Adapter: "pi", Root: dir},
		{Name: "gone", Adapter: "pi", Root: missing},
		{Name: "off", Adapter: "pi", Root: missing, Disable: true},
		{Name: "exporter", Adapter: "command", Command: []string{"silt-test-no-such-binary"}},
	}}
	check := checkConfig(c)
	wantCheck(t, []Check{check}, "config", Fail, "source gone", "source exporter", "silt-test-no-such-binary")
	if strings.Contains(check.Detail, "source off") {
		t.Errorf("disabled source reported: %q", check.Detail)
	}
	c.Sources = c.Sources[:1]
	wantCheck(t, []Check{checkConfig(c)}, "config", Pass, "built-in defaults")
}
