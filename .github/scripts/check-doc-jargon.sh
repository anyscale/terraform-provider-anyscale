#!/usr/bin/env bash
# Vale over the published prose. .vale.ini is the only scope list: every tracked
# Markdown file is handed to Vale, and Vale lints the ones its section glob
# matches. Vale's own exit code is the policy: an error-level alert fails (1),
# warnings and suggestions print and pass, a Vale failure is 2. Rules and the
# reason for each level: .github/styles/AnyscaleProvider/README.md.
#
# --self-test plants a banned word on one page per published root and requires
# an error on each, so a rule or a section glob that stops matching fails here
# instead of passing as zero alerts.
set -euo pipefail

# The Install Vale step in ci.yml pins this version and its SHA-256.
VALE_VERSION=3.32.0

cd "$(git rev-parse --show-toplevel)"

got=$(vale --version 2>/dev/null) || { echo "doc-jargon: install Vale $VALE_VERSION (https://github.com/vale-cli/vale/releases/tag/v$VALE_VERSION)" >&2; exit 2; }
if [[ "$got" != "vale version $VALE_VERSION" ]]; then
  echo "doc-jargon: found \"$got\", pinned $VALE_VERSION" >&2
  [[ -n "${CI:-}" ]] && exit 2
fi

# Every scope glob must be Markdown, so the pre-commit filter (\.md$) covers it.
# Vale accepts a section header indented, so the match does too.
if grep -E '^[[:space:]]*\[' .vale.ini | tr -d '[]{}' | tr ',' '\n' | grep -v '\.md$'; then
  echo "doc-jargon: a .vale.ini section names a non-Markdown path; widen the doc-jargon files: filter in .pre-commit-config.yaml" >&2
  exit 2
fi

if [[ "${1:-}" == "--self-test" ]]; then
  tmp=$(mktemp -d)
  trap 'rm -rf "$tmp"' EXIT
  cp .vale.ini "$tmp/" && mkdir "$tmp/.github" && cp -R .github/styles "$tmp/.github/"
  planted=(README.md templates/guides/p.md docs/index.md docs/resources/p.md docs/data-sources/p.md docs/ephemeral-resources/p.md examples/p/README.md)
  for f in "${planted[@]}"; do mkdir -p "$tmp/$(dirname "$f")"; echo 'a backend line' >"$tmp/$f"; done
  rc=0
  out=$(cd "$tmp" && vale --config .vale.ini --output=line "${planted[@]}") || rc=$?
  ((rc == 1)) || { echo "doc-jargon self-test FAILED: vale exited $rc, want 1 for alerts and no failure" >&2; exit 2; }
  for f in "${planted[@]}"; do
    grep -q "^$f:1:.*AnyscaleProvider.Backend" <<<"$out" || { echo "doc-jargon self-test FAILED: no error on $f" >&2; exit 2; }
  done
  echo "doc-jargon self-test: ok"
  exit 0
fi

list=$(mktemp) && trap 'rm -f "$list"' EXIT
git ls-files -z '*.md' >"$list" || { echo "doc-jargon: git ls-files failed" >&2; exit 2; }
files=()
while IFS= read -r -d '' f; do files+=("$f"); done <"$list"
((${#files[@]})) || { echo "doc-jargon: no tracked Markdown files" >&2; exit 2; }
rc=0
vale --config .vale.ini "${files[@]}" || rc=$?
if [[ "${GITHUB_ACTIONS:-}" == "true" ]]; then
  vale --config .vale.ini --output=.github/vale-annotations.tmpl "${files[@]}" || true
fi
if ((rc == 1)); then
  echo "doc-jargon: say what the reader sees instead (provider-conventions skill, \"Write for a practitioner\"). Fix generated pages in the MarkdownDescription, then make docs; put a verbatim product string in a code span." >&2
fi
exit "$rc"
