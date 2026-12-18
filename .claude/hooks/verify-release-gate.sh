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
# triggers on any mention of scripts/verify-release.sh outside a heredoc body:
# heredoc text is data (a commit message, a note written through `git commit -F
# -`), so a message that names the script may pass only that way. Anywhere else
# the command has to be the exact reviewed one:
#
#   scripts/verify-release.sh X.Y.Z
#
# with no path prefix, `cd`, `&&`, `;`, redirect, environment prefix, quoting or
# extra argument, and X.Y.Z matching the script's own version rule (no leading
# zeros). The local --dir/--key/--status-file test seams are CI-only and are
# refused here. On a trigger the file at <cwd>/scripts/verify-release.sh is
# hashed with shasum and must equal PIN_SHA256 below.
#
# PIN_SHA256 is the sha256 of the merged script. Changing the script therefore
# needs a matching change here, which is a maintainer-authorized .claude edit;
# CI asserts the two still agree so drift fails loudly instead of silently
# locking agents out. A concurrent process could swap the file between this
# check and the exec; such a process is itself visible to the auto-mode check.
#
# Fails closed: unparseable input, an unreadable command, a missing file or a
# missing shasum all block.
set -euo pipefail

readonly PIN_SHA256=c4fc6bec6df7c48235a776af0b903ec065bc3fed4a164e61d09c0449c707a021
readonly SCRIPT=scripts/verify-release.sh
# The script's own VERSION rule, so the two cannot disagree about what a version
# is: three plain decimals with no leading zero, and an optional -suffix.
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
cmd="$(printf '%s' "$input" | jq -r '.tool_input.command // empty' 2>/dev/null || true)"
[[ -z "${cmd}" ]] && exit 0

# Commands that never name the script are not this hook's business. Check the
# raw text first so the common case does no more work than that.
if [[ "${cmd}" != *"${SCRIPT}"* ]]; then
  exit 0
fi

# Strip heredoc bodies: a mention inside one is data, not an argument the shell
# will run. The remainder keeps everything else, quotes included, so a mention
# in a `-m` message or an echo argument still triggers.
stripped="$(perl - "${cmd}" <<'PERL'
use strict;
use warnings;

my $s = $ARGV[0] // '';
my $n = length $s;
my $out = '';
my $i = 0;
my @pending;

sub copy { $out .= $_[0]; }

while ($i < $n) {
    my $c = substr($s, $i, 1);

    if ($c eq "'") {
        my $j = index($s, "'", $i + 1);
        if ($j < 0) { print STDERR "unterminated single quote\n"; exit 3; }
        copy(substr($s, $i, $j - $i + 1));
        $i = $j + 1;
        next;
    }

    if ($c eq '"') {
        my $j = $i + 1;
        while ($j < $n) {
            my $d = substr($s, $j, 1);
            if ($d eq '\\') { $j += 2; next; }
            if ($d eq '"') { $j++; last; }
            $j++;
        }
        if ($j > $n) { print STDERR "unterminated double quote\n"; exit 3; }
        copy(substr($s, $i, $j - $i));
        $i = $j;
        next;
    }

    if ($c eq '\\') {
        copy(substr($s, $i, 2));
        $i += 2;
        next;
    }

    if ($c eq '<' && substr($s, $i + 1, 1) eq '<') {
        # <<< is a here-string: its word is an argument, not a heredoc body.
        if (substr($s, $i + 2, 1) eq '<') {
            copy('<<<');
            $i += 3;
            next;
        }
        my $j = $i + 2;
        my $strip_tabs = 0;
        if (substr($s, $j, 1) eq '-') { $strip_tabs = 1; $j++; }
        while ($j < $n && substr($s, $j, 1) =~ /[ \t]/) { $j++; }
        my $delim = '';
        my $q = substr($s, $j, 1);
        if ($q eq "'" || $q eq '"') {
            my $k = index($s, $q, $j + 1);
            if ($k < 0) { print STDERR "unterminated heredoc delimiter\n"; exit 3; }
            $delim = substr($s, $j + 1, $k - $j - 1);
            $j = $k + 1;
        } else {
            while ($j < $n && substr($s, $j, 1) =~ /[^\s;&|()<>]/) {
                $delim .= substr($s, $j, 1);
                $j++;
            }
        }
        if ($delim eq '') { print STDERR "heredoc without a delimiter\n"; exit 3; }
        copy(' ');
        push @pending, { delim => $delim, strip => $strip_tabs };
        $i = $j;
        next;
    }

    if ($c eq "\n") {
        copy($c);
        $i++;
        while (@pending) {
            my $h = shift @pending;
            my $found = 0;
            while ($i < $n) {
                my $nl = index($s, "\n", $i);
                my $end = ($nl < 0) ? $n : $nl;
                my $line = substr($s, $i, $end - $i);
                my $cmp = $line;
                $cmp =~ s/^\t+// if $h->{strip};
                if ($cmp eq $h->{delim}) {
                    $i = ($nl < 0) ? $n : $nl + 1;
                    $found = 1;
                    last;
                }
                $i = ($nl < 0) ? $n : $nl + 1;
            }
            if (!$found) { print STDERR "unterminated heredoc\n"; exit 3; }
        }
        next;
    }

    copy($c);
    $i++;
}

print $out;
PERL
)" || deny "could not scan the command for heredocs"

if [[ "${stripped}" != *"${SCRIPT}"* ]]; then
  exit 0
fi

# Trim surrounding whitespace; an interior newline or separator stays, so it
# cannot match the exact form below.
trimmed="${cmd}"
trimmed="${trimmed#"${trimmed%%[![:space:]]*}"}"
trimmed="${trimmed%"${trimmed##*[![:space:]]}"}"

if ! [[ "${trimmed}" =~ ${CMD_RE} ]]; then
  deny "run it as exactly \"${SCRIPT} X.Y.Z\", from the repository root, with no cd, &&, ;, redirect, environment prefix, quotes or extra argument"
fi

cwd="$(printf '%s' "$input" | jq -r '.cwd // empty' 2>/dev/null || true)"
if [[ -z "${cwd}" ]]; then
  deny "the hook input carried no working directory, so the script could not be located"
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
