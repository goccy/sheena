#!/usr/bin/env bash
# cover.sh enforces a minimum per-package statement coverage threshold.
# Usage: scripts/cover.sh [min-percent]   (default 90)
set -euo pipefail

min="${1:-90}"
profile="$(mktemp)"
trap 'rm -f "$profile"' EXIT

# Run tests with coverage across all packages.
go test -coverprofile="$profile" -covermode=atomic ./... >/dev/null

fail=0
# Per-package coverage (skip packages with no statements / no test files).
while read -r pkg cov; do
  pct="${cov%\%}"
  # Compare as floats.
  if awk "BEGIN{exit !($pct < $min)}"; then
    echo "FAIL  $pkg  ${cov} < ${min}%"
    fail=1
  else
    echo "ok    $pkg  ${cov}"
  fi
done < <(go test -cover ./... 2>/dev/null \
  | awk '/coverage:/ {for(i=1;i<=NF;i++) if($i=="coverage:"){print $2, $(i+1)}}')

if [ "$fail" -ne 0 ]; then
  echo "coverage gate failed (min ${min}%)" >&2
  exit 1
fi
echo "coverage gate passed (min ${min}%)"
