#!/usr/bin/env bash
# Tests the import-plan helpers extracted from scenario-test.sh.
#
# The helpers live between the "import-plan helpers" markers in
# scenario-test.sh. This script extracts that block and runs it against a
# built-in-provider configuration with the same shape as the EFS mount-target
# count that broke aws-vm-full's import step: a data source whose for_each is
# an empty set, and a resource count derived from it. A fixture state holds
# the resource that is already in state; import blocks bring back the three
# mount targets, so no apply and no state rm are needed.
#
# Asserts:
#   - a clean import of 3 instances passes, with a plan of
#     "3 to import, 0 to add, 0 to change, 0 to destroy";
#   - an import ID that differs from the expected one fails the judge;
#   - a plan that changes anything fails the judge;
#   - the judge accepts a recorded-credentials update on an imported
#     anyscale_cloud, refuses variations of it, and never prints the
#     configured credential value.
#
# Requires Terraform >= 1.15 and jq. Nothing is downloaded: the configuration
# uses only the built-in terraform provider.
set -euo pipefail

ROOT="$(cd "$(dirname "$0")/../.." && pwd)"
SCENARIO="$ROOT/.github/scripts/scenario-test.sh"

if ! command -v jq >/dev/null 2>&1; then
  echo "scenario-import_test: jq is required" >&2
  exit 2
fi
if ! command -v terraform >/dev/null 2>&1; then
  echo "scenario-import_test: terraform is required" >&2
  exit 2
fi

WORK="$(mktemp -d)"
trap 'rm -rf "$WORK"' EXIT

sed -n '/^# BEGIN import-plan helpers$/,/^# END import-plan helpers$/p' "$SCENARIO" >"$WORK/helpers.sh"
for fn in write_imports_tf expect_clean_import_plan; do
  if ! grep -q "^${fn}()" "$WORK/helpers.sh"; then
    echo "scenario-import_test: could not extract $fn from scenario-test.sh" >&2
    exit 2
  fi
done

mkdir -p "$WORK/example"
cat >"$WORK/example/main.tf" <<'EOF'
# Same shape as the upstream module: a data source whose for_each is an empty
# set, a count derived from it, and an importable resource beside it.
variable "existing" {
  type    = list(string)
  default = []
}
variable "public" {
  type    = list(string)
  default = ["a", "b", "c"]
}
resource "terraform_data" "cloud" {}

data "terraform_remote_state" "existing_subnets" {
  for_each = toset(var.existing)
  backend  = "local"
  config   = { path = each.value }
}
locals {
  grouped = { for sid, sub in data.terraform_remote_state.existing_subnets : sub.backend => sid... }
  first   = { for az, sids in local.grouped : az => sids[0] }
  n       = length(values(local.first))
  count   = local.n > 0 ? local.n : length(var.public)
}
resource "terraform_data" "mount_target" {
  count = local.count
}
EOF

# The state after the import step removed the three mount targets: only the
# cloud remains. The mount targets come back through the import blocks.
cat >"$WORK/example/fixture.tfstate" <<'EOF'
{
  "version": 4,
  "terraform_version": "1.17.3",
  "serial": 1,
  "lineage": "fixture",
  "outputs": {},
  "resources": [
    {
      "mode": "managed",
      "type": "terraform_data",
      "name": "cloud",
      "provider": "provider[\"terraform.io/builtin/terraform\"]",
      "instances": [
        {
          "schema_version": 0,
          "attributes": {
            "id": "cloud-1",
            "input": null,
            "output": null,
            "triggers_replace": null
          },
          "sensitive_attributes": []
        }
      ]
    }
  ]
}
EOF

# run_case <name> <imports-tsv> <expected-tsv>
# Runs the extracted helpers in a fresh copy of the example directory. The
# imports TSV drives write_imports_tf; the expected TSV is what the judge
# requires each import to carry. Prints the helper output and returns its exit
# status.
run_case() {
  local name=$1 imports=$2 expected=$3 dir="$WORK/$1" rc=0
  mkdir -p "$dir"
  cp "$WORK/example/main.tf" "$dir/main.tf"
  printf '%s\n' "${EXTRA_CONFIG:-}" >>"$dir/main.tf"
  cp "$WORK/example/fixture.tfstate" "$dir/fixture.tfstate"
  (
    cd "$dir"
    # scenario-test.sh defines these at top level; the extracted block uses them.
    # shellcheck disable=SC2329 # invoked by the extracted helpers
    fail() { printf '\nFAIL %s\n' "$*" >&2; exit 1; }
    # shellcheck disable=SC2034 # read by the extracted helpers
    import_plan="$dir/import.plan"
    # shellcheck disable=SC2034 # read by the extracted helpers
    import_plan_log="$dir/import.plan.log"
    # shellcheck source=/dev/null
    source "$WORK/helpers.sh"
    write_imports_tf "$dir/imports.tf" <<<"$imports"
    expect_clean_import_plan "$name" "$dir/fixture.tfstate" "$expected"
  ) >"$dir/output.log" 2>&1 || rc=$?
  cat "$dir/output.log"
  return "$rc"
}

expected=$'terraform_data\tterraform_data.mount_target[0]\tmt-0\nterraform_data\tterraform_data.mount_target[1]\tmt-1\nterraform_data\tterraform_data.mount_target[2]\tmt-2'
wrong=$'terraform_data\tterraform_data.mount_target[0]\tmt-0\nterraform_data\tterraform_data.mount_target[1]\tmt-1\nterraform_data\tterraform_data.mount_target[2]\tmt-99'

status=0
check() {
  local desc=$1 ok=$2
  if [ "$ok" -eq 1 ]; then
    printf 'PASS %s\n' "$desc"
  else
    printf 'FAIL %s\n' "$desc" >&2
    status=1
  fi
}

rc=0
out=$(run_case clean "$expected" "$expected") || rc=$?
ok=0
if [ "$rc" -eq 0 ] && grep -q 'Plan: 3 to import, 0 to add, 0 to change, 0 to destroy' <<<"$out"; then
  ok=1
fi
check "clean import of 3 instances passes" "$ok"

rc=0
out=$(run_case wrong-id "$wrong" "$expected") || rc=$?
ok=0
if [ "$rc" -ne 0 ] && grep -q 'did not import terraform_data.mount_target\[2\] with ID mt-2' <<<"$out"; then
  ok=1
fi
check "a wrong import ID fails the judge" "$ok"

rc=0
out=$(EXTRA_CONFIG='resource "terraform_data" "extra" {}' run_case extra-change "$expected" "$expected") || rc=$?
ok=0
if [ "$rc" -ne 0 ] && grep -q 'plan is not empty after import' <<<"$out"; then
  ok=1
fi
check "a plan that changes anything fails the judge" "$ok"

# Fixture JSON for judge_import_plan_json: an imported anyscale_cloud whose
# only change is recording configured credentials.
credential_value='SUPER-SECRET-CREDENTIAL-VALUE-123'
base_plan=$(jq -n --arg cred "$credential_value" '{
  complete: true,
  resource_changes: [{
    address: "anyscale_cloud.test",
    type: "anyscale_cloud",
    change: {
      actions: ["update"],
      importing: { id: "cld_x:empty" },
      before: { id: "cld_x", credentials: null, name: "c" },
      after: { id: "cld_x", credentials: $cred, name: "c" },
      after_unknown: { credentials: false, name: false }
    }
  }],
  output_changes: {}
}')

# judge_fixture <name> <plan-json> runs only the extracted judge on that JSON.
judge_fixture() {
  local name=$1 json=$2 dir="$WORK/judge-$1" rc=0
  mkdir -p "$dir"
  (
    # shellcheck disable=SC2329 # invoked by the extracted helpers
    fail() { printf '\nFAIL %s\n' "$*" >&2; exit 1; }
    # shellcheck source=/dev/null
    source "$WORK/helpers.sh"
    judge_import_plan_json "$name" "$json" ""
  ) >"$dir/output.log" 2>&1 || rc=$?
  cat "$dir/output.log"
  return "$rc"
}

rc=0
out=$(judge_fixture good "$base_plan") || rc=$?
ok=0
if [ "$rc" -eq 0 ] && grep -q 'accepted: anyscale_cloud.test records credentials (documented)' <<<"$out" &&
  ! grep -qF "$credential_value" <<<"$out"; then
  ok=1
fi
check "recorded credentials on an imported anyscale_cloud pass the judge" "$ok"

# check_judge_refusal <name> <description> <plan-json>
check_judge_refusal() {
  local name=$1 desc=$2 json=$3 rc=0 out ok=0
  out=$(judge_fixture "$name" "$json") || rc=$?
  if [ "$rc" -ne 0 ] && grep -q 'plan is not empty after import' <<<"$out" &&
    ! grep -qF "$credential_value" <<<"$out"; then
    ok=1
  fi
  check "$desc" "$ok"
}

check_judge_refusal before-set "credentials already set and different are refused" \
  "$(jq '.resource_changes[0].change.before.credentials = "old-secret"' <<<"$base_plan")"
check_judge_refusal second-attr "a second changed attribute is refused" \
  "$(jq '.resource_changes[0].change.after.name = "other"' <<<"$base_plan")"
check_judge_refusal something-unknown "any unknown value is refused" \
  "$(jq '.resource_changes[0].change.after_unknown.name = true' <<<"$base_plan")"
check_judge_refusal credentials-unknown "unknown credentials are refused" \
  "$(jq '.resource_changes[0].change.after.credentials = null | .resource_changes[0].change.after_unknown.credentials = true' <<<"$base_plan")"
check_judge_refusal credentials-empty "empty credentials are refused" \
  "$(jq '.resource_changes[0].change.after.credentials = ""' <<<"$base_plan")"
check_judge_refusal credentials-nonstring "non-string credentials are refused" \
  "$(jq '.resource_changes[0].change.after.credentials = 123' <<<"$base_plan")"
check_judge_refusal no-importing "a change without importing is refused" \
  "$(jq 'del(.resource_changes[0].change.importing)' <<<"$base_plan")"
check_judge_refusal replace "a replace is refused" \
  "$(jq '.resource_changes[0].change.actions = ["delete", "create"]' <<<"$base_plan")"
check_judge_refusal other-resource "another resource type is refused" \
  "$(jq '.resource_changes[0].type = "anyscale_cloud_resource"' <<<"$base_plan")"
check_judge_refusal before-not-object "a non-object before is refused" \
  "$(jq '.resource_changes[0].change.before = "not-an-object"' <<<"$base_plan")"
check_judge_refusal after-not-object "a non-object after is refused" \
  "$(jq '.resource_changes[0].change.after = "not-an-object"' <<<"$base_plan")"
check_judge_refusal output-change "a changed output is refused" \
  "$(jq '.output_changes.x = {actions: ["update"]}' <<<"$base_plan")"

if [ "$status" -ne 0 ]; then
  exit 1
fi
echo "all scenario-import tests passed"
