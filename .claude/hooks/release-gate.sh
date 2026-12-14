#!/usr/bin/env bash
# PreToolUse guard for releases. Pushing a v*.*.* tag runs release.yml, which
# publishes the GitHub release and the Terraform Registry version, so only the
# court's release officer may create or push tags (through `make tag`) or
# change a GitHub release. Reading tags and releases is open to everyone.
#
# The release officer's shard-name pattern lives in .crystl/court.json
# (gates.release). If it is missing or unreadable, nobody may release.
#
# Only commands the shell would run count: heredoc bodies and single-quoted
# strings are stripped first, so a commit message or PR body that mentions
# these commands passes through.
set -euo pipefail
cmd="$(jq -r '.tool_input.command // empty' 2>/dev/null || true)"
[[ -z "${cmd}" ]] && exit 0

root="${CLAUDE_PROJECT_DIR:-$(git rev-parse --show-toplevel 2>/dev/null || pwd)}"
allowed="$(jq -r '.gates.release // empty' "${root}/.crystl/court.json" 2>/dev/null || true)"
if [[ -n "${allowed}" && "${CRYSTL_SHARD:-}" =~ ${allowed} ]]; then
  exit 0
fi

cmd="$(perl -0777 -pe 's/(<<-?[ \t]*(["\x27]?)(\w+)\2)([^\n]*)\n(?:.*?\n)?[ \t]*\3[ \t]*(?=\n|\z)/$1$4/gs; s/\x27[^\x27\n]*\x27/\x27\x27/g' <<<"${cmd}")"

start='(^|[;&|(`]|[$][(])[[:space:]]*'
git_c='git([[:space:]]+-C[[:space:]]+[^[:space:];&|]+)*'
write=""

# make tag VERSION=...
if grep -Eq "${start}make([[:space:]]+-[^[:space:]]+)*[[:space:]]+tag([[:space:]]|$)" <<<"${cmd}"; then
  write="make tag"
fi

# git tag with anything other than read-only flags
while IFS= read -r seg; do
  [[ -z "${seg}" ]] && continue
  args="$(sed -E "s/^.*${git_c}[[:space:]]+tag//" <<<"${seg}" | sed -E 's/^[[:space:]]+//')"
  first="${args%%[[:space:]]*}"
  case "${first}" in
    ""|-l|--list|-n*|--contains*|--no-contains*|--points-at*|--merged*|--no-merged*|--sort*|--format*|-v|--verify|--column|--no-column|-i|--ignore-case) ;;
    *) write="git tag ${first}" ;;
  esac
done < <(grep -Eo "${start}${git_c}[[:space:]]+tag([[:space:]][^;&|)]*)?" <<<"${cmd}" || true)

# git push of tags
while IFS= read -r seg; do
  [[ -z "${seg}" ]] && continue
  if grep -Eq '(--tags|--follow-tags|refs/tags/|[[:space:]]tag[[:space:]]|[[:space:]:+]v[0-9]+\.[0-9]+\.[0-9]+)' <<<"${seg}"; then
    write="tag push"
  fi
done < <(grep -Eo "${start}${git_c}[[:space:]]+push[^;&|)]*" <<<"${cmd}" || true)

# gh release changes
if grep -Eq "${start}gh[[:space:]]+release[[:space:]]+(create|edit|delete|delete-asset|upload)([[:space:]]|$)" <<<"${cmd}"; then
  write="gh release change"
fi

[[ -z "${write}" ]] && exit 0
echo "Blocked (${write}): only the court's release officer tags or publishes a release, with make tag VERSION=x.y.z after the maintainer signs off the release. Reading is open: git tag -l, git ls-remote --tags origin, gh release view, gh release list." >&2
exit 2
