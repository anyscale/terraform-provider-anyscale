---
page_title: "RBAC: Migration and Deprecated Access"
subcategory: "Concepts & Reference"
description: |-
  Migration and deprecated access for this provider: moving an organization from the collaborator permission model to role bindings, organization access mode, deprecated access resources and attributes, the anyscale_organization_user_role and anyscale_cloud_access reference, and the diagnostics for deprecated access. Start with the RBAC guide for the current role, grant and scope model.
---

# RBAC: migration and deprecated access

This guide covers moving an organization from the collaborator permission model to role bindings,
organization access mode, and the deprecated access resources that unconverted organizations still
use. For the current model, first grant, access patterns and the role-binding reference, see the
[RBAC guide](./rbac.md).

## Migrating from the collaborator permission model

An organization that still uses the collaborator permission model stores access in collaborator
and policy records. Converting moves access to role bindings: a role bound to a user, user group
or service account at the organization, cloud or project scope. **The move is one way**: you
cannot return an organization to the collaborator model. Prepare the configuration before you
convert, because the two systems refuse each other's writes.

The [Migrate to role bindings](https://docs.anyscale.com/iam/access-control/migrate-access) page
describes the migration wizard. This section covers what changes for Terraform.

### What changed

| Collaborator model | Role bindings |
|---|---|
| Access is a collaborator record or a policy row at a scope | Access is a role binding: one role, one principal, one scope |
| Roles are `owner`, `collaborator` and image-reader levels | Roles are the built-in roles in the [roles reference](https://docs.anyscale.com/iam/access-control/roles) |
| Joining the organization grants the collaborator level | Joining grants only what the All Users group holds, plus any roles and groups chosen when invited; the All Users group replaces auto-add |
| A read-only owner could still write on that cloud | A deny always wins, so the deny role `Deny workload operation` (formerly `Cloud read-only`) takes write away there, from admins too |
| Organization owners administer access | A Super Admins group holds the organization's frozen Admin bindings |

### What to do before and after converting

1. **Inventory what writes access today.** Find scripts, CI jobs and service accounts that call
   the collaborator or policy endpoints; the migration page lists the calls that stop working.
2. **Write the replacement configuration, ready to apply after conversion** (role-binding writes
   are accepted only after conversion): `anyscale_iam_role_grant` resources for the access
   Terraform should keep, importing bindings conversion creates. Conversion carries over bindings
   with their old roles - for example a `Project reader` binding stays `Project reader` - so build
   its import ID from that role; use the recommended roles for new grants
   ([Choose a role](./rbac.md#choose-a-role)). If your groups come from an identity provider (SCIM), talk
   to your Anyscale team before scheduling: directory groups keep their names and membership, and
   the cutover runs in a quiet window.
3. **Convert in Users & IAM.** The wizard previews Keep current structure, Auto-convert to new
   groups, or Build from scratch. Conversion writes bindings for the access it carries over; a
   grant that already exists fails with "Role Grant Already Exists", so import it.
4. **Expect the deny role `Deny workload operation` (formerly `Cloud read-only`) to take write
   away.** A deny wins over even an `Admin`, and the wizard asks you to acknowledge this.
5. **Grant roles to new service accounts.** One created after conversion starts with only what
   the All Service Accounts group holds.
6. **Verify on the Users page in Users & IAM**, then run a job or workspace as a sample member.
   See [Choose a role](./rbac.md#choose-a-role). People who only read a project still need `Viewer` on its
   cloud.

After conversion, writes through the collaborator permission resources are refused. Remove
`anyscale_organization_user_role` from configuration (destroying it only warns), and use
`anyscale_iam_role_grant` or `anyscale_iam_role_binding` instead. See
[Organization access mode](#organization-access-mode) for the exact errors and the import IDs.

## Organization access mode

An Anyscale organization manages access in one of two modes, and the mode decides which resources can
write. You cannot choose the mode from Terraform; an organization admin converts it in **Users & IAM**,
and conversion is one-way.

| | Unconverted organization | Converted organization |
|---|---|---|
| Access is held by | Collaborator and policy records | Role bindings |
| Writes that work | [`anyscale_organization_user_role`](../resources/organization_user_role.md), `anyscale_cloud.auto_add_user` | [`anyscale_iam_role_grant`](../resources/iam_role_grant.md) |
| Writes the API refuses (HTTP 409) | `anyscale_iam_role_grant` | The resources in the Unconverted column |
| Not affected by mode | [`anyscale_iam_user_group`](../resources/iam_user_group.md), [`anyscale_iam_user_group_members`](../resources/iam_user_group_members.md), [`anyscale_iam_organization_user`](../resources/iam_organization_user.md), [`anyscale_project`](../resources/project.md), [`anyscale_cloud`](../resources/cloud.md) (except `auto_add_user`) | same |

The provider does not detect the mode in advance; the API refuses the write and the provider reports it.
Role bindings are also behind a feature flag (see [Role bindings (Beta)](./rbac.md#role-bindings-beta)). A
new organization starts converted; an existing one stays unconverted until an admin converts it.

**Azure control planes.** On an Anyscale control plane in Azure (`console.azure.anyscale.com`), access
is managed with Azure role-based access control in the Azure portal, in either mode. When the
provider's API URL is one of these hosts, creating, changing or importing `anyscale_iam_role_grant`,
`anyscale_iam_role_binding`, `anyscale_iam_user_group`, `anyscale_iam_user_group_members` or
`anyscale_organization_user_role`, reading the `anyscale_iam_role`, `anyscale_iam_role_binding`,
`anyscale_iam_user_group` or `anyscale_iam_user_groups` data sources, and setting
`anyscale_cloud.auto_add_user` fail at plan with "RBAC Is Managed in Azure". Destroying one, or a
plan with no changes, still works. A custom or proxied URL in front of an Azure control plane is not
detected.

For the general diagnostics, including role grants, role bindings, user groups and conversion errors, see the [Diagnostics](./rbac.md#diagnostics) table in the RBAC guide; the two errors specific to the deprecated access resources are in [Deprecated access diagnostics](#deprecated-access-diagnostics) below.

Terraform **cannot detect** a conversion: after it, `anyscale_organization_user_role` reads with
no base role and warns, keeping its last recorded value, and the next write fails.

Role-binding writes are refused until the organization converts. After converting in **Users & IAM**
and removing `anyscale_organization_user_role` from configuration (see
[Migrating](#migrating-from-the-collaborator-permission-model)), declare an `anyscale_iam_role_grant`
for each grant you want Terraform to manage and import the existing binding as in
[Adopting access that already exists](./rbac.md#adopting-access-that-already-exists). An `import` block with
`for_each` adopts many at once (Terraform 1.7 or later). Using the same `terraform` and `provider`
blocks as [Before you start](./rbac.md#before-you-start), this fragment adopts a grant per key in
`local.grants`:

```hcl
data "anyscale_project" "this" {
  name       = "my-project"
  cloud_name = "my-cloud"
}

data "anyscale_iam_user_group" "analysts" {
  name = "analysts"
}

# Conversion keeps the role the binding had, so look up that legacy
# role here: a Reader lookup would not match the converted grant.
data "anyscale_iam_role" "project_reader" {
  name = "Project reader"
}

locals {
  grants = {
    analysts = {
      group = data.anyscale_iam_user_group.analysts.id
      role  = data.anyscale_iam_role.project_reader.id
    }
  }
}

resource "anyscale_iam_role_grant" "project_reader" {
  for_each      = local.grants
  user_group_id = each.value.group
  role_id       = each.value.role
  project_id    = data.anyscale_project.this.id
}

import {
  for_each = local.grants
  to       = anyscale_iam_role_grant.project_reader[each.key]
  id       = "project/${data.anyscale_project.this.id}/user_group/${each.value.group}/${each.value.role}"
}
```

This works when the group, project and role already exist. If any of them is created in the same
configuration, its ID is not known until apply and Terraform rejects the import block; create it
first, then import.

The binding ID (`rb_...`) also works as the import ID.

Which bindings conversion creates depends on the option chosen in the migration wizard, so expect to
find some grants missing and create those normally.

## Deprecated access resources and attributes

The resources and attributes that manage or report access through collaborator and policy records
are deprecated. They keep working in an unconverted organization, a converted organization refuses
or ignores them, and they will be removed in a future release once every organization can convert.
None is available on an Azure control plane (see [Organization access mode](#organization-access-mode)).

| Deprecated | In a converted organization | Use instead |
|---|---|---|
| `anyscale_organization_user_role` | Writes fail with "Organization Uses Role Bindings" | `anyscale_iam_role_grant` |
| `anyscale_cloud.auto_add_user` | Setting it fails | An `anyscale_iam_role_grant` of `Cloud collaborator` (`legacy`, deprecated) on the cloud for the All Users group - in a converted organization a joining member no longer gets this automatically. For new access, `Compute config deployer` lets everyone deploy the cloud's compute configs and view the cloud without creating projects or compute configs; running workloads also needs an operator role on the project and an image role on the organization |
| `auto_add_user` on the `anyscale_cloud` and `anyscale_clouds` data sources | No longer applies | Same |
| `collaborators` on the `anyscale_project` data source | Null | [`anyscale_iam_role_binding`](../data-sources/iam_role_binding.md) data source with `project_id`; reading needs IAM management on the project |
| `permission_level`, `base_role` and `additional_roles` on the `anyscale_iam_organization_user(s)` data sources | `base_role` null, `permission_level` `collaborator`, `additional_roles` empty - for every member, describing nobody's access | [`anyscale_iam_role_binding`](../data-sources/iam_role_binding.md) data source with `organization_id`; reading needs IAM management on the organization |
| `organization_permission_level` on the `anyscale_user` data source | A snapshot from before conversion | Same |

Terraform warns when a configuration uses one: setting a deprecated resource or attribute, or
referencing a deprecated read-only attribute, for example in an output. For a referenced read-only
attribute, Terraform 1.15 prints the provider's message and Terraform 1.10 a generic "The attribute
... is deprecated". To move a converted organization off them, follow the steps in
[Organization access mode](#organization-access-mode).

## Deprecated access diagnostics

These diagnostics are for the deprecated collaborator-model resources. For the rest, see the
[Diagnostics](./rbac.md#diagnostics) table in the RBAC guide.

| Message | Why | Do this |
|---|---|---|
| "Organization Uses Role Bindings" | The organization is converted; this collaborator-model resource cannot write there. | Stop managing that access with this resource and use `anyscale_iam_role_grant` on a user group or user. Destroying `anyscale_organization_user_role` only warns. |
| "Organization Is Converting to Role Bindings" | The conversion is still running, so writes through the deprecated resources are refused. | Retry after the conversion finishes. |

## The `anyscale_organization_user_role` resource: authority and destroy

`anyscale_organization_user_role` manages one member's `base_role` and `deny_roles` and no other
member's. `base_role` is required, with no default. A `terraform destroy` of this resource does not
revert the role:

- `base_role` is left exactly as it is, and the destroy warns, naming the member's email and the role.
- A declared `deny_roles` is cleared to empty; `deny_roles` are restrictions, so this **increases**
  that member's access. An undeclared `deny_roles` is left untouched.
- Clearing a declared `deny_roles` uses the same gated endpoint an apply to it uses, so the destroy
  can fail the same way the apply can.
- In a converted organization nothing changes: a declared `deny_roles` cannot be cleared because the API
  refuses the write, so destroy only warns and removes the resource from state. Reading the resource there
  keeps the base role Terraform last recorded.
- You cannot destroy your own role resource: self-modification is refused with an error.
- Changing `email` - including fixing a typo - replaces the resource; the person at the old address
  keeps the role Terraform last gave them, with no automatic cleanup.

### Managing a team without groups

Groups are one way to model a team. When you only need each person's *organization role*, which
groups do not manage, a `locals` map keyed by email can drive both the invitation loop and the role
loop. `anyscale_organization_user_role` works in
[unconverted organizations](#organization-access-mode) only:

Using the same `terraform` and `provider` blocks as
[Before you start](./rbac.md#before-you-start):

```hcl
locals {
  ml_team = {
    "dev1@example.com" = "collaborator"
    "dev2@example.com" = "collaborator"
    "lead@example.com" = "owner"
  }
}

resource "anyscale_iam_organization_invitation" "team_members" {
  for_each = local.ml_team
  email    = each.key
}

resource "anyscale_organization_user_role" "team_member_roles" {
  for_each  = local.ml_team
  email     = each.key
  base_role = each.value
}
```

`anyscale_organization_user_role` requires an already-accepted member, so the role loop above
cannot apply in the same run as the invitation loop for someone who has not yet accepted - apply
it in a second run once invitations are accepted. For a workflow built on groups and role grants
instead, see
[`examples/resources/organization_user_workflow`](https://github.com/anyscale/terraform-provider-anyscale/tree/main/examples/resources/organization_user_workflow).

## `anyscale_cloud_access`: refusals and blind spots

`anyscale_cloud_access` owns the whole member list of one cloud, so a clean plan cannot show everything:

- Organization admins and your own identity are invisible to it.
- Project roles are compared only for the projects you name.
- A console change of a member's project role between `writer` and `owner` is not detected.
- Manage a given cloud from one Terraform state.

It also refuses some applies:

- Create and update are refused while the cloud has `auto_add_user` enabled. Turning it off does not remove the collaborators it already added, so the first apply after that revokes everyone you do not declare.
- Create and update are refused when a group policy binding exists and the apply would revoke someone; destroy still proceeds. The check is best-effort: when it is inconclusive the resource warns and proceeds.
- A project role for a member with no cloud role is a plan-time error.
- Organizations without the cloud roles API answer `501`. Reading and writing are gated by two separate feature flags with the same response, so ask Anyscale support to enable both.

### `anyscale_cloud_access` refused writes

`anyscale_cloud_access` reports a write Anyscale refuses instead of failing the apply. `ungranted_members`
lists the members it could not grant the declared role, and `unmanaged_grants` lists the grants it could not
revoke, each with a reason. Alert on `length(...) > 0` for either one: a non-empty `ungranted_members` means
someone lacks access your configuration declares, and a non-empty `unmanaged_grants` means someone has access
Terraform intends them not to have.

While `ungranted_members` is non-empty, the apply skips every revoke, so `unmanaged_grants` can also list
grants that were skipped rather than refused. State for an affected member shows the planned values, not the
granted ones, until the next plan retries.

In a converted organization the API refuses these writes outright; see [Deprecated access diagnostics](#deprecated-access-diagnostics), so the apply fails
at the first refused write instead. At project scope only the projects your configuration names are covered, so
an empty `unmanaged_grants` does not prove there is no access elsewhere.
