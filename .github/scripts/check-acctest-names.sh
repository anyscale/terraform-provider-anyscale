#!/usr/bin/env bash
# Fail when an acceptance test name would not be selected by a CI shard.
# ci.yml runs `^TestAcc[A-Za-z]+DataSource` and `^TestAcc[A-Za-z]+Resource`; a
# TestAcc* function matching neither never runs and never fails.
#
# Allowlist: TestAccWakeGate (a helper-level test that is intentionally not
# in a shard).
#
# Usage: check-acctest-names.sh [FILE...]   (default: every *_test.go)
set -euo pipefail

if (($# == 0)); then
  files=()
  while IFS= read -r f; do files+=("$f"); done < <(git ls-files '*_test.go')
else
  files=("$@")
fi

status=0
for f in "${files[@]}"; do
  [[ -f "$f" && "$f" == *_test.go ]] || continue
  { grep -nE '^func TestAcc[A-Z]' "$f" || true; } | while IFS= read -r line; do
    name=$(printf '%s' "$line" | sed -E 's/^[0-9]+:func (TestAcc[A-Za-z0-9_]*).*/\1/')
    [[ "$name" == TestAccWakeGate ]] && continue
    if ! [[ "$name" =~ ^TestAcc[A-Za-z]+(DataSource|Resource) ]]; then
      echo "$f:${line%%:*}: $name matches no CI shard (needs ^TestAcc[A-Za-z]+(DataSource|Resource))" >&2
      exit 1
    fi
  done || status=1
done
exit "$status"
