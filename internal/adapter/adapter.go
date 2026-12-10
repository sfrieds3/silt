// Package adapter turns agent transcript files into normalized sessions and events.
package adapter

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"path/filepath"
	"strings"
	"time"

	"github.com/sfrieds3/silt/internal/model"
)

// Adapter parses one transcript file. A file may hold several sessions.
type Adapter interface {
	Parse(path string, r io.Reader) (Result, error)
}

// Result is one file's parsed sessions plus the number of lines that were not valid JSON.
// Skipped lines are reported rather than failing the file, so a truncated or corrupt
// transcript still indexes everything before the damage and the caller can surface it.
type Result struct {
	Parsed  []model.Parsed
	Skipped int
}

// decodeLine unmarshals one JSONL line into v, counting lines that fail to decode.
// It reports whether the line decoded.
func decodeLine(line []byte, v any, skipped *int) bool {
	if err := json.Unmarshal(line, v); err != nil {
		*skipped = *skipped + 1
		return false
	}
	return true
}

// Progress is where parsing stopped: the line index and byte offset of the next line.
// Seq counts every line, including blank ones, and Off is absolute in the file.
type Progress struct {
	Seq int
	Off int64
}

// Incremental is implemented by adapters that can resume parsing a file from a Progress.
// r must start at start.Off; the returned Progress points just past the last complete line
// consumed, so an unterminated final line (which may still be growing) is left for next time.
type Incremental interface {
	ParseFrom(path string, r io.Reader, start Progress) (Result, Progress, error)
}

// Options configures adapters that need settings, such as generic-jsonl field maps.
type Options struct {
	Fields map[string]string
}

// New returns the adapter registered under name.
func New(name string, opts Options) (Adapter, error) {
	switch name {
	case "pi":
		return Pi{}, nil
	case "claude-code", "claude":
		return Claude{}, nil
	case "codex":
		return Codex{}, nil
	case "generic-jsonl", "jsonl":
		return NewGeneric(opts.Fields)
	default:
		return nil, fmt.Errorf("unknown adapter %q (want pi, claude-code, codex, generic-jsonl)", name)
	}
}

// Names lists the built-in adapters.
func Names() []string { return []string{"pi", "claude-code", "codex", "generic-jsonl"} }

const (
	maxText       = 6000
	maxToolResult = 3000
	maxToolArgs   = 1500
)

// eachLine calls fn for every newline-terminated line with its 0-based index, byte offset,
// and bytes (without the newline). Lines that are blank are skipped but still counted.
func eachLine(r io.Reader, fn func(seq int, off int64, line []byte)) error {
	_, err := eachLineAt(r, Progress{}, fn)
	return err
}

// eachLineAt is eachLine starting at start. It stops before an unterminated final line,
// because that line may still be growing, and returns where the next run should resume.
func eachLineAt(r io.Reader, start Progress, fn func(seq int, off int64, line []byte)) (Progress, error) {
	br := bufio.NewReaderSize(r, 1<<20)
	p := start
	for {
		line, err := br.ReadBytes('\n')
		n := len(line)
		if n > 0 && line[n-1] == '\n' {
			trimmed := bytes.TrimRight(line, "\r\n")
			if len(bytes.TrimSpace(trimmed)) > 0 {
				fn(p.Seq, p.Off, trimmed)
			}
			p.Off += int64(n)
			p.Seq++
		} else {
			// No trailing newline: the line is incomplete (or there is nothing left).
			return p, nil
		}
		if err == io.EOF {
			return p, nil
		}
		if err != nil {
			return p, err
		}
	}
}

// Trunc shortens s to at most n runes, keeping the start and the end and
// marking the omitted middle. Keeping the tail matters: a panic or error line
// usually sits at the end of a long tool output, so head-only truncation would
// discard exactly the part that explains the failure.
func Trunc(s string, n int) string {
	s = strings.TrimSpace(s)
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	if n < 0 {
		n = 0
	}
	head := (n + 1) / 2
	tail := n - head
	return string(r[:head]) + fmt.Sprintf(" …[+%d chars]… ", len(r)-n) + string(r[len(r)-tail:])
}

// NormTS converts RFC3339-ish timestamps or unix milliseconds to UTC RFC3339 with millis.
func NormTS(v any) string {
	switch t := v.(type) {
	case string:
		if t == "" {
			return ""
		}
		for _, layout := range []string{time.RFC3339Nano, "2006-01-02T15:04:05Z07:00", "2006-01-02 15:04:05"} {
			if p, err := time.Parse(layout, t); err == nil {
				return p.UTC().Format("2006-01-02T15:04:05.000Z")
			}
		}
		return t
	case float64:
		ms := int64(t)
		if ms < 1e12 { // seconds
			ms *= 1000
		}
		return time.UnixMilli(ms).UTC().Format("2006-01-02T15:04:05.000Z")
	}
	return ""
}

// blocksText flattens a JSON content value that is either a string or a list of blocks with text.
func blocksText(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var blocks []map[string]any
	if json.Unmarshal(raw, &blocks) != nil {
		return ""
	}
	var parts []string
	for _, b := range blocks {
		switch b["type"] {
		case "text", "input_text", "output_text":
			if t, ok := b["text"].(string); ok {
				parts = append(parts, t)
			}
		case "image", "input_image":
			parts = append(parts, "[image]")
		}
	}
	return strings.Join(parts, "\n")
}

// argsText renders tool arguments compactly, preferring a shell command when present.
func argsText(v any) string {
	switch a := v.(type) {
	case nil:
		return ""
	case string:
		// Some transcripts store arguments as a JSON string.
		var m map[string]any
		if json.Unmarshal([]byte(a), &m) == nil {
			return argsText(m)
		}
		return a
	case map[string]any:
		for _, k := range []string{"command", "cmd", "query", "pattern", "path", "file_path"} {
			if s, ok := a[k].(string); ok && len(a) == 1 {
				return s
			}
		}
		if s, ok := a["command"].(string); ok {
			return s
		}
	}
	b, _ := json.Marshal(v)
	return string(b)
}

func stem(path string) string {
	return strings.TrimSuffix(filepath.Base(path), filepath.Ext(path))
}

func addModel(s *model.Session, m string) {
	if m == "" {
		return
	}
	for _, x := range s.Models {
		if x == m {
			return
		}
	}
	s.Models = append(s.Models, m)
}

func touch(s *model.Session, ts string) {
	if ts == "" {
		return
	}
	if s.StartedAt == "" || ts < s.StartedAt {
		s.StartedAt = ts
	}
	if ts > s.EndedAt {
		s.EndedAt = ts
	}
}
