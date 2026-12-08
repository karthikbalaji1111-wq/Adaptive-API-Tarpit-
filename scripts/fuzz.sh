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

# fuzz_one runs one target. Go's fuzzer can report "context deadline
# exceeded" when its time runs out while it is shrinking an interesting
# input, which is not a failure of the code. Only that case, with no
# failing input saved, is tried once more.
fuzz_one() {
  local name=$1 pkg=$2 out
  out=$(mktemp)
  if go test -run '^$' -fuzz "^${name}\$" -fuzztime "$FUZZTIME" "$pkg" </dev/null 2>&1 | tee "$out"; then
    rm -f "$out"
    return 0
  fi
  if grep -q 'context deadline exceeded' "$out" && ! grep -q 'Failing input written' "$out"; then
    rm -f "$out"
    echo "the fuzzer ran out of time while shrinking an input, not a failure; running $name again"
    go test -run '^$' -fuzz "^${name}\$" -fuzztime "$FUZZTIME" "$pkg" </dev/null
    return
  fi
  rm -f "$out"
  return 1
}

found=0
while IFS= read -r file; do
  pkg="./$(dirname "$file")"
  while IFS= read -r name; do
    found=$((found + 1))
    echo "fuzzing $name in $pkg for $FUZZTIME"
    fuzz_one "$name" "$pkg"
  done < <(grep -oE '^func Fuzz[A-Za-z0-9_]+' "$file" | sed 's/^func //')
done < <(grep -rlE '^func Fuzz[A-Za-z0-9_]+\(f \*testing\.F\)' --include='*_test.go' internal cmd 2>/dev/null | sort)

if [ "$found" -eq 0 ]; then
  echo "no fuzz tests found" >&2
  exit 1
fi
echo "all $found fuzz targets passed"
