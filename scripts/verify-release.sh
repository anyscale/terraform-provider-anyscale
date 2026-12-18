#!/usr/bin/env bash
# Verify one published release: the GPG signature over its SHA256SUMS, every
# checksum that file lists, and that the signing key is this provider's release
# key.
#
# Usage:
#   scripts/verify-release.sh VERSION
#   scripts/verify-release.sh --dir DIR --key FILE VERSION          (CI only)
#   scripts/verify-release.sh --dir DIR --key FILE --status-file FILE VERSION
#
# --dir DIR --key FILE replace the two network sources with local copies: DIR
# holds the release's assets and FILE is an ASCII-armored public key. CI uses
# that form to run its tamper cases; a person checking a release does not.
# --status-file additionally takes gpgv's output from FILE instead of running
# gpgv, so CI can show how an unusable VALIDSIG line is treated; a real
# signature cannot produce one.
#
# Prints one line and exits 0 or 1:
#   PASS vX.Y.Z: VALIDSIG <fingerprint>, N/N files match
#   FAIL vX.Y.Z: <reason>
# A usage or environment error prints to stderr and exits 2.
#
# The assets come from the GitHub Release and the public key from the Terraform
# Registry, but neither source is trusted: the pinned fingerprint below decides.
# Everything runs against a throwaway GPG home under a temporary directory, so
# gpg, gpgv and gpgconf never read or write ~/.gnupg.
#
# Order matters: the signature over SHA256SUMS is verified before anything that
# file lists is downloaded, read or written.
#
# Requires: curl, jq, gpg, gpgv, gpgconf, shasum. curl and jq only in the
# fetching form.
set -euo pipefail
umask 077

# Fixed PATH and no inherited GNUPGHOME: the same inputs must give the same
# answer on every machine, and gpg must only ever see the home this script makes.
PATH=/usr/bin:/bin:/opt/homebrew/bin:/usr/local/bin
export PATH
unset GNUPGHOME

# The provider's release signing key, from RELEASING.md step 3. CI asserts this
# equals RELEASING.md's fingerprint with the spaces stripped; change both in one
# PR, never this one alone.
readonly PIN=351115CF62542D4E5FBD42E69BC81CFBFC4D81A6

# VERSION is interpolated into URLs and file names, and every name in SHA256SUMS
# must be one of that version's assets, so it is validated before anything else
# runs. Each component is a plain decimal with no leading zero: 01.2.3 is not a
# version this provider publishes, and accepting two spellings of one release
# would make "the version" ambiguous wherever it is compared.
readonly VERSION_RE='^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(-[0-9A-Za-z.]+)?$'

readonly ASSET_BASE_URL=https://github.com/anyscale/terraform-provider-anyscale/releases/download
readonly REGISTRY_BASE_URL=https://registry.terraform.io/v1/providers/anyscale/anyscale

DIR=""
KEY=""
STATUS_FILE=""
VERSION=""

usage() {
  printf 'usage: %s [--dir DIR --key FILE] VERSION\n' "${0##*/}" >&2
  if [ $# -gt 0 ]; then printf '%s\n' "$*" >&2; fi
  exit 2
}

fail() {
  printf 'FAIL v%s: %s\n' "$VERSION" "$1"
  exit 1
}

need_tool() {
  if ! command -v "$1" > /dev/null 2>&1; then
    printf 'error: %s is required but is not on PATH\n' "$1" >&2
    exit 2
  fi
}

while [ $# -gt 0 ]; do
  case "$1" in
    --dir)
      [ $# -ge 2 ] || usage "--dir needs a value"
      DIR=$2
      shift 2
      ;;
    --key)
      [ $# -ge 2 ] || usage "--key needs a value"
      KEY=$2
      shift 2
      ;;
    --status-file)
      [ $# -ge 2 ] || usage "--status-file needs a value"
      STATUS_FILE=$2
      shift 2
      ;;
    -*) usage "unknown option: $1" ;;
    *) break ;;
  esac
done

[ $# -eq 1 ] || usage "expected exactly one VERSION argument, got $#"
VERSION=$1

# Validate before anything touches the network or gpg.
if ! [[ $VERSION =~ $VERSION_RE ]]; then
  usage "VERSION must be X.Y.Z or X.Y.Z-suffix with no leading zeros: $VERSION"
fi

if [ -n "$DIR" ] && [ -z "$KEY" ]; then usage "--dir and --key go together"; fi
if [ -z "$DIR" ] && [ -n "$KEY" ]; then usage "--dir and --key go together"; fi
if [ -n "$STATUS_FILE" ] && [ -z "$DIR" ]; then usage "--status-file requires --dir and --key"; fi

for tool in gpg gpgv gpgconf shasum; do need_tool "$tool"; done
if [ -z "$DIR" ]; then
  need_tool curl
  need_tool jq
fi

T=$(mktemp -d)
cleanup() {
  # A gpg-agent may still hold the throwaway home open; stop it before the
  # directory goes away. Nothing here points at the caller's keyring.
  gpgconf --homedir "$T/g" --kill all > /dev/null 2>&1 || true
  rm -rf "$T"
}
trap cleanup EXIT

SUMS="terraform-provider-anyscale_${VERSION}_SHA256SUMS"
SIG="${SUMS}.sig"
VERSION_URL="$ASSET_BASE_URL/v${VERSION}"

fetch() {
  curl -fsSL --retry 3 --retry-delay 2 -o "$2" "$1"
}

# 1. The signed checksum file and its detached signature. Nothing SUMS lists is
# downloaded yet: that list is not trusted until step 4 checks the signature
# over it. A missing .sig fails here.
if [ -n "$DIR" ]; then
  ASSETS=$DIR
  [ -d "$ASSETS" ] || fail "not a directory: $ASSETS"
else
  ASSETS=$T/assets
  mkdir -p "$ASSETS"
  fetch "$VERSION_URL/$SUMS" "$ASSETS/$SUMS" || fail "could not download $SUMS"
  fetch "$VERSION_URL/$SIG" "$ASSETS/$SIG" || fail "could not download $SIG"
fi
[ -f "$ASSETS/$SUMS" ] || fail "missing $SUMS"
[ -f "$ASSETS/$SIG" ] || fail "missing $SIG"

# 2. The public key the Terraform Registry serves for this version. Its source
# is not trusted; the pin is what counts.
if [ -n "$KEY" ]; then
  [ -f "$KEY" ] || fail "missing key file: $KEY"
  cp "$KEY" "$T/armor.asc"
else
  fetch "$REGISTRY_BASE_URL/$VERSION/download/linux/amd64" "$T/registry.json" \
    || fail "could not ask the Terraform Registry for $VERSION"
  # Every armor the registry lists, concatenated: signing with any of them still
  # fails, because the next step allows exactly one primary key.
  jq -er '.signing_keys.gpg_public_keys[].ascii_armor' "$T/registry.json" > "$T/armor.asc" \
    || fail "the Terraform Registry lists no signing key for $VERSION"
fi

# 3. Exactly one primary key, and it must be the pin.
mkdir -p "$T/g"
chmod 700 "$T/g"
if ! gpg --homedir "$T/g" --batch --no-options --no-autostart --with-colons \
  --show-keys "$T/armor.asc" > "$T/keys.colons" 2> "$T/gpg.err"; then
  fail "could not read the served public key"
fi

primaries=$(grep -c '^pub:' "$T/keys.colons" || true)
[ "$primaries" -eq 1 ] || fail "expected exactly one primary key, found $primaries"

signing_key=$(awk -F: '/^pub:/ { want = 1; next } want && /^fpr:/ { print $10; exit }' "$T/keys.colons")
[ "$signing_key" = "$PIN" ] || fail "signing key is $signing_key, not the pinned $PIN"

gpg --homedir "$T/g" --batch --no-options --no-autostart --dearmor -o "$T/key.gpg" "$T/armor.asc" \
  || fail "could not convert the public key to a keyring"

# 4. The detached signature, checked before SUMS is read as a list of files to
# fetch or write. gpgv's exit code is not the verdict -- the status lines are,
# and they let the failure name its cause.
if [ -n "$STATUS_FILE" ]; then
  [ -f "$STATUS_FILE" ] || { printf 'error: missing status file: %s\n' "$STATUS_FILE" >&2; exit 2; }
  cp "$STATUS_FILE" "$T/gpgv.status"
else
  gpgv --status-fd 1 --keyring "$T/key.gpg" "$ASSETS/$SIG" "$ASSETS/$SUMS" \
    > "$T/gpgv.status" 2> "$T/gpgv.err" || true
fi

if grep -qE '^\[GNUPG:] (KEYEXPIRED|KEYREVOKED|EXPSIG|EXPKEYSIG|REVKEYSIG)' "$T/gpgv.status"; then
  fail "the signature or its key is expired or revoked"
fi

validsig=$(grep -m1 '^\[GNUPG:] VALIDSIG ' "$T/gpgv.status" || true)
if [ -z "$validsig" ]; then
  reason=$(grep -m1 -oE 'BADSIG|ERRSIG|NO_PUBKEY' "$T/gpgv.status" || true)
  fail "no valid signature${reason:+ ($reason)}"
fi

# VALIDSIG carries the signing key's fingerprint first and the primary key's
# fingerprint last. gpg always writes that last field, identical to the first
# when the primary key signed, so a line without it is a status this script does
# not understand rather than one to trust. Both must be the pin, so a signature
# from another key -- or from a subkey of another primary -- fails.
read -r -a fields <<< "$validsig"
signer=${fields[2]:-}
primary=${fields[11]:-}
[ "$signer" = "$PIN" ] || fail "signed by ${signer:-no key}, not the pinned $PIN"
[ -n "$primary" ] || fail "the signature's VALIDSIG names no primary key"
[ "$primary" = "$PIN" ] || fail "signed by a subkey of $primary, not the pinned $PIN"

# 5. Every file the signed list names. Each name must be this version's asset
# and a plain file name: even a signed list is not a licence to read or write
# anywhere, and another version's signed list replayed under this version's
# names must not pass.
expected="terraform-provider-anyscale_${VERSION}_"
while read -r hash name _; do
  [ -n "${hash:-}" ] || continue
  [ "${#hash}" -eq 64 ] || fail "malformed line in $SUMS: $hash"
  [ -n "${name:-}" ] || fail "malformed line in $SUMS: no file name"

  case "$name" in
    "$expected"*) ;;
    *) fail "$SUMS lists $name, which is not an asset of v$VERSION" ;;
  esac
  # What follows the prefix is a plain file name: no leading dash or dot, no
  # "..", and nothing outside the characters release assets use, so no slash.
  case "${name#"$expected"}" in
    "" | -* | .* | *..* | *[!A-Za-z0-9._-]*)
      fail "refusing suspicious file name in $SUMS: $name"
      ;;
  esac

  if [ -n "$DIR" ]; then
    [ -f "$ASSETS/$name" ] || fail "missing $name"
  else
    fetch "$VERSION_URL/$name" "$ASSETS/$name" || fail "could not download $name"
  fi
done < "$ASSETS/$SUMS"

# 6. Every checksum the signed file lists. No --ignore-missing: a file that
# should be there and is not is a failure.
if ! checksum_output=$(cd "$ASSETS" && shasum -a 256 -c "$SUMS" 2>&1); then
  bad=$(grep -m1 -E ': (FAILED|FAILED open or read)' <<< "$checksum_output" || true)
  fail "checksum verification failed${bad:+: $bad}"
fi

total=$(grep -c . "$ASSETS/$SUMS" || true)
[ "$total" -gt 0 ] || fail "no files listed in $SUMS"
checked=$(grep -c ': OK$' <<< "$checksum_output" || true)
[ "$checked" -eq "$total" ] || fail "$checked/$total files match"

printf 'PASS v%s: VALIDSIG %s, %s/%s files match\n' "$VERSION" "$PIN" "$checked" "$total"
