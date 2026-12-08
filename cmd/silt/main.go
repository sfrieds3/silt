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
  silt index [--force] [--quiet]          refresh the index from configured sources
  silt sync [--remote NAME] [--dry-run]   rsync remote transcripts into the mirror, then index
  silt sessions [filters] [-n N]          list sessions, newest first
  silt search QUERY [filters] [--role R] [-n N] [--fts]
  silt read SESSION [--around SEQ] [-C N] [--from SEQ] [--to SEQ] [--raw]
  silt sql "SELECT ..."                    read-only SQL (silt schema for tables)
  silt schema                              print the SQL schema
  silt stats                               sessions/events per host and source
  silt mcp [--refresh]                     MCP server on stdio (tools: silt_sessions/search/read/sql)
  silt config [init|path|show]             manage ~/.config/silt/config.toml
  silt version

Filters: --project DIR|all|. (default all)  --host H  --source S  --kind main|subagent|side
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
	case "read", "show":
		return cmdRead(ctx, rest, out)
	case "sql", "query":
		return cmdSQL(ctx, rest, out)
	case "schema":
		fmt.Fprintln(out, query.Schema)
		return nil
	case "stats":
		return cmdStats(ctx, rest, out)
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

func openRO(g globals) (query.Q, func(), error) {
	c, err := loadCfg(g)
	if err != nil {
		return query.Q{}, nil, err
	}
	s, err := store.OpenReadOnly(c.Index)
	if err != nil {
		return query.Q{}, nil, err
	}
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
	quiet := fs.Bool("quiet", false, "no output unless errors")
	if _, err := parse(fs, args); err != nil {
		return err
	}
	c, err := loadCfg(g)
	if err != nil {
		return err
	}
	st, err := indexOnce(ctx, c, *force, true)
	if err != nil {
		return err
	}
	return report(out, g, st, *quiet)
}

// indexOnce runs one indexing pass under the index-wide lock. With wait=false it returns
// store.ErrLocked immediately if another process is indexing (whose pass will be just as fresh).
func indexOnce(ctx context.Context, c *config.Config, force, wait bool) (ingest.Stats, error) {
	unlock, err := store.Lock(c.Index, false)
	if err == store.ErrLocked && wait {
		fmt.Fprintln(os.Stderr, "silt: waiting for another silt process to finish indexing…")
		unlock, err = store.Lock(c.Index, true)
	}
	if err != nil {
		return ingest.Stats{}, err
	}
	defer unlock()
	s, err := store.Open(c.Index)
	if err != nil {
		return ingest.Stats{}, err
	}
	defer s.Close()
	ix := &ingest.Indexer{Store: s, Redact: ingest.NewRedactor(c.Redact), Force: force}
	return ix.Run(ctx, ingest.Targets(c)), nil
}

func report(out io.Writer, g globals, st ingest.Stats, quiet bool) error {
	if g.json {
		return writeJSON(out, st)
	}
	if !quiet || len(st.Errors) > 0 {
		fmt.Fprintf(out, "scanned %d files: %d re-indexed (%d sessions, %d events), %d removed\n", st.Files, st.Changed, st.Sessions, st.Events, st.Removed)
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
	logf := func(f string, a ...any) { fmt.Fprintf(os.Stderr, f+"\n", a...) }
	failed, synced := 0, 0
	for _, r := range sync.Run(ctx, c, *remote, *dry, logf) {
		switch {
		case r.Err != nil:
			failed++
			fmt.Fprintf(os.Stderr, "  %s/%s: %v\n", r.Remote, r.Source, r.Err)
		case !r.Skipped:
			synced++
		}
	}
	if synced == 0 && failed == 0 {
		fmt.Fprintln(os.Stderr, "silt: nothing to sync (no matching remote, or no transcript directories found there)")
	}
	if !*dry && !*noIndex {
		st, err := indexOnce(ctx, c, false, true)
		if err != nil {
			return err
		}
		if err := report(out, g, st, false); err != nil {
			return err
		}
	}
	if failed > 0 {
		return fmt.Errorf("%d remote sync(s) failed", failed)
	}
	return nil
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

func cmdMCP(ctx context.Context, args []string) error {
	var g globals
	fs := newFlags("mcp", &g)
	refresh := fs.Bool("refresh", false, "incrementally re-index local sources before tool calls (at most every 30s)")
	if _, err := parse(fs, args); err != nil {
		return err
	}
	c, err := loadCfg(g)
	if err != nil {
		return err
	}
	var before func(context.Context)
	if *refresh {
		var mu gosync.Mutex
		var last time.Time
		before = func(ctx context.Context) {
			mu.Lock()
			defer mu.Unlock()
			if time.Since(last) < 30*time.Second {
				return
			}
			last = time.Now()
			st, err := indexOnce(ctx, c, false, false)
			if err == store.ErrLocked {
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
		fmt.Fprintf(out, "config: %s\nindex:  %s\nmirror: %s\nhost:   %s\n", src, c.Index, c.Mirror, c.Host)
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
