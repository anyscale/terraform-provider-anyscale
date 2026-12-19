#!/usr/bin/env bash
# Populate a packed Terraform filesystem mirror with the released anyscale
# provider versions the upgrade acceptance tests start from, and record the
# registry's SHA256SUMS for each, so the tests can install and re-verify them
# without touching github.com.
#
# Usage: prewarm-released-providers.sh <mirror-dir>
#
# Versions come from internal/acctest itself: every releasedProviderAt(<const>)
# call resolves its version constant, so a release bump is picked up with no
# second list to maintain. `terraform providers mirror` downloads packed zips
# and authenticates them against the registry's signed checksums; this script
# then stores the registry's SHA256SUMS per version next to the zips and checks
# each zip's sha256 against it (and the registry's own shasum field), which
# the Go test helper re-checks immediately before a test installs from it.
#
# Trust boundary: the mirror lives in the job's runner.temp only. It is never
# cached, uploaded as an artifact, or shared across runs; anything that later
# caches or copies it must re-verify the zips against these SHA256SUMS first.
set -euo pipefail

if [ $# -ne 1 ]; then
  echo "usage: $0 <mirror-dir>" >&2
  exit 2
fi

REPO_ROOT=$(git rev-parse --show-toplevel)
cd "$REPO_ROOT"
mkdir -p "$1"
MIRROR=$(cd "$1" && pwd)

idents=$(grep -h 'releasedProviderAt(' internal/acctest/*.go | grep -v '^func ' \
  | grep -oE 'releasedProviderAt\([A-Za-z0-9_]+' | sed 's/.*(//' | sort -u)
[ -n "$idents" ] || { echo "prewarm: no releasedProviderAt calls found in internal/acctest" >&2; exit 1; }
versions=""
for ident in $idents; do
  v=$(sed -n "s/^const ${ident} = \"\([^\"]*\)\"\$/\1/p" internal/acctest/*.go | sort -u)
  [ -n "$v" ] || { echo "prewarm: could not read const $ident in internal/acctest" >&2; exit 1; }
  versions="$versions$v"$'\n'
done
versions=$(printf '%s' "$versions" | sort -u)

ROOT=$(mktemp -d)
trap 'rm -rf "$ROOT"' EXIT
export TF_IN_AUTOMATION=1

ATTEMPTS=${PREWARM_ATTEMPTS:-3}
ATTEMPT_TIMEOUT=${PREWARM_ATTEMPT_TIMEOUT:-180}
RETRY_DELAY=${PREWARM_RETRY_DELAY:-10}
CURL=(curl -fsSL --retry 3 --retry-all-errors --retry-delay 5 --connect-timeout 10 --max-time 120)

for v in $versions; do
  dir="$ROOT/$v"
  mkdir -p "$dir"
  cat >"$dir/main.tf" <<EOF
terraform {
  required_providers {
    anyscale = {
      source  = "anyscale/anyscale"
      version = "$v"
    }
  }
}
EOF
  ok=0
  for attempt in $(seq 1 "$ATTEMPTS"); do
    rc=0
    timeout "$ATTEMPT_TIMEOUT" terraform -chdir="$dir" providers mirror -no-color "$MIRROR" >"$ROOT/mirror.log" 2>&1 || rc=$?
    if [ "$rc" -eq 0 ]; then
      ok=1
      echo "prewarm: anyscale/anyscale $v mirrored on attempt $attempt of $ATTEMPTS"
      break
    fi
    echo "prewarm: anyscale/anyscale $v failed on attempt $attempt of $ATTEMPTS (exit $rc)" >&2
    tail -n 5 "$ROOT/mirror.log" >&2
    if [ "$attempt" -lt "$ATTEMPTS" ]; then
      sleep "$RETRY_DELAY"
    fi
  done
  if [ "$ok" -ne 1 ]; then
    echo "prewarm: giving up on anyscale/anyscale $v after $ATTEMPTS attempts" >&2
    exit 1
  fi
done

# Record the registry's SHA256SUMS for each mirrored version and check the zip
# bytes against it, and against the registry's own shasum field.
for v in $versions; do
  zip=$(find "$MIRROR/registry.terraform.io/anyscale/anyscale" -maxdepth 1 -name "terraform-provider-anyscale_${v}_*.zip" | sort | head -1)
  [ -n "$zip" ] || { echo "prewarm: anyscale/anyscale $v has no zip in $MIRROR" >&2; exit 1; }
  base=$(basename "$zip")
  platform=${base#terraform-provider-anyscale_"${v}"_}
  platform=${platform%.zip}
  meta=$("${CURL[@]}" "https://registry.terraform.io/v1/providers/anyscale/anyscale/${v}/download/${platform%%_*}/${platform#*_}")
  shasums_url=$(printf '%s' "$meta" | sed -n 's/.*"shasums_url":"\([^"]*\)".*/\1/p')
  shasum=$(printf '%s' "$meta" | sed -n 's/.*"shasum":"\([^"]*\)".*/\1/p')
  [ -n "$shasums_url" ] && [ -n "$shasum" ] || { echo "prewarm: could not read registry metadata for $v" >&2; exit 1; }
  "${CURL[@]}" -o "$MIRROR/SHA256SUMS-${v}" "$shasums_url"
  want=$(awk -v n="$base" '$2 == n { print $1 }' "$MIRROR/SHA256SUMS-${v}")
  [ -n "$want" ] || { echo "prewarm: SHA256SUMS for $v does not list $base" >&2; exit 1; }
  [ "$want" = "$shasum" ] || { echo "prewarm: registry shasum $shasum != SHA256SUMS $want for $base" >&2; exit 1; }
  got=$(shasum -a 256 "$zip" | awk '{print $1}')
  [ "$got" = "$want" ] || { echo "prewarm: $base sha256 $got != SHA256SUMS $want" >&2; exit 1; }
  echo "prewarm: $base sha256 verified against SHA256SUMS-${v}"
done
