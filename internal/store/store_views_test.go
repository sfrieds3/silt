package store_test

import (
	"path/filepath"
	"testing"

	"github.com/sfrieds3/silt/internal/store"
)

func TestConvenienceViews(t *testing.T) {
	s, err := store.Open(filepath.Join(t.TempDir(), "index.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := s.DB.Exec(q, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO files(host, source, path, size, mtime, indexed_at) VALUES('box','pi','/demo.jsonl',1,1,'2026-01-01')`)
	exec(`INSERT INTO sessions(id, host, source, native_id, file_id, file, kind, project, branch, title, cwd, ended_at, n_events)
		VALUES('box/pi/demo','box','pi','demo',1,'/demo.jsonl','main','/work/demo','main','Demo session','/work/demo','2026-01-02T00:00:00Z',5)`)
	events := []struct {
		seq        int
		kind, role string
		tool, text string
	}{
		{1, "message", "user", "", "please fix the parser"},
		{2, "message", "assistant", "", "on it"},
		{3, "tool_call", "assistant", "edit", "→ edit: parser.go"},
		{4, "tool_call", "assistant", "bash", "→ bash: go test ./..."},
		{5, "tool_result", "tool", "bash", "[error] test failed"},
	}
	for _, e := range events {
		exec(`INSERT INTO events(session_id, seq, kind, role, tool, text, off, len) VALUES('box/pi/demo',?,?,?,?,?,0,1)`,
			e.seq, e.kind, e.role, e.tool, e.text)
	}

	for view, want := range map[string]int{
		"v_user_messages":      1,
		"v_assistant_messages": 1,
		"v_tool_calls":         2,
		"v_tool_results":       1,
		"v_edits":              1,
		"v_files":              1,
	} {
		var n int
		if err := s.DB.QueryRow(`SELECT count(*) FROM ` + view).Scan(&n); err != nil {
			t.Errorf("%s: %v", view, err)
			continue
		}
		if n != want {
			t.Errorf("%s: %d rows, want %d", view, n, want)
		}
	}

	var project string
	if err := s.DB.QueryRow(`SELECT project FROM v_user_messages`).Scan(&project); err != nil || project != "/work/demo" {
		t.Fatalf("v_user_messages project = %q, %v", project, err)
	}
	var sessions, eventCount int
	if err := s.DB.QueryRow(`SELECT sessions, events FROM v_files`).Scan(&sessions, &eventCount); err != nil {
		t.Fatal(err)
	}
	if sessions != 1 || eventCount != 5 {
		t.Fatalf("v_files = %d sessions, %d events; want 1 and 5", sessions, eventCount)
	}
}
