#!/usr/bin/env bash
# Table-driven tests for .github/scripts/scenario-test.sh.
#
# Drives the script with a fake `terraform` on PATH that logs each invocation,
# the directory it ran in, whether ANYSCALE_CLI_TOKEN matched the expected
# dummy token (never the value), whether imports.tf existed at that moment and
# the state file the call targeted, and exits nonzero at the configured steps.
# A `mktemp` wrapper records each temporary file, and the fake writes the saved
# plan and state backup before the import plan fails, so the trap's cleanup can
# be checked on every platform. Covers the credential refusals, token resolution
# and export, and the EXIT trap's cleanup conditions, including a successful run
# and a run that fails after writing its own imports.tf. No real cloud, API or
# terraform is called.
#
#   bash .github/scripts/scenario-test_test.sh
#   SCENARIO_TEST_SCRIPT=/path/to/mutated.sh bash .github/scripts/scenario-test_test.sh
#
# The second form runs the same table against another copy of the script, which
# is how the mutation proofs in the PR are produced.
set -uo pipefail

ROOT="$(cd "$(dirname "$0")/../.." && pwd)"
SCRIPT="${SCENARIO_TEST_SCRIPT:-$ROOT/.github/scripts/scenario-test.sh}"

WORK="$(mktemp -d)"
trap 'rm -rf "$WORK"' EXIT

# Dummy values only; neither is ever printed, by this test or the fake terraform.
TOKEN="dummy-token-for-scenario-test"
WRONG_TOKEN="dummy-other-token"

PROVIDER="$WORK/provider/anyscale-provider"
mkdir -p "$WORK/provider"
printf '#!/usr/bin/env bash\nexit 99\n' > "$PROVIDER"
chmod +x "$PROVIDER"

FAKEBIN="$WORK/fakebin"
mkdir -p "$FAKEBIN"
cat > "$FAKEBIN/terraform" <<'EOF'
#!/usr/bin/env bash
set -u
if [ -z "${ANYSCALE_CLI_TOKEN:-}" ]; then
  token_check=unset
elif [ -n "${FAKE_EXPECTED_TOKEN:-}" ] && [ "$ANYSCALE_CLI_TOKEN" = "$FAKE_EXPECTED_TOKEN" ]; then
  token_check=match
else
  token_check=mismatch
fi
if [ -e "$PWD/imports.tf" ]; then
  imports_tf=present
else
  imports_tf=absent
fi
state_target=""
out_plan=""
last_arg=""
for arg in "$@"; do
  case "$arg" in
    -state=*) state_target=${arg#-state=} ;;
    -out=*) out_plan=${arg#-out=} ;;
  esac
  last_arg=$arg
done
if [ -z "$state_target" ]; then
  if [ "${1:-}" = "show" ]; then
    state_target=$last_arg
  else
    state_target=none
  fi
fi
printf 'cmd=%s cwd=%s token-check=%s imports-tf=%s state=%s\n' \
  "${1:-}" "$PWD" "$token_check" "$imports_tf" "$state_target" >> "$FAKE_TERRAFORM_LOG"
if [ "${1:-}" = "show" ] && [ -n "${FAKE_TERRAFORM_SHOW_FILE:-}" ]; then
  cat "$FAKE_TERRAFORM_SHOW_FILE"
fi
if [ -n "$out_plan" ]; then
  printf 'saved plan\n' > "$out_plan"
  printf 'state backup\n' > "${state_target}.backup"
fi
for fail_cmd in ${FAKE_TERRAFORM_FAIL_ON:-init}; do
  [ "${1:-}" = "$fail_cmd" ] && exit 1
done
if [ -n "${FAKE_TERRAFORM_FAIL_ARGS_CONTAINS:-}" ] &&
  [[ "$*" == *"$FAKE_TERRAFORM_FAIL_ARGS_CONTAINS"* ]]; then
  exit 1
fi
exit 0
EOF
chmod +x "$FAKEBIN/terraform"

# BSD mktemp ignores TMPDIR without a template, so record the real path the
# script creates instead of assuming a directory.
REAL_MKTEMP="$(command -v mktemp)"
cat > "$FAKEBIN/mktemp" <<EOF
#!/usr/bin/env bash
set -u
out=\$("$REAL_MKTEMP" "\$@") || exit \$?
printf '%s\n' "\$out" >> "\${FAKE_MKTEMP_LOG:?}"
printf '%s\n' "\$out"
EOF
chmod +x "$FAKEBIN/mktemp"

write_credentials() { # <home dir> <token>
  mkdir -p "$1/.anyscale"
  printf '{"cli_token": "%s"}\n' "$2" > "$1/.anyscale/credentials.json"
}

# Cases: each setup_<name> sets the expectations and any per-case files.
CASES=(
  refuse_with_config_yaml
  refuse_with_profile_env
  token_with_config_yaml
  token_from_credentials_json
  token_relative_home
  trap_no_credentials
  trap_init_fails
  trap_apply_fails
  trap_apply_fails_empty_state
  trap_failed_cleanup_destroy_reported
  trap_keeps_foreign_imports_tf
  run_succeeds_no_cloud
  trap_removes_own_imports_tf_before_destroy
)

setup_refuse_with_config_yaml() {
  mkdir -p "$c_home_arg/.anyscale"
  printf 'profiles:\n  prod:\n    environment: aws-production\n' > "$c_home_arg/.anyscale/config.yaml"
  c_want_rc=2
  c_want_mktemp=0
  c_want_out="scenario-test.sh: refusing to run without ANYSCALE_CLI_TOKEN.
Unset ANYSCALE_PROFILE and export ANYSCALE_CLI_TOKEN"
}

setup_refuse_with_profile_env() {
  c_profile_env="mock"
  c_want_rc=2
  c_want_mktemp=0
  c_want_out="scenario-test.sh: refusing to run without ANYSCALE_CLI_TOKEN.
Unset ANYSCALE_PROFILE and export ANYSCALE_CLI_TOKEN"
}

setup_token_with_config_yaml() {
  mkdir -p "$c_home_arg/.anyscale"
  printf 'profiles:\n  prod:\n    environment: aws-production\n' > "$c_home_arg/.anyscale/config.yaml"
  # A credentials.json holding another token must not win over the environment.
  write_credentials "$c_home_arg" "$WRONG_TOKEN"
  c_token_env="$TOKEN"
  c_want_rc=1
  c_want_out="==> [example] init
FAIL [example] init failed"
  c_want_cmds="init"
}

setup_token_from_credentials_json() {
  write_credentials "$c_home_arg" "$TOKEN"
  c_want_rc=1
  c_want_out="==> [example] init
FAIL [example] init failed"
  c_want_cmds="init"
}

setup_token_relative_home() {
  c_launch="$c_dir/relroot"
  mkdir -p "$c_launch"
  write_credentials "$c_launch" "$TOKEN"
  c_home_arg="."
  # After `cd`, HOME=. would point here; the exported token must still win.
  mkdir -p "$c_example/.anyscale"
  printf 'profiles:\n  decoy:\n    environment: aws-production\ndefault_profile: decoy\n' > "$c_example/.anyscale/config.yaml"
  write_credentials "$c_example" "$WRONG_TOKEN"
  c_want_rc=1
  c_want_out="==> [example] init
FAIL [example] init failed"
  c_want_cmds="init"
}

setup_trap_no_credentials() {
  c_want_rc=1
  c_want_out="FAIL [example] no ANYSCALE_CLI_TOKEN and no"
}

setup_trap_init_fails() {
  write_credentials "$c_home_arg" "$TOKEN"
  c_fail_on="init"
  c_want_rc=1
  c_want_out="==> [example] init
FAIL [example] init failed"
  c_want_cmds="init"
}

setup_trap_apply_fails() {
  write_credentials "$c_home_arg" "$TOKEN"
  c_fail_on="apply"
  c_want_rc=1
  c_want_out="==> [example] apply
FAIL [example] apply failed
cleanup: destroying after a failed step"
  c_want_cmds="init apply destroy"
}

setup_trap_apply_fails_empty_state() {
  write_credentials "$c_home_arg" "$TOKEN"
  c_fail_on="apply"
  c_state_initial=""
  c_want_rc=1
  c_want_out="==> [example] apply
FAIL [example] apply failed"
  c_want_cmds="init apply"
}

setup_trap_failed_cleanup_destroy_reported() {
  write_credentials "$c_home_arg" "$TOKEN"
  c_fail_on="apply destroy"
  c_want_rc=1
  c_want_out="==> [example] apply
FAIL [example] apply failed
cleanup: destroying after a failed step
CLEANUP DESTROY FAILED"
  c_want_cmds="init apply destroy"
}

setup_trap_keeps_foreign_imports_tf() {
  write_credentials "$c_home_arg" "$TOKEN"
  c_fail_on="apply"
  c_imports_tf_sentinel="imports from an earlier run"
  printf '%s\n' "$c_imports_tf_sentinel" > "$c_example/imports.tf"
  c_want_rc=1
  c_want_out="FAIL [example] apply failed
cleanup: destroying after a failed step"
  c_want_cmds="init apply destroy"
  c_presence_default="present"
}

setup_run_succeeds_no_cloud() {
  write_credentials "$c_home_arg" "$TOKEN"
  c_fail_on="never"
  c_no_cloud="1"
  c_show_file="$c_dir/show.json"
  printf '{"values":{"root_module":{"resources":[]}}}\n' > "$c_show_file"
  c_want_rc=0
  c_want_out="==> [example] destroy (no cloud in this scenario: import round-trip and cloud check skipped)
==> [example] PASS"
  c_want_cmds="init apply plan show destroy"
}

setup_trap_removes_own_imports_tf_before_destroy() {
  write_credentials "$c_home_arg" "$TOKEN"
  c_fail_on="never"
  c_fail_args="-out="
  c_show_file="$c_dir/show.json"
  cat > "$c_show_file" <<'JSON'
{"values":{"root_module":{"resources":[{"mode":"managed","type":"anyscale_cloud","address":"anyscale_cloud.example","values":{"id":"cloud_123","aws_config":null,"gcp_config":null,"kubernetes_config":null}}]}}}
JSON
  c_want_rc=1
  c_want_out="import round-trip: import through import blocks, then plan
FAIL [example] plan after import: plan errored (exit 1; full plan output above)
cleanup: destroying after a failed step"
  c_want_cmds="init apply plan show state plan destroy"
  # The plan that fails after writing imports.tf sees it; the cleanup destroy must not.
  c_want_presence_list="absent
absent
absent
absent
absent
present
absent"
  # apply, plan after apply, show and cleanup destroy target the real state;
  # state rm and the import plan target the copy.
  c_want_state_list="none
$c_state
$c_state
$c_state
$c_state.import
$c_state.import
$c_state"
}

pass=0
fail=0
failures=()
issue() { # $1 = case, $2 = message
  fail=$((fail + 1))
  failures+=("$1: $2")
  printf 'FAIL  %s: %s\n' "$1" "$2"
}

echo "script:      $SCRIPT"
echo

for name in "${CASES[@]}"; do
  c_dir="$WORK/$name"
  mkdir -p "$c_dir/home" "$c_dir/example" "$c_dir/tmp" "$c_dir/state.d"
  c_launch="$c_dir"
  c_example="$(cd "$c_dir/example" && pwd -P)"
  c_state="$(cd "$c_dir/state.d" && pwd -P)/terraform.tfstate"
  c_tmp="$(cd "$c_dir/tmp" && pwd -P)"
  c_home_arg="$c_dir/home"
  c_log="$c_dir/terraform.log"
  : > "$c_log"
  c_mktemp_log="$c_dir/mktemp.log"
  : > "$c_mktemp_log"
  c_out="$c_dir/output"
  c_want_mktemp=1
  c_token_env=""
  c_profile_env=""
  c_fail_on="init"
  c_fail_args=""
  c_show_file=""
  c_no_cloud="0"
  c_state_initial="dummy-state-from-earlier-run"
  c_imports_tf_sentinel=""
  c_presence_default="absent"
  c_want_presence_list=""
  c_want_state_list=""
  c_want_rc=1
  c_want_out=""
  c_want_cmds=""

  "setup_$name"
  printf '%s' "$c_state_initial" > "$c_state"

  rc=0
  (cd "$c_launch" && env -i \
    PATH="$FAKEBIN:$PATH" \
    HOME="$c_home_arg" \
    TMPDIR="$c_tmp" \
    FAKE_TERRAFORM_LOG="$c_log" \
    FAKE_MKTEMP_LOG="$c_mktemp_log" \
    FAKE_EXPECTED_TOKEN="$TOKEN" \
    FAKE_TERRAFORM_FAIL_ON="$c_fail_on" \
    FAKE_TERRAFORM_FAIL_ARGS_CONTAINS="$c_fail_args" \
    FAKE_TERRAFORM_SHOW_FILE="$c_show_file" \
    SCENARIO_NO_CLOUD="$c_no_cloud" \
    ANYSCALE_CLI_TOKEN="$c_token_env" \
    ANYSCALE_PROFILE="$c_profile_env" \
    bash "$SCRIPT" "$PROVIDER" "$c_example" "$c_state") >"$c_out" 2>&1 || rc=$?

  out="$(cat "$c_out")"
  log="$(cat "$c_log")"
  before=$fail

  if [ "$rc" -ne "$c_want_rc" ]; then
    issue "$name" "exit code $rc, want $c_want_rc"
    printf '        output:\n%s\n' "$out"
  fi

  while IFS= read -r want; do
    [ -n "$want" ] || continue
    if ! grep -qF -- "$want" "$c_out"; then
      issue "$name" "output missing: $want"
      printf '        output:\n%s\n' "$out"
    fi
  done <<< "$c_want_out"

  want_lines=0
  for cmd in $c_want_cmds; do
    want_lines=$((want_lines + 1))
    if [ -n "$c_want_presence_list" ]; then
      presence_expected="$(sed -n "${want_lines}p" <<< "$c_want_presence_list")"
    else
      presence_expected="$c_presence_default"
    fi
    if [ -n "$c_want_state_list" ]; then
      state_expected="$(sed -n "${want_lines}p" <<< "$c_want_state_list")"
    else
      case "$cmd" in
        init) state_expected="none" ;;
        state) state_expected="$c_state.import" ;;
        *) state_expected="$c_state" ;;
      esac
    fi
    want_line="cmd=$cmd cwd=$c_example token-check=match imports-tf=$presence_expected state=$state_expected"
    got_line="$(sed -n "${want_lines}p" "$c_log" 2>/dev/null || true)"
    if [ "$got_line" != "$want_line" ]; then
      issue "$name" "terraform call $want_lines: got [$got_line], want [$want_line]"
      printf '        terraform log:\n%s\n' "$log"
    fi
  done
  got_lines="$(wc -l < "$c_log" | tr -d ' ')"
  if [ "$got_lines" -ne "$want_lines" ]; then
    issue "$name" "$got_lines terraform call(s), want $want_lines"
    printf '        terraform log:\n%s\n' "$log"
  fi

  # The trap must remove every temporary file the run created.
  built="$(wc -l < "$c_mktemp_log" | tr -d ' ')"
  if [ "$built" -ne "$c_want_mktemp" ]; then
    issue "$name" "created $built temporary file(s), want $c_want_mktemp"
  fi
  while IFS= read -r tmpfile; do
    [ -n "$tmpfile" ] || continue
    if [ -e "$tmpfile" ]; then
      issue "$name" "temporary file left behind: $tmpfile"
    fi
  done < "$c_mktemp_log"

  # The earlier run's state must be untouched by a run that failed before cleaning up,
  # and a foreign imports.tf must never be removed.
  now_state="$(cat "$c_state" 2>/dev/null || true)"
  if [ "$now_state" != "$c_state_initial" ]; then
    issue "$name" "state file changed"
  fi
  if [ -n "$c_imports_tf_sentinel" ]; then
    now_imports="$(cat "$c_example/imports.tf" 2>/dev/null || true)"
    if [ "$now_imports" != "$c_imports_tf_sentinel" ]; then
      issue "$name" "pre-existing imports.tf was removed or changed"
    fi
  elif [ -e "$c_example/imports.tf" ]; then
    issue "$name" "imports.tf left behind"
  fi
  for f in "$c_state.import" "$c_state.import.plan" "$c_state.import.plan.log" \
    "$c_state.import".*backup; do
    [ -e "$f" ] || continue
    issue "$name" "left behind: $f"
  done

  # A token must never reach output or a log.
  if grep -qF -e "$TOKEN" -e "$WRONG_TOKEN" "$c_out" "$c_log" 2>/dev/null; then
    issue "$name" "token value printed in output or terraform log"
  fi

  if [ "$fail" -eq "$before" ]; then
    pass=$((pass + 1))
    printf 'PASS  %s\n' "$name"
  fi
done

echo
echo "passed: $pass  failed: $fail"
if [ "$fail" -ne 0 ]; then
  printf 'failures:\n'
  for f in "${failures[@]}"; do
    printf '  - %s\n' "$f"
  done
  exit 1
fi
