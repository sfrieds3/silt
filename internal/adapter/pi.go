package adapter

import (
	"encoding/json"
	"io"
	"strings"

	"github.com/sfrieds3/silt/internal/model"
)

// Pi parses Pi session files (~/.pi/agent/sessions/**/*.jsonl): one session per file.
type Pi struct{}

type piEntry struct {
	Type       string          `json:"type"`
	ID         string          `json:"id"`
	ParentID   string          `json:"parentId"`
	Timestamp  any             `json:"timestamp"`
	Cwd        string          `json:"cwd"`
	ParentSess string          `json:"parentSession"`
	Name       string          `json:"name"`
	ModelID    string          `json:"modelId"`
	Summary    string          `json:"summary"`
	CustomType string          `json:"customType"`
	Content    json.RawMessage `json:"content"`
	Data       json.RawMessage `json:"data"`
	Message    *struct {
		Role     string          `json:"role"`
		Content  json.RawMessage `json:"content"`
		ToolName string          `json:"toolName"`
		IsError  bool            `json:"isError"`
		Model    string          `json:"model"`
		Command  string          `json:"command"`
		Output   string          `json:"output"`
		ExitCode *int            `json:"exitCode"`
		Usage    *struct {
			Input      int64 `json:"input"`
			Output     int64 `json:"output"`
			CacheRead  int64 `json:"cacheRead"`
			CacheWrite int64 `json:"cacheWrite"`
			Cost       *struct {
				Total float64 `json:"total"`
			} `json:"cost"`
		} `json:"usage"`
	} `json:"message"`
}

// noisy custom message types that carry no task information.
var piNoise = []string{"timer", "post-compaction", "model-mode"}

func (Pi) Parse(path string, r io.Reader) (Result, error) {
	res, _, err := Pi{}.ParseFrom(path, r, Progress{})
	return res, err
}

// ParseFrom resumes a Pi transcript at start.
func (Pi) ParseFrom(path string, r io.Reader, start Progress) (Result, Progress, error) {
	p := model.Parsed{Session: model.Session{NativeID: stem(path), Kind: piKind(path)}}
	skipped := 0
	next, err := eachLineAt(r, start, func(seq int, off int64, line []byte) {
		var e piEntry
		if !decodeLine(line, &e, &skipped) {
			return
		}
		ts := NormTS(e.Timestamp)
		touch(&p.Session, ts)
		ev := model.Event{Seq: seq, EntryID: e.ID, ParentID: e.ParentID, TS: ts, Off: off, Len: len(line)}
		switch e.Type {
		case "session":
			if e.ID != "" {
				p.Session.NativeID = e.ID
			}
			p.Session.Cwd = e.Cwd
			p.Session.ParentNative = e.ParentSess
			return
		case "model_change":
			addModel(&p.Session, e.ModelID)
			return
		case "session_info":
			if e.Name != "" {
				p.Session.Title = e.Name
			}
			return
		case "compaction", "branch_summary":
			ev.Kind, ev.Role, ev.Text = "summary", "system", e.Summary
		case "custom_message":
			for _, n := range piNoise {
				if strings.Contains(e.CustomType, n) {
					return
				}
			}
			ev.Kind, ev.Role, ev.Tool, ev.Text = "note", "system", e.CustomType, blocksText(e.Content)
		case "custom":
			piCustom(&p.Session, e)
			if e.CustomType != "session-task" {
				return
			}
			var d struct {
				Task struct{ Kind, Title, Step string } `json:"task"`
			}
			if json.Unmarshal(e.Data, &d) != nil || d.Task.Title == "" {
				return
			}
			ev.Kind, ev.Role = "task", "system"
			ev.Text = strings.TrimSpace(d.Task.Kind + ": " + d.Task.Title + "\n" + d.Task.Step)
		case "message":
			if e.Message == nil || !piMessage(&p, &ev, e) {
				return
			}
		default:
			return
		}
		if strings.TrimSpace(ev.Text) == "" {
			return
		}
		p.Events = append(p.Events, ev)
	})
	return Result{Parsed: []model.Parsed{p}, Skipped: skipped}, next, err
}

func piMessage(p *model.Parsed, ev *model.Event, e piEntry) bool {
	m := e.Message
	s := &p.Session
	ev.Kind = "message"
	switch m.Role {
	case "user":
		ev.Role = "user"
		ev.Text = Trunc(blocksText(m.Content), maxText)
		if s.FirstPrompt == "" {
			s.FirstPrompt = Trunc(ev.Text, 300)
		}
	case "assistant":
		ev.Role = "assistant"
		addModel(s, m.Model)
		if m.Usage != nil {
			u := model.Usage{Key: usageKey(e.ID, ev.Seq), Seq: ev.Seq, TS: ev.TS, Model: m.Model,
				Input: m.Usage.Input, Output: m.Usage.Output, CacheRead: m.Usage.CacheRead, CacheWrite: m.Usage.CacheWrite}
			if m.Usage.Cost != nil {
				cost := m.Usage.Cost.Total
				u.CostUSD = &cost
			}
			p.Usage = append(p.Usage, u)
		}
		var blocks []map[string]any
		_ = json.Unmarshal(m.Content, &blocks)
		var parts, tools []string
		for _, b := range blocks {
			switch b["type"] {
			case "text":
				if t, _ := b["text"].(string); t != "" {
					parts = append(parts, t)
				}
			case "toolCall":
				name, _ := b["name"].(string)
				tools = append(tools, name)
				parts = append(parts, "→ "+name+": "+Trunc(argsText(b["arguments"]), maxToolArgs))
			}
		}
		ev.Tool = strings.Join(tools, ",")
		if len(tools) > 0 && len(parts) == len(tools) {
			ev.Kind = "tool_call"
		}
		ev.Text = Trunc(strings.Join(parts, "\n"), maxText)
	case "toolResult":
		ev.Kind, ev.Role, ev.Tool = "tool_result", "tool", m.ToolName
		ev.Text = Trunc(blocksText(m.Content), maxToolResult)
		if m.IsError {
			ev.Text = "[error] " + ev.Text
		}
	case "bashExecution":
		ev.Kind, ev.Role, ev.Tool = "tool_result", "user", "bash"
		ev.Text = Trunc("$ "+m.Command+"\n"+m.Output, maxToolResult)
	default:
		return false
	}
	return true
}

func piCustom(s *model.Session, e piEntry) {
	switch e.CustomType {
	case "worktree-selection":
		var d struct {
			BranchLabel string `json:"branchLabel"`
		}
		if json.Unmarshal(e.Data, &d) == nil && d.BranchLabel != "" {
			s.Branch = d.BranchLabel
		}
	case "statusline:auto-session-summary":
		var d struct {
			Summary string `json:"summary"`
		}
		if json.Unmarshal(e.Data, &d) == nil && d.Summary != "" && s.Title == "" {
			s.Title = d.Summary
		}
	}
}

func piKind(path string) string {
	switch {
	case strings.Contains(path, "/subagents/"), strings.Contains(path, "/scratch/subagents"):
		return "subagent"
	case strings.Contains(path, "side-sessions"):
		return "side"
	}
	return "main"
}
