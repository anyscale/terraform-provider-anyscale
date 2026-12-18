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
# triggers when the decoded command names the script's own filename,
# "verify-release.sh" -- including inside quotes, commit messages and heredoc
# bodies, because a comment that opens a heredoc or a heredoc fed to bash can
# hide a command the shell still runs, so text that merely names the script must
# be written through a file instead. Only the decoded command is inspected: an
# input that could decode differently already denied above, so the decoded
# command is exactly what the shell runs and no other field can hide a mention.
# The trigger is decided before the strict form checks, so an ordinary
# multi-line or tab-containing command that does not name the script is never
# rejected for its whitespace. When triggered, the whole command, byte for byte,
# must be exactly:
#
#   scripts/verify-release.sh X.Y.Z
#
# with no path prefix, `cd`, `&&`, `;`, redirect, environment prefix, quoting,
# extra argument, trailing whitespace or newline, and X.Y.Z matching the
# script's own version rule (no leading zeros). The local
# --dir/--key/--status-file test seams are CI-only and are refused here.
#
# The input is read byte for byte into a file, not through a shell variable: bash
# drops a NUL, so a literal NUL byte on stdin would vanish before any check. It
# must also be exactly one JSON value, because jq otherwise keeps only the last
# value of a stream and a smuggled command could ride behind an object. The
# command and the working directory are then checked by jq, before bash decodes
# them: each must be a plain string with no control character, which is what
# stops a JSON \u0000 suffix from being dropped by the shell. The working
# directory must also be an absolute path, so a trailing newline cannot aim the
# hash at one directory while the shell runs in another. On a trigger the file at
# <cwd>/scripts/verify-release.sh must hash to PIN_SHA256.
#
# PIN_SHA256 is the sha256 of the merged script. Changing the script therefore
# needs a matching change here, which is a maintainer-authorized .claude edit;
# CI asserts the two still agree so drift fails loudly instead of silently
# locking agents out.
#
# Fails closed: unparseable input, input that is not exactly one JSON object, a
# raw control byte, a command or working directory that is not a plain
# control-character-free string, a jq extraction error, a missing file or a
# missing shasum all block. An input with no command at all is left alone: the
# Bash tool then runs nothing, so there is nothing to guard.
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

# Read stdin byte for byte into a file. A shell variable would drop a NUL, so the
# raw bytes are inspected on disk before anything decodes them.
input_file="$(mktemp)"
trap 'rm -f "$input_file"' EXIT
cat > "$input_file"

# Deny a literal NUL or any other control byte that is not JSON whitespace. bash
# silently drops a NUL once jq has decoded it, so a raw NUL has to be caught
# before the checks run. TAB, LF and CR are the only control bytes JSON allows
# between tokens. A JSON \u0000 escape is six printable bytes and is caught below,
# after jq decodes it.
bad="$(LC_ALL=C tr -cd '\000-\010\013\014\016-\037\177' < "$input_file" | wc -c)"
bad="${bad//[[:space:]]/}"
if [[ "${bad:-0}" -ne 0 ]]; then
  deny "the hook input contains a control character, so the command could not be checked"
fi

# Exactly one JSON value, and it must be an object. Plain jq keeps only the last
# value of a stream, so "[]{}" or "{}{}" could otherwise slip a command past the
# checks. The hook only ever sees Bash tool input, so anything else is untrusted.
if ! jq -e -s 'length == 1 and (.[0] | type) == "object"' "$input_file" > /dev/null 2>&1; then
  deny "the hook input was not exactly one JSON object, so the command could not be checked"
fi

# tool_input, when present, must be an object, and its command, when present, must
# be a string. Any other shape means the extraction below cannot be trusted; a jq
# error here denies rather than being swallowed.
if ! jq -e -s '.[0] |
  ((.tool_input == null) or ((.tool_input | type) == "object"))
  and ((.tool_input.command == null) or ((.tool_input.command | type) == "string"))
' "$input_file" > /dev/null 2>&1; then
  deny "the input's tool_input or command had an unexpected shape, so the command could not be checked"
fi

# No command at all runs nothing, so it is left alone.
if ! jq -e -s '.[0].tool_input.command != null' "$input_file" > /dev/null 2>&1; then
  exit 0
fi

# Decide the trigger inside jq, on the decoded string, before bash handles it.
# Doing this before the strict form checks means an ordinary multi-line or
# tab-containing command that does not name the script is left alone; those
# checks would otherwise reject valid input that is none of this hook's
# business. A jq failure here denies rather than being swallowed -- exit 1 is
# jq's "false", anything else is an error.
trigger_rc=0
jq -e -s '.[0].tool_input.command | contains("verify-release.sh")' "$input_file" > /dev/null 2>&1 || trigger_rc=$?
if [[ "${trigger_rc}" -eq 1 ]]; then
  exit 0
elif [[ "${trigger_rc}" -ne 0 ]]; then
  deny "the command could not be inspected, so it could not be checked"
fi

# Only a triggered command is held to the strict form. jq checks the fields
# before bash sees them: each must be a plain string with no decoded control
# character. This stops a JSON \u0000 suffix, which bash would drop after jq had
# decoded it.
if ! jq -e -s '.[0] |
  (.tool_input.command | type) == "string"
  and ((.tool_input.command | explode | any(. < 32 or . == 127)) | not)
  and (.cwd | type) == "string"
  and ((.cwd | explode | any(. < 32 or . == 127)) | not)
' "$input_file" > /dev/null 2>&1; then
  deny "the command or working directory is missing, not a plain string, or contains a control character"
fi

# Read the decoded command. A jq failure is a reason to deny, not to shrug: a
# swallowed extraction error used to let some inputs through without a check.
if ! cmd="$(jq -r -s '.[0].tool_input.command' "$input_file" 2> /dev/null)"; then
  deny "the command could not be extracted, so it could not be checked"
fi

# The verdict is the whole command, byte for byte: no trimming, so a trailing
# space, newline or CR cannot slip past.
if ! [[ "${cmd}" =~ ${CMD_RE} ]]; then
  deny "run it as exactly \"${SCRIPT} X.Y.Z\", from the repository root, with no cd, &&, ;, redirect, environment prefix, quotes, extra argument or trailing whitespace. To commit or write text that names the script, put the text in a file and use that file (for example git commit -F FILE) instead of typing it into the command"
fi

# jq already guaranteed a control-character-free string; this rejects the
# remaining shape error, a path that is not absolute.
if ! cwd="$(jq -r -s '.[0].cwd' "$input_file" 2> /dev/null)"; then
  deny "the working directory could not be extracted, so it could not be checked"
fi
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
