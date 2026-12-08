package adapter

import (
	"encoding/json"
	"fmt"
	"io"
	"strings"

	"github.com/sfrieds3/silt/internal/model"
)

// Generic parses arbitrary JSONL using a field map. Field values are dotted paths into each
// record, e.g. {"text": "message.content", "role": "message.role", "ts": "timestamp",
// "session": "session_id"}. Without a session field, each file is one session.
// Also the target format for `command` sources: emit records with the default field names.
type Generic struct{ fields map[string]string }

var genericDefaults = map[string]string{
	"session": "session", "ts": "ts", "role": "role", "text": "text", "tool": "tool",
	"kind": "kind", "cwd": "cwd", "title": "title", "id": "id", "parent": "parent",
}

// NewGeneric builds a Generic adapter; unspecified fields use the defaults above.
func NewGeneric(fields map[string]string) (Generic, error) {
	f := map[string]string{}
	for k, v := range genericDefaults {
		f[k] = v
	}
	for k, v := range fields {
		if _, ok := genericDefaults[k]; !ok {
			return Generic{}, fmt.Errorf("generic-jsonl: unknown field %q", k)
		}
		f[k] = v
	}
	return Generic{fields: f}, nil
}

func (g Generic) Parse(path string, r io.Reader) (Result, error) {
	res, _, err := g.ParseFrom(path, r, Progress{})
	return res, err
}

// ParseFrom resumes a generic JSONL file at start.
func (g Generic) ParseFrom(path string, r io.Reader, start Progress) (Result, Progress, error) {
	order := []string{}
	by := map[string]*model.Parsed{}
	skipped := 0
	next, err := eachLineAt(r, start, func(seq int, off int64, line []byte) {
		var rec map[string]any
		if !decodeLine(line, &rec, &skipped) {
			return
		}
		sid := str(dig(rec, g.fields["session"]))
		if sid == "" {
			sid = stem(path)
		}
		p := by[sid]
		if p == nil {
			p = &model.Parsed{Session: model.Session{NativeID: sid, Kind: "main"}}
			by[sid] = p
			order = append(order, sid)
		}
		ts := NormTS(dig(rec, g.fields["ts"]))
		touch(&p.Session, ts)
		if c := str(dig(rec, g.fields["cwd"])); c != "" {
			p.Session.Cwd = c
		}
		if t := str(dig(rec, g.fields["title"])); t != "" {
			p.Session.Title = t
		}
		text := ""
		switch v := dig(rec, g.fields["text"]).(type) {
		case string:
			text = v
		case nil:
		default:
			raw, _ := json.Marshal(v)
			text = blocksText(raw)
			if text == "" {
				text = string(raw)
			}
		}
		if strings.TrimSpace(text) == "" {
			return
		}
		role := str(dig(rec, g.fields["role"]))
		kind := str(dig(rec, g.fields["kind"]))
		if kind == "" {
			kind = "message"
		}
		if role == "user" && p.Session.FirstPrompt == "" {
			p.Session.FirstPrompt = Trunc(text, 300)
		}
		p.Events = append(p.Events, model.Event{
			Seq: seq, EntryID: str(dig(rec, g.fields["id"])), ParentID: str(dig(rec, g.fields["parent"])),
			TS: ts, Kind: kind, Role: role, Tool: str(dig(rec, g.fields["tool"])),
			Text: Trunc(text, maxText), Off: off, Len: len(line),
		})
	})
	out := make([]model.Parsed, 0, len(order))
	for _, k := range order {
		out = append(out, *by[k])
	}
	return Result{Parsed: out, Skipped: skipped}, next, err
}

func dig(rec map[string]any, path string) any {
	if path == "" {
		return nil
	}
	var cur any = rec
	for _, part := range strings.Split(path, ".") {
		m, ok := cur.(map[string]any)
		if !ok {
			return nil
		}
		cur = m[part]
	}
	return cur
}

func str(v any) string {
	switch t := v.(type) {
	case string:
		return t
	case float64:
		return fmt.Sprint(int64(t))
	}
	return ""
}
