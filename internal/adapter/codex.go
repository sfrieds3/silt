package adapter

import (
	"encoding/json"
	"io"
	"strings"

	"github.com/sfrieds3/silt/internal/model"
)

// Codex parses Codex rollout files (~/.codex/sessions/YYYY/MM/DD/rollout-*.jsonl).
type Codex struct{}

type codexEntry struct {
	Timestamp any             `json:"timestamp"`
	Type      string          `json:"type"`
	Payload   json.RawMessage `json:"payload"`
}

type codexPayload struct {
	Type      string          `json:"type"`
	ID        string          `json:"id"`
	Role      string          `json:"role"`
	Name      string          `json:"name"`
	Content   json.RawMessage `json:"content"`
	Arguments any             `json:"arguments"`
	Input     any             `json:"input"`
	Output    json.RawMessage `json:"output"`
	Cwd       string          `json:"cwd"`
	Model     string          `json:"model"`
	Git       *struct {
		Branch string `json:"branch"`
	} `json:"git"`
}

func (Codex) Parse(path string, r io.Reader) (Result, error) {
	res, _, err := Codex{}.ParseFrom(path, r, Progress{})
	return res, err
}

// ParseFrom resumes a Codex rollout at start.
func (Codex) ParseFrom(path string, r io.Reader, start Progress) (Result, Progress, error) {
	p := model.Parsed{Session: model.Session{NativeID: strings.TrimPrefix(stem(path), "rollout-"), Kind: "main"}}
	skipped := 0
	next, err := eachLineAt(r, start, func(seq int, off int64, line []byte) {
		var e codexEntry
		if !decodeLine(line, &e, &skipped) {
			return
		}
		var pl codexPayload
		_ = json.Unmarshal(e.Payload, &pl)
		ts := NormTS(e.Timestamp)
		touch(&p.Session, ts)
		switch e.Type {
		case "session_meta":
			if pl.ID != "" {
				p.Session.NativeID = pl.ID
			}
			p.Session.Cwd = pl.Cwd
			if pl.Git != nil {
				p.Session.Branch = pl.Git.Branch
			}
			return
		case "turn_context":
			addModel(&p.Session, pl.Model)
			if p.Session.Cwd == "" {
				p.Session.Cwd = pl.Cwd
			}
			return
		case "compacted":
			var c struct {
				Message string `json:"message"`
			}
			_ = json.Unmarshal(e.Payload, &c)
			p.Events = appendNonEmpty(p.Events, model.Event{Seq: seq, TS: ts, Off: off, Len: len(line), Kind: "summary", Role: "system", Text: c.Message})
			return
		case "response_item":
		default:
			return
		}
		ev := model.Event{Seq: seq, EntryID: pl.ID, TS: ts, Off: off, Len: len(line)}
		switch pl.Type {
		case "message":
			if pl.Role != "user" && pl.Role != "assistant" {
				return
			}
			text := blocksText(pl.Content)
			if strings.HasPrefix(strings.TrimSpace(text), "<environment_context>") || strings.HasPrefix(strings.TrimSpace(text), "<user_instructions>") {
				return
			}
			ev.Kind, ev.Role, ev.Text = "message", pl.Role, Trunc(text, maxText)
			if pl.Role == "user" && p.Session.FirstPrompt == "" {
				p.Session.FirstPrompt = Trunc(text, 300)
			}
		case "function_call", "custom_tool_call", "local_shell_call":
			args := pl.Arguments
			if args == nil {
				args = pl.Input
			}
			ev.Kind, ev.Role, ev.Tool = "tool_call", "assistant", pl.Name
			ev.Text = "→ " + pl.Name + ": " + Trunc(argsText(args), maxToolArgs)
		case "function_call_output", "custom_tool_call_output", "local_shell_call_output":
			var s string
			if json.Unmarshal(pl.Output, &s) != nil {
				s = blocksText(pl.Output)
			}
			ev.Kind, ev.Role, ev.Text = "tool_result", "tool", Trunc(s, maxToolResult)
		default:
			return
		}
		p.Events = appendNonEmpty(p.Events, ev)
	})
	return Result{Parsed: []model.Parsed{p}, Skipped: skipped}, next, err
}

func appendNonEmpty(evs []model.Event, ev model.Event) []model.Event {
	if strings.TrimSpace(ev.Text) == "" {
		return evs
	}
	return append(evs, ev)
}
