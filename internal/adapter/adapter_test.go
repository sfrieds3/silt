package adapter

import (
	"strings"
	"testing"
)

const piFixture = `{"type":"session","version":3,"id":"sess-1","timestamp":"2026-01-02T03:04:05.000Z","cwd":"/work/demo-app"}
{"type":"model_change","id":"a1","parentId":null,"timestamp":"2026-01-02T03:04:06.000Z","provider":"example","modelId":"demo-model"}
{"type":"message","id":"a2","parentId":"a1","timestamp":"2026-01-02T03:04:07.000Z","message":{"role":"user","content":[{"type":"text","text":"fix the flaky parser test"}]}}
{"type":"message","id":"a3","parentId":"a2","timestamp":"2026-01-02T03:04:08.000Z","message":{"role":"assistant","content":[{"type":"thinking","thinking":"hmm"},{"type":"toolCall","id":"t1","name":"bash","arguments":{"command":"go test ./parser"}}]}}
{"type":"message","id":"a4","parentId":"a3","timestamp":"2026-01-02T03:04:09.000Z","message":{"role":"toolResult","toolCallId":"t1","toolName":"bash","content":[{"type":"text","text":"FAIL TestParse"}],"isError":true}}
{"type":"custom_message","customType":"llm-turn-timer","content":"⏱ 6s","id":"a5","parentId":"a4","timestamp":"2026-01-02T03:04:10.000Z"}
{"type":"session_info","id":"a6","parentId":"a5","timestamp":"2026-01-02T03:04:11.000Z","name":"parser-flake"}
{"type":"compaction","id":"a7","parentId":"a6","timestamp":"2026-01-02T03:04:12.000Z","summary":"Goal: stabilize TestParse"}
not json
`

func TestPi(t *testing.T) {
	res, err := Pi{}.Parse("/x/sessions/2026_sess-1.jsonl", strings.NewReader(piFixture))
	ps := res.Parsed
	if err != nil || len(ps) != 1 {
		t.Fatal(err, len(ps))
	}
	if res.Skipped != 1 {
		t.Fatalf("skipped %d, want 1", res.Skipped)
	}
	p := ps[0]
	s := p.Session
	if s.NativeID != "sess-1" || s.Cwd != "/work/demo-app" || s.Title != "parser-flake" || s.FirstPrompt != "fix the flaky parser test" || s.Models[0] != "demo-model" {
		t.Fatalf("session %+v", s)
	}
	kinds := []string{}
	for _, e := range p.Events {
		kinds = append(kinds, e.Kind+"/"+e.Role)
	}
	want := "message/user tool_call/assistant tool_result/tool summary/system"
	if strings.Join(kinds, " ") != want {
		t.Fatalf("got %v want %s", kinds, want)
	}
	if p.Events[1].Seq != 3 || p.Events[1].Tool != "bash" || !strings.Contains(p.Events[1].Text, "go test ./parser") {
		t.Fatalf("tool call %+v", p.Events[1])
	}
	if !strings.HasPrefix(p.Events[2].Text, "[error] FAIL") {
		t.Fatalf("tool result %q", p.Events[2].Text)
	}
	if p.Events[0].Off == 0 || p.Events[0].Len == 0 {
		t.Fatalf("offsets %+v", p.Events[0])
	}
}

const claudeFixture = `{"type":"user","uuid":"u1","parentUuid":null,"timestamp":"2026-01-02T03:04:05.000Z","sessionId":"cs-1","cwd":"/work/demo-app","gitBranch":"main","message":{"role":"user","content":"rename the widget"}}
{"type":"user","uuid":"u0","isMeta":true,"timestamp":"2026-01-02T03:04:05.000Z","sessionId":"cs-1","message":{"role":"user","content":"<local-command-caveat>x"}}
{"type":"assistant","uuid":"u2","parentUuid":"u1","timestamp":"2026-01-02T03:04:06.000Z","sessionId":"cs-1","message":{"role":"assistant","model":"demo-model","content":[{"type":"tool_use","id":"t1","name":"Bash","input":{"command":"rg widget"}}]}}
{"type":"user","uuid":"u3","parentUuid":"u2","timestamp":"2026-01-02T03:04:07.000Z","sessionId":"cs-1","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"t1","content":"src/widget.go"}]}}
{"type":"assistant","uuid":"u4","parentUuid":"u3","timestamp":"2026-01-02T03:04:08.000Z","sessionId":"cs-1","message":{"role":"assistant","model":"demo-model","content":[{"type":"text","text":"Renamed it to gadget."}]}}
{"type":"ai-title","aiTitle":"Widget rename","sessionId":"cs-1"}
{"type":"custom-title","customTitle":"Gadget work","sessionId":"cs-1"}
`

func TestClaude(t *testing.T) {
	res, err := Claude{}.Parse("/p/-work-demo-app/cs-1.jsonl", strings.NewReader(claudeFixture))
	ps := res.Parsed
	if err != nil {
		t.Fatal(err)
	}
	p := ps[0]
	if p.Session.Title != "Gadget work" || p.Session.Branch != "main" || p.Session.FirstPrompt != "rename the widget" {
		t.Fatalf("session %+v", p.Session)
	}
	if len(p.Events) != 4 {
		t.Fatalf("events %d: %+v", len(p.Events), p.Events)
	}
	if p.Events[1].Kind != "tool_call" || p.Events[2].Kind != "tool_result" || p.Events[2].Text != "src/widget.go" {
		t.Fatalf("%+v", p.Events)
	}
	sub, _ := Claude{}.Parse("/p/-work-demo-app/cs-1/subagents/agent-1.jsonl", strings.NewReader(claudeFixture))
	if sub.Parsed[0].Session.Kind != "subagent" || sub.Parsed[0].Session.ParentNative != "cs-1" {
		t.Fatalf("subagent %+v", sub.Parsed[0].Session)
	}
}

const codexFixture = `{"timestamp":"2026-01-02T03:04:05.000Z","type":"session_meta","payload":{"id":"cx-1","cwd":"/work/demo-app","git":{"branch":"feat/demo"}}}
{"timestamp":"2026-01-02T03:04:06.000Z","type":"turn_context","payload":{"model":"demo-model","cwd":"/work/demo-app"}}
{"timestamp":"2026-01-02T03:04:06.000Z","type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"<environment_context>x</environment_context>"}]}}
{"timestamp":"2026-01-02T03:04:07.000Z","type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"add a retry"}]}}
{"timestamp":"2026-01-02T03:04:08.000Z","type":"response_item","payload":{"type":"function_call","name":"shell","arguments":"{\"command\":\"ls\"}"}}
{"timestamp":"2026-01-02T03:04:09.000Z","type":"response_item","payload":{"type":"function_call_output","output":"main.go"}}
{"timestamp":"2026-01-02T03:04:10.000Z","type":"response_item","payload":{"type":"message","role":"assistant","content":[{"type":"output_text","text":"Added retry."}]}}
`

func TestCodex(t *testing.T) {
	res, err := Codex{}.Parse("/c/rollout-x.jsonl", strings.NewReader(codexFixture))
	ps := res.Parsed
	if err != nil {
		t.Fatal(err)
	}
	p := ps[0]
	if p.Session.NativeID != "cx-1" || p.Session.Branch != "feat/demo" || p.Session.FirstPrompt != "add a retry" {
		t.Fatalf("%+v", p.Session)
	}
	if len(p.Events) != 4 || p.Events[1].Text != "→ shell: ls" || p.Events[2].Text != "main.go" {
		t.Fatalf("%+v", p.Events)
	}
}

const genericFixture = `{"sid":"g1","at":1767323045000,"msg":{"who":"user","body":"hello demo"}}
{"sid":"g2","at":"2026-01-02T03:04:05Z","msg":{"who":"assistant","body":"other session"}}
{"sid":"g1","at":1767323046,"msg":{"who":"assistant","body":"hi"}}
not json
`

func TestGeneric(t *testing.T) {
	g, err := NewGeneric(map[string]string{"session": "sid", "text": "msg.body", "role": "msg.who", "ts": "at"})
	if err != nil {
		t.Fatal(err)
	}
	res, err := g.Parse("/g/log.jsonl", strings.NewReader(genericFixture))
	ps := res.Parsed
	if err != nil || len(ps) != 2 {
		t.Fatal(err, len(ps))
	}
	if res.Skipped != 1 {
		t.Fatalf("skipped %d, want 1", res.Skipped)
	}
	if ps[0].Session.NativeID != "g1" || len(ps[0].Events) != 2 || ps[0].Session.FirstPrompt != "hello demo" {
		t.Fatalf("%+v", ps[0])
	}
	if ps[0].Events[0].TS != "2026-01-02T03:04:05.000Z" {
		t.Fatalf("ts %q", ps[0].Events[0].TS)
	}
	if _, err := NewGeneric(map[string]string{"bogus": "x"}); err == nil {
		t.Fatal("want error for unknown field")
	}
}

func TestTruncKeepsHeadAndTail(t *testing.T) {
	if got := Trunc("  short  ", 10); got != "short" {
		t.Fatalf("short: %q", got)
	}
	// Exact shape: n runes of content split evenly, with the dropped count marked.
	in := strings.Repeat("H", 10) + strings.Repeat("M", 100) + strings.Repeat("T", 10)
	want := strings.Repeat("H", 10) + " …[+100 chars]… " + strings.Repeat("T", 10)
	if got := Trunc(in, 20); got != want {
		t.Fatalf("got %q want %q", got, want)
	}
	// A real case: the explanation of a failure sits at the end of a long output.
	long := strings.Repeat("noise line\n", 500) + "panic: index out of range [7] with length 3"
	got := Trunc(long, 300)
	if !strings.HasPrefix(got, "noise line") {
		t.Fatalf("head lost: %q", got)
	}
	if !strings.HasSuffix(got, "panic: index out of range [7] with length 3") {
		t.Fatalf("tail lost: %q", got)
	}
	// Multibyte input is cut on rune boundaries, not bytes.
	wide := strings.Repeat("é", 20)
	if out := Trunc(wide, 5); len([]rune(out)) == 0 || !strings.Contains(out, "é") {
		t.Fatalf("rune cut: %q", out)
	}
	if out := Trunc(wide, 0); strings.ContainsRune(out, 'é') {
		t.Fatalf("n=0 kept runes: %q", out)
	}
}
