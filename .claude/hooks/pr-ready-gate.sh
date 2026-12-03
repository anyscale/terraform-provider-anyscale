#!/usr/bin/env bash
# PreToolUse guard for `gh pr ready`. Only the court's hand may mark a PR
# ready for review, and only after the test officer passes it and the
# cross-reviewer has no findings (see AGENTS.md, "Hard gates"). Converting
# back to a draft (--undo) is always allowed. Only a gh command in command
# position counts, so text that merely mentions it (a commit message, a
# grep pattern) passes through.
set -euo pipefail
cmd="$(jq -r '.tool_input.command // empty' 2>/dev/null || true)"
if ! grep -Eq '(^|[;&|(`]|[$][(])[[:space:]]*gh[[:space:]]+pr[[:space:]]+ready([[:space:]]|$)' <<<"${cmd}"; then
  exit 0
fi
if grep -Eq '(^|[[:space:]])--undo([[:space:]=]|$)' <<<"${cmd}"; then
  exit 0
fi
if [[ "${CRYSTL_SHARD:-}" =~ ^tfp-hand(-[0-9]+)?$ ]]; then
  exit 0
fi
echo "Only the court's hand marks a PR ready for review, after the test officer passes it and the cross-reviewer has no findings. Leave it as a draft and tell the hand." >&2
exit 2
