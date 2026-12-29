# silt

<p align="center"><img src="docs/icon.svg" width="128" alt="silt: a magnifying glass over layers of sediment"></p>

<p align="center">
  <a href="https://github.com/sfrieds3/silt/actions/workflows/ci.yml"><img src="https://github.com/sfrieds3/silt/actions/workflows/ci.yml/badge.svg" alt="CI"></a>
  <a href="https://github.com/sfrieds3/silt/releases"><img src="https://img.shields.io/github/v/release/sfrieds3/silt" alt="Latest release"></a>
  <img src="https://img.shields.io/github/go-mod/go-version/sfrieds3/silt" alt="Go version">
  <a href="LICENSE"><img src="https://img.shields.io/github/license/sfrieds3/silt" alt="License"></a>
  <img src="https://img.shields.io/badge/MCP-stdio-5b8def" alt="MCP over stdio">
</p>

Searchable memory for coding agents, built as agentic search over their own transcripts.

silt doesn't extract facts, write summaries, or run "dreaming" jobs. It indexes the raw session logs that Pi, Claude Code, Codex, and other agents already write. Agents then query those logs with full-text search and read-only SQL when a question comes up, so information is compressed only once there's an actual question to answer. The approach follows [The bitter lesson for agent memory](https://hatchery.build/blog/the-bitter-lesson-for-agent-memory). In that post, agentic search over raw event logs matches or beats specialized memory systems, and its advantage grows as models get stronger.

The transcripts stay the source of truth. The index at `~/.local/share/silt/index.db` is a disposable cache: delete it and `silt index` rebuilds it.

## Install

```sh
go install github.com/sfrieds3/silt/cmd/silt@latest
silt index          # first run indexes everything; later runs only touch changed files
silt search "flaky parser test"
```

It's a single static binary with pure-Go SQLite, so no cgo or C toolchain is needed. Each release attaches binaries for Linux and macOS (amd64 and arm64), so another machine can fetch one with `gh release download -R sfrieds3/silt -p 'silt_linux_amd64.tar.gz'`. From a checkout, `just link` installs the binary and links the agent skill into `~/.agents/skills` and `~/.claude/skills`.

### Agent skill

`silt skill` installs the agent skill bundled in the binary, so no checkout is needed. It writes to `~/.agents/skills` by default; `--claude`, `--pi` or `--all` choose other places, and `--local` uses the current git repo instead of home. After upgrading, run it with `--overwrite` to replace the old copy.

```sh
silt skill --agents --claude
```

### Zsh completion

After Zsh initializes completion with `compinit`, enable it for the current session:

```zsh
source <(silt completion zsh)
```

To load it automatically without running `silt` at each shell startup, save the completion file instead:

```zsh
mkdir -p ~/.zsh/completions
silt completion zsh > ~/.zsh/completions/_silt
```

Add `fpath=(~/.zsh/completions $fpath)` to `~/.zshrc` **before** your existing `compinit` call (or before your shell framework initializes completion). If you don't already initialize completion, add `autoload -Uz compinit && compinit` after that line. Start a new Zsh session and press Tab after `silt ` or `silt search --`. Regenerate `_silt` after upgrading silt to pick up new commands and flags.

## Commands

| Command | What it does |
| --- | --- |
| `silt index [--force] [--dry-run]` | Incrementally index configured sources. Only files whose size or mtime changed are re-parsed; deleted transcripts are dropped, and [moved or copied ones are reconciled](#moved-and-copied-transcripts). `--dry-run` reports what would be re-indexed or removed without writing, which is useful before `--force` or after changing include/exclude rules. |
| `silt sync [--remote NAME] [--dry-run] [--verbose] [--json]` | Rsync transcripts from `[[remote]]` hosts into the local mirror, then index. |
| `silt sessions [filters] [-n N]` | List sessions newest first, with title, first and last prompt, models, project, and event count. |
| `silt projects [filters] [-n N]` | Summarize sessions by project: session count, event total, and last activity, newest first. |
| `silt branches [filters] [-n N]` | Summarize sessions by project and branch the same way. Sessions without a branch are omitted. |
| `silt tree SESSION` | Show a session's parent and its subagent/side children as a tree, so a large run can be understood before reading any of it. |
| `silt search QUERY [filters] [--role R] [--context N] [--fts]` | FTS5 search with snippets: bm25 candidates reranked by role, tool, recency, and session diversity. Near-duplicate hits from one session (adjacent seqs or an identical snippet) collapse into the strongest one with a `duplicates` count, and each hit prints its final score plus a breakdown of every signal's contribution (`--json` carries the same breakdown as fields). Words are stemmed and stopwords dropped. If not every term matches, it falls back to matching any term. `--context N` inlines N events before and after each hit, with the hit marked. `--fts` passes raw FTS5 syntax (`NEAR`, `OR`, `"phrase"`, `prefix*`). |
| `silt grep PATTERN [filters] [--role R] [-n N] [--context N]` | Regular-expression search over event text with the same filters and snippet output as search. Go RE2 syntax; 20-second timeout. `--context N` works like search's. |
| `silt read SESSION [--around SEQ] [-C N] [--from/--to SEQ] [--raw]` | Read a window of a session in order. `--raw` adds the verbatim transcript JSON. |
| `silt resume SESSION` | Print the agent command that reopens a session (with the cwd), e.g. `pi --session <id>` or `claude --resume <id>`. Says so when the source has no known resume support. |
| `silt export SESSION [--around SEQ] [-C N] [--from/--to SEQ] [--format md]` | Render a session or window as a compact Markdown digest for handoff: messages, tool calls, error results, summaries, and timestamps, without successful tool output or harness bookkeeping. |
| `silt sql "SELECT …"` | Read-only SQL. See `silt schema`. |
| `silt stats` | Sessions and events per host and source. |
| `silt doctor [--json]` | Check config, the writer lock, index schema and full-text integrity, recorded files vs. disk, local mirrors, and any checkout tracker config. Exits nonzero on failure. |
| `silt prune --older-than 90d [filters] [--mirror] [--dry-run]` | Drop old sessions from the index, with the usual `--project`/`--host`/`--source`/`--kind` filters. The index is a cache, so source transcripts stay; `--mirror` also deletes the matching mirrored files, and `--dry-run` only reports what would go. |
| `silt mcp [--refresh] [--refresh-interval DUR]` | MCP server on stdio with `silt_search`, `silt_grep`, `silt_sql`, and `silt_stats`, plus the `search-read-refine` and `session-recap` prompts and the `silt://sessions` resources. `silt_sql` includes recipes for browsing sessions and reading a session window in `silt schema`. `--refresh` re-indexes incrementally before tool calls, throttled by `refresh_interval` (config, default `30s`; `--refresh-interval` overrides it, `0s` re-indexes every call). |
| `silt config [init\|path\|show]` | Write an example config, print its path, or show the resolved sources. |
| `silt completion zsh` | Print the Zsh completion script. |

**Filters:** `--project DIR|.|all` (linked worktrees under `<repo>/.worktrees/` fold into the repo), `--host`, `--source`, `--kind main|subagent|side`, `--tool`, `--model`, `--branch`, `--cwd`, `--since 7d|2026-01-31`, `--until`, `--session`, `--exclude-session`. Add `--json` to any query command for machine-readable output.

**SQL views:** `silt schema` also lists read-only views that pre-join events to session metadata: `v_user_messages`, `v_assistant_messages`, `v_tool_calls`, `v_tool_results`, `v_edits`, and `v_files`. Instead of repeating the same joins, query them directly, e.g. `silt sql "SELECT session_id, title FROM v_edits WHERE project = '/path/to/repo' ORDER BY ended_at DESC"`.

`doctor` reports `PASS`, `FAIL`, or `SKIP` for each check. It does not repair, migrate, or create an index. SQLite requires a write-capable connection for the FTS integrity check, but the transaction is rolled back; if another silt process holds the writer lock, rerun once it finishes. The command does not run configured source commands or contact remotes. Stale mirror directories are those for disabled or unconfigured remotes or sources; retained transcripts pruned by a remote are normal. In a checkout with `.tdo/config.json`, `doctor` checks the tracker block locally; use `tdo tracker status` to check approval, authentication, or delivery.

## Using it from agents

**Claude Code:** `claude mcp add silt -- silt mcp --refresh`

**Codex** (`~/.codex/config.toml`):

```toml
[mcp_servers.silt]
command = "silt"
args = ["mcp", "--refresh"]
```

**Pi:** add it as an MCP server the same way, or load the skill in [`skills/silt/SKILL.md`](skills/silt/SKILL.md), which teaches any shell-capable agent the CLI.

The MCP server's instructions tell the agent to search before asking you to repeat context. Nothing is injected into prompts automatically. Besides the tools, it advertises two prompts that spell out the workflow (`search-read-refine` and `session-recap`) and resources for browsing without a tool call: `silt://sessions` lists recent sessions as JSON, and the `silt://sessions/{session}` template reads one transcript.

## Configuration

With no config file, silt indexes whichever of these exist: `~/.pi/agent/sessions`, `~/.pi/agent/side-sessions`, Pi subagent runs under `~/.pi/scratch/subagents`, `~/.claude/projects`, and `~/.codex/sessions`. Run `silt config init` to write `~/.config/silt/config.toml` (override with `SILT_CONFIG`), then edit it. The config usually names your own machines and paths, so keep it out of public repositories.

Each `[[source]]` has a `name`, an `adapter`, and a `root` directory walked recursively. Optional settings are `include` and `exclude` globs, matched against the path relative to `root`; the default include is `*.jsonl` plus `*.jsonl.gz` and `*.jsonl.zst`. Gzip- and zstd-compressed transcripts are decompressed transparently while indexing, and `--raw` offsets refer to the decompressed stream. A pattern without a slash matches the file name at any depth (`*.jsonl`), a pattern with a slash is anchored at the root (`logs/*.jsonl`), and `**` matches any number of directories (`**/private/**`). Excludes win over includes.

| Adapter | Reads |
| --- | --- |
| `pi` | Pi session JSONL. Subagent and side sessions are tagged by path. |
| `claude-code` | Claude Code project transcripts, including `subagents/`. |
| `codex` | Codex rollout files. |
| `generic-jsonl` | Any JSONL. `fields = { session = "sid", ts = "time", role = "msg.role", text = "msg.content", tool = "tool", cwd = "cwd", title = "title" }`, where values are dotted paths. Unmapped fields use those default names. Text may be a string or a list of `{type: text}` blocks. |
| `command` | Runs `command = [...]` and reads NDJSON from stdout in the `generic-jsonl` default shape. Use it for anything that isn't a file: databases, APIs, shell history. Re-indexed when the output changes. |

`SILT_EXCLUDE` (comma-separated globs, with the same semantics as `exclude`) adds exclusions to every source, which is useful for building a separate index with `SILT_INDEX` that omits particular sessions, as an eval does to hide its answer key.

Built-in redaction masks common token formats (API keys, GitHub, GitLab, and Slack tokens, AWS keys, bearer tokens, private keys, `password=…`) before text reaches the index. Add your own patterns with `redact = ['regex', …]`. The raw transcripts are not modified. `silt read --raw` shows the raw line, so treat the index and its output as private.

## Moved and copied transcripts

Renaming or moving a transcript directory keeps the session and its id, and the run reports it as `moved`. When two copies are on disk, as in a remote mirror that still holds the old path, only the more complete one is indexed and the other is reported as a skipped duplicate. If the indexed copy disappears or the other one grows past it, silt switches over.

Two files are the same transcript only if they are in the same source on the same host, share a session id and file name (ignoring `.gz`/`.zst`), and one's indexed events are a prefix of the other's. A move to a different source, or a renamed file, is indexed as a new session. `--dry-run` does not parse files, so it shows a move as one re-index and one removal. Duplicates already in the index are collapsed by `silt index --force`.

## Other machines

```toml
[[remote]]
name = "box"              # host label stored with every session from this machine
ssh = "user@box"          # any ssh destination or ~/.ssh/config alias (default: name)
```

That's all most machines need. With no `[[remote.source]]`, silt syncs the same default locations it indexes locally: `~/.pi/agent/sessions`, `~/.pi/agent/side-sessions`, `~/.pi/scratch/subagents`, `~/.claude/projects`, and `~/.codex/sessions`, all relative to the remote user's home. One ssh call per remote first checks which of those directories exist, and missing ones are skipped. A box with only Claude Code installed just syncs Claude Code.

Add `[[remote.source]]` entries to change that:

```toml
[[remote]]
name = "box"
# defaults = false        # sync only the sources listed below

  [[remote.source]]       # override one default by name: root, include, exclude, adapter
  name = "pi"
  root = "/srv/agent/pi-sessions"

  [[remote.source]]       # skip one default
  name = "codex"
  disable = true

  [[remote.source]]       # add another location
  name = "demo-agent"
  adapter = "generic-jsonl"
  root = "~/.demo-agent/logs"
```

An explicit root that doesn't exist on the remote is an error, not a skip. `silt config show` lists every remote source and marks the defaults.

`silt sync` runs `rsync -a` into `~/.local/share/silt/mirror/<remote>/<source>/`, then indexes. It prints one line per source (status, new transcripts and bytes, elapsed time) and one index line per host; `--verbose` adds the rsync command and raw output, and `--json` emits the same summary for scripts or launchd. ssh runs in `BatchMode`, so it needs key auth; set `SILT_SSH` to use a different ssh command for both the check and rsync. It never deletes anything from the mirror, so history pruned on the remote survives locally. Session ids are `host/source/native_id` (file-qualified when one id spans several files), so machines never collide. The mirror is plain files, so `rg` works on it too. Run it from cron or launchd for continuous sync. The remote only needs rsync and ssh, not silt.

## Design

- **The log is the memory.** Transcripts are append-only. silt stores a flattened, truncated, redacted `text` per event for search, plus the byte offset and length of the original line so `read --raw` can return it verbatim.
- **Closed-loop retrieval.** The agent decides what to search, reads around hits, and refines. Nothing is extracted or summarized at ingest time.
- **Information scent.** Session titles (Pi auto-names, Claude AI titles), first and last prompts, models, branches, and projects come with every hit and every session row, so the agent can usually pick the right session in one hop.
- **Event `seq` is the line number in the transcript.** It stays stable as files grow, so search hits and `read --around` stay valid across re-indexes.

## Development

```sh
mise install          # Go version pinned in mise.toml
just check            # gofmt, vet, race tests, and scripts/smoke.sh, the same as CI
just build            # ./bin/silt
just hooks            # enable the commit-msg hook
```

CI runs on every push and PR and also cross-compiles each release target with `CGO_ENABLED=0`. Releases come from [release-please](https://github.com/googleapis/release-please). PRs are squash-merged with a Conventional Commit title, release-please opens a release PR, and merging that PR tags `vX.Y.Z`, moves the `vX` and `vX.Y` tags, and attaches the binaries. `just hooks` enables the local `commit-msg` check, and CI validates every commit in a pull request.
