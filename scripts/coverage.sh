#!/usr/bin/env bash
# Run the test suite with race detection and a coverage profile, then print the total.
# Usage: scripts/coverage.sh [profile]   (default: coverage.out)
set -euo pipefail

profile=${1:-coverage.out}
go test -race -covermode=atomic -coverprofile="$profile" ./...
total=$(go tool cover -func="$profile" | tail -n 1)
echo "$total"
if [[ -n ${GITHUB_STEP_SUMMARY:-} ]]; then
  echo "$total" >> "$GITHUB_STEP_SUMMARY"
fi
