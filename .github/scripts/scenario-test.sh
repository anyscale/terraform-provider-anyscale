#!/usr/bin/env bash
# End-to-end test of one examples/ scenario against real infrastructure. Backs every
# `make test-<scenario>` target.
#
# Usage: scenario-test.sh <provider-binary-path> <example-dir> <state-file>
#
# The run fails, with the failing step named, unless all of these hold:
#   1. apply succeeds;
#   2. a plan right after apply is empty (no perpetual diff);
#   3. after every anyscale_cloud and anyscale_cloud_resource is removed from a copy of the state
#      and imported back through `import` blocks (a temporary imports.tf in the example
#      directory), the plan changes nothing but the imports (import round-trip, including
#      backend-derived fields). One exception: an imported anyscale_cloud may record configured
#      credentials (import does not recover credentials; the provider records the configured
#      value without sending it). An anyscale_cloud with no aws_config, gcp_config or
#      kubernetes_config in state is imported as "<id>:empty", the split-pattern form. The real
#      state is never edited, so destroy and cleanup always see every cloud;
#   4. destroy succeeds;
#   5. every cloud the scenario created is gone within SCENARIO_GONE_TIMEOUT seconds (default
#      120), since cloud delete does not wait. Gone means GET /api/v2/clouds/<id> answers 404,
#      or answers 403 (what a deleted cloud that had a resource returns) and the ID is absent
#      from every page of GET /api/v2/clouds.
#
# An EXIT trap always removes this run's temporary files and any imports.tf it wrote. It
# destroys whatever the state holds only if this run reached its first apply (the flag is set
# just before `terraform apply`), so a credential check or init failure never touches a state
# file from an earlier run. A failed cleanup destroy is reported loudly; run `make sweep-dry-run`
# to find leaks.
#
# A scenario that must apply twice (for example, an EKS cluster whose Anyscale Operator can only
# be installed once the first apply has created its CRDs) sets SCENARIO_SECOND_APPLY_VARS to
# space-separated <variable>=<value> pairs. After the first apply they are exported as TF_VAR_*
# and applied again; every later step runs with them set.
#
# A scenario that creates no cloud (it targets an existing one) sets SCENARIO_NO_CLOUD=1: steps
# 3 and 5 are then skipped, and the run fails if the state does hold a cloud.
#
# Inputs come from the environment only: TF_VAR_* for the example's variables (no tfvars
# file), ANYSCALE_CLI_TOKEN or ~/.anyscale/credentials.json for the Anyscale API, and the
# platform's own credentials (AWS_*, GOOGLE_*) for its infrastructure. The API base URL is
# resolved like the provider resolves it: ANYSCALE_API_URL, ANYSCALE_API_HOST, ANYSCALE_HOST,
# then https://console.anyscale.com.
#
# When ANYSCALE_PROFILE is set or ~/.anyscale/config.yaml exists, ANYSCALE_CLI_TOKEN must be
# set: the provider may otherwise authenticate with a profile while this script checks with
# credentials.json, and check 5 could pass on the wrong organization's 404. The script refuses
# to run in that case, before any terraform command.
#
# The provider binary is pinned with a private TF_CLI_CONFIG_FILE dev_overrides, so the
# caller's ~/.terraformrc can never substitute a different build.
#
# Requires Terraform >= 1.15 (init skips registry lookup for a dev-overridden provider), jq
# and curl.
set -euo pipefail

if [ "$#" -ne 3 ]; then
  echo "usage: $0 <provider-binary-path> <example-dir> <state-file>" >&2
  exit 2
fi

provider_bin=$(cd "$(dirname "$1")" && pwd)/$(basename "$1")
example_dir=$2
state=$3

if [ ! -x "$provider_bin" ]; then
  echo "provider binary not found or not executable: $provider_bin" >&2
  exit 2
fi

# The provider can select a profile from ANYSCALE_PROFILE or ~/.anyscale/config.yaml. Without
# ANYSCALE_CLI_TOKEN this script would check the org with credentials.json while the provider
# acts as the profile's org, so check 5 ("clouds are gone") could pass on the wrong org's 404.
if [ -z "${ANYSCALE_CLI_TOKEN:-}" ] &&
  { [ -n "${ANYSCALE_PROFILE:-}" ] || [ -e "$HOME/.anyscale/config.yaml" ]; }; then
  echo "scenario-test.sh: refusing to run without ANYSCALE_CLI_TOKEN." >&2
  echo "  ANYSCALE_PROFILE is set or $HOME/.anyscale/config.yaml exists, so the provider could authenticate with a different organization than this script's cloud checks." >&2
  echo "  Unset ANYSCALE_PROFILE and export ANYSCALE_CLI_TOKEN with the test organization's token." >&2
  echo "  Or unset ANYSCALE_PROFILE and remove ~/.anyscale/config.yaml to use ~/.anyscale/credentials.json for both." >&2
  exit 2
fi

mkdir -p "$(dirname "$state")"
state=$(cd "$(dirname "$state")" && pwd)/$(basename "$state")

step() { printf '\n==> [%s] %s\n' "$(basename "$example_dir")" "$*"; }
fail() { printf '\nFAIL [%s] %s\n' "$(basename "$example_dir")" "$*" >&2; exit 1; }

tf_config=$(mktemp)
cat >"$tf_config" <<EOF
provider_installation {
  dev_overrides {
    "anyscale/anyscale" = "$(dirname "$provider_bin")"
  }
  direct {}
}
EOF
export TF_CLI_CONFIG_FILE=$tf_config
export TF_IN_AUTOMATION=1
# Label this run's provider traffic: Core passes this through to the plugin's
# User-Agent. First, not last, so the provider's length cap can never truncate
# the label away.
export TF_APPEND_USER_AGENT="scenario-test${TF_APPEND_USER_AGENT:+ $TF_APPEND_USER_AGENT}"

destroyed=0
# Starts off and is set immediately before the first apply. Until then this run cannot have
# created anything, so cleanup must not destroy a state file left by an earlier run.
apply_started=0
# Set before the first step that can fail, so the EXIT trap can always remove them. imports.tf
# lives in the example directory because import blocks are read from the configuration.
import_plan="$state.import.plan"
import_plan_log="$state.import.plan.log"
imports_tf="$(cd "$example_dir" && pwd)/imports.tf"
imports_tf_ours=0 # the trap removes imports.tf only when this run wrote it
cleanup() {
  local status=$?
  # The imports.tf this run wrote goes first: destroy reads the configuration, and a failing or
  # invalid imports.tf must never get in the way of tearing the infrastructure down.
  if [ "$imports_tf_ours" -eq 1 ]; then
    rm -f "$imports_tf"
    imports_tf_ours=0
  fi
  if [ "$apply_started" -eq 1 ] && [ "$destroyed" -eq 0 ] && [ -s "$state" ]; then
    step "cleanup: destroying after a failed step"
    if ! terraform destroy -auto-approve -input=false -state="$state"; then
      printf '\nCLEANUP DESTROY FAILED for %s (state %s). Resources may have leaked; run make sweep-dry-run.\n' \
        "$example_dir" "$state" >&2
      status=1
    fi
  fi
  rm -f "$tf_config" "$state.import" "$state.import".*backup "$import_plan" "$import_plan_log"
  exit "$status"
}
trap cleanup EXIT

# BEGIN import-plan helpers
# write_imports_tf <file> writes an `import` block for each "<type>\t<address>\t<id>" line on
# stdin. The ID is written as an HCL string literal with backslashes, quotes and the template
# markers ${ and %{ escaped, so nothing in it is interpolated. An address or ID holding a control
# character is refused: it cannot be written to a one-line literal safely.
write_imports_tf() {
  local file=$1 address id
  : >"$file"
  while IFS=$'\t' read -r _ address id; do
    case $address$id in
      *[[:cntrl:]]*) fail "an address or import ID holds a control character: $address" ;;
    esac
    id=${id//\\/\\\\}
    id=${id//\"/\\\"}
    id=${id//\$\{/\$\$\{}
    id=${id//%\{/%%\{}
    printf 'import {\n  to = %s\n  id = "%s"\n}\n\n' "$address" "$id" >>"$file"
  done
}

# recorded_credentials_jq is the one accepted resource change that is not a no-op: an imported
# anyscale_cloud whose only planned change is recording configured credentials. Import does not
# recover credentials, and the provider records the configured value without sending it.
recorded_credentials_jq='def recorded_credentials:
  .type == "anyscale_cloud" and .change.actions == ["update"] and (.change.importing.id // "") != ""
  and (.change.before | type) == "object" and (.change.after | type) == "object"
  and .change.before.credentials == null
  and (.change.after.credentials | type) == "string" and .change.after.credentials != ""
  and (.change.before | del(.credentials)) == (.change.after | del(.credentials))
  and ([.change.after_unknown | .. | select(. == true)] | length) == 0;'

# judge_import_plan_json <label> <plan-json> <resources> judges a saved plan's JSON.
# <resources> holds the "<type>\t<address>\t<id>" lines the import blocks were written from.
# The run fails unless all of:
#   - the JSON is an object and the plan is complete;
#   - every resource change is a no-op, except a recorded_credentials change (printed by address
#     only; no value or change object is ever printed) and every output change is a no-op;
#   - every address in <resources> was imported by the plan, with exactly the expected ID.
judge_import_plan_json() {
  local label=$1 plan_json=$2 resources=$3 incomplete bad accepted address id
  [ -n "$plan_json" ] || fail "$label: terraform show printed nothing for the saved plan"
  jq -e 'type == "object"' <<<"$plan_json" >/dev/null 2>&1 ||
    fail "$label: terraform show did not print a JSON plan object"
  incomplete=$(jq -r 'if .complete == true then empty else "complete=\(.complete)" end' <<<"$plan_json") ||
    fail "$label: could not read the saved plan"
  [ -z "$incomplete" ] || fail "$label: the plan is not complete ($incomplete); full plan above"
  bad=$(jq -r "$recorded_credentials_jq"'
      ([.resource_changes[]? | select(.change.actions != ["no-op"] and (recorded_credentials | not))
        | "\(.address): \(.change.actions | join(","))"] +
       [(.output_changes // {}) | to_entries[] | select(.value.actions != ["no-op"])
        | "output \(.key): \(.value.actions | join(","))"])
      | .[]' <<<"$plan_json") || fail "$label: could not read the saved plan"
  accepted=$(jq -r "$recorded_credentials_jq"'
      .resource_changes[]? | select(.change.actions != ["no-op"] and recorded_credentials) | .address
    ' <<<"$plan_json") || fail "$label: could not read the saved plan"
  while IFS= read -r address; do
    [ -n "$address" ] || continue
    printf 'accepted: %s records credentials (documented)\n' "$address"
  done <<<"$accepted"
  if [ -n "$bad" ]; then
    fail "$label: plan is not empty after import; it changes:
$bad
(full plan above)"
  fi
  while IFS=$'\t' read -r _ address id; do
    [ -n "$address" ] || continue
    jq -e --arg a "$address" --arg id "$id" \
      'any(.resource_changes[]?; .address == $a and .change.importing.id == $id)' \
      <<<"$plan_json" >/dev/null || fail "$label: the plan did not import $address with ID $id"
  done <<<"$resources"
}

# expect_clean_import_plan <label> <state-file> <resources> plans against a state copy from which
# the imported addresses were removed, with their import blocks in the configuration.
# <resources> holds the "<type>\t<address>\t<id>" lines the blocks were written from. The run
# fails unless the plan changes nothing but the imports. `-detailed-exitcode` cannot decide this:
# a plan that only imports exits 2 even when the imported state matches the configuration exactly
# ("Plan: N to import, 0 to add, 0 to change, 0 to destroy"). So the saved plan's JSON is judged
# instead by judge_import_plan_json: every resource change is a no-op except an imported
# anyscale_cloud recording configured credentials (the only accepted exception), every output
# change is a no-op, and every expected address was imported with its recorded ID.
# A plan error (exit 1) or any other outcome fails with the full plan text.
expect_clean_import_plan() {
  local label=$1 plan_state=$2 resources=$3 rc=0 plan_json
  terraform plan -input=false -lock=false -no-color -state="$plan_state" -out="$import_plan" \
    >"$import_plan_log" 2>&1 || rc=$?
  cat "$import_plan_log"
  if [ "$rc" -ne 0 ] && [ "$rc" -ne 2 ]; then
    fail "$label: plan errored (exit $rc; full plan output above)"
  fi
  plan_json=$(terraform show -json "$import_plan") || fail "$label: could not read the saved plan"
  judge_import_plan_json "$label" "$plan_json" "$resources"
}
# END import-plan helpers

# expect_empty_plan <label> <state-file> fails unless `terraform plan` reports no changes.
# -detailed-exitcode returns 0 for an empty plan, 2 for a non-empty one, 1 for an error.
expect_empty_plan() {
  local rc=0
  terraform plan -detailed-exitcode -input=false -lock=false -state="$2" || rc=$?
  case "$rc" in
    0) ;;
    2) fail "$1: plan is not empty (see the plan above)" ;;
    *) fail "$1: plan errored (exit $rc)" ;;
  esac
}

api_base_url() {
  local v
  for v in ANYSCALE_API_URL ANYSCALE_API_HOST ANYSCALE_HOST; do
    if [ -n "${!v:-}" ]; then
      printf '%s' "${!v%/}"
      return
    fi
  done
  printf 'https://console.anyscale.com'
}

# api_token prints the Anyscale token without echoing it anywhere else.
api_token() {
  if [ -n "${ANYSCALE_CLI_TOKEN:-}" ]; then
    printf '%s' "$ANYSCALE_CLI_TOKEN"
    return
  fi
  local creds="$HOME/.anyscale/credentials.json"
  [ -r "$creds" ] || fail "no ANYSCALE_CLI_TOKEN and no $creds"
  jq -er '.cli_token // .token' "$creds" || fail "no token in $creds"
}

# cloud_http_status prints the HTTP status of GET /api/v2/clouds/<id>. The token goes to
# curl on stdin as a config line, never on the command line.
cloud_http_status() {
  printf 'header = "Authorization: Bearer %s"\n' "$token" |
    curl -sS -o /dev/null -w '%{http_code}' -K - "$(api_base_url)/api/v2/clouds/$1"
}

# Resolved up front so a missing token fails before any infrastructure exists.
token=$(api_token) || exit 1
[ -n "$token" ] || fail "empty Anyscale token"
# Pin the resolved token for the provider too. Terraform resolves its own credentials later,
# after `cd`, so a relative HOME or an edited profile or credentials file could otherwise put
# the provider on a different organization than this script's cloud checks.
export ANYSCALE_CLI_TOKEN="$token"

# cloud_listed <id> reports whether the cloud appears on any page of GET /api/v2/clouds.
cloud_listed() {
  local page="" url body
  while :; do
    url="$(api_base_url)/api/v2/clouds/?count=50${page:+&paging_token=$page}"
    body=$(printf 'header = "Authorization: Bearer %s"\n' "$token" | curl -sS --fail -K - "$url") ||
      fail "listing clouds failed"
    if jq -e --arg id "$1" 'any(.results[]; .id == $id)' <<<"$body" >/dev/null; then
      return 0
    fi
    page=$(jq -r '.metadata.next_paging_token // empty' <<<"$body")
    [ -n "$page" ] || return 1
  done
}

cd "$example_dir"

step "init"
terraform init -input=false -upgrade=false >/dev/null || fail "init failed"

apply_started=1
step "apply"
terraform apply -auto-approve -input=false -state="$state" || fail "apply failed"

if [ -n "${SCENARIO_SECOND_APPLY_VARS:-}" ]; then
  for pair in $SCENARIO_SECOND_APPLY_VARS; do
    case "$pair" in
      *=*) export "TF_VAR_${pair%%=*}=${pair#*=}" ;;
      *) fail "SCENARIO_SECOND_APPLY_VARS entry is not <variable>=<value>: $pair" ;;
    esac
  done
  step "second apply ($SCENARIO_SECOND_APPLY_VARS)"
  terraform apply -auto-approve -input=false -state="$state" || fail "second apply failed"
fi

step "plan after apply must be empty"
expect_empty_plan "plan after apply" "$state"

# Every managed anyscale_cloud and anyscale_cloud_resource, at any module depth, as
# "<type>\t<address>\t<import id>", clouds first so each cloud resource imports after its cloud.
# An address or ID holding a control character is rejected here, before the TSV: a trailing
# newline would be stripped by the command substitution and a tab trimmed by `read`, so a later
# check would never see it.
# Walks modules only (child_modules), never resource values, which can hold keys named
# "resources" themselves.
anyscale_resources=$(terraform show -json "$state" | jq -r '
  [.values.root_module | recurse(.child_modules[]?) | .resources[]?
   | select(.mode == "managed" and (.type == "anyscale_cloud" or .type == "anyscale_cloud_resource"))]
  | sort_by(.type)
  | .[]
  | (if .type == "anyscale_cloud"
        and ([.values.aws_config, .values.gcp_config, .values.kubernetes_config]
             | all(. == null or . == []))
     then "\(.values.id):empty" else .values.id end) as $import_id
  | if ([.address, $import_id] | any(explode | any(. < 32 or . == 127)))
    then error("address or import ID holds a control character: \(.address | @json)")
    else "\(.type)\t\(.address)\t\($import_id)" end') || fail "could not list anyscale resources in state"
if [ "${SCENARIO_NO_CLOUD:-0}" = "1" ]; then
  [ -z "$anyscale_resources" ] || fail "SCENARIO_NO_CLOUD=1, but the state holds a cloud: $anyscale_resources"
  step "destroy (no cloud in this scenario: import round-trip and cloud check skipped)"
  terraform destroy -auto-approve -input=false -state="$state" || fail "destroy failed"
  destroyed=1
  step "PASS"
  exit 0
fi
[ -n "$anyscale_resources" ] || fail "state holds no anyscale_cloud or anyscale_cloud_resource"

cloud_ids=$(printf '%s\n' "$anyscale_resources" | awk -F'\t' '$1 == "anyscale_cloud" { sub(/:empty$/, "", $3); print $3 }')

# The round-trip edits a copy, so a failed import cannot drop a cloud from the state that
# destroy and cleanup use.
import_state="$state.import" # removed again by the EXIT trap
cp "$state" "$import_state"

step "import round-trip: remove from a copy of the state"
while IFS=$'\t' read -r _ address _; do
  terraform state rm -state="$import_state" "$address" </dev/null || fail "state rm $address failed"
done <<<"$anyscale_resources"

step "import round-trip: import through import blocks, then plan"
[ ! -e "$imports_tf" ] || fail "$imports_tf already exists; the scenario would not own it"
imports_tf_ours=1
write_imports_tf "$imports_tf" <<<"$anyscale_resources"
cat "$imports_tf"
expect_clean_import_plan "plan after import" "$import_state" "$anyscale_resources"
# The later steps must see only the scenario's own configuration again.
rm -f "$imports_tf"
imports_tf_ours=0

step "destroy"
terraform destroy -auto-approve -input=false -state="$state" || fail "destroy failed"
destroyed=1

step "clouds must be gone"
gone_timeout=${SCENARIO_GONE_TIMEOUT:-120}
for id in $cloud_ids; do
  waited=0
  while :; do
    code=$(cloud_http_status "$id") || fail "cloud $id: GET failed"
    if [ "$code" = "404" ]; then
      echo "cloud $id: gone (GET 404 after ${waited}s)"
      break
    fi
    if [ "$code" = "403" ] && ! cloud_listed "$id"; then
      echo "cloud $id: gone (GET 403, absent from every page of the cloud list, after ${waited}s)"
      printf 'header = "Authorization: Bearer %s"\n' "$token" |
        curl -sS -K - "$(api_base_url)/api/v2/clouds/$id" | sed 's/^/  403 body: /'
      echo
      break
    fi
    [ "$waited" -lt "$gone_timeout" ] ||
      fail "cloud $id still exists ${gone_timeout}s after destroy (GET answers HTTP $code)"
    sleep 10
    waited=$((waited + 10))
  done
done

step "PASS"
