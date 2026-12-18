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
# triggers on any occurrence of scripts/verify-release.sh anywhere in the raw
# command -- including inside quotes, a commit message or a heredoc body. There
# is no "data" exception: a heredoc or comment that opens a heredoc can hide a
# command the shell still runs, so text that merely names the script must be
# written through a file instead. When triggered, the whole command, byte for
# byte, must be exactly:
#
#   scripts/verify-release.sh X.Y.Z
#
# with no path prefix, `cd`, `&&`, `;`, redirect, environment prefix, quoting,
# extra argument, trailing whitespace or newline, and X.Y.Z matching the
# script's own version rule (no leading zeros). The local
# --dir/--key/--status-file test seams are CI-only and are refused here.
#
# The working directory the shell will run in is read from the hook input and
# must be a plain absolute path with no control characters; anything else is
# refused rather than hashed, so a trailing newline cannot point the hash at one
# directory while the command runs in another. On a trigger the file at
# <cwd>/scripts/verify-release.sh must hash to PIN_SHA256.
#
# PIN_SHA256 is the sha256 of the merged script. Changing the script therefore
# needs a matching change here, which is a maintainer-authorized .claude edit;
# CI asserts the two still agree so drift fails loudly instead of silently
# locking agents out. A concurrent process could swap the file between this
# check and the exec; such a process is itself visible to the auto-mode check.
#
# Fails closed: unparseable input, an unreadable command, a missing or unusable
# working directory, a missing file or a missing shasum all block.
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

# Read the command byte for byte. jq -j adds no newline, and the trailing
# sentinel keeps command substitution from stripping any newline the value
# itself ends with, so it is seen exactly rather than silently shortened.
cmd="$(printf '%s' "$input" | jq -j '.tool_input.command, "\u0001"' 2>/dev/null)" \
  || deny "the command could not be read from the hook input"
cmd="${cmd%$'\x01'}"
[[ -z "${cmd}" ]] && exit 0

# Commands that never name the script are not this hook's business.
if [[ "${cmd}" != *"${SCRIPT}"* ]]; then
  exit 0
fi

# The verdict is the whole command, byte for byte: no trimming, so a trailing
# space, newline or CR cannot slip past.
if ! [[ "${cmd}" =~ ${CMD_RE} ]]; then
  deny "run it as exactly \"${SCRIPT} X.Y.Z\", from the repository root, with no cd, &&, ;, redirect, environment prefix, quotes, extra argument or trailing whitespace. To commit or write text that names the script, put the text in a file and use that file (for example git commit -F FILE) instead of typing it into the command"
fi

# The working directory has to be usable as given: a plain absolute path with no
# control characters. Otherwise a trailing newline could aim the hash at a
# different directory than the one the shell runs in.
cwd="$(printf '%s' "$input" | jq -j '.cwd, "\u0001"' 2>/dev/null)" \
  || deny "the hook input carried no usable working directory"
cwd="${cwd%$'\x01'}"
if [[ -z "${cwd}" || "${cwd}" != /* || "${cwd}" == *[[:cntrl:]]* ]]; then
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
