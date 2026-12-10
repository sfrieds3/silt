package mcpserver

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestCompactJSONIsCompact(t *testing.T) {
	got, err := compactJSON(map[string]any{
		"list":   []any{map[string]any{"a": 1, "b": "two"}},
		"nested": map[string]any{"deep": map[string]any{"x": "y"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	want := `{"list":[{"a":1,"b":"two"}],"nested":{"deep":{"x":"y"}}}`
	if string(got) != want {
		t.Errorf("compactJSON = %s, want %s", got, want)
	}
	if strings.ContainsAny(string(got), "\n") || strings.Contains(string(got), ": ") {
		t.Errorf("output is not compact: %q", got)
	}
}

func TestCompactJSONDropsEmptyMembers(t *testing.T) {
	got, err := compactJSON(map[string]any{
		"keep":    "x",
		"empty":   "",
		"null":    nil,
		"false":   false,
		"none":    []any{},
		"noobj":   map[string]any{},
		"zero":    0,
		"zeroF":   0.0,
		"list":    []any{"", false, 0, []any{}, map[string]any{}},
		"nested":  map[string]any{"drop": "", "keep": true},
		"seqZero": map[string]any{"seq": 0},
	})
	if err != nil {
		t.Fatal(err)
	}
	// Zeros stay (seq 0 and counts are meaningful) and array elements keep
	// their positions; only empty object members go.
	want := `{"keep":"x","list":["",false,0,[],{}],"nested":{"keep":true},"seqZero":{"seq":0},"zero":0,"zeroF":0}`
	if string(got) != want {
		t.Errorf("compactJSON = %s, want %s", got, want)
	}
}

func TestCompactJSONPreservesNumbers(t *testing.T) {
	// A large integer must survive the decode/encode round trip exactly.
	in := map[string]any{"big": int64(9007199254740993), "float": 0.10025154142922788}
	got, err := compactJSON(in)
	if err != nil {
		t.Fatal(err)
	}
	want := `{"big":9007199254740993,"float":0.10025154142922788}`
	if string(got) != want {
		t.Errorf("compactJSON = %s, want %s", got, want)
	}
	var back map[string]any
	if err := json.Unmarshal(got, &back); err != nil {
		t.Fatalf("output is not valid JSON: %v", err)
	}
}

func TestCompactJSONCapsLongText(t *testing.T) {
	long := strings.Repeat("x", 5000)
	got, err := compactJSON(map[string]any{
		"snippet": long,
		"text":    long,
		"other":   long,
	})
	if err != nil {
		t.Fatal(err)
	}
	var out map[string]string
	if err := json.Unmarshal(got, &out); err != nil {
		t.Fatal(err)
	}
	if n := len([]rune(out["snippet"])); n >= 5000 || !strings.Contains(out["snippet"], "chars truncated]") {
		t.Errorf("snippet not capped: %d runes", n)
	}
	if !strings.HasPrefix(out["snippet"], strings.Repeat("x", maxSnippetRunes)) {
		t.Errorf("snippet should keep its head")
	}
	if n := len([]rune(out["text"])); n >= 5000 || !strings.Contains(out["text"], "chars truncated]") {
		t.Errorf("text not capped: %d runes", n)
	}
	if out["other"] != long {
		t.Errorf("unrelated field should not be capped, got %d runes", len([]rune(out["other"])))
	}
}

func TestCompactJSONShortTextUnchanged(t *testing.T) {
	got, err := compactJSON(map[string]string{"snippet": "fix the flaky parser test"})
	if err != nil {
		t.Fatal(err)
	}
	if want := `{"snippet":"fix the flaky parser test"}`; string(got) != want {
		t.Errorf("compactJSON = %s, want %s", got, want)
	}
}
