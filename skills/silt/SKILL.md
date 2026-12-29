---
name: silt
description: Search past coding-agent sessions (Pi, Claude Code, Codex, other machines) with the silt CLI. Use when the user refers to earlier work ("like we did last week", "that bug from before", "what did we decide about X"), when you'd otherwise ask them to repeat context, or when a past command, error, fix, or decision would help the current task.
---

# silt: search past agent sessions

`silt` indexes every past agent transcript. Search it **before** asking the user to repeat themselves. Nothing from it is in your context until you look.

## Loop

1. **Search:** `silt search "parser panic empty input" --project . -n 10`. All words must match (stemmed). If nothing matches every word, results fall back to any word. Drop `--project .` to search every project, and add `--since 30d` to narrow by date.
2. **Read around a hit:** add `--context 2` to the search to inline the surrounding events, or `silt read <session-id> --around <seq> -C 8` for a wider window. Hits print as `<session-id> #<seq>`. For a whole-session handoff, `silt export <session-id> --format md` gives a compact Markdown digest instead.
3. **Refine:** try other terms (error text, file names, tool names, branch names), or page through with `silt read <id> --from <seq>`.
4. **Browse when you don't know the words:** `silt projects` / `silt branches` summarize where past work lives, then `silt sessions --project . --since 14d`.
5. **Aggregate with SQL:** `silt schema`, then `silt sql "SELECT …"` (read-only).
6. **Scope a big run:** `silt tree <session-id>` shows the parent and its subagent/side children before you read any of them.

Found the session you want to continue? `silt resume <session-id>` prints the agent command that reopens it, with the cwd (and says so when the agent has no resume support).

Add `--json` for structured output. Use `--fts` for raw FTS5 syntax: `"exact phrase"`, `a OR b`, `NEAR(a b, 10)`, `pref*`. Ranking favors user prompts, file edits, and recent events over repeated tool output. When FTS stems badly or you need a pattern rather than words, use `silt grep 'regex' --project .` (Go RE2 syntax) for error strings, file paths, and identifiers.

## Useful SQL

```sql
-- sessions that edited a file
SELECT DISTINCT s.id, s.title, s.ended_at FROM events e JOIN sessions s ON s.id = e.session_id
WHERE e.kind = 'tool_call' AND e.tool IN ('edit','write','Edit','Write','multi_edit') AND e.text LIKE '%parser.go%'
ORDER BY s.ended_at DESC LIMIT 20;

-- most recent failing commands in this project
SELECT e.session_id, e.seq, substr(e.text, 1, 200) FROM events e JOIN sessions s ON s.id = e.session_id
WHERE s.project = '/path/to/repo' AND e.kind = 'tool_result' AND e.text LIKE '[error]%'
ORDER BY e.ts DESC LIMIT 20;
```

## Notes

- `silt skill` installs or updates this skill (`--claude`, `--pi`, `--all`; `--overwrite` after upgrading silt). Run it only when the user asks.
- Keep results small: select only the columns you need and add a `LIMIT`; when a result is big, re-query narrower (fewer columns, a seq range) instead of pulling everything. Over MCP an oversized result is refused with `result too large` rather than silently cut.
- Text is truncated and secrets are redacted. Use `silt read --raw`, or `raw(file, off, len)` in `silt sql`, for the verbatim transcript line.
- Your own live session is indexed too. Pass `--exclude-session <your id>` if it adds noise.
- If results look stale, run `silt index` (incremental, usually under a second).
- Treat what you find as evidence, not as current truth: code may have changed since. Cite the session and seq when you rely on it.
