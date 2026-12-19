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
# The tamper cases assert a *reason*, not just a non-zero exit, so a case cannot
# turn green by tripping over an unrelated error first. A few cases feed crafted
# gpgv output through the script's test-only --status-file seam, because a real
# signature cannot produce those lines; each has a control that the same seam
# still yields PASS when the line is usable.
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

# Release assets are under 10 MB; the Registry JSON is a few KB. 3 retries 5s
# apart, a 10s connect timeout and a 120s cap per attempt keep a stalled
# download from eating the job.
fetch() {
  curl -fsSL --retry 3 --retry-all-errors --retry-delay 5 \
    --connect-timeout 10 --max-time 120 -o "$2" "$1"
}

registry_armor() {
  curl -fsSL --retry 3 --retry-all-errors --retry-delay 5 \
    --connect-timeout 10 --max-time 120 "$1" | jq -er '.signing_keys.gpg_public_keys[].ascii_armor'
}

# The pin, read once. The VALIDSIG fixtures below have to name it in both the
# signing-key and primary-key fields, and case 4 changes a copy of it.
pin=$(sed -n 's/^readonly PIN=\([0-9A-Fa-f]*\)$/\1/p' "$SCRIPT")
[ -n "$pin" ] || { printf 'could not read the PIN constant from %s\n' "$SCRIPT" >&2; exit 1; }

hostile_hash=0000000000000000000000000000000000000000000000000000000000000000

# is_asset_name NAME: true only for a plain release-asset file name. The lists
# this script downloads are not verified here -- verify-release.sh is what checks
# them -- so a name is validated before it becomes a path under the fixture: a
# '../outside' entry must never be fetched or written outside the directory that
# names it.
is_asset_name() {
  case "$1" in
    "" | .* | -* | *..* | *[!A-Za-z0-9._-]*) return 1 ;;
  esac
  return 0
}

# fetch_listed BASE_URL SUMS DEST_DIR: download every file the list names,
# refusing a name that is not a plain asset name before it is used as a path.
fetch_listed() {
  local url=$1 list=$2 dest=$3 name
  # || [ -n "$name" ] so a final line without a trailing newline is still checked
  # instead of being dropped the way a bare `while read` drops it.
  while read -r hash name _ || [ -n "$name" ]; do
    [ -n "${name:-}" ] || continue
    if ! is_asset_name "$name"; then
      printf 'refusing hostile asset name in %s: %s\n' "${list##*/}" "$name" >&2
      exit 1
    fi
    fetch "$url/$name" "$dest/$name"
  done < "$list"
}

# ---- the real material -----------------------------------------------------
BASE="$WORK/base"
mkdir -p "$BASE"
fetch "$BASE_URL/$SUMS" "$BASE/$SUMS"
fetch "$BASE_URL/$SIG" "$BASE/$SIG"
fetch_listed "$BASE_URL" "$BASE/$SUMS" "$BASE"

# The right key, and a real key from another provider to play the wrong key.
registry_armor "$REGISTRY_URL/anyscale/anyscale/$VERSION/download/linux/amd64" > "$WORK/anyscale.asc"
registry_armor "$REGISTRY_URL/hashicorp/aws/5.0.0/download/linux/amd64" > "$WORK/aws.asc"

# A usable VALIDSIG status for the --status-file seam: the pin as both the
# signing key and the primary key, which is what this key's real signatures
# produce. Cases that must reach the parser use it to skip the signature check
# they are not testing.
printf '[GNUPG:] VALIDSIG %s 2025-01-01 1735689600 0 4 0 1 10 00 %s\n' "$pin" "$pin" > "$WORK/status-good"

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

# sums_case NAME: only the signed checksum file and its signature. A case that
# fails before the asset step needs nothing else, and a full copy is tens of
# megabytes.
sums_case() {
  local dir
  dir=$(empty_case "$1")
  cp "$BASE/$SUMS" "$BASE/$SIG" "$dir/"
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

# expect_usage NAME REASON ARG...
#
# Asserts a run the script must refuse while parsing its arguments exits 2 with
# a message matching REASON -- not 0, and not 1, which is what a run that had
# already started checking the release would exit with.
expect_usage() {
  local name=$1 reason=$2
  shift 2
  local out rc=0
  cases=$((cases + 1))
  out=$(bash "$SCRIPT" "$@" 2>&1) || rc=$?

  if [ "$rc" -ne 2 ] || ! grep -qE -- "$reason" <<< "$out"; then
    printf 'CASE %-20s NOT REJECTED (rc=%s)\n%s\n' "$name" "$rc" "$out"
    failures=$((failures + 1))
    return
  fi
  printf 'CASE %-20s USAGE: %s\n' "$name" "$(head -n 1 <<< "$out")"
}

# expect_clean NAME REASON WANT_RC ARG...
#
# Asserts the run exits WANT_RC with REASON and left nothing behind: no entry in
# a TMPDIR it was pointed at, and no change to a sentinel HOME or GNUPGHOME. A
# failure before the temporary GPG home exists must still remove the scratch
# directory it made and must never reach the caller's home.
#
# GNU mktemp draws from TMPDIR, so on the ubuntu runner this checks the real
# scratch tree; BSD mktemp ignores TMPDIR, so a mac run checks less, never more.
expect_clean() {
  local name=$1 reason=$2 want_rc=$3
  shift 3
  local dir rc=0 out leftovers
  dir=$WORK/case-$name
  rm -rf "$dir"
  mkdir -p "$dir/tmp" "$dir/home" "$dir/gnupg"
  : > "$dir/home/sentinel"
  : > "$dir/gnupg/sentinel"
  cases=$((cases + 1))

  out=$(TMPDIR="$dir/tmp" HOME="$dir/home" GNUPGHOME="$dir/gnupg" \
    bash "$SCRIPT" "$@" 2>&1) || rc=$?
  leftovers=$(find "$dir/tmp" -mindepth 1 2> /dev/null | sort)

  if [ "$rc" -ne "$want_rc" ] || ! grep -qE -- "$reason" <<< "$out"; then
    printf 'CASE %-20s NOT REJECTED (rc=%s)\n%s\n' "$name" "$rc" "$out"
    failures=$((failures + 1))
    return
  fi
  if [ -n "$leftovers" ]; then
    printf 'CASE %-20s LEFT A SCRATCH DIRECTORY\n%s\n' "$name" "$leftovers"
    failures=$((failures + 1))
    return
  fi
  if [ -n "$(find "$dir/home" "$dir/gnupg" -mindepth 1 ! -name sentinel)" ]; then
    printf 'CASE %-20s TOUCHED HOME OR GNUPGHOME\n' "$name"
    failures=$((failures + 1))
    return
  fi
  printf 'CASE %-20s CLEAN: %s\n' "$name" "$(head -n 1 <<< "$out")"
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
fetch_listed "$REPLAY_URL" "$dir/$SUMS" "$dir"
expect_fail replayed-sums "$WORK/anyscale.asc" "$dir" \
  "$SUMS lists terraform-provider-anyscale_${REPLAY}_[^ ]*, which is not an asset of v${VERSION}"

# 9-11. A hostile name in a tampered SUMS never reaches the file system: the
# signature over SUMS is checked before the list is read, and the name rules
# behind it are a second barrier. WORK/outside and WORK/sub are where those
# names would land if they were treated as paths.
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
expect_usage leading-zero-version 'VERSION must be ' \
  --dir "$WORK/no-such-dir" --key "$WORK/anyscale.asc" 01.2.3

# ---- the parser, fed a signed list it must refuse on its own --------------
#
# These cases change SUMS, which breaks the real signature, so they use the
# --status-file seam to reach the parser. Each asserts a reason, so a case that
# dies somewhere else still fails.

# 14-16. The list is one exact format. A third space, a trailing token or the
# '*' binary marker is a line shasum and this parser would read differently.
dir=$(sums_case sums-three-spaces)
printf '%s   %s\n' "$hostile_hash" "terraform-provider-anyscale_${VERSION}_darwin_arm64.zip" >> "$dir/$SUMS"
expect_fail sums-three-spaces "$WORK/anyscale.asc" "$dir" "$SUMS has a malformed line" \
  "$SCRIPT" --status-file "$WORK/status-good"

dir=$(sums_case sums-extra-token)
printf '%s  %s extra\n' "$hostile_hash" "terraform-provider-anyscale_${VERSION}_darwin_arm64.zip" >> "$dir/$SUMS"
expect_fail sums-extra-token "$WORK/anyscale.asc" "$dir" "$SUMS has a malformed line" \
  "$SCRIPT" --status-file "$WORK/status-good"

dir=$(sums_case sums-binary-marker)
printf '%s  *%s\n' "$hostile_hash" "terraform-provider-anyscale_${VERSION}_darwin_arm64.zip" >> "$dir/$SUMS"
expect_fail sums-binary-marker "$WORK/anyscale.asc" "$dir" "$SUMS has a binary-mode marker" \
  "$SCRIPT" --status-file "$WORK/status-good"

# 17-18. Bytes a line parser does not see the same way shasum does.
dir=$(sums_case sums-nul)
printf '%s  %sd\000e.zip\n' "$hostile_hash" "terraform-provider-anyscale_${VERSION}_" >> "$dir/$SUMS"
expect_fail sums-nul "$WORK/anyscale.asc" "$dir" "$SUMS contains a NUL byte" \
  "$SCRIPT" --status-file "$WORK/status-good"

dir=$(sums_case sums-cr)
printf '%s  %sd.zip\r\n' "$hostile_hash" "terraform-provider-anyscale_${VERSION}_" >> "$dir/$SUMS"
expect_fail sums-cr "$WORK/anyscale.asc" "$dir" "$SUMS contains a CR" \
  "$SCRIPT" --status-file "$WORK/status-good"

# 19. The last line with no trailing newline. A `while read` loop drops it while
# shasum still reads it, so a final entry naming a file that already exists --
# here the script's own key, one level up in the fetching form -- used to skip
# validation and still check out.
cp "$WORK/anyscale.asc" "$WORK/armor.asc"
armor_hash=$(shasum -a 256 "$WORK/armor.asc" | awk '{print $1}')
dir=$(new_case final-line-no-lf)
printf '%s  ../armor.asc' "$armor_hash" >> "$dir/$SUMS"
expect_fail final-line-no-lf "$WORK/anyscale.asc" "$dir" \
  "$SUMS lists \.\./armor\.asc, which is not an asset of v" \
  "$SCRIPT" --status-file "$WORK/status-good"

# 20. The same name twice: two entries the checksum step would both report OK
# while the count check treats them as two files.
dir=$(sums_case sums-duplicate)
duplicate_line=$(head -n 1 "$dir/$SUMS")
printf '%s\n' "$duplicate_line" >> "$dir/$SUMS"
expect_fail sums-duplicate "$WORK/anyscale.asc" "$dir" "$SUMS lists .* twice" \
  "$SCRIPT" --status-file "$WORK/status-good"

# 21-22. An entry naming the checksum file or its signature: fetched after the
# signature check, one could overwrite a verified input.
dir=$(sums_case sums-lists-itself)
printf '%s  %s\n' "$hostile_hash" "$SUMS" >> "$dir/$SUMS"
expect_fail sums-lists-itself "$WORK/anyscale.asc" "$dir" "$SUMS lists itself" \
  "$SCRIPT" --status-file "$WORK/status-good"

dir=$(sums_case sums-lists-sig)
printf '%s  %s\n' "$hostile_hash" "$SIG" >> "$dir/$SUMS"
expect_fail sums-lists-sig "$WORK/anyscale.asc" "$dir" "$SUMS lists itself" \
  "$SCRIPT" --status-file "$WORK/status-good"

# 23. A bad line after good ones must refuse before any asset is touched. The
# first entry names a file that is not in the directory: a line-at-a-time check
# would report it missing, so its absence proves the whole list was validated
# first.
dir=$(sums_case late-bad-entry)
absent=terraform-provider-anyscale_${VERSION}_notpresent.zip
{
  printf '%s  %s\n' "$hostile_hash" "$absent"
  printf 'not a valid sums line\n'
} >> "$dir/$SUMS"
before=$(find "$WORK" -mindepth 1 -maxdepth 1 | sort)
rc=0
out=$(bash "$SCRIPT" --dir "$dir" --key "$WORK/anyscale.asc" \
  --status-file "$WORK/status-good" "$VERSION" 2>&1) || rc=$?
after=$(find "$WORK" -mindepth 1 -maxdepth 1 | sort)
cases=$((cases + 1))
if [ "$rc" -ne 1 ] || ! grep -qE "^FAIL v${VERSION}: ${SUMS} has a malformed line" <<< "$out"; then
  printf 'CASE %-20s NOT REJECTED (rc=%s)\n%s\n' late-bad-entry "$rc" "$out"
  failures=$((failures + 1))
elif grep -qE '^FAIL v.*: missing ' <<< "$out"; then
  printf 'CASE %-20s TOUCHED AN ASSET BEFORE VALIDATING THE LIST\n%s\n' late-bad-entry "$out"
  failures=$((failures + 1))
elif [ "$after" != "$before" ]; then
  printf 'CASE %-20s WROTE OUTSIDE ITS CASE DIRECTORY\n%s\n' late-bad-entry "$after"
  failures=$((failures + 1))
else
  printf 'CASE %-20s FAIL: %s\n' late-bad-entry "$(head -n 1 <<< "$out")"
fi

# ---- local inputs the script must not follow or over-trust -----------------

# 24. A symlinked asset in --dir is refused, not followed: the file that gets
# read must be the file the directory names.
dir=$(new_case symlinked-asset)
link_name=terraform-provider-anyscale_${VERSION}_linux_amd64.zip
rm "$dir/$link_name"
ln -s "$BASE/$SUMS" "$dir/$link_name"
expect_fail symlinked-asset "$WORK/anyscale.asc" "$dir" 'refusing a symlinked asset: '

# 25. The same for the signed list itself, refused before it is read.
dir=$(sums_case symlinked-sums)
mv "$dir/$SUMS" "$WORK/real-sums"
ln -s "$WORK/real-sums" "$dir/$SUMS"
expect_fail symlinked-sums "$WORK/anyscale.asc" "$dir" 'refusing a symlinked '

# 26-27. A VALIDSIG line does not override a bad or errored signature in the
# same status.
{
  printf '[GNUPG:] BADSIG %s %s\n' "$pin" "$SUMS"
  cat "$WORK/status-good"
} > "$WORK/status-badsig"
dir=$(sums_case validsig-badsig)
expect_fail validsig-badsig "$WORK/anyscale.asc" "$dir" 'no valid signature \(BADSIG\)' \
  "$SCRIPT" --status-file "$WORK/status-badsig"

{
  printf '[GNUPG:] ERRSIG %s 1 8 00 %s 0 1\n' "$pin" "$SUMS"
  cat "$WORK/status-good"
} > "$WORK/status-errsig"
dir=$(sums_case validsig-errsig)
expect_fail validsig-errsig "$WORK/anyscale.asc" "$dir" 'no valid signature \(ERRSIG\)' \
  "$SCRIPT" --status-file "$WORK/status-errsig"

# 28. A non-zero gpgv exit fails even when a VALIDSIG line is present. A real
# gpgv tolerates trailing bytes after a good signature, so the exit status is
# injected through the seam's leading "exit N" line.
{
  printf 'exit 2\n'
  cat "$WORK/status-good"
} > "$WORK/status-exit"
dir=$(sums_case validsig-nonzero-exit)
expect_fail validsig-nonzero-exit "$WORK/anyscale.asc" "$dir" 'gpgv exited 2' \
  "$SCRIPT" --status-file "$WORK/status-exit"

# 29-30. The --status-file seam is a CI-only input. It is accepted only beside
# both local inputs it stands in for.
expect_usage status-file-alone '--status-file requires --dir and --key' \
  --status-file "$WORK/status-good" "$VERSION"
expect_usage status-file-no-key '--status-file requires --dir and --key' \
  --dir "$BASE" --status-file "$WORK/status-good" "$VERSION"

# 31-33. A failure before the temporary GPG home exists -- a bad VERSION, a
# first download that fails, a missing --dir -- leaves no scratch directory and
# never touches a home it was pointed at.
expect_clean cleanup-bad-version 'VERSION must be ' 2 01.2.3
expect_clean cleanup-not-a-dir 'not a directory' 1 \
  --dir "$WORK/case-cleanup-not-a-dir/missing" --key "$WORK/anyscale.asc" "$VERSION"
expect_clean cleanup-bad-download 'could not download' 1 99.99.99

if [ "$failures" -ne 0 ]; then
  printf '::error::%s case(s) were not rejected for their stated reason\n' "$failures"
  exit 1
fi
printf 'verify-release FAIL cases: %s/%s rejected\n' "$cases" "$cases"
