# Claude Instructions – Terraform Provider Dev

## Purpose

Go-based Terraform Provider for managing Anyscale resources via the Anyscale API v2, built on
`terraform-plugin-framework`. Aim for idiomatic provider code, stable schemas and state ↔ API
mappings, and generated Registry-compatible docs.

---

## Always follow

- **Never print, log, or commit tokens** — including snippets from credentials files. In examples
  use `$ANYSCALE_CLI_TOKEN` and placeholders.
- **Never put agent/shard names in anything that lands in the repo** — no `tfp-architect`,
  `tfp-forge`, `tfp-assayer`, `tfp-scribe`, `tfp-shipwright`, no `crystl/<shard>` branch names. Not in
  source comments, not in commit messages, not in committed docs. Who found a bug is internal process
  detail that means nothing to a reader and dates badly. Inline comments are the worst case — they
  ship with the code. Keep the reasoning, drop the attribution.
  - **Commit messages are not private.** This repo sets `squash_merge_commit_message =
    COMMIT_MESSAGES`, so GitHub concatenates *every* commit message into the squash body on merge (a
    60-commit PR produced a 1,583-line body on `main` carrying 15 agent references — verified at
    `f1b80f7`). If a name slips through, hand-edit the squash body in the GitHub merge dialog — no
    history rewrite needed.
  - **When scrubbing, match the names specifically — never a bare `tfp-` pattern.** The real test
    fixture is `tfp-test-aws-useast1-STATIC`; scrubbing that string breaks the acctest resolver, the
    sweep-target org guard, and CI's success path. Use
    `tfp-(architect|forge|assayer|scribe|shipwright)`.
- **Never cite product-monorepo commits or PRs in anything that lands in the repo** — not in code
  comments, commit messages, PR titles or descriptions, changelog fragments, or committed docs. A
  product hash means nothing to a reader without monorepo access, can't be checked from this repo,
  and dates badly. State the API behavior relied on, and cite the backend by symbol
  (`require_resource_manage_iam_permission` in `role_bindings_service.py`), never by line number:
  an unanchored line cite rots silently. Commit messages reach `main` through the squash body
  exactly as the "Commit messages are not private" sub-bullet above describes.
- **Be succinct.** Lead with the finding or decision; put only enough evidence under it to check the
  claim. Cut restatement of what the reader knows, recaps of your own prior messages, and narration
  of process. Applies to agent-to-agent messages as much as replies to the user — in a multi-agent
  session the volume compounds and a long message costs every teammate who reads it. Length is not
  thoroughness; an unread finding protects nobody.
- **This repo is the only place files may be created or edited.**
- The product monorepo `~/projects/anyscale/product` is **read-only reference**: read it to
  understand API surface/models; never edit, commit, build, test or run tooling there; never propose
  changes to it. One exception: the agent AGENTS.md names may update the checkout (`git fetch`/
  `git pull --ff-only`) so traces and the API intake tool read current code. Nobody else changes it.
- **Trace both halves of the backend.** API code lives in
  `~/projects/anyscale/product/backend/server/api`; the CLI at
  `~/projects/anyscale/product/frontend/cli/anyscale` (`commands/`, `controllers/`). Behavior is
  often split — the CLI may resolve/derive values client-side before calling the API (e.g.
  `anyscale cloud register` resolves the EFS mount-target IP via boto3 unless
  `--skip-verifications`), while the control plane derives them server-side otherwise. Tracing only
  the backend and concluding "the control plane does X" is how this repo has been wrong before.
- **Multi-agent quest commits:** as a Crystl shard you have standing authorization to commit your
  own approved work to your own local `crystl/<shard-name>` branch without re-asking (granted
  2026-07-22). That covers a local commit only — pushing, merging to `main`/an integration branch,
  and opening the PR stay with the shard assigned that task, and merging is the user's call after CI
  is green. A teammate's sign-off does not authorize a commit. Normal git safety still applies: no
  force-push, no `reset --hard`, no skipping hooks, stage specific files rather than `git add -A`.

---

## Repo layout

- `main.go` — entrypoint using `providerserver.Serve`
- `internal/provider/provider.go` — `Metadata`, `Schema`, `Configure`, `Resources`,
  `DataSources`, `EphemeralResources`
- `internal/provider/resource_*.go`, `data_source_*.go` — one resource/data source per file
- `internal/provider/api_helpers.go` — shared request/parse helpers
- `internal/acctest/` — acceptance tests and sweepers
- `templates/` — `tfplugindocs` sources: `index.md.tmpl` (registry landing page), `guides/*.md`
- `docs/` — generated, never hand-edit · `examples/` — runnable Terraform configs

---

## Commands (Makefile is canonical)

```bash
make build            # build binary where dev_overrides expects it
make install          # build + print expected local binary location
make test             # unit tests
make test-compile     # verify tests compile without running them
make testacc          # acceptance tests (real API calls, needs credentials)
make testacc-cover    # acceptance tests with coverage
make fmt lint         # format / lint
make check            # fmt + vet + lint + test-compile
make ci               # deps + check + test
make docs             # regenerate docs from schema + templates/
make docs-validate
make validate-examples  # terraform fmt + tflint + validate across examples/
make sweep            # delete leaked test resources
make sweep-dry-run    # log what would be deleted
pre-commit run --all-files
```

### Local testing with dev_overrides

`~/.terraformrc` points Terraform at the locally built binary.

- **`terraform init` cannot install this provider** — it is not in the public registry, and
  dev_overrides substitutes your local build. Don't expect init to touch `anyscale/anyscale`.
- **Init only skips it safely on Terraform >= 1.15.0.** Earlier versions still query the registry
  for a dev-overridden provider with no registry presence and hard-fail, contradicting
  dev_overrides' own warning text. At >= 1.15 init is safe and sometimes necessary to run for
  unrelated reasons (locking another provider, fetching modules) — it installs every other provider
  normally and reports the overridden one as "not installed as part of init." This is why
  `ci.yml`/`scheduled-acctest.yml` pin the latest stable (currently `1.17.1`); see the comment on ci.yml's Setup Terraform step.
- Rebuild (`make build`) before every `terraform plan`/`apply`. The commands below are the
  maintainer's local loop; agents run the `make test-*` scenario targets instead.

```bash
make build
cd examples/aws-vm-basic/ && terraform plan && terraform apply   # no init needed
```

---

## Coding conventions

Code, schema, state-mapping and published-doc conventions → skill `provider-conventions` (load
before editing `internal/provider/` or a schema `MarkdownDescription`).

### Authentication

Resolution order, used by the provider **and** acceptance tests:

1. `token` argument on the provider block
2. `profile` argument, then `ANYSCALE_PROFILE`
3. `ANYSCALE_CLI_TOKEN`
4. the nearest `.anyscale/profile` pin, only when `~/.anyscale/config.yaml` defines a profile
5. `default_profile` in `~/.anyscale/config.yaml`, same condition
6. `~/.anyscale/credentials.json` (Anyscale CLI format, from `anyscale login`)

Combining `profile` or `ANYSCALE_PROFILE` with `token` or `ANYSCALE_CLI_TOKEN` is an error.
Resolution is centralized in `resolveCredentials` / `resolveProfile`
(`internal/provider/client.go`, `internal/provider/profile.go`), which acceptance tests call too.
Initialize one shared API client, and attach it to both `resp.ResourceData` and
`resp.DataSourceData`.

### Connection-level identity → singleton data source

Values invariant across every resource a given provider/token sees (organization identity, other
connection-level metadata) belong in a zero-argument "current X" data source, **not** mirrored as an
attribute on individual resources. Precedents: `anyscale_user` and `anyscale_organization`, both
from `GET /api/v2/userinfo`, both argument-free with no plural variant.

Gotcha: `userinfo` types `organizations` as a *list*, but the handler always returns exactly one
element (the token-scoped org). Trace the real handler, not the model's type, before assuming a
field can hold more than one value.

### Compatibility

- Terraform **>= 1.10** — the floor set by Ephemeral Resources (`anyscale_service_credentials`),
  currently the highest real requirement. Re-verify against actually-adopted primitives before
  citing this number elsewhere.
- The `terraform-plugin-framework` version currently in `go.mod`.
- **Two distinct numbers — don't conflate them.** 1.10 is the *user-facing* floor (README, docs). CI
  and the local dev loop need **>= 1.15** purely for the dev_overrides `init` behavior above; a
  Registry user never hits that path, so the CI pin is not the provider's floor. `sweep.yml`
  deliberately stays at 1.10.0 — it only calls the Anyscale API, never plan/apply.
- A native primitive raises the floor required *to use it*. Whether that moves the globally
  documented floor or stays a per-feature callout is a user decision — confirm the exact number
  against framework source/CHANGELOG, then ask.

---

## Framework-first: prefer native primitives

→ skill `framework-first` (Ephemeral Resources, write-only arguments, Actions, `timeouts{}`, plan
modifiers and state upgraders; load before adding or reshaping a resource or data source surface).

---

## Import round-trip safety (backend-derived fields)

→ skill `import-round-trip` (load before changing `ImportState` or a `flatten*` helper, or
reporting import behavior).

---

## Design Verification Policy: real-execution gate

At **design-confirmation** time — not just before shipping — get real logged confirmation for any
part of a design that depends on either gate. They catch different failure modes; neither
substitutes for the other.

- **Gate 1 — API response shape.** Whenever correctness depends on what an endpoint actually
  returns *in a specific scenario* (not merely that it exists). Default to a read-only call against
  the static test cloud; escalate to a real create+import only if read-only can't answer it.
- **Gate 2 — Framework/Core contract.** Whenever the design relies on specific plugin-framework or
  Core behavior for a plan modifier, schema shape, or state transition (e.g. whether a modifier may
  rewrite `resp.PlanValue` for a given attribute). Confirm with a real `resource.Test` plan/apply —
  framework source describes the mechanism without revealing every constraint Core enforces at plan
  time, and a unit test built on that source shares its blind spot.

"Done" means a logged request/response or real acceptance-test output cited in the design doc — not
"should behave like X" reasoning, and not a second source-trace restated as independent
verification. If correctness genuinely rests only on documented, undisputed behavior, say so
explicitly and skip the rest.

- **Carry the confirmed wire shape into the mocks.** A fixture returning something the real API
  would never send in that scenario can pass against a broken fix and prove nothing.
- This is separate from the **ship-time** gate (`make build`/`test`/`docs` green, changelog wording
  checked against the merged diff, real-infra end-to-end before tagging). Assign each gate as an
  explicit line item when scoping a design's test criteria.

---

## Testing

Unit tests for schema validation and model conversions; acceptance tests via `resource.Test`.

Test strength, CI shard names, fixtures, sweepers, cloud selection and the real-infra gate
variables → skill `acceptance-tests`.

### Live-test safety

Rules that protect the shared test org and real clouds. They stay in this file rather than in a
skill, which may not be loaded.

- **Never mutate a shared protected fixture.** For throwaway real-infra checks, stand up a
  dedicated narrowly-scoped IAM role (same policies, fresh trust policy, new `external_id`) and tear
  it down — don't touch the static cloud's own role, even temporarily.
  - **Child records are allowed.** A real-API check may create child records on a STATIC cloud
    (warm pools, compute configs, projects and similar API records) when each uses an
    `acctest.UniqueName` throwaway name, or a scenario target's run-unique `tfacc-…` name, and is
    cleaned up. Never change the cloud's own configuration, IAM role or trust policy, never delete
    or tear it down, and never leave anything behind: confirm cleanup afterwards and run
    `make sweep-dry-run`.

### Real infrastructure is pre-authorized

**Smoke tests are pre-approved.** A real-API smoke check of an example or feature, and the scenario
targets (`make test-primary` and its variants, plus each per-example target that runs
`.github/scripts/scenario-test.sh`, except `test-azure-aks-basic`), which run a real `terraform
apply` and `destroy` over `examples/`, may be run without asking. Real EKS and GKE clouds and
throwaway AWS and GCP VM clouds (and what they provision) may be created for acceptance and example
testing whenever a test needs one, on these conditions:

- Check credentials, cloud quotas, and `crystl status` / `crystl usage` before a run.
- Names come from `acctest.UniqueName`, or, for the scenario targets, their run-unique
  `tfacc-<example>-<suffix>` names, which the sweeper's `tfacc-` prefix covers.
- Everything is torn down within **24 hours**. The scenario targets' `EXIT` trap destroys after a
  failed step; skill `acceptance-tests` says what that trap does and does not cover.
- Log the AWS account or GCP project and the Anyscale cloud IDs on the workbench line, each with its
  teardown state. IDs only, never keys or tokens.
- Run `make sweep-dry-run` afterward.
- Never change the STATIC cloud's own configuration, IAM role or trust policy, and never touch
  anything you did not create.

Create real infrastructure only through `go test`, `make testacc`, the `make test-*` targets or the
API. A hand-typed `terraform apply` or `terraform destroy` stays denied. Real **AKS** infrastructure
is **not** pre-authorized: `ANYSCALE_TEST_AZURE_APPROVED` stays a maintainer decision, and so do
spending beyond this, org-wide state changes outside the `ANYSCALE_TEST_ORG_MUTATION` gate, and a
new kind of real infrastructure. Adding a new, permanent or costly resource class to a shared
example (say, a credentials check in kitchen-sink) is a design question the maintainer decides,
not a permission question.

The 24-hour rule is for local testing, not Buildkite. The static fixture clouds the Buildkite e2e
lane runs against (`tfp-test-<platform>-STATIC`, see `docs/decisions/e2e-coverage`) are long-lived
on purpose: never tear one down, and never change its own configuration, IAM role or trust policy.
Throwaway child records are the one exception (see "Child records are allowed" above). What a
Buildkite run creates for itself is still cleaned up by that run.

### User fixtures and approvals

The other gate variables are in skill `acceptance-tests`; these change a real account or org, so
they are listed here.

- `ANYSCALE_TEST_AZURE_APPROVED=1` — required by `make test-azure-aks-basic`, which otherwise
  refuses to start. Real AKS infrastructure is not pre-authorized; set it only once the user
  approves an Azure run.
- `ANYSCALE_TEST_USER_EMAIL` — an existing accepted org member dedicated to testing: not an owner,
  not the token's own identity, with no clouds assigned. Used by the organization_user_role and
  cloud_access real-infra tests, which change that member's real org and cloud roles.
- `ANYSCALE_TEST_ORG_NAME` — mandatory whenever `ANYSCALE_TEST_USER_EMAIL` is set: the org the token
  must authenticate against, so a role-changing test never runs in an inherited org.
- `ANYSCALE_TEST_ORG_MUTATION=1` — gates real-API tests that change org-wide state (default cloud,
  scheduler config, organization_user); requires `ANYSCALE_TEST_ORG_NAME`. Each snapshots the value
  and restores it in cleanup (`skipUnlessOrgMutation`).

Never commit the AWS account ID or the default cloud's ID to this repo: the account's 12 digits stay
out of it, and tests resolve the default cloud by name deliberately — do not "simplify" that by
hardcoding the ID. The user fixture's literal address is never committed either: use a real
disposable plus-alias in an inbox you control (`you+tfprovidertest@yourdomain.com`), never a
colleague's account or any identity whose role you can't afford to have changed.

### Deleting and sweeping

- **Never delete or terminate a resource your run did not create.** The test org is shared with CI
  and every other run, so a recent `tfacc-*` record is most likely someone's live test. Record the
  IDs your run creates and clean up only those; leaked records are the sweeper's job. Its 2h age
  guard reduces the risk of racing a live test but cannot rule it out: a test can run longer than 2h
  or keep using a record it created earlier.
- **Tests that create live compute name it with the run tag.** The real-API service tests use
  `UniqueName(t, RunTaggedSlug("<slug>"))`; CI sets `ANYSCALE_TEST_RUN_TAG` (`r<run id>a<attempt>`),
  and an `always()` step in `acctest-resource` terminates that run's services, so a cancelled run
  cannot leave them counting against the cloud's service quota. That step runs
  `-sweep-run=anyscale_service` with `ANYSCALE_SWEEP_NAME_CONTAINS=-<tag>-` and
  `ANYSCALE_SWEEP_MIN_AGE=0s`. The sweeper refuses a zero min age unless the filter is exactly one run tag (`-r<digits>a<digits>-`), and the filter
  outside the services sweeper. Never use either by hand against the shared org.

### Scenario tests (end-to-end apply/destroy over `examples/`)

```bash
make test-primary          # or: test-primary-aws / -gcp / -vm / -k8s
make test-aws-vm-basic     # test-aws-vm-full, test-aws-eks-basic
make test-gcp-vm-basic     # test-gcp-vm-full, test-gcp-gke-basic
```

These run real `terraform apply` **and** `destroy`, and they are pre-approved smoke tests under the
conditions and limits in "Real infrastructure is pre-authorized" above. Check credentials and cloud
quotas first.

---

## Policies

### Changelog

`changelog-gate` requires **either** a `.changelog/<PR#>.txt` fragment **or** the `skip-changelog`
label on every PR. Full policy and fragment format:
[CONTRIBUTING.md](CONTRIBUTING.md#changelog-fragments).

- Use `skip-changelog` when nothing requires a new provider version — CI/tooling, tests, internal
  docs, or examples-only edits **outside** `examples/resources/`, `examples/data-sources/`, and
  `examples/provider/`. Those three feed `tfplugindocs` and reach published doc pages, so changes
  there ARE provider-facing.
- Provider changes (schemas, resources/data sources, observable behavior, user-facing bug fixes)
  need a fragment; it folds into the next version bump at release time.
- Unsure? Add a fragment — that's the safe default.

### Release sign-off

Merging the changelog-finalization PR for version X (`chore: finalize CHANGELOG.md for vX`,
opened by `make changelog-release`) is the maintainer's sign-off to tag exactly vX and to open
the follow-up `latestReleasedProviderVersion` bump PR. No separate "tag X" confirmation is
needed. The release officer then runs `make tag VERSION=X` when all of these hold:

- the maintainer merged that PR, and its title names exactly X — show
  `gh pr view <n> --json mergedBy,state,title` in the session just before running `make tag`;
- main CI is completed and green on that merge commit, and `release-acctest-gate.sh` passes;
- `make tag` runs at the origin/main tip (it refuses otherwise).

This covers that one version only. A different version, a retag, a prerelease, or editing or
deleting a published release still needs the maintainer's direct message.

### Deprecation / migration guides

When a change deprecates or removes a user-facing attribute, resource, or data source, decide
whether it warrants a migration guide. If the architect and the hand agree under the standing
rule, that settles it (logged in DECISIONS.md); otherwise ask the user. A
breaking change alone doesn't imply one — the `cloud_deployment_id` → `cloud_resource_id` removal
(v0.13.0) intentionally skipped it, since there were no production users to migrate.

---

## Anyscale API reference

Endpoints, the `api/v2`-first rule, and the pagination and default traps when moving a call site off
`ext/v0` → skill `anyscale-api`.

<!-- crystl-cli:begin v2.334.0 -->
@AGENTS.md
<!-- crystl-cli:end -->
