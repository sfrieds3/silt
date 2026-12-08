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
a past decision, command, error, or fix. Typical loop: silt_search (set context to inline events around a hit) → silt_sql to read a window → refine.
Use silt_grep for regex patterns, and silt_sql to browse sessions, read a session window, or count and join;
the silt_sql description includes recipes for the queries that used to be separate tools.`

type searchArgs struct {
	Query string `json:"query" jsonschema:"words to find; all must match (stemmed). Set raw_fts for FTS5 syntax"`
	query.SearchOpts
}

type grepArgs struct {
	Pattern string `json:"pattern" jsonschema:"Go regular expression (RE2: no backreferences or lookaround)"`
	query.GrepOpts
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

	mcp.AddTool(s, &mcp.Tool{Name: "silt_search", Annotations: ro,
		Description: "Full-text search (SQLite FTS5, bm25-ranked, stemmed) over every message, tool call, and tool result in past sessions. Filter by project, host, source, kind, tool, model, branch, cwd, dates, or session. Returns snippets with session id and seq; set context to inline events around each hit, then read a wider window with silt_sql (see its recipes)."},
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
