---
name: import-round-trip
description: >-
  Keep terraform import a no-op plan when the backend derives a field from
  another input. Use when changing ImportState or a flatten* helper, adding a
  RequiresReplace attribute, investigating a plan that replaces a live cloud
  after import, or reporting import behavior.
---

# Import round-trip safety (backend-derived fields)

`terraform import` must yield a **no-op plan** for a realistic config, never destroy-and-recreate.
The recurring bug class: the backend auto-derives fields from a "source" input the user did supply
(`_populate_missing_derived_values`), persists them, and returns them on `GET`. When `ImportState`'s
`flatten*` helpers (`cloud_config_flatten.go` / `requiredImportConfigBlocks`) recover such a field
into a slot marked `RequiresReplace`, a config that set only the source input plans a **replacement
of the live cloud**: config-absent vs. state-present is a diff, and the attribute forces replace.

Known source→derived pairs on the cloud resources: `subnet_ids`→`zones`;
`file_storage_id`→`file_storage.mount_targets` and GCP `mount_path`;
`memorydb_cluster_name`→`memorydb_cluster_arn`+`memorydb_cluster_endpoint`;
`memorystore_instance_name`→`memorystore_endpoint`.

Per-field status changes, so check the schema and the "Import round-trip gaps" section in
`WORKBENCH.md` rather than trusting a status line here. As of `9dd5ecc` the derived slots that
absorb config-omission (`Optional+Computed`) are `mount_targets`, `mount_path`,
`memorydb_cluster_arn`, and `memorystore_endpoint`.

**`kubernetes_config.zones` was listed here as the one remaining exposed slot. It is not an instance
of this bug class — do not "fix" it.** The shape facts are true (`Optional` + `RequiresReplace`, no
`Computed`, on both `anyscale_cloud` and `anyscale_cloud_resource`, and `flattenKubernetesConfig`
does recover it at import). The *derivation* that makes that shape dangerous does not exist for it.
Traced on both halves, each with a positive control proving the search could match real code:

- Backend: `_populate_missing_derived_values`
  (`backend/server/api/base/resources/clouds_resource.py`) dispatches only on AWS and GCP and
  writes only `aws_config`/`gcp_config`. No server-side assignment to `kubernetes_config.zones`
  exists anywhere. (Control: `aws_config.zones = …` is found in `_populate_aws_values`, which it calls.)
- CLI: no client-side derivation of Kubernetes zones. (Control: the AWS subnet→AZ resolution in
  `get_availability_zones` and `prepare_cloudformation_template` in
  `frontend/cli/anyscale/util.py` is found.)
- Provider: K8S zones are sent only when the practitioner declares them
  (`expandKubernetesConfig` in `resource_cloud_resource.go`), and `stringListOrNull` maps an empty
  API list to **null**, so an undeclared value cannot come back as a phantom diff.

So a config that omits `zones` imports to null and plans clean, and one that sets them round-trips.
The genuinely exposed case is narrower and is not this bug class: importing a cloud created outside
Terraform *with* zones set, into a config that omits them — ordinary unwritten-config drift, which
`plan` shows before you apply. Changing the attribute would be a schema change on a
`RequiresReplace` attribute in exchange for nothing.

The `subnet_ids`→`zones` pair listed above is misfiled for the adjacent reason: the backend really
does derive it, but on `aws_config`, and the provider models **no** `zones` attribute there.

**Treat the derived-field import bug class as closed.** Re-open it only for a *new* source→derived
pair, verified on both halves.

**The adjacent question — list *order* sensitivity — is also settled, and negative.** Terraform lists
are order-sensitive, so a recovered `RequiresReplace` list whose element order differed from config
would force replacement on import. It does not happen: the backend preserves order end to end, and
nothing sorts. `security_group_ids` → `aws_security_groups`, `firewall_policy_names` →
`gcp_firewall_policy_ids`, and the GCP subnet list → `gcp_subnet_ids` are all
`mapped_column(PSQL_JSONB(), ...)` fields (`aws_security_groups` and `gcp_subnet_ids` on `CloudResourceModel`,
`gcp_firewall_policy_ids` and `gcp_subnet_ids` on `CloudResourceGCPModel`, all in
`server/database/models/models.py`), and JSON
array element order is preserved by definition — that part is documented, undisputed PostgreSQL
behavior, so it is asserted rather than re-tested. Writes go through `list(...)`
(`transform_cloud_resource_model_to_cloud_resource_record` in `cloud_resources_dao.py`) and protobuf
`repeated`/`extend()` (`update_or_create_cloud_resource` in the same file); the read helper
`optional_sqlalchemy_json_to_optional_list_of_strings` (`server/util.py`) returns `list(obj)`
with no sort. A controlled search found **no** sorting applied to any of these lists (control: a
`sorted(` call *is* found in `validate_and_filter_resource_tags` in `resource_tags_dao.py`, so the pattern matches real code).
`kubernetes_config.zones` is immune for the stronger reason above — the backend never writes it at
all. Corroborating: the backend's own drift check compares
`resource.security_group_ids == record.aws_security_groups` (`validate_aws_cloud_resource_proto_values` in
`cloud_resources_dao.py`), a Python
list equality that is itself order-sensitive, so unstable order would break the control plane before
it broke us.

**Before recovering any field in `flatten*`, ask: does the backend derive it from another input, and
is the attribute `RequiresReplace`?** If yes, choose a fix — and **check block-vs-attribute first,
because it decides which fixes exist:**

- **Leave it null (don't recover)** — for an optional/auxiliary field a valid config may omit.
  Non-breaking; null matches a config that omits it.
- **Model it `Computed`** — for a pure backend-derived output whose slot is an **Attribute**: it
  recovers the real value *and* absorbs config-omission without a diff. But framework **Blocks
  (`ListNestedBlock`/`SingleNestedBlock`/`SetNestedBlock`) cannot be `Computed` at all** — only
  Attributes can. Making a Block `Computed`-capable means converting it to a
  `ListNestedAttribute`, a **breaking HCL change** (`block { ... }` → `block = [{ ... }]`). There is
  no in-between.

Two constraints on every fix:

- **Recover only in `ImportState`, never in `Read`/Create.** The config blocks (`aws_config`,
  `gcp_config`, `kubernetes_config`, `object_storage`, `file_storage`) are deliberately not
  Read-refreshed; populating one outside `ImportState` triggers "provider produced inconsistent
  result after apply" (the C12 regression). Consequence: a recovered value is a frozen import-time
  snapshot — later backend changes won't reach state and won't surface in `plan`.
- **An `ImportState`-only fix does not self-heal existing state.** State imported under a buggy
  version keeps the bad value; neither upgrading nor `apply -refresh-only` corrects it. Affected
  users must re-import (`terraform state rm`, then `terraform import`). Ship every such fix with
  that migration note (precedents: `anyscale_project` collaborators, `anyscale_cloud`
  `mount_targets`).
