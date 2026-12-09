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
{"type":"message","id":"m1","timestamp":"2026-01-02T03:04:06.000Z","message":{"role":"user","content":[{"type":"text","text":"why does the parser panic on empty input"}]}}
{"type":"message","id":"m2","timestamp":"2026-01-02T03:04:07.000Z","message":{"role":"assistant","model":"demo-model","content":[{"type":"toolCall","id":"t1","name":"bash","arguments":{"command":"go test ./parser"}}],"usage":{"input":100,"output":20,"cacheRead":50,"cacheWrite":0,"cost":{"total":0.01}}}}
{"type":"message","id":"m3","timestamp":"2026-01-02T03:04:08.000Z","message":{"role":"toolResult","toolCallId":"t1","toolName":"bash","content":[{"type":"text","text":"panic: index out of range"}],"isError":true}}
{"type":"message","id":"m4","timestamp":"2026-01-02T03:04:09.000Z","message":{"role":"assistant","model":"demo-model","content":[{"type":"text","text":"Added a length guard to the parser."}],"usage":{"input":200,"output":30,"cacheRead":100,"cacheWrite":0,"cost":{"total":0.02}}}}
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
"$silt" search "parser panic" --json | grep -q '"session": "ci/pi/smoke-1"' || fail "search"
"$silt" search "parser panic" --context 1 --json | grep -q '"hit": true' || fail "search context"
"$silt" sessions --project /work/demo-app --json | grep -q '"events": 4' || fail "sessions"
"$silt" sessions --cwd /work/demo-app --json | grep -q '"events": 4' || fail "cwd filter"
"$silt" search "parser panic" --tool bash --json | grep -q '"tool": "bash"' || fail "tool filter"
"$silt" read smoke-1 --around 3 -C 1 | grep -q 'index out of range' || fail "read"
"$silt" resume smoke-1 | grep -q 'pi --session smoke-1' || fail "resume"
[[ $("$silt" sql "SELECT count(*) FROM events" --json | tr -d ' \n') == *'"rows":[[4]]'* ]] || fail "sql"
"$silt" schema | grep -q 'usage(' || fail "schema missing usage"
"$silt" cost --by model --json | grep -q '"group": "demo-model"' || fail "cost by model"
"$silt" cost --by model --json | grep -q '"cost_usd": 0.03' || fail "cost total"
"$silt" cost --json | grep -q '"total_tokens": 500' || fail "cost tokens"
if "$silt" sql "DELETE FROM events" 2>/dev/null; then fail "sql must be read-only"; fi

# MCP: initialize, list tools, call search.
out=$({ printf '%s\n' \
  '{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"smoke","version":"0"}}}' \
  '{"jsonrpc":"2.0","method":"notifications/initialized"}' \
  '{"jsonrpc":"2.0","id":2,"method":"tools/list"}' \
  '{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"silt_search","arguments":{"query":"length guard"}}}'
  sleep 1; } | "$silt" mcp)
for want in silt_sessions silt_search silt_read silt_sql 'smoke-1'; do
  grep -q "$want" <<<"$out" || fail "mcp missing $want"
done
echo "smoke: ok"
