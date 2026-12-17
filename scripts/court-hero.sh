#!/usr/bin/env bash
# Start one court specialist for one workstream. The hand runs this; it closes
# the shard with `crystl shard close` when the workstream is done.
#
#   scripts/court-hero.sh <hero> <brief-file> [--isolated]
#
# <hero> is a file name in .crystl/heroes/ without .json. Heroes that edit code
# or docs always get their own git worktree; pass --isolated to give one to any
# other hero. Prints the new shard's name on stdout, and nothing else there.
#
# The shard is named after its hero (<hero>, then <hero>-2, ...) because
# .claude/hooks/release-gate.sh decides who may tag a release by shard name.
# Left to itself, Crystl would pick a crystal name such as jade.
set -euo pipefail

usage() {
  echo "usage: $(basename "$0") <hero> <brief-file> [--isolated]" >&2
  exit 2
}

[[ $# -ge 2 && $# -le 3 ]] || usage
HERO="$1"
BRIEF="$2"
ISOLATED=0
if [[ $# -eq 3 ]]; then
  [[ "$3" == "--isolated" ]] || usage
  ISOLATED=1
fi

command -v jq >/dev/null || { echo "jq is required (brew install jq)" >&2; exit 1; }

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
# The gem is the main checkout, even when this runs from a worktree.
MAIN_ROOT="$(cd "$(git -C "${REPO_ROOT}" rev-parse --path-format=absolute --git-common-dir)/.." && pwd)"
# Inside a shard CRYSTL_GEM is the gem's path, but the CLI wants its name.
GEM="$(basename "${CRYSTL_GEM:-${MAIN_ROOT}}")"

case "${HERO}" in
  crown | tfp-hand)
    echo "${HERO} is a standing seat; scripts/court-up.sh starts it" >&2
    exit 1
    ;;
  tfp-forge | tfp-scribe) ISOLATED=1 ;;
esac

if [[ ! "${HERO}" =~ ^[a-z0-9-]+$ || ! -f "${REPO_ROOT}/.crystl/heroes/${HERO}.json" ]]; then
  echo "No hero '${HERO}' in .crystl/heroes/. Available:" >&2
  for f in "${REPO_ROOT}"/.crystl/heroes/*.json; do
    echo "  $(basename "${f}" .json)" >&2
  done
  exit 1
fi
if [[ ! -s "${BRIEF}" ]]; then
  echo "Brief file '${BRIEF}' is missing or empty" >&2
  exit 1
fi

# First free name. A closed shard can leave its branch or worktree behind when
# it holds unmerged work, so those count as taken too.
OPEN="$(crystl shards --gem "${GEM}" --json | jq -r '.[].name')"
taken() {
  grep -qxF "$1" <<<"${OPEN}" ||
    git -C "${MAIN_ROOT}" show-ref --quiet --verify "refs/heads/crystl/$1" ||
    [[ -e "${MAIN_ROOT}/.crystl/worktrees/$1" ]]
}
NAME="${HERO}"
n=2
while taken "${NAME}"; do
  NAME="${HERO}-${n}"
  n=$((n + 1))
done
already="$(grep -E "^${HERO}(-[0-9]+)?$" <<<"${OPEN}" | paste -sd' ' - || true)"
if [[ -n "${already}" ]]; then
  echo "note: already open: ${already}. For a follow-up on the same workstream, use crystl send instead." >&2
fi

args=(--gem "${GEM}" --hero "${HERO}" --crystal-name "${NAME}" --prompt-file "${BRIEF}" --json)
[[ "${ISOLATED}" -eq 1 ]] && args+=(--isolated)

created="$(crystl shard create "${args[@]}")"
actual="$(jq -r '.name // .shard.name // empty' <<<"${created}" 2>/dev/null || true)"
if [[ -z "${actual}" ]]; then
  echo "Started ${HERO}, but could not read its shard name. Check 'crystl shards --gem ${GEM}'. Crystl said:" >&2
  echo "${created}" >&2
  exit 1
fi
if [[ "${actual}" != "${NAME}" ]]; then
  echo "warning: asked for shard ${NAME}, got ${actual}; name-based hooks may refuse it" >&2
fi
echo "${actual}"
