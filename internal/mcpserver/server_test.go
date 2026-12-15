package mcpserver_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/sfrieds3/silt/internal/config"
	"github.com/sfrieds3/silt/internal/ingest"
	"github.com/sfrieds3/silt/internal/mcpserver"
	"github.com/sfrieds3/silt/internal/query"
	"github.com/sfrieds3/silt/internal/store"
)

func line(s string) string { return s + "\n" }

// indexed builds a small index from one generic fixture transcript and returns a
// read-only query handle plus a connected in-memory MCP client session.
func connect(t *testing.T) *mcp.ClientSession {
	t.Helper()
	root := t.TempDir()
	src := filepath.Join(root, "sessions")
	if err := os.MkdirAll(src, 0o700); err != nil {
		t.Fatal(err)
	}
	body := line(`{"type":"session","id":"sess-a","timestamp":"2026-01-02T03:04:05.000Z","cwd":"/work/demo-app"}`) +
		line(`{"type":"message","id":"m1","timestamp":"2026-01-02T03:04:06.000Z","message":{"role":"user","content":[{"type":"text","text":"why does the parser panic"}]}}`) +
		line(`{"type":"message","id":"m2","timestamp":"2026-01-02T03:04:07.000Z","message":{"role":"assistant","content":[{"type":"text","text":"The parser panics on empty input; added a guard."}]}}`)
	if err := os.WriteFile(filepath.Join(src, "a.jsonl"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	c := &config.Config{Host: "box", Index: filepath.Join(root, "index.db"),
		Sources: []config.Source{{Name: "pi", Adapter: "pi", Root: src, Include: []string{"*.jsonl"}}}}

	rw, err := store.Open(c.Index)
	if err != nil {
		t.Fatal(err)
	}
	ix := &ingest.Indexer{Store: rw, Redact: ingest.NewRedactor(nil)}
	if st := ix.Run(context.Background(), ingest.Targets(c)); st.Sessions != 1 || len(st.Errors) > 0 {
		t.Fatalf("index: %+v", st)
	}
	rw.Close()

	ro, err := store.OpenReadOnly(c.Index)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ro.Close() })

	ctx := context.Background()
	srv := mcpserver.New(query.Q{DB: ro.DB}, nil)
	serverT, clientT := mcp.NewInMemoryTransports()
	ss, err := srv.Connect(ctx, serverT, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ss.Close() })
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "test-client", Version: "0"}, nil).Connect(ctx, clientT, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cs.Close() })
	return cs
}

func toolText(t *testing.T, res *mcp.CallToolResult) string {
	t.Helper()
	if res.IsError || len(res.Content) == 0 {
		t.Fatalf("tool error: %+v", res)
	}
	tc, ok := res.Content[0].(*mcp.TextContent)
	if !ok {
		t.Fatalf("content = %T, want text", res.Content[0])
	}
	return tc.Text
}

func TestTools(t *testing.T) {
	ctx := context.Background()
	cs := connect(t)

	tools, err := cs.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	names := map[string]bool{}
	for _, tool := range tools.Tools {
		names[tool.Name] = true
	}
	for _, want := range []string{"silt_search", "silt_grep", "silt_sql", "silt_stats"} {
		if !names[want] {
			t.Errorf("tools/list missing %s", want)
		}
	}

	res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "silt_stats"})
	if err != nil {
		t.Fatal(err)
	}
	text := toolText(t, res)
	for _, want := range []string{`"host"`, `"box"`, `"pi"`, `"sessions"`} {
		if !strings.Contains(text, want) {
			t.Errorf("silt_stats = %s, missing %s", text, want)
		}
	}

	// The raw transcript line stays reachable through silt_sql's raw() function.
	res, err = cs.CallTool(ctx, &mcp.CallToolParams{Name: "silt_sql", Arguments: map[string]any{
		"sql": `SELECT raw(s.file, e.off, e.len) FROM events e JOIN sessions s ON s.id = e.session_id WHERE e.seq = 1 LIMIT 1`,
	}})
	if err != nil {
		t.Fatal(err)
	}
	if text := toolText(t, res); !strings.Contains(text, `{\"type\":\"message\"`) {
		t.Errorf("silt_sql raw() = %s, want the verbatim transcript line", text)
	}
}

// An oversized result comes back as an actionable error, not JSON a client
// would cut mid-document.
func TestToolResultBudget(t *testing.T) {
	ctx := context.Background()
	cs := connect(t)
	res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "silt_sql", Arguments: map[string]any{
		"sql": `WITH RECURSIVE c(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM c WHERE i<50) SELECT hex(zeroblob(1000)) AS x FROM c`,
	}})
	if err != nil {
		t.Fatal(err)
	}
	if !res.IsError {
		t.Fatalf("oversized result did not error: %+v", res)
	}
	text := res.Content[0].(*mcp.TextContent).Text
	for _, want := range []string{"result too large", "narrow it"} {
		if !strings.Contains(text, want) {
			t.Errorf("error = %q, want it to mention %q", text, want)
		}
	}
}

func TestToolOutputIsCompact(t *testing.T) {
	ctx := context.Background()
	cs := connect(t)
	calls := []struct {
		name string
		args any
	}{
		{"silt_stats", nil},
		{"silt_search", map[string]any{"query": "parser"}},
		{"silt_sql", map[string]any{"sql": "SELECT * FROM sessions"}},
	}
	for _, c := range calls {
		res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: c.name, Arguments: c.args})
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		text := toolText(t, res)
		if strings.Contains(text, "\n") {
			t.Errorf("%s output is not compact: %q", c.name, text)
		}
		var v any
		if err := json.Unmarshal([]byte(text), &v); err != nil {
			t.Errorf("%s output is not JSON: %v", c.name, err)
		}
	}
}

func TestResources(t *testing.T) {
	ctx := context.Background()
	cs := connect(t)

	list, err := cs.ListResources(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, r := range list.Resources {
		if r.URI == "silt://sessions" {
			found = true
		}
	}
	if !found {
		t.Errorf("resources/list missing silt://sessions: %+v", list.Resources)
	}

	templates, err := cs.ListResourceTemplates(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	found = false
	for _, rt := range templates.ResourceTemplates {
		if rt.URITemplate == "silt://sessions/{+session}" {
			found = true
		}
	}
	if !found {
		t.Errorf("resources/templates/list missing session template: %+v", templates.ResourceTemplates)
	}

	res, err := cs.ReadResource(ctx, &mcp.ReadResourceParams{URI: "silt://sessions"})
	if err != nil || len(res.Contents) != 1 {
		t.Fatalf("read silt://sessions: %v %+v", err, res)
	}
	if txt := res.Contents[0].Text; !strings.Contains(txt, "box/pi/sess-a") || res.Contents[0].MIMEType != "application/json" {
		t.Errorf("sessions resource = %q mime=%q", txt, res.Contents[0].MIMEType)
	}

	// The template keeps the id's '/' separators (reserved expansion).
	res, err = cs.ReadResource(ctx, &mcp.ReadResourceParams{URI: "silt://sessions/box/pi/sess-a"})
	if err != nil || len(res.Contents) != 1 {
		t.Fatalf("read transcript: %v %+v", err, res)
	}
	txt := res.Contents[0].Text
	for _, want := range []string{"session box/pi/sess-a", "parser panic", "added a guard", "#1"} {
		if !strings.Contains(txt, want) {
			t.Errorf("transcript missing %q:\n%s", want, txt)
		}
	}

	if _, err := cs.ReadResource(ctx, &mcp.ReadResourceParams{URI: "silt://sessions/nope"}); err == nil {
		t.Error("reading an unknown session should fail")
	}
}

func TestPrompts(t *testing.T) {
	ctx := context.Background()
	cs := connect(t)

	list, err := cs.ListPrompts(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	names := map[string]bool{}
	for _, p := range list.Prompts {
		names[p.Name] = true
	}
	for _, want := range []string{"search-read-refine", "session-recap"} {
		if !names[want] {
			t.Errorf("prompts/list missing %s", want)
		}
	}

	res, err := cs.GetPrompt(ctx, &mcp.GetPromptParams{Name: "search-read-refine",
		Arguments: map[string]string{"question": "parser panic", "project": "/work/demo-app", "since": "30d"}})
	if err != nil || len(res.Messages) != 1 {
		t.Fatalf("get prompt: %v %+v", err, res)
	}
	txt := res.Messages[0].Content.(*mcp.TextContent).Text
	for _, want := range []string{"parser panic", "silt_search", "silt_sql", "silt_grep", "silt_stats", `project="/work/demo-app"`, `since="30d"`} {
		if !strings.Contains(txt, want) {
			t.Errorf("search-read-refine prompt missing %q:\n%s", want, txt)
		}
	}

	res, err = cs.GetPrompt(ctx, &mcp.GetPromptParams{Name: "session-recap", Arguments: map[string]string{"session": "sess-a"}})
	if err != nil || len(res.Messages) != 1 {
		t.Fatalf("get session-recap: %v %+v", err, res)
	}
	if txt := res.Messages[0].Content.(*mcp.TextContent).Text; !strings.Contains(txt, `"sess-a"`) {
		t.Errorf("session-recap = %s", txt)
	}

	// Required arguments are enforced before the handler runs.
	if _, err := cs.GetPrompt(ctx, &mcp.GetPromptParams{Name: "search-read-refine"}); err == nil {
		t.Error("missing required argument should fail")
	}
}

// TestToolErrorHints checks that common tool errors carry a concrete next step,
// while errors that are already self-explanatory stay unchanged.
func TestToolErrorHints(t *testing.T) {
	ctx := context.Background()
	cs := connect(t)
	cases := []struct {
		name string
		tool string
		args map[string]any
		want string
	}{
		{"fts syntax", "silt_search", map[string]any{"query": "parser AND (", "raw_fts": true}, "raw_fts=false"},
		{"unknown table", "silt_sql", map[string]any{"sql": "SELECT * FROM nope"}, "silt index"},
		{"write statement", "silt_sql", map[string]any{"sql": "DELETE FROM events"}, "read-only"},
		{"unknown session", "silt_tree", map[string]any{"session": "nope"}, "SELECT id, title"},
		{"bad regexp", "silt_grep", map[string]any{"pattern": "("}, "RE2"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: c.tool, Arguments: c.args})
			if err != nil {
				t.Fatal(err)
			}
			if !res.IsError {
				t.Fatalf("%s %v: expected a tool error, got %+v", c.tool, c.args, res)
			}
			txt := res.Content[0].(*mcp.TextContent).Text
			if !strings.HasPrefix(txt, "error: ") {
				t.Errorf("%s %v: error text should keep the original error first: %q", c.tool, c.args, txt)
			}
			if !strings.Contains(txt, "hint: ") || !strings.Contains(txt, c.want) {
				t.Errorf("%s %v = %q, want a hint containing %q", c.tool, c.args, txt, c.want)
			}
		})
	}

	// A plain SQL syntax error has no matching hint: the text is the bare error.
	res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "silt_sql", Arguments: map[string]any{"sql": "SELECT 1 FROM"}})
	if err != nil {
		t.Fatal(err)
	}
	if txt := res.Content[0].(*mcp.TextContent).Text; !res.IsError || strings.Contains(txt, "hint: ") {
		t.Errorf("unhinted error = %q (isError=%v), want a bare error", txt, res.IsError)
	}
}
