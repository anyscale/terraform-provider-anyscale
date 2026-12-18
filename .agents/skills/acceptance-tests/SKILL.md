---
name: acceptance-tests
description: >-
  Acceptance-test rules for this repo: proving a test fails without the fix,
  naming tests so a CI shard picks them up, the two-test shape import-recovery
  fixes need, sweepers, and test-cloud selection. Use when writing or debugging
  a test in internal/acctest/, when a test passes with the bug present, or when
  a new test does not seem to run in CI.
---

# Acceptance tests

Unit tests for schema validation and model conversions; acceptance tests via `resource.Test`.

## Test strength and CI execution

- **Prove a mutation-proof test.** Temporarily introduce the regression, confirm the test FAILS,
  then revert (byte-diff clean). Code review alone doesn't establish that a test protects anything.
- **Match the CI shard name regex or the test silently never runs.** `.github/workflows/ci.yml`
  shards acceptance tests: `acctest-data` runs `^TestAcc[A-Za-z]+DataSource`, `acctest-resource`
  runs `^TestAcc[A-Za-z]+Resource`, and `acctest-container-image` takes the real image builds out of
  it (`^TestAccContainerImage(Build|Registry)Resource`, the `CONTAINER_IMAGE_ACCTESTS` variable).
  A non-matching name neither runs nor fails. Confirm new tests genuinely RUN (not SKIP) by reading
  the shard's job log, not the green checkmark. Changing a shard means changing
  `acctest-fork-pr.yml` and `.github/scripts/release-acctest-gate.sh` with it.
- **Naming corollaries.** An Ephemeral Resource's acceptance test runs through `resource.Test` (via
  `echoprovider`), so its name must still end in `Resource` (e.g. `TestAccFooEphemeralResource`, not
  `TestAccEphemeralFoo`). An Action has no acceptance-test tooling in `terraform-plugin-testing` at
  all — only a mocked Go unit test is possible, so it must **not** carry the `TestAcc` prefix.
- **Import-recovery fixes need TWO tests — a Create→Import→re-apply→assert-no-op sequence cannot
  prove one.** An `ImportState` step without `ImportStatePersist: true` (the default) runs in a
  **throwaway working directory**; `terraform-plugin-testing`'s own doc comment on that field says the
  imported state "is discarded at the end of the test step that is verifying import behavior" (see the
  `importStatePersist` branch in `testStepNewImportState`, `helper/resource/testing_new_import_state.go`).
  A later step therefore plans against whatever **Create** left, never against what import recovered —
  it cannot catch an import-recovery bug however its comment reads. This repo carries the empirical
  disproof: a deliberately broken build with `regionSemanticEqualPlanModifier` removed still passed
  that three-step form (see the header of `resource_cloud_import_object_storage_region_acc_test.go`).
  Use instead:
  - **Test A — what import actually recovered.** Assert inside the import step via `ImportStateCheck`,
    which runs in the same throwaway directory and so sees the real imported values. Add
    `ImportStateVerify: true` where a byte-compare is meaningful; a legitimate divergence goes in
    `ImportStateVerifyIgnore` **and** gets an explicit `ImportStateCheck` assertion, never a silent
    exclusion. A cold-import-only test cannot use `ImportStateVerify` at all — there is no prior state.
  - **Test B — planning against the recovered shape.** Two sequential `Config`-only steps (no import),
    which *do* carry state forward, reconstructing the state shape import would produce (e.g. a field
    omitted, then declared) and asserting the plan action on the second. This proves "no spurious
    replace."
  - `ImportStatePersist: true` is not a drop-in fix: `terraform import` refuses an address already
    managed in that working directory (`Error: Resource already managed by Terraform`). It works only
    for a genuinely cold import — import as the first step, resource pre-seeded out of band — as in
    `TestAccComputeConfigResource_ImportRecoversWriteOnlyFields_RealAPI`.
  - The three-step form still proves something real but lesser: that Create's own state survives a
    same-config re-apply. Keep such tests if useful, but label them refresh/plan stability, never
    import coverage.
- **A fixture that cannot represent the failure cannot detect it.** The mock/backend MUST return the
  derived field the fix concerns: the v0.15.2 `mount_targets` import test passed only because its mock
  omitted `mount_targets` entirely — that omission is exactly why the bug shipped green.

Named fixtures and the deletion rules for live tests (shared protected fixtures and child records,
never deleting what your run did not create, the run tag on live compute) are safety rules kept in
CLAUDE.md, "Live-test safety".

## Scenario targets and their cleanup

The scenario targets - the ones that run `.github/scripts/scenario-test.sh`, meaning
`make test-primary*` and the per-example `make test-*` targets - are the smoke tests CLAUDE.md
pre-approves. `test-azure-aks-basic` is the exception: it still needs
`ANYSCALE_TEST_AZURE_APPROVED=1` and the maintainer's approval.

The script's header lists the five checks a run must pass: apply succeeds, a plan right after apply
is empty, an import round-trip changes nothing (check 3), destroy succeeds, and every cloud the run
created is gone (check 5). A target that sets `SCENARIO_NO_CLOUD=1` targets an existing cloud
instead of creating one, so checks 3 and 5 are skipped. The script gives each run its own state file
and installs a `trap cleanup EXIT` before its first step, so a failed step or ctrl-C still destroys
whatever that state holds, removes the `imports.tf` the run wrote, and prints a
`CLEANUP DESTROY FAILED` line with the state path when the destroy itself fails. What it cannot
cover: a killed process runs no trap, and a failed cleanup destroy needs a person to follow up
(`make sweep-dry-run`, then the state path the line names).

Two targets, `test-container-image-compute-config` and `test-role-binding-workflow`, set
`SCENARIO_NO_CLOUD=1` and work on an existing cloud, which may be the STATIC fixture. What they
create is throwaway-named child records that the `EXIT` trap removes, which CLAUDE.md's "Child
records are allowed" covers. `test-role-binding-workflow` changes real people's access if
`team_member_emails` or `direct_member_email` is set: leave both empty (their defaults), or use only
the dedicated test user fixture (`ANYSCALE_TEST_USER_EMAIL` and `ANYSCALE_TEST_ORG_NAME`, CLAUDE.md
"User fixtures and approvals").

## Real-infra test gates and user fixtures

No workflow sets these, so the tests they gate never run in CI; run them by hand (each test's header
comment gives the exact command). They skip cleanly when unset.

- `ANYSCALE_TEST_REAL_INFRA=1` — gates tests that create real cloud infrastructure
  (`SkipIfNoRealInfra`).
- `ANYSCALE_TEST_AWS_ACCOUNT_ID` and `ANYSCALE_TEST_AWS_REGION` — the AWS account (12 digits, never
  committed) and region for the real-infra tests that create their own AWS resources
  (`TestAccSystemClusterResource_RealInfraAWSVMCloud`). They skip when either is unset and refuse to
  run when the credentials belong to another account. They also need `ANYSCALE_TEST_ORG_NAME` and
  skip without it. Run them with `-timeout 180m` and credentials with at least 3 hours left.
- `ANYSCALE_TEST_ORG_MODE` — the test org's declared access mode, `legacy` (default when unset) or
  `converted`. Tests that need one mode skip in the other; a test that hits the other mode's 409
  fails with the value to set. CI reads the repository variable of the same name. Set it to match
  the org you run against, or real-API runs fail loudly by design.
`ANYSCALE_TEST_AZURE_APPROVED`, `ANYSCALE_TEST_USER_EMAIL`, `ANYSCALE_TEST_ORG_MUTATION` and the
user-fixture account rules are safety controls kept in CLAUDE.md, "Live-test safety".

## Test cloud selection

Tests resolve a cloud at runtime with no manual setup. Optional overrides:

- `ANYSCALE_TEST_CLOUD_ID` — pin by ID (validated to exist)
- `ANYSCALE_TEST_CLOUD_NAME` — pin by name (must resolve uniquely)

Otherwise: fall back to the pinned default cloud **name** `tfp-test-aws-useast1-STATIC` (a
manually-created known-good fixture) resolved to an ID at runtime, then auto-discovery
(`tf-acc-*`-style prefix), then ephemeral creation. The default lives in the resolver, not a wrapper
script, so local runs, agents, and CI behave identically.

By NAME, not ID, deliberately: the cloud's ID is never committed to this repo. Do not "simplify"
this by hardcoding the ID.

Cleanup: ephemeral clouds are destroyed by default; `ANYSCALE_TEST_KEEP=1` keeps one and prints its
ID/name (never tokens).

`ANYSCALE_TEST_IAM_MAPPING_CLOUD_ID` and `ANYSCALE_TEST_SYSTEM_CLUSTER_CLOUD_ID` are not overrides:
each names a dedicated cloud for tests that change it for good (the iam_mapping tests rewrite its IAM
mapping; the system_cluster test enables its system cluster, which Delete never disables). They skip
when unset and refuse the STATIC fixture. Deliberately separate from `ANYSCALE_TEST_CLOUD_ID`, which
pins every test's cloud.

## Naming and sweepers

- All test-created resources MUST use `acctest.UniqueName(t, slug)` → `tfacc-<slug>-<rand>` in Go
  tests. The scenario targets name theirs `tfacc-<example>-<suffix>` from the Makefile's
  `SCENARIO_SUFFIX`. Both carry the swept `tfacc-` prefix. Never hardcode literal names; concurrent
  CI runs collide. Legacy `tf-test-`/`tfprovider-` prefixes are still swept for compatibility but
  must not be used in new code.
- Sweepers in `internal/acctest/sweeper_*.go` delete resources matching a sweepable prefix that are
  older than `ANYSCALE_SWEEP_MIN_AGE` (default 2h) — the age guard reduces the risk of racing live tests but does not
  rule it out. A daily job (`.github/workflows/sweep.yml`) runs `make sweep` at 03:00 UTC against the test org.
- **New resource type that creates real backend state → add
  `internal/acctest/sweeper_<type>_test.go`** following `sweeper_project_test.go`. If it lives under
  a cloud, add it to the cloud sweeper's `Dependencies` so it sweeps first.
- Example-based targets wrap apply/destroy in a bash EXIT trap, so destroy fires on apply failure or
  ctrl-C. If you still suspect a leak, run `make sweep-dry-run`.
