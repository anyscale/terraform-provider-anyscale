#!/usr/bin/env bash
# PreToolUse guard for `gh pr ready`. Only the court's hand may mark a PR
# ready for review, and only once the author, the hand and the cross-reviewer
# agree on the PR's head commit (see AGENTS.md, "Hard gates"). Converting
# back to a draft (--undo) is always allowed.
#
# Only commands the shell would run count: heredoc bodies and single-quoted
# strings are stripped first, and the gh command must be in command
# position, so a commit message, PR body or grep pattern that mentions it
# passes through.
set -euo pipefail
cmd="$(jq -r '.tool_input.command // empty' 2>/dev/null || true)"
cmd="$(perl -0777 -pe 's/(<<-?[ \t]*(["\x27]?)(\w+)\2)([^\n]*)\n(?:.*?\n)?[ \t]*\3[ \t]*(?=\n|\z)/$1$4/gs; s/\x27[^\x27\n]*\x27/\x27\x27/g' <<<"${cmd}")"
if ! grep -Eq '(^|[;&|(`]|[$][(])[[:space:]]*gh[[:space:]]+pr[[:space:]]+ready([[:space:]]|$)' <<<"${cmd}"; then
  exit 0
fi
if grep -Eq '(^|[[:space:]])--undo([[:space:]=]|$)' <<<"${cmd}"; then
  exit 0
fi
if [[ "${CRYSTL_SHARD:-}" =~ ^tfp-hand(-[0-9]+)?$ ]]; then
  exit 0
fi
echo "Only the court's hand marks a PR ready for review, once the author, the hand and the cross-reviewer agree on its head commit. Leave it as a draft and tell the hand it is ready, with the head commit, the test officer's verdict and the CI result." >&2
exit 2
