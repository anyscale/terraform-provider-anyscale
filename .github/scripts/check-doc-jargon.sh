#!/usr/bin/env bash
# Ratchet: fail when a diff ADDS a line under docs/ containing "backend" or
# "modelled" (any case, whole word). CLAUDE.md lists both as words that never
# reach a published page. Lines already on main are not checked, so existing
# hits fall away as pages are touched.
#
# A word qualifies only if it cannot appear verbatim in a legitimate
# instruction to a practitioner. That is why the list is two words: terms such
# as "Computed" can be the exact attribute behavior a reader must act on.
# Revisit "Computed" after a release with no allowlist churn.
#
# Scope: published pages only. docs/decisions/ and docs/deferred/ are
# maintainer notes, where "backend" is the right word.
#
# Base of the diff:
#   - $DOC_JARGON_BASE when set (CI sets HEAD^1: the merge commit's first
#     parent on a PR, the previous commit on main);
#   - otherwise the merge base of HEAD and origin/main.
# The base is compared against the working tree, so uncommitted edits count;
# a brand-new untracked page is only seen once it is added to git.
#
# Fails closed: any git or awk error, or an unresolvable base, exits 2.
set -euo pipefail

if [[ -n "${DOC_JARGON_BASE:-}" ]]; then
  base=$(git rev-parse --verify --quiet "${DOC_JARGON_BASE}^{commit}") || {
    echo "doc-jargon: cannot resolve DOC_JARGON_BASE=$DOC_JARGON_BASE" >&2
    exit 2
  }
else
  base=$(git merge-base origin/main HEAD) || {
    echo "doc-jargon: cannot find the merge base with origin/main (git fetch origin main?)" >&2
    exit 2
  }
fi

diff=$(git diff -U0 --no-color --no-ext-diff "$base" -- docs/ ':!docs/decisions' ':!docs/deferred') || {
  echo "doc-jargon: git diff failed" >&2
  exit 2
}

rc=0
hits=$(awk '
  /^\+\+\+ / { file = substr($0, 7); next }
  /^@@ / {
    # @@ -a,b +c,d @@ : c is the first new line of the hunk
    split($3, p, ","); line = substr(p[1], 2) + 0; next
  }
  /^\+/ {
    text = substr($0, 2)
    if (tolower(text) ~ /(^|[^a-z0-9_])(backend|modelled)([^a-z0-9_]|$)/)
      printf "%s:%d: %s\n", file, line, text
    line++
  }
' <<<"$diff") || rc=$?
if ((rc != 0)); then
  echo "doc-jargon: awk failed (exit $rc)" >&2
  exit 2
fi

if [[ -n "$hits" ]]; then
  printf '%s\n' "$hits"
  echo "doc-jargon: added lines use \"backend\" or \"modelled\"; say what the reader sees instead (see CLAUDE.md, \"Write for a practitioner\")." >&2
  exit 1
fi
