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
#   - an import ID that differs from the expected one fails the judge.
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

if [ "$status" -ne 0 ]; then
  exit 1
fi
echo "all scenario-import tests passed"
