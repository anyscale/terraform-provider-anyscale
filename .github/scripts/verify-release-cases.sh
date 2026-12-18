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

# new_case NAME: a fresh copy of the good assets, printed on stdout.
new_case() {
  local dir="$WORK/case-$1"
  rm -rf "$dir"
  mkdir -p "$dir"
  cp "$BASE"/* "$dir/"
  printf '%s\n' "$dir"
}

# expect_fail NAME KEY DIR REASON [SCRIPT]
#
# Asserts the script prints a FAIL line matching REASON and exits 1. REASON is
# an ERE matched right after "FAIL vVERSION: ", so each case also proves it was
# rejected for the intended reason rather than by an unrelated error.
expect_fail() {
  local name=$1 key=$2 dir=$3 reason=$4 script=${5:-$SCRIPT}
  local out rc=0
  out=$(bash "$script" --dir "$dir" --key "$key" "$VERSION" 2>&1) || rc=$?

  if [ "$rc" -ne 1 ] || ! grep -qE "^FAIL v${VERSION}: ${reason}" <<< "$out"; then
    printf 'CASE %-14s NOT REJECTED (rc=%s)\n%s\n' "$name" "$rc" "$out"
    failures=$((failures + 1))
    return
  fi
  printf 'CASE %-14s FAIL: %s\n' "$name" "$(head -n 1 <<< "$out")"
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

if [ "$failures" -ne 0 ]; then
  printf '::error::%s tamper case(s) were not rejected for their stated reason\n' "$failures"
  exit 1
fi
printf 'verify-release FAIL cases: 7/7 rejected\n'
