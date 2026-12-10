package query

import (
	"math"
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

// The breakdown must name every signal and add up to the final score, so a
// caller can verify a rank instead of trusting it.
func TestRankHitsBreakdown(t *testing.T) {
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	recent := "2026-12-08T11:00:00Z"
	hits := []Hit{
		{Session: "s", Seq: 1, Role: "user", Kind: "message", TS: recent, Score: -2.0},
		{Session: "s", Seq: 10, Role: "tool", Kind: "tool_result", Tool: "bash", TS: recent, Score: -1.0},
		{Session: "s", Seq: 20, Role: "assistant", Kind: "tool_call", Tool: "edit", TS: recent, Score: -3.0},
	}
	got := rankHits(hits, 10, now)
	bySeq := map[int]Hit{}
	for _, h := range got {
		if h.Breakdown == nil {
			t.Fatalf("seq %d: no breakdown", h.Seq)
		}
		b := *h.Breakdown
		if sum := -b.BM25 + b.Role + b.Tool + b.Recency + b.Session; math.Abs(sum-h.Score) > 1e-9 {
			t.Errorf("seq %d: breakdown sums to %v, score is %v (%+v)", h.Seq, sum, h.Score, b)
		}
		bySeq[h.Seq] = h
	}
	want := map[int]struct{ role, tool, session float64 }{
		1:  {roleUserBoost, 0, -sessionRepeatPenalty},
		10: {roleToolPenalty, 0, -2 * sessionRepeatPenalty},
		20: {roleAssistantBoost, editToolBoost, 0},
	}
	raw := map[int]float64{1: -2.0, 10: -1.0, 20: -3.0}
	for seq, w := range want {
		b := bySeq[seq].Breakdown
		if b.Role != w.role || b.Tool != w.tool || b.Session != w.session {
			t.Errorf("seq %d breakdown = role %v tool %v session %v, want %v/%v/%v", seq, b.Role, b.Tool, b.Session, w.role, w.tool, w.session)
		}
		if b.BM25 != raw[seq] {
			t.Errorf("seq %d bm25 = %v, want raw score %v", seq, b.BM25, raw[seq])
		}
	}
}
