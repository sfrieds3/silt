package pricing

import (
	"math"
	"testing"
)

func TestLookupLongestPrefixAndOverride(t *testing.T) {
	if r, ok := Lookup("claude-sonnet-4-5", nil); !ok || r.Input != 3 {
		t.Fatalf("built-in sonnet: %+v %v", r, ok)
	}
	// Provider prefixes are ignored.
	if r, ok := Lookup("anthropic/claude-opus-5-5", nil); !ok || r.Output != 75 {
		t.Fatalf("provider-prefixed opus: %+v %v", r, ok)
	}
	// The longest prefix wins.
	extra := []Rate{{Model: "claude-sonnet-4-5", Input: 7}}
	if r, ok := Lookup("claude-sonnet-4-5-20260101", extra); !ok || r.Input != 7 {
		t.Fatalf("override should win: %+v %v", r, ok)
	}
	if _, ok := Lookup("unknown-model", extra); ok {
		t.Fatal("unknown model matched")
	}
	if _, ok := Lookup("", extra); ok {
		t.Fatal("empty model matched")
	}
}

func TestCost(t *testing.T) {
	r := Rate{Model: "demo", Input: 3, Output: 15, CacheRead: 0.3, CacheWrite: 3.75}
	got := r.Cost(1_000_000, 1_000_000, 1_000_000, 1_000_000)
	want := 3.0 + 15.0 + 0.3 + 3.75
	if math.Abs(got-want) > 1e-9 {
		t.Fatalf("cost %v want %v", got, want)
	}
}
