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
# Paths under .crystl/, .claude/, .agents/, the two agent instruction files and
# scripts/court-up.sh (which launches the court) are skipped: they name the
# agents on purpose.
set -euo pipefail

p="tfp"
roles="architect|forge|assayer|scribe|shipwright|hand|crossreview"
# Names such as tfp-<role>, and crystl/<shard> branch names (but not the
# .crystl/ directory).
pattern="${p}-(${roles})([^A-Za-z0-9]|$)|(^|[^.A-Za-z])crystl/[A-Za-z0-9]"

skip() {
  case "$1" in
    .crystl/* | .claude/* | .agents/* | AGENTS.md | CLAUDE.md | scripts/court-up.sh | .github/scripts/check-agent-names.sh) return 0 ;;
  esac
  return 1
}

status=0
# scan LABEL FILE: grep exit 0 is a hit, 1 is no match, anything else (missing
# or unreadable file, bad pattern) is an error and fails the check.
scan() {
  local rc=0 hits
  hits=$(grep -nE "$pattern" "$2") || rc=$?
  if ((rc == 0)); then
    printf '%s\n' "$hits" | sed "s|^|$1:|"
    status=1
  elif ((rc != 1)); then
    echo "agent-names: cannot scan $2 (grep exit $rc)" >&2
    status=2
  fi
}

case "${1:-}" in
  --msg)
    # Every line is scanned, comment lines included: `git commit -m` keeps
    # lines starting with # (cleanup defaults to whitespace there).
    [[ $# -eq 2 ]] || { echo "usage: --msg FILE" >&2; exit 2; }
    scan "commit message" "$2"
    ;;
  --stdin)
    scan "commit messages" /dev/stdin
    ;;
  *)
    for f in "$@"; do
      skip "$f" && continue
      scan "$f" "$f"
    done
    ;;
esac

if ((status == 1)); then
  echo "agent-names: remove agent/shard names (keep the reasoning, drop the attribution)." >&2
fi
exit "$status"
