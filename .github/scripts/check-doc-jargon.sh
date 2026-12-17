#!/usr/bin/env bash
# Ratchet: fail when a change ADDS a line of published prose that Vale reports
# at error level. The words and their levels are the AnyscaleProvider style in
# .github/styles/AnyscaleProvider (see its README.md); this script only decides
# which alerts count. Lines already on main are not checked, so existing hits
# fall away as pages are touched. Warnings and suggestions on added lines are
# printed but never fail. Under GitHub Actions (GITHUB_ACTIONS=true) each error
# and warning on an added line is also emitted as an ::error / ::warning
# workflow command, so it shows inline on the PR diff.
#
# A word qualifies as an error only if it cannot appear verbatim in a
# legitimate instruction to a practitioner. A verbatim product string goes in a
# code span, which Vale ignores; in a guide, a scoped Vale comment also works.
# Never use a Vale comment inside a MarkdownDescription: it would land in the
# generated page's frontmatter.
#
# Scope (also the sections of .vale.ini): README.md, templates/guides/*.md,
# docs/index.md, docs/resources, docs/data-sources, docs/ephemeral-resources.
#
# Base of the diff:
#   - $DOC_JARGON_BASE when set (CI sets HEAD^1: the merge commit's first
#     parent on a PR, the previous commit on main);
#   - otherwise the merge base of HEAD and origin/main.
# The base is compared against the working tree, so uncommitted edits count;
# a brand-new untracked page is only seen once it is added to git.
#
# Fails closed: a missing or wrong-version Vale, any git, awk, vale or jq
# error, or an unresolvable base, exits 2.
set -euo pipefail

# Keep in step with the Install Vale step in .github/workflows/ci.yml, which
# also pins the SHA-256 of the release tarball.
VALE_VERSION=3.32.0

SCOPE=(README.md 'templates/guides/*.md' docs/index.md docs/resources docs/data-sources docs/ephemeral-resources)

cd "$(git rev-parse --show-toplevel)"

# added_lines: reads a unified diff on stdin, prints "file:line" for each added
# line. File headers (+++) are only parsed before a file's first hunk: inside a
# hunk, an added line "++ x" also starts with "+++ " and is content.
added_lines() {
  awk '
    /^diff --git / { in_hunk = 0; next }
    !in_hunk && /^\+\+\+ / { file = substr($0, 7); next }
    /^@@ / {
      # @@ -a,b +c,d @@ : c is the first new line of the hunk
      in_hunk = 1; split($3, p, ","); line = substr(p[1], 2) + 0; next
    }
    in_hunk && /^\+/ { printf "%s:%d\n", file, line; line++; next }
    in_hunk && /^ / { line++ }
  '
}

# run_vale CONFIG_DIR FILE...: prints "file<TAB>line<TAB>severity<TAB>check<TAB>message"
# for every alert. Vale exits 1 when it finds an error-level alert and 2 on a
# real failure, so only 2 and above stop the run.
# The raw JSON is kept for annotations(), which must escape real CR/LF: jq's
# @tsv turns them into the literal text "\r"/"\n", which GitHub would render
# verbatim instead of as a line break.
VALE_JSON=""
run_vale() {
  local dir=$1 out rc=0
  shift
  out=$(cd "$dir" && vale --config .vale.ini --output=JSON "$@") || rc=$?
  if ((rc > 1)); then
    echo "doc-jargon: vale failed (exit $rc)" >&2
    return 2
  fi
  VALE_JSON=$out
  jq -r 'to_entries[] | .key as $f | .value[] | [$f, .Line, .Severity, .Check, .Message] | @tsv' <<<"$out" || {
    echo "doc-jargon: could not read vale's JSON output" >&2
    return 2
  }
}

# annotations ADDED_FILE: prints GitHub Actions workflow commands (::error /
# ::warning) for each error or warning on an added line, so the hit shows inline
# on the PR. Built from the raw Vale JSON, not the TSV, so a real CR/LF in the
# message escapes to %0D/%0A (jq's @tsv would hand through the literal "\r"/"\n"
# text instead). Suggestions are not annotated. Values escape % first, then
# CR/LF; a property also escapes ':' and ','.
annotations() {
  [[ -n "${VALE_JSON:-}" ]] || return 0
  jq -r --rawfile added "$1" '
    def esc:     gsub("%"; "%25") | gsub("\r"; "%0D") | gsub("\n"; "%0A");
    def escprop: esc | gsub(":"; "%3A") | gsub(","; "%2C");
    ($added | split("\n") | map(select(length > 0))
      | map({(.): true}) | add // {}) as $set
    | to_entries[]
    | .key as $f
    | .value[]
    | select(.Severity == "error" or .Severity == "warning")
    | select($set[$f + ":" + (.Line | tostring)])
    | "::\(if .Severity == "error" then "error" else "warning" end)"
      + " file=\($f | escprop),line=\(.Line)::\(.Message | esc) [\(.Check)]"
  ' <<<"${VALE_JSON}"
}

# report ADDED_FILE ALERTS_FILE: prints the alerts that sit on added lines and
# returns 1 if any is an error. Warnings and suggestions are printed with a
# "note" prefix. Under GitHub Actions it also emits ::error / ::warning
# annotations for the same lines.
report() {
  local out rc=0
  out=$(awk -F'\t' '
    NR == FNR { added[$0] = 1; next }
    ($1 ":" $2) in added {
      tag = ($3 == "error") ? "error" : "note"
      printf "%s:%s: %s: %s [%s]\n", $1, $2, tag, $5, $4
      if ($3 == "error") bad = 1
    }
    END { exit bad ? 1 : 0 }
  ' "$1" "$2") || rc=$?
  [[ -n "$out" ]] && printf '%s\n' "$out"
  if [[ "${GITHUB_ACTIONS:-}" == "true" ]]; then
    annotations "$1"
  fi
  return "$rc"
}

require_vale() {
  command -v vale >/dev/null 2>&1 || {
    echo "doc-jargon: vale is not installed; install Vale $VALE_VERSION from its release tarball (https://github.com/vale-cli/vale/releases/tag/v$VALE_VERSION; brew cannot pin a version) and jq" >&2
    exit 2
  }
  command -v jq >/dev/null 2>&1 || { echo "doc-jargon: jq is not installed; install jq along with Vale $VALE_VERSION" >&2; exit 2; }
  local got
  got=$(vale --version) || { echo "doc-jargon: vale --version failed" >&2; exit 2; }
  [[ "$got" == "vale version $VALE_VERSION" ]] || {
    echo "doc-jargon: found \"$got\"; install Vale $VALE_VERSION from its release tarball (https://github.com/vale-cli/vale/releases/tag/v$VALE_VERSION; brew cannot pin a version)" >&2
    exit 2
  }
}

if [[ "${1:-}" == "--self-test" ]]; then
  require_vale
  # 1. A planted "++ backend" line renders in the diff as "+++ backend". It
  #    must be an added line, and must not rename the file after it.
  fixture=$(printf '%s\n' \
    'diff --git a/docs/a.md b/docs/a.md' \
    '--- a/docs/a.md' \
    '+++ b/docs/a.md' \
    '@@ -1,0 +5,3 @@' \
    '+plain' \
    '+++ backend' \
    '+third' \
    'diff --git a/docs/b.md b/docs/b.md' \
    '--- a/docs/b.md' \
    '+++ b/docs/b.md' \
    '@@ -1,0 +1 @@' \
    '+clean line')
  got=$(added_lines <<<"$fixture") || { echo "doc-jargon self-test: awk failed" >&2; exit 2; }
  want=$(printf '%s\n' docs/a.md:5 docs/a.md:6 docs/a.md:7 docs/b.md:1)
  if [[ "$got" != "$want" ]]; then
    printf 'doc-jargon self-test FAILED (diff parsing)\nwant:\n%s\ngot:\n%s\n' "$want" "$got" >&2
    exit 2
  fi

  # 2. Vale with the repository's own config: an error on an added line fails,
  #    the same word on an unchanged line does not, a warning or suggestion never fails,
  #    and a code span is ignored.
  tmp=$(mktemp -d)
  trap 'rm -rf "$tmp"' EXIT
  mkdir -p "$tmp/docs/resources"
  cp .vale.ini "$tmp/.vale.ini"
  mkdir -p "$tmp/.github"
  cp -R .github/styles "$tmp/.github/styles"
  printf '%s\n' \
    'an unchanged backend line' \
    'an added backend line' \
    'Computed is only a suggestion' \
    "a \`backend\` code span" >"$tmp/docs/resources/f.md"
  run_vale "$tmp" docs/resources/f.md >"$tmp/alerts" || exit 2
  printf 'docs/resources/f.md:2\ndocs/resources/f.md:3\ndocs/resources/f.md:4\n' >"$tmp/added"
  rc=0
  GITHUB_ACTIONS='' report "$tmp/added" "$tmp/alerts" >"$tmp/report" || rc=$?
  if ((rc != 1)) || ! grep -q 'f.md:2: error' "$tmp/report" || grep -q 'f.md:1:' "$tmp/report" || grep -q 'f.md:4:' "$tmp/report"; then
    printf 'doc-jargon self-test FAILED (added-line error)\n' >&2
    cat "$tmp/report" >&2
    exit 2
  fi
  printf 'docs/resources/f.md:3\n' >"$tmp/added"
  rc=0
  GITHUB_ACTIONS='' report "$tmp/added" "$tmp/alerts" >"$tmp/report" || rc=$?
  if ((rc != 0)) || ! grep -q 'f.md:3: note' "$tmp/report"; then
    printf 'doc-jargon self-test FAILED (a suggestion must not fail)\n' >&2
    cat "$tmp/report" >&2
    exit 2
  fi
  # A warning must never fail either. No word rule sits at warning, so feed
  # report() a synthetic warning row on an added line.
  printf 'docs/resources/f.md\t5\twarning\tAnyscaleProvider.Test\tmsg\n' >>"$tmp/alerts"
  printf 'docs/resources/f.md:5\n' >"$tmp/added"
  rc=0
  GITHUB_ACTIONS='' report "$tmp/added" "$tmp/alerts" >"$tmp/report" || rc=$?
  if ((rc != 0)) || ! grep -q 'f.md:5: note' "$tmp/report"; then
    printf 'doc-jargon self-test FAILED (a warning must not fail)\n' >&2
    cat "$tmp/report" >&2
    exit 2
  fi
  # 3. GitHub annotations read the raw JSON, so a real CR/LF escapes to
  #    %0D/%0A (the TSV path would hand through the literal "\r"/"\n" text),
  #    file properties escape ':' and ',', and a suggestion is not annotated.
  VALE_JSON='{"docs/a:b,c.md":[{"Line":2,"Severity":"error","Check":"Test.One","Message":"first\nsecond\r\nthird%"}],"docs/resources/f.md":[{"Line":5,"Severity":"warning","Check":"AnyscaleProvider.Test","Message":"warn"},{"Line":3,"Severity":"suggestion","Check":"AnyscaleProvider.Computed","Message":"skip"}]}'
  printf 'docs/a:b,c.md:2\ndocs/resources/f.md:3\ndocs/resources/f.md:5\n' >"$tmp/added"
  got=$(annotations "$tmp/added")
  if ! grep -q '^::error file=docs/a%3Ab%2Cc.md,line=2::first%0Asecond%0D%0Athird%25 \[Test.One\]$' <<<"$got" \
     || ! grep -q '^::warning file=docs/resources/f.md,line=5::warn \[AnyscaleProvider.Test\]$' <<<"$got" \
     || grep -q 'line=3' <<<"$got"; then
    printf 'doc-jargon self-test FAILED (GitHub annotations)\n%s\n' "$got" >&2
    exit 2
  fi
  echo "doc-jargon self-test: ok" >&2
  exit 0
fi

require_vale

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

diff=$(git diff -U0 --no-color --no-ext-diff "$base" -- "${SCOPE[@]}") || {
  echo "doc-jargon: git diff failed" >&2
  exit 2
}

tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT

added_lines <<<"$diff" >"$tmp/added" || { echo "doc-jargon: awk failed" >&2; exit 2; }
[[ -s "$tmp/added" ]] || exit 0

# Only files that still exist (a deleted file has no added lines anyway).
files=()
while IFS= read -r f; do
  [[ -f "$f" ]] && files+=("$f")
done < <(cut -d: -f1 "$tmp/added" | sort -u)
((${#files[@]} > 0)) || exit 0

run_vale . "${files[@]}" >"$tmp/alerts" || exit 2

rc=0
report "$tmp/added" "$tmp/alerts" || rc=$?
if ((rc != 0)); then
  cat >&2 <<'MSG'
doc-jargon: a line this change adds uses a word the style bans in published prose.
Say what the reader sees instead (.agents/skills/provider-conventions/SKILL.md, "Write for a
practitioner"); the rule's message
and .github/styles/AnyscaleProvider/README.md give the reason.
A hit on a generated page (docs/resources, docs/data-sources) is fixed in the attribute's
MarkdownDescription under internal/provider/, then `make docs`; a guide hit is fixed in
templates/guides/. Put a verbatim product string in a code span.
MSG
  exit 1
fi
