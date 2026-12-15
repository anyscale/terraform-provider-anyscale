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

# scan_added: reads a unified diff on stdin, prints "file:line: text" for each
# added line that uses a listed word. File headers (+++) are only parsed before
# a file's first hunk: inside a hunk, an added line "++ x" also starts with
# "+++ " and must be treated as content.
scan_added() {
  awk '
    /^diff --git / { in_hunk = 0; next }
    !in_hunk && /^\+\+\+ / { file = substr($0, 7); next }
    /^@@ / {
      # @@ -a,b +c,d @@ : c is the first new line of the hunk
      in_hunk = 1; split($3, p, ","); line = substr(p[1], 2) + 0; next
    }
    in_hunk && /^\+/ {
      text = substr($0, 2)
      if (tolower(text) ~ /(^|[^a-z0-9_])(backend|modelled)([^a-z0-9_]|$)/)
        printf "%s:%d: %s\n", file, line, text
      line++
      next
    }
    in_hunk && /^ / { line++ }
  '
}

if [[ "${1:-}" == "--self-test" ]]; then
  # A planted "++ backend" line renders in the diff as "+++ backend". It must
  # be reported under the right file and line, and must not rename the file
  # for the lines after it.
  fixture=$(printf '%s\n' \
    'diff --git a/docs/a.md b/docs/a.md' \
    '--- a/docs/a.md' \
    '+++ b/docs/a.md' \
    '@@ -1,0 +5,3 @@' \
    '+plain' \
    '+++ backend' \
    '+a Modelled word' \
    'diff --git a/docs/b.md b/docs/b.md' \
    '--- a/docs/b.md' \
    '+++ b/docs/b.md' \
    '@@ -1,0 +1 @@' \
    '+clean line')
  got=$(scan_added <<<"$fixture") || { echo "doc-jargon self-test: awk failed" >&2; exit 2; }
  want=$(printf '%s\n' 'docs/a.md:6: ++ backend' 'docs/a.md:7: a Modelled word')
  if [[ "$got" != "$want" ]]; then
    printf 'doc-jargon self-test FAILED\nwant:\n%s\ngot:\n%s\n' "$want" "$got" >&2
    exit 2
  fi
  echo "doc-jargon self-test: ok" >&2
  exit 0
fi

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
hits=$(scan_added <<<"$diff") || rc=$?
if ((rc != 0)); then
  echo "doc-jargon: awk failed (exit $rc)" >&2
  exit 2
fi

if [[ -n "$hits" ]]; then
  printf '%s\n' "$hits"
  echo "doc-jargon: added lines use \"backend\" or \"modelled\"; say what the reader sees instead (see CLAUDE.md, \"Write for a practitioner\")." >&2
  exit 1
fi
