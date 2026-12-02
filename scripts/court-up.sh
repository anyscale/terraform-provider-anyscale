#!/usr/bin/env bash
# Start (or restart) the terraform-provider-anyscale Crystl Court from any terminal.
#
#   scripts/court-up.sh            # end any running court, then start a fresh one
#   scripts/court-up.sh --dry-run  # show the plan only
#
# The crown is summoned by Crystl using the "small" size from
# Settings -> agents -> defaults, so set that slot to the model you want
# to talk to (e.g. `claude --model sonnet --effort medium`).
set -euo pipefail

GEM="${CRYSTL_GEM:-terraform-provider-anyscale}"
HAND="tfp-hand"
GOAL="Keep the Anyscale Terraform provider compatible with the /api/v2 API, fix what breaks, and ship new features as draft PRs for the maintainer"

if [[ "${1:-}" == "--dry-run" ]]; then
  crystl court --dry-run
  exit 0
fi

# Run from a plain shell, not from inside a shard: inside a shard,
# convene would crown that shard instead of summoning a crown.
unset CRYSTL_SHARD

echo "==> Ending any running court"
crystl court end --force || true

echo "==> Summoning ${HAND}"
crystl hero summon "${HAND}" --gem "${GEM}"

echo "==> Anointing ${HAND} (retrying while its agent starts)"
for attempt in $(seq 1 20); do
  if crystl anoint --gem "${GEM}" --shard "${HAND}"; then
    break
  fi
  if [[ "${attempt}" -eq 20 ]]; then
    echo "Could not anoint ${HAND} after 20 tries; check 'crystl shards --gem ${GEM}'" >&2
    exit 1
  fi
  sleep 3
done

echo "==> Convening the court"
crystl court convene "${GOAL}"

echo "==> Court status"
crystl court status
