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

An unconverted organization stores access in collaborator and policy records. Converting moves
it to role bindings: a role bound to a user, user group or service account at the organization,
cloud or project scope. **The move is one way**: you cannot return to the collaborator model.
Prepare the configuration before you convert, because the two systems refuse each other's writes.
The [Migrate to role bindings](https://docs.anyscale.com/iam/access-control/migrate-access) page
describes the wizard; this section covers what changes for Terraform.

### What changed

| Collaborator model | Role bindings |
|---|---|
| Access is a collaborator record or a policy row at a scope | Access is a role binding: one role, one principal, one scope |
| Roles are `owner`, `collaborator` and image-reader levels | Roles are the built-in roles in the [roles reference](https://docs.anyscale.com/iam/access-control/roles) |
| Joining the organization grants the collaborator level | Joining grants only what the All Users group holds, plus any roles and groups chosen when invited; the All Users group replaces auto-add |
| A read-only owner could still write on that cloud | A deny always wins, so the deny role `Deny workload operation` (formerly `Cloud read-only`) takes write away there, from admins too |
| Organization owners administer access | A Super Admins group holds the organization's frozen Admin bindings |

### What to do before and after converting

Follow this checklist in order. Before conversion, writes through role bindings are refused;
after conversion the deprecated collaborator resources warn on the next plan and refuse writes.

**Invited before conversion, accepted after.** An invitation stays valid through conversion,
within its 7 days. Someone accepting after it joins All Users and gets what it holds: under Keep
current structure or Auto-convert, `Organization collaborator`, `Cloud collaborator` on former
auto-add clouds, and shared projects; under Build from scratch, nothing. No role or group can be
chosen beforehand; afterwards an admin can add them in **Pending invites**.

#### Days before

1. **Find every script and CI job that reads or writes access.** Scripts that read policies,
   list project collaborators or search cloud collaborators stop working too, and their service
   accounts may need manage-access permission; the migration page lists the calls. Only an
   organization owner can migrate. Directory-synced organizations: contact Anyscale support
   first; directory groups keep their names and membership, and the cutover runs in a quiet
   window.
2. **Choose the migration option.** For a Terraform-managed organization choose **Keep current
   structure**; the public page says the same for script-managed organizations. The wizard also
   offers **Auto-convert to new groups** and **Build from scratch**. A directory-synced
   organization sees two options instead: **Keep current access**, where people keep their own
   grants as direct roles, and **Start from scratch**, which removes them.
3. **Write the new configuration on a branch.** Do not apply it: role-binding writes are refused
   until you convert. Use the recommended roles for new grants
   ([Choose a role](./rbac.md#choose-a-role)). Conversion carries over bindings with their old
   roles - for example a `Project reader` binding stays `Project reader` - so build each import ID
   from that old role name; a `Reader` lookup would not match it.

   **Plan for generated groups, not one grant per old member.** Under Keep current structure,
   each role on each cloud and project becomes its own group, even with one holder. This covers
   roles people hold individually; your existing groups keep their own grants. One old member
   becomes a **membership** of that group, whose single grant is shared: importing it manages
   the role for everyone in it, and removing it takes it from all of them, so do not draft one
   grant per old member. Manage membership by importing the complete roster into
   `anyscale_iam_user_group_members` ([Adopting access that already
   exists](./rbac.md#adopting-access-that-already-exists)), or leave it to its current owner.
   Generated groups exist only after converting, so their IDs cannot be prefilled. Under
   Auto-convert, people who share access are grouped and only access one person alone holds
   stays direct. Build from scratch carries over no individual roles. In a directory-synced
   organization, Keep current access creates no such groups: individual grants stay direct.

#### On the day, before converting

4. **Pause all applies and access scripts, and hold routine invitations.** Check pending
   invitations in **Users & IAM > Users > Pending invites**; that tab needs permission to manage
   access, is disabled when single sign-on is required, and is unavailable inside a preview. You
   cannot remove people inside a preview; exit it first. If someone must leave, follow steps 2 and
   3 of [Removing a person](./rbac.md#removing-a-person) in both the current configuration and the
   branch, or step 5 never reaches "No changes". **Do not resume applies as its last step says;
   they stay paused until step 15 here.** Before converting, one reviewed apply is fine. While
   conversion runs, only remove the person, as in step 2 of that section, and update the
   configuration afterwards. Then reopen the preview and recheck Access status and the review
   dialog, or, after converting, repeat the comparison in step 13.
5. **Plan the current configuration.** Continue only from "No changes".
6. **Save the "before" record**, by principal, group, scope, role, deny and owner: the console,
   `anyscale_cloud_access` state (including both `ungranted_members` and `unmanaged_grants`,
   reconciled against the console), the `collaborators` attribute of `anyscale_project`, and
   `base_role` and `additional_roles` (which holds the organization deny roles) in
   `anyscale_iam_organization_users`. These read null, fixed or refused afterwards. Include
   unnamed projects, automation and service accounts, and admins' own recovery access.
7. **Retire `anyscale_cloud_access` and `anyscale_organization_user_role` with `removed` blocks.**
   Replace each with:

   ```hcl
   removed {
     from = anyscale_cloud_access.this

     lifecycle {
       destroy = false
     }
   }
   ```

   Apply and expect **0 to add, 0 to change, 0 to destroy**. A `removed` block with
   `destroy = false` works in every phase and sends no request. **Never just delete these blocks
   before converting:** deleting `anyscale_cloud_access` revokes every collaborator it can see
   on the cloud, declared or not, except the caller; destroying `anyscale_organization_user_role`
   clears a declared `deny_roles`, lifting restrictions. After conversion, deleting
   `anyscale_cloud_access` only warns and leaves its members in place, which still makes a
   `removed` block before converting the safe exit. The `removed` block leaves `deny_roles`
   in place in either mode. It takes the whole resource, not one `for_each` instance, and cannot
   sit beside the `resource` block. Delete outputs that reference it.
8. **Leave `auto_add_user` alone.** Conversion carries auto-add over: under Keep current
   structure or Auto-convert, All Users gets `Cloud collaborator` on each cloud where auto-add is
   on at conversion; Build from scratch gives All Users nothing. This can widen access for
   someone deliberately narrower, and the wizard asks you to acknowledge it. Only if All Users
   should *not* get that cloud, set `auto_add_user = false` and apply now. Deleting the
   attribute is a write (`true -> false`) before conversion; delete it afterwards.

#### Convert

9. **Reopen the preview** and check the **Access status** column on its Users page, which
   compares each person with today, and the review dialog (it lists edits that no longer apply).
   A preview keeps your edits when you come back and applies them on top of permissions that
   changed since; **Reset** discards them, so use it only to start over. Explain every difference,
   and check at least one admin and your Terraform identity keep access, before you migrate.
10. **Wait for the Migration item to disappear** from the menu, which then reads Users, Groups,
    Service accounts, Resource access, Roles. While conversion runs a banner says so. If the
    console says it did not finish, apply a preview again. **Do not run Terraform until it
    completes.**

#### After

11. **Delete `auto_add_user` from configuration.** Conversion sets the live value to `false`
    itself, so expect no changes.
12. **Read the real grants on each scope and import only those Terraform should own.** Read
    direct grants with the `anyscale_iam_role_binding` data source and members with
    `anyscale_iam_user_group`, including All Users; the `for_each` import example under
    [Organization access mode](#organization-access-mode) adopts several at once. Expect
    **N to import, 0 to add, 0 to change, 0 to destroy**, then apply.
13. **Compare with the "before" record.** Create a direct grant only for access the person
    cannot get through any route: no group, not All Users, no direct grant on a parent scope. A
    cloud role already reaches its projects, so an old project row that is gone may need nothing.
    A direct grant stays after they leave the group. On a cloud where auto-add was on at
    conversion, under Keep current structure or Auto-convert, All Users already holds `Cloud
    collaborator`: declaring it fails with "Role Grant Already Exists", so import it. If it is
    absent, do not add it by default: it gives everyone access.
14. **Verify both what should work and what should not:** a sample member launching a job or
    workspace, a service account, a restricted cloud, a project they must not reach, and an owner
    who was read-only. A deny wins over even an `Admin`: `Deny workload operation` (formerly
    `Cloud read-only`) takes write away, and the wizard asks you to acknowledge this. People who
    only read a project still need `Viewer` on its cloud; new service accounts start with only
    what the All Service Accounts group holds.
15. **Delete the `removed` blocks**, plan for "No changes", switch scripts to their updated
    versions, and resume applies and invitations.

**If it stops partway:** steps 11 to 13 can be repeated. Keep completed imports; never destroy
them to start over, because destroying a grant revokes it. Plan again and continue.

## Organization access mode

An Anyscale organization manages access in one of two modes, and the mode decides which resources can
write. You cannot choose the mode from Terraform; an organization admin converts it in **Users & IAM**,
and conversion is one-way.

| | Unconverted organization | Converted organization |
|---|---|---|
| Access is held by | Collaborator and policy records | Role bindings |
| Writes that work | [`anyscale_organization_user_role`](../resources/organization_user_role.md), [`anyscale_cloud_access`](../resources/cloud_access.md), `anyscale_cloud.auto_add_user` | [`anyscale_iam_role_grant`](../resources/iam_role_grant.md) |
| Writes the API refuses (HTTP 409) | `anyscale_iam_role_grant` | The resources in the Unconverted column |
| Not affected by mode | [`anyscale_iam_user_group`](../resources/iam_user_group.md), [`anyscale_iam_user_group_members`](../resources/iam_user_group_members.md), [`anyscale_iam_organization_user`](../resources/iam_organization_user.md), [`anyscale_project`](../resources/project.md), [`anyscale_cloud`](../resources/cloud.md) (except `auto_add_user`) | same |

The write resources do not check the mode in advance; the API refuses the write and the provider
reports it. To see the mode, read `uses_role_bindings` from the
[`anyscale_organization`](../data-sources/organization.md) data source: `true` when converted,
`false` when not, and null with a warning when the state cannot be read. `false` does not mean the
collaborator-model writes work: they are refused while a conversion is running.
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

Terraform's access resources do not switch over when an organization converts; the API's refusal
remains the authority, and the [`anyscale_organization`](../data-sources/organization.md) data
source reports the conversion in `uses_role_bindings` for configurations that need to check it.
Afterwards `anyscale_organization_user_role` reads with no base role and warns, keeping its last
recorded value, and `anyscale_cloud_access` warns and keeps the member list it last recorded. Any
write through either fails with "Organization Uses Role Bindings". Destroying
`anyscale_cloud_access` works: it warns and leaves the members in place. To retire either, replace
it with a `removed` block (`destroy = false`), as step 7 of [What to do before and after
converting](#what-to-do-before-and-after-converting) describes.

To import converted bindings, use an `import` block as in [Adopting access that already
exists](./rbac.md#adopting-access-that-already-exists); one with `for_each` adopts many at once
(Terraform 1.7 or later). Using the same `terraform` and `provider` blocks as [Before you
start](./rbac.md#before-you-start), this fragment adopts a grant per key in `local.grants`:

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

## Deprecated access resources and attributes

The resources and attributes that manage or report access through collaborator and policy records
are deprecated. They keep working in an unconverted organization, a converted organization refuses
or ignores them, and they will be removed in a future release once every organization can convert.
None is available on an Azure control plane (see [Organization access mode](#organization-access-mode)).

| Deprecated | In a converted organization | Use instead |
|---|---|---|
| `anyscale_organization_user_role` | Writes fail with "Organization Uses Role Bindings" | `anyscale_iam_role_grant` |
| `anyscale_cloud.auto_add_user` | Setting it fails | After Keep current structure or Auto-convert, All Users gets `Cloud collaborator` on each former auto-add cloud at conversion, so a joining member still gets it through All Users; after Build from scratch they get nothing. For new access, `Compute config deployer` lets everyone deploy the cloud's compute configs and view the cloud without creating projects or compute configs; running workloads also needs an operator role on the project and an image role on the organization |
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
| "Organization Uses Role Bindings" | The organization is converted; this collaborator-model resource cannot write there. | Stop managing that access with this resource and use `anyscale_iam_role_grant` on a user group or user. Destroying `anyscale_organization_user_role` only warns. If it comes from `anyscale_cloud_access`, a plan warns and keeps the last recorded members, a change fails at apply, and a plain destroy works (it warns and leaves access in place). Replace the resource with a `removed` block (`destroy = false`), as in [step 7 of the conversion checklist](#on-the-day-before-converting). |
| "Organization Is Converting to Role Bindings" | The conversion is running, or did not finish, so writes through the deprecated resources are refused. | Do not retry this plan. When the conversion finishes, plan again and retire the deprecated access; if the console says it did not finish, apply a preview again. A failed conversion does not reopen collaborator writes: both kinds stay refused until an applied preview completes. Then discard the old plan, retire the old resources, and continue with the steps after conversion. Access the interrupted apply had not yet written was not carried over: check it in the comparison. |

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
lists the members it could not grant the declared role, including declared people Anyscale reports are no
longer organization members, and `unmanaged_grants` lists the access it could not remove or left in place,
each with a reason. Alert on `length(...) > 0` for either one: a non-empty `ungranted_members` means someone may lack access your
configuration declares or may still hold an earlier role, and a non-empty `unmanaged_grants` means someone has
access Terraform intends them not to have.

A failed grant skips every revoke in that apply, so `unmanaged_grants` can also list grants that were
skipped rather than refused. A declared person reported as no longer in the organization does not skip
revokes once Terraform has recorded their user ID, which the first apply after upgrading does; if they left
before you upgraded, delete their entry to let the revokes run, but if they are declared as an owner,
declare another owner first. Every plan still shows an update for such an entry until you delete it. Revokes
are still skipped when no declared owner could be granted because each one left the organization and a
pending revoke targets an owner or a member whose role could not be read; first declare another owner who is
a member of the organization, then delete the departed entries. A pending invitation blocks revokes only for
someone Terraform holds no recorded user ID for; someone Terraform holds a recorded user ID for, removed and
invited again, counts as departed until they accept. State for an affected member shows the planned values,
not the granted ones, until the next plan retries.

An apply writes new owners first and lowers current owners last. If your configuration declares an owner but
none of the owners it declares could be confirmed as holding the role, members you declare with a lower role
keep the one they have if they are an owner or their role could not be read. They are listed in
`unmanaged_grants`, and the next plan shows the change again. A member who cannot be looked up in the
organization keeps their role too, but is listed in `ungranted_members` instead. Declare another owner who is
a member of the organization and apply again before you delete the failed owner's entry: a configuration that
declares no owner is applied as written.

If a member's email address changes in your identity provider, replace the old address with the new one in
`member` promptly. If Terraform had recorded their user ID before the change, which the first apply on
v0.51.0 or later does, their project roles carry over. The apply also revokes any you drop in the same
change, unless it skips its revokes for one of the reasons above, such as a failed grant. A revoke that
fails or is skipped is listed in `unmanaged_grants`.

Until you replace the address, what an apply does depends on who has it now. If nobody does, the apply lists
it in `ungranted_members` and skips every revoke on that cloud. If someone else in your organization has it,
the apply grants that person the roles you declare for it and can revoke the original member, whose new
address is not declared.

In a converted organization a plan warns and keeps the last recorded members, so it can be
empty while showing nobody's current access; any change fails at apply, and destroying the resource
works (it warns and leaves access in place). During conversion the API refuses these writes
outright; see [Deprecated access diagnostics](#deprecated-access-diagnostics). At project scope only
the projects your configuration names are covered, so an empty `unmanaged_grants` does not prove
there is no access elsewhere.

## Managing a team without groups

Groups are one way to model a team. For each person's *organization role*, which groups do not
manage, a `locals` map keyed by email can drive both loops. `anyscale_organization_user_role`
works in [unconverted organizations](#organization-access-mode) only. Using the same `terraform`
and `provider` blocks as [Before you start](./rbac.md#before-you-start):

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
