package adapter

import (
	"bytes"
	"io"
	"strings"
	"testing"
)

// maxOutputAmplification bounds how many bytes of parsed output one input byte may
// produce. The adapters truncate long text and emit at most one event per line, so
// output stays linear in the input; a quadratic copy or an unbounded field would blow
// past this and fail the fuzz target instead of silently exhausting memory.
const maxOutputAmplification = 16

// fuzzSeeds are sanitized transcript fragments shared by every adapter: the
// hand-written fixtures, individual lines, truncated prefixes (the common real-world
// failure), and malformed or hostile JSONL shapes.
func fuzzSeeds() [][]byte {
	seeds := [][]byte{
		nil,
		[]byte("\n"),
		[]byte("\n\n\n"),
		[]byte("not json\n"),
		[]byte("{}\n"),
		[]byte("[]\n"),
		[]byte("null\n"),
		[]byte(`{"type":"message"}`),
		[]byte("{\"type\":\"message\"}\r\n"),
		[]byte("\xef\xbb\xbf{\"type\":\"message\"}\n"),
		[]byte("{\"text\":\"\xff\xfe invalid utf8\"}\n"),
		[]byte("{\"a\":1,\"a\":2,\"a\":3}\n"),
		[]byte(strings.Repeat("[", 10000) + strings.Repeat("]", 10000) + "\n"),
		[]byte("{\"n\":1e999}\n"),
		[]byte("{\"s\":\"" + strings.Repeat("x", 1<<16) + "\"}\n"),
	}
	fixtures := []string{piFixture, claudeFixture, codexFixture, genericFixture}
	for _, fx := range fixtures {
		seeds = append(seeds, []byte(fx))
		for _, line := range strings.SplitAfter(fx, "\n") {
			if line != "" {
				seeds = append(seeds, []byte(line))
			}
		}
		for _, cut := range []int{1, len(fx) / 4, len(fx) / 2, len(fx) - 1} {
			if cut > 0 && cut < len(fx) {
				seeds = append(seeds, []byte(fx[:cut]))
			}
		}
	}
	return append(seeds, sanitizedFragments...)
}

// sanitizedFragments are realistic transcript entries with placeholder names,
// covering branches the fixtures do not: sidechains, summaries, resumed files,
// tool blocks, and session metadata.
var sanitizedFragments = [][]byte{
	[]byte(`{"type":"session","id":"demo-session","timestamp":"2026-01-02T03:04:05Z","cwd":"/work/demo","parentSession":"parent-demo"}` + "\n"),
	[]byte(`{"type":"custom","customType":"worktree-selection","data":{"branchLabel":"demo/branch"}}` + "\n"),
	[]byte(`{"type":"custom","customType":"session-task","data":{"task":{"kind":"implement","title":"demo task","step":"do the thing"}}}` + "\n"),
	[]byte(`{"type":"compaction","summary":"Goal: demo summary"}` + "\n"),
	[]byte(`{"type":"message","message":{"role":"bashExecution","command":"ls","output":"demo.txt","exitCode":0}}` + "\n"),
	[]byte(`{"type":"message","message":{"role":"user","content":"plain string content"}}` + "\n"),
	[]byte(`{"type":"user","sessionId":"demo","cwd":"/work/demo","gitBranch":"main","isSidechain":true,"message":{"role":"user","content":[{"type":"text","text":"sidechain"}]}}` + "\n"),
	[]byte(`{"type":"summary","summary":"Earlier demo summary","sessionId":"demo"}` + "\n"),
	[]byte(`{"type":"assistant","message":{"role":"assistant","model":"demo-model","content":[{"type":"tool_use","id":"t1","name":"Bash","input":{"command":"rg demo"}},{"type":"tool_result","tool_use_id":"t1","content":[{"type":"text","text":"demo.go"}],"is_error":true}]}}` + "\n"),
	[]byte(`{"timestamp":"2026-01-02T03:04:05Z","type":"compacted","payload":{"message":"Goal: demo"}}` + "\n"),
	[]byte(`{"timestamp":"2026-01-02T03:04:05Z","type":"response_item","payload":{"type":"function_call","name":"shell","arguments":"{\"command\":\"ls\"}"}}` + "\n"),
	[]byte(`{"timestamp":"2026-01-02T03:04:05Z","type":"response_item","payload":{"type":"local_shell_call","input":{"command":"ls"}}}` + "\n"),
	[]byte(`{"session":"demo","ts":1767323045000,"role":"user","text":{"nested":"value"},"tool":"bash","kind":"tool_call","cwd":"/work/demo","title":"demo","id":"e1","parent":"e0"}` + "\n"),
}

// fuzzTarget wires one adapter's parse entry points.
type fuzzTarget struct {
	parse     func(io.Reader) (Result, error)
	parseFrom func(io.Reader, Progress) (Result, Progress, error)
}

// fuzzAdapter runs the shared invariants against one adapter: arbitrary input must
// never panic (enforced by the fuzz engine), must not error on a bytes reader, and
// must produce output bounded by the input.
func fuzzAdapter(f *testing.F, tgt fuzzTarget) {
	for _, seed := range fuzzSeeds() {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		res, err := tgt.parse(bytes.NewReader(data))
		checkResult(t, data, res, err)

		// Resume after the first line, the way ingest re-reads an append-only file.
		i := bytes.IndexByte(data, '\n')
		if i < 0 {
			return
		}
		start := Progress{Seq: 1, Off: int64(i + 1)}
		res, prog, err := tgt.parseFrom(bytes.NewReader(data[start.Off:]), start)
		checkResult(t, data, res, err)
		if prog.Seq < start.Seq || prog.Off < start.Off || prog.Off > int64(len(data)) {
			t.Fatalf("progress out of range: start=%+v got=%+v input=%d", start, prog, len(data))
		}
	})
}

// checkResult asserts the structural bounds that keep adapter memory linear in the
// input: sessions and events cannot outnumber lines, event offsets point inside the
// file, and total output bytes stay within maxOutputAmplification of the input.
func checkResult(t *testing.T, in []byte, res Result, err error) {
	t.Helper()
	if err != nil {
		t.Fatalf("Parse(%d bytes) error: %v", len(in), err)
	}
	lines := bytes.Count(in, []byte("\n"))
	if res.Skipped < 0 || res.Skipped > lines {
		t.Fatalf("skipped=%d lines=%d", res.Skipped, lines)
	}
	if len(res.Parsed) > lines+1 {
		t.Fatalf("sessions=%d lines=%d", len(res.Parsed), lines)
	}
	events, out := 0, 0
	for _, p := range res.Parsed {
		s := p.Session
		out += len(s.NativeID) + len(s.Kind) + len(s.ParentNative) + len(s.Cwd) +
			len(s.Branch) + len(s.Title) + len(s.FirstPrompt) + len(s.StartedAt) + len(s.EndedAt)
		for _, m := range s.Models {
			out += len(m)
		}
		if len(p.Events) > lines {
			t.Fatalf("events=%d for one session, lines=%d", len(p.Events), lines)
		}
		events += len(p.Events)
		for _, e := range p.Events {
			out += len(e.EntryID) + len(e.ParentID) + len(e.TS) + len(e.Kind) +
				len(e.Role) + len(e.Tool) + len(e.Text)
			if e.Seq < 0 {
				t.Fatalf("negative seq %d", e.Seq)
			}
			if e.Off < 0 || e.Len < 0 || e.Off > int64(len(in)) || int64(e.Len) > int64(len(in))-e.Off {
				t.Fatalf("event out of range: off=%d len=%d input=%d", e.Off, e.Len, len(in))
			}
		}
	}
	if events > lines {
		t.Fatalf("events=%d lines=%d", events, lines)
	}
	if limit := maxOutputAmplification*len(in) + 4096; out > limit {
		t.Fatalf("output %d bytes exceeds bound %d for input %d bytes", out, limit, len(in))
	}
}

func FuzzPi(f *testing.F) {
	const path = "/home/demo/.pi/agent/sessions/2026_demo-session.jsonl"
	fuzzAdapter(f, fuzzTarget{
		parse: func(r io.Reader) (Result, error) { return Pi{}.Parse(path, r) },
		parseFrom: func(r io.Reader, start Progress) (Result, Progress, error) {
			return Pi{}.ParseFrom(path, r, start)
		},
	})
}

func FuzzClaude(f *testing.F) {
	const path = "/home/demo/.claude/projects/-work-demo/demo-session.jsonl"
	fuzzAdapter(f, fuzzTarget{
		parse: func(r io.Reader) (Result, error) { return Claude{}.Parse(path, r) },
		parseFrom: func(r io.Reader, start Progress) (Result, Progress, error) {
			return Claude{}.ParseFrom(path, r, start)
		},
	})
}

func FuzzCodex(f *testing.F) {
	const path = "/home/demo/.codex/sessions/2026/01/02/rollout-demo.jsonl"
	fuzzAdapter(f, fuzzTarget{
		parse: func(r io.Reader) (Result, error) { return Codex{}.Parse(path, r) },
		parseFrom: func(r io.Reader, start Progress) (Result, Progress, error) {
			return Codex{}.ParseFrom(path, r, start)
		},
	})
}

func FuzzGeneric(f *testing.F) {
	const path = "/work/demo/log.jsonl"
	g, err := NewGeneric(map[string]string{
		"session": "sid", "text": "msg.body", "role": "msg.who", "ts": "at",
		"tool": "tool", "kind": "kind", "cwd": "cwd", "title": "title", "id": "id", "parent": "parent",
	})
	if err != nil {
		f.Fatal(err)
	}
	fuzzAdapter(f, fuzzTarget{
		parse:     func(r io.Reader) (Result, error) { return g.Parse(path, r) },
		parseFrom: func(r io.Reader, start Progress) (Result, Progress, error) { return g.ParseFrom(path, r, start) },
	})
}
