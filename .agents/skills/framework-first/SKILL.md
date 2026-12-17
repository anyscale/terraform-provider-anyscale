---
name: framework-first
description: >-
  Prefer Terraform's native primitives over hand-rolled mechanisms. Use when
  designing or changing a resource, data source or ephemeral resource surface,
  deciding between an ephemeral resource, a write-only argument, an Action or
  a plan modifier, or sweeping an existing resource for a native replacement.
---

# Framework-first: prefer native primitives

Native primitives carry semantics Core and downstream tooling already understand; an ad-hoc
reimplementation copies the mechanism and loses the contract.

- **Ephemeral Resources** (TF 1.10+) — for API-returned secrets that must never reach state.
  `Sensitive` does **not** keep a value out of state; omit it or use an ephemeral resource.
  Adopted: `anyscale_service_credentials`.
- **Write-only arguments** (TF 1.11+) — for input secrets that shouldn't persist. Adding a new one
  is additive; converting an existing Sensitive-in-state argument is breaking. Not yet adopted.
- **Actions** (TF 1.14+) — for imperative side-effects outside declarative CRUD. Layer an Action on
  a resource; never bend CRUD to carry an imperative verb. Model 1:1 to real backend operations —
  no synthesized composite verbs. Framework GA-vs-preview status is genuinely ambiguous as of
  framework v1.19.0; re-check before relying on either label. `anyscale_system_cluster_terminate`
  was built and real-infra confirmed, then **deferred** rather than bump the floor to 1.14 — see
  `docs/deferred/actions-adoption/README.md`.
- **`timeouts{}` block** over an ad-hoc duration attribute (v0.19.0 precedent).
- **Plan modifiers / `Default` / state upgraders / validators** over imperative fix-ups in CRUD.

Supporting rules:

- **Only expose a surface with a real end-user consumption path.** Trace backend *and* CLI *and*
  public SDK *and* (if console-adjacent) the web UI — "the API returns it" is not enough.
  `workload_service_url_auth` was built and real-infra confirmed before this check found it was
  console-only cookie plumbing; removed before merge. Contrast `auth_token`, which the CLI prints as
  a ready-to-use `curl` command — that shipped.
- **Hand-write the version floor into the doc page.** `tfplugindocs` renders a compatibility badge
  only for write-only attributes — never for an Ephemeral Resource or Action. Put the floor (and,
  for an Action, its preview status) in the top-level `MarkdownDescription`.
- **Don't demo auto-triggering a destructive Action.** Show
  `terraform apply -invoke=action.<type>.<name>`, not a `lifecycle.action_trigger` block that wires
  it to another resource's lifecycle.
- **Extend tooling to fit a new primitive** rather than filing it under the nearest existing
  category — e.g. `tools/changelog-build/fragment.go` gained real `new-ephemeral-resource` and
  `new-action` types instead of misfiling an ephemeral resource as `new-resource`.
- **Sweep while you're there:** when touching a resource, check whether a hand-rolled timeout,
  imperative Update side-effect, Sensitive-in-state secret, or manual migration now has a native
  replacement, and migrate it under the same breaking-vs-additive and gate discipline.
