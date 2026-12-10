package mcpserver

// Compact JSON for tool output. The MCP client feeds every tool result back to
// the model, so bytes saved here are input tokens saved on every call:
//
//   - marshal compactly instead of with an indent (json.MarshalIndent spends a
//     space of indentation per nesting level plus a newline per field);
//   - drop object members whose value carries no information (empty string,
//     null, false, empty array or object) while keeping zeros, because seq 0
//     and a zero count are meaningful, and keeping array elements, because an
//     array's positions are part of its meaning;
//   - cap the free-text fields that can dominate a result (snippet, text).
//     The cap matches what silt_sql already returns per cell, so the agent
//     loses nothing it could not have read anyway, and a marker says how much
//     was cut so it can page with seq ranges or read the raw transcript.

import (
	"bytes"
	"encoding/json"
	"fmt"
	"unicode/utf8"
)

const (
	// maxSnippetRunes is generous for a search snippet: FTS5 shows 24 tokens
	// per side of the match and grep shows 160 characters per side.
	maxSnippetRunes = 600
	// maxTextRunes matches the per-cell cap query.SQL applies to text.
	maxTextRunes = 2000
)

// compactJSON renders v as compact JSON with empty members dropped and long
// snippet/text fields capped. Field order is preserved and numbers are copied
// verbatim, so the result is the same document the agent already parses.
func compactJSON(v any) ([]byte, error) {
	raw, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	out, _, err := compactValue(dec, "")
	if err != nil {
		return nil, err
	}
	return out, nil
}

// compactValue reads one JSON value and returns its compact encoding plus
// whether it is empty (so an object can drop it). key is the member name the
// value was stored under, or "" inside an array or at the top level.
func compactValue(dec *json.Decoder, key string) ([]byte, bool, error) {
	tok, err := dec.Token()
	if err != nil {
		return nil, false, err
	}
	switch t := tok.(type) {
	case json.Delim:
		switch t {
		case '{':
			var b bytes.Buffer
			b.WriteByte('{')
			empty := true
			for dec.More() {
				kt, err := dec.Token()
				if err != nil {
					return nil, false, err
				}
				k, _ := kt.(string)
				val, isEmpty, err := compactValue(dec, k)
				if err != nil {
					return nil, false, err
				}
				if isEmpty {
					continue
				}
				if !empty {
					b.WriteByte(',')
				}
				empty = false
				kb, err := json.Marshal(k)
				if err != nil {
					return nil, false, err
				}
				b.Write(kb)
				b.WriteByte(':')
				b.Write(val)
			}
			if _, err := dec.Token(); err != nil { // closing '}'
				return nil, false, err
			}
			b.WriteByte('}')
			return b.Bytes(), empty, nil
		case '[':
			var b bytes.Buffer
			b.WriteByte('[')
			empty := true
			for dec.More() {
				val, _, err := compactValue(dec, "")
				if err != nil {
					return nil, false, err
				}
				if !empty {
					b.WriteByte(',')
				}
				empty = false
				b.Write(val)
			}
			if _, err := dec.Token(); err != nil { // closing ']'
				return nil, false, err
			}
			b.WriteByte(']')
			return b.Bytes(), empty, nil
		}
		return nil, false, fmt.Errorf("compact json: unexpected delimiter %q", t)
	case string:
		return []byte(marshalString(capText(t, capFor(key)))), t == "", nil
	case json.Number:
		return []byte(t.String()), false, nil
	case bool:
		if t {
			return []byte("true"), false, nil
		}
		return []byte("false"), true, nil
	case nil:
		return []byte("null"), true, nil
	}
	return nil, false, fmt.Errorf("compact json: unexpected token %T", tok)
}

func marshalString(s string) string {
	b, _ := json.Marshal(s) // a string always marshals
	return string(b)
}

// capFor is the rune cap for one member name; 0 means no cap.
func capFor(key string) int {
	switch key {
	case "snippet":
		return maxSnippetRunes
	case "text":
		return maxTextRunes
	}
	return 0
}

// capText cuts s to max runes and says how much was dropped.
func capText(s string, max int) string {
	if max <= 0 {
		return s
	}
	n := utf8.RuneCountInString(s)
	if n <= max {
		return s
	}
	r := []rune(s)
	return string(r[:max]) + fmt.Sprintf("…[%d chars truncated]", n-max)
}
