# Changelog

All notable changes to this project will be documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.0.0/),
and this project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [0.52.1] - 2027-01-01

### Fixed

- resource/anyscale_cloud, resource/anyscale_cloud_resource: Destroying an AWS or GCP VM cloud could wait until `timeouts.delete` (default `30m`) and fail, because the provider asked Anyscale to tear down the cloud's service load balancers only once. If Anyscale set the load balancers back to running while the teardown was under way, nothing asked again. While it waits, the provider now repeats the teardown request about every minute, so the teardown can still finish; this covers `anyscale_cloud` and the primary `anyscale_cloud_resource`. Before removing a cloud, terminate any services still running in it: a running service keeps its load balancer up, and each repeat can interrupt its traffic. This does not make every teardown finish within `timeouts.delete`. If one times out, check that the cloud's control-plane identity (its IAM role or service account) still exists and has its permissions, then run the same Terraform command again with the same options.

## [0.52.0] - 2026-12-29

### Changed

- resource/anyscale_iam_organization_invitation: **`id` is now sensitive: a configuration whose root output uses it must add `sensitive = true` to that output, or plan now fails.** Plan output and `terraform show` show `(sensitive value)` in place of the ID. State and `terraform import` output still include it.

### Fixed

- resource/anyscale_cloud_access: Replacing a cloud's owner no longer leaves the cloud without one. New owners are now written before current owners are lowered. If the configuration declares an owner but none of the owners it declares could be confirmed as holding the role, members it declares with a lower role who are, or may be, owners keep their current role and are retried on the next apply. They are listed in `unmanaged_grants` with a warning, or in `ungranted_members` if they could not be looked up in the organization. A declared member whose email changes during an apply is no longer revoked under the old address. If two declared emails resolve to the same person during an apply, only one cloud role is written, an owner entry first, and the other email is listed in `ungranted_members`; project roles declared under either email are still attempted.
- resource/anyscale_cloud: When an organization conversion refuses a cloud setting, the "Cloud Setting Not Applied" warning now omits the API's retry advice, says to wait for the conversion to finish (or retry it in the migration wizard if it stopped) before planning again, and logs the refusal detail instead.
- resource/anyscale_cloud, resource/anyscale_cloud_resource: When `aws_config.external_id` is unset, the provider now sends the cloud ID. Before, creating a cloud or a cloud resource, or changing `aws_config` in place, could fail with a bare HTTP 500 when Anyscale had to look up zones, an EFS mount target or a MemoryDB cluster through a role that trusts the cloud ID.
- resource/anyscale_cloud: Importing with `cloud_id:empty` now records `is_empty_cloud = true`. Before, it was recorded as false when the cloud already had resources attached, so an output that uses it changed after import. A cloud already imported keeps its value until you import it again.
- resource/anyscale_cloud_access: Project roles now follow a member whose email address changes. Before, a project role removed in the same change that replaced the old address with the new one stayed in place, usually with nothing reported, and `unmanaged_grants` could list roles under the old address that were still declared. The apply now revokes such a role, unless it skips its revokes, as it does when a grant fails; a revoke that fails or is skipped is listed in `unmanaged_grants`. If the old address now belongs to someone else, that person's own project roles are no longer revoked because of roles recorded for the previous holder. This applies once Terraform has recorded the member's user ID, which the first apply on v0.51.0 or later does. Upgrading does not remove a role already left behind: if you have replaced a member's address, check that member's project roles in the Anyscale console against your configuration. To remove a leftover role with Terraform, add it under the new address and apply, then remove it and apply again.

### Security

- resource/anyscale_iam_organization_invitation, resource/anyscale_iam_organization_user: Invitation IDs are treated as secrets and no longer appear in provider logs or error messages from either resource. Logs captured with earlier versions can contain them, so remove them before sharing.

## [0.51.0] - 2026-12-28

### Added

- data-source/anyscale_organization: Add `uses_role_bindings`, which reports whether the organization has converted to role bindings, or null when that cannot be read.

### Changed

- resource/anyscale_cloud_access: In an organization converted to role bindings, a refresh now warns and keeps the last recorded members instead of failing every plan. Changes still fail at apply. Destroy now warns and removes the resource from Terraform state without revoking anyone's access.
- resource/anyscale_iam_organization_user: **Creating or recreating this resource now adopts a pending invitation that the token can find, and sends no email; to send a fresh one, cancel the existing invitation in the Anyscale console first.** The existing invitation, its link, and any roles or groups chosen for the person in the console are left unchanged, and destroying the resource leaves an adopted invitation standing. A still-pending invitation that Terraform sent or that you imported, or one that has since replaced it, is cancelled on destroy as before, so recreating the resource sends a new one. If the token cannot list pending invitations (HTTP 403), it warns and tries to send an invitation as before, unless the single sign-on check blocks sending; if sending succeeds, the link of any earlier invitation stops working. Any other lookup failure stops before sending.
- resource/anyscale_iam_organization_user: When refresh removes a person from state because it finds neither a member this token can see nor an invitation, it now warns that the next apply tries to invite them if the configuration still declares them. On destroy, the warning says whether the person is a member, was not found or not visible, or could not be checked, instead of claiming they left or still have access without proof. The already-a-member invitation error now says the token may not be able to see them and that no invitation was sent, and invitation IDs no longer appear in error messages. The import and destroy documentation is corrected to match.

### Fixed

- resource/anyscale_cloud_access: A declared member who has left the organization no longer stops an apply from revoking other members' access, unless no declared owner could be granted because each one left the organization and a pending revoke targets an owner or a member whose role could not be read. This applies once Terraform has recorded that member's user ID; if they left before you upgraded, delete their entry.

## [0.50.3] - 2026-12-23

### Fixed

- provider: Five example links in the Cloud Resources and Container Images guides led to a not-found page on the Terraform Registry; they now open the examples on GitHub. This release changes documentation only, with no change to how the provider behaves.

## [0.50.2] - 2026-12-23

### Changed

- provider: This release changes documentation, examples and the wording of some error messages, with no change to how resources behave.
- provider: The organization_user_workflow, organization user and invitation examples now use groups and role grants instead of the old collaborator access model. The deprecated access outputs were removed from the data source examples and kitchen-sink.
- provider: The VM cloud examples and Create a VM Cloud guides no longer set `auto_add_user`. A configuration that set `auto_add_user = true` and copies the new example will plan `true -> false`.
- resource/anyscale_iam_user_group: The page now documents that destroying the group deletes every role grant it holds, on any scope, including grants made outside Terraform.
- resource/anyscale_iam_user_group: The "Cannot Manage User Group" error now says that in a converted organization the token does not manage IAM on the group itself.
- resource/anyscale_project: The page now documents that destroying the project deletes its direct role grants, and that changing `name` or `cloud_id` replaces the project and deletes them too.
- provider: The RBAC guide is split into a main guide and a new guide, "RBAC: Migration and Deprecated Access", with corrected guidance on removing people, prerequisites, the conversion cutover and the deprecated access resources.
- provider: Resource page links, and the errors about converted, converting and unconverted organizations, now point to "RBAC: Migration and Deprecated Access".

## [0.50.1] - 2026-12-23

### Changed

- provider: This release changes documentation and examples only, with no change to provider behavior.
- provider: The RBAC guide now starts with prerequisite checks and a name-based model, and gives a complete first grant for an existing group on an existing project. It separates the optional baseline, and adds a role chooser, one-person and service-account examples, import by name, and a single diagnostics table.
- provider: The invitation and organization user pages and the user group data sources now describe converted organizations and built-in groups accurately. The published RBAC examples now use the recommended roles.

## [0.50.0] - 2026-12-22

### Added

- provider: When `~/.anyscale/config.yaml` defines profiles and no token or profile is set explicitly, the nearest `.anyscale/profile` file, found by searching upward from the directory Terraform runs in and skipping the home directory, now selects the profile it names, ahead of `default_profile`; before, it was an error, or it was silently ignored if the file started with a UTF-8 byte order mark. Such a file now takes effect, so check the profile it names before upgrading. Set `profile` or `ANYSCALE_PROFILE` to override it.

### Changed

- provider: Requests to the Anyscale API now send the `X-Anyscale-Client: Terraform` header, and the `User-Agent` starts with `Terraform/<core> ` before the provider version, for example `Terraform/1.17.3 terraform-provider-anyscale/0.49.0 (terraform-plugin-framework/1.19.0; terraform/1.17.3)`. A log filter matching the start of `User-Agent` against `terraform-provider-anyscale/` must now match `terraform-provider-anyscale/` anywhere in the value.
- provider: `ANYSCALE_CLI_TOKEN` now takes precedence over a `.anyscale/profile` file and over `~/.anyscale/config.yaml`; setting it together with a `default_profile` or an invalid `config.yaml` was an error before.

### Fixed

- provider: When the provider looks for a `.anyscale/profile` file (`~/.anyscale/config.yaml` defines profiles, and no token or profile is set explicitly), one that it cannot use now reports an error; before, most such files were silently ignored, so the provider could use the `default_profile` instead. This covers a file that is a symlink or in a symlinked `.anyscale` directory, is not a regular file, is larger than 256 bytes, is not UTF-8, or does not hold one valid profile name. A file that belongs to another user, or is in another user's `.anyscale` directory, is never read and reports an error. The provider now searches upward from the real path of the working directory, as the Anyscale CLI does, not from the path through a symlink.
- provider: Profile errors now say what selected the profile, and a token file whose `host` has no host name is rejected.
- provider: The RBAC guide names the three built-in deny roles and what they do, marks the organization-wide baseline as optional, states that `anyscale_iam_role_grant` is not authoritative and that plan does not show grants added elsewhere, and warns that importing an existing group and managing its members removes unlisted members, and says that deleting a group or deleting or replacing a project also deletes its role grants, including grants made outside Terraform.

## [0.49.0] - 2026-12-19

### Added

- provider: Requests to the Anyscale API now send a `User-Agent` naming the provider, plugin framework and Terraform versions, for example `terraform-provider-anyscale/0.49.0 (terraform-plugin-framework/1.19.0; terraform/1.17.3)`. The provider's own part carries versions only. Set `TF_APPEND_USER_AGENT` to append up to 256 bytes of your own text; it is sent with every request and may be recorded in Anyscale's logs, so use a non-sensitive label only.

### Changed

- provider: The RBAC guide now opens with a start-here roadmap and the role, principal, scope and binding model, adds six runnable access-pattern examples under examples/guides/rbac-access-patterns, and adds a section for organizations moving from the collaborator permission model.
- provider: Trim the compute config `flags`, `advanced_instance_config` and `memory` descriptions and link the guide from the nested flags fields; share one `service_observability_urls` text across the service resource and data sources, and shorten the provider `profile` description.
- provider: Add the runtime environment packages guide to the Guides list on the provider index page.
- provider: Six collection endpoints are now called at their canonical paths, which saves one round trip per call and per page. When `api_url` points at a reverse proxy that rewrites the `Host` header, these calls no longer fail with 401.
- provider: Reword the `api_url` description: the first non-empty of `api_url`, `ANYSCALE_API_URL`, `ANYSCALE_API_HOST` and `ANYSCALE_HOST` is used and must agree with a selected profile's host; otherwise the selected profile's host is used, otherwise the default console URL. An empty value counts as unset (no behavior change, docs only).
- provider: Point the `additional_resources` node attribute descriptions on the `anyscale_compute_config` resource and data source at the top-level `head_node` and `worker_nodes` schema instead of repeating the text.
- resource/anyscale_compute_config: `additional_resources[].flags` and `additional_resources[].advanced_instance_config` are compared as JSON, so a differently formatted but equivalent JSON string plans no change (including after import), and malformed, empty or non-object JSON is rejected at plan time.

### Fixed

- resource/anyscale_compute_config: Fail the apply with a parse error when `additional_resources[].advanced_instance_config` is empty or not a JSON object (previously dropped silently), and when `additional_resources[].flags` is an empty string (previously dropped) or JSON `null` (previously dropped, or crashed when `enable_cross_zone_scaling` was set); other malformed `flags` JSON already failed.
- resource/anyscale_compute_config: Creating or updating a compute config that names a warm pool created in the same apply no longer intermittently fails while the pool becomes available; the request retries briefly.

## [0.48.1] - 2026-12-18

### Changed

- provider: The kitchen-sink tour guide now covers `anyscale_warm_pool` and the `anyscale_scheduler_config` data source read, which stays off by default.
- provider: The `anyscale_service_credentials` example now shows a command that calls the service with the fetched token, passed through a provisioner's environment so the token is never stored.

## [0.48.0] - 2026-12-17

### Added

- provider: Add a `profile` argument, and the ANYSCALE_PROFILE environment variable, to authenticate with a named Anyscale CLI profile, which supplies both the API token and the API host it belongs to; `profile` cannot be combined with `token` or `ANYSCALE_CLI_TOKEN`, and a host setting that disagrees with the profile is an error.

### Changed

- provider: Published guide and Registry landing-page headings now use sentence case.

### Fixed

- resource/anyscale_organization_user_role: Keep the recorded `base_role` and `deny_roles` and warn when a converted organization reports no base role, instead of planning a diff and failing the next write or destroy.
- data-source/anyscale_iam_organization_user: Report `base_role` as null rather than an empty string for a member of an organization converted to role bindings.
- data-source/anyscale_iam_organization_users: Report each member's `base_role` as null rather than an empty string in an organization converted to role bindings.
- provider: Keep credentials out of API connection errors: a request URL's user name, password, query string and fragment no longer appear in the error shown when a request fails before Anyscale responds (it cannot connect, times out or is canceled).

## [0.47.1] - 2026-12-16

### Changed

- provider: Shorten the descriptions of the anyscale_scheduler_config, anyscale_warm_pool, anyscale_service, anyscale_container_image_registry and anyscale_system_cluster resources to the consequences a reader acts on, with no change in behavior.
- provider: Shortened the `anyscale_cloud_access`, `anyscale_organization_user_role`, `anyscale_cloud_iam_mapping` and `anyscale_organization_default_cloud` pages. The RBAC guide now covers what `anyscale_cloud_access` refuses and cannot see.
- provider: The access-control resource pages (`anyscale_cloud_access`, `anyscale_iam_role_grant`, `anyscale_iam_role_binding`, `anyscale_iam_user_group_members`, `anyscale_organization_user_role`, `anyscale_cloud_iam_mapping`, `anyscale_organization_default_cloud`, `anyscale_iam_organization_user` and `anyscale_iam_organization_invitation`) now open with whether the resource is authoritative, and state each never-combine rule once as a note. `anyscale_cloud_access` warns of the revoke with a danger callout and says to import and declare every member before the first apply. The RBAC guide now opens with which resource manages what.

### Fixed

- provider: The `anyscale_iam_organization_invitation` page no longer says to destroy an `anyscale_iam_organization_user` to remove a member, which never removes one. Remove members in the Anyscale console, or through your identity provider if the organization uses directory sync.

## [0.47.0] - 2026-12-16

### Breaking Changes

- resource/anyscale_system_cluster: `terraform destroy` now turns off and terminates the System Cluster, and waits until it has stopped; set `terminate_on_destroy = false` to keep the old behavior; after upgrading, the first plan shows `terminate_on_destroy` changing to `true` on each existing System Cluster, and until you apply it destroy leaves the cluster running as before.

### Added

- resource/anyscale_service: Add `traffic_policy` to split a version's traffic across the cloud resources it runs on, evenly (`EQUAL`) or by weight (`STATIC`). A `ROLLOUT` sends it, removing it resets the next version to an even split, and `IN_PLACE` rejects any change to it. Import reads it from the live version.

### Changed

- resource/anyscale_scheduler_config: The Anyscale Scheduler is generally available, so its page no longer labels it beta.
- data-source/anyscale_scheduler_config: The Anyscale Scheduler is generally available, so its page no longer labels it beta.
- resource/anyscale_cloud_iam_mapping: Simplify the `cloud_resource_id` description to say what it does now, without rename history.
- provider: Remove notes about behavior before v0.20 from the cloud, container image registry and compute config documentation.
- provider: Deprecation text on the RBAC access-model resources and data sources now names the unconverted organization and the deprecated access resources, and the related error messages use the same wording.
- provider: The README and the Registry landing page keep the beta label and now ask you to pin a version and read the changelog before upgrading, note that some API areas are not covered yet, and say how to report a problem.
- provider: The cloud-resources guide now says that on a cloud whose configuration declares its own `kubernetes_config`, `terraform apply -replace` alone clears an `is_k8s = false` mismatch.
- provider: Reword and shorten descriptions and page intros on the cloud, cloud resource, service, compute config, scheduler config, container image registry, warm pool, RBAC and project resources and data sources, the System Cluster resource and data source, and the anyscale_service_credentials ephemeral resource, with no change in behavior.
- provider: Add "When a grant or revoke is refused" to the RBAC guide, and "Leaving a section unset" and "Comparing `advanced_instance_config`" to the scheduler config guide, with no change in behavior.
- provider: Reword the `state` description on the anyscale_system_cluster resource to say Terraform reads it again on every plan and apply, and to name what can terminate the cluster (the console, the CLI, or an idle timeout Anyscale sets for the cloud), with no change in behavior.

### Fixed

- resource/anyscale_service: After importing a service, the first plan no longer shows `rollout_strategy` changing to `ROLLOUT`; state imported before this fix keeps the null value, and the next apply records the value without redeploying the service.

## [0.46.0] - 2026-12-15

### Breaking Changes

- resource/anyscale_cloud_resource: Creating a `K8S` resource on an `anyscale_cloud` created without `compute_stack = "K8S"` and still empty is now refused at apply; the plan shows no error. It was accepted before, which left a cloud reporting `K8S` but not registered as Kubernetes, breaking Kubernetes-only behavior such as its services' DNS names - and that cannot be changed afterwards. Set `compute_stack = "K8S"` on the parent, which replaces it, then apply again. An existing cloud is not re-checked: if the `anyscale_cloud` data source reports `compute_stack = "K8S"` with `is_k8s = false`, set the same on the parent and run `terraform apply -replace=anyscale_cloud.<name>`. That deletes and recreates the cloud and its cloud resources with new IDs.

### New Resources

- resource/anyscale_warm_pool: Manage a cloud's warm pools.

### Added

- resource/anyscale_compute_config: Add `warm_pool` to `head_node`, `worker_nodes` and the nodes of `additional_resources`, naming an `anyscale_warm_pool` in the same cloud for the node group's nodes to run on. The `anyscale_compute_config` data source reports it too.
- resource/anyscale_service: Add `ray_gcs_external_storage_config` (fault tolerance) and `tracing_config`, sent with every deploy and not read back. Unset on a `ROLLOUT`, Anyscale's default applies; an `IN_PLACE` deploy keeps what is running and refuses to add or change either. Use `ROLLOUT` for that.

### Changed

- resource/anyscale_cloud_iam_mapping: Shorter page description; no behavior change.
- resource/anyscale_scheduler_config: Shorter page descriptions for the resource and data source; no behavior change.
- resource/anyscale_cloud: Shorter subnet, file storage and Operator identity descriptions; the shared explanation moved to the cloud-resources guide. No behavior change.
- resource/anyscale_cloud_resource: Shorter subnet, file storage and Operator identity descriptions; the shared explanation moved to the cloud-resources guide. No behavior change.
- resource/anyscale_scheduler_config: The scheduler guide explains how to select a warm pool with a resource flavor on the `warm-pool` label.

### Fixed

- data-source/anyscale_cloud: A cloud name no longer resolves to a cloud in `DELETING` or `DELETED`, so a name that matches only such a cloud now reports no cloud found; a cloud in `CREATING` still resolves.
- resource/anyscale_cloud: A cloud name no longer resolves to a cloud in `DELETING` or `DELETED`, so create no longer adopts a cloud that is shutting down; until that cloud's deletion finishes, creating one with the same name fails with the API's "already exists" error. A cloud in `CREATING` still resolves.
- provider: The `cloud_name` filter shared by the compute config, project and service data sources no longer resolves to a cloud in `DELETING` or `DELETED`, and a name that matches only such a cloud now reports no cloud found; a cloud in `CREATING` still resolves.
- resource/anyscale_compute_config: A config whose deployment entries name cloud resources only by ID now applies, plans and imports instead of failing with an ambiguity error. If you import one whose primary is named only by ID and is not the cloud's default, set `cloud_resource` to that name to keep it.
- data-source/anyscale_compute_config: `cloud_resource` now reports the name for deployment entries that gave only a cloud resource ID, instead of null - or, with `additional_resources`, instead of an ambiguity error. A config without `additional_resources` keeps null for the cloud's default resource, and is null with a warning if that resource is gone or unreadable; with `additional_resources` those cases fail.
- data-source/anyscale_iam_user_group: Read `organization_role` from the group's organization role bindings in a converted organization, so the value is no longer stale after conversion and is `null` once every role is revoked. If the bindings cannot be read, the pre-conversion value is kept with a warning.
- resource/anyscale_service: Fix an in-place update failing with "non-ray-serve config has been altered" when the live version's `ray_gcs_external_storage_config` or `tracing_config` was set outside Terraform; an in-place update now keeps both.
- resource/anyscale_cloud: `cloud_resource_id` is now filled in on an empty parent cloud once its primary `anyscale_cloud_resource` exists, as its description says; it was null for the life of a multi-resource cloud. Anything that reads the attribute sees the value appear once, on the next plan or apply.
- resource/anyscale_cloud: Setting `file_storage.file_storage_id` or `file_storage.mount_targets` together with `file_storage.persistent_volume_claim` or `file_storage.csi_ephemeral_volume_driver` now fails before anything is created, instead of leaving a tainted cloud after a failed apply.
- resource/anyscale_cloud_resource: Setting `file_storage.file_storage_id` or `file_storage.mount_targets` together with `file_storage.persistent_volume_claim` or `file_storage.csi_ephemeral_volume_driver` now fails before any request is sent to Anyscale, instead of being rejected by Anyscale at apply.

## [0.45.0] - 2026-12-14

### Breaking Changes

- resource/anyscale_compute_config: Creating a config under a name that already exists in the cloud now fails instead of adopting the existing lineage; import the existing config's latest version, edit it and apply to publish the next version, or choose a new name. See the new "Compute Config: Adopting an Existing Name" guide.

### Added

- resource/anyscale_runtime_env_package: Add optional `project_id`, sent on upload and refresh so the package is stored under the project folder on clouds whose bucket is organized by project.

### Changed

- provider: The services guide now states what a `ROLLOUT` resets: traffic policy, tracing and fault tolerance go back to Anyscale's defaults, because a new version is built only from what Terraform manages. Fault tolerance needs Redis and is on wherever the cloud resource has it configured, so a setting you turned off or a custom Redis address does not survive a rollout.
- provider: The compute config guide states that a new version is a full specification, so a field the resource does not model resets to the backend default, as with a CLI-driven version.
- resource/anyscale_project: When Anyscale refuses a delete because the project still has jobs or services (a 409, or a 403 that says so), the error now names unarchived jobs or services, not clusters and workspaces, and says terminated ones count until their records are archived.
- resource/anyscale_cloud_resource: The refusal for an in-place change to an Anyscale-managed cloud resource now says that adding MemoryDB (AWS) or Memorystore (GCP) is one of the changes the API allows.
- provider: The RBAC guide explains that a user group holding either identity-provider ID reports `source` as `scim`, and what a null `source` means.
- provider: Detaching a machine pool requires update permission on the cloud (Anyscale no longer exempts it), so destroying an `anyscale_cloud` with machine pools attached needs that permission to detach them.
- resource/anyscale_cloud: Destroying a hosted cloud Anyscale runs for you (`anymgd-`) that has deletion protection on returns a 409 until Anyscale support turns protection off.
- resource/anyscale_cloud_resource: On a hosted cloud with deletion protection on, removing a secondary resource, or the primary's load-balancer teardown when it is issued, is refused with a 409 the same way.

### Fixed

- resource/anyscale_cloud: Create finishes instead of silently stopping when Anyscale refuses auto_add_user during a conversion to role bindings and deleting the just-created cloud also fails.
- resource/anyscale_iam_organization_user: In a directory-synced organization, an invitation refused with "syncs its users from your identity provider" now explains that the identity provider owns membership, instead of a generic invite error.
- resource/anyscale_iam_organization_invitation: In a directory-synced organization, an invitation refused with "syncs its users from your identity provider" now explains that the identity provider owns membership, instead of a generic API error.
- resource/anyscale_organization_user_role: A write refused because the member is "managed by your identity provider" now says the change must be made in the identity provider.
- resource/anyscale_cloud: Destroy now detaches a machine pool from every cloud resource it is attached through, not only the cloud's primary resource. Previously a pool attached through a secondary resource stayed attached and the cloud delete failed.
- resource/anyscale_compute_config: A GPU count in `required_resources.gpu` with no accelerator anywhere (`ray.io/accelerator-type` in `required_labels` or `labels`, or `required_resources.accelerator`), or an accelerator label without a GPU count, now fails at plan time instead of with an API error at apply. This covers `labels`-only accelerator types and the nodes in `additional_resources`. A GPU count beside `required_resources.accelerator` alone, an accelerator label that disagrees with it, and malformed sets are left to the API, whose rules differ between backend versions.
- resource/anyscale_compute_config: An accelerator set in `required_labels` such as `in(L4, A10G)` no longer fails with "inconsistent result after apply" or plans a change when the API stores it as `in(A10G,L4)`; a differently ordered spelling of the same set, or `in(L4)` for `L4`, including one imported into a configuration, plans no change. A malformed spelling, such as two spaces after a comma, still plans a change and reaches the API.
- resource/anyscale_compute_config: A TPU node no longer fails at plan time with an incomplete-configuration error while its `required_resources`, `required_labels` or `labels` values are still unknown, so a configuration that derives them from another resource can plan; a value that is known to be missing still fails.
- resource/anyscale_service: Restarting a terminated service with `connection_ids` unset no longer detaches its federated connection configs.
- resource/anyscale_cloud: A Kubernetes cloud (`compute_stack = "K8S"`) is now created with `is_k8s` set, and an empty cloud reads its `compute_stack` from `is_k8s`, so a K8S parent created before its resources no longer plans a replacement. Previously every Kubernetes cloud the provider created was registered as non-Kubernetes. Anyscale stores the flag once, at creation, so a Kubernetes cloud created by an earlier version keeps `is_k8s = false`, and upgrading or changing its configuration does not fix it. Check the `anyscale_cloud` data source's `is_k8s`; to fix a cloud, set `compute_stack = "K8S"` on its `anyscale_cloud` (the parent, in the multi-resource pattern) and run `terraform apply -replace=anyscale_cloud.<name>`, which deletes and recreates the cloud and its cloud resources and gives them new IDs.
- resource/anyscale_cloud_access: Report a converted organization's refusal of the group-policy check as the converted-organization error instead of a "could not confirm" warning.
- resource/anyscale_cloud: Show the backend's own message when a deletion-protected cloud refuses the delete-time state change, instead of a raw JSON body.
- resource/anyscale_compute_config: `required_resources = {}` on a node no longer fails apply with "inconsistent result after apply"; the empty object stays in state.

### Security

- provider: Build with Go 1.27.5 and golang.org/x/net v0.64.0 to address GO-2026-7051 and GO-2026-7052 in the HTTP client.

## [0.43.6] - 2026-12-03

### Changed

- provider: The services guide documents that a create or update fails at once on an error state a failing version or status-checklist component confirms, that an unconfirmed one is bounded to 5 minutes while the primary and any canary version are running, that a delete ignores error states, and that shifting a held canary's traffic share below 100% follows none of these rules (a shift to 100% completes the rollout).
- resource/anyscale_system_cluster: The description now states that a secondary cloud resource gets its own System Cluster only when the cloud's multi-resource System Cluster support is enabled, replacing an outdated statement that it never would.

### Fixed

- data-source/anyscale_iam_user_group: Fails with each match's `id` and `source` when `name` matches more than one group, instead of silently returning one of them; select by `id`.
- provider: API validation (422) errors now show the backend's message instead of the raw JSON body.
- data-source/anyscale_cloud: Reading an Anyscale-hosted cloud no longer fails; `is_empty_cloud` and `cloud_resource_id` are null.
- resource/anyscale_cloud_resource: A cloud that enters the `VERIFICATION_FAILED` state now fails the create immediately instead of waiting for the create timeout.
- data-source/anyscale_compute_config: Warns when the Anyscale API counts more matching compute configs than it returns (rows the backend can no longer load).

## [0.43.5] - 2026-12-01

### Changed

- data-source/anyscale_iam_user_group: The `source` documentation now states that null marks a built-in group such as All Users and that `user` covers managed groups, including one whose directory was deleted (the same applies to `anyscale_iam_user_groups`).
- provider: The RBAC guide states an organization with a connected directory refuses invitations on its own, and the anyscale_iam_role data source documents that a token without the role-management permission resolves built-in roles only.

### Fixed

- resource/anyscale_iam_role_binding: A binding whose organization, cloud, or project was deleted outside Terraform keeps being dropped from state on refresh instead of failing every plan and destroy, as the API changes its answer for a deleted scope from 403 to 404.
- resource/anyscale_iam_role_grant: A grant whose scope was deleted outside Terraform keeps being removed from state on refresh, and an import by name reports the missing scope rather than a missing principal, as the API changes its answer for a deleted scope from 403 to 404.

## [0.43.4] - 2026-11-18

### Added

- data-source/anyscale_iam_role: `Admin` and `Organization owner` both resolve the built-in organization owner role, which Anyscale is renaming to `Admin` environment by environment.

### Changed

- provider: The RBAC guide is restructured as a progressive onboarding path - the grant model and a prerequisites checklist first, then one complete configuration granting the All Users group the organization-scope `Reader` role as the baseline followed by a team with project-scoped access - and now states that a converted organization grants a joining member nothing until an admin binds a role.

### Fixed

- resource/anyscale_iam_role_grant: A grant whose cloud or project was deleted outside Terraform is now removed from state instead of failing every plan and destroy until `terraform state rm`.

## [0.43.3] - 2026-11-17

### Changed

- resource/anyscale_project: The example points project access at `anyscale_iam_role_grant` and `anyscale_iam_role_binding` instead of the deprecated `anyscale_cloud_access`.

## [0.43.2] - 2026-11-16

### Changed

- provider: The RBAC guide and the `anyscale_cloud_access`, `anyscale_organization_user_role` and `anyscale_iam_role_grant` pages are shortened to the facts that affect configuration, and the guide names the `anyscale_iam_role_binding` data source as the replacement for the deprecated collaborator and permission attributes.

### Fixed

- resource/anyscale_iam_role_grant: The example and the RBAC guide look up the `Project reader` role instead of `project_viewer`, which the `anyscale_iam_role` data source never finds.

## [0.43.1] - 2026-11-16

### Changed

- provider: The RBAC guide's diagnostics table now names the frozen-binding, own-binding, user-group, conversion, not-found and duplicate-name errors and fixes two wrong titles.
- resource/anyscale_iam_role_binding: The example says to apply as the project's creator, because its keep entry follows whoever applies.

## [0.43.0] - 2026-11-15

### Breaking Changes

- resource/anyscale_cloud: changing `aws_config.vpc_id` without changing the subnets, removing `vpc_id`, `gcp_config.subnet_names`, `kubernetes_config.anyscale_operator_iam_identity` or a whole `kubernetes_config` or `object_storage` block, or changing any of those values on a cloud created with `anyscale cloud setup` is now an error at plan time instead of replacing the cloud. Change the VPC together with its subnets, or keep the value in the configuration (the same applies to `anyscale_cloud_resource`).

### Changed

- resource/anyscale_cloud: `aws_config.vpc_id`, `security_group_ids`, `dataplane_iam_role_arn` and `cluster_instance_profile_id`, `gcp_config.subnet_names`, `firewall_policy_names` and `dataplane_service_account_email`, `kubernetes_config.zones`, `anyscale_operator_iam_identity` and `redis_endpoint`, and `object_storage` now update in place instead of replacing the cloud, and the plan shows changes made to them outside Terraform (the same applies to `anyscale_cloud_resource`).
- resource/anyscale_cloud: importing a cloud whose configuration omits one of those values now plans clearing it in place instead of replacing the cloud; set the value in the configuration to keep it (the same applies to `anyscale_cloud_resource`).
- provider: The AWS and GCP VM cloud guides read the organization ID from `data.anyscale_organization.current.id` instead of a hand-supplied variable.
- provider: The RBAC guide lists all three groups Anyscale manages in a converted organization (All users, Service accounts and the organization admin group) and states that new organizations start converted.

### Fixed

- resource/anyscale_cloud: changing `file_storage` on a Kubernetes cloud no longer clears the cloud's custom image registry setting (the same applies to `anyscale_cloud_resource`).
- data-source/anyscale_project: read succeeds again in an organization converted to role bindings, with `collaborators` null there instead of the whole data source failing on the legacy collaborator read's 409
- resource/anyscale_iam_user_group: destroying or renaming a group no longer treats a scoped-IAM refusal as a deleted group - a write answered with "not found" is now read back, and a group that still exists fails with "Cannot Manage User Group" instead of being dropped from state or failing with a raw error
- resource/anyscale_iam_user_group_members: the same not-found read-back now covers removing or changing members, so a scoped-IAM refusal keeps the group and its members intact instead of silently dropping the resource from state
- resource/anyscale_iam_role_binding: corrected the example and docs to name the project or cloud creator's Admin binding (`Organization owner`; older scopes may still show `Project owner` or `Cloud owner`) rather than a fixed `Project owner`, whose keep-entry failed at plan with "You cannot assign a role to yourself directly"
- resource/anyscale_iam_role_grant: Writes refused for naming the organization admin group, or for trying to remove one of its bindings, now report "Organization Admin Group Is Managed by Anyscale" with the path-appropriate remedy, in place of the removed owner-lockout diagnostic.
- resource/anyscale_iam_role_binding: A policy apply or destroy that would remove an organization admin group binding now reports "Organization Admin Group Is Managed by Anyscale" with the path-appropriate remedy, in place of the removed owner-lockout diagnostic.
- resource/anyscale_cloud_access: a converted organization's refusals now carry the dedicated diagnostic everywhere - the refused member and project reads say to run `terraform state rm` and manage access with `anyscale_iam_role_grant` instead of surfacing a generic read error, destroy outside a refresh warns and removes the resource from state, and the first-apply disclosure names the refusal instead of a transient miss
- resource/anyscale_cloud_access: legacy writes refused while a conversion to role bindings is running now say so - "Organization Is Converting to Role Bindings", with retry guidance - instead of a raw conflict or a converted-org diagnostic that would point at migrating before the conversion finishes; destroying during that window fails with the same retry guidance and keeps the resource and its grants under management
- resource/anyscale_organization_user_role: writes refused while a conversion to role bindings is running now say so - "Organization Is Converting to Role Bindings", with retry guidance - on both write paths, and destroying during that window fails with the same retry guidance and keeps the resource, since the conversion is temporary; the post-conversion retry keeps the converted-org warn-and-drop behavior
- resource/anyscale_cloud: setting auto_add_user while a conversion to role bindings is running now says to retry after the conversion (at update, with nothing changed on the cloud; at create, the just-created cloud is rolled back and removed from state, same as a converted-org refusal but with wait-not-migrate wording)
- resource/anyscale_iam_user_group: A duplicate create now finds the existing group ignoring case and spacing, and says so, with no import command, when it is a group you cannot list.
- resource/anyscale_iam_role_binding: terraform destroy no longer fails at plan when the policy dry-run refuses; the dry-run now runs only when the policy would change, and other refusals warn at plan ("If applied, this change fails") while the apply still refuses with the real error
- resource/anyscale_iam_user_group: Creating a group without the rights to make the write now reports "Not Allowed to Manage Access" with what to do about it, instead of a raw failed-request error.
- resource/anyscale_iam_role_grant: A create this identity does not manage IAM for now reports "Not Allowed to Manage Access" with the remedy, and a group the identity cannot see is no longer reported as not found.
- resource/anyscale_iam_role_binding: Policy writes without the rights to make them report "Not Allowed to Manage Access" with the remedy, and a group the policy names that exists but this identity cannot see is no longer reported as not found; a deleted group still is.
- resource/anyscale_scheduler_config: terraform destroy no longer fails at plan when the plan-time scheduler validation rejects the configuration - the check now runs only when the config would change and a refusal warns ("If applied, this change fails") instead of erroring; the apply itself still fails with the API's own rejection
- resource/anyscale_service: terraform destroy no longer fails at plan when the project/compute-config cloud-match guard would reject the pair - the mismatch now warns at plan ("If applied, this change fails") and the apply refuses it before any write, with the same message
- resource/anyscale_cloud_access: terraform destroy no longer fails at plan when a declared member became an organization admin out of band - the admin check now skips members whose declaration is unchanged, so an ordinary destroy makes no admin lookup at all. A member declaration that actually changed still errors at plan, since the apply cannot refuse one (a refused grant is recorded in ungranted_members by design)

## [0.42.0] - 2026-11-12

### Changed

- resource/anyscale_project: The `description` documentation now states that a project description cannot be cleared (empty values are rejected at plan time) and that removing it from configuration keeps the current value.
- resource/anyscale_cloud: A `subnet_ids_to_az` change on a cloud created with `anyscale cloud setup` is now refused at plan time with the Anyscale-managed cloud error, instead of failing at apply time after the update request had already been sent (the same applies to `anyscale_cloud_resource`).
- resource/anyscale_cloud_resource: The `aws_config.external_id` description now states that it is the assume-role external ID for this resource and must match the role's trust policy, and that services use the cloud-level external ID, not this one.

### Fixed

- resource/anyscale_cloud: Importing a cloud whose resource list could not be read now reports the failure once, instead of repeating "list cloud resources" in the error message.

## [0.41.0] - 2026-11-10

### Changed

- provider: Build with Go 1.27.4, so release binaries now require macOS 13.0 or later (previously macOS 12); on macOS and Windows, setting SSL_CERT_FILE or SSL_CERT_DIR now replaces the system certificate store for TLS verification, so set GODEBUG=x509sslcertoverrideplatform=0 to restore the previous behavior.

## [0.40.0] - 2026-11-10

### Breaking Changes

- resource/anyscale_cloud: changing which subnets `subnet_ids` lists is now an error at plan time instead of replacing the cloud — rewrite the list form as `subnet_ids_to_az` (the same applies to `anyscale_cloud_resource`). Reordering `subnet_ids` is not a change.

### Changed

- resource/anyscale_project: `description` now updates the project in place instead of forcing its replacement.
- resource/anyscale_cloud: changing `aws_config.subnet_ids_to_az` now updates the cloud's subnets in place instead of replacing it (the same applies to `anyscale_cloud_resource`).
- resource/anyscale_cloud: the plan now shows subnet changes made outside Terraform (for example by `anyscale cloud update`), and apply reverts them to the configuration — `ignore_changes` on the subnets can be dropped once the configuration matches the live cloud (the same applies to `anyscale_cloud_resource`).

### Fixed

- resource/anyscale_cloud: a settings failure at create (`auto_add_user`, `lineage_tracking_enabled` or `aggregated_logs_enabled` refused by the API) no longer taints the cloud, so the next apply no longer replaces it. The settings are now applied before the cloud resource is added; on a failure the new cloud is deleted and the apply fails. Clouds tainted by earlier versions still need `terraform untaint`.

## [0.39.0] - 2026-11-09

### Breaking Changes

- resource/anyscale_organization_user: `anyscale_organization_user` is removed and renamed to `anyscale_iam_organization_user`; move existing state with a `moved` block (`from = anyscale_organization_user.<name>`, `to = anyscale_iam_organization_user.<name>`); the next plan shows no changes.
- resource/anyscale_organization_invitation: `anyscale_organization_invitation` is removed and renamed to `anyscale_iam_organization_invitation`; move existing state with a `moved` block (`from = anyscale_organization_invitation.<name>`, `to = anyscale_iam_organization_invitation.<name>`); the next plan shows no changes.
- data-source/anyscale_organization_user: `anyscale_organization_user` is removed and renamed to `anyscale_iam_organization_user`; update the data source type in your configuration, keeping the same arguments.
- data-source/anyscale_organization_users: `anyscale_organization_users` is removed and renamed to `anyscale_iam_organization_users`; update the data source type in your configuration, keeping the same arguments.

## [0.38.0] - 2026-11-06

### Breaking Changes

- data-source/anyscale_role: `anyscale_role` is removed and renamed to `anyscale_iam_role`; update the data source type in your configuration, keeping the same arguments.
- resource/anyscale_user_group: `anyscale_user_group` is removed and renamed to `anyscale_iam_user_group`; update the resource type in your configuration.
- data-source/anyscale_user_group: `anyscale_user_group` is removed and renamed to `anyscale_iam_user_group`; update the data source type in your configuration, keeping the same arguments.
- data-source/anyscale_user_groups: `anyscale_user_groups` is removed and renamed to `anyscale_iam_user_groups`; update the data source type in your configuration, keeping the same arguments.
- resource/anyscale_user_group_members: `anyscale_user_group_members` is removed and renamed to `anyscale_iam_user_group_members`; update the resource type in your configuration.

## [0.37.0] - 2026-11-06

### Breaking Changes

- resource/anyscale_role_binding: `anyscale_role_binding` is removed and renamed to `anyscale_iam_role_grant`; update the resource type in your configuration.
- resource/anyscale_role_binding_policy: `anyscale_role_binding_policy` is removed and renamed to `anyscale_iam_role_binding`, which is authoritative over every direct grant on its scope; update the resource type in your configuration.
- data-source/anyscale_role_binding_policy: `anyscale_role_binding_policy` is removed and renamed to `anyscale_iam_role_binding`; update the data source type in your configuration, keeping the same scope arguments.

## [0.36.1] - 2026-11-06

### Added

- resource/anyscale_role_binding_policy: The create plan's revoke warning now says a listed grant may belong to an `anyscale_role_binding` managing the same scope.
- resource/anyscale_role_binding: Refresh now warns when the binding was revoked outside Terraform, and names the hazard of also managing its scope with a role-binding policy.
- resource/anyscale_role_binding_policy: Update and destroy plans now warn when they revoke a role binding made outside the policy, such as one an `anyscale_role_binding` manages.

## [0.36.0] - 2026-11-05

### New Resources

- resource/anyscale_role_binding_policy: (Beta) Manage every direct role binding on one organization, cloud or project, authoritatively: an apply revokes any direct binding on the scope that `roles` does not name. The plan checks the policy with the API and warns naming the grants a first apply revokes. Destroy keeps the provider identity's own and any frozen binding. Do not combine it with `anyscale_role_binding` or the CLI policy apply on one scope. Converted organizations only.

### New Data Sources

- data-source/anyscale_role_binding_policy: (Beta) Read every direct role binding on one organization, cloud or project, in the resource's `roles` shape.

### Added

- resource/anyscale_cloud_resource: `timeouts { delete }` (default `30m`) bounds that teardown.

### Changed

- resource/anyscale_cloud_iam_mapping: document the full rule selector grammar (equality, set-based, existence, and that an empty selector matches every workload).
- resource/anyscale_cloud_resource: Destroying a cloud's primary resource on an AWS or GCP VM cloud now tears down the cloud's service load balancers and marks the cloud `DELETING`, which cannot be undone. In the split pattern this runs while the cloud's IAM role still exists, so `terraform destroy` no longer times out with the cloud stuck `DELETING` and its load balancer blocking the VPC delete.
- resource/anyscale_cloud_resource: A change that would replace a cloud's primary resource now fails at plan time, before anything is destroyed. Replace the cloud instead.
- provider: The cloud resources guide now documents the AWS split pattern (an empty cloud needs the control-plane role ARN, region and provider set, or its services cannot create load balancers) and the recovery when the IAM role is destroyed before the cloud; the `aws-vm` and `aws-vm-basic-resource` examples now set the control-plane role, region and provider on the empty cloud.
- resource/anyscale_cloud: A create plan for an empty VM cloud that leaves `cloud_provider`, `region` or `credentials` unset now warns that the cloud will be recorded as AWS, in us-east-1, with a placeholder role, and that services on it cannot create load balancers. Set them to match the `anyscale_cloud_resource` you attach.
- provider: The RBAC guide no longer documents cloud membership, cloud role and project role — those grants are moving to role grants. The resource reference pages still document them.

### Fixed

- resource/anyscale_organization_default_cloud: A connection or response-parsing error while setting the default cloud no longer repeats "set organization default cloud" in the error message.
- resource/anyscale_service: A create or update no longer waits until its timeout (60m by default) when the service reports an error state that no component confirms, such as a load balancer permission failure, while its version is running. The apply now fails after 5 minutes and quotes the service's newest error event.
- resource/anyscale_cloud: When a destroy times out waiting for the cloud's service load balancers to be torn down, the error now explains that a longer timeout will not help if the cloud's control-plane IAM role or service account was already removed. In that case it names the provider's own load balancer resources to delete by hand (AWS: the cloud's load balancer, its target groups and its ACM certificate; GCP: the forwarding rule, target HTTPS proxy, URL map, backend service, health check and Certificate Manager certificate and map), followed by `terraform state rm` and `anyscale cloud delete --cloud-id <id>`. If the teardown still does not finish, it says to contact Anyscale support with the cloud ID.
- resource/anyscale_cloud_resource: When destroying a primary resource times out waiting for the cloud's service load balancers, the error now names the provider's own load balancer resources to delete by hand (the same recovery as `anyscale_cloud`) and points at Anyscale support if the teardown still does not finish.
- resource/anyscale_role_binding: A binding revoked and re-granted outside Terraform under a new ID, as `anyscale role-binding policy apply` does, is now tracked by its new ID on refresh instead of being dropped and re-created, which failed with "Role Binding Already Exists". Refresh warns when a role-binding policy now states the grant, since managing one scope both ways makes each revoke what the other grants.
- resource/anyscale_role_binding: Destroy and import of a binding granted moments earlier no longer fail while its permission propagates (a 403 "You may not read role binding" for a few seconds). These calls now retry for up to 30 seconds.

## [0.35.0] - 2026-11-04

### Added

- resource/anyscale_cloud: `timeouts { delete }` (default `30m`) bounds a cloud destroy, including the load balancer teardown.

### Changed

- resource/anyscale_cloud: The `external_id` description now states the rule to follow (match the role's trust policy, start with your organization ID), and several attribute descriptions on `anyscale_cloud` and `anyscale_cloud_resource` are shorter.
- provider: The cloud resources guide now explains that `anyscale_cloud` and `anyscale_cloud_resource` should `depends_on` their AWS IAM module so the role's policies are destroyed last; otherwise instances can be left running and block VPC deletion.
- provider: The cloud resources guide now describes what destroying an AWS or GCP VM cloud does (load balancer teardown, `timeouts { delete }`, and re-running destroy after a failure).

### Fixed

- resource/anyscale_cloud: Destroying an AWS or GCP VM cloud now tears down its service load balancer, target groups and certificate first, instead of leaving them in your account where they block deleting the VPC. This can make a cloud destroy take several minutes. If a destroy then fails, the cloud is left marked for deletion: fix what the error names and run destroy again.

## [0.34.1] - 2026-11-03

### Changed

- data-source/anyscale_cloud: An `availability_zones` conversion error now names the cloud, as `anyscale_clouds` already did. `anyscale_user` reports a clouds parse error as "failed to parse clouds response".
- resource/anyscale_cloud: Creating an AWS cloud whose `aws_config.external_id` does not start with your organization ID now warns at plan: the value is not recorded on the cloud itself, so services on that cloud cannot reach their load balancer. The create itself behaves as before.

### Fixed

- provider: An API error from a read that was retried now shows the API's own message instead of the raw response, and says that every attempt failed and the problem is usually transient.
- resource/anyscale_cloud_access: Refuses to change a cloud's members when /api/v2/userinfo returns no user ID, instead of treating the response as an unknown identity that could revoke the caller's own access.
- provider: Errors from listing a cloud's resources no longer repeat "failed to list cloud resources" in the `anyscale_cloud` data source, `anyscale_cloud_resource`, and `anyscale_cloud_iam_mapping`.
- provider: Errors from `anyscale_cloud` (resource and data source), `anyscale_organization_default_cloud` and `anyscale_organization_invitation` now show the HTTP status and the API's own message instead of the raw status line and response body.
- provider: `anyscale_cloud`, `anyscale_cloud_resource`, `anyscale_project` and `anyscale_service`: a destroy whose delete call answers HTTP 403 now reads the object back, and fails if it still exists, instead of treating every 403 as already deleted. Credentials that can see an object but may not delete it no longer drop it from state while it keeps running.
- resource/anyscale_cloud: An AWS cloud created with an `aws_config.external_id` that starts with your organization ID now records it as the cloud's own external ID, so its services can pass the load balancer step instead of failing with an `sts:AssumeRole` denial. The API cannot change this on an existing cloud: an AWS cloud created by an earlier version with `aws_config.external_id` set has to be recreated before its services can work. Recreating (`terraform apply -replace=anyscale_cloud.<name>`) destroys the cloud first, and with it everything that depends on it, such as projects, compute configs and services.

## [0.34.0] - 2026-11-03

### Added

- resource/anyscale_service: `canary_percent` holds a new version at a chosen traffic share during a rollout, shifts traffic when changed, and finishes the rollout when removed.
- resource/anyscale_cloud: Import accepts `<cloud_id>:empty` for a cloud whose configuration lives in `anyscale_cloud_resource` resources. Import then recovers no `aws_config`, `gcp_config` or `kubernetes_config`, so the plan after import is empty. The bare `<cloud_id>` form is unchanged. A split-pattern cloud previously imported with the bare ID keeps a one-time in-place update that removes the recovered blocks; applying it changes state only.

### Changed

- provider: Cloud attribute descriptions are shorter and no longer repeat rename history.
- provider: `anyscale_cloud`, `anyscale_cloud_resource`, `anyscale_project` and `anyscale_service` now treat an HTTP 403 on refresh or destroy as deleted, with a warning, because the API can answer 403 instead of 404 for a deleted object. If the token actually lost access, a refresh leads to a duplicate on the next apply until access is restored, and a destroy leaves the object outside Terraform; the destroy warning says to check the Anyscale console. resource/anyscale_cloud_resource: This also applies when the 403 is for the resource's cloud. resource/anyscale_project: A destroy still retries a 403 on a just-created project first, and a 403 for running jobs or services is still an error. resource/anyscale_service: This also applies while waiting for the service to terminate. A service removed while terminating (404 or 403) no longer fails the destroy.
- provider: The container image, registry and service examples now use Ray 2.59.0 and Python 3.13; the compute config example now uses Ray 2.59.0.

### Fixed

- resource/anyscale_service: a wait that times out while the service is in an error state now reports the failure reason (`error_message`, or the failing status checks) instead of only the state name.
- provider: API failures are classified by HTTP status code rather than by matching text in the error message, so a response body that mentions another status code is no longer misread (for example a 403 reported as the cloud roles feature being disabled).
- resource/anyscale_cloud_resource: destroy no longer drops a still-existing resource from state when the API returns a 404 that does not mean the resource is gone; it re-checks the cloud's resource listing and fails if the resource is still listed.
- resource/anyscale_cloud: a create refused at `auto_add_user` in an organization converted to role bindings now deletes the new cloud and leaves nothing tainted, so the next apply after fixing the config is an ordinary create.
- resource/anyscale_cloud: `auto_add_user`, `lineage_tracking_enabled` and `aggregated_logs_enabled` are now applied on an empty cloud (one with no embedded resource config); previously setting them to `true` failed the apply as an inconsistent result.
- resource/anyscale_cloud: Example no longer sets `object_storage.region` equal to the cloud region, which made an imported cloud plan a one-time in-place update. resource/anyscale_cloud_resource: Example no longer sets `object_storage.region` equal to the cloud region, which made an imported cloud plan a one-time in-place update.
- resource/anyscale_cloud_access: A service account declared as a member is now resolved by email instead of reported as an unresolvable member, so it is no longer listed in `ungranted_members` and no longer blocks removals. resource/anyscale_organization_user_role: A service account is now resolved by email instead of reported as not an organization member. resource/anyscale_organization_user: A service account that is already a member is now resolved by email and adopted instead of being treated as missing and invited. resource/anyscale_user_group_members: A service account declared as a member is now resolved by email instead of reported as not an organization member. data-source/anyscale_organization_user: A service account looked up by `email`, `id` or `user_id` is now found instead of reported as "User Not Found". provider: In `anyscale_cloud_access`, `anyscale_organization_user_role`, `anyscale_organization_user`, `anyscale_user_group_members` and the `anyscale_organization_user` data source, if an email matches both a user and a service account, these lookups now fail and name both, instead of silently using the user.
- resource/anyscale_cloud: Create now stops with an error when the check for an existing cloud with the same name fails, instead of creating the cloud anyway, which could produce a duplicate.
- resource/anyscale_system_cluster: A system cluster whose session has been archived is no longer dropped from state on refresh, so the next apply no longer starts the cluster again. data-source/anyscale_system_cluster: An archived system-cluster session is now found instead of reported as missing.
- resource/anyscale_service: Creating a service whose name is held by an archived service in the same project (with `project_id` set) now fails before anything is applied, with an error asking for a different name, instead of an unclear API error during apply.

## [0.33.0] - 2026-11-02

### New Resources

- resource/anyscale_runtime_env_package: Package a local directory, upload it to a cloud's storage under a content-addressed name, and output its `uri` for a service's `runtime_env.working_dir`, so a code change rolls out a new service version.

### Added

- resource/anyscale_service: Add `query_auth_token_enabled` to turn bearer-token authentication on or off; changing it rolls out a new version that issues a new token or clears it.
- resource/anyscale_service: Add `grpc_service_names` to route gRPC services through the service's load balancer.
- resource/anyscale_service: Add `env_vars` to set environment variables on the service's cluster.
- resource/anyscale_service: Add `image_uri` and `registry_login_secret` as an alternative to `build_id`; the image is resolved to a build at apply time, and a plan detects when the service no longer runs that image.
- resource/anyscale_service: Add `version_name` to name the version a rollout creates; changing it rolls out a new version, and a name already used by any earlier version, including a failed one, is rejected.
- resource/anyscale_service: Add `stopped` to turn a service off while keeping its id, hostname and record; setting it back to `false` restarts the service under the same id with a new version.

### Changed

- resource/anyscale_service: `compute_config_id` now rejects a value without the `cpt_` prefix before the service deploys, catching `anyscale_compute_config.<name>.id` (the config's name) passed where its `config_id` output belongs.
- resource/anyscale_service: Documentation for `max_surge_percent` now explains that it is off by default: unless Anyscale has enabled resource-constrained upgrades for your cloud, the service is created but every later deploy fails with a 400. The registry example no longer sets it.
- resource/anyscale_service: Each rollout now sends the service's whole `config` object, so a service deployed with the Anyscale CLI loses `max_uptime_timeout_sec`, and any gRPC routing or cluster-level environment variables not set here, on its first rollout from Terraform.
- resource/anyscale_service: The default `create`, `update`, and `delete` timeout is now `60m` (was `30m`), because Anyscale sets no deadline on a rollout.
- resource/anyscale_service: Documentation for `anyscale_service` now describes current behavior, with a new services guide covering rollouts, rollback, `stopped`, timeouts and import, and an example that deploys code through `anyscale_runtime_env_package`.
- data-source/anyscale_service: Descriptions of `current_state`, the version `ray_serve_config` and the checklist `kind` are shorter and no longer describe provider internals.
- data-source/anyscale_services: Descriptions of `current_state`, the version `ray_serve_config` and the checklist `kind` are shorter and no longer describe provider internals.

### Fixed

- resource/anyscale_service: A rollout that Anyscale rolls back now fails `terraform apply` with an error naming the failed and restored versions, and the change stays in the plan so re-applying retries it.
- resource/anyscale_service: An out-of-band deploy or rollback, or a rollout that was rolled back after an interrupted apply, now shows as a `ray_serve_config` diff on the next plan.
- resource/anyscale_service: A terminated service still in configuration, whether stopped outside Terraform or by Anyscale after its cluster failed, now plans `stopped` changing from `true` to `false`, and `terraform apply` restarts it with the same id and hostname, keeping its connections.
- resource/anyscale_service: `terraform apply` no longer fails on a transient service-level error state such as `UNHEALTHY` while a service starts, restarts or rolls out; the wait ends only when a version or status checklist item confirms the error.
- resource/anyscale_service: A rollout no longer silently re-enables bearer authentication on a service that had it disabled.

## [0.32.0] - 2026-10-23

### Changed

- provider: Role bindings and user groups are now Beta; breaking schema changes get a deprecation first. No change to what any resource configures.
- resource/anyscale_container_image_registry: Changing `ray_version` or `registry_login_secret` now registers a new build in place instead of replacing the image, which failed with a 409 for named images. The first `registry_login_secret` set after import also registers a build.
- provider: On an Azure control plane, Anyscale RBAC resources, the `anyscale_role`, `anyscale_user_group` and `anyscale_user_groups` data sources, and `anyscale_cloud.auto_add_user` now fail at plan with "RBAC Is Managed in Azure", because Azure access is managed in the Azure portal. Destroy, and plans with no changes, still work.
- provider: Service credentials ephemeral resource example comments rewrapped to 72 columns.

### Deprecated

- resource/anyscale_cloud_access: Deprecated for organizations converted to role bindings; use `anyscale_role_binding` there. Unconverted organizations keep using it.
- resource/anyscale_organization_user_role: Deprecated for organizations converted to role bindings; use `anyscale_role_binding` there. Unconverted organizations keep using it.
- resource/anyscale_cloud: `auto_add_user` is deprecated; in an organization converted to role bindings, bind a role to the All users group on the cloud with `anyscale_role_binding`.
- provider: Legacy access attributes on data sources are deprecated, because a converted organization reports them only as a snapshot from before conversion: `auto_add_user` on `anyscale_cloud` and `anyscale_clouds`, `collaborators` on `anyscale_project`, `permission_level`, `base_role` and `additional_roles` on `anyscale_organization_user` and `anyscale_organization_users`, and `organization_permission_level` on `anyscale_user`. Referencing one warns at plan.

### Fixed

- resource/anyscale_container_image_registry: An omitted `ray_version` is no longer sent as `2.44.0`; the build records no Ray version. Images that hold the old `2.44.0` keep it until another change registers a build, and that plan shows `ray_version` as known after apply. Because Anyscale treats an omitted Ray version as unknown, Ray-version-dependent features such as resource isolation are off; set `ray_version` to the image's Ray version.

## [0.31.2] - 2026-10-23

### Changed

- provider: RBAC resource, data source, and guide wording tightened; no behavior change.
- provider: Registry example lines wrapped to 72 columns; no change to what the examples configure.

## [0.31.1] - 2026-10-21

### Changed

- resource/anyscale_role_binding: The example now shows creating a user group, adding members, and binding a role to it, plus an organization-scope binding for a directory-synced group.

## [0.31.0] - 2026-10-21

### Breaking Changes

- resource/anyscale_user_group_members: (Alpha) Rename `group_id` to `user_group_id` in your configuration, matching `anyscale_role_binding`; existing state upgrades automatically, so no re-import is needed.

### Added

- resource/anyscale_role_binding: (Alpha) Add `user_id` to grant a role directly to a user or service account; set exactly one of `user_group_id` or `user_id`, and importing a binding held by a user now works.
- resource/anyscale_role_binding: (Alpha) Import an existing binding without looking up its ID, using `<scope_type>/<scope_id>/<principal_type>/<principal_id>/<role_id>`, for example `project/prj_.../user_group/ug_.../rol_...`; importing by `rb_...` ID still works.

### Changed

- resource/anyscale_container_image_registry: Changing `image_uri` now registers a new build on the same cluster environment in place (`id` and `name` are kept, `revision` increments, earlier revisions are not archived) instead of replacing the resource. Previously the replace failed with 409 "This name is already taken" when `name` was set, and created a new auto-named environment when it was omitted.
- resource/anyscale_cloud_access: In an organization converted to role bindings, apply now fails with an error instead of exiting successfully without granting anything; destroy warns that legacy grants were left in place and removes the resource from state, and access there is managed with `anyscale_role_binding`.
- provider: Read requests (GET) to the Anyscale API now retry up to 3 attempts on timeouts, connection errors, and HTTP 429/502/503/504, with backoff. Write requests are not retried.

### Fixed

- provider: Paging through API results now stops with an error naming the repeated paging token, instead of looping forever when the API returns a pagination cursor it already returned.
- resource/anyscale_role_binding: (Alpha) Creating or deleting a binding in an organization that has not converted to role bindings now reports that, instead of "Role Binding Already Exists" on create; archived roles and changes that would leave the organization without an owner are also reported specifically.
- resource/anyscale_organization_user_role: In an organization converted to role bindings, apply errors now say so and point to `anyscale_role_binding`; destroy warns that legacy grants were left in place and removes the resource from state.
- resource/anyscale_cloud: In an organization converted to role bindings, setting `auto_add_user` now reports that the organization uses role bindings instead of a raw API error.
- resource/anyscale_cloud_access: Reading or planning now fails with an error naming the repeated paging token, instead of hanging, when the API returns the same pagination cursor twice while listing a cloud's members.
- data-source/anyscale_compute_config: A search now fails with an error naming the repeated paging token, instead of hanging, when the API returns the same pagination cursor twice.
- resource/anyscale_container_image_registry: Creating an image no longer registers a duplicate first build, so a new image starts at `revision` 1 (`name_version` `name:1`) instead of 2, and an unset `ray_version` is recorded at create rather than on the next refresh. Existing resources are unchanged.

### Security

- provider: Build with Go 1.26.10, picking up fixes for published vulnerabilities in the Go standard library, including net/http and crypto/x509.

## [0.30.0] - 2026-10-02

### New Resources

- resource/anyscale_user_group: (Alpha) Manage an Anyscale user group; the Anyscale API and this schema may change drastically before Beta.
- resource/anyscale_user_group_members: (Alpha) Manage a user group's membership by email address; the Anyscale API and this schema may change drastically before Beta.
- resource/anyscale_role_binding: (Alpha) Grant a role to a user group on an organization, cloud, or project; behind a feature flag (contact support@anyscale.com for access), and the Anyscale API and this schema may change drastically before Beta.

### New Data Sources

- data-source/anyscale_user_group: (Alpha) Look up an Anyscale user group by name or ID; the Anyscale API and this schema may change drastically before Beta.
- data-source/anyscale_user_groups: (Alpha) List the organization's Anyscale user groups; the Anyscale API and this schema may change drastically before Beta.
- data-source/anyscale_role: (Alpha) Look up an Anyscale role by name; behind a feature flag (contact support@anyscale.com for access), and the Anyscale API and this schema may change drastically before Beta.

### Known Limitations

- Group membership (`anyscale_user_group_members`) and role bindings (`anyscale_role_binding`, `anyscale_role`) are verified by mock-based tests only; their real-API tests have not run. Role bindings also require a feature flag on your organization; contact support@anyscale.com for access.

## [0.29.0] - 2026-10-01

### Breaking Changes

- resource/anyscale_project: Removed `initial_cluster_config_id`, which never worked (the API rejected every create that set it, so no working configuration uses it); delete it from any configuration that still declares it, and existing state upgrades automatically.
- resource/anyscale_compute_config: `maximum_uptime_minutes` and node `resources` (in `head_node`, `worker_nodes`, and `additional_resources`) are now Optional instead of Optional+Computed, so removing either from configuration now clears it on the next apply instead of silently keeping the old value; to keep a value, leave it set in configuration, and expect a planned update on any config that already removed one but still carries the old value in state.

### Changed

- provider: A `token` or `api_url` that is unknown at plan time is now an error that names the `ANYSCALE_CLI_TOKEN` / `ANYSCALE_API_URL` workaround, instead of silently falling back to the environment or the default host; `token = ""` is now treated as unset and falls back to `ANYSCALE_CLI_TOKEN` and `~/.anyscale/credentials.json` instead of failing; and a trailing slash on `api_url` is ignored.
- provider: Missing credentials now produce one error that lists every source checked (the `token` argument, `ANYSCALE_CLI_TOKEN`, and the credentials file path), and an unusable credentials file is reported separately; failed API calls now show `Failed to <operation> (HTTP <status>): <backend message>` in place of the raw response body.
- resource/anyscale_organization_default_cloud: When the organization has no explicit default cloud, importing the cloud the console shows as default now explains that the console shows a per-user fallback, and says to apply the resource instead. When the organization has a default, the error names it.
- resource/anyscale_compute_config: The `idle_termination_minutes` description now states that removing it from configuration keeps the current value.
- resource/anyscale_cloud: Behavior change: a missing `compute_stack`, an undeterminable `region`, or a missing provider block now fails at plan time when the values are known (a new plan-time failure for configurations that already failed at apply), and otherwise before the cloud is created, instead of after a real cloud already exists; a config whose `name` matches an existing cloud is exempt because apply adopts that cloud. Behavior change: `terraform import` now fails if the cloud's resource listing cannot be read instead of importing without its configuration blocks, except for Anyscale-hosted clouds, whose listing the backend rejects with HTTP 400 and which still import (every other listing error fails). Behavior change: a failed machine pool detach on destroy is reported as a warning naming the pool, or saying the machine pools could not be listed when the listing failed.
- resource/anyscale_cloud_iam_mapping: Behavior change: an explicit `cloud_resource_id` that does not belong to `cloud_id` is now rejected on create and import instead of writing another cloud's IAM mapping, and a mapping whose deployment was deleted out of band is now removed from state on refresh and on destroy instead of failing every plan.
- resource/anyscale_organization_user_role: `base_role` must now be `owner` or `collaborator`, and `deny_roles` may only contain `image_reader` and `image_reader_no_base_images`, with no duplicates; other values used to fail or silently demote the member at apply and are now rejected at plan time.
- resource/anyscale_organization_user_role: With `deny_roles` omitted, `base_role` is now written through the organization roles API, with the member's current deny roles sent back unchanged, so the console and permission checks see the new role; organizations without the roles API still use the previous endpoint.
- resource/anyscale_cloud_access: A project role other than `owner`, `write` or `readonly`, a deny role other than `cloud_read_only`, and `cloud_read_only` on a cloud `owner` are now rejected at plan time instead of surfacing as an ungranted member after apply.
- resource/anyscale_organization_user_role: A failed per-member roles lookup is now an error, and likewise for the `anyscale_organization_user` and `anyscale_organization_users` data sources, instead of silently returning a null `additional_roles`.
- resource/anyscale_organization_user: Create, read and import now fail when the per-member roles lookup fails, even though this resource does not manage roles; previously the failure was ignored.
- resource/anyscale_organization_user_role: Changing only the letter case of `email` now updates in place instead of replacing the resource, and `terraform import` with a mixed-case email keeps that spelling so the next plan is empty.
- resource/anyscale_cloud: Documentation corrected: `credentials` is optional, the `cloud_provider` and `region` inference rules and the `subnet_ids`/`subnet_ids_to_az` precedence are stated accurately, and the import behavior for `credentials` is documented.
- data-source/anyscale_compute_config: Documentation now describes the archived-config fallback.
- resource/anyscale_container_image_build: Documentation now states that editing the file behind an unchanged `containerfile_path` does not rebuild, and documents the import behavior for `project_id`.
- resource/anyscale_container_image_registry: Documentation now describes the import behavior for `registry_login_secret`.
- resource/anyscale_service: Documentation for `project_id` and `timeouts.update` now describes current behavior.
- resource/anyscale_system_cluster: Documentation now states that only creation starts the cluster and that `is_enabled` is refreshed.
- resource/anyscale_cloud_access: Documentation shortened and corrected.
- resource/anyscale_organization_user: Documentation shortened and corrected.
- resource/anyscale_organization_user_role: Documentation shortened and corrected.
- data-source/anyscale_organization_user: Documentation shortened and corrected.
- data-source/anyscale_organization_users: Documentation shortened and corrected.
- provider: The Kitchen Sink guide and README feature lists are corrected.

### Fixed

- resource/anyscale_container_image_registry: Declaring `registry_login_secret` on an imported container image no longer replaces it. Terraform records the value in state without sending it and shows a warning; use `-replace` to recreate the image with the secret. This changes the plan action from replace to update, a behavior change the schema does not show.
- resource/anyscale_cloud: Declaring `credentials` on an imported cloud no longer replaces the cloud. Terraform records the value in state without sending it and shows a warning; use `-replace` to recreate the cloud with these credentials. This changes the plan action from replace to update, a behavior change the schema does not show.
- resource/anyscale_container_image_build: `terraform import` now recovers `project_id` instead of leaving it null, so a config that sets it no longer plans a replacement after import. An image built in a project, imported into a config that omits `project_id`, now shows that difference as a planned replacement. State imported by an earlier provider version keeps a null `project_id`, and upgrading does not correct it; to recover it, run `terraform state rm` on the resource and import it again.
- resource/anyscale_service: Changing `description` while `rollout_strategy = "IN_PLACE"` is now rejected at plan time. The IN_PLACE backend path silently discarded the change, so the plan previously reported success and showed the same diff on every apply; set `rollout_strategy = "ROLLOUT"` to change it.
- resource/anyscale_service: Fix `connection_ids` being treated as changed after `terraform import`, which redeployed the service (or failed the plan under `rollout_strategy = "IN_PLACE"`) even when the configured connections already matched the live service.
- resource/anyscale_project: A `name` the API would rewrite on create (for example `"my project"`, which the API stores as `"my-project"`) is now rejected at plan time. Previously the project was created and the apply then failed as an inconsistent result. Use only ASCII letters, digits, `_` and single `-`.
- resource/anyscale_project: `description = ""` is now rejected at plan time. The API replaces an empty description with a generated one, so the apply previously created the project and then failed as an inconsistent result. Omit `description` to let the API generate one.
- resource/anyscale_scheduler_config: An empty nested list (`selector`, `values`, `resource_groups`, `resources`) or an empty or null `advanced_instance_config` is now rejected at plan time. Each one previously produced a diff that never resolved, and every apply created another config version. Omit the attribute to leave it unset.
- data-source/anyscale_project: A failure to read the project's collaborators now fails the read. Previously it returned `collaborators = []`, which reads as a project with no collaborators. A configuration that relied on the read succeeding during such an error now gets an error instead.
- resource/anyscale_compute_config: Removing a worker group from the middle of `worker_nodes`, or an entry from the middle of `additional_resources`, no longer gives the group or entry that moves into its position the removed one's `name` and `resources`, which were previously sent to the API as if configured. This changes plan behavior in a way the schema does not show: such a plan now shows those values as known after apply.
- resource/anyscale_compute_config: An unrecognized `worker_nodes[].market_type` is now rejected at plan time with the accepted values. It used to warn, create the version, and then fail the apply. This is a behavior change the schema does not show; no such configuration could ever apply.
- resource/anyscale_compute_config: Per-node `flags` and `advanced_instance_config` now compare by JSON meaning, so valid JSON in any formatting applies without an "inconsistent result" error. Invalid JSON is rejected at plan time; it used to fail the apply, and for `advanced_instance_config` it was left out of the request. This is a behavior change the schema does not show. Existing state is unaffected.
- resource/anyscale_compute_config: `terraform destroy` on an Azure control plane, where archiving compute configs is not supported, now removes the config from state with a warning instead of failing.
- data-source/anyscale_compute_config: `versions` now lists only versions in the config's own cloud, and a lookup by `name` prefers a non-archived config, warning when only an archived one matches. A by-name lookup without `cloud_id` can therefore resolve a different config, in a different cloud, than before.
- resource/anyscale_cloud: Changing `file_storage.file_storage_id` now re-derives `mount_targets` and `mount_path` from the new file system instead of sending the previous file system's address with the new ID, and adding a `file_storage` block to an existing cloud no longer records `mount_targets` and `mount_path` as null, and editing `file_storage` no longer fails with "inconsistent result after apply" when the recorded `mount_targets` is null; the same applies to `anyscale_cloud_resource`.
- resource/anyscale_cloud: Importing a cloud and then writing its subnets as `aws_config.subnet_ids` no longer fails with "Provider produced invalid plan"; the list form for the same subnets plans a one-time in-place update, and changing the subnets still replaces; the same applies to `anyscale_cloud_resource`.
- resource/anyscale_cloud: Debug logs no longer include the create and add-resource response bodies unredacted.
- resource/anyscale_organization_user_role: An `email` with capital letters, or `deny_roles` listed in a different order than the API returns them, no longer fails the apply with an inconsistent result; the configured spelling and order are kept.
- resource/anyscale_cloud_access: A `member` key with capital letters no longer shows a change on every plan.
- data-source/anyscale_organization_user: Looking up a user by an `email` with capital letters no longer fails.
- resource/anyscale_cloud: Adopting an existing cloud by name no longer fails with "Provider returned invalid result object after apply" when the configuration omits backend-derived attributes (`aws_config.memorydb_cluster_arn` and `memorydb_cluster_endpoint`, `gcp_config.memorystore_endpoint`, `file_storage.mount_targets` and `mount_path`); they are now read from the adopted cloud, or recorded as null when it has no value.

## [0.28.3] - 2026-09-30

### Changed

- resource/anyscale_service: Changing only `rollout_strategy` or `max_surge_percent` no longer triggers a deploy; the new values take effect on the next deploy. To force a redeploy, change a deploy field such as `ray_serve_config`.

### Fixed

- resource/anyscale_service: Importing a service and then applying unchanged configuration no longer redeploys it. The first plan after import still shows an in-place update of `rollout_strategy` or `max_surge_percent`; applying it only records the values in state.
- resource/anyscale_cloud_resource: An in-place change to `file_storage` or `timeouts` no longer fails with "Provider produced inconsistent result after apply". Previously every such apply failed after the `file_storage` update had already reached the backend, so it could not be completed in place. After upgrading, run `terraform apply` again to complete the pending update.
- resource/anyscale_cloud_access: Project roles declared in a member's `projects` are now granted and kept. In v0.26.0 through v0.28.2 apply reported success without granting them, every later plan showed the same in-place update, and any apply that updated the resource could silently remove a declared project role that had been granted outside Terraform. After upgrading, the next `terraform apply` re-grants the roles still declared; no re-import or state edit is needed. A removed role that is no longer declared is not restored, so if you granted project roles outside Terraform, check project access.

## [0.28.2] - 2026-09-29

### Fixed

- resource/anyscale_organization_default_cloud: An API error (such as a 5xx, 401, or 403) during refresh no longer silently removes the resource from state, and import now reports the API error instead of "Not The Organization Default".
- resource/anyscale_cloud_resource: Destroying a cloud resource that the backend reports as the cloud's primary resource no longer fails.
- resource/anyscale_cloud: A rate-limited (429) status poll during create now backs off and retries instead of failing.
- resource/anyscale_cloud_resource: A rate-limited (429) status poll during create now backs off and retries instead of failing.
- resource/anyscale_container_image_build: Destroy now fails on an unexpected archive error instead of reporting success, and on an Azure control plane, where archiving is unsupported, completes with a warning that the image was left in place.
- resource/anyscale_container_image_registry: Destroy now fails on an unexpected archive error instead of reporting success, and on an Azure control plane, where archiving is unsupported, completes with a warning that the image was left in place.
- resource/anyscale_container_image_build: Interrupting Terraform, or hitting an operation timeout, now stops build and digest polling immediately instead of after the current wait interval.
- resource/anyscale_container_image_registry: Interrupting Terraform, or hitting an operation timeout, now stops digest polling immediately instead of after the current wait interval.
- resource/anyscale_project: Interrupting Terraform, or hitting an operation timeout, during destroy now stops the delete retry immediately instead of after the current wait interval.

### Security

- provider: Update the indirect `google.golang.org/grpc` dependency to v1.83.2, clearing GHSA-vp52-pcj8-j9qc, GHSA-2v4p-qf9q-27wj, and GHSA-qc2q-p7wx-3px3. The first two affect the gRPC server the provider exposes to Terraform Core over its local plugin connection, so exposure is local-only. GHSA-qc2q-p7wx-3px3 is an xDS RBAC bypass in code the provider does not link. No change to provider behavior.

## [0.28.1] - 2026-09-16

### Changed

- provider: Getting Started guide and index titles for the VM and Kubernetes cloud walkthroughs now name their cloud provider (`(AWS)`, `(GCP)`, `(AWS EKS)`) so the sidebar and page titles are unambiguous at a glance.
- resource/anyscale_project: The delete-time permission-check retry (up to 90 seconds on a project created in the last five minutes) is now documented on the resource page itself, rather than in a standalone Project guide. No behavior change.
- provider: The provider's landing page now leads with Authentication before Quick Start, the Quick Start section opens by asking whether you already have an Anyscale cloud registered, and each Getting Started guide's description now says which one to start with and how big a lift it is.
- provider: The Kitchen Sink tour guide moved out of the Getting Started guide list into a renamed "Concepts & Reference" section (formerly "Behavior & Limitations"), alongside RBAC, Cloud Resources, Compute Config, Container Images, and Anyscale Scheduler - it's a tour for after the basics, not a first stop.
- provider: The `terraform` block on the provider landing page now declares `required_version = ">= 1.10"`, the floor set by the `anyscale_service_credentials` ephemeral resource. Copying the published example onto an older Terraform CLI now fails with an explicit version constraint error rather than an unexplained failure on the first primitive that needs it.

## [0.28.0] - 2026-09-11

### New Resources

- resource/anyscale_scheduler_config: Manage an organization's Anyscale Scheduler configuration (resource flavors, resource queues, scheduling rules, recycle policy) as an org-scoped singleton; `terraform destroy` removes it from Terraform state only — the API has no delete route, so the organization's active configuration remains in effect. Removal emits a warning naming the version left in effect.

### New Data Sources

- data-source/anyscale_scheduler_config: Read the organization's active Anyscale Scheduler configuration. Zero arguments, no plural variant — the API serves at most one active config per token-scoped org. Errors if no config exists or the scheduler is disabled for the org, rather than returning a document with every section unset.

### Changed

- Built with Go 1.26.8 (previously 1.25.8). This adopts Go 1.26 runtime defaults; notably net/url now rejects hostnames with unbracketed IPv6 colons, so an `api_url` like `http://::1:8080` must be written `http://[::1]:8080`.

### Removed

- resource/anyscale_global_resource_scheduler: The dead source for this resource and its `anyscale_global_resource_scheduler`/`anyscale_global_resource_schedulers` data sources is deleted. All three have been commented out of the provider's compiled schema since v0.1.0 and have never been registered in any released version; every `terraform plan` referencing them has always returned "Invalid resource/data source type" regardless of credentials, so deleting the unreachable code has no effect on a working configuration.

## [0.27.1] - 2026-08-31

### Fixed

- resource/anyscale_cloud: `file_storage` changes (including adding or removing a `persistent_volume_claim`) now update the cloud in place instead of forcing it to be destroyed and recreated, and drift on `file_storage` is now surfaced during `terraform plan` instead of only on re-import.
- resource/anyscale_cloud_resource: `file_storage` changes (including adding or removing a `persistent_volume_claim`) now update the cloud in place instead of forcing it to be destroyed and recreated, and drift on `file_storage` is now surfaced during `terraform plan` instead of only on re-import.

## [0.27.0] - 2026-08-11

### New Resources

- resource/anyscale_cloud_iam_mapping: manage the ordered dataplane IAM mapping rules for a cloud deployment, including destroy-as-revert.

### New Data Sources

- data-source/anyscale_cloud_iam_mapping: read a cloud deployment's dataplane IAM mapping rules.

## [0.26.0] - 2026-08-10

### Breaking Changes

- resource/anyscale_cloud_user_role: Removed and no longer available. Existing state can't be decoded, so run `terraform state rm` on any instance before upgrading - that only stops Terraform tracking it and does not change anyone's access. Running `terraform destroy` or removing the block and applying does revoke real access. Cloud-scoped role management now lives in the new `anyscale_cloud_access` resource below, but it is not a drop-in substitution: `anyscale_cloud_access` is authoritative over a cloud's **entire** member list, not one user's role, so declaring only the members you had `anyscale_cloud_user_role` blocks for revokes everyone else on that cloud on the first apply. Declare every member who should keep access before applying.

### New Resources

- resource/anyscale_cloud_access: Manage one Anyscale cloud's complete member list - each member's base_role, deny_roles, and their roles on the projects your configuration names. This resource is authoritative: anyone not declared in `member` is revoked, including on the first apply. `terraform plan` on a create names everyone that first apply would revoke; if it can't read the current members, it says so rather than looking clean. Manage each cloud from exactly one `anyscale_cloud_access` instance - two instances managing the same cloud revoke each other's members indefinitely, with no error from either. Drift detection has a real limit: a role changed through the console or CLI writes through a different store than this resource reads, so most such changes plan clean while the real role has moved. `unmanaged_grants` and `ungranted_members` are Computed diagnostics for a revoke or grant that couldn't complete - alert on `length(...) > 0` for either. See the resource documentation for the full structural-refusal list, the two-feature-flag gating behind a `501`, and other detail this note doesn't repeat.

### Fixed

- resource/anyscale_service: `terraform destroy` (and the destroy-then-create recovery it enables after a failed `apply`) no longer fails when the service is in an error state (`UNHEALTHY`, `SYSTEM_FAILURE`, or `USER_ERROR_FAILURE`); Delete now only treats those states as terminal while waiting for `RUNNING`, not `TERMINATED`, since a service being torn down can legitimately pass through an error state on its way to gone.
- resource/anyscale_container_image_build: `terraform plan` no longer leaves an externally-archived container image build in state forever - Read's archived check looked at only a backend field this resource type never populates, so an image archived outside Terraform (console, or another Terraform run) was never removed from state.
- resource/anyscale_container_image_registry: `terraform plan` no longer leaves an externally-archived container image registry in state forever - Read's archived check looked at only a backend field this resource type never populates, so an image archived outside Terraform (console, or another Terraform run) was never removed from state.
- data-source/anyscale_container_image: Looking up a container image by name can no longer resolve to an archived image left behind by an archive-then-recreate-with-the-same-name sequence; archived rows are now actually excluded from the match instead of a broken check silently including them.
- data-source/anyscale_container_images: `is_archived` now reflects whether a listed container image is actually archived; the check behind it looked at only a backend field this resource type never populates, so every image was reported as not archived regardless of its real state.
- resource/anyscale_container_image_registry: `name` no longer forces a destroy-and-recreate on import, or on the next plan for a resource already in state, when a configuration omits it; `name` is now Computed, filled from the Create API response when omitted and recovered on Read when null, so both a fresh cold import and an existing resource created under a prior version self-heal without a re-import.
- resource/anyscale_organization_user: The `id` attribute is the member email address, while the identically-named data source keys `id` on the identity ID. Neither page said so. The two agreed until v0.25.0 re-keyed this resource from identity ID to email; the documentation was not updated to note the resulting divergence. Both `id` attributes now state it, and point at `email` as the value this resource accepts.
- data-source/anyscale_organization_user: The `id` attribute is the user identity ID, while the identically-named resource keys `id` on the email address. Neither page said so. The two agreed until v0.25.0 re-keyed the resource from identity ID to email; the documentation was not updated to note the resulting divergence. Both `id` attributes now state it, and this data source now points at its own `email` attribute as the value the resource accepts.
- resource/anyscale_organization_user: Fix examples that taught importing by identity_id (which the resource rejects; import and the more common direct-declare-and-adopt path both use email) and that incorrectly implied destroying this resource removes the person from the organization (it does not - destroy is a no-op for an adopted member, matching the resource's own documented behavior).
- resource/anyscale_organization_invitation: Fix an example pointing readers at a nonexistent permission_level argument on anyscale_organization_user for role-granting; the correct surface is anyscale_organization_user_role.base_role.
- resource/anyscale_organization_user_role: Remove an unsourced claim that the organization roles API is unavailable on Azure regardless of the feature flag. The backend gates this endpoint on a feature flag alone; there is no Azure-specific check. No behavior change - only user-facing text (schema descriptions, the 501 error detail, and an example comment) was corrected.
- resource/anyscale_organization_user: The example no longer claims this resource "cannot create members - people join by invitation." Applying it for a non-member sends them an invitation (since v0.25.0), which they must still accept before they have access.
- provider: README now describes anyscale_organization_user accurately - it manages membership only, since role management moved to anyscale_organization_user_role in v0.25.0 - and lists anyscale_organization_user_role, previously missing entirely.
- provider: anyscale_organization_user, anyscale_organization_user_role, anyscale_organization_invitation, and both organization_user data sources now link to the RBAC guide. The provider's landing page also gains an index linking to all nine guides, previously undiscoverable from any resource page.
- provider: The RBAC guide and the organization_user_workflow example now present a locals map driving both the invitation and role loops as the idiomatic pattern for managing a team, not a workaround, as previously implied.

## [0.25.1] - 2026-08-04

### Fixed

- provider: Fix not-found detection on `anyscale_cloud`, `anyscale_cloud_resource`, `anyscale_project`, `anyscale_service`, `anyscale_container_image_build`, `anyscale_container_image_registry`, `anyscale_organization_default_cloud`, and `anyscale_organization_invitation` (plus the `anyscale_cloud`, `anyscale_project`, and `anyscale_service` data sources) to check a reliable error type instead of matching substrings in error text, so an unrelated error can no longer be misclassified as "not found" and silently drop a still-live resource from state.

### Security

- provider: Update the indirect `google.golang.org/grpc` dependency to v1.82.1, clearing GHSA-hrxh-6v49-42gf. Two of the advisory's three issues are xDS-specific - an RBAC authorization bypass and a server panic on crafted xDS RBAC policies - and are not reachable in this provider, which links no xDS code. The remaining HTTP/2 Rapid Reset mitigation bypass affects the gRPC server the provider exposes to the Terraform CLI over its local plugin connection.

## [0.25.0] - 2026-08-03

### Breaking Changes

- resource/anyscale_organization_user: `permission_level`, `base_role`, and `additional_roles` are removed. Manage a user's organization-level role with the new anyscale_organization_user_role resource instead; since `permission_level` was Required, this breaks configuration and not only state, so update your configuration and re-import.
- resource/anyscale_project: The `collaborator` block is removed. Every existing anyscale_project's state carries the field regardless of whether it was ever set; an automatic state upgrader drops it on upgrade, so no manual state action is needed. There is currently no in-provider replacement - project collaborators must be managed outside Terraform (Anyscale console or API) until a resource managing a cloud's members together with their project roles ships in a future release. The anyscale_project data source is unaffected and still reads collaborators.
- resource/anyscale_organization_user: The resource now sends an invitation when the declared person is not already an organization member (previously it could only import and read existing members). It refuses to do so in an organization whose SSO mode is `required`, where the emailed link is rejected on use and sending one would consume an invitation for nothing; organizations with SSO set to `optional` are unaffected. If the organization's SSO mode cannot be read, the invitation is sent anyway and a warning reports that the check did not run. Destroying the resource cancels only an invitation it sent that is still pending - it never removes a person who had already joined.
- resource/anyscale_organization_user: The resource is now keyed by `email` rather than the backend identity ID. `email` is Required and forces replacement; the former key is preserved as a new Computed `identity_id`. An automatic state upgrader re-keys existing state, so no manual state action is needed. `terraform import` now takes the member's EMAIL ADDRESS rather than the identity ID (`terraform import anyscale_organization_user.example user@example.com`); importing by identity ID now fails with an error naming the expected form, so any scripted or documented import command must be updated. This makes the resource declarable before the person exists in the organization - neither `identity_id` nor `user_id` exists until an invitation is accepted, so email is the only identifier stable across the whole lifecycle.

### New Resources

- resource/anyscale_organization_user_role: Manage a user's organization-level role (`base_role` plus optional `deny_roles`) via a dedicated resource, keyed by email.

### Fixed

- resource/anyscale_organization_invitation: Creating an invitation in an organization whose SSO mode is `required` now fails with an actionable error instead of sending an email whose link the backend rejects on use. Invitation creation was never SSO-gated server-side, so the apply reported success, the recipient received an unusable link, and one of the organization's 20 invitations per 24 hours was consumed for nothing. Organizations with SSO set to `optional` are unaffected. When the SSO mode cannot be read, the invitation is sent anyway with a warning that the check did not run. (Affected every release since v0.1.0, the first tagged release - the SSO guard was never present.)
- resource/anyscale_organization_invitation: The `email` attribute's documentation stated that the casing you configure is what is kept in state. The opposite is true: a case-only change produces no plan diff and the originally-stored casing is retained. Corrected. (Published incorrectly since v0.9.0.)
- resource/anyscale_organization_user: The resource documentation listed SCIM provisioning as a sufficient way for a user to gain organization access. SCIM alone is not sufficient - the backend path it describes requires both directory sync AND Policy API bindings. Corrected. (Published incorrectly since v0.24.0.)

## [0.24.1] - 2026-07-28

### Fixed

- resource/anyscale_project: A `collaborator` re-declared with a different `permission_level` than they already hold on the backend - most commonly the project's auto-added creator-owner - now actually applies the declared value; previously the update was never issued and the apply failed with an opaque "Provider produced inconsistent result after apply" error instead.
- resource/anyscale_project: Declaring a new `collaborator` alongside one who already exists on the backend - again, most commonly the auto-added creator-owner - no longer fails the apply; previously every pending collaborator was submitted in one batched request, so a single pre-existing entry anywhere in the batch caused the whole request, including entirely new collaborators, to fail with the same opaque "Provider produced inconsistent result after apply" error.
- resource/anyscale_project: An error partway through updating collaborators no longer leaves Terraform state silently stale; state now reflects whatever collaborator changes were actually applied before the error, instead of the values from before the update began.

## [0.24.0] - 2026-07-28

**Note:** this release also carries the breaking changes listed under `[0.23.0]` below. That version
was prepared but never tagged or released, so its `cloud_name` removals first became installable
here, in `0.24.0`. If you are upgrading from `0.22.0` or earlier, read the `[0.23.0]` section too.

### Breaking Changes

- resource/anyscale_organization_collaborator: Renamed to `anyscale_organization_user` for symmetry with the existing `anyscale_organization_user`/`anyscale_organization_users` data sources; update your resource type in configuration and re-import (`terraform import anyscale_organization_user.<name> <identity_id>`) - there is no `moved` block or automatic state migration, since this resource had no existing users to migrate.
- data-source/anyscale_user: Removed `user_group_ids` - it queried every user group in the organization with no membership filter, so it returned the same full list for every user rather than the groups they actually belong to; there is no replacement attribute. Remove any reference to it from your configuration.

### New Resources

- resource/anyscale_cloud_user_role: Manage a user's RBAC role on a cloud (base_role plus optional deny_roles) - `project_viewer`, `compute_config_viewer`, and `workload_operator` were previously unreachable through this provider. Read this resource's own documentation before first use: once someone already holds cloud access granted outside Terraform, whether this resource inherits that through import or layers its own Create on top of it, the resulting role assignment can never be destroyed through this resource - there is no way to detect this ahead of time, so it surfaces only as a failed destroy pointing at terraform state rm as the only clean exit.

### Changed

- resource/anyscale_organization_user: The destroy warning is stronger about `terraform destroy` evicting a real person from the organization, including on a `destroy` that merely reaches this resource as part of a larger or failed apply - no behavior change, docs only.

## [0.23.0] - 2026-07-27
<!-- changelog-gate:no-tag-ok -->

### Breaking Changes

- resource/anyscale_compute_config: `cloud_name` is removed and `cloud_id` is now required; update your configuration to use `cloud_id` (via the `anyscale_cloud` data source if you only know the cloud by name, or a direct reference if you manage the cloud with Terraform); existing state that already has `cloud_name` set is not migrated, so remove such a resource with `terraform state rm` and re-import it by `cloud_id`.
- resource/anyscale_project: `cloud_name` is removed and `cloud_id` is now required; update your configuration to use `cloud_id` (via the `anyscale_cloud` data source if you only know the cloud by name, or a direct reference if you manage the cloud with Terraform); existing state that already has `cloud_name` set is not migrated, so remove such a resource with `terraform state rm` and re-import it by `cloud_id`.
- resource/anyscale_cloud_resource: `cloud_name` is removed and `cloud_id` is now required; update your configuration to use `cloud_id` (via the `anyscale_cloud` data source if you only know the cloud by name, or a direct reference if you manage the cloud with Terraform); existing state that already has `cloud_name` set is not migrated, so remove such a resource with `terraform state rm` and re-import it by `cloud_id`. Omitting the cloud entirely is rejected at plan time by Terraform Core's required-argument check.

### Changed

- provider: The front-page Quick Start now resolves its cloud by name through the anyscale_cloud data source and passes the result to cloud_id, instead of setting cloud_name directly.

### Fixed

- provider: `cloud_name` now resolves correctly against every page of an organization's cloud list, instead of only the first - affects the `anyscale_compute_config`, `anyscale_project`, `anyscale_projects`, `anyscale_service`, and `anyscale_services` data sources; previously a valid `cloud_name` past page one failed with "no cloud found" even though `data.anyscale_cloud` already resolved the same name correctly.
- provider: when two clouds share the same `cloud_name`, resolving that name as a data source filter now picks the most recently created cloud, matching `data.anyscale_cloud`'s existing behavior; previously it silently picked whichever cloud happened to appear on the first page of results, which could point a lookup at a cloud you did not choose with no error or plan diff to reveal it.

## [0.22.0] - 2026-07-25

### Added

- resource/anyscale_compute_config: add `required_labels` for GPU/TPU-aware node scheduling labels, with the same cross-validation the backend applies (previously a real, working API field this provider silently dropped).
- data-source/anyscale_compute_config: add `required_labels` for parity with the resource.
- resource/anyscale_compute_config: `terraform import` now also accepts a `name:version` identifier (in addition to the existing version-specific ID) - it resolves to the exact requested version, and reports a clear diagnostic if the name is ambiguous across more than one cloud.
- resource/anyscale_compute_config: add an optional `additional_resources` block to configure a compute config across more than one `anyscale_cloud_resource` on the same cloud - the existing top-level fields continue to describe the primary resource unchanged, so no existing configuration is affected.
- data-source/anyscale_compute_config: add a computed `additional_resources` block for read parity with the resource, so looking up a multi-resource compute config no longer silently returns only its primary resource.
- resource/anyscale_compute_config: importing a compute config now also recovers `resources`, `required_resources`, `labels`, `required_labels`, and each node's `cloud_deployment` into state instead of leaving them null - a configuration that already set these plans clean right after import instead of showing a diff.

### Fixed

- resource/anyscale_compute_config: `head_node.cloud_deployment` and `worker_nodes[].cloud_deployment` now actually take effect - a bug in the request shape meant the backend rejected any config that set this, so it has never worked; it is nested correctly now.
- resource/anyscale_compute_config: `required_resources.memory` now fully supports the unit-string format already documented (e.g. `4Gi`, `1024Mi`) end to end - previously the backend rejected it outright with a 422 (the only format that ever worked was a raw byte integer); after converting it client-side, apply itself would then crash with an opaque Terraform Core "provider produced inconsistent result after apply" error, since state ended up holding the parsed byte count instead of the value you typed. Both are fixed: the unit string is parsed correctly for the backend, and state now preserves your original value with no crash, on create, update, and import.
- resource/anyscale_compute_config: a compute config that was deleted outside Terraform is now correctly detected and removed from state on the next refresh, instead of appearing perfectly healthy forever. This self-heals automatically on your next `plan`/`apply` - no action needed.
- resource/anyscale_compute_config: a transient error while refreshing (a `500`, a network blip) no longer silently removes a healthy resource from state - it now surfaces as a normal error instead of being misread as "not found." Going forward this needs no action. NOTE (narrow migration caveat): if a past transient error already wiped a resource from your state before upgrading, that resource is gone from state but still exists on the backend, and Read cannot refresh something that isn't there - a plain plan would try to *create* a new one rather than restore the original. If you saw an unexpected create for a resource you know still exists, `terraform import` the original `config_id` instead of letting it create a duplicate.
- resource/anyscale_compute_config: importing a nonexistent or malformed ID now fails with a clear diagnostic instead of silently creating an empty phantom resource. NOTE (does not self-heal, migration text): if you already imported a bad ID under the old behavior, that resource has nothing valid backing it - the fix only changes your *next* import attempt. Remove the existing phantom with `terraform state rm`; there is nothing to re-import.
- resource/anyscale_compute_config: two worker node groups (including within `additional_resources`) that both omit `name` and share the same `instance_type` are now given distinct derived names on create or when a new worker group is added, and a genuine name collision (explicit, user-set duplicate names) now surfaces a plan-time warning - previously both silently derived the identical name, which risked one worker group being silently dropped by the underlying cluster scheduler with no error anywhere. NOTE (does not self-heal, for migration text): this prevents new collisions going forward; it cannot retroactively fix a collision already baked into an existing applied state (by that point the duplicated name is indistinguishable from a real explicit name) - if you suspect this affected you before upgrading, give the affected worker groups distinct explicit names and apply, rather than expecting it to resolve itself.
- resource/anyscale_compute_config: reordering `worker_nodes` or `additional_resources` entries in your configuration (with names/cloud_resource unchanged) no longer produces a plan diff - order was never meaningful to the backend, and the provider now reflects that instead of treating a reorder as a change.
- resource/anyscale_compute_config: `worker_nodes[].max_nodes` values less than 1 or less than `min_nodes` now fail with a clear error at plan time instead of an opaque backend error at apply time - the backend has always rejected this combination, so no currently-working configuration is affected.
- resource/anyscale_compute_config: setting both `instance_type` and `required_resources` on the same node now surfaces a warning explaining that this is ambiguous and undetermined which one governs at runtime, instead of silently accepting both with no indication. Existing configurations that set both keep applying exactly as before - this only adds a warning.
- resource/anyscale_compute_config: an unrecognized `worker_nodes[].market_type` value now surfaces a warning naming the value and stating that it is being treated as `ON_DEMAND`, instead of silently falling back with no indication anything was wrong. Existing configurations with an unrecognized value keep applying exactly as before - this only adds a warning.
- resource/anyscale_compute_config: a `custom_resources` amount with a fractional part (e.g. `2.5`) is now rejected with a clear error at plan time - previously this crashed at apply time with an opaque Terraform Core "provider produced inconsistent result after apply" error, since the backend silently stores only whole numbers. Round to a whole number to fix. Not a breaking change: nothing with this shape applies successfully today (it crashes), so nothing working is affected.

## [0.21.0] - 2026-07-24

### Breaking Changes

- resource/anyscale_cloud: is_default is removed - this cloud-level attribute reflected an org-wide setting that can change out of band at any time, which produced either stale values or a perpetual plan diff depending on how it was modeled. To migrate, read is_default from the anyscale_cloud data source instead (data.anyscale_cloud.<name>.is_default, auth-independent) - do not substitute the anyscale_organization data source's default_cloud_id or the anyscale_clouds plural data source's own is_default, both of which have known correctness gaps for this specific question. Existing state auto-migrates to drop the removed field on your next plan via the v3 to v4 upgrader; no re-import needed.

### New Resources

- resource/anyscale_organization_default_cloud: Manage which cloud is the organization's default. Requires an organization-owner-scoped token; declare at most one per organization.

### Fixed

- resource/anyscale_system_cluster: Fix a race on a cloud's first-ever enable where Create could silently skip starting the System Cluster, leaving it stuck Terminated with no error; Create now waits for the enable to fully propagate before requesting a start.

## [0.20.0] - 2026-07-23

### New Ephemeral Resources

- ephemeral-resource/anyscale_service_credentials: Fetch a running Service's live auth token without ever writing it to state.

### Changed

- provider: The documented minimum Terraform version is now a single, consistent >= 1.10 across CLAUDE.md, the README, and every example, matching the real floor required by the anyscale_service_credentials ephemeral resource.

## [0.19.0] - 2026-07-23

### Breaking Changes

- resource/anyscale_cloud_resource: `status` is removed; it duplicated `operator_status` (identical value, always null for VM cloud resources) and is superseded by it. To migrate, replace any reference to `status` (outputs, interpolations) with `operator_status`; existing state auto-migrates on your next plan, no manual state surgery is needed.
- resource/anyscale_service: `rollout_timeout` is removed in favor of a standard `timeouts { create, update, delete }` block, and its default also drops from 45m to 30m; if you had a customized value (including relying on the old 45m default specifically), set it explicitly in the new block, since an existing value is not carried forward automatically on upgrade and silently resolves to the new 30m default otherwise.
- resource/anyscale_system_cluster: `start_timeout` is removed in favor of `timeouts { create }`; if you had a customized value, set it explicitly in the new block, since an existing value is not carried forward automatically on upgrade and silently resolves to the unchanged 20m default otherwise.
- resource/anyscale_container_image_build: `build_timeout` is removed in favor of `timeouts { create, update }`; if you had a customized value, set it explicitly in the new block, since an existing value is not carried forward automatically on upgrade and silently resolves to the unchanged 30m default otherwise.
- resource/anyscale_cloud: `enable_lineage_tracking` is renamed to `lineage_tracking_enabled` and `enable_log_ingestion` is renamed to `aggregated_logs_enabled`; to migrate, update both attribute names (and any output/interpolation references to the old names) in your configuration - existing state migrates automatically on your next plan, no re-import needed. The singular `anyscale_cloud` data source gets the same rename.
- data-source/anyscale_clouds: `is_aggregated_logs_enabled` is renamed to `aggregated_logs_enabled` for naming consistency with the resource and singular data source; update any output/interpolation references to the old name. `lineage_tracking_enabled` on this data source is unchanged.

### Added

- resource/anyscale_cloud: Add an optional `timeouts { create }` block to configure how long to wait for the cloud to become ready; omitting it preserves the existing 30m behavior.
- resource/anyscale_cloud_resource: Add an optional `timeouts { create }` block to configure how long to wait for the cloud resource to become ready; omitting it preserves the existing 30m behavior.

### Fixed

- resource/anyscale_container_image_build: fix a "provider produced invalid result" error on an Update that only changes the build timeout; the short-circuit path was skipping a refresh, leaving Computed fields Unknown after apply - it now re-reads the build before setting state, mirroring anyscale_service's existing pattern for the same class of bug.

## [0.18.1] - 2026-07-22

### Fixed

- resource/anyscale_cloud: `object_storage.region` no longer forces a destroy-and-recreate on import or plan when a configuration sets it equal to the cloud's own region; a null recovered value in that case is now treated as equivalent to the configured value. Already-affected clouds resolve this with a one-time in-place update on their next plan after upgrading, never a replace, and need no re-import.
- resource/anyscale_cloud_resource: `object_storage.region` no longer forces a destroy-and-recreate on import or plan when a configuration sets it equal to the cloud resource's own region; a null recovered value in that case is now treated as equivalent to the configured value. Already-affected cloud resources resolve this with a one-time in-place update on their next plan after upgrading, never a replace, and need no re-import.

## [0.18.0] - 2026-07-22

### Breaking Changes

- resource/anyscale_cloud: `enable_system_cluster` is removed - System Cluster support is now the dedicated `anyscale_system_cluster` resource (and data source) instead of a config flag on the cloud, since starting and monitoring the actual cluster needs its own lifecycle a boolean can't represent. To migrate, delete `enable_system_cluster` from your `anyscale_cloud` configuration, then add an `anyscale_system_cluster` resource with the same `cloud_id` if you want Terraform to keep ensuring the System Cluster is enabled and running. Existing state auto-migrates to drop the removed field on your next plan; no manual state surgery is needed.

### New Resources

- resource/anyscale_system_cluster: Ensure an Anyscale Cloud's System Cluster (the always-on cluster backing the task and actor observability dashboards) is enabled and running.

### New Data Sources

- data-source/anyscale_system_cluster: Look up an Anyscale Cloud's System Cluster status.

## [0.17.0] - 2026-07-22

### Breaking Changes

- resource/anyscale_cloud: `file_storage.mount_targets` changes from a block to a list-of-objects attribute; rewrite `mount_targets { address = "..." zone = "..." }` as `mount_targets = [{ address = "...", zone = "..." }]`. The value is now Computed and self-heals the same way as the memorydb/memorystore fix for clouds imported between v0.15.2 and v0.16.0 inclusive; clouds imported with v0.16.1 or later keep their null value until re-imported. Existing state auto-migrates to the new schema on your next plan alongside the kubernetes_config change below; no manual state surgery is needed.
- resource/anyscale_cloud_resource: `file_storage.mount_targets` changes from a block to a list-of-objects attribute; rewrite `mount_targets { address = "..." zone = "..." }` as `mount_targets = [{ address = "...", zone = "..." }]`. The value is now Computed and self-heals the same way as the memorydb/memorystore fix for clouds imported between v0.15.2 and v0.16.0 inclusive; clouds imported with v0.16.1 or later keep their null value until re-imported. Existing state auto-migrates to the new schema on your next plan alongside the kubernetes_config change below; no manual state surgery is needed.
- resource/anyscale_cloud: `kubernetes_config.namespace`, `ingress_host`, `cluster_name`, `context`, and `kubeconfig_path` are removed; they were deprecated since v0.1.2 and already had no effect (never sent to the Anyscale API). To migrate, delete these five attributes from your configuration — `terraform plan`/`validate` errors with "Unsupported argument" if any remain. Existing state auto-migrates to the new schema on your next plan; no manual state surgery is needed, including for clouds that never set any of the five fields.
- resource/anyscale_cloud_resource: `kubernetes_config.namespace`, `ingress_host`, `cluster_name`, `context`, and `kubeconfig_path` are removed; they were deprecated since v0.1.2 and already had no effect (never sent to the Anyscale API). To migrate, delete these five attributes from your configuration — `terraform plan`/`validate` errors with "Unsupported argument" if any remain. Existing state auto-migrates to the new schema on your next plan; no manual state surgery is needed, including for clouds that never set any of the five fields.

## [0.16.2] - 2026-07-22

### Fixed

- resource/anyscale_cloud: `aws_config.memorydb_cluster_arn`, `aws_config.memorydb_cluster_endpoint`, and `gcp_config.memorystore_endpoint` no longer force a destroy-and-recreate on import or subsequent plans when a configuration sets only `memorydb_cluster_name` (or `memorystore_instance_name`) and leaves these backend-derived fields unset; all three are now Computed, and the provider populates them from the Create API response and recovers them at import, verified via mock-server tests against the documented response shape. A cloud imported under a prior version self-heals on its next plan with no re-import needed, since the correct value was already recovered into state at import time. A cloud created directly (never imported) with these fields left unset keeps its existing null value until its next update or a re-import - a pre-existing gap, not a new regression, now closed for every cloud created from this version forward.
- resource/anyscale_cloud_resource: `aws_config.memorydb_cluster_arn`, `aws_config.memorydb_cluster_endpoint`, and `gcp_config.memorystore_endpoint` no longer force a destroy-and-recreate on import or subsequent plans when a configuration sets only `memorydb_cluster_name` (or `memorystore_instance_name`) and leaves these backend-derived fields unset; all three are now Computed, and the provider populates them from the Create API response and recovers them at import, verified via mock-server tests against the documented response shape. A cloud imported under a prior version self-heals on its next plan with no re-import needed, since the correct value was already recovered into state at import time. A cloud created directly (never imported) with these fields left unset keeps its existing null value until its next update or a re-import - a pre-existing gap, not a new regression, now closed for every cloud created from this version forward.
- resource/anyscale_cloud: `aws_config.subnet_ids` (the plain list form) no longer forces a destroy-and-recreate on import or subsequent plans when a configuration uses it instead of the equivalent `subnet_ids_to_az` map form; a new plan modifier treats the two forms as equivalent whenever they describe the same set of subnets, regardless of order (the backend returns subnet_ids sorted by availability zone, which previously looked like a real change to Terraform's order-sensitive list comparison). A genuine subnet change still correctly forces replacement.
- resource/anyscale_cloud_resource: `aws_config.subnet_ids` (the plain list form) no longer forces a destroy-and-recreate on import or subsequent plans when a configuration uses it instead of the equivalent `subnet_ids_to_az` map form; a new plan modifier treats the two forms as equivalent whenever they describe the same set of subnets, regardless of order (the backend returns subnet_ids sorted by availability zone, which previously looked like a real change to Terraform's order-sensitive list comparison). A genuine subnet change still correctly forces replacement.

## [0.16.1] - 2026-07-22

### Fixed

- resource/anyscale_cloud: `terraform import` no longer recovers `file_storage.mount_targets` from the backend, since those mount target addresses are cloud-provider-assigned and cannot be reliably declared in configuration; a configuration that only declares `file_storage_id` now plans cleanly after a fresh import. This only applies to imports performed with this version or later; a cloud already imported under a prior version keeps its previously-recovered `mount_targets` in state and must be re-imported (`terraform state rm` then `terraform import` again) to pick up the fix — upgrading the provider in place or running `terraform apply -refresh-only` will not recover it.
- resource/anyscale_cloud_resource: `terraform import` no longer recovers `file_storage.mount_targets` from the backend, for the same reason as the `anyscale_cloud` fix above; a configuration that only declares `file_storage_id` now plans cleanly after a fresh import. This only applies to imports performed with this version or later; a cloud resource already imported under a prior version keeps its previously-recovered `mount_targets` in state and must be re-imported (`terraform state rm` then `terraform import` again) to pick up the fix — upgrading the provider in place or running `terraform apply -refresh-only` will not recover it.

## [0.16.0] - 2026-07-21

### Breaking Changes

- data-source/anyscale_cloud: removes is_aioa, is_bring_your_own_resource, and is_private_service_cloud - all three were read-only, backend-internal classification values with no way to act on them; to migrate, remove any reference to them from your configuration or outputs (there is no replacement attribute).
- data-source/anyscale_clouds: removes is_aioa, is_bring_your_own_resource, and is_private_service_cloud from each list item, for the same reason as the singular anyscale_cloud data source above; to migrate, remove any reference to them from your configuration or outputs.

## [0.15.3] - 2026-07-21

### Changed

- provider: Add is_private_cloud and auto_add_user to the Create a VM Cloud guide Step 3 example and explain their defaults, matching the GCP counterpart guide, no behavior change, docs only.
- provider: Correct the `is_private_cloud`/`is_private` schema descriptions (on `anyscale_cloud`, `anyscale_cloud_resource`, and the `anyscale_cloud`/`anyscale_clouds` data sources) and the Cloud Resources guide, which previously implied a required customer-managed VPN/PrivateLink commitment. Both are self-asserted flags with no backend verification of actual connectivity, matching the Anyscale CLI's own `--private-network` behavior - not something this provider validates or provisions.

### Fixed

- resource/anyscale_cloud: fix `is_private_cloud` never reaching the backend on create - the provider previously dropped the field entirely, so a cloud created with `is_private_cloud = true` was silently registered as public, and the very next apply failed with a generic "Provider produced inconsistent result after apply" error after the cloud already existed. The value now round-trips correctly. `anyscale_cloud_resource`'s own `is_private` was not affected (different, already-correct code path).

## [0.15.2] - 2026-07-21

### Fixed

- resource/anyscale_cloud: importing an existing cloud now recovers `object_storage` for VM clouds and `file_storage` for every compute stack from the backend, instead of leaving them null; a configuration that already matches the live cloud now plans cleanly instead of forcing a destroy-and-recreate, though a cloud imported with auto-provisioned storage not declared in configuration now shows a one-time reconcile diff on the next plan instead of silence.
- resource/anyscale_cloud: fix a K8S cloud import incorrectly showing a region diff when the backend auto-fills a bucket's region to match the cloud's own region; a configuration that never set a region now plans cleanly instead of showing a spurious change.
- resource/anyscale_cloud_resource: importing an existing cloud resource now recovers `object_storage` for VM clouds and `file_storage` for every compute stack from the backend, instead of leaving them null; a configuration that already matches the live cloud resource now plans cleanly instead of forcing a destroy-and-recreate, though a cloud resource imported with auto-provisioned storage not declared in configuration now shows a one-time reconcile diff on the next plan instead of silence.
- resource/anyscale_cloud_resource: fix a K8S cloud resource import incorrectly showing a region diff when the backend auto-fills a bucket region to match the resource's own region; a configuration that never set a region now plans cleanly instead of showing a spurious change.

## [0.15.1] - 2026-07-21

### Changed

- provider: Correct the Project guide's Known limitation section, which still described the pre-PR174 60-second delete-retry ceiling instead of the current 90 seconds (no behavior change, docs only).

## [0.15.0] - 2026-07-21

### Added

- data-source/anyscale_compute_config: Add `cloud_resource`, `min_resources`, `max_resources`, and top-level `flags`/`advanced_instance_config` attributes, matching the resource's existing fields and closing the gap documented in the Compute Config guide.

### Changed

- provider: Rename the `gcp-gke-basic` example's `google_region` variable to `gcp_region`, matching the naming already used by its `gcp-vm`/`gcp-vm-basic` siblings. No behavior change, docs and examples only.
- provider: Add a "Create a GCP VM Cloud" getting-started guide, the GCP counterpart to the existing (AWS-only) "Create a VM Cloud" guide, with a reciprocal cross-link between the two.
- provider: Add missing example READMEs for `examples/aws-vm`, `examples/gcp-vm`, and `examples/aws-vm-basic-resource`.
- provider: Label the timing-retry limitation in the Project guide and the data-source-gap limitation in the Compute Config guide under a consistent "Known limitation(s)" heading, and add a cross-link from the Project guide back to the Create a VM Cloud guide.
- resource/anyscale_project: Raise the delete-time permission-race retry ceiling from 60s to 90s, so a terraform destroy shortly after create tolerates a longer SpiceDB propagation lag before failing.

## [0.14.1] - 2026-07-20

### Changed

- provider: Add the `anyscale_service` resource to README's list of currently supported resources - it shipped in v0.14.0 but was missing from that list (no behavior change, docs only).
- provider: Correct several examples and guides that still claimed no `anyscale_service` resource exists (the kitchen-sink example and guide, its README, and the top-level examples README) - the resource shipped in v0.14.0; these were documentation-only oversights, not a provider behavior change.
- provider: Fix a round of documentation and example accuracy issues found in a broader sweep: incorrect claims that some examples assume pre-existing cloud infrastructure (none do - every example provisions its own from scratch), a stale BETA label on two data-source examples, a README usage snippet pinned to an unresolvable provider version, a wrong-cloud copy-pasted header comment in `gcp-gke-basic`, undefined-variable references in two commented-out example blocks, inconsistent placeholder values, and a missing `gcp-vm-basic` README. No behavior change, docs and examples only.

### Fixed

- provider: Fix the `organization_user_workflow` example (`examples/resources/organization_user_workflow`) sending real invitation emails to a live, non-reserved domain (`company.com`) instead of the documentation-reserved `example.com` used everywhere else in this repo.

## [0.14.0] - 2026-07-20

### New Resources

- resource/anyscale_service: Add the `anyscale_service` resource to deploy an Anyscale Service and roll out new versions declaratively - a change to `ray_serve_config`, `build_id`, `compute_config_id`, or other version-defining fields rolls a new version out automatically; `terraform destroy` terminates the service and removes it.

### Added

- resource/anyscale_service: Add plan-time validation that `project_id` and `compute_config_id` target the same cloud - a mismatch previously surfaced as an opaque `UNHEALTHY` service state at apply time instead of a clear error.

### Changed

- resource/anyscale_service: Raise the default rollout_timeout from 30m to 45m to better match real-world rollout durations observed in E2E testing.

### Fixed

- resource/anyscale_compute_config: Fix `advanced_instance_config` fields shaped as a list of objects (e.g. `BlockDeviceMappings`) silently sending `null` instead of their configured value, due to a missing case for Terraform's tuple type in the shared Dynamic-value wire conversion.
- data-source/anyscale_service: Fix a crash when reading a service whose `service_observability_urls` or `primary_version` is null on the wire (e.g. a transitional or unhealthy service) - these now render as Terraform `null` instead of erroring.
- data-source/anyscale_services: Fix the same `service_observability_urls`/`primary_version` null-handling crash as `anyscale_service`.

## [0.13.4] - 2026-07-20

### Changed

- provider: Reword the cloud-resources guide's opening paragraph to lead with what it covers (provider/compute-stack support, cloud lifecycle, deprecated attributes, naming differences) instead of explaining why the guide exists (no behavior change, docs only).
- provider: Reword the compute-config guide's opening paragraph to lead with what it covers (the versioning/identity model, rename-vs-replace behavior, write-only fields, import/data-source recovery) instead of explaining why the guide exists (no behavior change, docs only).
- provider: Reword the container-images guide's opening paragraph to lead with what it covers (build vs. register, image identifiers, lifecycle behavior) instead of explaining why the guide exists (no behavior change, docs only).
- provider: Reword the project guide's opening paragraph to lead with what it covers (collaborator import recovery, the permission_level upgrade, destroy/collaborator-add timing) instead of explaining why the guide exists (no behavior change, docs only).

## [0.13.3] - 2026-07-19

### Security

- provider: Bump golang.org/x/crypto to v0.54.0, resolving 13 open Dependabot alerts (7 critical) against the indirect dependency.

## [0.13.2] - 2026-07-19

### Added

- provider: Add a "Create a VM Cloud" getting-started guide — a narrated walkthrough building up the `aws-vm-basic` all-in-one AWS VM cloud example (which gains a companion README) (no behavior change, docs only).
- provider: Add a "Create a Kubernetes Cloud" getting-started guide — the AWS EKS walkthrough, including EKS Pod Identity, the Anyscale Operator, and the two-apply Envoy Gateway install (no behavior change, docs only).
- provider: Add a "Kitchen Sink" tour guide covering the full `examples/kitchen-sink` configuration — every resource and data source the provider registers (no behavior change, docs only).

### Changed

- provider: Rename the cloud-resources guide's "Deprecated attributes" heading to "Deprecated and removed attributes" and add a subsection documenting v0.13.0's removal of `cloud_deployment_id` (in favor of `cloud_resource_id`), which the guide never covered (no behavior change, docs only).
- provider: Fix the cloud-resources guide's `is_k8s` section to say the attribute is on both the singular `anyscale_cloud` and plural `anyscale_clouds` data sources, not just the plural one (no behavior change, docs only).
- provider: Update the cloud-resources guide's EKS/GKE validation hedge to reflect that AWS EKS is now validated end-to-end for the fully-native Anyscale Operator install path (`examples/aws-eks-basic`, from native-B); GKE's equivalent Operator-install validation is still outstanding (no behavior change, docs only).
- provider: Correct the cloud-resources guide's "Placeholder Credentials Generated" warning claim: it now fires only for all-in-one VM clouds with underivable credentials, not universally for all-in-one clouds, since Kubernetes clouds derive a real credential from the operator identity (no behavior change, docs only).
- resource/anyscale_compute_config: Add a Compute Config guide cross-reference to the resource description, document that `enable_cross_zone_scaling` and `auto_select_worker_config` default to `false`, and tidy `min_resources`/`max_resources` and node-attribute wording.
- data-source/anyscale_compute_config: Update the nested `cloud_deployment.id` description to "The target cloud resource's ID" to match v0.13.0 terminology.
- resource/anyscale_container_image_build: Document that changing `name` or `project_id` replaces the resource (both are RequiresReplace).
- resource/anyscale_container_image_registry: Document that the resource is fully immutable — every configurable attribute requires replacement.
- provider: Correct the compute-config guide's write-only claim — only the top-level `flags`/`advanced_instance_config` are write-only; the per-node ones (nested in `head_node`/`worker_nodes`) are masked and read back from the API when set, like the other per-node fields (no behavior change, docs only).
- provider: Group the four cross-cutting reference guides (cloud-resources, compute-config, container-images, project) under a new "Behavior & Limitations" subcategory, distinct from the "Getting Started" walkthrough guides (no behavior change, docs only).

## [0.13.1] - 2026-07-19

### Changed

- resource/anyscale_project: Document that `cloud_id` stays `null` in state when the project is configured via `cloud_name` - unlike the `anyscale_project` data source, the resolved cloud ID is used once to create the project and never written back to `cloud_id` (no behavior change, docs only).
- data-source/anyscale_projects: Document that `name_contains` matches case-insensitively (no behavior change, docs only).
- data-source/anyscale_organization_user: Reword the deprecated `permission_level` and its replacement `base_role` to state the deprecation directly ("deprecated in favor of") rather than the prior forward-looking "backend is moving toward/away from" hedge (no behavior change, docs only).
- data-source/anyscale_organization_users: Same `permission_level`/`base_role` wording clarification as the `anyscale_organization_user` data source (no behavior change, docs only).
- resource/anyscale_cloud: The "compute_stack is required when using embedded config" error and its schema description now correctly list `kubernetes_config` alongside `aws_config`/`gcp_config` as a valid embedded config that satisfies the requirement (no validation logic change - `kubernetes_config` was already accepted, the message just didn't say so).

### Fixed

- resource/anyscale_cloud: Fix a misleading credentials warning (e.g. "set aws_config.controlplane_iam_role_arn") that fired on every correctly-configured Kubernetes-compute cloud, which has no `aws_config`/`gcp_config` at all by design; Kubernetes clouds now derive a credentials placeholder from `kubernetes_config.anyscale_operator_iam_identity` instead. On GCP this also fixes a real functional bug, not just the warning: the previous placeholder was not valid JSON, which made all-in-one GCP+Kubernetes cloud creation fail outright against the Anyscale API.
- provider: correct several misleading attribute descriptions in the published docs - the deprecated kubernetes_config fields (namespace, ingress_host, cluster_name, context, kubeconfig_path) are now documented as inert (no effect), and the compute_config data source no longer claims flags/advanced_instance_config are unexposed (they are, per node).
- resource/anyscale_organization_collaborator: `base_role`'s description had the derivation direction backwards - it now correctly says the backend derives `base_role` from `permission_level` on every read, not the reverse.
- resource/anyscale_project: `is_default`'s description incorrectly said "the default project for the organization"; Anyscale creates one default project per cloud, not per organization - corrected.
- data-source/anyscale_project: `is_default`'s description incorrectly said "the default project for the organization"; Anyscale creates one default project per cloud, not per organization - corrected, same fix as the `anyscale_project` resource.
- data-source/anyscale_projects: Same `is_default` per-cloud-not-per-organization fix as the `anyscale_project` data source and resource.

## [0.13.0] - 2026-07-18

### Breaking Changes

- resource/anyscale_cloud: `cloud_deployment_id` is removed - the Anyscale API stopped populating it, and `cloud_resource_id` (added in the previous release) is its full replacement; to migrate, replace any reference to `cloud_deployment_id` in your configuration or outputs with `cloud_resource_id` and re-run `terraform plan`.
- resource/anyscale_cloud_resource: `cloud_deployment_id` is removed for the same reason as `anyscale_cloud`; to migrate, replace any reference to it with the already-existing `cloud_resource_id` attribute and re-run `terraform plan`.
- data-source/anyscale_cloud: `cloud_deployment_id` is removed for the same reason as the `anyscale_cloud` resource; to migrate, replace any reference to it with the already-existing `cloud_resource_id` attribute and re-run `terraform plan`.

### Added

- resource/anyscale_cloud: Add a `cloud_resource_id` attribute exposing the populated identifier for the cloud's default resource - the value `cloud_deployment_id` was originally meant to carry before the API stopped populating it. This is what you pass to the Anyscale operator during installation for a K8S cloud.
- data-source/anyscale_cloud: Add the same `cloud_resource_id` attribute as the `anyscale_cloud` resource (not added to the plural `anyscale_clouds` data source, to avoid an extra API call per cloud in the result list).

### Changed

- resource/anyscale_cloud: Document a known limitation on GCP where `file_storage.mount_path` is silently overwritten by the backend with the auto-discovered Filestore share name when `mount_targets` is not also set; because `file_storage` is deliberately not refreshed from the API on read, Terraform state keeps showing the originally configured value indefinitely after the backend overwrites it, and `terraform plan` will not surface the drift (no behavior change, docs only).
- resource/anyscale_cloud_resource: Document the same GCP `file_storage.mount_path` known limitation as `anyscale_cloud` (no behavior change, docs only).
- provider: Fix two stray README references to the old "Split Deployment" pattern name, now "Multi-Resource Cloud Pattern" everywhere else (no behavior change, docs only).
- data-source/anyscale_clouds: Update the description noting `cloud_resource_id` is omitted from this list data source, since the sibling `cloud_deployment_id` it used to be mentioned alongside is now removed entirely (no behavior change, docs only).

### Fixed

- data-source/anyscale_cloud: Fix `cloud_deployment_id` surfacing as an empty string instead of `null` when the cloud's default resource has no deployment ID (the common case, since the field is deprecated and no longer populated by the API).
- resource/anyscale_cloud: Document the IAM trust policy `anyscale_operator_iam_identity` requires on AWS EKS - the role must trust `pods.eks.amazonaws.com` via an `aws_eks_pod_identity_association`; a node group's own IAM role will not work, since node roles trust `ec2.amazonaws.com` instead, and this cannot be validated at `terraform plan` because the provider has no visibility into a role's trust policy.
- resource/anyscale_cloud_resource: Document the same AWS EKS IAM trust policy requirement for `anyscale_operator_iam_identity` as `anyscale_cloud`.

## [0.12.1] - 2026-07-17

### Changed

- resource/anyscale_cloud: Fix a dead documentation link on `enable_system_cluster` and a self-contradictory `cloud_deployment_id` description; link AWS/GCP configuration, IAM, service account, storage, and Kubernetes schema descriptions to real Anyscale documentation instead of bare CLI references.
- resource/anyscale_cloud_resource: Link AWS/GCP configuration, IAM, service account, storage, and Kubernetes schema descriptions to real Anyscale documentation instead of bare CLI references.
- resource/anyscale_organization_collaborator: Link the directory-sync error guidance to the Anyscale policy CLI documentation.
- provider: Link the `token` attribute and Authentication guide section to the Anyscale API keys documentation.
- resource/anyscale_cloud: Add usage-contract facts to schema descriptions - `external_id`'s required format, MemoryDB/Memorystore TLS requirements and endpoint formats, `subnet_names`'s single-subnet requirement, `file_storage`'s fallback behavior when omitted, and `security_group_ids`'s minimum required rules - plus short notes on `is_private_cloud`'s networking implications and `region`'s China/GovCloud exclusion.
- resource/anyscale_cloud_resource: Add the same usage-contract facts as `anyscale_cloud` to matching schema descriptions (`external_id` format, MemoryDB/Memorystore TLS requirements, `subnet_names` cardinality, `file_storage` fallback behavior, `security_group_ids` requirements, `is_private`/`region` notes).

### Fixed

- resource/anyscale_cloud: `file_storage.mount_path` now produces a clear plan-time error when set on AWS or Kubernetes PVC/CSI storage, where the value was always silently ignored; it remains accepted on GCP and Azure/Generic.
- resource/anyscale_cloud_resource: `file_storage.mount_path` now produces a clear plan-time error when set on AWS or Kubernetes PVC/CSI storage, where the value was always silently ignored; it remains accepted on GCP and Azure/Generic.
- resource/anyscale_cloud: `subnet_names` (GCP) and `subnet_ids`/`subnet_ids_to_az` (AWS) now produce a clear plan-time error when set on Kubernetes compute; previously these were silently mishandled - corrupting the cluster's networking (`subnet_names`, `subnet_ids_to_az`) or surfacing a confusing zone-count error (`subnet_ids`) - rather than being clearly rejected.
- resource/anyscale_cloud_resource: `subnet_names` (GCP) and `subnet_ids`/`subnet_ids_to_az` (AWS) now produce a clear plan-time error when set on Kubernetes compute; previously these were silently mishandled - corrupting the cluster's networking (`subnet_names`, `subnet_ids_to_az`) or surfacing a confusing zone-count error (`subnet_ids`) - rather than being clearly rejected.

## [0.12.0] - 2026-07-16

### Added

- resource/anyscale_cloud: Add `is_default` (Computed) reporting whether this cloud is the organization's default cloud.

### Changed

- resource/anyscale_cloud: Add a live `enable_system_cluster` example to the registry docs and the Cloud Resources guide, and simplify its schema description by removing the standalone drift-detection callout - it behaves like any other cloud-level setting (no behavior change, docs only).
- resource/anyscale_cloud: Rename the "Split Deployment Pattern" naming used across the registry example, the Cloud Resources guide, and the `credentials` schema description to "Multi-Resource Cloud Pattern" for clarity (no behavior change, docs only).

## [0.11.0] - 2026-07-16

### Breaking Changes

- resource/anyscale_cloud: azure_config is reduced from subscription_id, resource_group, vnet_name, subnet_name, and managed_identity_id to a single tenant_id field, matching the real Anyscale API shape (the removed fields never worked - every apply using them errored); if your configuration referenced any of the removed fields, delete them and set tenant_id instead.

### Added

- resource/anyscale_cloud: Add support for Azure Kubernetes Service (AKS) clouds (cloud_provider = AZURE with compute_stack = K8S); Azure VM-stack clouds remain unsupported.
- resource/anyscale_cloud_resource: Add azure_config (tenant_id) and support for Azure Kubernetes Service (AKS) clouds via the split deployment pattern; Azure VM-stack remains unsupported and fails at plan time.

### Changed

- resource/anyscale_cloud: Add a GKE (Google Kubernetes Engine) example and bring the AWS EKS example up to parity by demonstrating file_storage and redis_endpoint, neither previously shown despite already being fully supported (no behavior change, docs only).
- resource/anyscale_cloud_resource: Add a GKE (Google Kubernetes Engine) example, matching the parity work done on anyscale_cloud's registry example (no behavior change, docs only).

### Fixed

- resource/anyscale_cloud: Azure VM-stack (and any invalid Azure config) now fails at plan time with a clear error instead of creating a broken, non-functional cloud object before erroring at apply.
- resource/anyscale_cloud_resource: Azure VM-stack (and any invalid Azure config) now fails at plan time with a clear error instead of creating a broken, non-functional cloud object before erroring at apply.
- resource/anyscale_cloud: persistent_volume_claim and csi_ephemeral_volume_driver can no longer both be set at once; terraform plan now rejects this combination before apply, matching the backend's own rejection.
- resource/anyscale_cloud_resource: persistent_volume_claim and csi_ephemeral_volume_driver can no longer both be set at once; terraform plan now rejects this combination before apply, matching the backend's own rejection.
- resource/anyscale_cloud: kubernetes_config.redis_endpoint can no longer conflict with aws_config.memorydb_cluster_endpoint or gcp_config.memorystore_endpoint; terraform plan now rejects this combination before apply.
- resource/anyscale_cloud_resource: kubernetes_config.redis_endpoint can no longer conflict with aws_config.memorydb_cluster_endpoint or gcp_config.memorystore_endpoint; terraform plan now rejects this combination before apply.
- resource/anyscale_cloud: compute_stack now validates against VM or K8S; an unrecognized value now produces a clear plan-time error instead of silently defaulting to VM.
- resource/anyscale_cloud_resource: compute_stack now validates against VM or K8S; an unrecognized value now produces a clear plan-time error instead of silently defaulting to VM.
- resource/anyscale_cloud: object_storage.bucket_name no longer produces a spurious plan diff or forces a replacement when the same bucket is referenced with vs. without its provider scheme prefix (s3://, gs://); a bare name and its scheme-prefixed form are now treated as the same bucket. Pre-existing bug, not a regression from this release.
- resource/anyscale_cloud_resource: object_storage.bucket_name no longer produces a spurious plan diff or forces a replacement when the same bucket is referenced with vs. without its provider scheme prefix (s3://, gs://); a bare name and its scheme-prefixed form are now treated as the same bucket. Pre-existing bug, not a regression from this release.
- resource/anyscale_cloud: importing a Kubernetes-backed cloud now correctly reads compute_stack from the cloud's actual primary resource, instead of a cloud-level derived field that can default to VM on a cold or externally-created import. Pre-existing bug, not a regression from this release.
- resource/anyscale_cloud_resource: importing a Kubernetes-backed cloud now correctly reads compute_stack from the cloud's actual primary resource, instead of a cloud-level derived field that can default to VM on a cold or externally-created import. Pre-existing bug, not a regression from this release.
- resource/anyscale_cloud_resource: the registry example for the AWS Kubernetes split pattern was missing cloud_provider and an aws_config block, which the schema requires for K8S; it would have failed at apply. Pre-existing since PR #46, not a regression from this release.

## [0.10.0] - 2026-07-15

### Added

- resource/anyscale_cloud: Add `enable_system_cluster`, an Optional bool to enable the system cluster for task/actor observability dashboards. Deliberately not Computed - the backend has no side-effect-free way to read back the current state, so this attribute does not detect drift if toggled outside Terraform (documented inline on the attribute).

## [0.9.1] - 2026-07-15

### Fixed

- resource/anyscale_cloud: Fix `auto_add_user`, `enable_lineage_tracking`, and `enable_log_ingestion` being silently ignored when set to `true` in a brand-new cloud's very first apply, since they were previously only ever applied on Update; this could surface as `Provider produced inconsistent result after apply` on Create. All three now apply correctly at Create as well as Update.

## [0.9.0] - 2026-07-15

### Added

- resource/anyscale_organization_collaborator: Add `base_role` and `additional_roles`, the same current role-model fields already exposed by anyscale_organization_user and anyscale_organization_users, for read-only visibility into a collaborator's full current role picture; `permission_level` remains the only field you set to change it.

### Changed

- resource/anyscale_organization_collaborator: Update failure and removal-failure error messages to show the Anyscale API's own detail text directly instead of a raw status-code wrapper, and add a hint pointing at `anyscale policy set` when the organization manages permissions via directory sync, since this resource cannot manage collaborators there.
- data-source/anyscale_organization_user: Remove the BETA label now that the role model it exposes is the current source of truth; add a short migration note pointing from `permission_level` to `base_role` and `additional_roles`.
- data-source/anyscale_organization_users: Same BETA-label removal and migration note as anyscale_organization_user.
- resource/anyscale_organization_collaborator: Reword the `additional_roles` description to lead with what it actually does, restrict specific permissions the base role would otherwise grant, rather than reading as added capability; matches the wording now used on the data-source side.
- data-source/anyscale_organization_user: Same `additional_roles` wording correction as the collaborator resource (and anyscale_organization_users, which shares this description).
- resource/anyscale_organization_invitation: Add a warning clarifying that destroying a pending invitation revokes it, but destroying an already-accepted invitation does not remove the resulting member or revoke their access - use anyscale_organization_collaborator for that (no behavior change, docs only).
- resource/anyscale_organization_collaborator: Cross-reference the invitation resource's lighter destroy semantics in this resource's own destroy warning, so the asymmetry between the two is clear from either page (no behavior change, docs only).
- resource/anyscale_organization_invitation: Document that re-inviting an email with a still-pending invitation silently invalidates the old invitation and creates a new one, and that the old invitation's status will read as expired afterward, not as an error (no behavior change, docs only).
- data-source/anyscale_user: Cross-reference the role-model vocabulary in the `organization_permission_level` description - note that `/api/v2/userinfo` has no equivalent to `base_role`/`additional_roles`, and point to `anyscale_organization_user` for the full role picture of an arbitrary user (no behavior change, docs only).

### Fixed

- data-source/anyscale_organization_user: Fix `additional_roles` reading back empty for every user regardless of their real roles, present since 0.7.0; it now correctly reflects a user's actual additional roles.
- data-source/anyscale_organization_users: Fix the same always-empty `additional_roles` bug as anyscale_organization_user, present since 0.7.0, using the same corrected read path.
- resource/anyscale_organization_invitation: Fix `terraform apply` failing with "Provider produced inconsistent result after apply" on any Create where `email` contains an uppercase letter, present since v0.1.0; the configured casing is now preserved in state, and a later edit that only changes casing no longer forces the invitation to be replaced, which would have revoked and resent it.
- resource/anyscale_organization_invitation: Creating an invitation for an email that is already an organization member now returns a clear, actionable error instead of a raw API error.
- resource/anyscale_organization_collaborator: Remove the fictional `permission_level` argument from the Create-time guidance error, which incorrectly told users to set it on anyscale_organization_invitation; that resource has never had such an attribute.
- data-source/anyscale_organization_users: Fix the bundled example crashing on `length(additional_roles)` now that `additional_roles` can be null for a collaborator with no `user_id`; the example now guards for null before checking length.

## [0.8.0] - 2026-07-14

### New Data Sources

- data-source/anyscale_service: adds a data source to look up a single Anyscale Service by ID or name.
- data-source/anyscale_services: adds a data source to list and filter Anyscale Services.

### Changed

- data-source/anyscale_container_image: Document that looking up by `name` returns the most recently modified match when multiple container images share a name (no behavior change, docs only - the resolution rule already worked this way).
- data-source/anyscale_compute_config: Document that looking up by `name` returns the most recently created match when multiple compute configs share a name (no behavior change, docs only - the resolution rule already worked this way).
- data-source/anyscale_compute_config: Look up compute configs by ID via `api/v2/compute_templates` instead of the deprecated `ext/v0/cluster_computes` endpoint; behavior is unchanged.
- data-source/anyscale_compute_config: Search compute configs by name/version via `api/v2/compute_templates/search` instead of the deprecated `ext/v0/cluster_computes/search` endpoint; behavior is unchanged, including still returning archived configs.

### Fixed

- resource/anyscale_cloud: Fix the by-name adopt check (used to recover from an interrupted create) to scan every page of existing clouds instead of only the first, and to error - naming the conflicting cloud ids and how to resolve them via `terraform import` - instead of silently adopting an arbitrary one when multiple clouds already share the same name.
- resource/anyscale_organization_invitation: Remove the fictional `permission_level` argument from the resource's documentation and examples; it was never a real schema attribute, so copying the previous example verbatim into a real configuration failed `terraform validate` with an unsupported argument error.

## [0.7.0] - 2026-07-13

### Added

- data-source/anyscale_cloud: adds `is_k8s`, `availability_zones`, `version`, and `external_id` (`external_id` is `null` when not set).
- data-source/anyscale_clouds: adds `availability_zones`, `version`, and `external_id` (`external_id` is `null` when not set).
- data-source/anyscale_organization_user: adds `base_role` and `additional_roles`, the current source of role information on the backend; `permission_level` is being deprecated in their favor.
- data-source/anyscale_organization_users: adds `base_role` and `additional_roles`, matching `anyscale_organization_user`.
- data-source/anyscale_container_images: adds `image_uri`, available at no extra cost per item since it comes from the same build summary each item already carries.
- data-source/anyscale_container_images: adds `image_name_contains` and `cloud_id` filter arguments. `image_name_contains` matches the underlying base or BYOD image name, distinct from the existing `name_contains`, which matches the user-given template name.
- data-source/anyscale_container_image: adds `cloud_id`, `is_default`, `is_experimental`, `last_modified_at`, and `build_error_message`. `build_error_message` is singular-only; it comes from the full per-build lookup that only this data source makes.
- data-source/anyscale_container_images: adds `cloud_id`, `is_default`, `is_experimental`, and `last_modified_at`.

### Changed

- data-source/anyscale_cloud: the error shown when a by-name lookup fails due to an API error now uses the title "API Request Failed" instead of "Cloud Lookup Failed", matching the wording used elsewhere in the provider; the error detail message is unchanged.
- data-source/anyscale_organization: the error shown when fetching organization info fails now uses the title "API Request Failed" instead of "Organization Lookup Failed", matching the wording used elsewhere in the provider.
- data-source/anyscale_organization_user: the error shown when looking up a user fails now uses the title "API Request Failed" instead of "User Lookup Failed", matching the wording used elsewhere in the provider.
- data-source/anyscale_user: four previously distinct error titles for a failed lookup (a fetch failure, a response-read failure, a bad status code, and a JSON parse failure) now all use the single "API Request Failed" title, matching the wording used elsewhere in the provider.
- data-source/anyscale_user: a failure to fetch `user_group_ids` (including a genuine network failure, not just a bad response) now leaves it `null` instead of failing the entire read; previously, only a bad response or unparseable data degraded gracefully to an empty list, while a network-level failure failed the whole data source. `user_group_ids` is `null` when it could not be determined, and empty only when the user genuinely belongs to no groups.

### Removed

- provider: the example directories `examples/data-sources/anyscale_global_resource_scheduler`, `examples/data-sources/anyscale_global_resource_schedulers`, and `examples/resources/anyscale_global_resource_scheduler` are deleted. The underlying resource and data sources have been disabled since PR #34 and are not in the compiled provider schema, so these examples errored with "Invalid resource/data source type" on `terraform plan` for anyone regardless of credentials; removing them has no effect on a working configuration.

### Fixed

- data-source/anyscale_clouds: the `name_contains`, `cloud_provider`, and `region` filter arguments were silent no-ops because the backend endpoint ignored all three; `name_contains` is now sent to the API as a substring filter and `cloud_provider`/`region` are now applied as client-side filters, so all three actually narrow the result set.
- data-source/anyscale_cloud: looking up a cloud by `name` only checked the first page of results, so a valid name could incorrectly resolve to "not found" once an organization has more clouds than fit on one page; the lookup now pages through all results. This also fixes the "multiple clouds found" warning, which previously compared against the total number of clouds fetched instead of the number actually matching the given name.
- data-source/anyscale_clouds: `status` and `state` now report `null` instead of an empty string when the API returns no value, matching `anyscale_cloud`'s existing behavior.
- data-source/anyscale_user: the nested `organizations[].default_cloud_id` collapsed a null value to an empty string instead of Terraform `null`; now mapped the same way `anyscale_organization` already does.
- data-source/anyscale_user: `organization_permission_level` collapsed a null value (no permission level assigned) to an empty string instead of `null`; fixed the same way. Its description also listed the wrong example values (`owner`, `admin`, `member`); the real enum is `owner`/`collaborator`.
- data-source/anyscale_user: `user_group_ids` only read the first page of `GET /api/v2/user_groups`, silently truncating the list for an organization with more groups than fit on one page; now paginates through all results.
- data-source/anyscale_organization_user: `name` collapsed a null value to an empty string instead of Terraform `null`; the adjacent `user_id` field already handled this correctly, and `name` now uses the same mapping.
- data-source/anyscale_organization_users: `name` collapsed a null value to an empty string instead of Terraform `null`, matching the same fix as `anyscale_organization_user`.
- data-source/anyscale_project: `cloud_id` collapsed a null `parent_cloud_id` to an empty string instead of Terraform `null`; now mapped via the same nullable-pointer pattern used elsewhere in the provider.
- data-source/anyscale_projects: `cloud_id` collapsed a null `parent_cloud_id` to an empty string instead of Terraform `null`, matching the same fix as `anyscale_project`.
- resource/anyscale_project: on read, `cloud_id` collapsed a null `parent_cloud_id` to an empty string instead of Terraform `null`. This only affects an already-anomalous case (a `cloud_id`-configured project whose backend cloud association is unexpectedly absent) that cannot be produced through Terraform today; a healthy project's `cloud_id` is unaffected and does not trigger a plan diff or a replacement.
- data-source/anyscale_container_image: `ray_version` reported `null` for a BYOD (Bring Your Own Docker) image whose Ray version is only available in the build's `byod_ray_version` field; now resolves from `byod_ray_version` when the standard field is absent.
- data-source/anyscale_container_image: `image_uri` used to depend on a second, per-build API call succeeding; now reads from the same build summary already available on the initial lookup, so it stays populated even when that second call fails.
- data-source/anyscale_compute_config: `versions` could never return more than the latest version, since the underlying search sent no version filter at all, which the backend treats as latest-only; now sends the documented `-2` sentinel to fetch every version.
- data-source/anyscale_compute_config: both the by-name lookup and the versions search only read the first page (10 results) of matches, so a name with more than 10 versions or anonymous variants could silently miss the real newest match or the full version history; both now page through every result.

## [0.6.0] - 2026-07-13

### New Data Sources

- data-source/anyscale_organization: Look up the connected Anyscale organization's id, name, public_identifier, and default_cloud_id.

## [0.5.1] - 2026-07-11

### Changed

- resource/anyscale_cloud: the `kubernetes_config`/`object_storage`-required validation errors for a K8S `compute_stack` now name the `cloud_provider` explicitly (e.g. "kubernetes_config is required when cloud_provider is AWS and compute_stack is K8S"), instead of the previous provider-agnostic wording; and errors expanding `aws_config`/`gcp_config`/`kubernetes_config`/`object_storage`/`file_storage` are now wrapped with a "failed to expand <field>:" prefix instead of surfacing the underlying error unwrapped.
- resource/anyscale_cloud_resource: several plan-time validation error messages were reworded to match `anyscale_cloud`'s existing phrasing as part of consolidating shared provider-config logic between the two resources: `aws_config`/`gcp_config`-required messages now say "required when cloud_provider is X and compute_stack is Y" (previously "required when using X provider with Y compute_stack"); the `kubernetes_config`/`object_storage`-required messages for K8S now name the provider explicitly, same as `anyscale_cloud`; and the azure-unsupported message now also states that `azure_config` cannot be applied, matching `anyscale_cloud`'s wording.
- resource/anyscale_organization_invitation: on a failed create, the error title/detail changed from "Error creating invitation"/"Error reading response"/"Error parsing response" (three different titles depending on the failure point) to a single consistent "API Request Failed" title with a "Failed to create invitation: <detail>" message.
- resource/anyscale_organization_collaborator: on a failed update, the error title/detail changed from "Error updating collaborator"/"Error reading response" (two different titles depending on the failure point) to a single consistent "API Request Failed" title with a "Failed to update collaborator <identity_id>: <detail>" message.
- resource/anyscale_project: the delete-time 403 retry for a recently-created project now uses a capped-exponential backoff, retrying for up to 60 seconds total, since real-world backend permission-check lag can exceed a short fixed window.

### Fixed

- data-source/anyscale_clouds: `status` and `state` attribute descriptions now include example values (e.g., ready/pending/failed and ACTIVE/CREATING/FAILED), matching `anyscale_cloud`.
- data-source/anyscale_container_image: Attribute descriptions no longer refer to "cluster environment" (terminology left over from before this data source was renamed) and consistently say "container image" instead.
- data-source/anyscale_container_images: The `id` attribute description no longer refers to "cluster environment"; it now says "container image", matching `anyscale_container_image`.
- resource/anyscale_cloud_resource: `cloud_provider` values that aren't canonical uppercase (e.g. `aws` instead of `AWS`) no longer silently produce an incomplete apply with the provider-specific config block (`aws_config`, `gcp_config`, etc.) left unpopulated and no error; the value is now case-normalized before matching, consistent with `anyscale_cloud`.
- resource/anyscale_project: `terraform destroy` immediately after `terraform apply` no longer intermittently fails with a spurious 403 Permission denied on delete; the provider now retries a bounded number of times for a project created in the last few minutes, since this specific error was a known backend permission-check consistency race rather than a real permission problem.
- resource/anyscale_project: deleting a project that still has active jobs or services now surfaces the friendly Project Has Active Resources error immediately, instead of being misidentified as the delete-time permission-check race and retried for up to a minute before showing the same message.
- resource/anyscale_project: adding a collaborator immediately after creating the project no longer intermittently fails with a spurious 403 Permission denied; the provider now retries this call the same way it already does for delete, since it hits the identical backend permission-check consistency race.

## [0.5.0] - 2026-07-10

### Breaking Changes

- resource/anyscale_policy_binding: This resource managed an alpha SCIM-provisioning feature that was never fully functional and has been removed; before upgrading, remove any `anyscale_policy_binding` blocks from your configuration and apply (or run `terraform destroy -target`) with your current provider version so the underlying bindings are actually cleared from Anyscale, since a plain `terraform state rm` only forgets the resource locally and leaves any real bindings in place.
- data-source/anyscale_policy_binding: This data source belonged to the same alpha SCIM-provisioning feature as the removed `anyscale_policy_binding` resource and has been removed; delete any matching `data` blocks from your configuration.
- data-source/anyscale_policy_bindings: This data source belonged to the same alpha SCIM-provisioning feature as the removed `anyscale_policy_binding` resource and has been removed; delete any matching `data` blocks from your configuration.
- data-source/anyscale_user_group: This data source surfaced SCIM-synced user groups, an alpha feature that has been removed; delete any matching `data` blocks from your configuration.
- data-source/anyscale_user_groups: This data source surfaced SCIM-synced user groups, an alpha feature that has been removed; delete any matching `data` blocks from your configuration.

## [0.4.0] - 2026-07-10

### Breaking Changes

- resource/anyscale_project: collaborator `permission_level` value `"writer"` — previously accepted by the provider schema but always rejected by the Anyscale API (HTTP 422) — is replaced by `"write"`; valid values are now `"owner"`, `"write"`, `"readonly"`. Any configuration using `"writer"` never applied successfully; update it to `"write"`.

### Changed

- resource/anyscale_project: `name` values of `"-"` or `"default"` (case-insensitive) now fail at plan time with a clear error instead of failing later at apply with a generic API error; the Anyscale API has always rejected these reserved names.
- resource/anyscale_project: deleting a project that still has running clusters or workspaces now returns a clearer "Project Has Active Resources" error instead of a generic API error; it still fails rather than being silently ignored.

### Fixed

- data-source/anyscale_project: `collaborator` now returns every collaborator across all pages of API results instead of only the first page.
- resource/anyscale_project: `terraform import` now recovers the project's real collaborator list (including the API's auto-added creator-owner collaborator) instead of always importing an empty `collaborator` block. This only applies to imports performed with this version or later; a project already imported under a prior version keeps its empty collaborator state and must be re-imported (`terraform state rm` then `terraform import` again) to pick up the fix — upgrading the provider in place or running `terraform apply -refresh-only` will not recover it.

## [0.3.4] - 2026-07-10

### Changed

- provider: Delete-failure diagnostics on anyscale_cloud, anyscale_organization_collaborator, anyscale_organization_invitation, and anyscale_policy_binding now use a shared error helpers title and wording instead of each resources own custom phrasing, with the underlying status and body unchanged and only visible on a genuine delete failure; cloud-creation polling also makes one fewer API call per iteration, a debug-only resources lookup that previously fed a log line and nothing else.

### Removed

- provider: Remove seven unused internal helper functions with no remaining callers; no user-visible behavior change.

### Fixed

- data-source/anyscale_policy_binding: Correct the `role_name` description for Cloud-scoped bindings; it previously listed `write` as a valid value, but the enforced set is `collaborator`/`readonly`.
- data-source/anyscale_policy_bindings: Correct the generic `role_name` description to list the actual valid values per resource type (`collaborator`/`readonly` for Cloud, `owner`/`write`/`readonly` for Project).

## [0.3.3] - 2026-07-10

### Fixed

- resource/anyscale_cloud: Retry the transient "still being applied, try again" 409 on `auto_add_user` updates instead of failing `terraform apply` outright; the underlying reconciliation check is organization-wide, so a pending change on an unrelated cloud could previously block an update to this one.

## [0.3.2] - 2026-07-10

### Added

- provider: Add a quick-start example (creating a minimal Compute Config) and an authentication precedence summary to the Registry index page.

### Fixed

- provider: Surface the beta-status warning on the Terraform Registry index page; previously it only appeared in the repository README, whose GitHub-style alert syntax does not render on the Registry.
- resource/anyscale_compute_config: Fix the `worker_nodes` and `auto_select_worker_config` descriptions, which incorrectly claimed omitting `worker_nodes` or enabling `auto_select_worker_config` automatically provisions workload-appropriate workers.

## [0.3.1] - 2026-07-10

### Fixed

- resource/anyscale_container_image_registry: corrected documentation that claimed `digest` is "stable across refreshes" and pinned because the resource is immutable — `digest` is actually a latest-build-derived value, like `build_id`, `revision`, and `name_version`, and can change on a later refresh if a new build supersedes this one outside Terraform; no behavior changed, only the docs.
- resource/anyscale_container_image_build: `digest` could come back empty from `Create` or a Containerfile-triggered `Update` even though the build succeeded, because the backend can report status "succeeded" a few seconds before the digest itself finishes populating. Create/Update now wait (up to 30s) for the digest to settle before returning; a still-unsettled digest after that window no longer fails the apply, it proceeds with digest left null plus a warning, and self-heals on a later refresh.
- resource/anyscale_container_image_registry: same fix as `anyscale_container_image_build` for the identical race on `Create` — `digest` could come back empty even though the underlying build succeeded. `Update` is unaffected (every optional attribute already forces replacement).

## [0.3.0] - 2026-07-09

### Breaking Changes

- resource/anyscale_container_image_registry: id now identifies the cluster environment instead of the latest build, and the redundant cluster_environment_id attribute has been removed; existing state is upgraded automatically, but external tooling reading cluster_environment_id or expecting a build ID from id (e.g. a saved terraform output) must be updated to read id instead, and terraform import now takes a cluster environment ID rather than a build ID.

### Added

- resource/anyscale_container_image_build: gains digest, the built image's content digest (e.g. sha256:...), for pinning a workload to exact image bytes rather than just a name:revision.
- resource/anyscale_container_image_registry: gains digest, the registered image's content digest (e.g. sha256:...); pinned to its last-known value between refreshes since this resource is immutable.
- data-source/anyscale_container_image: gains digest, the image's content digest (e.g. sha256:...); may be null if the image has no successful build yet.

### Fixed

- resource/anyscale_container_image_build: a cancelled build now surfaces a clear "build was cancelled" error during apply instead of "unknown build status: canceled". The backend reports the cancelled state as "canceled" (one L); the provider only recognized the two-L spelling.
- resource/anyscale_container_image_registry: ray_version left unset now correctly reflects the provider-resolved default in state instead of remaining null forever; it still resolves once at creation and won't change on later refreshes.
- data-source/anyscale_container_image: looking up an image by name now searches every page of results instead of only the first, so a match beyond the first page is no longer missed.

## [0.2.0] - 2026-07-09

### Breaking Changes

- resource/anyscale_compute_config: physical_resources is renamed to required_resources on head_node and worker_nodes to match what the API actually accepts. The backend has always rejected the old attribute name on any non-empty value, so this affects configuration text but not any resource that ever successfully applied; update the attribute name and re-run terraform plan. Existing state is upgraded automatically.
- resource/anyscale_compute_config: changing name now replaces the resource instead of silently leaving an orphaned, unmanaged duplicate compute config behind. Review the plan before applying if you are renaming an existing resource.
- resource/anyscale_cloud_resource: `name` is now a required attribute instead of an optional one the provider could compute a default for; set an explicit `name` on every `anyscale_cloud_resource` block before upgrading, since a configuration that omits it now fails `terraform plan` instead of receiving a computed value.

### Added

- resource/anyscale_compute_config: idle_termination_minutes and maximum_uptime_minutes are now settable; previously they were only readable through the data source.
- resource/anyscale_compute_config: required_resources gains cpu_architecture for selecting x86_64 or arm64.
- data-source/anyscale_compute_config: gains zones, head_node, and worker_nodes for parity with the resource.

### Deprecated

- resource/anyscale_cloud_resource: `cloud_deployment_id` is deprecated in favor of `cloud_resource_id`; the backend no longer populates it. It will be removed in a future major version.
- resource/anyscale_cloud: `cloud_deployment_id` is deprecated in favor of `anyscale_cloud_resource`'s `cloud_resource_id`; the backend no longer populates it. It will be removed in a future major version.
- data-source/anyscale_cloud: `cloud_deployment_id` is deprecated in favor of `anyscale_cloud_resource`'s `cloud_resource_id`; the backend no longer populates it. It will be removed in a future major version.
- resource/anyscale_cloud_resource: `status` is deprecated in favor of `operator_status` (identical value, and always null for VM cloud resources); it will be removed in a future major version.

### Fixed

- resource/anyscale_compute_config: changing cloud_id or cloud_name to a different cloud is now rejected with a clear error at apply time instead of silently creating an orphaned, unmanaged duplicate compute config in the new cloud. To move a compute config to a different cloud, use terraform apply -replace or taint instead of editing cloud_id or cloud_name in place. Switching between cloud_id and cloud_name for the same cloud is unaffected.
- data-source/anyscale_compute_config: enable_cross_zone_scaling now correctly reflects the actual configured value instead of always reading as false.
- resource/anyscale_compute_config: a compute config archived outside Terraform is now correctly detected on the next refresh and removed from state instead of lingering forever.
- resource/anyscale_compute_config: importing a compute config now recovers its flags and advanced_instance_config values from the backend into state instead of leaving them null; a config that already matches plans cleanly, one that omits these values now shows a clear diff instead of silently dropping them on the next apply.
- resource/anyscale_cloud_resource: Fix `terraform apply` failing when adding a second cloud resource to a cloud that already has one; Create no longer renames the new resource to match an existing resource before calling the backend, which always rejected that duplicate name.
- resource/anyscale_cloud_resource: Fix spurious `Provider returned invalid result object after apply` errors (4 diagnostics) when Create fails; `is_default`, `operator_status`, `operator_version`, and `reported_at` are now given a concrete value before Create's defensive early state save instead of being left unknown.

## [0.1.2] - 2026-07-07

### Added

- data-source/anyscale_cloud: Add compute_stack, created_at, creator_id, is_default, is_aioa, is_bring_your_own_resource, is_private_cloud, and is_private_service_cloud, matching the anyscale_clouds data source.
- resource/anyscale_cloud: Add aws_config.cluster_instance_profile_id, file_storage.persistent_volume_claim, and file_storage.csi_ephemeral_volume_driver.
- resource/anyscale_cloud_resource: Add aws_config.cluster_instance_profile_id, file_storage.persistent_volume_claim, and file_storage.csi_ephemeral_volume_driver.

### Changed

- provider: GitHub release notes are now curated from CHANGELOG.md via per-PR changelog fragments instead of auto-generated from commit messages.

### Deprecated

- resource/anyscale_cloud: kubernetes_config's namespace, ingress_host, cluster_name, context, and kubeconfig_path are deprecated; none of them are sent to the Anyscale API and they have no effect. They will be removed in a future major version - remove them from your configuration.
- resource/anyscale_cloud_resource: kubernetes_config's namespace, ingress_host, cluster_name, context, and kubeconfig_path are deprecated; none of them are sent to the Anyscale API and they have no effect. They will be removed in a future major version - remove them from your configuration.

### Fixed

- data-source/anyscale_cloud: auto_add_user, enable_lineage_tracking, enable_log_ingestion, is_empty_cloud, and cloud_deployment_id now reflect the actual cloud instead of always reading as false/null.
- resource/anyscale_cloud: terraform import no longer forces replacement of a live cloud on the next plan; aws_config, gcp_config, or kubernetes_config plus object_storage are recovered automatically for the compute stack the cloud actually uses.
- resource/anyscale_cloud_resource: terraform import no longer forces replacement of a live cloud resource on the next plan; aws_config, gcp_config, or kubernetes_config plus object_storage are recovered automatically for the compute stack the resource actually uses.
- resource/anyscale_cloud_resource: Fix a read failure for Kubernetes cloud resources once the Anyscale Operator has reported status; also adds operator_status, operator_version, and reported_at as computed attributes.
- resource/anyscale_cloud: Warn when credentials could not be determined from the configured aws_config, gcp_config, or azure_config block and a placeholder was generated, instead of silently applying with a non-functional credential.
- resource/anyscale_cloud: Fix auto_add_user, enable_lineage_tracking, and enable_log_ingestion updates, which previously failed against the real API on every apply.
- resource/anyscale_cloud: name is now immutable after creation; changing it produces a clear plan-time error and never triggers a destructive replace.
- resource/anyscale_cloud: Fix Kubernetes clouds configured only with kubernetes_config (no aws_config or gcp_config) being silently misclassified as empty and never actually provisioned.
- resource/anyscale_cloud: Fail clearly at apply time when region cannot be determined for a Kubernetes cloud, instead of submitting an invalid empty region to the API.
- resource/anyscale_cloud: Fail clearly at plan time when compute_stack is set to a non-VM value on an empty cloud (the split pattern's parent, with no embedded resource configuration), since that combination can never be honored.
- resource/anyscale_cloud_resource: Fix the import ID error message and documentation, which incorrectly referred to the name attribute as resource_name.

## [0.1.1] - 2026-07-06
<!-- changelog-gate:tag-no-heading-ok: 0.1.0 -->

**Note:** `v0.1.0` and `v0.1.1` are separate tags on the exact same commit. `v0.1.0` was this
provider's first tagged release, created before this CHANGELOG existed, so there is no `[0.1.0]`
section to write - this section documents what both tags shipped.

### 🎉 Major Framework Migration

**Migrated from Terraform Plugin SDK v2 to Terraform Plugin Framework** for improved developer experience and native HCL support.

### ✨ Added

#### Resources

- **`anyscale_cloud`**: Complete cloud infrastructure management
  - All-in-one pattern (embedded configuration)
  - Empty cloud pattern (split deployment)
  - Support for AWS, GCP, Azure providers
  - Support for VM and K8S compute stacks
  - Automatic cloud provider and region detection
  - Two-phase create with polling (create → add_resource → wait for ready)
  - Computed fields: `is_empty_cloud`, `cloud_deployment_id`

- **`anyscale_cloud_resource`**: Separate cloud resource deployment management
  - Split deployment pattern support
  - Custom import format: `cloud_id:resource_name`
  - Support for all provider configs (AWS, GCP, Azure, K8S)
  - Object storage and file storage configurations

- **`anyscale_compute_config`**: Cluster template management (migrated)
  - **Native HCL support** for `flags` and `advanced_configurations_json` (no more `jsonencode`!)
  - Same functionality as SDK v2 version with improved type safety

#### Features

- **Native HCL Syntax**: Top-level complex fields now support native Terraform syntax
  ```hcl
  # Before (SDK v2) - required jsonencode
  flags = jsonencode({
    "ray-cluster-ray-version" = "2.9.0"
  })

  # After (Framework) - native HCL!
  flags = {
    "ray-cluster-ray-version" = "2.9.0"
  }
  ```

- **Auto-Detection**: Automatic detection of:
  - Cloud provider from config blocks (aws_config → AWS, gcp_config → GCP)
  - Region from subnet zones or explicit configuration
  - Credentials from config blocks or generated placeholders

- **Flexible Deployment Patterns**:
  - **All-in-one**: Cloud + embedded config in single resource
  - **Split**: Empty cloud + separate `anyscale_cloud_resource`

- **Comprehensive Validation**:
  - Compute stack × provider compatibility validation
  - Required field validation based on deployment pattern
  - Automatic bucket prefix normalization (s3://, gs://)

#### Testing

- **Unit Tests**: 88 total tests
  - Cloud helper functions: 43 tests
  - Cloud resource expand helpers: 27 tests
  - Compute config helpers: 18 tests

- **Acceptance Tests**: 8 test scenarios
  - AWS VM basic (all-in-one)
  - AWS VM empty cloud
  - GCP VM basic
  - AWS K8S basic
  - Cloud resource AWS VM
  - Cloud resource GCP VM
  - Cloud resource K8S
  - Cloud resource with file storage

- **Integration Tests**: Full end-to-end AWS provisioning

### 🔄 Changed

#### Schema Updates

**anyscale_cloud** (previously SDK v2 version):
- Renamed fields (backward compatible in state):
  - `anyscale_iam_role_id` → `controlplane_iam_role_arn`
  - `instance_iam_role_id` → `dataplane_iam_role_arn`
  - `s3_bucket_id` → Moved to `object_storage.bucket_name`

- Restructured nested blocks:
  - `aws_config`: Now uses `subnet_ids_to_az` map instead of separate lists
  - Added `object_storage` and `file_storage` blocks
  - Added `kubernetes_config` for K8S deployments

- New computed fields:
  - `is_empty_cloud`: Boolean indicating if cloud has embedded config
  - `cloud_deployment_id`: Deployment ID (may be null for empty clouds)

**anyscale_compute_config**:
- `flags`: Now supports native HCL (previously required `jsonencode`)
- `advanced_configurations_json`: Now supports native HCL
- Type safety improved with stronger typing

#### Provider Behavior

- **Two-Phase Create**: All-in-one clouds now automatically:
  1. Create minimal cloud (POST /api/v2/clouds)
  2. Add resource deployment (PUT /api/v2/clouds/{id}/add_resource)
  3. Poll until state=ACTIVE and status=ready (up to 30 minutes)
  4. Read final state

- **Authentication**: Order remains the same (token → env var → credentials file)

- **API Client**: Enhanced logging with debug-level request/response tracking

### 🗑️ Removed

- **timeouts blocks**: No longer supported (SDK v2 specific)
  ```hcl
  # Remove this:
  timeouts {
    create = "30m"
    update = "10m"
    delete = "10m"
  }
  ```
  Framework uses internal timeout management instead.

### 🐛 Fixed

- **Compute Stack Apply Drift**: Fixed "Provider produced inconsistent result after apply" on `anyscale_cloud`
  - `compute_stack` is now `Optional` + `Computed` with `UseStateForUnknown`, matching the existing `cloud_provider`/`region` pattern
  - Configs that omit `compute_stack` now apply cleanly instead of erroring; the server-derived value stays stable across subsequent plans

- **Cloud Resource Region Apply Drift**: Fixed the same "inconsistent result after apply" pattern on `anyscale_cloud_resource`
  - `region` is now `Optional` + `Computed` with `UseStateForUnknown`

- **Compute Config Lookup by Name**: Fixed `anyscale_compute_config` data source lookups by name always failing with "unexpected status 422"
  - Removed an `archive_status` field from the search request that the API has never accepted
  - Affected any lookup by `name` (with or without `versions`); lookups by `id` were unaffected

- **Compute Config Apply Drift**: Fixed "Provider returned invalid result object after apply" on `anyscale_compute_config`
  - `head_node.resources` and `worker_nodes[].resources` were already correctly schema'd, but `Create` never populated them from the API response, leaving them unknown; `Create` now populates them like `Read` does
  - `cloud_resource` was incorrectly `Optional` + `Computed`, but the API never echoes it back when omitted; changed to `Optional`-only so it no longer waits on a value that never arrives

- **CloudDeploymentID State**: Fixed "unknown value after apply" error
  - CloudDeploymentID now properly initialized to known null value
  - Updated during add_resource if deployment succeeds

- **Schema Validation**: Fixed Required vs Optional in nested blocks
  - SingleNestedBlock attributes changed from Required to Optional
  - Block-level validation moved to runtime checks

- **API Request Validation**: Removed invalid fields from add_resource request
  - `auto_add_user`, `lineage_tracking_enabled`, `is_aggregated_logs_enabled` moved to cloud creation only

- **Bucket Prefix Normalization**: Automatic addition of s3:// and gs:// prefixes

### 📦 Dependencies

- Added: `github.com/hashicorp/terraform-plugin-framework` v1.14.0+
- Added: `github.com/hashicorp/terraform-plugin-testing` v1.14.0
- Removed: `github.com/hashicorp/terraform-plugin-sdk/v2` (fully migrated)

### 🔐 Security

- Credential handling improved with unique placeholder generation
- External IDs properly validated and generated
- Sensitive fields (credentials, tokens) marked appropriately in schema

### 📚 Documentation

- Complete README rewrite with framework migration guide
- Examples updated to remove SDK v2 syntax (timeouts blocks)
- Added examples for all deployment patterns:
  - AWS VM (all-in-one)
  - GCP VM
  - AWS EKS (K8S)
  - Empty cloud + cloud_resource (split pattern)

### ⚡ Performance

- Framework provides better plan performance with type-safe operations
- Reduced JSON marshaling overhead with native types
- Improved error messages with structured diagnostics

### 🔧 Breaking Changes

#### State Migration

**No state migration required!** The framework provider can read SDK v2 state. Existing resources continue working.

#### Configuration Changes

1. **Remove timeouts blocks**:
   ```hcl
   # OLD (SDK v2) - remove this
   resource "anyscale_cloud" "example" {
     # ...
     timeouts {
       create = "30m"
     }
   }

   # NEW (Framework) - no timeouts block
   resource "anyscale_cloud" "example" {
     # ...
   }
   ```

2. **Update native HCL syntax** (optional but recommended):
   ```hcl
   # OLD (SDK v2) - still works but deprecated
   flags = jsonencode({
     "ray-cluster-ray-version" = "2.9.0"
   })

   # NEW (Framework) - native HCL syntax
   flags = {
     "ray-cluster-ray-version" = "2.9.0"
   }
   ```

3. **Update field names for anyscale_cloud** (if using new version):
   ```hcl
   # OLD field names (SDK v2)
   aws_config {
     anyscale_iam_role_id = "arn:..."
     instance_iam_role_id = "arn:..."
     s3_bucket_id         = "my-bucket"
   }

   # NEW field names (Framework)
   aws_config {
     controlplane_iam_role_arn = "arn:..."
     dataplane_iam_role_arn    = "arn:..."
   }
   object_storage {
     bucket_name = "my-bucket"
   }
   ```

### 📊 Migration Path

1. **Update provider configuration** in `.terraformrc` (for local dev)
2. **Remove timeouts blocks** from all resources
3. **Optional**: Update to native HCL syntax for `flags` and `advanced_configurations_json`
4. **Run `terraform plan`** to verify no unexpected changes
5. **Test**: Run `terraform apply` on non-production first

### 🧪 Testing

To run the full test suite:

```bash
# Unit tests
make test

# Acceptance tests (requires AWS/GCP credentials)
TF_ACC=1 go test ./... -v

# Integration test
make test-aws-vm-basic
```

### 🎯 Highlights

**Native HCL is the star of this release!** No more `jsonencode()` for `flags` and `advanced_configurations_json`. This was the #1 requested feature and improves the developer experience significantly.

### Since the framework migration

- **Added**: `redis_endpoint` on `kubernetes_config` (`anyscale_cloud`, `anyscale_cloud_resource`) for Ray GCS fault tolerance on K8s clouds.
- **Added**: Terraform Registry publishing pipeline (GoReleaser config + `terraform-registry-manifest.json`) so tagged releases can be published to the Registry.
- **Removed**: `anyscale_global_resource_scheduler` resource and data sources are temporarily disabled (not registered with the provider) pending a backend API rework. Existing configurations referencing them will fail to plan until they're reinstated.
- **Fixed**: apply-time drift on several server-inferred attributes; hardened `CheckDestroy`/sweeper handling for container image resources.
- **Fixed**: a hardcoded 30-second HTTP client timeout caused `anyscale_cloud`'s `add_resource` call to fail on every real cloud creation (the exact path the quickstart examples exercise). The client no longer times out before the API responds.
- **Fixed**: `kubernetes_config` and `file_storage` attributes on both `anyscale_cloud` and `anyscale_cloud_resource` caused a perpetual plan diff that never converged (`Update` never called the API for these, and the attributes weren't marked to require replacement).
- **Fixed**: `anyscale_project.description` no longer forces the entire project to be destroyed and recreated when the server generates or changes it; it now updates in place.
- **Fixed**: `anyscale_cloud` now returns a clear error for `azure_config` instead of silently creating an unconfigured cloud.
- **Fixed**: "inconsistent result after apply" errors on `anyscale_compute_config` (worker group names, and CPU/GPU resource-key casing) and `anyscale_organization_collaborator` (`created_at` is now treated as write-once instead of being re-read on every apply).
- **Fixed**: pagination across the provider only ever returned the first 50 items — affected organization users, organization collaborators, project collaborators, and cloud resources. All list/lookup paths now paginate fully.
- **Changed**: `anyscale_organization_collaborator` now documents prominently that `terraform destroy` (including as part of tearing down a larger configuration) really does remove the user from the organization, not just from state — use `terraform state rm` if you only want Terraform to stop managing an existing collaborator.

---

## [0.0.1-dev] - Draft, never published (SDK v2 baseline)
<!-- changelog-gate:no-tag-ok -->

### Added

- Initial release with Terraform Plugin SDK v2
- `anyscale_cloud` resource (AWS VM only)
- `anyscale_compute_config` resource
- Basic authentication support

### Notes

This version used Terraform Plugin SDK v2 and required `jsonencode()` for complex fields.

---

[Unreleased]: https://github.com/anyscale/terraform-provider-anyscale/compare/v0.52.1...HEAD
[0.52.1]: https://github.com/anyscale/terraform-provider-anyscale/releases/tag/v0.52.1
[0.52.0]: https://github.com/anyscale/terraform-provider-anyscale/releases/tag/v0.52.0
[0.51.0]: https://github.com/anyscale/terraform-provider-anyscale/releases/tag/v0.51.0
[0.50.3]: https://github.com/anyscale/terraform-provider-anyscale/releases/tag/v0.50.3
[0.50.2]: https://github.com/anyscale/terraform-provider-anyscale/releases/tag/v0.50.2
[0.50.1]: https://github.com/anyscale/terraform-provider-anyscale/releases/tag/v0.50.1
[0.50.0]: https://github.com/anyscale/terraform-provider-anyscale/releases/tag/v0.50.0
[0.49.0]: https://github.com/anyscale/terraform-provider-anyscale/releases/tag/v0.49.0
[0.48.1]: https://github.com/anyscale/terraform-provider-anyscale/releases/tag/v0.48.1
[0.48.0]: https://github.com/anyscale/terraform-provider-anyscale/releases/tag/v0.48.0
[0.47.1]: https://github.com/anyscale/terraform-provider-anyscale/releases/tag/v0.47.1
[0.47.0]: https://github.com/anyscale/terraform-provider-anyscale/releases/tag/v0.47.0
[0.46.0]: https://github.com/anyscale/terraform-provider-anyscale/releases/tag/v0.46.0
[0.45.0]: https://github.com/anyscale/terraform-provider-anyscale/releases/tag/v0.45.0
[0.43.6]: https://github.com/anyscale/terraform-provider-anyscale/releases/tag/v0.43.6
[0.43.5]: https://github.com/anyscale/terraform-provider-anyscale/releases/tag/v0.43.5
[0.43.4]: https://github.com/anyscale/terraform-provider-anyscale/releases/tag/v0.43.4
[0.43.3]: https://github.com/anyscale/terraform-provider-anyscale/releases/tag/v0.43.3
[0.43.2]: https://github.com/anyscale/terraform-provider-anyscale/releases/tag/v0.43.2
[0.43.1]: https://github.com/anyscale/terraform-provider-anyscale/releases/tag/v0.43.1
[0.43.0]: https://github.com/anyscale/terraform-provider-anyscale/releases/tag/v0.43.0
[0.42.0]: https://github.com/anyscale/terraform-provider-anyscale/releases/tag/v0.42.0
[0.41.0]: https://github.com/anyscale/terraform-provider-anyscale/releases/tag/v0.41.0
[0.40.0]: https://github.com/anyscale/terraform-provider-anyscale/releases/tag/v0.40.0
[0.39.0]: https://github.com/anyscale/terraform-provider-anyscale/releases/tag/v0.39.0
[0.38.0]: https://github.com/anyscale/terraform-provider-anyscale/releases/tag/v0.38.0
[0.37.0]: https://github.com/anyscale/terraform-provider-anyscale/releases/tag/v0.37.0
[0.36.1]: https://github.com/anyscale/terraform-provider-anyscale/releases/tag/v0.36.1
[0.36.0]: https://github.com/anyscale/terraform-provider-anyscale/releases/tag/v0.36.0
[0.35.0]: https://github.com/anyscale/terraform-provider-anyscale/releases/tag/v0.35.0
[0.34.1]: https://github.com/anyscale/terraform-provider-anyscale/releases/tag/v0.34.1
[0.34.0]: https://github.com/anyscale/terraform-provider-anyscale/releases/tag/v0.34.0
[0.33.0]: https://github.com/anyscale/terraform-provider-anyscale/releases/tag/v0.33.0
[0.32.0]: https://github.com/anyscale/terraform-provider-anyscale/releases/tag/v0.32.0
[0.31.2]: https://github.com/anyscale/terraform-provider-anyscale/releases/tag/v0.31.2
[0.31.1]: https://github.com/anyscale/terraform-provider-anyscale/releases/tag/v0.31.1
[0.31.0]: https://github.com/anyscale/terraform-provider-anyscale/releases/tag/v0.31.0
[0.30.0]: https://github.com/anyscale/terraform-provider-anyscale/releases/tag/v0.30.0
[0.29.0]: https://github.com/anyscale/terraform-provider-anyscale/releases/tag/v0.29.0
[0.28.3]: https://github.com/anyscale/terraform-provider-anyscale/releases/tag/v0.28.3
[0.28.2]: https://github.com/anyscale/terraform-provider-anyscale/releases/tag/v0.28.2
[0.28.1]: https://github.com/anyscale/terraform-provider-anyscale/releases/tag/v0.28.1
[0.28.0]: https://github.com/anyscale/terraform-provider-anyscale/releases/tag/v0.28.0
[0.27.1]: https://github.com/anyscale/terraform-provider-anyscale/releases/tag/v0.27.1
[0.27.0]: https://github.com/anyscale/terraform-provider-anyscale/releases/tag/v0.27.0
[0.26.0]: https://github.com/anyscale/terraform-provider-anyscale/releases/tag/v0.26.0
[0.25.1]: https://github.com/anyscale/terraform-provider-anyscale/releases/tag/v0.25.1
[0.25.0]: https://github.com/anyscale/terraform-provider-anyscale/releases/tag/v0.25.0
[0.24.1]: https://github.com/anyscale/terraform-provider-anyscale/releases/tag/v0.24.1
[0.24.0]: https://github.com/anyscale/terraform-provider-anyscale/releases/tag/v0.24.0
[0.23.0]: https://github.com/anyscale/terraform-provider-anyscale/releases/tag/v0.23.0
[0.22.0]: https://github.com/anyscale/terraform-provider-anyscale/releases/tag/v0.22.0
[0.21.0]: https://github.com/anyscale/terraform-provider-anyscale/releases/tag/v0.21.0
[0.20.0]: https://github.com/anyscale/terraform-provider-anyscale/releases/tag/v0.20.0
[0.19.0]: https://github.com/anyscale/terraform-provider-anyscale/releases/tag/v0.19.0
[0.18.1]: https://github.com/anyscale/terraform-provider-anyscale/releases/tag/v0.18.1
[0.18.0]: https://github.com/anyscale/terraform-provider-anyscale/releases/tag/v0.18.0
[0.17.0]: https://github.com/anyscale/terraform-provider-anyscale/releases/tag/v0.17.0
[0.16.2]: https://github.com/anyscale/terraform-provider-anyscale/releases/tag/v0.16.2
[0.16.1]: https://github.com/anyscale/terraform-provider-anyscale/releases/tag/v0.16.1
[0.16.0]: https://github.com/anyscale/terraform-provider-anyscale/releases/tag/v0.16.0
[0.15.3]: https://github.com/anyscale/terraform-provider-anyscale/releases/tag/v0.15.3
[0.15.2]: https://github.com/anyscale/terraform-provider-anyscale/releases/tag/v0.15.2
[0.15.1]: https://github.com/anyscale/terraform-provider-anyscale/releases/tag/v0.15.1
[0.15.0]: https://github.com/anyscale/terraform-provider-anyscale/releases/tag/v0.15.0
[0.14.1]: https://github.com/anyscale/terraform-provider-anyscale/releases/tag/v0.14.1
[0.14.0]: https://github.com/anyscale/terraform-provider-anyscale/releases/tag/v0.14.0
[0.13.4]: https://github.com/anyscale/terraform-provider-anyscale/releases/tag/v0.13.4
[0.13.3]: https://github.com/anyscale/terraform-provider-anyscale/releases/tag/v0.13.3
[0.13.2]: https://github.com/anyscale/terraform-provider-anyscale/releases/tag/v0.13.2
[0.13.1]: https://github.com/anyscale/terraform-provider-anyscale/releases/tag/v0.13.1
[0.13.0]: https://github.com/anyscale/terraform-provider-anyscale/releases/tag/v0.13.0
[0.12.1]: https://github.com/anyscale/terraform-provider-anyscale/releases/tag/v0.12.1
[0.12.0]: https://github.com/anyscale/terraform-provider-anyscale/releases/tag/v0.12.0
[0.11.0]: https://github.com/anyscale/terraform-provider-anyscale/releases/tag/v0.11.0
[0.10.0]: https://github.com/anyscale/terraform-provider-anyscale/releases/tag/v0.10.0
[0.9.1]: https://github.com/anyscale/terraform-provider-anyscale/releases/tag/v0.9.1
[0.9.0]: https://github.com/anyscale/terraform-provider-anyscale/releases/tag/v0.9.0
[0.8.0]: https://github.com/anyscale/terraform-provider-anyscale/releases/tag/v0.8.0
[0.7.0]: https://github.com/anyscale/terraform-provider-anyscale/releases/tag/v0.7.0
[0.6.0]: https://github.com/anyscale/terraform-provider-anyscale/releases/tag/v0.6.0
[0.5.1]: https://github.com/anyscale/terraform-provider-anyscale/releases/tag/v0.5.1
[0.5.0]: https://github.com/anyscale/terraform-provider-anyscale/releases/tag/v0.5.0
[0.4.0]: https://github.com/anyscale/terraform-provider-anyscale/releases/tag/v0.4.0
[0.3.4]: https://github.com/anyscale/terraform-provider-anyscale/releases/tag/v0.3.4
[0.3.3]: https://github.com/anyscale/terraform-provider-anyscale/releases/tag/v0.3.3
[0.3.2]: https://github.com/anyscale/terraform-provider-anyscale/releases/tag/v0.3.2
[0.3.1]: https://github.com/anyscale/terraform-provider-anyscale/releases/tag/v0.3.1
[0.3.0]: https://github.com/anyscale/terraform-provider-anyscale/releases/tag/v0.3.0
[0.2.0]: https://github.com/anyscale/terraform-provider-anyscale/releases/tag/v0.2.0
[0.1.2]: https://github.com/anyscale/terraform-provider-anyscale/releases/tag/v0.1.2
[0.1.1]: https://github.com/anyscale/terraform-provider-anyscale/releases/tag/v0.1.1
[0.0.1-dev]: https://github.com/anyscale/terraform-provider-anyscale/releases/tag/v0.0.1-dev
