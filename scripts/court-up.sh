#!/usr/bin/env bash
# Start, restart, or stop the terraform-provider-anyscale Crystl Court from any terminal.
#
#   scripts/court-up.sh            # stop any running court, close its shards, start a crown and a hand
#   scripts/court-up.sh --full     # the same, and seat every officer too
#   scripts/court-up.sh --down     # stop the court and close its shards
#   scripts/court-up.sh --dry-run  # show the plan only
#
# Every mode but --dry-run stops first when a shard outside the court holds the
# hand role, or when the court's status cannot be read: Crystl reports any
# anointed shard as the hand, and the `crystl court end --force` below closes it.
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

# Act as a plain shell even when run from inside a shard: convene crowns the
# calling shard in place instead of summoning a crown. Crystl recognizes the
# caller by CRYSTL_SESSION_ID even when CRYSTL_SHARD is unset, so clear every
# variable that identifies it.
unset CRYSTL_SHARD CRYSTL_SESSION_ID CRYSTL_TTY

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

# The status is read from a file rather than from `$(...)`, because command
# substitution drops NUL bytes and trailing newlines: a payload carrying either
# would reach the checks looking like one that carried neither. stderr goes to
# its own file: Crystl prints advisory hints there, and merging them into the
# payload would make a readable status unreadable.
STATUS_FILE="$(mktemp "${TMPDIR:-/tmp}/court-status.XXXXXX")"
STATUS_ERR_FILE="$(mktemp "${TMPDIR:-/tmp}/court-status-err.XXXXXX")"
trap 'rm -f "${STATUS_FILE}" "${STATUS_ERR_FILE}"' EXIT

# Print the status, and anything Crystl wrote to stderr, as it came. `cat -v`
# keeps a NUL byte from disappearing into the terminal.
show_status() {
  if [[ ! -s "${STATUS_FILE}" ]]; then
    echo "(no output)" >&2
  elif jq -R -s -e 'test("\u0000")' "${STATUS_FILE}" >/dev/null 2>&1; then
    cat -v "${STATUS_FILE}" >&2
  else
    cat "${STATUS_FILE}" >&2
  fi
  if [[ -s "${STATUS_ERR_FILE}" ]]; then
    cat "${STATUS_ERR_FILE}" >&2
  fi
}

# Print each key that appears more than once in the status. jq silently keeps
# the last one, so only the raw paths show that the others were there.
#
# A leaf event [path, value] is one occurrence of path. A closing event [path]
# is one occurrence of path[:-1], because it ends the value under that key:
# without those, a duplicate whose two values are shaped differently -- say
# {"hand": null, "hand": {"shard": ...}} -- shows only one leaf path for
# "hand" and goes unnoticed.
duplicate_keys() {
  jq --stream -r 'if length == 2 then .[0] else .[0][:-1] end | @json' "${1}" 2>/dev/null | sort | uniq -d
}

# True when the status is not something this script can read.
#
# A readable status is one JSON object carrying "gem" (this gem), "officers"
# (an array) and "workerCount" (a whole number, never negative); a gem with no
# court answers {"gem": ..., "officers": [], "workerCount": 0}. Nothing is left
# to jq's own leniency: jq judges the last of several values and keeps the last
# of a repeated key, so both are rejected here instead. The hand's shard name
# must be plain ASCII so that no byte of it can be lost before the bash match.
status_unreadable() {
  local file="${1}"
  if jq -R -s -e 'test("\u0000")' "${file}" >/dev/null 2>&1; then
    return 0
  fi
  if ! jq -e -s 'length == 1' "${file}" >/dev/null 2>&1; then
    return 0
  fi
  if [[ -n "$(duplicate_keys "${file}")" ]]; then
    return 0
  fi
  if ! jq -e --arg gem "${GEM}" '
      if type != "object" then false
      elif (has("gem") and has("officers") and has("workerCount")) | not then false
      elif (.gem | type) != "string" then false
      elif .gem != $gem then false
      elif (.officers | type) != "array" then false
      elif (.workerCount | type) != "number" then false
      elif .workerCount < 0 or .workerCount != (.workerCount | floor) then false
      elif has("hand") | not then true
      elif (.hand | type) != "object" then false
      elif (.hand.shard | type) != "string" then false
      elif .hand.shard | test("\\A[A-Za-z0-9-]+\\z") then true
      else false
      end' "${file}" >/dev/null 2>&1; then
    return 0
  fi
  return 1
}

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

# Warn that the run stops here, and stop -- except with dry_run=true, where
# nothing is changed and the caller goes on to show the plan.
stop_unless_dry_run() {
  if [[ "${1}" == "true" ]]; then
    echo "==> Showing the plan anyway (--dry-run); a run that changes something would stop here" >&2
    return 0
  fi
  echo "==> Stopping without changing anything" >&2
  exit 1
}

# Warn unless the court's hand is a hand seat or there is no hand.
check_hand_role() {
  local dry_run="${1}" hand
  if ! crystl court status --gem "${GEM}" --json \
    >"${STATUS_FILE}" 2>"${STATUS_ERR_FILE}"; then
    echo "==> Cannot read the court's hand:" >&2
    show_status
    stop_unless_dry_run "${dry_run}"
    return 0
  fi
  if status_unreadable "${STATUS_FILE}"; then
    echo "==> Cannot read the court's hand; unrecognized 'crystl court status --json' output:" >&2
    show_status
    stop_unless_dry_run "${dry_run}"
    return 0
  fi
  # No court: the status omits "hand" entirely, rather than reporting a null one.
  if jq -e 'has("hand") | not' "${STATUS_FILE}" >/dev/null; then
    return 0
  fi
  # status_unreadable has already required a plain ASCII shard name, so the
  # match below sees every byte Crystl printed.
  hand="$(jq -r '.hand.shard' "${STATUS_FILE}")"
  if [[ "${hand}" =~ ${HAND_PATTERN} ]]; then
    return 0
  fi
  refuse_foreign_hand "${hand}"
  stop_unless_dry_run "${dry_run}"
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
