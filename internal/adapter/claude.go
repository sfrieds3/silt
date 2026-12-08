package adapter

import (
	"encoding/json"
	"io"
	"strings"

	"github.com/sfrieds3/silt/internal/model"
)

// Claude parses Claude Code transcripts (~/.claude/projects/**/*.jsonl).
// Subagent transcripts live under <session>/subagents/ and are tagged as such.
type Claude struct{}

type claudeEntry struct {
	Type        string `json:"type"`
	UUID        string `json:"uuid"`
	ParentUUID  string `json:"parentUuid"`
	Timestamp   any    `json:"timestamp"`
	SessionID   string `json:"sessionId"`
	Cwd         string `json:"cwd"`
	GitBranch   string `json:"gitBranch"`
	IsMeta      bool   `json:"isMeta"`
	IsSidechain bool   `json:"isSidechain"`
	AITitle     string `json:"aiTitle"`
	CustomTitle string `json:"customTitle"`
	Summary     string `json:"summary"`
	Message     *struct {
		ID      string          `json:"id"`
		Role    string          `json:"role"`
		Model   string          `json:"model"`
		Content json.RawMessage `json:"content"`
		Usage   *struct {
			InputTokens              int64 `json:"input_tokens"`
			OutputTokens             int64 `json:"output_tokens"`
			CacheReadInputTokens     int64 `json:"cache_read_input_tokens"`
			CacheCreationInputTokens int64 `json:"cache_creation_input_tokens"`
		} `json:"usage"`
	} `json:"message"`
}

func (Claude) Parse(path string, r io.Reader) (Result, error) {
	res, _, err := Claude{}.ParseFrom(path, r, Progress{})
	return res, err
}

// ParseFrom resumes a Claude transcript at start.
func (Claude) ParseFrom(path string, r io.Reader, start Progress) (Result, Progress, error) {
	p := model.Parsed{Session: model.Session{NativeID: stem(path), Kind: "main"}}
	if strings.Contains(path, "/subagents/") {
		p.Session.Kind = "subagent"
		parts := strings.Split(path, "/")
		for i, s := range parts {
			if s == "subagents" && i > 0 {
				p.Session.ParentNative = parts[i-1]
			}
		}
	}
	customTitle := ""
	skipped := 0
	next, err := eachLineAt(r, start, func(seq int, off int64, line []byte) {
		var e claudeEntry
		if !decodeLine(line, &e, &skipped) {
			return
		}
		switch e.Type {
		case "ai-title":
			if p.Session.Title == "" {
				p.Session.Title = e.AITitle
			}
			return
		case "custom-title":
			customTitle = e.CustomTitle
			return
		case "summary":
			if e.Summary != "" && p.Session.Title == "" {
				p.Session.Title = e.Summary
			}
			return
		case "user", "assistant":
		default:
			return
		}
		if e.Message == nil {
			return
		}
		ts := NormTS(e.Timestamp)
		touch(&p.Session, ts)
		if p.Session.Cwd == "" {
			p.Session.Cwd = e.Cwd
		}
		if e.GitBranch != "" {
			p.Session.Branch = e.GitBranch
		}
		ev := model.Event{Seq: seq, EntryID: e.UUID, ParentID: e.ParentUUID, TS: ts, Off: off, Len: len(line), Kind: "message"}
		if !claudeMessage(&p, &ev, e) || strings.TrimSpace(ev.Text) == "" {
			return
		}
		p.Events = append(p.Events, ev)
	})
	if customTitle != "" {
		p.Session.Title = customTitle
	}
	return Result{Parsed: []model.Parsed{p}, Skipped: skipped}, next, err
}

func claudeMessage(p *model.Parsed, ev *model.Event, e claudeEntry) bool {
	m := e.Message
	s := &p.Session
	if m.Usage != nil {
		p.Usage = append(p.Usage, model.Usage{Key: usageKey(m.ID, ev.Seq), Seq: ev.Seq, TS: ev.TS, Model: m.Model,
			Input: m.Usage.InputTokens, Output: m.Usage.OutputTokens,
			CacheRead: m.Usage.CacheReadInputTokens, CacheWrite: m.Usage.CacheCreationInputTokens})
	}
	var str string
	if json.Unmarshal(m.Content, &str) == nil {
		if e.IsMeta || strings.HasPrefix(str, "<local-command") || strings.HasPrefix(str, "<command-") {
			return false
		}
		ev.Role, ev.Text = m.Role, Trunc(str, maxText)
		if m.Role == "user" && s.FirstPrompt == "" {
			s.FirstPrompt = Trunc(str, 300)
		}
		return true
	}
	var blocks []map[string]any
	if json.Unmarshal(m.Content, &blocks) != nil {
		return false
	}
	var parts, tools []string
	results := 0
	for _, b := range blocks {
		switch b["type"] {
		case "text":
			if t, _ := b["text"].(string); t != "" && !strings.HasPrefix(t, "<system-reminder>") {
				parts = append(parts, t)
			}
		case "tool_use":
			name, _ := b["name"].(string)
			tools = append(tools, name)
			parts = append(parts, "→ "+name+": "+Trunc(argsText(b["input"]), maxToolArgs))
		case "tool_result":
			results++
			raw, _ := json.Marshal(b["content"])
			t := blocksText(raw)
			if isErr, _ := b["is_error"].(bool); isErr {
				t = "[error] " + t
			}
			parts = append(parts, Trunc(t, maxToolResult))
		}
	}
	ev.Text = Trunc(strings.Join(parts, "\n"), maxText)
	ev.Tool = strings.Join(tools, ",")
	switch {
	case results > 0:
		ev.Kind, ev.Role = "tool_result", "tool"
	case m.Role == "assistant":
		ev.Role = "assistant"
		addModel(s, m.Model)
		if len(tools) > 0 && len(parts) == len(tools) {
			ev.Kind = "tool_call"
		}
	default:
		ev.Role = "user"
		if s.FirstPrompt == "" && !e.IsMeta {
			s.FirstPrompt = Trunc(ev.Text, 300)
		}
	}
	return !e.IsMeta || results > 0
}
