// Command silt indexes coding-agent transcripts and lets agents search them.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"runtime/debug"
	"strings"
	gosync "sync"
	"text/tabwriter"
	"time"

	"github.com/sfrieds3/silt/internal/config"
	"github.com/sfrieds3/silt/internal/ingest"
	"github.com/sfrieds3/silt/internal/mcpserver"
	"github.com/sfrieds3/silt/internal/query"
	"github.com/sfrieds3/silt/internal/store"
	"github.com/sfrieds3/silt/internal/sync"
)

var version = "dev"

const usage = `silt — search every past coding-agent session.

Usage:
  silt index [--force] [--dry-run] [--quiet]   refresh the index from configured sources
  silt sync [--remote NAME] [--dry-run] [--verbose] [--json]   rsync remote transcripts into the mirror, then index
  silt sessions [filters] [-n N]          list sessions, newest first
  silt search QUERY [filters] [--role R] [-n N] [--context N] [--fts]
  silt grep PATTERN [filters] [--role R] [-n N] [--context N]
  silt read SESSION [--around SEQ] [-C N] [--from SEQ] [--to SEQ] [--raw]
  silt resume SESSION                     print the command that reopens a session
  silt sql "SELECT ..."                    read-only SQL (silt schema for tables)
  silt schema                              print the SQL schema
  silt stats                               sessions/events per host and source
  silt cost [filters] [--by session|project|model] [-n N]   tokens and estimated spend
  silt mcp [--refresh] [--refresh-interval DUR]  MCP server on stdio (tools: silt_search/grep/sql)
  silt config [init|path|show]             manage ~/.config/silt/config.toml
  silt version

Filters: --project DIR|all|. (default all)  --host H  --source S  --kind main|subagent|side
         --tool T  --model M  --branch B  --cwd DIR
         --since 7d|2026-01-31  --until ...  --session ID  --exclude-session ID
Global:  --config PATH  --index PATH  --json
`

type globals struct {
	cfgPath, index string
	json           bool
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	if version == "dev" {
		// `go install …@vX.Y.Z` builds carry the module version; release binaries set it via -ldflags.
		if bi, ok := debug.ReadBuildInfo(); ok && bi.Main.Version != "" && bi.Main.Version != "(devel)" {
			version = strings.TrimPrefix(bi.Main.Version, "v")
		}
	}
	mcpserver.Version = version
	store.Version = version
	if err := run(ctx, os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "silt:", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string, out io.Writer) error {
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" || args[0] == "help" {
		fmt.Fprint(out, usage)
		return nil
	}
	cmd, rest := args[0], args[1:]
	switch cmd {
	case "version", "--version":
		fmt.Fprintln(out, "silt", version)
		return nil
	case "index":
		return cmdIndex(ctx, rest, out)
	case "sync":
		return cmdSync(ctx, rest, out)
	case "sessions", "ls":
		return cmdSessions(ctx, rest, out)
	case "search", "s":
		return cmdSearch(ctx, rest, out)
	case "grep", "g":
		return cmdGrep(ctx, rest, out)
	case "read", "show":
		return cmdRead(ctx, rest, out)
	case "resume":
		return cmdResume(ctx, rest, out)
	case "sql", "query":
		return cmdSQL(ctx, rest, out)
	case "schema":
		fmt.Fprintln(out, query.Schema)
		return nil
	case "stats":
		return cmdStats(ctx, rest, out)
	case "cost":
		return cmdCost(ctx, rest, out)
	case "mcp":
		return cmdMCP(ctx, rest)
	case "config":
		return cmdConfig(rest, out)
	}
	return fmt.Errorf("unknown command %q (see silt --help)", cmd)
}

func newFlags(name string, g *globals) *flag.FlagSet {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.StringVar(&g.cfgPath, "config", "", "config file")
	fs.StringVar(&g.index, "index", "", "index db path")
	fs.BoolVar(&g.json, "json", false, "JSON output")
	return fs
}

func filterFlags(fs *flag.FlagSet, f *query.Filter) {
	fs.StringVar(&f.Project, "project", "", "project dir, '.' for cwd, or 'all'")
	fs.StringVar(&f.Host, "host", "", "host label")
	fs.StringVar(&f.Source, "source", "", "source name")
	fs.StringVar(&f.Kind, "kind", "", "main|subagent|side")
	fs.StringVar(&f.Tool, "tool", "", "event tool, e.g. bash or edit")
	fs.StringVar(&f.Model, "model", "", "model id")
	fs.StringVar(&f.Branch, "branch", "", "git branch")
	fs.StringVar(&f.Cwd, "cwd", "", "working directory ('.' for cwd)")
	fs.StringVar(&f.Since, "since", "", "e.g. 7d or 2026-01-31")
	fs.StringVar(&f.Until, "until", "", "e.g. 2026-02-01")
	fs.StringVar(&f.Session, "session", "", "session id")
	fs.StringVar(&f.Exclude, "exclude-session", "", "session id to omit")
}

// parse allows flags before and after positional args.
func parse(fs *flag.FlagSet, args []string) ([]string, error) {
	var pos []string
	for {
		if err := fs.Parse(args); err != nil {
			return nil, err
		}
		args = fs.Args()
		if len(args) == 0 {
			return pos, nil
		}
		pos = append(pos, args[0])
		args = args[1:]
	}
}

func loadCfg(g globals) (*config.Config, error) {
	c, err := config.Load(g.cfgPath)
	if err != nil {
		return nil, err
	}
	if g.index != "" {
		c.Index = config.Expand(g.index)
	}
	if c.Index == "" {
		c.Index = store.DefaultPath()
	}
	return c, nil
}

// warnIndex prints advisory health problems from a read-only open. The index is a cache,
// so a stale or foreign index is a warning with the fix, never a failed command.
func warnIndex(s *store.Store) {
	for _, w := range s.Warnings() {
		fmt.Fprintln(os.Stderr, "silt: warning:", w)
	}
}

func openRO(g globals) (query.Q, func(), error) {
	c, err := loadCfg(g)
	if err != nil {
		return query.Q{}, nil, err
	}
	s, err := store.OpenReadOnly(c.Index)
	if err != nil {
		return query.Q{}, nil, err
	}
	warnIndex(s)
	return query.Q{DB: s.DB}, func() { s.Close() }, nil
}

func normProject(f *query.Filter) {
	if f.Project == "." {
		if wd, err := os.Getwd(); err == nil {
			f.Project = wd
		}
	}
}

func cmdIndex(ctx context.Context, args []string, out io.Writer) error {
	var g globals
	fs := newFlags("index", &g)
	force := fs.Bool("force", false, "re-parse every file")
	dry := fs.Bool("dry-run", false, "show what would be re-indexed or removed without writing")
	quiet := fs.Bool("quiet", false, "no output unless errors")
	if _, err := parse(fs, args); err != nil {
		return err
	}
	c, err := loadCfg(g)
	if err != nil {
		return err
	}
	var progress func(ingest.Progress)
	if !*quiet && !g.json && isTTY(os.Stderr) {
		progress = indexProgress(os.Stderr, *dry)
	}
	if *dry {
		st, err := dryIndex(ctx, c, *force, progress)
		if err != nil {
			return err
		}
		return report(out, g, st, *quiet, true)
	}
	st, err := indexOnce(ctx, c, *force, true, progress)
	if err != nil {
		return err
	}
	return report(out, g, st, *quiet, false)
}

// dryIndex runs the same walk and file-state check as a real pass against a read-only
// index, so it reports what would be re-indexed or removed without writing.
func dryIndex(ctx context.Context, c *config.Config, force bool, progress func(ingest.Progress)) (ingest.Stats, error) {
	s, cleanup, err := openDryRunStore(c)
	if err != nil {
		return ingest.Stats{}, err
	}
	defer cleanup()
	ix := &ingest.Indexer{Store: s, Redact: ingest.NewRedactor(c.Redact), Force: force, DryRun: true, Progress: progress}
	return ix.Run(ctx, ingest.Targets(c)), nil
}

// openDryRunStore opens the index read-only. Before the first real index there is
// nothing to read, so an empty temporary store stands in and the walk still reports
// every file as new without touching the configured index path.
func openDryRunStore(c *config.Config) (*store.Store, func(), error) {
	if _, err := os.Stat(c.Index); err == nil {
		s, err := store.OpenReadOnly(c.Index)
		if err != nil {
			return nil, nil, err
		}
		return s, func() { s.Close() }, nil
	} else if !os.IsNotExist(err) {
		return nil, nil, err
	}
	dir, err := os.MkdirTemp("", "silt-dry-run-")
	if err != nil {
		return nil, nil, err
	}
	s, err := store.Open(filepath.Join(dir, "index.db"))
	if err != nil {
		os.RemoveAll(dir)
		return nil, nil, err
	}
	return s, func() { s.Close(); os.RemoveAll(dir) }, nil
}

// indexProgress draws one updating status line on a TTY, so a long pass (especially
// --force) shows it is still working. Each target ends with a final line.
func indexProgress(w io.Writer, dry bool) func(ingest.Progress) {
	start := time.Now()
	verb := "re-indexed"
	if dry {
		verb = "would re-index"
	}
	return func(p ingest.Progress) {
		label := p.Host
		if p.Source != "" {
			label += "/" + p.Source
		}
		line := fmt.Sprintf("indexing %s: %d files, %d %s", label, p.Files, p.Changed, verb)
		if p.Sessions > 0 || p.Events > 0 {
			line += fmt.Sprintf(" (%d sessions, %d events)", p.Sessions, p.Events)
		}
		if p.Removed > 0 {
			line += fmt.Sprintf(", %d removed", p.Removed)
		}
		line += " " + time.Since(start).Round(time.Second).String()
		fmt.Fprintf(w, "\r\033[K%s", line)
		if p.Done {
			fmt.Fprintln(w)
		}
	}
}

// indexOnce runs one indexing pass under the index-wide lock. With wait=false it returns
// store.ErrLocked immediately if another process is indexing (whose pass will be just as fresh).
func indexOnce(ctx context.Context, c *config.Config, force, wait bool, progress func(ingest.Progress)) (ingest.Stats, error) {
	var st ingest.Stats
	err := withIndexer(ctx, c, force, wait, func(ix *ingest.Indexer) {
		ix.Progress = progress
		st = ix.Run(ctx, ingest.Targets(c))
	})
	return st, err
}

func withIndexer(ctx context.Context, c *config.Config, force, wait bool, fn func(*ingest.Indexer)) error {
	unlock, err := store.Lock(c.Index, false)
	if errors.Is(err, store.ErrLocked) && wait {
		fmt.Fprintln(os.Stderr, "silt: waiting for another silt process to finish indexing…")
		unlock, err = store.Lock(c.Index, true)
	}
	if err != nil {
		return err
	}
	defer unlock()
	s, err := store.Open(c.Index)
	if err != nil {
		return err
	}
	defer s.Close()
	fn(&ingest.Indexer{Store: s, Redact: ingest.NewRedactor(c.Redact), Force: force})
	return nil
}

func report(out io.Writer, g globals, st ingest.Stats, quiet, dry bool) error {
	if g.json {
		return writeJSON(out, st)
	}
	if !quiet || len(st.Errors) > 0 {
		if dry {
			fmt.Fprintf(out, "scanned %d files: %d would be re-indexed, %d would be removed\n", st.Files, st.Changed, st.Removed)
		} else {
			fmt.Fprintf(out, "scanned %d files: %d re-indexed (%d sessions, %d events), %d removed\n", st.Files, st.Changed, st.Sessions, st.Events, st.Removed)
		}
	}
	for _, e := range st.Errors {
		fmt.Fprintln(os.Stderr, "  error:", e)
	}
	return nil
}

func cmdSync(ctx context.Context, args []string, out io.Writer) error {
	var g globals
	fs := newFlags("sync", &g)
	remote := fs.String("remote", "", "only this remote")
	dry := fs.Bool("dry-run", false, "show what rsync would copy")
	noIndex := fs.Bool("no-index", false, "skip indexing afterwards")
	verbose := fs.Bool("verbose", false, "print the rsync command and raw output")
	if _, err := parse(fs, args); err != nil {
		return err
	}
	c, err := loadCfg(g)
	if err != nil {
		return err
	}
	if len(c.Remotes) == 0 {
		return fmt.Errorf("no [[remote]] in %s (see silt config init)", c.Path())
	}
	opts := sync.Options{Only: *remote, DryRun: *dry, Verbose: *verbose}
	if *verbose {
		opts.Log = func(f string, a ...any) { fmt.Fprintf(os.Stderr, f+"\n", a...) }
	}
	if !g.json && !*verbose && isTTY(out) && isTTY(os.Stderr) {
		opts.Progress = func(label string) func() { return spinner(os.Stderr, label) }
	}
	var indexProg func(ingest.Progress)
	if !g.json && isTTY(os.Stderr) {
		indexProg = indexProgress(os.Stderr, false)
	}
	results := sync.Run(ctx, c, opts)

	failed, synced := 0, 0
	for _, r := range results {
		switch {
		case r.Err != nil:
			failed++
		case !r.Skipped:
			synced++
		}
	}
	doIndex := !*dry && !*noIndex
	failure := func() error {
		if failed > 0 {
			return fmt.Errorf("%d remote sync(s) failed", failed)
		}
		return nil
	}
	if g.json {
		var hosts []hostStats
		if doIndex {
			if hosts, err = indexByHost(ctx, c, false, true, indexProg); err != nil {
				return err
			}
		}
		if err := writeJSON(out, syncJSON(results, hosts)); err != nil {
			return err
		}
		return failure()
	}
	printSyncSummary(out, results)
	if synced == 0 && failed == 0 {
		fmt.Fprintln(out, "nothing to sync (no matching remote, or no transcript directories found there)")
	}
	if doIndex {
		hosts, err := indexByHost(ctx, c, false, true, indexProg)
		if err != nil {
			return err
		}
		printIndexSummary(out, hosts)
	}
	return failure()
}

// hostStats is one host's share of an index pass, so sync can attribute new
// sessions and events to the remote they came from.
type hostStats struct {
	Host  string
	Stats ingest.Stats
}

func indexByHost(ctx context.Context, c *config.Config, force, wait bool, progress func(ingest.Progress)) ([]hostStats, error) {
	var out []hostStats
	err := withIndexer(ctx, c, force, wait, func(ix *ingest.Indexer) {
		ix.Progress = progress
		var order []string
		groups := map[string][]ingest.Target{}
		for _, t := range ingest.Targets(c) {
			if _, ok := groups[t.Host]; !ok {
				order = append(order, t.Host)
			}
			groups[t.Host] = append(groups[t.Host], t)
		}
		for _, h := range order {
			out = append(out, hostStats{Host: h, Stats: ix.Run(ctx, groups[h])})
		}
	})
	return out, err
}

func printSyncSummary(out io.Writer, results []sync.Result) {
	tw := tabwriter.NewWriter(out, 0, 2, 2, ' ', 0)
	for _, r := range results {
		var detail string
		switch r.State() {
		case "synced", "would-sync":
			detail = fmt.Sprintf("%d %s, %s", r.Files, plural(r.Files, "transcript"), formatBytes(r.Bytes))
		case "up-to-date":
			detail = "no changes"
		case "failed":
			detail = r.Err.Error()
		}
		line := fmt.Sprintf("%s/%s\t%s", r.Remote, r.Source, r.Summary())
		if detail != "" {
			line += "\t" + detail
		}
		if r.Duration > 0 {
			line += fmt.Sprintf("\t%s", r.Duration.Round(100*time.Millisecond))
		}
		fmt.Fprintln(tw, line)
	}
	tw.Flush()
	for _, r := range results {
		if r.Err == nil {
			continue
		}
		if tail := r.StderrTail(); tail != "" {
			for _, l := range strings.Split(tail, "\n") {
				fmt.Fprintf(out, "  %s\n", l)
			}
		}
		fmt.Fprintf(out, "  hint: %s\n", r.Hint())
	}
}

func printIndexSummary(out io.Writer, hosts []hostStats) {
	shown := false
	for _, h := range hosts {
		st := h.Stats
		if st.Changed == 0 && st.Removed == 0 && st.Sessions == 0 && st.Events == 0 && len(st.Errors) == 0 {
			continue
		}
		shown = true
		var parts []string
		if st.Sessions > 0 {
			parts = append(parts, fmt.Sprintf("+%d %s", st.Sessions, plural(st.Sessions, "session")))
		}
		if st.Events > 0 {
			parts = append(parts, fmt.Sprintf("+%d events", st.Events))
		}
		if st.Removed > 0 {
			parts = append(parts, fmt.Sprintf("-%d removed", st.Removed))
		}
		if len(parts) == 0 {
			parts = append(parts, "no new sessions")
		}
		fmt.Fprintf(out, "%s: %s\n", h.Host, strings.Join(parts, ", "))
		for _, e := range st.Errors {
			fmt.Fprintf(out, "  %s: error: %s\n", h.Host, e)
		}
	}
	if !shown {
		fmt.Fprintln(out, "index: up to date")
	}
}

type syncSourceJSON struct {
	Remote  string  `json:"remote"`
	Source  string  `json:"source"`
	Status  string  `json:"status"`
	Files   int     `json:"files"`
	Bytes   int64   `json:"bytes"`
	Seconds float64 `json:"seconds"`
	Error   string  `json:"error,omitempty"`
	Stderr  string  `json:"stderr,omitempty"`
	Hint    string  `json:"hint,omitempty"`
}

type syncIndexJSON struct {
	Host     string   `json:"host"`
	Files    int      `json:"files"`
	Changed  int      `json:"changed"`
	Removed  int      `json:"removed"`
	Sessions int      `json:"sessions"`
	Events   int      `json:"events"`
	Errors   []string `json:"errors,omitempty"`
}

type syncDoc struct {
	Sources []syncSourceJSON `json:"sources"`
	Index   []syncIndexJSON  `json:"index,omitempty"`
}

func syncJSON(results []sync.Result, hosts []hostStats) syncDoc {
	doc := syncDoc{Sources: []syncSourceJSON{}}
	for _, r := range results {
		row := syncSourceJSON{Remote: r.Remote, Source: r.Source, Status: r.State(), Files: r.Files, Bytes: r.Bytes, Seconds: r.Duration.Seconds()}
		if r.Err != nil {
			row.Error = r.Err.Error()
			row.Stderr = r.StderrTail()
			row.Hint = r.Hint()
		}
		doc.Sources = append(doc.Sources, row)
	}
	for _, h := range hosts {
		doc.Index = append(doc.Index, syncIndexJSON{Host: h.Host, Files: h.Stats.Files, Changed: h.Stats.Changed, Removed: h.Stats.Removed, Sessions: h.Stats.Sessions, Events: h.Stats.Events, Errors: h.Stats.Errors})
	}
	return doc
}

func isTTY(w io.Writer) bool {
	f, ok := w.(*os.File)
	if !ok {
		return false
	}
	fi, err := f.Stat()
	return err == nil && fi.Mode()&os.ModeCharDevice != 0
}

// spinner shows a one-line progress display until the returned stop function is called.
func spinner(w io.Writer, label string) func() {
	done := make(chan struct{})
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		frames := []string{"⠋", "⠙", "⠹", "⠸", "⠼", "⠴", "⠦", "⠧", "⠇", "⠏"}
		start := time.Now()
		t := time.NewTicker(100 * time.Millisecond)
		defer t.Stop()
		for i := 0; ; i++ {
			select {
			case <-done:
				return
			case <-t.C:
				fmt.Fprintf(w, "\r\033[K%s syncing %s %s", frames[i%len(frames)], label, time.Since(start).Round(time.Second))
			}
		}
	}()
	return func() {
		close(done)
		<-stopped
		fmt.Fprint(w, "\r\033[K")
	}
}

func formatBytes(n int64) string {
	switch {
	case n < 1024:
		return fmt.Sprintf("%d B", n)
	case n < 1024*1024:
		return fmt.Sprintf("%.1f KB", float64(n)/1024)
	default:
		return fmt.Sprintf("%.1f MB", float64(n)/(1024*1024))
	}
}

func plural(n int, word string) string {
	if n == 1 {
		return word
	}
	return word + "s"
}

func cmdSessions(ctx context.Context, args []string, out io.Writer) error {
	var g globals
	var f query.Filter
	fs := newFlags("sessions", &g)
	filterFlags(fs, &f)
	n := fs.Int("n", 20, "limit")
	if _, err := parse(fs, args); err != nil {
		return err
	}
	normProject(&f)
	q, done, err := openRO(g)
	if err != nil {
		return err
	}
	defer done()
	rows, err := q.Sessions(ctx, f, *n)
	if err != nil || g.json {
		return orJSON(out, rows, err)
	}
	tw := tabwriter.NewWriter(out, 0, 2, 2, ' ', 0)
	fmt.Fprintln(tw, "ENDED\tSOURCE\tPROJECT\tEVENTS\tTITLE / FIRST PROMPT\tID")
	for _, r := range rows {
		title := r.Title
		if title == "" {
			title = r.FirstPrompt
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%d\t%s\t%s\n", day(r.EndedAt), hostSource(r.Host, r.Source, r.Kind), filepath.Base(r.Project), r.Events, oneLine(title, 60), r.ID)
	}
	return tw.Flush()
}

func cmdSearch(ctx context.Context, args []string, out io.Writer) error {
	var g globals
	var o query.SearchOpts
	fs := newFlags("search", &g)
	filterFlags(fs, &o.Filter)
	fs.StringVar(&o.Role, "role", "", "user|assistant|tool|system")
	fs.IntVar(&o.Limit, "n", 20, "limit")
	fs.IntVar(&o.Context, "context", 0, "inline N events around each hit")
	fs.BoolVar(&o.Raw, "fts", false, "raw FTS5 query syntax")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(pos) == 0 {
		return errors.New("usage: silt search QUERY")
	}
	normProject(&o.Filter)
	q, done, err := openRO(g)
	if err != nil {
		return err
	}
	defer done()
	hits, err := q.Search(ctx, strings.Join(pos, " "), o)
	if err != nil || g.json {
		return orJSON(out, hits, err)
	}
	for _, h := range hits {
		fmt.Fprintf(out, "%s  %s #%d  %s%s\n    %s\n", day(h.TS), h.Session, h.Seq, h.Role, toolSuffix(h.Tool), oneLine(h.Snippet, 220))
	}
	if len(hits) == 0 {
		fmt.Fprintln(out, "no matches")
	}
	return nil
}

func cmdGrep(ctx context.Context, args []string, out io.Writer) error {
	var g globals
	var o query.GrepOpts
	fs := newFlags("grep", &g)
	filterFlags(fs, &o.Filter)
	fs.StringVar(&o.Role, "role", "", "user|assistant|tool|system")
	fs.IntVar(&o.Limit, "n", 20, "limit")
	fs.IntVar(&o.Context, "context", 0, "inline N events around each hit")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(pos) == 0 {
		return errors.New("usage: silt grep PATTERN")
	}
	normProject(&o.Filter)
	q, done, err := openRO(g)
	if err != nil {
		return err
	}
	defer done()
	hits, err := q.Grep(ctx, strings.Join(pos, " "), o)
	if err != nil || g.json {
		return orJSON(out, hits, err)
	}
	for _, h := range hits {
		fmt.Fprintf(out, "%s  %s #%d  %s%s\n    %s\n", day(h.TS), h.Session, h.Seq, h.Role, toolSuffix(h.Tool), oneLine(h.Snippet, 220))
	}
	if len(hits) == 0 {
		fmt.Fprintln(out, "no matches")
	}
	return nil
}

func cmdRead(ctx context.Context, args []string, out io.Writer) error {
	var g globals
	var o query.ReadOpts
	fs := newFlags("read", &g)
	fs.IntVar(&o.Around, "around", 0, "center on seq")
	fs.IntVar(&o.Context, "C", 6, "events around")
	fs.IntVar(&o.From, "from", 0, "from seq")
	fs.IntVar(&o.To, "to", 0, "to seq")
	fs.BoolVar(&o.Raw, "raw", false, "include raw JSON lines")
	fs.IntVar(&o.MaxBytes, "max-bytes", 0, "output cap")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return errors.New("usage: silt read SESSION [--around SEQ]")
	}
	q, done, err := openRO(g)
	if err != nil {
		return err
	}
	defer done()
	text, err := q.Read(ctx, pos[0], o)
	if err != nil {
		return err
	}
	if g.json {
		return writeJSON(out, map[string]string{"text": text})
	}
	_, err = io.WriteString(out, text)
	return err
}

func cmdResume(ctx context.Context, args []string, out io.Writer) error {
	var g globals
	fs := newFlags("resume", &g)
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return errors.New("usage: silt resume SESSION")
	}
	q, done, err := openRO(g)
	if err != nil {
		return err
	}
	defer done()
	info, err := q.Resume(ctx, pos[0])
	if err != nil || g.json {
		return orJSON(out, info, err)
	}
	if info.Command == "" {
		fmt.Fprintf(out, "no resume command for %s (%s)\n", info.Session, info.Source)
	} else if info.Cwd != "" {
		fmt.Fprintf(out, "cd %s && %s\n", query.ShellArg(info.Cwd), info.Command)
	} else {
		fmt.Fprintln(out, info.Command)
	}
	if info.Note != "" {
		fmt.Fprintln(out, info.Note)
	}
	return nil
}

func cmdSQL(ctx context.Context, args []string, out io.Writer) error {
	var g globals
	fs := newFlags("sql", &g)
	n := fs.Int("n", 200, "row limit")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	stmt := strings.Join(pos, " ")
	if stmt == "" || stmt == "-" {
		b, err := io.ReadAll(os.Stdin)
		if err != nil {
			return err
		}
		stmt = string(b)
	}
	q, done, err := openRO(g)
	if err != nil {
		return err
	}
	defer done()
	res, err := q.SQL(ctx, stmt, *n)
	if err != nil || g.json {
		return orJSON(out, res, err)
	}
	return table(out, res)
}

func cmdStats(ctx context.Context, args []string, out io.Writer) error {
	var g globals
	fs := newFlags("stats", &g)
	if _, err := parse(fs, args); err != nil {
		return err
	}
	q, done, err := openRO(g)
	if err != nil {
		return err
	}
	defer done()
	res, err := q.Stats(ctx)
	if err != nil || g.json {
		return orJSON(out, res, err)
	}
	return table(out, res)
}

func cmdCost(ctx context.Context, args []string, out io.Writer) error {
	var g globals
	var f query.Filter
	fs := newFlags("cost", &g)
	filterFlags(fs, &f)
	by := fs.String("by", "session", "group by session|project|model")
	n := fs.Int("n", 0, "max groups (0 = all)")
	if _, err := parse(fs, args); err != nil {
		return err
	}
	normProject(&f)
	c, err := loadCfg(g)
	if err != nil {
		return err
	}
	s, err := store.OpenReadOnly(c.Index)
	if err != nil {
		return err
	}
	defer s.Close()
	rows, err := (query.Q{DB: s.DB}).Cost(ctx, query.CostOpts{Filter: f, By: *by, Limit: *n, Rates: c.Pricing})
	if err != nil || g.json {
		return orJSON(out, rows, err)
	}
	return costTable(out, rows, *by)
}

func costTable(out io.Writer, rows []query.CostRow, by string) error {
	if len(rows) == 0 {
		fmt.Fprintln(out, "no token usage recorded")
		return nil
	}
	tw := tabwriter.NewWriter(out, 0, 2, 2, ' ', 0)
	switch by {
	case "project":
		fmt.Fprintln(tw, "PROJECT\tSESSIONS\tINPUT\tOUTPUT\tCACHE_R\tCACHE_W\tTOTAL\tCOST")
	case "model":
		fmt.Fprintln(tw, "MODEL\tSESSIONS\tINPUT\tOUTPUT\tCACHE_R\tCACHE_W\tTOTAL\tCOST")
	default:
		fmt.Fprintln(tw, "SESSION\tPROJECT\tMODELS\tINPUT\tOUTPUT\tCACHE_R\tCACHE_W\tTOTAL\tCOST")
	}
	unpriced := 0
	for _, r := range rows {
		cost := fmt.Sprintf("$%.4f", r.CostUSD)
		if r.Unpriced > 0 {
			cost += "*"
			unpriced += r.Unpriced
		}
		tokens := fmt.Sprintf("%s\t%s\t%s\t%s\t%s\t%s", formatTokens(r.Input), formatTokens(r.Output),
			formatTokens(r.CacheRead), formatTokens(r.CacheWrite), formatTokens(r.Total), cost)
		switch by {
		case "project":
			fmt.Fprintf(tw, "%s\t%d\t%s\n", r.Group, r.Sessions, tokens)
		case "model":
			fmt.Fprintf(tw, "%s\t%d\t%s\n", r.Group, r.Sessions, tokens)
		default:
			fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", r.Group, r.Project, r.Models, tokens)
		}
	}
	if err := tw.Flush(); err != nil {
		return err
	}
	if unpriced > 0 {
		fmt.Fprintf(out, "\n* %d usage record(s) had no known price; their tokens are counted but cost is not. Add [[price]] entries to the config to estimate them.\n", unpriced)
	}
	return nil
}

func formatTokens(n int64) string {
	switch {
	case n >= 1_000_000_000:
		return fmt.Sprintf("%.1fB", float64(n)/1e9)
	case n >= 1_000_000:
		return fmt.Sprintf("%.1fM", float64(n)/1e6)
	case n >= 1_000:
		return fmt.Sprintf("%.1fk", float64(n)/1e3)
	}
	return fmt.Sprint(n)
}

// debounce returns a function that reports whether a re-index may run now, updating its
// clock when it may. A non-positive interval allows every call; calls may come from
// concurrent tool invocations, so the state is guarded.
func debounce(every time.Duration) func() bool {
	var mu gosync.Mutex
	var last time.Time
	return func() bool {
		mu.Lock()
		defer mu.Unlock()
		if every > 0 && time.Since(last) < every {
			return false
		}
		last = time.Now()
		return true
	}
}

func cmdMCP(ctx context.Context, args []string) error {
	var g globals
	fs := newFlags("mcp", &g)
	refresh := fs.Bool("refresh", false, "incrementally re-index local sources before tool calls (throttled by refresh_interval)")
	refreshInterval := fs.String("refresh-interval", "", "override refresh_interval, e.g. 30s or 0s")
	if _, err := parse(fs, args); err != nil {
		return err
	}
	c, err := loadCfg(g)
	if err != nil {
		return err
	}
	every := c.RefreshEvery()
	if *refreshInterval != "" {
		d, err := time.ParseDuration(*refreshInterval)
		if err != nil || d < 0 {
			return fmt.Errorf("refresh-interval %q: want a non-negative duration like 30s", *refreshInterval)
		}
		every = d
	}
	var before func(context.Context)
	if *refresh {
		allow := debounce(every)
		before = func(ctx context.Context) {
			if !allow() {
				return
			}
			st, err := indexOnce(ctx, c, false, false, nil)
			if errors.Is(err, store.ErrLocked) {
				return // another process is indexing; its results land in the same db
			}
			if err != nil || len(st.Errors) > 0 {
				fmt.Fprintf(os.Stderr, "silt: refresh: %v %v\n", err, st.Errors)
			}
		}
		// Create the schema now (fast) so the read-only handle can open, then index in the
		// background: a first full index can take seconds, longer than clients wait for
		// initialize. Tool calls block on the mutex until that first pass finishes.
		rw, err := store.Open(c.Index)
		if err != nil {
			return err
		}
		rw.Close()
		go before(ctx)
	}
	s, err := store.OpenReadOnly(c.Index)
	if err != nil {
		return err
	}
	defer s.Close()
	warnIndex(s)
	return mcpserver.Run(ctx, query.Q{DB: s.DB}, before)
}

func cmdConfig(args []string, out io.Writer) error {
	sub := "show"
	if len(args) > 0 {
		sub = args[0]
	}
	path := config.DefaultPath()
	switch sub {
	case "path":
		fmt.Fprintln(out, path)
	case "init":
		if _, err := os.Stat(path); err == nil {
			return fmt.Errorf("%s already exists", path)
		}
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			return err
		}
		if err := os.WriteFile(path, []byte(config.Example), 0o600); err != nil {
			return err
		}
		fmt.Fprintln(out, "wrote", path)
	case "show":
		c, err := config.Load("")
		if err != nil {
			return err
		}
		if c.Index == "" {
			c.Index = store.DefaultPath()
		}
		src := "built-in defaults (no config file)"
		if c.FromFile() {
			src = c.Path()
		}
		fmt.Fprintf(out, "config: %s\nindex:  %s\nmirror: %s\nhost:   %s\nrefresh: %s\n", src, c.Index, c.Mirror, c.Host, c.RefreshEvery())
		for _, s := range c.Sources {
			where := s.Root
			if s.Adapter == "command" {
				where = strings.Join(s.Command, " ")
			}
			fmt.Fprintf(out, "  %s/%s (%s): %s%s\n", c.Host, s.Name, s.Adapter, where, disabled(s.Disable))
		}
		for _, r := range c.Remotes {
			fmt.Fprintf(out, "remote %s (ssh %s)%s → %s\n", r.Name, r.SSH, disabled(r.Disable), filepath.Join(c.Mirror, r.Name))
			for _, s := range r.Sources {
				note := ""
				if s.Optional {
					note = " [default; skipped if absent]"
				}
				fmt.Fprintf(out, "  %s/%s (%s): %s%s%s\n", r.Name, s.Name, s.Adapter, s.Root, note, disabled(s.Disable))
			}
		}
	default:
		return fmt.Errorf("usage: silt config [init|path|show]")
	}
	return nil
}

func orJSON(out io.Writer, v any, err error) error {
	if err != nil {
		return err
	}
	return writeJSON(out, v)
}

func writeJSON(out io.Writer, v any) error {
	enc := json.NewEncoder(out)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}

func table(out io.Writer, r *query.SQLResult) error {
	tw := tabwriter.NewWriter(out, 0, 2, 2, ' ', 0)
	fmt.Fprintln(tw, strings.ToUpper(strings.Join(r.Columns, "\t")))
	for _, row := range r.Rows {
		cells := make([]string, len(row))
		for i, v := range row {
			if v == nil {
				cells[i] = ""
			} else {
				cells[i] = oneLine(fmt.Sprint(v), 80)
			}
		}
		fmt.Fprintln(tw, strings.Join(cells, "\t"))
	}
	if r.Truncated {
		fmt.Fprintln(tw, "… (truncated; raise -n)")
	}
	return tw.Flush()
}

func day(ts string) string {
	if len(ts) >= 10 {
		return ts[:10]
	}
	return ts
}

func oneLine(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	r := []rune(s)
	if len(r) > n {
		return string(r[:n-1]) + "…"
	}
	return s
}

func toolSuffix(t string) string {
	if t == "" {
		return ""
	}
	return " " + t
}

func hostSource(host, source, kind string) string {
	s := host + "/" + source
	if kind != "" && kind != "main" {
		s += "·" + kind
	}
	return s
}

func disabled(d bool) string {
	if d {
		return " (disabled)"
	}
	return ""
}
