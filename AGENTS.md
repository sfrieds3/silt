# Working on silt

Silt is a Go CLI and MCP server that indexes coding-agent transcripts in SQLite/FTS5. See [README.md](README.md) for commands, configuration, and design.

## Where to work

- `cmd/silt/`: CLI commands and output; `internal/mcpserver/`: MCP tools and response formatting. Shared search and session behavior belongs in `internal/query/`.
- `internal/transcript/` opens and reads raw logs, `internal/adapter/` parses each source format, `internal/ingest/` incrementally indexes events and redacts text, and `internal/store/` owns the SQLite schema and FTS index.
- `internal/config/` handles configuration and source defaults, `internal/sync/` mirrors remote logs, and `internal/doctor/` runs diagnostics.
- Update `README.md` for user-facing changes and `skills/silt/SKILL.md` when agent usage changes.

## Invariants

- Treat raw transcripts as read-only. Event `seq` is the original transcript line number, not the position among indexed events. Keep it stable across incremental and full indexing; preserve the byte offsets and lengths used by `read --raw`.
- Redact text before indexing. Raw reads are unredacted; never commit real transcripts, index databases, credentials, or machine-specific config. Use synthetic fixtures and temporary directories in tests.
- Keep SQLite pure Go so release targets still build with `CGO_ENABLED=0`.

## Checks

- `mise install` installs the pinned Go version. `just build` builds `bin/silt`.
- Run `go test ./internal/<package>` for a focused check and `just check` for formatting, vet, race tests, and the CLI/MCP smoke test.
- Use Conventional Commit titles for PRs; release-please uses the squash commit to determine release versions. `just hooks` enables the local commit-msg check.
