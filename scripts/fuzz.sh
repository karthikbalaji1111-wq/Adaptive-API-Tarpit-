#!/usr/bin/env bash
# Runs every Go fuzz test for a short while. go test can only fuzz one
# target at a time, so this finds them and runs each in turn.
#
# Settings, all optional:
#   FUZZTIME  how long to fuzz each target (default 30s)
#
# Run it with: make fuzz
set -euo pipefail
cd "$(dirname "$0")/.."

FUZZTIME=${FUZZTIME:-30s}

found=0
while IFS= read -r file; do
  pkg="./$(dirname "$file")"
  while IFS= read -r name; do
    found=$((found + 1))
    echo "fuzzing $name in $pkg for $FUZZTIME"
    go test -run '^$' -fuzz "^${name}\$" -fuzztime "$FUZZTIME" "$pkg" </dev/null
  done < <(grep -oE '^func Fuzz[A-Za-z0-9_]+' "$file" | sed 's/^func //')
done < <(grep -rlE '^func Fuzz[A-Za-z0-9_]+\(f \*testing\.F\)' --include='*_test.go' internal cmd 2>/dev/null | sort)

if [ "$found" -eq 0 ]; then
  echo "no fuzz tests found" >&2
  exit 1
fi
echo "all $found fuzz targets passed"
