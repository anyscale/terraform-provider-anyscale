#!/usr/bin/env bash
# Table-driven tests for .claude/hooks/verify-release-gate.sh.
#
# Feeds JSON tool inputs to the hook with a fixture working directory that holds
# the real scripts/verify-release.sh (and variants of it), and asserts ALLOW for
# the exact reviewed command and BLOCK for every other way of naming the script,
# for a changed script, for a changed pin, for a working directory that is not a
# plain absolute path, and for input it cannot parse.
#
#   bash .github/scripts/verify-release-gate_test.sh
#   VERIFY_RELEASE_GATE_HOOK=/path/to/copy.sh bash .github/scripts/verify-release-gate_test.sh
#
# The second form runs the same table against another copy of the hook, which is
# how the pin-changed and guard-removed FAIL proofs in the PR are produced.
# Test vectors are single-quoted on purpose: they name commands that must reach
# the hook verbatim, so shell expansions are not wanted.
# shellcheck disable=SC2016
set -uo pipefail

ROOT="$(cd "$(dirname "$0")/../.." && pwd)"
HOOK="${VERIFY_RELEASE_GATE_HOOK:-$ROOT/.claude/hooks/verify-release-gate.sh}"

FIXTURE="$(mktemp -d)"
TAMPERED="$(mktemp -d)"
BARE="$(mktemp -d)"
SHIM="$(mktemp -d)"
BADPIN="$(mktemp -d)"
trap 'rm -rf "$FIXTURE" "$TAMPERED" "$BARE" "$SHIM" "$BADPIN"' EXIT

# A working directory holding the real script, and one where it is missing.
mkdir -p "$FIXTURE/scripts"
cp "$ROOT/scripts/verify-release.sh" "$FIXTURE/scripts/verify-release.sh"

# The same script with one byte changed: the hash must no longer match.
mkdir -p "$TAMPERED/scripts"
cp "$ROOT/scripts/verify-release.sh" "$TAMPERED/scripts/verify-release.sh"
printf '\n' >> "$TAMPERED/scripts/verify-release.sh"

# A copy of the hook whose pin no longer matches the real script.
sed 's/^readonly PIN_SHA256=[0-9a-f]\{64\}$/readonly PIN_SHA256=0000000000000000000000000000000000000000000000000000000000000000/' \
  "$HOOK" > "$BADPIN/hook.sh"
chmod +x "$BADPIN/hook.sh"

# A PATH with the tools the hook needs but no shasum, to prove it fails closed.
for tool in bash jq cat awk perl; do
  real="$(command -v "$tool" 2>/dev/null)" && ln -s "$real" "$SHIM/$tool"
done

pass=0
fail=0
failures=()

run_hook() { # $1 = command, $2 = cwd, $3 = hook ; prints "<rc>\t<output>"
  local cmd="$1" cwd="$2" hook="${3:-$HOOK}" rc=0 out
  out=$(jq -cn --arg c "$cmd" --arg d "$cwd" '{tool_input:{command:$c},cwd:$d}' \
        | "$hook" 2>&1) || rc=$?
  printf '%s\t%s' "$rc" "$out"
}

# The same, but for a cwd that is not a JSON string (number, null, object).
run_hook_json_cwd() { # $1 = command, $2 = raw JSON cwd, $3 = hook
  local cmd="$1" cwdjson="$2" hook="${3:-$HOOK}" rc=0 out
  out=$(printf '{"tool_input":{"command":%s},"cwd":%s}' \
          "$(jq -cn --arg c "$cmd" '$c')" "$cwdjson" | "$hook" 2>&1) || rc=$?
  printf '%s\t%s' "$rc" "$out"
}

check() { # $1 = EXPECT (BLOCK|ALLOW), $2 = description, $3 = command, $4 = cwd, $5 = hook
  local expect="$1" desc="$2" cmd="$3" cwd="$4" hook="${5:-$HOOK}"
  local res rc out ok=0
  res="$(run_hook "$cmd" "$cwd" "$hook")"
  rc="${res%%$'\t'*}"
  out="${res#*$'\t'}"

  if [[ "$expect" == BLOCK ]]; then
    [[ "$rc" -ne 0 ]] && grep -q 'Blocked' <<<"$out" && ok=1
  else
    [[ "$rc" -eq 0 ]] && ok=1
  fi

  if [[ "$ok" -eq 1 ]]; then
    pass=$((pass + 1))
    printf 'PASS  %-5s  %s\n' "$expect" "$desc"
  else
    fail=$((fail + 1))
    failures+=("$expect  $desc  (exit $rc)")
    printf 'FAIL  %-5s  %s  [exit %s]\n' "$expect" "$desc" "$rc"
    printf '        cmd: %q\n' "$cmd"
    printf '        cwd: %q\n' "$cwd"
    printf '        out: %s\n' "$out"
  fi
}

check_json_cwd() { # $1 = EXPECT, $2 = description, $3 = command, $4 = raw JSON cwd
  local expect="$1" desc="$2" cmd="$3" cwdjson="$4"
  local res rc out ok=0
  res="$(run_hook_json_cwd "$cmd" "$cwdjson")"
  rc="${res%%$'\t'*}"
  out="${res#*$'\t'}"
  if [[ "$expect" == BLOCK ]]; then
    [[ "$rc" -ne 0 ]] && grep -q 'Blocked' <<<"$out" && ok=1
  else
    [[ "$rc" -eq 0 ]] && ok=1
  fi
  if [[ "$ok" -eq 1 ]]; then
    pass=$((pass + 1))
    printf 'PASS  %-5s  %s\n' "$expect" "$desc"
  else
    fail=$((fail + 1))
    failures+=("$expect  $desc  (exit $rc)")
    printf 'FAIL  %-5s  %s  [exit %s]\n' "$expect" "$desc" "$rc"
    printf '        cmd: %q\n' "$cmd"
    printf '        cwd(json): %s\n' "$cwdjson"
    printf '        out: %s\n' "$out"
  fi
}

# Raw stdin, for the "input the hook cannot parse" case.
check_raw() { # $1 = EXPECT, $2 = description, $3 = raw stdin
  local expect="$1" desc="$2" raw="$3" rc=0 out ok=0
  out=$(printf '%s' "$raw" | "$HOOK" 2>&1) || rc=$?
  if [[ "$expect" == BLOCK ]]; then
    [[ "$rc" -ne 0 ]] && grep -q 'Blocked' <<<"$out" && ok=1
  else
    [[ "$rc" -eq 0 ]] && ok=1
  fi
  if [[ "$ok" -eq 1 ]]; then
    pass=$((pass + 1))
    printf 'PASS  %-5s  %s\n' "$expect" "$desc"
  else
    fail=$((fail + 1))
    failures+=("$expect  $desc  (exit $rc)")
    printf 'FAIL  %-5s  %s  [exit %s]\n' "$expect" "$desc" "$rc"
    printf '        stdin: %q\n' "$raw"
    printf '        out: %s\n' "$out"
  fi
}

echo "hook:    $HOOK"
echo

# ---------------------------------------------------------------------------
# ALLOW: the one reviewed command, byte for byte, with the reviewed script
# ---------------------------------------------------------------------------
check ALLOW "exact command"                 'scripts/verify-release.sh 0.48.0' "$FIXTURE"
check ALLOW "exact command, older version"  'scripts/verify-release.sh 0.47.1' "$FIXTURE"
check ALLOW "exact command, prerelease"     'scripts/verify-release.sh 0.48.0-rc.1' "$FIXTURE"
check ALLOW "no mention at all"             'make test' "$FIXTURE"

# ---------------------------------------------------------------------------
# BLOCK: a mention that is not the exact reviewed command
# ---------------------------------------------------------------------------
check BLOCK "quoted commit message"         'git commit -m "bump scripts/verify-release.sh"' "$FIXTURE"
check BLOCK "diff argument"                 'git diff -- scripts/verify-release.sh' "$FIXTURE"
check BLOCK "cd then relative path"         'cd scripts && ../scripts/verify-release.sh 0.48.0' "$FIXTURE"
check BLOCK "trailing && true"              'scripts/verify-release.sh 0.48.0 && true' "$FIXTURE"
check BLOCK "leading ; chain"               'true; scripts/verify-release.sh 0.48.0' "$FIXTURE"
check BLOCK "--dir test seam"               'scripts/verify-release.sh --dir /tmp/x 0.48.0' "$FIXTURE"
check BLOCK "--key test seam"               'scripts/verify-release.sh --key /tmp/k 0.48.0' "$FIXTURE"
check BLOCK "environment prefix"            'FOO=1 scripts/verify-release.sh 0.48.0' "$FIXTURE"
check BLOCK "leading zero version"          'scripts/verify-release.sh 01.2.3' "$FIXTURE"
check BLOCK "redirect"                      'scripts/verify-release.sh 0.48.0 > /tmp/out' "$FIXTURE"
check BLOCK "two arguments"                 'scripts/verify-release.sh 0.48.0 extra' "$FIXTURE"
check BLOCK "dot-slash prefix"              './scripts/verify-release.sh 0.48.0' "$FIXTURE"
check BLOCK "absolute path"                 '/repo/scripts/verify-release.sh 0.48.0' "$FIXTURE"
check BLOCK "quoted path"                   "'scripts/verify-release.sh' 0.48.0" "$FIXTURE"
check BLOCK "via bash -c"                   "bash -c 'scripts/verify-release.sh 0.48.0'" "$FIXTURE"

# ---------------------------------------------------------------------------
# BLOCK: the exact command, but not byte for byte (whitespace matters now)
# ---------------------------------------------------------------------------
check BLOCK "trailing newline"              $'scripts/verify-release.sh 0.48.0\n' "$FIXTURE"
check BLOCK "trailing space"                'scripts/verify-release.sh 0.48.0 ' "$FIXTURE"
check BLOCK "leading space"                 ' scripts/verify-release.sh 0.48.0' "$FIXTURE"
check BLOCK "leading and trailing blanks"   $'  scripts/verify-release.sh 0.48.0 \n' "$FIXTURE"
check BLOCK "trailing CR"                   $'scripts/verify-release.sh 0.48.0\r' "$FIXTURE"
check BLOCK "tab separator"                 $'scripts/verify-release.sh\t0.48.0' "$FIXTURE"

# ---------------------------------------------------------------------------
# BLOCK: heredoc tricks -- there is no heredoc-body exception
# ---------------------------------------------------------------------------
check BLOCK "mention in a plain heredoc"    $'cat <\'EOF\'\nscripts/verify-release.sh\nEOF' "$FIXTURE"
check BLOCK "command hidden after # <<EOF"  $'true # <<EOF\nscripts/verify-release.sh 1.2.3\nEOF' "$FIXTURE"
check BLOCK "heredoc fed to bash"           $'bash <<EOF\nscripts/verify-release.sh 1.2.3\nEOF' "$FIXTURE"

# ---------------------------------------------------------------------------
# BLOCK: a working directory that is not a plain absolute path
# ---------------------------------------------------------------------------
check BLOCK "cwd with trailing newline"     'scripts/verify-release.sh 0.48.0' "$FIXTURE"$'\n'
check BLOCK "cwd relative"                  'scripts/verify-release.sh 0.48.0' 'repo'
check BLOCK "cwd with control char"         'scripts/verify-release.sh 0.48.0' "/tmp/re"$'\x01'"po"
check_json_cwd BLOCK "cwd is a number"      'scripts/verify-release.sh 0.48.0' '123'
check_json_cwd BLOCK "cwd is null"          'scripts/verify-release.sh 0.48.0' 'null'

# ---------------------------------------------------------------------------
# BLOCK: the reviewed command, but the file it names is not the reviewed one
# ---------------------------------------------------------------------------
check BLOCK "one byte changed"              'scripts/verify-release.sh 0.48.0' "$TAMPERED"
check BLOCK "missing script"                'scripts/verify-release.sh 0.48.0' "$BARE"
check BLOCK "changed pin in the hook"       'scripts/verify-release.sh 0.48.0' "$FIXTURE" "$BADPIN/hook.sh"

# ---------------------------------------------------------------------------
# BLOCK: something the hook cannot check, so it fails closed
# ---------------------------------------------------------------------------
check_raw BLOCK "unparseable input"         'not json at all'
check_raw BLOCK "empty input"               ''
# No shasum on PATH: the exact command against the reviewed script must still be
# refused rather than waved through unchecked.
res="$(PATH="$SHIM" run_hook 'scripts/verify-release.sh 0.48.0' "$FIXTURE")"
rc="${res%%$'\t'*}"
if [[ "$rc" -ne 0 ]]; then
  pass=$((pass + 1))
  printf 'PASS  %-5s  %s\n' "BLOCK" "no shasum on PATH"
else
  fail=$((fail + 1))
  failures+=("BLOCK  no shasum on PATH  (exit $rc)")
  printf 'FAIL  %-5s  %s  [exit %s]\n' "BLOCK" "no shasum on PATH" "$rc"
fi

echo
echo "pass=$pass fail=$fail"
if [[ "$fail" -ne 0 ]]; then
  printf '\nFailures:\n'
  printf '  %s\n' "${failures[@]}"
  exit 1
fi
exit 0
