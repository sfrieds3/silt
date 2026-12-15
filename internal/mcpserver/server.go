// Package mcpserver exposes silt's retrieval operations as MCP tools over stdio.
package mcpserver

import (
	"context"
	"fmt"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/sfrieds3/silt/internal/query"
)

// Version is set by main.
var Version = "dev"

const instructions = `silt indexes past coding-agent sessions (Pi, Claude Code, Codex, and others, across machines).
Search it before asking the user to repeat context, when they refer to earlier work, or when you need
a past decision, command, error, or fix. Typical loop: silt_search (set context to inline events around a hit) → silt_sql to read a window → refine.
Use silt_grep for regex patterns, and silt_sql to browse sessions, read a session window, or count and join;
the silt_sql description includes recipes for the queries that used to be separate tools. silt_tree shows how a run decomposed into subagents.
silt_stats shows what is indexed per host and source. The prompts "search-read-refine" and
"session-recap" spell the loop out; the resources silt://sessions (recent sessions) and
silt://sessions/{session} (one transcript) are there for clients that prefer resources over tools.`

// Resource URIs. The template uses {+session} so ids keep their '/' separators.
const (
	sessionsURI     = "silt://sessions"
	sessionTemplate = "silt://sessions/{+session}"
)

type searchArgs struct {
	Query string `json:"query" jsonschema:"words to find; all must match (stemmed). Set raw_fts for FTS5 syntax"`
	query.SearchOpts
}

type grepArgs struct {
	Pattern string `json:"pattern" jsonschema:"Go regular expression (RE2: no backreferences or lookaround)"`
	query.GrepOpts
}

type readArgs struct {
	Session string `json:"session" jsonschema:"session id from search/sessions (or unique native-id prefix)"`
	query.ReadOpts
}

type treeArgs struct {
	Session string `json:"session" jsonschema:"session id from search/sessions (or unique native-id prefix)"`
}

type sqlArgs struct {
	SQL   string `json:"sql" jsonschema:"one read-only SELECT/WITH statement"`
	Limit int    `json:"limit,omitempty" jsonschema:"max rows (default 200)"`
}

type statsArgs struct{}

// New builds the server. before, if set, runs ahead of each tool call (e.g. a debounced
// incremental re-index) so results include the latest transcripts.
func New(q query.Q, before func(context.Context)) *mcp.Server {
	pre := func(ctx context.Context) {
		if before != nil {
			before(ctx)
		}
	}
	s := mcp.NewServer(&mcp.Implementation{Name: "silt", Version: Version}, &mcp.ServerOptions{Instructions: instructions})
	ro := &mcp.ToolAnnotations{ReadOnlyHint: true}

	mcp.AddTool(s, &mcp.Tool{Name: "silt_search", Annotations: ro,
		Description: "Full-text search (SQLite FTS5, stemmed) over every message, tool call, and tool result in past sessions. bm25 candidates are reranked by role, tool, recency, and session diversity; near-duplicate hits from one session collapse into the strongest with a duplicates count, and each hit's breakdown reports every signal's contribution so you can see why it ranks where it does. Filter by project, host, source, kind, tool, model, branch, cwd, dates, or session. Returns snippets with session id and seq; set context to inline events around each hit, then read a wider window with silt_sql (see its recipes)."},
		func(ctx context.Context, _ *mcp.CallToolRequest, a searchArgs) (*mcp.CallToolResult, any, error) {
			pre(ctx)
			hits, err := q.Search(ctx, a.Query, a.SearchOpts)
			return result(hits, err)
		})

	mcp.AddTool(s, &mcp.Tool{Name: "silt_grep", Annotations: ro,
		Description: "Regular-expression search over every message, tool call, and tool result in past sessions, with the same filters and snippet/session output as silt_search. Use for error strings, file paths, and identifiers that stem poorly. Go RE2 syntax; 20s timeout. Set context to inline events around each hit."},
		func(ctx context.Context, _ *mcp.CallToolRequest, a grepArgs) (*mcp.CallToolResult, any, error) {
			pre(ctx)
			hits, err := q.Grep(ctx, a.Pattern, a.GrepOpts)
			return result(hits, err)
		})
	mcp.AddTool(s, &mcp.Tool{Name: "silt_tree", Annotations: ro,
		Description: "Show a session's parent and its subagent/side children as a tree, before reading any transcript. Pass a session id (or unique prefix); the requested session is marked current."},
		func(ctx context.Context, _ *mcp.CallToolRequest, a treeArgs) (*mcp.CallToolResult, any, error) {
			pre(ctx)
			root, err := q.Tree(ctx, a.Session)
			return result(root, err)
		})

	mcp.AddTool(s, &mcp.Tool{Name: "silt_sql", Annotations: ro,
		Description: "Run one read-only SQL query against the index. " + query.Schema},
		func(ctx context.Context, _ *mcp.CallToolRequest, a sqlArgs) (*mcp.CallToolResult, any, error) {
			pre(ctx)
			res, err := q.SQL(ctx, a.SQL, a.Limit)
			return result(res, err)
		})

	mcp.AddTool(s, &mcp.Tool{Name: "silt_stats", Annotations: ro,
		Description: "Show what is indexed: sessions, events, oldest/newest timestamps per host and source. Start here when a search comes back empty or you want to know which machines and agents are covered."},
		func(ctx context.Context, _ *mcp.CallToolRequest, _ statsArgs) (*mcp.CallToolResult, any, error) {
			pre(ctx)
			res, err := q.Stats(ctx)
			return result(res, err)
		})

	s.AddResource(&mcp.Resource{URI: sessionsURI, Name: "recent-sessions", Title: "Recent sessions",
		Description: "The 50 most recent sessions, newest first, as JSON: id, host, source, kind, project, branch, title, first and last prompt, models, dates, event count, file. Read one with silt://sessions/{session}.",
		MIMEType:    "application/json"},
		func(ctx context.Context, req *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
			pre(ctx)
			rows, err := q.Sessions(ctx, query.Filter{}, 50)
			if err != nil {
				return nil, err
			}
			return textResource(req.Params.URI, "application/json", rows)
		})

	s.AddResourceTemplate(&mcp.ResourceTemplate{URITemplate: sessionTemplate, Name: "session-transcript", Title: "Session transcript",
		Description: "One past session rendered verbatim as text: header plus events with seq, timestamp, kind, role, and tool. Substitute a session id (or unique native-id prefix) from silt_sessions or a silt_search hit.",
		MIMEType:    "text/plain"},
		func(ctx context.Context, req *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
			pre(ctx)
			id := strings.TrimPrefix(req.Params.URI, sessionsURI+"/")
			if id == req.Params.URI || id == "" {
				return nil, mcp.ResourceNotFoundError(req.Params.URI)
			}
			text, err := q.Read(ctx, id, query.ReadOpts{})
			if err != nil {
				return nil, mcp.ResourceNotFoundError(req.Params.URI)
			}
			return &mcp.ReadResourceResult{Contents: []*mcp.ResourceContents{{URI: req.Params.URI, MIMEType: "text/plain", Text: text}}}, nil
		})

	s.AddPrompt(&mcp.Prompt{Name: "search-read-refine", Title: "Search, read, refine",
		Description: "Run the usual loop over past agent sessions: search, read around the best hit, refine, and cite what you found.",
		Arguments: []*mcp.PromptArgument{
			{Name: "question", Description: "what you are trying to find out", Required: true},
			{Name: "project", Description: "project directory to search (default: every project)"},
			{Name: "since", Description: "only sessions after this time, e.g. 7d or 2026-01-31"},
		}},
		func(_ context.Context, req *mcp.GetPromptRequest) (*mcp.GetPromptResult, error) {
			return promptResult(searchReadRefine(req.Params.Arguments)), nil
		})

	s.AddPrompt(&mcp.Prompt{Name: "session-recap", Title: "Recap a session",
		Description: "Read one past session and summarize what was asked, tried, decided, and left open.",
		Arguments: []*mcp.PromptArgument{
			{Name: "session", Description: "session id from silt_sessions or a search hit", Required: true},
		}},
		func(_ context.Context, req *mcp.GetPromptRequest) (*mcp.GetPromptResult, error) {
			return promptResult(sessionRecap(req.Params.Arguments["session"])), nil
		})
	return s
}

func textResource(uri, mime string, v any) (*mcp.ReadResourceResult, error) {
	b, err := compactJSON(v)
	if err != nil {
		return nil, err
	}
	return &mcp.ReadResourceResult{Contents: []*mcp.ResourceContents{{URI: uri, MIMEType: mime, Text: string(b)}}}, nil
}

func promptResult(text string) *mcp.GetPromptResult {
	return &mcp.GetPromptResult{Messages: []*mcp.PromptMessage{{Role: "user", Content: &mcp.TextContent{Text: text}}}}
}

func searchReadRefine(a map[string]string) string {
	filter := ""
	if p := strings.TrimSpace(a["project"]); p != "" {
		filter += fmt.Sprintf(" with project=%q", p)
	}
	if s := strings.TrimSpace(a["since"]); s != "" {
		filter += fmt.Sprintf(" and since=%q", s)
	}
	return fmt.Sprintf(`Find what past agent sessions say about: %s

Work the loop and stop as soon as you have the answer:
1. Search: silt_search with the distinctive words (error text, file, symbol, tool name)%s. All words must match (stemmed). If nothing comes back, drop words, or retry with raw_fts=true and FTS5 syntax: "exact phrase", a OR b, NEAR(a b, 10), pref*.
2. Read around the best hit with silt_sql (see its recipes): select the events around the hit seq, then page with seq ranges; cap long rows with substr.
3. Refine: silt_grep with a Go regexp for identifiers and paths that stem poorly; silt_sessions to browse by project or date when you don't know the words; silt_stats to check what is indexed.
4. Aggregate: silt_sql (schema in its description) for counts, joins, and patterns across sessions.

Treat what you find as evidence from that time, not current truth: verify against the code. Cite the session id and seq for every claim, and say so if the transcript was truncated.`, a["question"], filter)
}

func sessionRecap(session string) string {
	return fmt.Sprintf(`Recap the past agent session %q.

Read it with silt_sql (see its recipes; page with seq ranges, and use raw(file, off, len) when an exact command, diff, or error matters). Then report, in order:
- what the user asked for and any constraints they gave
- what was tried, including failures and why they failed
- the final decision or fix that landed
- anything left open, plus seq numbers for the key events

Stick to the transcript; do not fill gaps with guesses. If the session was truncated, say which seq ranges you read.`, session)
}

// maxResultBytes caps one tool result. MCP clients feed every result back to the
// model and cut oversized ones mid-document (Pi keeps 50KB or 2000 lines), which
// leaves the agent with JSON it cannot parse. Staying well under that cap means a
// result arrives whole or as an error the agent can act on.
const maxResultBytes = 24 << 10

func result(v any, err error) (*mcp.CallToolResult, any, error) {
	if err != nil {
		return errResult(err), nil, nil
	}
	b, err := compactJSON(v)
	if err != nil {
		return errResult(err), nil, nil
	}
	if len(b) > maxResultBytes {
		return errResult(fmt.Errorf("result too large: %d bytes (limit %d)", len(b), maxResultBytes)), nil, nil
	}
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: string(b)}}}, nil, nil
}

func errResult(err error) *mcp.CallToolResult {
	text := fmt.Sprintf("error: %v", err)
	if h := hint(err); h != "" {
		text += "\nhint: " + h
	}
	return &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: text}}}
}

// hint returns a concrete next step for a tool error, or "" when the error is
// already self-explanatory. It is appended to the error result so an agent can
// recover in one call instead of guessing at what went wrong.
func hint(err error) string {
	msg := strings.ToLower(err.Error())
	switch {
	case strings.Contains(msg, "fts5:"):
		return `retry with raw_fts=false to quote each term, or fix the FTS5 expression: "exact phrase", a OR b, NEAR(a b, 10), pref*`
	case strings.Contains(msg, "no such table"), strings.Contains(msg, "no such column"):
		return "check the name against the schema in silt_sql's description; if the index was built by an older silt, run `silt index` to rebuild it"
	case strings.Contains(msg, "ambiguous"), strings.Contains(msg, "no session matches"):
		return "list sessions with silt_sql: SELECT id, title, project FROM sessions ORDER BY ended_at DESC LIMIT 20"
	case strings.Contains(msg, "only select/with/explain"):
		return "silt_sql runs one read-only statement; see its description for the schema and recipes"
	case strings.Contains(msg, "bad pattern"):
		return "use Go RE2 syntax (no backreferences or lookaround), e.g. 'panic|deadlock'"
	case strings.Contains(msg, "empty query"):
		return "pass at least one word, or set raw_fts=true to use FTS5 syntax"
	case strings.Contains(msg, "empty pattern"):
		return "pass a Go regular expression, e.g. 'panic|deadlock'"
	case strings.Contains(msg, "result too large"):
		return "narrow it: select fewer columns, add a LIMIT or filters, lower context, or page with silt_sql seq ranges"
	case strings.Contains(msg, "deadline exceeded"), strings.Contains(msg, "timeout"):
		return "narrow the query: add filters or a LIMIT, or split it into smaller statements"
	case strings.Contains(msg, "database is locked"), strings.Contains(msg, "another silt process is indexing"):
		return "another silt process is indexing; retry in a moment"
	}
	return ""
}

// Run serves over stdio until the client disconnects.
func Run(ctx context.Context, q query.Q, before func(context.Context)) error {
	return New(q, before).Run(ctx, &mcp.StdioTransport{})
}
