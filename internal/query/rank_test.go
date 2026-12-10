package query

import (
	"testing"
	"time"
)

func TestRankHitsSignals(t *testing.T) {
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	recent := "2026-12-08T11:00:00Z"
	old := "2026-01-01T00:00:00Z"
	hits := []Hit{
		{Session: "old-user", Role: "user", Kind: "message", TS: old, Score: -2.0},
		{Session: "tool-output", Role: "tool", Kind: "tool_result", Tool: "bash", TS: recent, Score: -2.0},
		{Session: "edit", Role: "assistant", Kind: "tool_call", Tool: "edit", TS: recent, Score: -2.0},
		{Session: "recent-user", Role: "user", Kind: "message", TS: recent, Score: -2.1},
	}
	got := rankHits(hits, 10, now)
	want := []string{"recent-user", "edit", "old-user", "tool-output"}
	for i, w := range want {
		if got[i].Session != w {
			t.Fatalf("rank %d = %s, want %s (all: %+v)", i, got[i].Session, w, got)
		}
	}
}

func TestRankHitsSessionPenalty(t *testing.T) {
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	ts := "2026-12-08T11:00:00Z"
	hits := []Hit{
		{Session: "spam", Seq: 1, Role: "assistant", Kind: "message", TS: ts, Score: -3.0},
		{Session: "spam", Seq: 2, Role: "assistant", Kind: "message", TS: ts, Score: -3.0},
		{Session: "other", Seq: 3, Role: "assistant", Kind: "message", TS: ts, Score: -2.8},
	}
	got := rankHits(hits, 3, now)
	want := []string{"spam", "other"}
	for i, w := range want {
		if got[i].Session != w {
			t.Fatalf("rank %d = %s, want %s (all: %+v)", i, got[i].Session, w, got)
		}
	}
	if len(got) != len(want) || got[0].Duplicates != 1 {
		t.Fatalf("adjacent spam hit should collapse with a count: %+v", got)
	}
	if n := len(rankHits(hits, 1, now)); n != 1 {
		t.Fatalf("limit: got %d hits", n)
	}
}

func TestDedupeHitsCollapsesNearDuplicates(t *testing.T) {
	hits := []Hit{
		{Session: "a", Seq: 5, Snippet: "parser retry «attempt»"},
		{Session: "a", Seq: 6, Snippet: "parser retry «backoff»"},   // adjacent seq
		{Session: "a", Seq: 7, Snippet: "parser retry «exhausted»"}, // adjacent to 6
		{Session: "a", Seq: 30, Snippet: "parser retry «attempt»"},  // identical snippet, far seq
		{Session: "a", Seq: 50, Snippet: "unrelated"},
		{Session: "b", Seq: 5, Snippet: "parser retry «attempt»"}, // other session, same snippet
	}
	got := dedupeHits(hits)
	want := []struct {
		session   string
		seq, dups int
	}{
		{"a", 5, 3},
		{"a", 50, 0},
		{"b", 5, 0},
	}
	if len(got) != len(want) {
		t.Fatalf("got %d hits, want %d: %+v", len(got), len(want), got)
	}
	for i, w := range want {
		if got[i].Session != w.session || got[i].Seq != w.seq || got[i].Duplicates != w.dups {
			t.Fatalf("hit %d = %+v, want %+v", i, got[i], w)
		}
	}
}

func TestDedupeHitsKeepsDistinctNeighbours(t *testing.T) {
	hits := []Hit{
		{Session: "a", Seq: 5, Snippet: "one"},
		{Session: "a", Seq: 9, Snippet: "two"},
	}
	if got := dedupeHits(hits); len(got) != 2 || got[0].Duplicates != 0 || got[1].Duplicates != 0 {
		t.Fatalf("distinct hits collapsed: %+v", got)
	}
}
