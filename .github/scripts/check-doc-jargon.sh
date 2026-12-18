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

list=$(mktemp) && tmp=$(mktemp -d) && trap 'rm -rf "$list" "$tmp"' EXIT
git ls-files -z '*.md' >"$list" || { echo "doc-jargon: git ls-files failed" >&2; exit 2; }
cp .vale.ini "$tmp/" && mkdir "$tmp/.github" && cp -R .github/styles "$tmp/.github/"
# A non-Markdown section would be linted by Vale but never selected by the
# pre-commit filter (\.md$): plant a banned word per tracked non-Markdown
# extension under every published root and require no alert, asking Vale itself.
planted=(README.md templates/guides/p.md docs/index.md docs/resources/p.md docs/data-sources/p.md docs/ephemeral-resources/p.md examples/p/README.md)
files=()
while IFS= read -r -d '' f; do files+=("$f"); done <"$list"
((${#files[@]})) || { echo "doc-jargon: no tracked Markdown files" >&2; exit 2; }
tracked=$(git ls-files) || { echo "doc-jargon: git ls-files failed" >&2; exit 2; }
exts=()
while IFS= read -r ext; do exts+=("$ext"); done < <(printf '%s\n' "$tracked" | grep -oE '\.[^./]+$' | sort -u | grep -vx '\.md')
read -r -a roots <<<"$(for f in "${planted[@]}"; do dirname "$f"; done | sort -u)" || true
((${#exts[@]})) || { echo "doc-jargon: no non-Markdown extension to probe" >&2; exit 2; }
probes=()
for ext in "${exts[@]}"; do for r in "${roots[@]}"; do mkdir -p "$tmp/$r"; echo 'a backend line' >"$tmp/$r/probe$ext"; probes+=("$r/probe$ext"); done; done
rc=0; out=$(cd "$tmp" && vale --config .vale.ini --output=line "${probes[@]}") || rc=$?
((rc <= 1)) || { echo "doc-jargon: vale failed on the non-Markdown scope probe (exit $rc)" >&2; exit 2; }
[[ -z "$out" ]] || { echo "doc-jargon: a .vale.ini section reaches a non-Markdown path; widen the doc-jargon files: filter in .pre-commit-config.yaml" >&2; echo "$out" | head -2 >&2; exit 2; }
if [[ "${1:-}" == "--self-test" ]]; then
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

rc=0
vale --config .vale.ini "${files[@]}" || rc=$?
if [[ "${GITHUB_ACTIONS:-}" == "true" ]]; then
  vale --config .vale.ini --output=.github/vale-annotations.tmpl "${files[@]}" || true
fi
if ((rc == 1)); then
  echo "doc-jargon: say what the reader sees instead (provider-conventions skill, \"Write for a practitioner\"). Fix generated pages in the MarkdownDescription, then make docs; put a verbatim product string in a code span." >&2
fi
exit "$rc"
