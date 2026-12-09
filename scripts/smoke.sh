#!/usr/bin/env bash
# End-to-end smoke test: index a generic fixture transcript, then query it every way.
# Usage: scripts/smoke.sh [path/to/silt]   (default: builds ./cmd/silt into a temp dir)
set -euo pipefail

tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
silt=${1:-}
if [[ -z $silt ]]; then
  silt=$tmp/silt
  go build -o "$silt" ./cmd/silt
fi

mkdir -p "$tmp/sessions/demo-app"
cat > "$tmp/sessions/demo-app/s1.jsonl" <<'JSONL'
{"type":"session","version":3,"id":"smoke-1","timestamp":"2026-01-02T03:04:05.000Z","cwd":"/work/demo-app"}
{"type":"custom","customType":"worktree-selection","data":{"branchLabel":"feat/smoke"}}
{"type":"message","id":"m1","timestamp":"2026-01-02T03:04:06.000Z","message":{"role":"user","content":[{"type":"text","text":"why does the parser panic on empty input"}]}}
{"type":"message","id":"m2","timestamp":"2026-01-02T03:04:07.000Z","message":{"role":"assistant","content":[{"type":"toolCall","id":"t1","name":"bash","arguments":{"command":"go test ./parser"}}]}}
{"type":"message","id":"m3","timestamp":"2026-01-02T03:04:08.000Z","message":{"role":"toolResult","toolCallId":"t1","toolName":"bash","content":[{"type":"text","text":"panic: index out of range"}],"isError":true}}
{"type":"message","id":"m4","timestamp":"2026-01-02T03:04:09.000Z","message":{"role":"assistant","content":[{"type":"text","text":"Added a length guard to the parser."}]}}
JSONL
cat > "$tmp/config.toml" <<EOF2
host = "ci"
index = "$tmp/index.db"
[[source]]
name = "pi"
adapter = "pi"
root = "$tmp/sessions"
EOF2
export SILT_CONFIG=$tmp/config.toml

fail() { echo "smoke: $*" >&2; exit 1; }

"$silt" version
"$silt" index --dry-run | grep -q '1 would be re-indexed' || fail "dry run before first index"
[[ ! -e "$tmp/index.db" ]] || fail "dry run created the index"
"$silt" index | grep -q '1 re-indexed' || fail "first index"
"$silt" index --dry-run | grep -q '0 would be re-indexed' || fail "dry run after index"
"$silt" index | grep -q '0 re-indexed' || fail "second index should be incremental"
out=$("$silt" doctor) || fail "doctor on healthy index"
for check in config lock schema events_fts files mirror; do
  grep -q "^PASS $check:" <<<"$out" || fail "doctor missing PASS $check"
done
if out=$("$silt" doctor --index "$tmp/missing.db" --json 2>/dev/null); then fail "doctor must fail for a missing index"; fi
grep -q '"status": "FAIL"' <<<"$out" || fail "doctor --json missing failure"
[[ ! -e "$tmp/missing.db" && ! -e "$tmp/missing.db.lock" ]] || fail "doctor created an index or lock"
"$silt" search "parser panic" --json | grep -q '"session": "ci/pi/smoke-1"' || fail "search"
"$silt" search "parser panic" --context 1 --json | grep -q '"hit": true' || fail "search context"
"$silt" sessions --project /work/demo-app --json | grep -q '"events": 4' || fail "sessions"
"$silt" sessions --cwd /work/demo-app --json | grep -q '"events": 4' || fail "cwd filter"
"$silt" search "parser panic" --tool bash --json | grep -q '"tool": "bash"' || fail "tool filter"
"$silt" projects --json | grep -q '"project": "/work/demo-app"' || fail "projects"
"$silt" branches --json | grep -q '"branch": "feat/smoke"' || fail "branches"
"$silt" read smoke-1 --around 3 -C 1 | grep -q 'index out of range' || fail "read"
"$silt" resume smoke-1 | grep -q 'pi --session smoke-1' || fail "resume"
digest=$("$silt" export smoke-1 --format md)
grep -q 'Added a length guard' <<<"$digest" || fail "export"
grep -q 'Tool call' <<<"$digest" || fail "export tool call"
grep -q 'panic: index out of range' <<<"$digest" || fail "export error result"
if "$silt" export smoke-1 --format pdf 2>/dev/null; then fail "bad export format accepted"; fi
"$silt" tree smoke-1 | grep -q 'smoke-1.*(current)' || fail "tree"
[[ $("$silt" sql "SELECT count(*) FROM events" --json | tr -d ' \n') == *'"rows":[[4]]'* ]] || fail "sql"
if "$silt" sql "DELETE FROM events" 2>/dev/null; then fail "sql must be read-only"; fi

# MCP: initialize, list tools, call search.
out=$({ printf '%s\n' \
  '{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"smoke","version":"0"}}}' \
  '{"jsonrpc":"2.0","method":"notifications/initialized"}' \
  '{"jsonrpc":"2.0","id":2,"method":"tools/list"}' \
  '{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"silt_search","arguments":{"query":"length guard"}}}' \
  '{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"silt_stats","arguments":{}}}' \
  '{"jsonrpc":"2.0","id":5,"method":"resources/list"}' \
  '{"jsonrpc":"2.0","id":6,"method":"resources/read","params":{"uri":"silt://sessions/ci/pi/smoke-1"}}' \
  '{"jsonrpc":"2.0","id":7,"method":"prompts/list"}'
  sleep 1; } | "$silt" mcp)
for want in silt_sessions silt_search silt_read silt_sql silt_stats 'smoke-1' 'silt://sessions' 'silt://sessions/ci/pi/smoke-1' search-read-refine session-recap; do
for want in silt_sessions silt_search silt_read silt_tree silt_sql 'smoke-1'; do
  grep -q "$want" <<<"$out" || fail "mcp missing $want"
done

# Prune drops old sessions from the index; a later index rebuilds them from the transcript.
out=$("$silt" prune --older-than 2030-01-01 --dry-run)
grep -q 'would prune 1 session' <<<"$out" || fail "prune dry run"
[[ $("$silt" sql "SELECT count(*) FROM sessions" --json | tr -d ' \n') == *'"rows":[[1]]'* ]] || fail "dry run changed the index"
out=$("$silt" prune --older-than 2030-01-01)
grep -q 'pruned 1 session' <<<"$out" || fail "prune"
[[ $("$silt" sql "SELECT count(*) FROM sessions" --json | tr -d ' \n') == *'"rows":[[0]]'* ]] || fail "prune left sessions behind"
"$silt" index >/dev/null
[[ $("$silt" sql "SELECT count(*) FROM sessions" --json | tr -d ' \n') == *'"rows":[[1]]'* ]] || fail "index did not rebuild pruned sessions"
echo "smoke: ok"
