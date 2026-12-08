// Package benchmarks measures silt end to end on a synthetic transcript corpus: a full
// index, an incremental append, and the search and read paths against the resulting index.
// Run it with scripts/bench.sh (SILT_BENCH_EVENTS scales the corpus).
package benchmarks

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sfrieds3/silt/internal/config"
	"github.com/sfrieds3/silt/internal/ingest"
	"github.com/sfrieds3/silt/internal/query"
	"github.com/sfrieds3/silt/internal/store"
)

const (
	host          = "bench"
	sourceName    = "pi"
	eventsPerFile = 500
	piTime        = "2006-01-02T15:04:05.000Z"
)

var tools = []string{"bash", "read", "grep", "edit"}

// eventCount is the synthetic corpus size: a few hundred thousand events by default,
// enough for the FTS index and the sessions table to have realistic depth.
func eventCount() int {
	if v := os.Getenv("SILT_BENCH_EVENTS"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			return n
		}
	}
	return 200_000
}

// benchConfig points an indexer at root's synthetic sessions with a throwaway index.
func benchConfig(root string) *config.Config {
	return &config.Config{
		Host:  host,
		Index: filepath.Join(root, "index.db"),
		Sources: []config.Source{{
			Name: sourceName, Adapter: "pi",
			Root: filepath.Join(root, "sessions"), Include: []string{"*.jsonl"},
		}},
	}
}

// writeCorpus writes n events as Pi transcripts under root/sessions, splitting them into
// files of eventsPerFile events. Content is deterministic: a mix of user prompts,
// assistant text, tool calls, and tool results, with a rare "needle" term every 1000 events.
func writeCorpus(root string, n int) error {
	src := filepath.Join(root, "sessions")
	if err := os.MkdirAll(src, 0o700); err != nil {
		return err
	}
	base := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	for f, written := 0, 0; written < n; f++ {
		id := fmt.Sprintf("bench-%03d", f)
		ts := base.Add(time.Duration(f) * time.Hour)
		var b strings.Builder
		b.WriteString(jsonLine(map[string]any{
			"type": "session", "id": id, "timestamp": ts.Format(piTime),
			"cwd": fmt.Sprintf("/work/project-%02d", f%8),
		}))
		count := min(eventsPerFile, n-written)
		for i := 0; i < count; i++ {
			ts = ts.Add(time.Second)
			b.WriteString(eventLine(written+i, ts, id))
		}
		if err := os.WriteFile(filepath.Join(src, fmt.Sprintf("s%03d.jsonl", f)), []byte(b.String()), 0o600); err != nil {
			return err
		}
		written += count
	}
	return nil
}

// eventLine renders one Pi message line for event seq.
func eventLine(seq int, ts time.Time, session string) string {
	stamp := ts.Format(piTime)
	id := fmt.Sprintf("%s-%d", session, seq)
	rare := ""
	if seq%1000 == 0 {
		rare = " needle"
	}
	switch seq % 10 {
	case 0:
		return jsonLine(message(id, stamp, map[string]any{
			"role":    "user",
			"content": []any{textBlock(fmt.Sprintf("why does the parser fail on line %d when the index is rebuilt?%s", seq, rare))},
		}))
	case 1, 2, 3:
		return jsonLine(message(id, stamp, map[string]any{
			"role": "assistant", "model": "demo-model",
			"content": []any{textBlock(fmt.Sprintf("the parser reads the transcript incrementally and updates the index; see parseLine%d for details%s", seq, rare))},
		}))
	case 4, 5:
		tool := tools[seq%len(tools)]
		return jsonLine(message(id, stamp, map[string]any{
			"role": "assistant", "model": "demo-model",
			"content": []any{map[string]any{
				"type": "toolCall", "id": "call-" + id, "name": tool,
				"arguments": map[string]any{"command": "go test ./internal/query"},
			}},
		}))
	default:
		tool := tools[seq%len(tools)]
		return jsonLine(message(id, stamp, map[string]any{
			"role": "toolResult", "toolCallId": "call-" + id, "toolName": tool,
			"content": []any{textBlock(fmt.Sprintf("ok %s: 12 passed in 0.4s (event %d)%s", tool, seq, rare))},
		}))
	}
}

func message(id, ts string, msg map[string]any) map[string]any {
	return map[string]any{"type": "message", "id": id, "timestamp": ts, "message": msg}
}

func textBlock(s string) map[string]any { return map[string]any{"type": "text", "text": s} }

func jsonLine(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return string(b) + "\n"
}

// appendEvents appends count complete Pi message lines to path, numbering their ids from
// base, and leaves the file ending in a newline so the next parse consumes every line.
func appendEvents(path string, base, count int, ts time.Time) error {
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		return err
	}
	defer f.Close()
	var b strings.Builder
	for i := 0; i < count; i++ {
		b.WriteString(eventLine(base+i, ts.Add(time.Duration(i)*time.Second), "appended"))
	}
	_, err = f.WriteString(b.String())
	return err
}

var (
	corpusOnce sync.Once
	corpusRoot string
	corpusErr  error

	indexOnce    sync.Once
	indexStore   *store.Store
	indexQuery   query.Q
	indexSession string
	indexErr     error
)

// corpusDir builds the shared synthetic corpus once per benchmark process.
func corpusDir() (string, error) {
	corpusOnce.Do(func() {
		corpusRoot, corpusErr = os.MkdirTemp("", "silt-bench-")
		if corpusErr != nil {
			return
		}
		corpusErr = writeCorpus(corpusRoot, eventCount())
	})
	return corpusRoot, corpusErr
}

func corpus(tb testing.TB) string {
	tb.Helper()
	dir, err := corpusDir()
	if err != nil {
		tb.Fatal(err)
	}
	return dir
}

// indexed builds the shared read-mostly index once and returns it with a session id that
// has a full file's worth of events.
func indexed(b *testing.B) (*store.Store, query.Q, string) {
	b.Helper()
	indexOnce.Do(func() {
		dir, err := corpusDir()
		if err != nil {
			indexErr = err
			return
		}
		s, err := store.Open(filepath.Join(dir, "index.db"))
		if err != nil {
			indexErr = err
			return
		}
		indexStore = s
		indexQuery = query.Q{DB: s.DB}
		ix := &ingest.Indexer{Store: s, Redact: ingest.NewRedactor(nil)}
		st := ix.Run(context.Background(), ingest.Targets(benchConfig(dir)))
		if st.Events != eventCount() {
			indexErr = fmt.Errorf("indexed %d events, want %d (errors: %v)", st.Events, eventCount(), st.Errors)
			return
		}
		rows, err := indexQuery.Sessions(context.Background(), query.Filter{}, 50)
		if err != nil || len(rows) == 0 {
			indexErr = fmt.Errorf("list sessions: %v (rows: %d)", err, len(rows))
			return
		}
		indexSession = rows[0].ID
	})
	if indexErr != nil {
		b.Fatal(indexErr)
	}
	return indexStore, indexQuery, indexSession
}

func TestMain(m *testing.M) {
	code := m.Run()
	if indexStore != nil {
		indexStore.Close()
	}
	if corpusRoot != "" {
		os.RemoveAll(corpusRoot)
	}
	os.Exit(code)
}

// TestSyntheticCorpusIndexes keeps the benchmark fixture honest: the corpus indexes to the
// expected event count, search and read return content, and an append re-indexes only the
// new lines, which is the path BenchmarkIndexAppend measures.
func TestSyntheticCorpusIndexes(t *testing.T) {
	const n = 600
	dir := t.TempDir()
	if err := writeCorpus(dir, n); err != nil {
		t.Fatal(err)
	}
	s, err := store.Open(filepath.Join(dir, "index.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ix := &ingest.Indexer{Store: s, Redact: ingest.NewRedactor(nil)}
	ctx := context.Background()
	c := benchConfig(dir)
	if st := ix.Run(ctx, ingest.Targets(c)); st.Events != n || len(st.Errors) > 0 {
		t.Fatalf("index = %+v, want %d events and no errors", st, n)
	}
	q := query.Q{DB: s.DB}
	hits, err := q.Search(ctx, "parser index", query.SearchOpts{Limit: 5})
	if err != nil || len(hits) == 0 {
		t.Fatalf("search = %d hits, %v; want hits", len(hits), err)
	}
	rows, err := q.Sessions(ctx, query.Filter{}, 5)
	if err != nil || len(rows) == 0 {
		t.Fatalf("sessions = %d rows, %v; want rows", len(rows), err)
	}
	out, err := q.Read(ctx, rows[0].ID, query.ReadOpts{Around: 10, Context: 2})
	if err != nil || !strings.Contains(out, "parser") {
		t.Fatalf("read = %q, %v; want parser text", out, err)
	}

	path := filepath.Join(dir, "sessions", "s000.jsonl")
	if err := appendEvents(path, 10_000, 5, time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC)); err != nil {
		t.Fatal(err)
	}
	st := ix.Run(ctx, ingest.Targets(c))
	if st.Events != 5 || st.Changed != 1 || len(st.Errors) > 0 {
		t.Fatalf("append reindex = %+v, want 5 new events in 1 changed file", st)
	}
}
