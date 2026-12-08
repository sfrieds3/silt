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
	want := []string{"spam", "other", "spam"}
	for i, w := range want {
		if got[i].Session != w {
			t.Fatalf("rank %d = %s, want %s (all: %+v)", i, got[i].Session, w, got)
		}
	}
	if n := len(rankHits(hits, 1, now)); n != 1 {
		t.Fatalf("limit: got %d hits", n)
	}
}
