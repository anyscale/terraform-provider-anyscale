#!/usr/bin/env bash
# Fail on a citation of a product-monorepo commit or PR in repo content: a
# reader cannot check it from this repo and it dates badly. Cite the backend
# behavior or symbol instead. Narrow on purpose: it matches only explicit
# commit/PR citations, not any mention of the product repo.
#
# Usage: check-product-citations.sh FILE...
set -euo pipefail

pattern='anyscale/product(#|@|/pull/|/commit/)|(product|monorepo)[ -]?(repo)?[ ]+(commit|PR|pull request)[ ]+(#?[0-9]{3,}|[0-9a-f]{7,40})|(product|monorepo)@[0-9a-f]{7,40}'

status=0
for f in "$@"; do
  case "$f" in
    .crystl/* | .claude/* | .agents/* | AGENTS.md | CLAUDE.md | CONTRIBUTING.md | .github/scripts/check-product-citations.sh) continue ;;
  esac
  # grep exit 0 is a hit, 1 is no match, anything else (missing or unreadable
  # file) is an error and fails the check.
  rc=0
  hits=$(grep -nE "$pattern" "$f") || rc=$?
  if ((rc == 0)); then
    printf '%s\n' "$hits" | sed "s|^|$f:|"
    status=1
  elif ((rc != 1)); then
    echo "product-citations: cannot scan $f (grep exit $rc)" >&2
    status=2
  fi
done
if ((status == 1)); then
  echo "product-citations: state the API behavior or cite the backend symbol, not a product commit/PR." >&2
fi
exit "$status"
