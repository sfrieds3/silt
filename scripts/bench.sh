#!/usr/bin/env bash
# Run the synthetic-index benchmarks and report timings.
# Usage: scripts/bench.sh [extra go test flags, e.g. -benchtime=5x]
#   SILT_BENCH_EVENTS  events in the synthetic corpus (default 200000)
#   BENCH              regexp of benchmarks to run (default .)
#   COUNT              repetitions (default 1; use 5+ with benchstat for stable numbers)
set -euo pipefail
cd "$(dirname "$0")/.."
go test -run '^$' -bench "${BENCH:-.}" -benchmem -count "${COUNT:-1}" "$@" ./internal/benchmarks
