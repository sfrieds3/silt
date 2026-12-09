package query_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/sfrieds3/silt/internal/config"
	"github.com/sfrieds3/silt/internal/query"
)

// evalCorpus is a small judged set: each query has one event that should rank first.
// It exercises the signals bm25 ignores: who wrote the text (role), what produced it
// (tool), and when it happened (recency).
func evalCorpus(t *testing.T) query.Q {
	t.Helper()
	root := t.TempDir()
	src := filepath.Join(root, "logs")
	if err := os.MkdirAll(src, 0o700); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	ts := func(daysAgo int) string {
		return now.Add(-time.Duration(daysAgo) * 24 * time.Hour).Format("2006-01-02T15:04:05.000Z")
	}
	rec := func(session string, daysAgo int, role, kind, tool, text string) string {
		return fmt.Sprintf(`{"session":%q,"ts":%q,"role":%q,"kind":%q,"tool":%q,"text":%q}`,
			session, ts(daysAgo), role, kind, tool, text)
	}
	lines := []string{
		// A user prompt should outrank repeated tool output for the same words.
		rec("sess-prompt", 2, "user", "message", "", "parser panic on empty input"),
		rec("sess-output", 1, "tool", "tool_result", "bash", "parser panic parser panic parser panic"),
		rec("sess-output", 1, "tool", "tool_result", "bash", "parser panic again in the log"),
		// A file edit should outrank a shell result that merely mentions the word.
		rec("sess-shell", 1, "tool", "tool_result", "bash", "widget test failed"),
		rec("sess-edit", 2, "assistant", "tool_call", "edit", "widget guard in widget.go"),
		// Equal text from the same role: the newer session should win.
		rec("sess-old", 400, "user", "message", "", "flaky test in checkout"),
		rec("sess-new", 1, "user", "message", "", "flaky test in checkout"),
		// A user question should outrank an assistant restatement.
		rec("sess-ask", 3, "user", "message", "", "why is deploy retrying"),
		rec("sess-answer", 2, "assistant", "message", "", "deploy retrying because of the token"),
	}
	body := ""
	for _, l := range lines {
		body += l + "\n"
	}
	if err := os.WriteFile(filepath.Join(src, "eval.jsonl"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	c := &config.Config{Host: "box", Index: filepath.Join(root, "index.db"),
		Sources: []config.Source{{Name: "demo", Adapter: "generic-jsonl", Root: src, Include: []string{"*.jsonl"}}}}
	index(t, c)
	return ro(t, c)
}

func TestSearchRankingEval(t *testing.T) {
	q := evalCorpus(t)
	ctx := context.Background()
	cases := []struct{ query, gold string }{
		{"parser panic", "sess-prompt"},
		{"widget", "sess-edit"},
		{"flaky test", "sess-new"},
		{"deploy retrying", "sess-ask"},
	}
	mrr := 0.0
	for _, tc := range cases {
		hits, err := q.Search(ctx, tc.query, query.SearchOpts{Limit: 10})
		if err != nil {
			t.Fatal(err)
		}
		rank := 0
		for i, h := range hits {
			if h.Session == "box/demo/"+tc.gold {
				rank = i + 1
				break
			}
		}
		if rank == 0 {
			t.Errorf("%q: gold %s not in top %d", tc.query, tc.gold, len(hits))
			continue
		}
		if rank != 1 {
			t.Errorf("%q: gold %s ranked %d, want 1", tc.query, tc.gold, rank)
		}
		mrr += 1 / float64(rank)
	}
	mrr /= float64(len(cases))
	t.Logf("MRR %.3f", mrr)
	if mrr < 0.99 {
		t.Errorf("MRR %.3f, want >= 0.99", mrr)
	}
}
