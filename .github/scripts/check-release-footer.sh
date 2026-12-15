#!/usr/bin/env bash
# Refuse to build a release whose notes footer still carries the fingerprint
# placeholder. The footer is appended to every published release body (see
# release.yml), so a placeholder left in it would be published verbatim.
#
# A missing footer is not this check's business: the step that appends it
# fails on a missing or empty file. This one is only about what the footer
# says, so it passes when there is nothing to read.
#
# Usage: check-release-footer.sh [footer-path]
set -euo pipefail

footer="${1:-.github/release-notes-verify-footer.md}"

if [ ! -f "$footer" ]; then
  echo "check-release-footer: ${footer} not present, nothing to check"
  exit 0
fi

if grep -n 'TODO(maintainer)' "$footer"; then
  echo "check-release-footer: ${footer} still carries the TODO(maintainer) fingerprint placeholder." >&2
  echo "check-release-footer: replace it with the release key's full 40-hex fingerprint (RELEASING.md, 'Verifying a release') before tagging." >&2
  exit 1
fi

echo "check-release-footer: ${footer} carries no placeholder"
