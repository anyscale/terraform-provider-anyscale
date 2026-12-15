# Deferred: cloud config blocks as nested attributes

**Status: designed, built on a branch, evidence gathered, deliberately not shipped.**

Nothing was wrong with the work. The trace done after the build showed that the change would make every
user rewrite every cloud configuration for almost no practitioner-visible gain, so it was parked. The
code and the proof that it works are kept so a later restart costs only the HCL rewrite.

## What it was

`anyscale_cloud` and `anyscale_cloud_resource` each declare six config groups as blocks: `aws_config`,
`gcp_config`, `azure_config`, `kubernetes_config`, `object_storage` and `file_storage`. The proposal
turned all 12 into `SingleNestedAttribute{Optional: true}`, with inner attributes unchanged:

```hcl
# before
object_storage {
  bucket_name = "anyscale-prod-bucket"
}

# after
object_storage = {
  bucket_name = "anyscale-prod-bucket"
}
```

A `dynamic "file_storage"` block would have become `file_storage = cond ? {...} : null`. The goal was to
let a later change make a group `Optional` + `Computed`, which framework blocks cannot be, so that an
import could fill a group the configuration leaves out without a plan diff. It would have been a
breaking change in a minor release (a new version of the provider would need every configuration edited).

## Evidence

**State carries over with no upgrader (draft PR #625, closed unmerged; head `61f24edcdf7dd607bdad9d8cb50e4fcfa0a38cc5`, still reachable at `refs/pull/625/head`).** A
`resource.Test` against the mock API created `anyscale_cloud_resource.object_storage` with the released
v0.46.0 (block syntax), then switched to a build with the attribute schema:

- The plan was empty with no replacement, at the same schema version. A null or object block in state
  is the same JSON as the same attribute.
- Bumping the schema version without an upgrader failed with "Unable to Upgrade Resource State".
- Block syntax against the attribute schema failed with "Unsupported block type" (the control showing the
  attribute schema was really in use).
- Import round trip held: a cold import recovered the values, and a two-step config sequence planned
  an in-place update rather than a replacement.

That spike covered one group (`anyscale_cloud_resource.object_storage`) in three tests; the other 11 were
not run there.

**The remaining cases, on the build commit `5d891a4c` (mock API, run at that commit; only these
tests were run, not the full suite):** all 11 pass.

- `TestAccCloudResource_BlockToAttribute{Present,Absent,DynamicToConditional,RemovalReleased,RemovalBuild,AWSVM,GCPVM,AzureK8S}`
  (`anyscale_cloud`) and `TestAccCloudResourceResource_BlockToAttribute{AWSVM,GCPVM,AzureK8S}`
  (`anyscale_cloud_resource`): a state created by v0.46.0 in block syntax plans empty under the attribute
  schema with no upgrader, for a present group, an absent group, `dynamic "file_storage"` rewritten as
  `file_storage = cond ? {...} : null`, and for each provider's full set of groups.
- Removal parity: planning the removal of a group gives `[update]` under v0.46.0 (block) and `[update]` under
  the build (attribute), logged by `RemovalReleased` and `RemovalBuild`.

**Import and removal plans at the build commit (mock API, Terraform 1.17.3, released v0.46.0 against a
scratch variant with `file_storage` `Optional`+`Computed`):**

| Run | Scenario | v0.46.0 / variant result |
|---|---|---|
| R1 | Import a cloud that has EFS into a configuration with no `file_storage`, then plan | v0.46.0: in-place update setting `file_storage` to null, no replacement, no warning |
| R2 | Same, on the variant | No changes: the group fills itself and the difference is hidden |
| R3 | Remove the `file_storage` lines from a managed cloud | v0.46.0: in-place update; the apply sends `"file_storage":null` to the cloud resource endpoint |
| R4 | Same, on the variant (omitting or `file_storage = null`) | No changes, and no request is sent |

## What was found

- **No realistic import fails today.** A group exists on a cloud only because it was asked for, so every
  group an import recovers is one a configuration would write anyway. Anyscale fills in values only
  *inside* a group that exists, and those inner slots (`file_storage.mount_targets`,
  `file_storage.mount_path`, `aws_config.memorydb_cluster_arn`, `aws_config.memorydb_cluster_endpoint`,
  `gcp_config.memorystore_endpoint`) are already `Optional`+`Computed`, so leaving them out already plans
  clean. See "Import round-trip safety" in `CLAUDE.md`.
- **Field-level drift already refreshes.** Read refreshes 13 in-place inner fields of a written group
  (`refreshInPlaceAttributes` in `internal/provider/cloud_inplace_update.go`); no attribute conversion is
  needed for that.
- **The one gain is narrow.** Adopting a cloud into a configuration that omits a group the cloud has gives
  a plan that says so (R1). That is a true statement, not a false positive, and writing the group
  (`file_storage { file_storage_id = "..." }`) plans clean today.
- **A self-filling group costs the delete-to-remove path.** With the group `Computed`, deleting
  `file_storage` from the configuration plans nothing (R4), so Terraform could no longer detach file storage
  from a cloud.

## Why parked

Without a group-level gain, the change would have every user edit every cloud configuration (`block {}`
to `block = {}`, and `dynamic` rewritten as a conditional) in exchange for nothing a practitioner sees,
and `dynamic` works today. It is a breaking change with no payoff, so it waits for one.

## Reopen trigger

Reopen if either becomes true:

- Anyscale starts creating a whole config group the user did not send, or a new group appears that is
  entirely Anyscale's output, so an import or refresh can no longer match a configuration that omits it.
- A real user reports a group that cannot be imported or removed cleanly.

If a Terraform plugin framework release lets a block be `Computed`, do not reopen this design: an omitted
group could then be filled with no HCL change, so reach the goal that way instead of converting.

## Where the code lives

- Build commit: `5d891a4c08a482ba3c053e48c72c6201fe41af4a`, kept reachable on the branch
  `archive/config-attributes-5d891a4c`.
- It converts all 12 groups, adds the unknown-object tests and the block-to-attribute upgrade tests, and
  rewrites the HCL in examples, guides and tests. The upgrade tests above pass at it. The branch is **not
  finished**: six mock acceptance tests
  still fail (five test configurations still in block syntax, plus
  `InPlaceUnknownObjectStorageEndpoint`, which expected an update and got a no-op), and the changelog
  fragment and a green full test run are missing.
- `timeouts` stays a block on both resources (it is a different primitive), so a restart converts six
  groups per resource, not every block.
- The spike is PR #625 (closed unmerged), head `61f24edcdf7dd607bdad9d8cb50e4fcfa0a38cc5`, reachable at `refs/pull/625/head`.
- If restarted: convert the groups, fix the six tests, keep schema versions unchanged (no upgrader
  is needed, per the evidence above), add a breaking-change changelog fragment and a short migration guide.
