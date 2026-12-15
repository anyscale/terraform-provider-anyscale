#!/usr/bin/env bash
# Fail when court agent or shard names appear in repo content or in a commit
# message. This repo squash-merges with every commit message concatenated into
# the body on main, so a name in any commit message lands permanently.
#
# The pattern is assembled from parts so this file does not match itself.
#
# Usage:
#   check-agent-names.sh --msg FILE     scan a commit message file (commit-msg hook)
#   check-agent-names.sh --stdin        scan commit messages piped on stdin (CI)
#   check-agent-names.sh FILE...        scan files (pre-commit, CI)
#
# Paths under .crystl/, .claude/, .agents/ and the two agent instruction files
# are skipped: they legitimately describe the rule.
set -euo pipefail

p="tfp"
roles="architect|forge|assayer|scribe|shipwright"
# Names such as tfp-<role>, and crystl/<shard> branch names (but not the
# .crystl/ directory).
pattern="${p}-(${roles})|(^|[^.A-Za-z])crystl/[A-Za-z0-9]"

skip() {
  case "$1" in
    .crystl/* | .claude/* | .agents/* | AGENTS.md | CLAUDE.md | .github/scripts/check-agent-names.sh) return 0 ;;
  esac
  return 1
}

status=0
scan_stream() { # label, reads stdin
  local hits
  if hits=$(grep -nE "$pattern" || true) && [[ -n "$hits" ]]; then
    printf '%s\n' "$hits" | sed "s|^|$1:|"
    status=1
  fi
}

case "${1:-}" in
  --msg)
    # Comment lines are stripped by git, so ignore them here too.
    scan_stream "commit message" < <(grep -vE '^#' "$2" || true)
    ;;
  --stdin)
    scan_stream "commit messages"
    ;;
  *)
    for f in "$@"; do
      [[ -f "$f" ]] || continue
      skip "$f" && continue
      scan_stream "$f" < "$f"
    done
    ;;
esac

if ((status)); then
  echo "agent-names: remove agent/shard names (keep the reasoning, drop the attribution)." >&2
fi
exit "$status"
