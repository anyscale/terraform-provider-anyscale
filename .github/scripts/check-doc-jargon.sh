#!/usr/bin/env bash
# Fail when Vale reports an error-level alert in the published prose. The words
# and their levels are the AnyscaleProvider style in .github/styles/AnyscaleProvider
# (see its README.md); the level in the rule file is the policy and this script
# only carries it out: errors fail, while warnings and suggestions are printed
# and never fail. Every run checks the whole scope. Under GitHub Actions
# (GITHUB_ACTIONS=true) each error and warning is also emitted as an ::error /
# ::warning workflow command, so it shows inline on the PR diff.
#
# A word qualifies as an error only if it cannot appear verbatim in a
# legitimate instruction to a practitioner. A verbatim product string goes in a
# code span, which Vale ignores; in a guide, a scoped Vale comment also works.
# Never use a Vale comment inside a MarkdownDescription: it would land in the
# generated page's frontmatter.
#
# Scope: README.md, templates/guides/*.md, docs/index.md, docs/resources,
# docs/data-sources, docs/ephemeral-resources, examples (the example READMEs).
# Keep it in step with the section
# headers in .vale.ini: the self-test plants a banned word in one file per entry
# and fails unless every one of them raises an error. The doc-jargon hook's
# files: filter in .pre-commit-config.yaml narrows it once more, since a path
# the filter does not match is never checked by pre-commit, so the self-test
# requires every scope path to match that filter too.
#
# Fails closed: a missing or wrong-version Vale, a missing python3, a scope
# entry that matches nothing, a scope that expands to no files, an unreadable
# doc-jargon files: filter, or any vale or jq error, exits 2.
set -euo pipefail

# Keep in step with the Install Vale step in .github/workflows/ci.yml, which
# also pins the SHA-256 of the release tarball.
VALE_VERSION=3.32.0

SCOPE=(README.md 'templates/guides/*.md' docs/index.md docs/resources docs/data-sources docs/ephemeral-resources examples)

cd "$(git rev-parse --show-toplevel)"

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

# annotations: prints GitHub Actions workflow commands (::error / ::warning) for
# every error and warning, so the hit shows inline on the PR. Built from the raw
# Vale JSON, not the TSV, so a real CR/LF in the message escapes to %0D/%0A
# (jq's @tsv would hand through the literal "\r"/"\n" text instead). Suggestions
# are not annotated. Values escape % first, then CR/LF; a property also escapes
# ':' and ','.
annotations() {
  [[ -n "${VALE_JSON:-}" ]] || return 0
  jq -r '
    def esc:     gsub("%"; "%25") | gsub("\r"; "%0D") | gsub("\n"; "%0A");
    def escprop: esc | gsub(":"; "%3A") | gsub(","; "%2C");
    to_entries[]
    | .key as $f
    | .value[]
    | select(.Severity == "error" or .Severity == "warning")
    | "::\(if .Severity == "error" then "error" else "warning" end)"
      + " file=\($f | escprop),line=\(.Line)::\(.Message | esc) [\(.Check)]"
  ' <<<"${VALE_JSON}"
}

# report ALERTS_FILE: prints every alert and returns 1 if any is an error.
# Warnings and suggestions are printed with a "note" prefix. Under GitHub
# Actions it also emits ::error / ::warning annotations for every error and
# warning.
report() {
  local out rc=0
  out=$(awk -F'\t' '
    {
      tag = ($3 == "error") ? "error" : "note"
      printf "%s:%s: %s: %s [%s]\n", $1, $2, tag, $5, $4
      if ($3 == "error") bad = 1
    }
    END { exit bad ? 1 : 0 }
  ' "$1") || rc=$?
  [[ -n "$out" ]] && printf '%s\n' "$out"
  if [[ "${GITHUB_ACTIONS:-}" == "true" ]]; then
    annotations
  fi
  return "$rc"
}

# scope_files: prints the files the SCOPE entries name, one per line, relative
# to the current directory. A directory contributes its Markdown pages; any
# other entry is a path or a glob that must match something.
scope_files() {
  local entry
  for entry in "${SCOPE[@]}"; do
    if [[ -d "$entry" ]]; then
      find "$entry" -type f -name '*.md' | sort
    elif ! compgen -G "$entry" >/dev/null; then
      echo "doc-jargon: scope entry \"$entry\" matches nothing" >&2
      return 1
    else
      compgen -G "$entry"
    fi
  done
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
  tmp=$(mktemp -d)
  trap 'rm -rf "$tmp"' EXIT
  cp .vale.ini "$tmp/.vale.ini"
  mkdir -p "$tmp/.github"
  cp -R .github/styles "$tmp/.github/styles"

  # 1. Vale with the repository's own config: an error fails wherever it sits,
  #    a suggestion does not fail, and a code span is ignored.
  mkdir -p "$tmp/docs/resources"
  printf '%s\n' \
    'a backend line' \
    'Computed is only a suggestion' \
    "a \`backend\` code span" >"$tmp/docs/resources/f.md"
  run_vale "$tmp" docs/resources/f.md >"$tmp/alerts" || exit 2
  rc=0
  GITHUB_ACTIONS='' report "$tmp/alerts" >"$tmp/report" || rc=$?
  if ((rc != 1)) || ! grep -q 'f.md:1: error' "$tmp/report" || ! grep -q 'f.md:2: note' "$tmp/report" || grep -q 'f.md:3:' "$tmp/report"; then
    printf 'doc-jargon self-test FAILED (an error must fail, a suggestion must not, a code span is ignored)\n' >&2
    cat "$tmp/report" >&2
    exit 2
  fi
  printf '%s\n' 'Computed is only a suggestion' >"$tmp/docs/resources/g.md"
  run_vale "$tmp" docs/resources/g.md >"$tmp/suggestions" || exit 2
  rc=0
  GITHUB_ACTIONS='' report "$tmp/suggestions" >"$tmp/report" || rc=$?
  if ((rc != 0)) || ! grep -q 'g.md:1: note' "$tmp/report"; then
    printf 'doc-jargon self-test FAILED (a suggestion must not fail)\n' >&2
    cat "$tmp/report" >&2
    exit 2
  fi

  # 2. A warning must never fail either. No rule sits at warning, so feed
  #    report() a synthetic warning row.
  printf 'docs/resources/f.md\t1\twarning\tAnyscaleProvider.Test\tmsg\n' >"$tmp/warnings"
  rc=0
  GITHUB_ACTIONS='' report "$tmp/warnings" >"$tmp/report" || rc=$?
  if ((rc != 0)) || ! grep -q 'f.md:1: note' "$tmp/report"; then
    printf 'doc-jargon self-test FAILED (a warning must not fail)\n' >&2
    cat "$tmp/report" >&2
    exit 2
  fi

  # 3. Every SCOPE entry matches a .vale.ini section: plant a banned word in one
  #    file per entry and require an error from each. A section that stops
  #    covering a scope entry raises nothing at all, so without this check the
  #    uncovered pages would pass silently. Keep this list one file per SCOPE
  #    entry, in the same order.
  planted=(README.md templates/guides/planted.md docs/index.md docs/resources/planted.md docs/data-sources/planted.md docs/ephemeral-resources/planted.md examples/planted.md)
  ((${#planted[@]} == ${#SCOPE[@]})) || {
    echo "doc-jargon self-test FAILED (add a planted file for every SCOPE entry)" >&2
    exit 2
  }
  for f in "${planted[@]}"; do
    mkdir -p "$tmp/$(dirname "$f")"
    printf 'a backend line\n' >"$tmp/$f"
  done
  (cd "$tmp" && scope_files) >"$tmp/scope-list" || { echo "doc-jargon self-test FAILED (scope_files)" >&2; exit 2; }
  files=()
  while IFS= read -r f; do files+=("$f"); done <"$tmp/scope-list"
  ((${#files[@]} > 0)) || { echo "doc-jargon self-test FAILED (the scope is empty)" >&2; exit 2; }
  run_vale "$tmp" "${files[@]}" >"$tmp/scope-alerts" || exit 2
  for f in "${planted[@]}"; do
    awk -F'\t' -v f="$f" '$1 == f && $3 == "error" { found = 1 } END { exit found ? 0 : 1 }' "$tmp/scope-alerts" || {
      printf 'doc-jargon self-test FAILED (.vale.ini has no section covering SCOPE entry for %s)\n' "$f" >&2
      exit 2
    }
  done

  # 4. GitHub annotations read the raw JSON, so a real CR/LF escapes to
  #    %0D/%0A (the TSV path would hand through the literal "\r"/"\n" text),
  #    file properties escape ':' and ',', and a suggestion is not annotated.
  VALE_JSON='{"docs/a:b,c.md":[{"Line":2,"Severity":"error","Check":"Test.One","Message":"first\nsecond\r\nthird%"}],"docs/resources/f.md":[{"Line":5,"Severity":"warning","Check":"AnyscaleProvider.Test","Message":"warn"},{"Line":3,"Severity":"suggestion","Check":"AnyscaleProvider.Computed","Message":"skip"}]}'
  got=$(annotations)
  if ! grep -q '^::error file=docs/a%3Ab%2Cc.md,line=2::first%0Asecond%0D%0Athird%25 \[Test.One\]$' <<<"$got" \
     || ! grep -q '^::warning file=docs/resources/f.md,line=5::warn \[AnyscaleProvider.Test\]$' <<<"$got" \
     || grep -q 'line=3' <<<"$got"; then
    printf 'doc-jargon self-test FAILED (GitHub annotations)\n%s\n' "$got" >&2
    exit 2
  fi
  # 5. The pre-commit hook runs this script only on files its doc-jargon files:
  #    filter matches, so a scope path the filter misses is a page no commit
  #    ever checks. The probes are one file per SCOPE entry (a directory entry
  #    is probed inside it), plus a nested examples page because the filter has
  #    to match at any depth. Matching uses python3's re.search, the engine
  #    pre-commit itself runs, so an ERE approximation here cannot pass while
  #    pre-commit skips the file.
  #
  #    Reading the filter is strict on purpose. Only a single-line quoted or
  #    plain scalar is understood; a block scalar, a flow collection, an anchor
  #    or anything else this parser does not implement exits 2 rather than
  #    being guessed at, because a guess is how a filter silently becomes an
  #    empty alternative that matches every path. The hook's item ends at its
  #    next sibling or at any line indented no further than its dash, so a
  #    malformed sibling cannot donate its files: to this hook. And a filter
  #    that matches the empty string, or an unrelated path, is a failure: it
  #    would accept everything and so would check nothing.
  cp .pre-commit-config.yaml "$tmp/.pre-commit-config.yaml"
  command -v python3 >/dev/null 2>&1 || {
    echo "doc-jargon self-test FAILED (python3 is required to read the pre-commit hook and match its files: filter the way pre-commit does)" >&2
    exit 2
  }
  probes=()
  for entry in "${SCOPE[@]}"; do
    if [[ "$entry" == *'*'* ]]; then
      probes+=("${entry//\*/planted}")
    elif [[ "$entry" == *.md ]]; then
      probes+=("$entry")
    else
      probes+=("$entry/planted.md")
    fi
  done
  probes+=("examples/planted/nested.md")
  if ! python3 - "$tmp/.pre-commit-config.yaml" "${probes[@]}" <<'PY'
import re
import sys

config_path = sys.argv[1]
paths = sys.argv[2:]


def fail(message):
    sys.exit("doc-jargon self-test FAILED (%s)" % message)


lines = open(config_path, encoding="utf-8").read().splitlines()
hook_dash = None
hook_start = None
for number, line in enumerate(lines):
    match = re.match(r"^(\s*)-\s+id:\s*['\"]?doc-jargon['\"]?\s*$", line)
    if match:
        hook_dash, hook_start = len(match.group(1)), number
        break
if hook_start is None:
    fail("no '- id: doc-jargon' item in .pre-commit-config.yaml")

# The item ends at its next sibling list item or at any line indented no
# further than its dash, so a sibling with odd spacing cannot donate its keys.
raw = None
for line in lines[hook_start + 1:]:
    stripped = line.strip()
    if not stripped or stripped.startswith("#"):
        continue
    if len(line) - len(line.lstrip()) <= hook_dash:
        break
    match = re.match(r"^\s+files:(.*)$", line)
    if not match:
        continue
    if raw is not None:
        fail("the doc-jargon hook has more than one files: key")
    raw = match.group(1)

if raw is None:
    fail("no files: key under the doc-jargon hook in .pre-commit-config.yaml")

# Only a single-line quoted or plain scalar is understood. Anything else is a
# shape this parser does not implement, and guessing is how a filter becomes an
# empty alternative that matches every path.
text = raw.strip()
if not text:
    fail("the doc-jargon files: value is empty; only a single-line quoted or plain scalar is supported")
if text[0] in "|>":
    fail(
        "the doc-jargon files: value is a block scalar (starts with %r); only a "
        "single-line quoted or plain scalar is supported" % text[0]
    )
if text[0] in "[]{}&*!%@`":
    fail(
        "the doc-jargon files: value starts with %r (a YAML collection, anchor, "
        "tag or directive); only a single-line quoted or plain scalar is supported" % text[0]
    )

if text[0] in "'\"":
    quote = text[0]
    end = text.find(quote, 1)
    if end < 0:
        fail("the doc-jargon files: value opens a quote it does not close on the same line")
    tail = text[end + 1:].strip()
    if tail and not tail.startswith("#"):
        fail("the doc-jargon files: value has %r after its closing quote" % tail)
    pattern = text[1:end].replace(quote * 2, quote)
else:
    pattern = re.split(r"\s+#", text, maxsplit=1)[0].strip()
if not pattern:
    fail("the doc-jargon files: value is empty once unquoted")

try:
    rx = re.compile(pattern)
except re.error as exc:
    fail("the doc-jargon files: value does not compile as a regex: %s" % exc)

# A filter that accepts everything checks nothing, and a misread value is
# exactly what produces one, so both of these are failures rather than passes.
if rx.search("") is not None:
    fail("the doc-jargon files: filter '%s' matches the empty string, so it accepts every path" % pattern)
if rx.search("zz/none.txt") is not None:
    fail(
        "the doc-jargon files: filter '%s' matches an unrelated path like zz/none.txt, "
        "so it accepts paths this scope does not cover" % pattern
    )

missing = [path for path in paths if rx.search(path) is None]
for path in missing:
    print(
        "doc-jargon self-test FAILED (the pre-commit doc-jargon files: filter does not "
        "match %s, so a commit touching it would skip the check)" % path,
        file=sys.stderr,
    )
sys.exit(1 if missing else 0)
PY
  then
    echo "doc-jargon self-test FAILED (cannot read the doc-jargon files: filter, or it does not cover the scope)" >&2
    exit 2
  fi

  echo "doc-jargon self-test: ok" >&2
  exit 0
fi

require_vale

tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT

scope_files >"$tmp/scope" || exit 2
files=()
while IFS= read -r f; do files+=("$f"); done <"$tmp/scope"
((${#files[@]} > 0)) || { echo "doc-jargon: the scope expanded to no files" >&2; exit 2; }

run_vale . "${files[@]}" >"$tmp/alerts" || exit 2

rc=0
report "$tmp/alerts" || rc=$?
if ((rc != 0)); then
  cat >&2 <<'MSG'
doc-jargon: published prose uses a word the style bans.
Say what the reader sees instead (.agents/skills/provider-conventions/SKILL.md, "Write for a
practitioner"); the rule's message and .github/styles/AnyscaleProvider/README.md give the reason.
A hit on a generated page (docs/resources, docs/data-sources) is fixed in the attribute's
MarkdownDescription under internal/provider/, then `make docs`; a guide hit is fixed in
templates/guides/. Put a verbatim product string in a code span.
MSG
  exit 1
fi
