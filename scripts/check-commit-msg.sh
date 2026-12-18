#!/bin/sh
# Validate conventional commit messages, for the commit-msg hook and CI.
set -eu

types='build|chore|ci|docs|feat|fix|perf|refactor|revert|style|test'
pattern="^($types)(\([a-zA-Z0-9._/-]+\))?!?: .+"

check_message() {
  subject=$(printf '%s\n' "$1" | sed -e '/^#/d' -e '/^[[:space:]]*$/d' | head -n 1)
  case "$subject" in
    'Merge '* | 'fixup! '* | 'squash! '* | 'Revert "') return 0 ;;
  esac
  if printf '%s\n' "$subject" | grep -Eq "$pattern"; then
    return 0
  fi
  printf 'invalid commit subject: %s\n' "$subject" >&2
  printf 'expected a conventional commit: type(scope): description\n' >&2
  printf 'type must be one of: %s\n' "$types" >&2
  return 1
}

if [ $# -ne 1 ]; then
  echo "usage: $0 FILE | REV-RANGE" >&2
  exit 2
fi

if [ -f "$1" ]; then
  check_message "$(cat "$1")"
  exit 0
fi

status=0
for sha in $(git rev-list "$1"); do
  if ! check_message "$(git log -1 --format=%B "$sha")"; then
    printf '  in commit %s\n' "$(git log -1 --format='%h %s' "$sha")" >&2
    status=1
  fi
done
exit $status
