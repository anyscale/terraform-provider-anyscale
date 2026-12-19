#!/usr/bin/env bash
# Table-driven tests for .claude/hooks/verify-release-gate.sh.
#
# Feeds JSON tool inputs to the hook with a fixture working directory that holds
# the real scripts/verify-release.sh (and variants of it), and asserts ALLOW for
# the exact reviewed command and for commands that name something else (the
# hook's filename, the PR branch, a CI job name, an unrelated description), and
# exit code 2 for every other way of naming the
# script, for a changed or unreadable script, for a changed pin, for a working
# directory that is not a plain absolute path, for a NUL suffix, for a malformed
# or multi-value JSON stream, and for input it cannot parse or inspect.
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
NOJQ="$(mktemp -d)"
UNREADABLE="$(mktemp -d)"
BADPIN="$(mktemp -d)"
STUB="$(mktemp -d)"
trap 'chmod -R u+rwX "$UNREADABLE" 2>/dev/null; rm -rf "$FIXTURE" "$TAMPERED" "$BARE" "$SHIM" "$NOJQ" "$UNREADABLE" "$BADPIN" "$STUB"' EXIT

# A working directory holding the real script, and one where it is missing.
mkdir -p "$FIXTURE/scripts"
cp "$ROOT/scripts/verify-release.sh" "$FIXTURE/scripts/verify-release.sh"

# The same script with one byte changed: the hash must no longer match.
mkdir -p "$TAMPERED/scripts"
cp "$ROOT/scripts/verify-release.sh" "$TAMPERED/scripts/verify-release.sh"
printf '\n' >> "$TAMPERED/scripts/verify-release.sh"

# The real script made unreadable: the hash cannot be taken.
mkdir -p "$UNREADABLE/scripts"
cp "$ROOT/scripts/verify-release.sh" "$UNREADABLE/scripts/verify-release.sh"
chmod 000 "$UNREADABLE/scripts/verify-release.sh"

# A copy of the hook whose pin no longer matches the real script.
sed 's/^readonly PIN_SHA256=[0-9a-f]\{64\}$/readonly PIN_SHA256=0000000000000000000000000000000000000000000000000000000000000000/' \
  "$HOOK" > "$BADPIN/hook.sh"
chmod +x "$BADPIN/hook.sh"

# Two PATHs that lack exactly one tool the hook needs: no shasum, and no jq.
# Everything else the hook reaches for is linked, so the run fails at the missing
# tool (and must still block) instead of dying earlier for want of a helper.
for tool in bash jq cat mktemp tr wc grep awk rm; do
  real="$(command -v "$tool" 2>/dev/null)" && ln -s "$real" "$SHIM/$tool"
done
for tool in bash cat mktemp tr wc grep awk rm shasum; do
  real="$(command -v "$tool" 2>/dev/null)" && ln -s "$real" "$NOJQ/$tool"
done

pass=0
fail=0
failures=()

record() { # $1 = ok (0/1), $2 = EXPECT, $3 = description, $4 = detail, $5 = rc, $6 = out
  local ok="$1" expect="$2" desc="$3" detail="$4" rc="$5" out="$6"
  if [[ "$ok" -eq 1 ]]; then
    pass=$((pass + 1))
    printf 'PASS  %-5s  %s\n' "$expect" "$desc"
  else
    fail=$((fail + 1))
    failures+=("$expect  $desc  (exit $rc)")
    printf 'FAIL  %-5s  %s  [exit %s]\n' "$expect" "$desc" "$rc"
    printf '        %s\n' "$detail"
    printf '        out: %s\n' "$out"
  fi
}

run_hook() { # $1 = command, $2 = cwd, $3 = hook ; prints "<rc>\t<output>"
  local cmd="$1" cwd="$2" hook="${3:-$HOOK}" rc=0 out
  out=$(jq -cn --arg c "$cmd" --arg d "$cwd" '{tool_input:{command:$c},cwd:$d}' \
        | "$hook" 2>&1) || rc=$?
  printf '%s\t%s' "$rc" "$out"
}

check() { # $1 = EXPECT (BLOCK|ALLOW), $2 = description, $3 = command, $4 = cwd, $5 = hook
  local expect="$1" desc="$2" cmd="$3" cwd="$4" hook="${5:-$HOOK}"
  local res rc out ok=0
  res="$(run_hook "$cmd" "$cwd" "$hook")"
  rc="${res%%$'\t'*}"
  out="${res#*$'\t'}"
  if [[ "$expect" == BLOCK ]]; then
    [[ "$rc" -eq 2 ]] && grep -q 'Blocked' <<<"$out" && ok=1
  else
    [[ "$rc" -eq 0 ]] && ok=1
  fi
  record "$ok" "$expect" "$desc" "$(printf 'cmd: %q  cwd: %q' "$cmd" "$cwd")" "$rc" "$out"
}

check_json() { # $1 = EXPECT, $2 = description, $3 = raw JSON input
  local expect="$1" desc="$2" json="$3" rc=0 out ok=0
  out=$(printf '%s' "$json" | "$HOOK" 2>&1) || rc=$?
  if [[ "$expect" == BLOCK ]]; then
    [[ "$rc" -eq 2 ]] && grep -q 'Blocked' <<<"$out" && ok=1
  else
    [[ "$rc" -eq 0 ]] && ok=1
  fi
  record "$ok" "$expect" "$desc" "$(printf 'json: %s' "$json")" "$rc" "$out"
}

stub() { # $1 = tool name, $2 = script body ; installs $STUB/<tool>
  rm -f "${STUB:?}"/*
  printf '#!/usr/bin/env bash\n%s\n' "$2" > "$STUB/$1"
  chmod +x "$STUB/$1"
}

check_env() { # $1 = EXPECT, $2 = description, $3 = "VAR=VAL", $4 = raw JSON input
  local expect="$1" desc="$2" kv="$3" json="$4" rc=0 out ok=0
  out=$(printf '%s' "$json" | env "$kv" "$HOOK" 2>&1) || rc=$?
  if [[ "$expect" == BLOCK ]]; then
    [[ "$rc" -eq 2 ]] && grep -q 'Blocked' <<<"$out" && ok=1
  else
    [[ "$rc" -eq 0 ]] && ok=1
  fi
  record "$ok" "$expect" "$desc" "$(printf 'env: %s' "$kv")" "$rc" "$out"
}

check_bytes() { # $1 = EXPECT, $2 = description, $3 = printf format with one %s
  # Used for inputs that cannot pass through a shell variable, such as a raw NUL.
  local expect="$1" desc="$2" fmt="$3" rc=0 out ok=0
  # A raw NUL or 0x01 byte has to come from printf's own escapes; a shell
  # variable cannot carry it. So the format string is deliberately a template.
  # shellcheck disable=SC2059
  out=$(printf "$fmt" "$FIXTURE" | "$HOOK" 2>&1) || rc=$?
  if [[ "$expect" == BLOCK ]]; then
    [[ "$rc" -eq 2 ]] && grep -q 'Blocked' <<<"$out" && ok=1
  else
    [[ "$rc" -eq 0 ]] && ok=1
  fi
  record "$ok" "$expect" "$desc" "$(printf 'bytes: %q' "$fmt")" "$rc" "$out"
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
# No command at all runs nothing, so the hook leaves it alone.
check_json ALLOW "empty object, no command" '{}'
check_json ALLOW "empty tool_input object"  '{"tool_input":{}}'

# ---------------------------------------------------------------------------
# ALLOW: commands that name something else, even when the script's name appears
# in an unrelated field -- the trigger is the decoded command only
# ---------------------------------------------------------------------------
check ALLOW "shellcheck the hook by filename" 'shellcheck .claude/hooks/verify-release-gate.sh' "$FIXTURE"
check ALLOW "the PR branch name"              'git push origin HEAD:tfp/verify-release-hook' "$FIXTURE"
check ALLOW "a CI job name"                   'gh run view 1 --job verify-release-script' "$FIXTURE"
check_json ALLOW "mention only in description" \
  "$(printf '{"tool_input":{"command":"make test","description":"runs scripts/verify-release.sh"},"cwd":"%s"}' "$FIXTURE")"

# Ordinary commands must not be rejected for their shape when they do not name
# the script: the trigger is decided before the strict form checks.
check ALLOW "multi-line heredoc, no mention"   $'cat <<\'EOF\'\nhello world\nEOF' "$FIXTURE"
check ALLOW "tab in the command, no mention"   $'printf "%s\\t%s\\n" a b' "$FIXTURE"
check ALLOW "long ordinary command"            'go test ./internal/provider/... -run TestAccExample -count=1 -timeout 30m' "$FIXTURE"
check_json ALLOW "no cwd, no mention"          '{"tool_input":{"command":"make test"}}'

# ---------------------------------------------------------------------------
# BLOCK: the script's filename, including through JSON escapes
# ---------------------------------------------------------------------------
check BLOCK "cat the script"                    'cat scripts/verify-release.sh' "$FIXTURE"
check_json BLOCK "escaped slash in the command" \
  "$(printf '{"tool_input":{"command":"cat scripts\\/verify-release.sh"},"cwd":"%s"}' "$FIXTURE")"
check_json BLOCK "unicode escape in the command" \
  "$(printf '{"tool_input":{"command":"cat \\u0076erify-release.sh"},"cwd":"%s"}' "$FIXTURE")"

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
# BLOCK: the exact command, but not byte for byte (whitespace matters)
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
# BLOCK: a NUL suffix cannot hide behind bash dropping it
# ---------------------------------------------------------------------------
check_json BLOCK "exact command plus NUL" \
  "$(printf '{"tool_input":{"command":"scripts/verify-release.sh 0.48.0\\u0000"},"cwd":"%s"}' "$FIXTURE")"
check_json BLOCK "pinned cwd plus NUL" \
  "$(printf '{"tool_input":{"command":"scripts/verify-release.sh 0.48.0"},"cwd":"%s\\u0000"}' "$FIXTURE")"

# ---------------------------------------------------------------------------
# BLOCK: a raw control byte, which a shell variable would silently drop
# ---------------------------------------------------------------------------
check_bytes BLOCK "literal NUL in the command" \
  '{"tool_input":{"command":"scripts/verify-release.sh 0.48.0\0"},"cwd":"%s"}'
check_bytes BLOCK "literal 0x01 in the command" \
  '{"tool_input":{"command":"scripts/verify-release.sh 0.48.0\001"},"cwd":"%s"}'

# ---------------------------------------------------------------------------
# BLOCK: a working directory that is not a plain absolute path
# ---------------------------------------------------------------------------
check BLOCK "cwd with trailing newline"     'scripts/verify-release.sh 0.48.0' "$FIXTURE"$'\n'
check BLOCK "cwd relative"                  'scripts/verify-release.sh 0.48.0' 'repo'
check BLOCK "cwd with control char"         'scripts/verify-release.sh 0.48.0' "/tmp/re"$'\x01'"po"
check_json BLOCK "cwd is a number"          '{"tool_input":{"command":"scripts/verify-release.sh 0.48.0"},"cwd":123}'
check_json BLOCK "cwd is null"              '{"tool_input":{"command":"scripts/verify-release.sh 0.48.0"},"cwd":null}'

# ---------------------------------------------------------------------------
# BLOCK: the reviewed command, but the file it names is not the reviewed one
# ---------------------------------------------------------------------------
check BLOCK "one byte changed"              'scripts/verify-release.sh 0.48.0' "$TAMPERED"
check BLOCK "missing script"                'scripts/verify-release.sh 0.48.0' "$BARE"
check BLOCK "unreadable script"             'scripts/verify-release.sh 0.48.0' "$UNREADABLE"
check BLOCK "changed pin in the hook"       'scripts/verify-release.sh 0.48.0' "$FIXTURE" "$BADPIN/hook.sh"

# ---------------------------------------------------------------------------
# BLOCK: input the hook cannot parse or inspect, so it fails closed
# ---------------------------------------------------------------------------
check_json BLOCK "unparseable input"        'not json at all'
check_json BLOCK "empty input"              ''
check_json BLOCK "JSON array"               '[]'
check_json BLOCK "JSON string"              '"x"'
check_json BLOCK "JSON number"              '1'
check_json BLOCK "jq extraction error"      '{"tool_input":"verify-release","cwd":"/tmp"}'
check_json BLOCK "two JSON values, last an object" '[]{}'
check_json BLOCK "two empty objects"              '{}{}'
check_json BLOCK "tool_input is a string"         '{"tool_input":"x"}'
check_json BLOCK "escaped mention in a string tool_input" \
  '{"tool_input":"\u0076erify-release"}'
# A PATH without shasum or without jq: the exact command must still be refused
# rather than waved through unchecked. The input is built first, with the normal
# PATH, since the jq-missing case cannot build it.
exact_json="$(jq -cn --arg c 'scripts/verify-release.sh 0.48.0' --arg d "$FIXTURE" \
  '{tool_input:{command:$c},cwd:$d}')"
for tool in shasum jq; do
  case "$tool" in
    shasum) path="$SHIM" ;;
    jq)     path="$NOJQ" ;;
  esac
  rc=0
  out=$(printf '%s' "$exact_json" | PATH="$path" "$HOOK" 2>&1) || rc=$?
  ok=0
  [[ "$rc" -eq 2 ]] && grep -q 'Blocked' <<<"$out" && ok=1
  record "$ok" BLOCK "no $tool on PATH" "$(printf 'PATH=%s' "$path")" "$rc" "$out"
done

# ---------------------------------------------------------------------------
# Null and non-string commands: null is the same as missing (nothing runs); a
# non-string is malformed and denies.
# ---------------------------------------------------------------------------
check_json ALLOW "command is null"          '{"tool_input":{"command":null}}'
check_json ALLOW "tool_input is null"       '{"tool_input":null}'
check_json BLOCK "command is a number"      '{"tool_input":{"command":123},"cwd":"/tmp"}'
check_json BLOCK "command is an array"      '{"tool_input":{"command":["x"]},"cwd":"/tmp"}'
check_json BLOCK "command is an object"     '{"tool_input":{"command":{"x":1}},"cwd":"/tmp"}'
check_json BLOCK "command is true"          '{"tool_input":{"command":true},"cwd":"/tmp"}'

# ---------------------------------------------------------------------------
# A failing helper must still block: only exit 2 blocks, so a 0 or 1 exit would
# let the command run unchecked. Each helper is stubbed to fail.
# ---------------------------------------------------------------------------
exact_fix_json="$(jq -cn --arg c 'scripts/verify-release.sh 0.48.0' --arg d "$FIXTURE" \
  '{tool_input:{command:$c},cwd:$d}')"
exact_mod_json="$(jq -cn --arg c 'scripts/verify-release.sh 0.48.0' --arg d "$TAMPERED" \
  '{tool_input:{command:$c},cwd:$d}')"

# mktemp cannot create its file under a bogus TMPDIR.
check_env BLOCK "mktemp fails (bad TMPDIR)" "TMPDIR=/nonexistent-anyscale-tmpdir" "$exact_mod_json"

# jq exits 5 (an error, not "false") on the command-presence query, where a false
# would otherwise be read as "no command" and exit 0.
real_jq="$(command -v jq)"
stub jq "for a in \"\$@\"; do case \"\$a\" in *'tool_input.command != null'*) exit 5;; esac; done
exec '$real_jq' \"\$@\""
check_env BLOCK "jq errors on the presence query" "PATH=$STUB:$PATH" '{"tool_input":{}}'

# cat, tr and shasum failing outright.
real_cat="$(command -v cat)"
stub cat "'$real_cat' > /dev/null; exit 1"
check_env BLOCK "cat fails reading stdin" "PATH=$STUB:$PATH" "$exact_fix_json"

stub tr 'exit 1'
check_env BLOCK "tr fails" "PATH=$STUB:$PATH" "$exact_fix_json"

stub shasum 'exit 1'
check_env BLOCK "shasum fails" "PATH=$STUB:$PATH" "$exact_fix_json"

echo
echo "pass=$pass fail=$fail"
if [[ "$fail" -ne 0 ]]; then
  printf '\nFailures:\n'
  printf '  %s\n' "${failures[@]}"
  exit 1
fi
exit 0
