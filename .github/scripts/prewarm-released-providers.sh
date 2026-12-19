#!/usr/bin/env bash
# Pre-download the released anyscale provider versions the upgrade acceptance
# tests start from, into a directory the tests then install from without any
# network access (the Terraform plugin-cache layout is also an unpacked
# filesystem mirror).
#
# Usage: prewarm-released-providers.sh <cache-dir>
#
# Versions come from internal/acctest itself: every releasedProviderAt(<const>)
# call resolves its version constant, so a release bump is picked up with no
# second list to maintain. Each version gets its own throwaway `terraform init`
# against a direct-only install, retried a bounded number of times with a
# per-attempt timeout, so a flaky download fails the pre-warm step (loudly,
# with the terraform output) rather than the acceptance tests later.
set -euo pipefail

if [ $# -ne 1 ]; then
  echo "usage: $0 <cache-dir>" >&2
  exit 2
fi

REPO_ROOT=$(git rev-parse --show-toplevel)
cd "$REPO_ROOT"
mkdir -p "$1"
CACHE=$(cd "$1" && pwd)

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
cat >"$ROOT/terraformrc" <<'EOF'
provider_installation {
  direct {}
}
EOF
export TF_CLI_CONFIG_FILE="$ROOT/terraformrc"
export TF_IN_AUTOMATION=1
export TF_PLUGIN_CACHE_DIR="$CACHE"

ATTEMPTS=${PREWARM_ATTEMPTS:-3}
ATTEMPT_TIMEOUT=${PREWARM_ATTEMPT_TIMEOUT:-180}
RETRY_DELAY=${PREWARM_RETRY_DELAY:-10}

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
    timeout "$ATTEMPT_TIMEOUT" terraform -chdir="$dir" init -backend=false -input=false -no-color >"$ROOT/init.log" 2>&1 || rc=$?
    if [ "$rc" -eq 0 ]; then
      ok=1
      echo "prewarm: anyscale/anyscale $v downloaded on attempt $attempt of $ATTEMPTS"
      break
    fi
    echo "prewarm: anyscale/anyscale $v failed on attempt $attempt of $ATTEMPTS (exit $rc)" >&2
    tail -n 5 "$ROOT/init.log" >&2
    if [ "$attempt" -lt "$ATTEMPTS" ]; then
      sleep "$RETRY_DELAY"
    fi
  done
  if [ "$ok" -ne 1 ]; then
    echo "prewarm: giving up on anyscale/anyscale $v after $ATTEMPTS attempts" >&2
    exit 1
  fi
done

# Fail closed: every version must be unpacked in the cache the tests read.
for v in $versions; do
  found=$(find "$CACHE" -type f -path "*/anyscale/anyscale/${v}/*/terraform-provider-anyscale_v${v}*" -perm -u+x | sort | head -1)
  [ -n "$found" ] || { echo "prewarm: anyscale/anyscale $v is missing from $CACHE" >&2; exit 1; }
  echo "prewarm: cached ${found#"$CACHE"/}"
done
