package query

import (
	"strings"
	"testing"
)

func TestShortKeepsHeadAndTail(t *testing.T) {
	if got := short("tiny", 10); got != "tiny" {
		t.Fatalf("short input: %q", got)
	}
	s := strings.Repeat("a", 100) + "TAILMARK"
	got := short(s, 20)
	if !strings.HasPrefix(got, "aaaaaaaaaa") || !strings.HasSuffix(got, "TAILMARK") {
		t.Fatalf("want head+tail, got %q", got)
	}
	if kept := len([]rune(strings.Replace(got, "…", "", 1))); kept != 20 {
		t.Fatalf("kept %d runes, want 20", kept)
	}
	if out := short("ééééé", 2); !strings.Contains(out, "é") {
		t.Fatalf("rune cut: %q", out)
	}
}
