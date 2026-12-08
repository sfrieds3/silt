// Package mcpserver exposes silt's retrieval operations as MCP tools over stdio.
package mcpserver

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/sfrieds3/silt/internal/query"
)

// Version is set by main.
var Version = "dev"

const instructions = `silt indexes past coding-agent sessions (Pi, Claude Code, Codex, and others, across machines).
Search it before asking the user to repeat context, when they refer to earlier work, or when you need
a past decision, command, error, or fix. Typical loop: silt_search → silt_read around a hit → refine.
Use silt_sessions to browse by project/date, silt_grep for regex patterns, silt_sql for counts and joins.`

type sessionsArgs struct {
	query.Filter
	Limit int `json:"limit,omitempty" jsonschema:"max sessions (default 20)"`
}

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

type sqlArgs struct {
	SQL   string `json:"sql" jsonschema:"one read-only SELECT/WITH statement"`
	Limit int    `json:"limit,omitempty" jsonschema:"max rows (default 200)"`
}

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

	mcp.AddTool(s, &mcp.Tool{Name: "silt_sessions", Annotations: ro,
		Description: "List past agent sessions newest first, with title, first prompt, project, branch, dates, and event count. Filter by project (default: all), host, source, kind, tool, model, branch, cwd, since/until."},
		func(ctx context.Context, _ *mcp.CallToolRequest, a sessionsArgs) (*mcp.CallToolResult, any, error) {
			pre(ctx)
			rows, err := q.Sessions(ctx, a.Filter, a.Limit)
			return result(rows, err)
		})

	mcp.AddTool(s, &mcp.Tool{Name: "silt_search", Annotations: ro,
		Description: "Full-text search (SQLite FTS5, bm25-ranked, stemmed) over every message, tool call, and tool result in past sessions. Filter by project, host, source, kind, tool, model, branch, cwd, dates, or session. Returns snippets with session id and seq; pass them to silt_read with around=seq."},
		func(ctx context.Context, _ *mcp.CallToolRequest, a searchArgs) (*mcp.CallToolResult, any, error) {
			pre(ctx)
			hits, err := q.Search(ctx, a.Query, a.SearchOpts)
			return result(hits, err)
		})

	mcp.AddTool(s, &mcp.Tool{Name: "silt_grep", Annotations: ro,
		Description: "Regular-expression search over every message, tool call, and tool result in past sessions, with the same filters and snippet/session output as silt_search. Use for error strings, file paths, and identifiers that stem poorly. Go RE2 syntax; 20s timeout."},
		func(ctx context.Context, _ *mcp.CallToolRequest, a grepArgs) (*mcp.CallToolResult, any, error) {
			pre(ctx)
			hits, err := q.Grep(ctx, a.Pattern, a.GrepOpts)
			return result(hits, err)
		})

	mcp.AddTool(s, &mcp.Tool{Name: "silt_read", Annotations: ro,
		Description: "Read a window of a past session verbatim (flattened text; raw=true adds the transcript JSON). Use around=<seq> from a search hit, or from_seq/to_seq to page."},
		func(ctx context.Context, _ *mcp.CallToolRequest, a readArgs) (*mcp.CallToolResult, any, error) {
			pre(ctx)
			text, err := q.Read(ctx, a.Session, a.ReadOpts)
			if err != nil {
				return errResult(err), nil, nil
			}
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: text}}}, nil, nil
		})

	mcp.AddTool(s, &mcp.Tool{Name: "silt_sql", Annotations: ro,
		Description: "Run one read-only SQL query against the index. " + query.Schema},
		func(ctx context.Context, _ *mcp.CallToolRequest, a sqlArgs) (*mcp.CallToolResult, any, error) {
			pre(ctx)
			res, err := q.SQL(ctx, a.SQL, a.Limit)
			return result(res, err)
		})
	return s
}

func result(v any, err error) (*mcp.CallToolResult, any, error) {
	if err != nil {
		return errResult(err), nil, nil
	}
	b, err := json.MarshalIndent(v, "", " ")
	if err != nil {
		return errResult(err), nil, nil
	}
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: string(b)}}}, nil, nil
}

func errResult(err error) *mcp.CallToolResult {
	return &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: fmt.Sprintf("error: %v", err)}}}
}

// Run serves over stdio until the client disconnects.
func Run(ctx context.Context, q query.Q, before func(context.Context)) error {
	return New(q, before).Run(ctx, &mcp.StdioTransport{})
}
