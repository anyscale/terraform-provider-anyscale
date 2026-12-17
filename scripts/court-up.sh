#!/usr/bin/env bash
# Start, restart, or stop the terraform-provider-anyscale Crystl Court from any terminal.
#
#   scripts/court-up.sh            # stop any running court, close its shards, start a crown and a hand
#   scripts/court-up.sh --full     # the same, and seat every officer too
#   scripts/court-up.sh --down     # stop the court and close its shards
#   scripts/court-up.sh --dry-run  # show the plan only
#
# Every mode but --dry-run stops first when a shard outside the court holds the
# hand role: Crystl reports any anointed shard as the hand, and the
# `crystl court end --force` below closes it.
#
# The hand starts officers when it needs them, with scripts/court-hero.sh.
#
# The crown is summoned by Crystl using the "small" size from
# Settings -> agents -> defaults, so set that slot to the model you want
# to talk to (e.g. `claude --model sonnet --effort medium`).
set -euo pipefail

command -v jq >/dev/null || { echo "jq is required (brew install jq)" >&2; exit 1; }

# The goal and officer seats come from .crystl/court.json so they live in one place.
# The "default" profile seats no officers; "full" seats all of them.
REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
COURT_JSON="${REPO_ROOT}/.crystl/court.json"

# Inside a shard CRYSTL_GEM is the gem's path, but the CLI wants its name.
GEM="$(basename "${CRYSTL_GEM:-${REPO_ROOT}}")"
HAND="tfp-hand"

GOAL="$(jq -r '.profiles.default.goal // empty' "${COURT_JSON}")"
if [[ -z "${GOAL}" ]]; then
  echo "No goal found in ${COURT_JSON}" >&2
  exit 1
fi

# Court seats this script owns, including officers the hand started on demand.
# Only these are closed; your own shards and any workers the hand spawned are
# left alone (workers may hold unmerged branches).
OFFICERS=()
while IFS= read -r officer; do
  OFFICERS+=("${officer}")
done < <(jq -r '.profiles.full.officers[].hero' "${COURT_JSON}")
if [[ "${#OFFICERS[@]}" -eq 0 ]]; then
  echo "No officers found in ${COURT_JSON}" >&2
  exit 1
fi
SEATS=(crown "${HAND}" "${OFFICERS[@]}")

# Run from a plain shell, not from inside a shard: inside a shard,
# convene would crown that shard instead of summoning a crown.
unset CRYSTL_SHARD

# Print the real shard names for a seat. `crystl shards` lists each shard as
# "label (shard-name) ...", or just "label ..." when the two match. A seat can
# be open under the hero's name (<hero>), with a number if that name was taken
# (<hero>-2), or with a court- prefix (court-<hero>).
shard_names_for() {
  local want="$1"
  NO_COLOR=1 crystl shards --gem "${GEM}" 2>/dev/null | awk -v want="${want}" '
    /^  [^ ]/ {
      label = $1; name = $1
      if ($2 ~ /^\(.*\)$/) { name = $2; gsub(/[()]/, "", name) }
      if (label == want || name ~ "^(court-)?" want "(-[0-9]+)?$") print name
    }' || true
}

# Print the full `crystl shards` line for a shard name.
shard_line() {
  local want="$1"
  NO_COLOR=1 crystl shards --gem "${GEM}" 2>/dev/null | awk -v want="${want}" '
    /^  [^ ]/ {
      name = $1
      if ($2 ~ /^\(.*\)$/) { name = $2; gsub(/[()]/, "", name) }
      if (name == want) print
    }' || true
}

# True once a shard has an agent running: its line reads "name — Claude (...)"
# rather than "ready", "no agent", or a bare shell.
agent_running() {
  local line
  line="$(shard_line "$1")"
  [[ "${line}" == *" — "* && "${line}" != *"no agent"* ]]
}

# Print every open shard name in the gem.
all_shard_names() {
  NO_COLOR=1 crystl shards --gem "${GEM}" 2>/dev/null | awk '
    /^  [^ ]/ {
      name = $1
      if ($2 ~ /^\(.*\)$/) { name = $2; gsub(/[()]/, "", name) }
      print name
    }' || true
}

# Crystl refuses to close a gem's last shard ("Cannot close the last shard").
# If every open shard is a court seat, open a plain shell first so the seats
# can all be closed. It runs no agent; close it once you no longer need it.
KEEPALIVE="court-keepalive"
ensure_non_seat_shard() {
  local seat_names name
  seat_names="$(for seat in "${SEATS[@]}"; do shard_names_for "${seat}"; done)"
  while IFS= read -r name; do
    [[ -z "${name}" ]] && continue
    grep -qxF "${name}" <<< "${seat_names}" || return 0
  done < <(all_shard_names)
  [[ -z "${seat_names}" ]] && return 0
  echo "==> Every open shard is a court seat; opening ${KEEPALIVE} so they can be closed"
  crystl shard create --gem "${GEM}" --crystal-name "${KEEPALIVE}" --command ":"
}

# A shard this court never seated can hold the hand role: Crystl anoints a
# shard that starts workers, and `crystl court status` then reports it as the
# hand. `crystl court end --force` closes whichever shard holds the role, even
# when no court seated it, so a foreign hand would be closed along with the
# court -- and with two anointed shards it closes one and leaves the other as
# the hand. Stop before touching anything unless the role is held by a seat,
# which the status reports as the shard's crystal name (`tfp-hand`) or its
# shard name (`tfp-hand-2`).
HAND_PATTERN="^(court-)?${HAND}(-[0-9]+)?$"

refuse_foreign_hand() {
  local shard="$1"
  cat >&2 <<EOF
==> Warning: "${shard}" holds the hand role and is not a ${HAND} shard
    Crystl reports any anointed shard as the hand, and \`crystl court end --force\`
    closes whatever holds it, so this run would close "${shard}".
    Close it first:
        crystl shard close --gem "${GEM}" --shard "${shard}"
    If it is this gem's last shard, open another shard first (Crystl refuses to
    close the last one), then close it.
EOF
}

# Warn unless the court's hand is a hand seat or there is no hand, and exit
# non-zero when the run would change something. With dry_run=true nothing is
# changed, so the warning (or error) is printed and the caller shows the plan.
check_hand_role() {
  local dry_run="$1" json hand
  if ! json="$(crystl court status --gem "${GEM}" --json 2>&1)"; then
    echo "==> Cannot read the court's hand:" >&2
    printf '%s\n' "${json}" >&2
  # A readable status is an object that always carries "gem", "officers" and
  # "workerCount" (the last two are not optional in Crystl's response): a gem
  # with no court answers {"gem": ..., "officers": [], "workerCount": 0}. Empty
  # output, `{}`, `null`, an array or non-JSON carry none of the three, so they
  # are unreadable -- not "no hand". A status no one can read must stop the run.
  elif ! jq -e 'type == "object" and has("gem") and has("officers") and has("workerCount")' >/dev/null 2>&1 <<< "${json}"; then
    echo "==> Cannot read the court's hand; unrecognized 'crystl court status --json' output:" >&2
    printf '%s\n' "${json:-"(no output)"}" >&2
  # No court: the status omits "hand" entirely, rather than reporting a null one.
  elif ! jq -e 'has("hand")' >/dev/null 2>&1 <<< "${json}"; then
    return 0
  # A hand is reported as {"hand": {"shard": "<name>"}}. Anything else under
  # "hand" is unrecognized too, so it stops the run rather than passing.
  elif ! hand="$(jq -er '.hand.shard | select(type == "string" and length > 0)' <<< "${json}" 2>/dev/null)"; then
    echo "==> Cannot read the court's hand; unrecognized 'hand' in 'crystl court status --json':" >&2
    printf '%s\n' "${json}" >&2
  elif [[ ! "${hand}" =~ ${HAND_PATTERN} ]]; then
    refuse_foreign_hand "${hand}"
  else
    return 0
  fi
  if [[ "${dry_run}" == "true" ]]; then
    echo "==> Showing the plan anyway (--dry-run); a run that changes something would stop here" >&2
    return 0
  fi
  echo "==> Stopping without changing anything" >&2
  exit 1
}

court_down() {
  ensure_non_seat_shard

  echo "==> Ending any running court"
  crystl court end --gem "${GEM}" --force || true

  echo "==> Closing court seats"
  for seat in "${SEATS[@]}"; do
    names="$(shard_names_for "${seat}")"
    if [[ -z "${names}" ]]; then
      echo "    ${seat}: not open"
      continue
    fi
    while IFS= read -r name; do
      if out="$(crystl shard close --gem "${GEM}" --shard "${name}" 2>&1)"; then
        echo "    closed ${name}"
      else
        echo "    ${name}: close failed: ${out}"
      fi
    done <<< "${names}"
  done

  echo "==> Shards still open in ${GEM}"
  crystl shards --gem "${GEM}" || true
}

PROFILE="default"
case "${1:-}" in
  --dry-run)
    check_hand_role true
    crystl court --gem "${GEM}" --dry-run
    exit 0
    ;;
  --down)
    check_hand_role false
    court_down
    exit 0
    ;;
  --full)
    PROFILE="full"
    ;;
  "")
    ;;
  *)
    echo "usage: $(basename "$0") [--full | --down | --dry-run]" >&2
    exit 1
    ;;
esac

check_hand_role false
court_down

echo "==> Summoning ${HAND}"
crystl hero summon "${HAND}" --gem "${GEM}"

HAND_SHARD=""
for attempt in $(seq 1 20); do
  HAND_SHARD="$(shard_names_for "${HAND}" | tail -1)"
  [[ -n "${HAND_SHARD}" ]] && break
  sleep 1
done
if [[ -z "${HAND_SHARD}" ]]; then
  echo "Summoned ${HAND} but can't find its shard; check 'crystl shards --gem ${GEM}'" >&2
  exit 1
fi

# Anointing delivers the orchestrator briefing as typed input. If the agent
# isn't running yet, the shell receives it instead, so wait for the agent.
echo "==> Waiting for ${HAND_SHARD}'s agent to start"
for attempt in $(seq 1 40); do
  agent_running "${HAND_SHARD}" && break
  if [[ "${attempt}" -eq 40 ]]; then
    echo "${HAND_SHARD} has no running agent after 2 minutes. Its screen:" >&2
    crystl screen --gem "${GEM}" --shard "${HAND_SHARD}" >&2 || true
    exit 1
  fi
  sleep 3
done

echo "==> Anointing ${HAND_SHARD}"
for attempt in $(seq 1 20); do
  if crystl anoint --gem "${GEM}" --shard "${HAND_SHARD}"; then
    break
  fi
  if [[ "${attempt}" -eq 20 ]]; then
    echo "Could not anoint ${HAND_SHARD} after 20 tries; check 'crystl shards --gem ${GEM}'" >&2
    exit 1
  fi
  sleep 3
done

echo "==> Convening the court"
crystl court convene "${GOAL}" --gem "${GEM}" --profile "${PROFILE}"

echo "==> Court status"
crystl court status --gem "${GEM}"
