#!/usr/bin/env bash
# Start, restart, or stop the terraform-provider-anyscale Crystl Court from any terminal.
#
#   scripts/court-up.sh            # stop any running court, close its shards, start a fresh one
#   scripts/court-up.sh --down     # stop the court and close its shards
#   scripts/court-up.sh --dry-run  # show the plan only
#
# The crown is summoned by Crystl using the "small" size from
# Settings -> agents -> defaults, so set that slot to the model you want
# to talk to (e.g. `claude --model sonnet --effort medium`).
set -euo pipefail

command -v jq >/dev/null || { echo "jq is required (brew install jq)" >&2; exit 1; }

# The goal and officer seats come from .crystl/court.json so they live in one place.
REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
COURT_JSON="${REPO_ROOT}/.crystl/court.json"

GEM="${CRYSTL_GEM:-$(basename "${REPO_ROOT}")}"
HAND="tfp-hand"

GOAL="$(jq -r '.profiles.default.goal // empty' "${COURT_JSON}")"
if [[ -z "${GOAL}" ]]; then
  echo "No goal found in ${COURT_JSON}" >&2
  exit 1
fi

# Court seats this script owns. Only these are closed; your own shards and any
# workers the hand spawned are left alone (workers may hold unmerged branches).
OFFICERS=()
while IFS= read -r officer; do
  OFFICERS+=("${officer}")
done < <(jq -r '.profiles.default.officers[].hero' "${COURT_JSON}")
if [[ "${#OFFICERS[@]}" -eq 0 ]]; then
  echo "No officers found in ${COURT_JSON}" >&2
  exit 1
fi
SEATS=(crown "${HAND}" "${OFFICERS[@]}")

# Run from a plain shell, not from inside a shard: inside a shard,
# convene would crown that shard instead of summoning a crown.
unset CRYSTL_SHARD

court_down() {
  echo "==> Ending any running court"
  crystl court end --force || true

  # Officer shards may be named after the hero (<hero>) or with a
  # court- prefix (court-<hero>), so try both.
  echo "==> Closing court seats"
  for seat in "${SEATS[@]}"; do
    for name in "${seat}" "court-${seat}"; do
      if crystl shard close --gem "${GEM}" --shard "${name}" >/dev/null 2>&1; then
        echo "    closed ${name}"
        continue 2
      fi
    done
    echo "    ${seat}: not open (or close failed)"
  done

  echo "==> Shards still open in ${GEM}"
  crystl shards --gem "${GEM}" || true
}

case "${1:-}" in
  --dry-run)
    crystl court --dry-run
    exit 0
    ;;
  --down)
    court_down
    exit 0
    ;;
  "")
    ;;
  *)
    echo "usage: $(basename "$0") [--down | --dry-run]" >&2
    exit 1
    ;;
esac

court_down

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
