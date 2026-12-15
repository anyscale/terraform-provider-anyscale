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
  [[ -f "$f" ]] || continue
  case "$f" in
    .crystl/* | .claude/* | .agents/* | AGENTS.md | CLAUDE.md | CONTRIBUTING.md | .github/scripts/check-product-citations.sh) continue ;;
  esac
  if grep -nIE "$pattern" "$f" | sed "s|^|$f:|"; then status=1; fi
done
if ((status)); then
  echo "product-citations: state the API behavior or cite the backend symbol, not a product commit/PR." >&2
fi
exit "$status"
