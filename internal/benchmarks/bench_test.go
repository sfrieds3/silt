package benchmarks

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/sfrieds3/silt/internal/ingest"
	"github.com/sfrieds3/silt/internal/query"
	"github.com/sfrieds3/silt/internal/store"
)

// BenchmarkIndex measures a cold index of the synthetic corpus: parse every transcript,
// insert sessions and events, and maintain the FTS index.
func BenchmarkIndex(b *testing.B) {
	dir := corpus(b)
	c := benchConfig(dir)
	ctx := context.Background()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		s, err := store.Open(filepath.Join(b.TempDir(), "index.db"))
		if err != nil {
			b.Fatal(err)
		}
		ix := &ingest.Indexer{Store: s, Redact: ingest.NewRedactor(nil)}
		st := ix.Run(ctx, ingest.Targets(c))
		s.Close()
		if st.Events != eventCount() {
			b.Fatalf("indexed %d events, want %d (errors: %v)", st.Events, eventCount(), st.Errors)
		}
	}
}

// BenchmarkIndexAppend measures the incremental path: one transcript grows by a few lines
// and re-indexing resumes at the stored byte offset instead of re-parsing the file.
func BenchmarkIndexAppend(b *testing.B) {
	dir := b.TempDir()
	shared := corpus(b)
	if err := os.CopyFS(filepath.Join(dir, "sessions"), os.DirFS(filepath.Join(shared, "sessions"))); err != nil {
		b.Fatal(err)
	}
	c := benchConfig(dir)
	ctx := context.Background()
	s, err := store.Open(filepath.Join(dir, "index.db"))
	if err != nil {
		b.Fatal(err)
	}
	defer s.Close()
	ix := &ingest.Indexer{Store: s, Redact: ingest.NewRedactor(nil)}
	if st := ix.Run(ctx, ingest.Targets(c)); st.Events != eventCount() {
		b.Fatalf("initial index: %+v, want %d events", st, eventCount())
	}

	const perAppend = 20
	target := filepath.Join(dir, "sessions", "s000.jsonl")
	base := eventCount() + 1_000
	ts := time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if err := appendEvents(target, base+i*perAppend, perAppend, ts); err != nil {
			b.Fatal(err)
		}
		st := ix.Run(ctx, ingest.Targets(c))
		if st.Events != perAppend || st.Changed != 1 {
			b.Fatalf("append %d: %+v, want %d new events in 1 changed file (full re-parse?)", i, st, perAppend)
		}
	}
}

// BenchmarkSearch measures FTS5 queries over the indexed corpus, from one term to
// filtered and role-restricted searches.
func BenchmarkSearch(b *testing.B) {
	_, q, _ := indexed(b)
	ctx := context.Background()
	cases := []struct {
		name string
		text string
		opts query.SearchOpts
	}{
		{"single-term", "parser", query.SearchOpts{Limit: 20}},
		{"multi-term", "parser index", query.SearchOpts{Limit: 20}},
		{"rare-term", "needle", query.SearchOpts{Limit: 20}},
		{"project-filter", "parser", query.SearchOpts{Filter: query.Filter{Project: "/work/project-00"}, Limit: 20}},
		{"role-filter", "parser", query.SearchOpts{Role: "user", Limit: 20}},
	}
	for _, c := range cases {
		b.Run(c.name, func(b *testing.B) {
			for i := 0; i < b.N; i++ {
				hits, err := q.Search(ctx, c.text, c.opts)
				if err != nil {
					b.Fatal(err)
				}
				if len(hits) == 0 {
					b.Fatal("no hits")
				}
			}
		})
	}
}

// BenchmarkRead measures rendering a session window: around a seq, an explicit range,
// with raw transcript lines, and a large capped window.
func BenchmarkRead(b *testing.B) {
	_, q, session := indexed(b)
	ctx := context.Background()
	cases := []struct {
		name string
		opts query.ReadOpts
	}{
		{"around", query.ReadOpts{Around: 100, Context: 6}},
		{"window", query.ReadOpts{From: 1, To: 100}},
		{"raw", query.ReadOpts{From: 1, To: 20, Raw: true}},
		{"large-window", query.ReadOpts{From: 1, To: 500, MaxBytes: 400000}},
	}
	for _, c := range cases {
		b.Run(c.name, func(b *testing.B) {
			for i := 0; i < b.N; i++ {
				out, err := q.Read(ctx, session, c.opts)
				if err != nil {
					b.Fatal(err)
				}
				if out == "" {
					b.Fatal("empty read")
				}
			}
		})
	}
}
