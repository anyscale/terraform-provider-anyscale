#!/usr/bin/env bash
# PreToolUse guard for scripts/verify-release.sh.
#
# scripts/verify-release.sh runs gpg and gpgv, which settings.json denies
# outright: "Bash(gpg:*)" stays in deny. Agents may run only this one reviewed
# file, and settings.json carries the matching allow line
# "Bash(scripts/verify-release.sh:*)". An allow by path would run whatever bytes
# sit at that path, and an agent can edit a worktree file far more easily than
# it can edit this hook. So the allow is paired with a content pin: this hook
# hashes the file the shell would run and refuses unless it is exactly the
# merged script.
#
# The hook only denies (exit 2); the allow still comes from settings.json. It
# triggers on any occurrence of verify-release anywhere in the raw input or the
# decoded command -- including quotes, commit messages and heredoc bodies. There
# is no "data" exception: a comment that opens a heredoc or a heredoc fed to
# bash can hide a command the shell still runs, so text that merely names the
# script must be written through a file instead. When triggered, the whole
# command, byte for byte, must be exactly:
#
#   scripts/verify-release.sh X.Y.Z
#
# with no path prefix, `cd`, `&&`, `;`, redirect, environment prefix, quoting,
# extra argument, trailing whitespace or newline, and X.Y.Z matching the
# script's own version rule (no leading zeros). The local
# --dir/--key/--status-file test seams are CI-only and are refused here.
#
# The command and the working directory are checked by jq, before bash decodes
# them: each must be a plain string with no control character. bash silently
# drops a NUL once jq has decoded it, so without that check an exact command or
# the pinned path could carry a hidden NUL suffix. The working directory must
# also be an absolute path, so a trailing newline cannot aim the hash at one
# directory while the shell runs in another. On a trigger the file at
# <cwd>/scripts/verify-release.sh must hash to PIN_SHA256.
#
# PIN_SHA256 is the sha256 of the merged script. Changing the script therefore
# needs a matching change here, which is a maintainer-authorized .claude edit;
# CI asserts the two still agree so drift fails loudly instead of silently
# locking agents out.
#
# Fails closed: unparseable input, a command or working directory that is not a
# plain control-character-free string, a missing file or a missing shasum all
# block. An input with no command at all is left alone: the Bash tool then runs
# nothing, so there is nothing to guard.
#
# Known residual risk, accepted and not addressed here: a shell function or an
# alias defined in the user's own profile could shadow the exact command name
# before it runs, and a process running concurrently could swap the file between
# this hook's hash and the exec. Both need control of an environment this hook
# cannot see.
set -euo pipefail

readonly PIN_SHA256=c4fc6bec6df7c48235a776af0b903ec065bc3fed4a164e61d09c0449c707a021
readonly SCRIPT=scripts/verify-release.sh
# The script's own VERSION rule, so the two cannot disagree about what a version
# is: three plain decimals with no leading zero, and an optional -suffix. This
# matches the whole command; `$` does not match before a trailing newline, and
# there is no wildcard for surrounding whitespace, so any extra byte fails.
readonly CMD_RE='^scripts/verify-release\.sh (0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(-[0-9A-Za-z.]+)?$'

deny() {
  printf 'Blocked (verify-release): %s\n' "$1" >&2
  exit 2
}

input="$(cat)"

# The hook only ever sees Bash tool input, which is a JSON object. Anything else
# means the check cannot be trusted, so it blocks rather than guessing.
if ! printf '%s' "$input" | jq -e 'type == "object"' > /dev/null 2>&1; then
  deny "the hook input was not a JSON object, so the command could not be checked"
fi

# Commands that cannot name the script are not this hook's business. Look at both
# the raw text and the decoded command, so neither a NUL nor an escape in the
# JSON can hide a mention from the other. No command at all runs nothing, so it
# is left alone.
probe="$(printf '%s' "$input" | jq -r '.tool_input.command // empty' 2>/dev/null || true)"
if [[ "${input}" != *verify-release* && "${probe}" != *verify-release* ]]; then
  exit 0
fi

# jq checks the fields before bash sees them: each must be a plain string with
# no control character. This is what stops a NUL suffix, which bash would drop.
if ! printf '%s' "$input" | jq -e '
  (.tool_input.command | type) == "string"
  and ((.tool_input.command | explode | any(. < 32 or . == 127)) | not)
  and (.cwd | type) == "string"
  and ((.cwd | explode | any(. < 32 or . == 127)) | not)
' > /dev/null 2>&1; then
  deny "the command or working directory is missing, not a plain string, or contains a control character"
fi

cmd="$(printf '%s' "$input" | jq -r '.tool_input.command')"
[[ -z "${cmd}" ]] && exit 0

# The verdict is the whole command, byte for byte: no trimming, so a trailing
# space, newline or CR cannot slip past.
if ! [[ "${cmd}" =~ ${CMD_RE} ]]; then
  deny "run it as exactly \"${SCRIPT} X.Y.Z\", from the repository root, with no cd, &&, ;, redirect, environment prefix, quotes, extra argument or trailing whitespace. To commit or write text that names the script, put the text in a file and use that file (for example git commit -F FILE) instead of typing it into the command"
fi

# jq already guaranteed an absolute path with no control characters; this only
# rejects the remaining shape errors.
cwd="$(printf '%s' "$input" | jq -r '.cwd')"
if [[ "${cwd}" != /* ]]; then
  deny "the hook input's working directory is not a plain absolute path"
fi

path="${cwd}/${SCRIPT}"
if [[ ! -f "${path}" ]]; then
  deny "no ${SCRIPT} under ${cwd}"
fi

if ! command -v shasum > /dev/null 2>&1; then
  deny "shasum is not on PATH, so ${SCRIPT} could not be checked"
fi

actual="$(shasum -a 256 "${path}" 2>/dev/null | awk '{print $1}')" || actual=""
if [[ "${actual}" != "${PIN_SHA256}" ]]; then
  deny "${SCRIPT} under ${cwd} is not the reviewed copy (sha256 ${actual:-unreadable}, expected ${PIN_SHA256}); restore it from origin/main instead of editing it"
fi

exit 0
