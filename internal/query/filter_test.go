package query_test

import (
	"context"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/sfrieds3/silt/internal/config"
	"github.com/sfrieds3/silt/internal/query"
)

func writePiSession(t *testing.T, dir, name, id, cwd, branch, model string, entries ...string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	body := line(`{"type":"session","id":"` + id + `","timestamp":"2026-01-02T03:04:05.000Z","cwd":"` + cwd + `"}`)
	if model != "" {
		body += line(`{"type":"model_change","id":"mc","timestamp":"2026-01-02T03:04:05.500Z","provider":"example","modelId":"` + model + `"}`)
	}
	if branch != "" {
		body += line(`{"type":"custom","customType":"worktree-selection","timestamp":"2026-01-02T03:04:05.600Z","data":{"branchLabel":"` + branch + `"}}`)
	}
	body += strings.Join(entries, "")
	if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestFilterFields(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	src := filepath.Join(root, "sessions")
	msg := func(id, role, text string) string {
		return line(`{"type":"message","id":"` + id + `","timestamp":"2026-01-02T03:04:06.000Z","message":{"role":"` + role + `","content":[{"type":"text","text":"` + text + `"}]}}`)
	}
	toolCall := func(id, name, arg string) string {
		return line(`{"type":"message","id":"` + id + `","timestamp":"2026-01-02T03:04:07.000Z","message":{"role":"assistant","content":[{"type":"toolCall","id":"t1","name":"` + name + `","arguments":{"command":"` + arg + `"}}]}}`)
	}
	toolResult := func(id, name, text string) string {
		return line(`{"type":"message","id":"` + id + `","timestamp":"2026-01-02T03:04:08.000Z","message":{"role":"toolResult","toolCallId":"t1","toolName":"` + name + `","content":[{"type":"text","text":"` + text + `"}]}}`)
	}
	writePiSession(t, src, "a.jsonl", "sess-a", "/work/demo-app", "feat/alpha", "demo-model",
		msg("a1", "user", "shared keyword alpha"), toolCall("a2", "bash", "shared keyword alpha"), toolResult("a3", "bash", "shared keyword alpha output"))
	writePiSession(t, filepath.Join(src, "wt"), "b.jsonl", "sess-b", "/work/demo-app/.worktrees/feat-x", "feat/beta", "other-model",
		msg("b1", "user", "shared keyword beta"), toolCall("b2", "edit", "shared keyword beta"), toolResult("b3", "edit", "shared keyword beta edited"))
	writePiSession(t, src, "c.jsonl", "sess-c", "/work/other", "feat/alpha", "demo-model",
		msg("c1", "user", "shared keyword gamma"), toolCall("c2", "bash", "shared keyword gamma"), toolResult("c3", "bash", "shared keyword gamma output"))
	c := &config.Config{Host: "box", Index: filepath.Join(root, "index.db"),
		Sources: []config.Source{{Name: "pi", Adapter: "pi", Root: src, Include: []string{"*.jsonl"}}}}
	index(t, c)
	q := ro(t, c)

	sessionNames := func(rows []query.SessionRow) []string {
		var out []string
		for _, r := range rows {
			out = append(out, strings.TrimPrefix(r.ID, "box/pi/"))
		}
		sort.Strings(out)
		return out
	}
	wantSessions := func(rows []query.SessionRow, want ...string) {
		t.Helper()
		sort.Strings(want)
		if got := sessionNames(rows); strings.Join(got, ",") != strings.Join(want, ",") {
			t.Fatalf("sessions = %v, want %v", got, want)
		}
	}
	// Search collapses near-duplicates per session, so each session appears once;
	// the duplicates count still shows how many matching events it stands for.
	wantHits := func(hits []query.Hit, want map[string]int) {
		t.Helper()
		got := map[string]int{}
		for _, h := range hits {
			got[strings.TrimPrefix(h.Session, "box/pi/")] = h.Duplicates
		}
		if len(got) != len(want) {
			t.Fatalf("hit sessions = %v, want %v", got, want)
		}
		for session, dups := range want {
			if got[session] != dups {
				t.Fatalf("hit sessions = %v, want %v", got, want)
			}
		}
	}

	rows, err := q.Sessions(ctx, query.Filter{Cwd: "/work/demo-app"}, 10)
	if err != nil {
		t.Fatal(err)
	}
	wantSessions(rows, "sess-a")
	rows, _ = q.Sessions(ctx, query.Filter{Branch: "feat/alpha"}, 10)
	wantSessions(rows, "sess-a", "sess-c")
	rows, _ = q.Sessions(ctx, query.Filter{Model: "demo-model"}, 10)
	wantSessions(rows, "sess-a", "sess-c")
	rows, _ = q.Sessions(ctx, query.Filter{Tool: "edit"}, 10)
	wantSessions(rows, "sess-b")

	hits, err := q.Search(ctx, "shared keyword", query.SearchOpts{Filter: query.Filter{Tool: "bash"}})
	if err != nil || len(hits) == 0 {
		t.Fatalf("search tool filter: %v %+v", err, hits)
	}
	for _, h := range hits {
		if h.Tool != "bash" {
			t.Fatalf("tool filter leaked %q", h.Tool)
		}
	}
	wantHits(hits, map[string]int{"sess-a": 1, "sess-c": 1})
	hits, _ = q.Search(ctx, "shared keyword", query.SearchOpts{Filter: query.Filter{Model: "other-model"}})
	wantHits(hits, map[string]int{"sess-b": 2})
	hits, _ = q.Search(ctx, "shared keyword", query.SearchOpts{Filter: query.Filter{Branch: "feat/alpha"}})
	wantHits(hits, map[string]int{"sess-a": 2, "sess-c": 2})
	hits, _ = q.Search(ctx, "shared keyword", query.SearchOpts{Filter: query.Filter{Cwd: "/work/other"}})
	wantHits(hits, map[string]int{"sess-c": 2})

	hits, err = q.Grep(ctx, "keyword", query.GrepOpts{Filter: query.Filter{Tool: "edit"}})
	if err != nil || len(hits) == 0 {
		t.Fatalf("grep tool filter: %v %+v", err, hits)
	}
	for _, h := range hits {
		if !strings.HasPrefix(h.Session, "box/pi/sess-b") || h.Tool != "edit" {
			t.Fatalf("grep tool filter leaked %+v", h)
		}
	}
}
