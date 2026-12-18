#!/usr/bin/env bash
# Proves scripts/verify-release.sh rejects tampered releases.
#
# Usage: verify-release-cases.sh VERSION [WORKDIR]
#
# Starts from the real assets of a published release and the real public keys
# the Terraform Registry serves, then breaks one thing per case. Every case must
# print FAIL, exit 1, and say why; a case that fails for the wrong reason is a
# failure of this script, because then nothing is actually being verified.
#
# Backs the verify-release-script job in .github/workflows/ci.yml. Needs curl,
# jq and gpg, and no keyring: verify-release.sh only uses a temporary GPG home.
set -euo pipefail

VERSION=${1:?usage: verify-release-cases.sh VERSION [WORKDIR]}
WORK=${2:-$(mktemp -d)}
ROOT=$(cd "$(dirname "$0")/../.." && pwd)
SCRIPT="$ROOT/scripts/verify-release.sh"

BASE_URL="https://github.com/anyscale/terraform-provider-anyscale/releases/download/v${VERSION}"
REGISTRY_URL="https://registry.terraform.io/v1/providers"
SUMS="terraform-provider-anyscale_${VERSION}_SHA256SUMS"
SIG="${SUMS}.sig"

fetch() {
  curl -fsSL --retry 3 --retry-delay 2 -o "$2" "$1"
}

registry_armor() {
  curl -fsSL --retry 3 --retry-delay 2 "$1" | jq -er '.signing_keys.gpg_public_keys[].ascii_armor'
}

# ---- the real material -----------------------------------------------------
BASE="$WORK/base"
mkdir -p "$BASE"
fetch "$BASE_URL/$SUMS" "$BASE/$SUMS"
fetch "$BASE_URL/$SIG" "$BASE/$SIG"
while read -r hash name _; do
  [ -n "${name:-}" ] || continue
  fetch "$BASE_URL/$name" "$BASE/$name"
done < "$BASE/$SUMS"

# The right key, and a real key from another provider to play the wrong key.
registry_armor "$REGISTRY_URL/anyscale/anyscale/$VERSION/download/linux/amd64" > "$WORK/anyscale.asc"
registry_armor "$REGISTRY_URL/hashicorp/aws/5.0.0/download/linux/amd64" > "$WORK/aws.asc"

# ---- case machinery --------------------------------------------------------
failures=0
cases=0

# empty_case NAME: a fresh empty case directory, printed on stdout.
empty_case() {
  local dir="$WORK/case-$1"
  rm -rf "$dir"
  mkdir -p "$dir"
  printf '%s\n' "$dir"
}

# new_case NAME: a fresh copy of the good assets, printed on stdout.
new_case() {
  local dir
  dir=$(empty_case "$1")
  cp "$BASE"/* "$dir/"
  printf '%s\n' "$dir"
}

# expect_fail NAME KEY DIR REASON [SCRIPT [EXTRA...]]
#
# Asserts the script prints a FAIL line matching REASON and exits 1. REASON is
# an ERE matched right after "FAIL vVERSION: ", so each case also proves it was
# rejected for the intended reason rather than by an unrelated error.
expect_fail() {
  local name=$1 key=$2 dir=$3 reason=$4 script=${5:-$SCRIPT}
  if [ $# -ge 5 ]; then shift 5; else shift $#; fi
  local out rc=0
  cases=$((cases + 1))
  out=$(bash "$script" --dir "$dir" --key "$key" "$@" "$VERSION" 2>&1) || rc=$?

  if [ "$rc" -ne 1 ] || ! grep -qE "^FAIL v${VERSION}: ${reason}" <<< "$out"; then
    printf 'CASE %-20s NOT REJECTED (rc=%s)\n%s\n' "$name" "$rc" "$out"
    failures=$((failures + 1))
    return
  fi
  printf 'CASE %-20s FAIL: %s\n' "$name" "$(head -n 1 <<< "$out")"
}

# expect_usage NAME ARG...
#
# Asserts a VERSION the script must refuse exits 2 with the usage message --
# not 0, and not 1, which is what a run that had already started checking the
# release would exit with.
expect_usage() {
  local name=$1
  shift
  local out rc=0
  cases=$((cases + 1))
  out=$(bash "$SCRIPT" "$@" 2>&1) || rc=$?

  if [ "$rc" -ne 2 ] || ! grep -q 'VERSION must be ' <<< "$out"; then
    printf 'CASE %-20s NOT REJECTED (rc=%s)\n%s\n' "$name" "$rc" "$out"
    failures=$((failures + 1))
    return
  fi
  printf 'CASE %-20s USAGE: %s\n' "$name" "$(head -n 1 <<< "$out")"
}

# ---- the cases ------------------------------------------------------------

# 1. A tampered checksum file: the signature no longer covers it.
dir=$(new_case tampered-sums)
line=$(head -n 1 "$dir/$SUMS")
hash=${line%% *}
name=${line##* }
if [ "${hash:0:1}" = 0 ]; then digit=1; else digit=0; fi
{ printf '%s  %s\n' "$digit${hash:1}" "$name"; tail -n +2 "$dir/$SUMS"; } > "$dir/$SUMS.tmp"
mv "$dir/$SUMS.tmp" "$dir/$SUMS"
expect_fail tampered-sums "$WORK/anyscale.asc" "$dir" 'no valid signature \(BADSIG\)'

# 2. Another provider's key: refused at the pin, before any signature check.
dir=$(new_case wrong-key)
expect_fail wrong-key "$WORK/aws.asc" "$dir" 'signing key is .* not the pinned '

# 3. The right key with a second primary key added: refused for being two keys.
cat "$WORK/anyscale.asc" "$WORK/aws.asc" > "$WORK/two-keys.asc"
dir=$(new_case extra-key)
expect_fail extra-key "$WORK/two-keys.asc" "$dir" 'expected exactly one primary key, found 2'

# 4. A copy of the script whose pin has one hex digit changed: the key the
# registry really serves stops matching.
pin=$(sed -n 's/^readonly PIN=\([0-9A-Fa-f]*\)$/\1/p' "$SCRIPT")
[ -n "$pin" ] || { printf 'could not read the PIN constant from %s\n' "$SCRIPT" >&2; exit 1; }
if [ "${pin: -1}" = 0 ]; then digit=1; else digit=0; fi
sed "s/^readonly PIN=.*\$/readonly PIN=${pin%?}$digit/" "$SCRIPT" > "$WORK/pin-changed.sh"
dir=$(new_case pin-changed)
expect_fail pin-changed "$WORK/anyscale.asc" "$dir" 'signing key is .* not the pinned ' "$WORK/pin-changed.sh"

# 5. A tampered archive: the signature still holds, its checksum does not.
dir=$(new_case tampered-zip)
archive=terraform-provider-anyscale_${VERSION}_darwin_arm64.zip
offset=$(( $(wc -c < "$dir/$archive") / 2 ))
byte_source=/dev/zero
if [ "$(od -An -tu1 -j"$offset" -N1 "$dir/$archive" | tr -d ' ')" -eq 0 ]; then
  printf '\001' > "$WORK/one-byte"
  byte_source=$WORK/one-byte
fi
dd if="$byte_source" of="$dir/$archive" bs=1 seek="$offset" count=1 conv=notrunc 2> /dev/null
expect_fail tampered-zip "$WORK/anyscale.asc" "$dir" 'checksum verification failed: terraform-provider-anyscale_.*darwin_arm64\.zip: FAILED'

# 6. A missing signature, and 7. a missing archive.
dir=$(new_case missing-sig)
rm "$dir/$SIG"
expect_fail missing-sig "$WORK/anyscale.asc" "$dir" "missing $SIG"

dir=$(new_case missing-zip)
rm "$dir/terraform-provider-anyscale_${VERSION}_linux_amd64.zip"
expect_fail missing-zip "$WORK/anyscale.asc" "$dir" "missing terraform-provider-anyscale_${VERSION}_linux_amd64.zip"

# 8. Another version's signed SUMS replayed under this version's names: the
# signature is genuine and every file matches it, but they are another release's
# assets. Without the version check this is a false PASS for a release that
# never existed.
REPLAY=0.47.1
if [ "$REPLAY" = "$VERSION" ]; then
  printf 'replayed-sums needs a VERSION other than %s\n' "$REPLAY" >&2
  exit 1
fi
REPLAY_URL="https://github.com/anyscale/terraform-provider-anyscale/releases/download/v${REPLAY}"
REPLAY_SUMS="terraform-provider-anyscale_${REPLAY}_SHA256SUMS"
mkdir -p "$WORK/replay"
fetch "$REPLAY_URL/$REPLAY_SUMS" "$WORK/replay/$REPLAY_SUMS"
fetch "$REPLAY_URL/$REPLAY_SUMS.sig" "$WORK/replay/$REPLAY_SUMS.sig"
dir=$(empty_case replayed-sums)
cp "$WORK/replay/$REPLAY_SUMS" "$dir/$SUMS"
cp "$WORK/replay/$REPLAY_SUMS.sig" "$dir/$SIG"
while read -r hash name _; do
  [ -n "${name:-}" ] || continue
  fetch "$REPLAY_URL/$name" "$dir/$name"
done < "$dir/$SUMS"
expect_fail replayed-sums "$WORK/anyscale.asc" "$dir" \
  "$SUMS lists terraform-provider-anyscale_${REPLAY}_[^ ]*, which is not an asset of v${VERSION}"

# 9-11. A hostile name in a tampered SUMS never reaches the file system: the
# signature over SUMS is checked before the list is read, and the name rules
# behind it are a second barrier. WORK/outside and WORK/sub are where those
# names would land if they were treated as paths.
hostile_hash=0000000000000000000000000000000000000000000000000000000000000000
for pair in "path-escape:../outside" "leading-dash:-rf" "slash:sub/dir/file"; do
  name=${pair%%:*}
  entry=${pair#*:}
  dir=$(new_case "$name")
  printf '%s  %s\n' "$hostile_hash" "$entry" >> "$dir/$SUMS"
  before=$(find "$WORK" -mindepth 1 -maxdepth 1 | sort)
  expect_fail "$name" "$WORK/anyscale.asc" "$dir" 'no valid signature \(BADSIG\)'
  after=$(find "$WORK" -mindepth 1 -maxdepth 1 | sort)
  if [ "$after" != "$before" ]; then
    printf 'CASE %-20s WROTE OUTSIDE ITS CASE DIRECTORY\n%s\n' "$name" "$after"
    failures=$((failures + 1))
  fi
done

# 12. A VALIDSIG line with no primary-key fingerprint. gpg always writes that
# field -- identical to the signing key unless a subkey signed -- so its absence
# is a status the script must not read as "same as the signer". Fed through the
# test-only --status-file seam because a real signature cannot produce the line.
dir=$(new_case validsig-primary)
printf '[GNUPG:] VALIDSIG %s 2025-01-01 1735689600 0 4 0 1 10 00\n' "$pin" \
  > "$WORK/status-no-primary"
expect_fail validsig-primary "$WORK/anyscale.asc" "$dir" \
  "the signature's VALIDSIG names no primary key" \
  "$SCRIPT" --status-file "$WORK/status-no-primary"

# The same line with the primary field present must still pass, so the case
# above is failing on the missing field and not on the seam itself.
printf '[GNUPG:] VALIDSIG %s 2025-01-01 1735689600 0 4 0 1 10 00 %s\n' "$pin" "$pin" \
  > "$WORK/status-with-primary"
rc=0
out=$(bash "$SCRIPT" --dir "$dir" --key "$WORK/anyscale.asc" \
  --status-file "$WORK/status-with-primary" "$VERSION" 2>&1) || rc=$?
if [ "$rc" -ne 0 ] || ! grep -qE "^PASS v${VERSION}: VALIDSIG ${pin}, 7/7 files match$" <<< "$out"; then
  printf 'CASE %-20s CONTROL FAILED (rc=%s)\n%s\n' validsig-control "$rc" "$out"
  failures=$((failures + 1))
else
  printf 'CASE %-20s PASS: %s\n' validsig-control "$(head -n 1 <<< "$out")"
fi

# 13. A leading zero in VERSION is not this provider's version scheme, and the
# hook that pins this script reuses the same rule. It must be refused before
# anything is read: the --dir given here does not exist, so a run that got past
# validation would report "not a directory" and exit 1.
expect_usage leading-zero-version --dir "$WORK/no-such-dir" --key "$WORK/anyscale.asc" 01.2.3

if [ "$failures" -ne 0 ]; then
  printf '::error::%s case(s) were not rejected for their stated reason\n' "$failures"
  exit 1
fi
printf 'verify-release FAIL cases: %s/%s rejected\n' "$cases" "$cases"
