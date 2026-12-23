---
page_title: "RBAC: Roles Across Organizations, Clouds, and Projects"
subcategory: "Concepts & Reference"
description: |-
  Managing access with this provider, for a first-time administrator and for reference: the role, principal, scope and binding model, where to start, common access patterns with runnable examples, a guide for organizations moving from the collaborator permission model, baseline access for everyone who joins, team groups, project-scoped access, onboarding and offboarding, adopting existing access, organization access mode, user groups, role grants and role bindings, deprecated access resources and attributes, and which resource manages what.
---

# RBAC: roles across organizations, clouds, and projects

Anyscale access control spans three scopes: organization, cloud, and project. This guide starts
with what to check and the model, then one complete first grant, common access patterns, and a
guide for organizations moving off the collaborator permission model. The rest is reference: each
resource, its constraints, and its error messages.

## Where to start

- **New to Anyscale access control?** Read [Before you start](#before-you-start),
  [The model](#the-model), then
  [First grant: an existing group on an existing project](#first-grant-an-existing-group-on-an-existing-project).
- **Know what access you need?** See [Choose a role](#choose-a-role) and
  [Common access patterns](#common-access-patterns).
- **Granting one person access?** Read [Before you start](#before-you-start), then
  [One person: grant a user, not a group](#one-person-grant-a-user-not-a-group).
- **Moving from the collaborator permission model?** Read
  [Migrating from the collaborator permission model](#migrating-from-the-collaborator-permission-model).
- **Adopting existing access, removing a person, or stopping management while keeping access?**
  See [Adopting access that already exists](#adopting-access-that-already-exists),
  [Removing a person](#removing-a-person), and
  [Stop managing something and keep the access](#stop-managing-something-and-keep-the-access).
- **Looking up a resource or an error?** Start at
  [Which resource manages what](#which-resource-manages-what), then [Diagnostics](#diagnostics).

The [Anyscale access control documentation](https://docs.anyscale.com/iam/access-control/) covers
the console and the API; this guide covers the Terraform provider. The
[roles reference](https://docs.anyscale.com/iam/access-control/roles) lists what each built-in role
allows.

## Before you start

These are the conditions for any role grant. Each item says how to check it. The configuration at
the end is read-only: `terraform plan` makes no changes.

1. **Your organization is converted.** A *converted* organization uses role bindings. New
   organizations start converted; an older organization is switched by an admin, one way, in
   **Users & IAM**. If it is not converted, creating a role grant fails with "Organization Not
   Converted to Role Bindings" and nothing is granted. See
   [Organization access mode](#organization-access-mode) and
   [Migrate to role bindings](https://docs.anyscale.com/iam/access-control/migrate-access).

   **Check whether your organization is converted.** In the console, click your user icon, then
   **Users & IAM**, and look at the menu on the left:

   - **Converted:** Users, Groups, Service accounts, Resource access, Roles.
   - **Not converted:** Users and Manage access. Organization owners may also see Migration.

   Some unconverted organizations can show the converted menu too. If unsure, the first write
   settles it: an unconverted organization refuses it with "Organization Not Converted to Role
   Bindings", or ask an organization admin. The menu names count even when you cannot open them.

   If you are previewing a migration, exit the preview first: a preview shows the converted menu
   before anything has changed. Opening the Migration page changes nothing; do not apply a preview
   just to check, because migrating is permanent. If you cannot open Users & IAM, ask an
   organization admin. A clean `terraform plan` does not prove the organization is converted: the
   role-binding data source reads in an unconverted organization too.
2. **Role bindings are enabled for your organization.** They are Beta and enabled per
   organization. Check with `data "anyscale_iam_role" { name = "Viewer" }`: if it returns an ID,
   role bindings are enabled. Only the error "Role bindings are not enabled" means the feature
   flag is off; contact support@anyscale.com. Any other error means the check did not run. See
   [Role bindings (beta)](#role-bindings-beta).
3. **Your token can manage access on each scope you change.** Each grant needs manage access on
   its own scope: organization grants on the organization, cloud grants on the cloud, project
   grants on the project. Check by reading the scope's grants with the
   `anyscale_iam_role_binding` data source: if it succeeds, the token manages access there; "Role
   Binding Not Readable" (HTTP 403) means it does not. Writes otherwise fail with "Not Allowed to
   Manage Access". Creating a user group or changing its members also needs an organization admin.
   A successful read does not allow granting a role to yourself, or changing the Super Admins
   group's grants. Apply as an organization owner, or a holder of the Admin role on each scope you
   change.
4. **The token points at the organization you mean.** The token decides which organization a run
   changes; `data "anyscale_organization"` shows its name.
5. **People are already members.** Group members and direct grantees must have accepted their
   invitation. `data "anyscale_iam_organization_user" { email = "person@example.com" }` succeeds
   only for an existing member with exactly that email (ignoring case; service accounts included).
   Only a "not found" error means the person is not a member yet; any other error means the check
   did not run, so do not re-invite until you know they are missing. Otherwise invite first with
   [`anyscale_iam_organization_invitation`](../resources/iam_organization_invitation.md).
6. **Terraform 1.10 or later, with credentials.** `terraform version` shows the version.
   Credentials come from `anyscale login` or `ANYSCALE_CLI_TOKEN`.
7. **Not an Anyscale control plane in Azure.** On `console.azure.anyscale.com`, access is managed
   with Azure RBAC in the Azure portal, and the write resources here fail at plan with "RBAC Is
   Managed in Azure" - see [Organization access mode](#organization-access-mode).

Change the names and email to your own and run this configuration in an empty directory. It reads
only. It does not check whether the organization is converted; use the console menu above. In an
unconverted organization it can succeed with empty grants. It is also at
[`check-prerequisites`](https://github.com/anyscale/terraform-provider-anyscale/tree/main/examples/guides/rbac-access-patterns/check-prerequisites).

```hcl
terraform {
  required_version = ">= 1.10"
  required_providers {
    anyscale = {
      source = "anyscale/anyscale"
    }
  }
}

provider "anyscale" {}

data "anyscale_organization" "current" {}

data "anyscale_cloud" "this" {
  name = "my-cloud"
}

data "anyscale_project" "this" {
  name     = "my-project"
  cloud_id = data.anyscale_cloud.this.id
}

# List 2: Are role bindings enabled? Only "Role bindings are not enabled"
# proves the flag is off; any other error means the check did not run.
data "anyscale_iam_role" "viewer" {
  name = "Viewer"
}

# List 3: Can this token manage access? Read each scope the first grant
# writes to. Only "Role Binding Not Readable" (HTTP 403) proves it cannot.
data "anyscale_iam_role_binding" "organization" {
  organization_id = data.anyscale_organization.current.id
}

data "anyscale_iam_role_binding" "cloud" {
  cloud_id = data.anyscale_cloud.this.id
}

data "anyscale_iam_role_binding" "project" {
  project_id = data.anyscale_project.this.id
}

# List 5: Is this email already a member? Only a "not found" error means
# not a member; do not re-invite after any other error.
data "anyscale_iam_organization_user" "person" {
  email = "person@example.com"
}

output "organization" {
  value       = data.anyscale_organization.current.name
  description = "Name of the organization the token points at (list 4)"
}

output "role_id" {
  value       = data.anyscale_iam_role.viewer.id
  description = "The Viewer role ID when role bindings are enabled"
}

output "organization_grants" {
  value       = data.anyscale_iam_role_binding.organization.roles
  description = "Direct grants on the organization this token can read"
}

output "cloud_grants" {
  value       = data.anyscale_iam_role_binding.cloud.roles
  description = "Direct grants on the cloud this token can read"
}

output "project_grants" {
  value       = data.anyscale_iam_role_binding.project.roles
  description = "Direct grants on the project this token can read"
}

output "person_user_id" {
  value       = data.anyscale_iam_organization_user.person.user_id
  description = "The user ID of the email, if it is a member"
}
```

## The model

Access is a set of **grants**. Each grant gives one **role** - a named set of permissions, such as
`Reader` - to one **principal** on one **scope**. You do not need to know any IDs: look each one up
by name.

| Term | What it is | You know it by | How Terraform gets its ID |
|---|---|---|---|
| **Role** | A named set of permissions | Exact name, `Reader` | `data.anyscale_iam_role` |
| **Principal: group** | A team | Group name | `data.anyscale_iam_user_group` |
| **Principal: user** | One person | Email | `data.anyscale_iam_organization_user`, attribute `user_id` |
| **Principal: service account** | An automation identity | Exact email | `data.anyscale_iam_organization_users` with `is_service_account = true`, then `users[*].user_id` (exact filter under [Service accounts](#service-accounts)) |
| **Scope: project** | One project | Project and cloud name | `data.anyscale_project` |
| **Scope: cloud** | A cloud and its projects | Cloud name | `data.anyscale_cloud` |
| **Scope: organization** | Everything | Set by your token | `data.anyscale_organization` |
| **Grant** | One role, one principal, one scope. The API calls it a *role binding* | n/a | Created for you |

This guide is about a **converted** organization: one that uses role bindings. New organizations
start converted; an older organization is switched by an admin, one way, in **Users & IAM**. See
[Organization access mode](#organization-access-mode). A **direct** grant is one made on that exact
scope; a grant inherited from a parent scope is not direct.

Two resources write grants, and you never use both on the same scope:

| Resource | Manages | Removes grants it does not manage? | Use when |
|---|---|---|---|
| [`anyscale_iam_role_grant`](../resources/iam_role_grant.md) | One grant | **No.** Grants Terraform does not manage are untouched. | Several teams or tools share access to a scope |
| [`anyscale_iam_role_binding`](../resources/iam_role_binding.md) | **Every** direct grant on one scope | **Yes.** Anything not listed is revoked. | One team owns all access to a scope |

**Scopes inherit downward, not upward.** A grant on the organization reaches every cloud and
project in it; a grant on a cloud reaches its projects; a grant on a project reaches only that
project. A grant on a project gives nothing on its cloud. Also bind a role there: `Viewer` for people
who only read, or `Compute config deployer`, which includes viewing the cloud, for people who run
workloads. Grant the narrowest scope that does the job.

Anyscale maintains the organization admin group, called **Super Admins**. Its Admin bindings are
frozen: they cannot be revoked, and a role cannot be added to the group. The group's last member
cannot be removed, and service accounts cannot join it.

**Roles add up, and a deny wins.** Holding several roles gives the union of their permissions. A
deny role carries no permissions of its own: it takes permissions away, and when an allow and a
deny both apply, the deny wins. A deny role on a cloud also applies to that cloud's projects. The
built-in deny roles are `Deny workload operation`, `Deny image operation` and `Deny base image
operation`; an organization can also define custom deny roles. `Deny workload operation` removes
write permissions on the cloud and its projects, including the ability to manage access, even from
an `Admin`. Members of the Super Admins group keep only the ability to manage access. Granting it
to All Users on a cloud can leave every other admin unable to revoke it.

**Membership is separate from access.** In a converted organization, a new member gets only what
the All Users group holds, plus any roles and groups chosen for them in the console when they were
invited; accepting an invitation does not by itself give access to any resource. A service account
starts with only what the All Service Accounts group holds. The `owner`/`collaborator` base roles apply only in an unconverted
organization; see [Organization access mode](#organization-access-mode).

For a runnable, end-to-end tutorial of every RBAC resource, see
[`examples/resources/role_binding_workflow`](https://github.com/anyscale/terraform-provider-anyscale/tree/main/examples/resources/role_binding_workflow);
for inviting people and then granting roles to groups, see
[`examples/resources/organization_user_workflow`](https://github.com/anyscale/terraform-provider-anyscale/tree/main/examples/resources/organization_user_workflow).

## First grant: an existing group on an existing project

The common case: the team already exists as an Anyscale user group, and the project already exists
on a cloud. This configuration reads them by name and grants the group what it needs to work in
that project. Change the three names, delete the operator roles the team does not need, review the
plan, then apply; every value comes from a data source, and you do not need any IDs. Read
[Before you start](#before-you-start) first.

```hcl
terraform {
  required_version = ">= 1.10"
  required_providers {
    anyscale = {
      source = "anyscale/anyscale"
    }
  }
}

# Credentials come from ANYSCALE_CLI_TOKEN or ~/.anyscale/credentials.json
# (run `anyscale login`). The token decides which organization this changes.
provider "anyscale" {}

data "anyscale_organization" "current" {}

data "anyscale_cloud" "this" {
  name = "my-cloud"
}

data "anyscale_project" "this" {
  name     = "my-project"
  cloud_id = data.anyscale_cloud.this.id
}

data "anyscale_iam_user_group" "team" {
  name = "my-team"
}

data "anyscale_iam_role" "compute_config_deployer" {
  name = "Compute config deployer"
}

data "anyscale_iam_role" "base_image_deployer" {
  name = "Base image deployer"
}

# Delete any of the three operator roles the team does not need; keep at
# least one. To swap one for another later, add the new role, apply, then
# remove the old one: the names are for_each keys, so swapping them in
# place destroys one grant and creates another with no order between them.
locals {
  project_roles = toset([
    "Workspace operator",
    "Job operator",
    "Service operator",
  ])
}

data "anyscale_iam_role" "project_operator" {
  for_each = local.project_roles
  name     = each.value
}

# ADDITIVE: these grant one role each on one project and never remove
# other grants. Changing any argument replaces the grant, so create the
# replacement first to avoid a gap in access.
# Project scope: run workspaces, jobs and services in this project.
resource "anyscale_iam_role_grant" "team_runs_workloads" {
  for_each      = data.anyscale_iam_role.project_operator
  user_group_id = data.anyscale_iam_user_group.team.id
  role_id       = each.value.id
  project_id    = data.anyscale_project.this.id

  lifecycle {
    create_before_destroy = true
  }
}

# Cloud scope: a project grant gives nothing on its cloud. Compute config
# deployer lets the group deploy the cloud's compute configs and includes
# viewing the cloud.
resource "anyscale_iam_role_grant" "team_deploys_compute" {
  user_group_id = data.anyscale_iam_user_group.team.id
  role_id       = data.anyscale_iam_role.compute_config_deployer.id
  cloud_id      = data.anyscale_cloud.this.id
}

# Organization scope: use Anyscale base images. For your own images, use
# Custom image deployer instead.
resource "anyscale_iam_role_grant" "team_uses_images" {
  user_group_id   = data.anyscale_iam_user_group.team.id
  role_id         = data.anyscale_iam_role.base_image_deployer.id
  organization_id = data.anyscale_organization.current.id
}
```

- **What this grants.** The group can launch jobs, services and workspaces in the project. It
  gets nothing on other projects, other clouds, or the organization beyond using images, and cannot
  edit the project.
- **What destroy removes.** Here the group and project are data sources, so `terraform destroy`
  revokes only the declared grants; grants Terraform does not manage are untouched. Once a grant is
  declared or imported, Terraform manages it: removing its resource block or its `for_each` key, or
  destroying it, revokes it. Removing only an `import` block after importing is safe. A
  configuration that manages the group or project as a resource can delete other people's grants
  with it; see [Destroying](#destroying).
- **If the team is not a group yet,** create it and its full member list with the
  [Create a new team](#create-a-new-team) configuration.
- **If the team edits the project,** see the `Admin` on the project row in
  [Choose a role](#choose-a-role), which also manages access and can delete the project. To view
  datasets, add `Cluster data viewer` on the project.
- **Saved or default compute configs** need only `Compute config deployer` above. **If the compute
  config must be defined inline** in a job, service or workspace, `Admin` on the cloud is the only
  recommended role that allows it; it also manages access and reaches every project on the cloud.
  See [Choose a role](#choose-a-role).
- **Role names are exact and case-sensitive.** Check the name against the
  [roles reference](https://docs.anyscale.com/iam/access-control/roles); [Choose a role](#choose-a-role)
  explains which roles fit.
- **Adding a person later:** edit `members` only where Terraform already manages the group's full
  member list; then add them and no grant changes. Otherwise add them in the console, or first
  adopt the group's full member list as described in
  [Adopting access that already exists](#adopting-access-that-already-exists): creating
  `anyscale_iam_user_group_members` with one email removes everyone else.

The full configuration is also at
[`first-grant`](https://github.com/anyscale/terraform-provider-anyscale/tree/main/examples/guides/rbac-access-patterns/first-grant).

## Baseline access for everyone (optional)

**Optional.** This gives every current and future member read access to every cloud and project,
production included. Skip it unless you want that.

In a converted organization, a new member gets only what the All Users group holds, plus any
roles and groups chosen for them in the console when they were invited. The group holds every
member automatically (people, not service accounts). `Reader` on the organization shows everything in it,
read-only; `Reader` on one cloud shows that cloud and everything in it; `Viewer` on a cloud only
shows that the cloud exists.

```hcl
terraform {
  required_version = ">= 1.10"
  required_providers {
    anyscale = {
      source = "anyscale/anyscale"
    }
  }
}

provider "anyscale" {}

data "anyscale_organization" "current" {}

# The "All Users" group holds every member automatically. The data source
# matches `name` exactly; the group is named "All Users" unless one of
# yours already held that name when the organization converted, in which
# case find its name with the anyscale_iam_user_groups data source.
data "anyscale_iam_user_group" "all_users" {
  name = "All Users"
}

data "anyscale_iam_role" "reader" {
  name = "Reader"
}

resource "anyscale_iam_role_grant" "all_users_baseline" {
  user_group_id   = data.anyscale_iam_user_group.all_users.id
  role_id         = data.anyscale_iam_role.reader.id
  organization_id = data.anyscale_organization.current.id
}
```

For a narrower baseline, skip the organization grant and grant `Reader` on individual clouds
instead. Never use a deny role such as `Deny workload operation` here: it gives no read access and
takes write access away, from every member on the cloud, and it can leave every other admin
unable to revoke it.

## Common access patterns

Each pattern below is a runnable configuration under
[`examples/guides/rbac-access-patterns`](https://github.com/anyscale/terraform-provider-anyscale/tree/main/examples/guides/rbac-access-patterns).
They are separate configurations: copy the one that matches your need. Read
[Before you start](#before-you-start) first: role grants need a converted organization and the
role bindings feature flag.

| Need | Roles and scopes | Example |
|---|---|---|
| A team works in its own project | `Workspace operator`, `Job operator`, `Service operator` (delete unused ones) on the project; `Compute config deployer` on the cloud; `Base image deployer` on the organization | [`team-project-access`](https://github.com/anyscale/terraform-provider-anyscale/tree/main/examples/guides/rbac-access-patterns/team-project-access) |
| Analysts read production | `Reader` on the production project; `Viewer` on the cloud. This grants read access; it does not remove write access someone already holds (see below) | [`read-only-production`](https://github.com/anyscale/terraform-provider-anyscale/tree/main/examples/guides/rbac-access-patterns/read-only-production) |
| One person reads one project | `Reader` on the project; `Viewer` on its cloud. See [One person](#one-person-grant-a-user-not-a-group) | [`one-person`](https://github.com/anyscale/terraform-provider-anyscale/tree/main/examples/guides/rbac-access-patterns/one-person) |
| Two teams share one cloud | `Reader` on the cloud for the platform group (views every project on it; changes go through Terraform); for the application group, `Workspace operator`, `Job operator`, `Service operator` (delete unused ones) on its project, `Compute config deployer` on the cloud, and `Base image deployer` on the organization | [`shared-cloud`](https://github.com/anyscale/terraform-provider-anyscale/tree/main/examples/guides/rbac-access-patterns/shared-cloud) |
| Automation runs jobs and deploys compute | `Job operator` on the project, `Compute config deployer` on the cloud, `Custom image deployer` on the organization | [`service-account-automation`](https://github.com/anyscale/terraform-provider-anyscale/tree/main/examples/guides/rbac-access-patterns/service-account-automation) |
| One group holds the same role on several projects | `Workspace operator`, `Job operator`, `Service operator` (delete unused ones) on each project; `Compute config deployer` on the cloud; `Base image deployer` on the organization | [`group-based-grants`](https://github.com/anyscale/terraform-provider-anyscale/tree/main/examples/guides/rbac-access-patterns/group-based-grants) |
| Organization administrators | `Admin` on the organization, through a group you control | [`org-admin`](https://github.com/anyscale/terraform-provider-anyscale/tree/main/examples/guides/rbac-access-patterns/org-admin) |

Three rules apply to every pattern:

- **Prefer groups.** Bind a role to a group once, then add and remove people by editing the
  group's member list. No grant changes when a person joins or leaves.
- **Grant the narrowest scope.** A role on the organization reaches every cloud and project in
  it; a role on a cloud reaches its projects; a role on a project reaches only that project.
- **Bind on both sides of the project boundary.** A project role gives nothing on its cloud. Add
  `Viewer` on the cloud for people who only read it; for people who run workloads add
  `Compute config deployer` on the cloud instead, plus an image deployer on the organization. See
  [Roles for running workloads](https://docs.anyscale.com/iam/access-control/access-patterns#run-workloads).

**A read-only pattern is not a restriction.** `anyscale_iam_role_grant` never removes a grant it
does not manage. (Granting a deny role does reduce what the principal can do.) If someone already
holds a write role on the project, directly, through another group, or inherited, granting
`Reader` leaves it. Check effective access on the person's entry on the Users page in
**Users & IAM**. The [`anyscale_iam_role_binding`](../data-sources/iam_role_binding.md) data
source shows only direct grants on one scope and does not resolve group membership. To remove
other grants, use the authoritative `anyscale_iam_role_binding` after reading
[Managing every grant on a scope](#managing-every-grant-on-a-scope-anyscale_iam_role_binding).

### Create a new team

To create the group and set its full member list, use `anyscale_iam_user_group` and
`anyscale_iam_user_group_members`. This complete configuration creates the group, sets its
members and gives it the same grants as [First grant](#first-grant-an-existing-group-on-an-existing-project)
on an existing project. Change the three names and the emails:

```hcl
terraform {
  required_version = ">= 1.10"
  required_providers {
    anyscale = {
      source = "anyscale/anyscale"
    }
  }
}

provider "anyscale" {}

data "anyscale_organization" "current" {}

data "anyscale_cloud" "this" {
  name = "my-cloud"
}

data "anyscale_project" "this" {
  name     = "my-project"
  cloud_id = data.anyscale_cloud.this.id
}

data "anyscale_iam_role" "compute_config_deployer" {
  name = "Compute config deployer"
}

data "anyscale_iam_role" "base_image_deployer" {
  name = "Base image deployer"
}

# Delete any of the three operator roles the team does not need; keep at
# least one. To swap one for another later, add the new role, apply, then
# remove the old one: the names are for_each keys, so swapping them in
# place destroys one grant and creates another with no order between them.
locals {
  project_roles = toset([
    "Workspace operator",
    "Job operator",
    "Service operator",
  ])
}

data "anyscale_iam_role" "project_operator" {
  for_each = local.project_roles
  name     = each.value
}

resource "anyscale_iam_user_group" "team" {
  name = "my-team"
}

# AUTHORITATIVE: anyone in the group but not in this list is removed on
# every apply, including people added in the console.
resource "anyscale_iam_user_group_members" "team" {
  user_group_id = anyscale_iam_user_group.team.id

  members = [
    "dev1@example.com",
    "dev2@example.com",
  ]
}

# ADDITIVE: these grant one role each on one project and never remove
# other grants. Changing any argument replaces the grant, so create the
# replacement first to avoid a gap in access.
resource "anyscale_iam_role_grant" "team_runs_workloads" {
  for_each      = data.anyscale_iam_role.project_operator
  user_group_id = anyscale_iam_user_group.team.id
  role_id       = each.value.id
  project_id    = data.anyscale_project.this.id

  lifecycle {
    create_before_destroy = true
  }
}

resource "anyscale_iam_role_grant" "team_deploys_compute" {
  user_group_id = anyscale_iam_user_group.team.id
  role_id       = data.anyscale_iam_role.compute_config_deployer.id
  cloud_id      = data.anyscale_cloud.this.id
}

resource "anyscale_iam_role_grant" "team_uses_images" {
  user_group_id   = anyscale_iam_user_group.team.id
  role_id         = data.anyscale_iam_role.base_image_deployer.id
  organization_id = data.anyscale_organization.current.id
}
```

- **Leave a person out until they have accepted.** Everyone in `members` must already be an
  organization member. All emails are resolved before anything changes: one email that is not a
  member fails the apply and the error names every bad email; no member is added or removed,
  though other resources in the same apply, such as the new group, are still created.
- **`members` is authoritative.** Anyone not listed is removed on every apply, including people
  added in the console. A person who leaves the organization drops out; the next apply proposes
  adding them back and fails.
- **Destroy removes more here.** The group is a managed resource, so `terraform destroy` deletes
  it and every grant it holds; see [Destroying](#destroying).
- To create a new project too, use `anyscale_project` as in
  [`team-project-access`](https://github.com/anyscale/terraform-provider-anyscale/tree/main/examples/guides/rbac-access-patterns/team-project-access).

To invite someone before adding them, add an invitation and apply; after its `status` is
`accepted`, add the email to `members` and apply again:

```hcl
resource "anyscale_iam_organization_invitation" "new_member" {
  email = "new@example.com"
}
```

Use `anyscale_iam_organization_invitation` to send an invitation to someone who is not a member
yet; use `anyscale_iam_organization_user` to adopt an existing member without sending an email, or
to declare membership keyed by email - it emails an invitation if the person is not a member yet.

The full configuration is at
[`new-team`](https://github.com/anyscale/terraform-provider-anyscale/tree/main/examples/guides/rbac-access-patterns/new-team).

### Choose a role

| Goal | Role | Scope |
|---|---|---|
| Read one project | `Reader` | the project |
| | `Viewer` | its cloud |
| Edit one project (launching also needs the cloud and image roles below) | `Admin` on the project; it also manages access and can delete the project | the project |
| Run jobs, services or workspaces | `Job operator`, `Service operator` or `Workspace operator` | the project |
| | `Compute config deployer` | its cloud |
| | `Base image deployer` (Anyscale base images) and/or `Custom image deployer` (your images) | the organization |
| Manage a cloud and everything in it, including access | `Admin` | the cloud |
| Administer the organization | `Admin`, through a group | the organization |

- The narrower roles for these needs are `legacy`, deprecated, with no recommended replacement:
  - editing a project: `Project writer`
  - managing a cloud without reaching its projects: `Cloud owner`
  - creating projects and compute configs, including inline ones: `Cloud collaborator`
- The project role is not a restriction: another grant, for example to All Users, can supply the
  cloud and image roles launching needs.
- `Compute config deployer` includes viewing the cloud, so the group does not also need `Viewer`.
  `Viewer` is still needed on a cloud where the group has no deployer role, as in
  [One person](#one-person-grant-a-user-not-a-group) and read-only production.
- Save the compute config first: saved or default compute configs need only `Compute config
  deployer`. If a compute config must be defined inline in a job, service or workspace, `Admin` on
  the cloud is the only recommended role that allows it; it also manages access and reaches every
  project on the cloud. (The narrower `legacy` role is in the note above.)
- Registering a new custom image needs `Custom image operator` on the organization; `Custom image
  deployer` only uses existing images. Running a workload with an external image URI can register a
  new image, so it can need this role too.
- `Legacy` roles are hidden from the console in an organization created on role bindings, and
  marked `legacy` in a converted one; they still work by exact name in Terraform. The
  [roles reference](https://docs.anyscale.com/iam/access-control/roles) lists every built-in role
  and what it allows.

## One person: grant a user, not a group

A grant to a user takes the user's `user_id` (`usr_...`), not their email. Look it up by email and
use its **`user_id`** attribute, not `id` (that is the identity ID, a different value).

This complete configuration gives one person read access to one project and its cloud. Change the
names and email:

```hcl
terraform {
  required_version = ">= 1.10"
  required_providers {
    anyscale = {
      source = "anyscale/anyscale"
    }
  }
}

provider "anyscale" {}

data "anyscale_cloud" "this" {
  name = "my-cloud"
}

data "anyscale_project" "this" {
  name     = "my-project"
  cloud_id = data.anyscale_cloud.this.id
}

data "anyscale_iam_organization_user" "person" {
  email = "alice@example.com"
}

data "anyscale_iam_role" "reader" {
  name = "Reader"
}

data "anyscale_iam_role" "viewer" {
  name = "Viewer"
}

resource "anyscale_iam_role_grant" "person_reads_project" {
  user_id    = data.anyscale_iam_organization_user.person.user_id
  role_id    = data.anyscale_iam_role.reader.id
  project_id = data.anyscale_project.this.id
}

# A project grant gives nothing on its cloud; Viewer lets the person see it.
resource "anyscale_iam_role_grant" "person_views_cloud" {
  user_id  = data.anyscale_iam_organization_user.person.user_id
  role_id  = data.anyscale_iam_role.viewer.id
  cloud_id = data.anyscale_cloud.this.id
}

output "granted_to" {
  value       = data.anyscale_iam_organization_user.person.email
  description = "Email the grants target; check it in the plan before applying"
}
```

- These grants do not limit access the person already has: check their entry on the Users page in
  **Users & IAM**, including what All Users holds.
- Some members have no user ID (`user_id` is null); a grant cannot target them.
- The email lookup matches the whole address, ignoring case. An email that belongs to someone else
  matches that person, so check `granted_to` in the plan before applying; an address nobody has
  fails the plan.
- **When production is a whole cloud,** grant `Reader` on that cloud instead of `Reader` on each
  project in it. `Reader` on the cloud shows the cloud and everything in it, read-only.
- Resources that take an email (`anyscale_iam_user_group_members`) and grants that take an ID
  cannot share a variable; keep emails and IDs in separate places.

### Service accounts

A service account is a principal like a user: a grant takes its `user_id`. It starts with only what
the All Service Accounts group holds, so grant exactly what its automation does. Use the plural `anyscale_iam_organization_users` data
source with `is_service_account = true` (the singular data source also matches people), then keep
only the exact email, because the `email` filter is a partial match:

```hcl
data "anyscale_iam_organization_users" "automation" {
  email              = "ci@example.com"
  is_service_account = true
}

# The email filter is a partial match, so keep only the exact address. No
# exact match gives null, and reading user_id from it fails the plan.
locals {
  service_account = one([
    for u in data.anyscale_iam_organization_users.automation.users :
    u if lower(u.email) == lower("ci@example.com")
  ])
}
```

The
[`service-account-automation`](https://github.com/anyscale/terraform-provider-anyscale/tree/main/examples/guides/rbac-access-patterns/service-account-automation)
example is the complete configuration and uses this lookup; its grants use
`local.service_account.user_id`. It grants `Job operator` on the project, `Compute config deployer`
on the cloud and `Custom image deployer` on the organization; drop a role the automation does not
need. Use `Custom image deployer` for your own images and `Base image deployer` for Anyscale base
images. If you know only the service account's name, use `name = "ci"` instead of `email` and
filter on `u.name == "ci"`.

## Adding and removing people

**Add a person** (a converted organization):

1. Invite them with [`anyscale_iam_organization_invitation`](../resources/iam_organization_invitation.md)
   - one resource per person; see
   [Inviting people](#inviting-people-limits-single-sign-on-directory-sync) for rate limits,
   single sign-on, and directory sync, which decide whether Terraform can invite at all.
2. Wait for the emailed invitation to be accepted. The invitation's `status` attribute (`pending`,
   `accepted`, `expired`) shows where the person is; a plan while it is pending shows no diff.
3. Add their email to the team group's `members` - only if Terraform already manages that group's
   full member list. Otherwise creating `anyscale_iam_user_group_members` with one email removes
   everyone else: add the person in the console instead, or first copy the group's current
   `members` and import it as described in
   [Adopting access that already exists](#adopting-access-that-already-exists). The plan shows
   one in-place update; after the apply the person holds every role the group holds, plus any
   [baseline](#baseline-access-for-everyone-optional) granted to All Users. Nothing else in the
   configuration changes.

### Removing a person

To remove a person from a team, delete their email from `members`, where Terraform manages the
full list; if Terraform does not manage the list, remove them in the console instead. They leave
the group on the next apply and lose every role that group held. Check what they keep:

- Their entry on the Users page in **Users & IAM** shows what actually applies.
- Other groups: read each with the [`anyscale_iam_user_group`](../data-sources/iam_user_group.md)
  data source, whose `members` lists its emails.
- What All Users holds applies to every member.
- Direct grants: read the project, its cloud and the organization with the
  [`anyscale_iam_role_binding`](../data-sources/iam_role_binding.md) data source. Each lookup shows
  only direct grants on the scope you name, and does not resolve group membership.

Access may remain through another group or a direct grant. To remove someone from the
**organization**, use the console (Users & IAM), or your identity provider if the organization
uses directory sync; destroying any membership resource here never evicts anyone - see
[Inviting people](#inviting-people-limits-single-sign-on-directory-sync).

**Change what someone may do:** edit the grants, not the people. A new role is a new
`anyscale_iam_role_grant`. A changed `role_id` replaces the grant, and Terraform destroys first by
default: set `lifecycle { create_before_destroy = true }` on the grant, or the group is briefly
without access. Where role names are `for_each` keys, as in the operator grants above, add the new
role and apply, then remove the old one and apply: swapping a key destroys one grant and creates
another with no order between them. A person's organization-level base role is given
directly only in an unconverted organization - see
[Managing a team without groups](#managing-a-team-without-groups).

**Verify.** A `terraform plan` shows a grant you declare that was revoked elsewhere as a create,
and an authoritative `anyscale_iam_role_binding` shows an update that would revoke a grant someone
added. For `anyscale_iam_role_grant`, plan does **not** show grants someone added elsewhere. To see
those, read the scope with the [`anyscale_iam_role_binding`](../data-sources/iam_role_binding.md)
data source, or `anyscale role-binding policy generate` from the CLI.

## Adopting access that already exists

**An existing group does not need importing.** To grant a role to an existing group, read it with
the [`anyscale_iam_user_group`](../data-sources/iam_user_group.md) data source. To manage its
members too (not possible for directory-synced groups), first copy the data source's `members`
emails into your configuration, then import both `anyscale_iam_user_group` and
`anyscale_iam_user_group_members` by group ID; the members resource is authoritative and removes
anyone not listed, including on the first apply.

First check that no other Terraform configuration manages the grant. If one does:

- not yet in your state: delete your declaration, and its `import` block;
- already in your state: first follow
  [Stop managing something and keep the access](#stop-managing-something-and-keep-the-access), so
  your state forgets the grant without revoking it.

With two owners, removing an applied or imported block revokes the other team's access.

Find the grant by reading the scope with the
[`anyscale_iam_role_binding`](../data-sources/iam_role_binding.md) data source, whose `roles` map
lists the direct grants on it, keyed by role ID (`rol_...`); each value lists `user_ids` and
`user_group_ids`:

```text
roles = {
  "rol_abc..." = { user_ids = null, user_group_ids = ["ug_def..."] }
}
```

Do not declare a grant just to discover its ID: if it
does not exist, that apply creates it, along with any other grants in the same apply.

Do not create a duplicate of a grant that already exists - the API refuses with "Role Grant
Already Exists", and the message names the import ID to adopt it instead. That error is useful
when you hit it by accident, not as a lookup:

```text
<scope_type>/<scope_id>/<principal_type>/<principal_id>/<role_id>
```

where `scope_type` is `organization`, `cloud` or `project` and `principal_type` is `user` or
`user_group`. For a user, use `user` and the person's `user_id` from the
[`anyscale_iam_organization_user`](../data-sources/iam_organization_user.md) data source:
`project/<project_id>/user/<user_id>/<role_id>`. The binding's own ID (`rb_...`) works too, and an
`import` block with `for_each` adopts many at once (Terraform 1.7 or later).

To adopt one grant, write a configuration that holds only that grant and its lookups, plus the
`import` block. This complete configuration adopts a `Reader` grant for the group on the project:

```hcl
terraform {
  required_version = ">= 1.10"
  required_providers {
    anyscale = {
      source = "anyscale/anyscale"
    }
  }
}

provider "anyscale" {}

data "anyscale_cloud" "this" {
  name = "my-cloud"
}

data "anyscale_project" "this" {
  name     = "my-project"
  cloud_id = data.anyscale_cloud.this.id
}

data "anyscale_iam_user_group" "team" {
  name = "my-team"
}

data "anyscale_iam_role" "reader" {
  name = "Reader"
}

resource "anyscale_iam_role_grant" "team_reads_project" {
  user_group_id = data.anyscale_iam_user_group.team.id
  role_id       = data.anyscale_iam_role.reader.id
  project_id    = data.anyscale_project.this.id
}

import {
  to = anyscale_iam_role_grant.team_reads_project
  id = "project/${data.anyscale_project.this.id}/user_group/${data.anyscale_iam_user_group.team.id}/${data.anyscale_iam_role.reader.id}"
}
```

Apply only if the plan shows `1 to import, 0 to add, 0 to change, 0 to destroy`. A change or
replacement on the imported grant means the configuration does not match it.

In a larger configuration such as [First grant](#first-grant-an-existing-group-on-an-existing-project),
add an `import` block to one of its grant instances, for example:

```hcl
import {
  to = anyscale_iam_role_grant.team_runs_workloads["Job operator"]
  id = "project/${data.anyscale_project.this.id}/user_group/${data.anyscale_iam_user_group.team.id}/${data.anyscale_iam_role.project_operator["Job operator"].id}"
}
```

That instance is listed as imported with no change to it; the other grants show as creates. Any of
them that already exists needs its own `import` block, or the apply fails with "Role Grant Already
Exists". Every part of the ID must already exist and be readable at plan time. If the group or
project is created in the same configuration, its ID is only known after apply and Terraform
rejects the import block; create it first, then add the `import` block. The "Role Grant Already
Exists" error prints the existing grant's import ID, which you can paste into the block unchanged.
Once imported, Terraform manages the grant: removing its resource block or its `for_each` key, or
destroying it, revokes it. Removing only the `import` block after importing is safe; the grant stays
managed. `terraform state rm` forgets it in Terraform only; the live grant stays.

The common case is an organization just converted to role bindings: conversion creates bindings
for the access people already had, so import those rather than re-creating them. Take the role ID
from the `roles` map, or look up the `legacy` name the binding holds (for example `Project reader`,
`legacy`, deprecated); a lookup of `Reader` would not match it. The full conversion sequence, and
which bindings conversion creates, is in [Organization access mode](#organization-access-mode).

The alternative is to take over **every** direct grant on one scope with
[`anyscale_iam_role_binding`](../resources/iam_role_binding.md), imported by
`<scope_type>/<scope_id>` - but its first apply revokes every grant the policy does not name,
including grants made in the console. Read
[Managing every grant on a scope](#managing-every-grant-on-a-scope-anyscale_iam_role_binding)
before doing that.

## Diagnostics

IDs in error messages carry a type prefix: `rol_` role, `ug_` user group, `usr_` user, `prj_`
project, `cld_` cloud, `org_` organization, `rb_` role binding.

| Message | Why | Do this |
|---|---|---|
| "Role bindings are not enabled" | The role bindings feature flag is off for your organization. While Terraform reads the resource, its state is kept unchanged. | Contact support@anyscale.com to enable it. See [Role bindings (beta)](#role-bindings-beta). |
| "Organization Not Converted to Role Bindings" | The organization still uses the collaborator permission model. | Convert it in **Users & IAM** - the move is one way; see [Migrate to role bindings](https://docs.anyscale.com/iam/access-control/migrate-access) and [Organization access mode](#organization-access-mode). In an unconverted organization, manage organization roles with `anyscale_organization_user_role` instead. |
| "Not Allowed to Manage Access" | This identity does not manage IAM on the scope, holds a deny role that removes manage access, or names a group it cannot see. | Check which identity the token is with `data "anyscale_user" {}` and its `email` attribute. Apply as an organization owner or a holder of the `Admin` role there, or ask an admin. |
| "Role Grant Already Exists" | The principal already holds that role on that scope; the message names the existing grant's import ID. | First check no other Terraform configuration manages it. Import it instead of creating it, or remove the duplicate declaration. See [Adopting access that already exists](#adopting-access-that-already-exists). |
| "Organization Uses Role Bindings" | The organization is converted; this collaborator-model resource cannot write there. | Stop managing that access with this resource and use `anyscale_iam_role_grant` on a user group or user. Destroying `anyscale_organization_user_role` only warns. |
| "RBAC Is Managed in Azure" | An Anyscale control plane in Azure manages access with Azure RBAC. | Manage access in the Azure portal. Creating, changing or importing the access resources fails at plan; destroying one or a no-change plan still works. |
| "Organization Is Converting to Role Bindings" | The conversion is still running, so writes through the deprecated resources are refused. | Retry after the conversion finishes. |
| "Role Grant Revoked Outside Terraform" (warning) | A grant you declare was revoked elsewhere; the plan shows it as a create. | Review and apply to recreate it, or remove the grant from configuration. |
| "Role Not Found" | The role name is not an exact, case-sensitive match, or the role is archived. | Use the exact name from the [roles reference](https://docs.anyscale.com/iam/access-control/roles). Archived roles cannot be looked up or granted. |
| "Role Is Archived" | The role cannot be newly assigned. | Pick another role. |
| "User Group Name Already Exists" | Group names match ignoring letter case and spacing, so the message may quote your spelling while the existing group is spelled differently. | Find its exact name or ID with the `anyscale_iam_user_groups` data source. To grant a role to the existing group, read it with the `anyscale_iam_user_group` data source; you do not need to import it. To manage its members too (not possible for directory-synced groups), copy the data source's `members` emails into your configuration first, then import both resources by group ID. |
| "Role or User Group Not Found" | An `anyscale_iam_role_binding` policy names a role or group that does not exist (a deleted group is reported this way). A role grant gives a different error. A group that exists but that this identity cannot see is reported as "Not Allowed to Manage Access", not as missing. | Check the role and group names; recreate a deleted group. |
| "Organization Admin Group Is Managed by Anyscale" | A role grant named the organization admin group, tried to remove one of its bindings, or a policy tried to add a role to it. | The platform owns its bindings; the error says which change to make. Use a group you control, as in [`org-admin`](https://github.com/anyscale/terraform-provider-anyscale/tree/main/examples/guides/rbac-access-patterns/org-admin). |
| "Policy Would Revoke a Frozen Role Binding" | An `anyscale_iam_role_binding` policy would remove a binding Anyscale froze, including the Super Admins group's. | The error names the binding; add it to `roles` to keep it. |
| "Policy Would Revoke Your Own Role Binding" | The policy omits a direct binding this identity holds; the API never lets an identity revoke its own. | Name it in `roles` to keep it, or apply with a different identity. |
| "Cannot Manage User Group" | In a converted organization, the group exists but this identity does not manage IAM on the group itself. The refused request changed nothing, but earlier requests in the same apply may have changed the group's members; check them before you apply again. | Use a token that manages IAM on the group, or manage the group outside Terraform. |
| "Cannot Grant a Role to the Provider's Own Identity" | The API refuses to let an identity grant itself a role. | Bind a user group the identity belongs to, or apply with a different identity. |
| "Cannot Revoke the Provider's Own Role Grant" | The API never lets an identity revoke its own grant. | Revoke it in the console or with a different identity; `terraform state rm` stops managing it but leaves the grant live. |
| "Role Grant Not Readable", "Role Binding Not Readable" | This identity does not manage IAM on the cloud or project, which still exists (HTTP 403); state is kept. A missing or deleted scope ID returns HTTP 404 "not found" instead, and a grant on it is dropped from state with a warning. | Restore that access, or run the destroy as an identity that has it, or run `terraform state rm` for the grant (it forgets the grant in Terraform only; the live grant stays). The `anyscale_iam_role_binding` data source fails on a deleted scope as well. |
| Binding disappears from state | It was revoked outside Terraform, or its group, cloud or project was deleted. | The next plan recreates it; for a deleted cloud or project, remove the grant from configuration instead. |

## Which resource manages what

| Scope | Resource | Manages |
|---|---|---|
| Organization membership | [`anyscale_iam_organization_user`](../resources/iam_organization_user.md) | Whether the user is under Terraform management. It cannot create a member - people join by invitation - but declaring it adopts an existing member with no API call. Destroying it removes nobody: it cancels only a still-pending invitation this resource itself sent. |
| Organization role | [`anyscale_organization_user_role`](../resources/organization_user_role.md) | One user's `base_role` and `deny_roles` in the organization. Authoritative over that one user's role - not over who is a member. |
| User groups (Beta) | [`anyscale_iam_user_group`](../resources/iam_user_group.md), [`anyscale_iam_user_group_members`](../resources/iam_user_group_members.md) | A group's name, and its **entire** member list. Not what the group may access - see role bindings, next row. See [User groups (Beta)](#user-groups-beta). |
| Role grants (Beta) | [`anyscale_iam_role_grant`](../resources/iam_role_grant.md), [`anyscale_iam_role_binding`](../resources/iam_role_binding.md), [`anyscale_iam_role`](../data-sources/iam_role.md) and [`anyscale_iam_role_binding`](../data-sources/iam_role_binding.md) data sources | One role held by one user group, one user or one service account on one cloud, project, or the organization (`anyscale_iam_role_grant`), or every direct grant on a scope (`anyscale_iam_role_binding`). **Converted organizations only** - see [Organization access mode](#organization-access-mode). See [Role bindings (Beta)](#role-bindings-beta). |
| Cloud access (unconverted organizations) | [`anyscale_cloud_access`](../resources/cloud_access.md) | **Authoritative** for one cloud's whole member list: cloud roles, deny roles and project roles on the projects you name. Deprecated; see [Deprecated access resources and attributes](#deprecated-access-resources-and-attributes). |
| Cloud IAM mapping | [`anyscale_cloud_iam_mapping`](../resources/cloud_iam_mapping.md) | **Authoritative** for one cloud deployment's IAM mapping: which cloud IAM identity a launching workload gets. Not a person's access to the cloud. |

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
   ([Choose a role](#choose-a-role)). If your groups come from an identity provider (SCIM), talk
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
   See [Choose a role](#choose-a-role). People who only read a project still need `Viewer` on its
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
Role bindings are also behind a feature flag (see [Role bindings (Beta)](#role-bindings-beta)). A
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

For the errors and what to do, see [Diagnostics](#diagnostics).

Terraform **cannot detect** a conversion: after it, `anyscale_organization_user_role` reads with
no base role and warns, keeping its last recorded value, and the next write fails.

Role-binding writes are refused until the organization converts. After converting in **Users & IAM**
and removing `anyscale_organization_user_role` from configuration (see
[Migrating](#migrating-from-the-collaborator-permission-model)), declare an `anyscale_iam_role_grant`
for each grant you want Terraform to manage and import the existing binding as in
[Adopting access that already exists](#adopting-access-that-already-exists). An `import` block with
`for_each` adopts many at once (Terraform 1.7 or later). Using the same `terraform` and `provider`
blocks as [Before you start](#before-you-start), this fragment adopts a grant per key in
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

## Inviting people: limits, single sign-on, directory sync

`anyscale_iam_organization_user` and `anyscale_iam_organization_invitation` both send invitations, and both
are subject to the same constraints.

- **Apply success is not access.** A person who is not yet a member has only been *invited*. Check
  the invitation's `status` (`pending`, `accepted`, `expired`) to see where they are. Accepting does
  not by itself grant access to any resource: in a converted organization a new member gets only
  what the All Users group holds, plus any roles and groups chosen for them in the console when
  they were invited.
- **Rate limits are per organization**, shared with the Anyscale console and not per configuration:
  by default at most 20 pending invitations at once and 20 sent per 24 hours. Anyscale can change
  both per organization. A `for_each` that invites more people than the limit fails partway
  through the apply, leaving earlier invitations sent. Invite in batches, or ask Anyscale to raise
  the limit.
- **Single sign-on `required`:** creating an invitation is refused, because the emailed link would be
  rejected on use while still spending one of the 20 daily invitations. Bring the person in through
  your identity provider; once they have logged in, `anyscale_iam_organization_user` adopts them. If the
  provider cannot read the organization's SSO mode, it sends the invitation and attaches a warning.
- **Directory sync (SCIM):** an organization with a directory connected refuses to create
  invitations; the directory is the source of truth for who is a member. Existing members can
  still be adopted and read. Manage membership through your identity provider.
- **Re-inviting a pending address** silently invalidates the earlier invitation and creates a new one
  with a new `id`; letter case does not matter. A tracked earlier invitation then reads `expired`
  on its next plan.
- **Destroying never removes a member.** Destroying `anyscale_iam_organization_user` cancels only a
  still-pending invitation it sent, and never evicts anyone who had joined or was adopted. Destroying
  `anyscale_iam_organization_invitation` revokes a pending invitation and has no effect on an accepted
  one. Neither resource can remove someone's access.

## User groups (beta)

~> **Beta.** User groups are a Beta feature. Beta resources may change incompatibly; every breaking
change is listed in the changelog. If you depend on these resources, pin the minor version you have
tested (patch releases only), for example `version = "~> 0.50.0"` in the provider's
`required_providers` block, and read the changelog before upgrading.

An Anyscale **user group** is a named set of organization members. This provider manages groups in
four types:

| Type | Does |
|---|---|
| [`anyscale_iam_user_group`](../resources/iam_user_group.md) | Creates, renames, and deletes one group. Does not manage who is in it. |
| [`anyscale_iam_user_group_members`](../resources/iam_user_group_members.md) | The **complete** member list of one group, keyed by email. |
| [`anyscale_iam_user_group`](../data-sources/iam_user_group.md) data source | Reads one group by `id` or `name`, including directory-synced groups and the All Users group. |
| [`anyscale_iam_user_groups`](../data-sources/iam_user_groups.md) data source | Lists the organization's groups. |

Managing groups needs the organization-level permission to manage IAM (an organization admin).

### What is in scope, and what is not

In scope: creating and renaming groups, and managing who belongs to them. **Not managed here:** what a
group may access. Grant a group a role on a cloud, project, or the organization with
[`anyscale_iam_role_grant`](#role-bindings-beta). A group may also already hold grants set in the
Anyscale console or API, so adding or removing members can grant or revoke real access. A group's
organization roles (`base_role`) are not managed by this provider.

In a converted organization, the [`anyscale_iam_user_group`](../data-sources/iam_user_group.md) data
source reads `organization_role` from the group's role bindings, so it is `null` once every
`owner`, `collaborator` and image-reader role is revoked. If the token cannot read the bindings
(reading them needs manage-IAM), the data source keeps the pre-conversion value and warns.

### Members must already be in the organization

`anyscale_iam_user_group_members` takes **email addresses** and resolves each to a user in your
organization. An email that is not an organization member fails the apply; invite the person first
with [`anyscale_iam_organization_invitation`](../resources/iam_organization_invitation.md) and wait for them to
accept. Emails match case-insensitively, and state keeps the spelling from your configuration. After `terraform import`, a configuration that spells an
email with uppercase letters shows a one-time in-place update to `members`; it makes no API change.

Anyscale support staff accounts cannot be added to a group: the apply fails with an error that names the
email, and nothing is changed.

### `anyscale_iam_user_group_members` is authoritative

Anyone in the group who is not in `members` is **removed** - including people added through the
Anyscale console, and including on the first apply. `members = []` is allowed and empties the group.
Declare exactly one `anyscale_iam_user_group_members` per group; two configurations managing the same
group remove each other's members on every apply, and nothing can detect that from either state. A
person who leaves the organization drops out of the group; the next plan proposes re-adding them and
the apply fails, because they are no longer an organization member.

Anyscale manages these groups, and refuses changes to them whether or not the organization is
[converted](#organization-access-mode):

- **All Users** holds every member: Anyscale adds each one as they join, and members cannot be
  added or removed by hand. Do not manage it with `anyscale_iam_user_group_members`: it would show
  a perpetual diff, then fail with a 409. Granting it roles is how you give everyone who joins a
  baseline - see [Baseline access for everyone (optional)](#baseline-access-for-everyone-optional).
  If a group of yours already held this name, Anyscale's group takes a number suffix, such as
  `All Users 2`.
- **All Service Accounts** holds every service account. Its members cannot be added or removed
  either, and the group cannot be renamed or deleted. The `anyscale_iam_user_groups` data source
  lists it. Do not manage it with `anyscale_iam_user_group_members` either.
- The **organization admin group**, named **Super Admins**, cannot be deleted or renamed, its last
  member cannot be removed, and service accounts cannot join it. Anyscale owns its grants: see
  [Keeping your own access](#keeping-your-own-access).

### Directory-synced groups are read-only here

Groups created by directory sync (SCIM) are owned by your identity provider. The resources refuse to
manage them: importing one, or declaring members for it, fails with an error. Read them with the
`anyscale_iam_user_group` data source (its `source` attribute is `scim`) and reference their IDs from
other configuration. They can be named in grants and `anyscale_iam_role_binding` policies; the
identity provider keeps owning their membership. A group holding either identity-provider ID reports
`scim`, and Anyscale refuses to edit it. `source` is `user` (managed in Anyscale), `scim` (synced
from an identity provider), or null (a group with no recorded creator); built-in groups such as All
Users and All Service Accounts can report `user` or null, so do not use `source` to identify them.
Read All Users with the data source rather than importing it.

### Destroying

| What you destroy or remove | What goes with it |
|---|---|
| One `anyscale_iam_role_grant` | That grant only, including an imported one: once imported, deleting its block or destroying it revokes it |
| `anyscale_iam_user_group_members` | Every membership in the group; the group and its grants stay |
| `anyscale_iam_user_group` | Every member, and every role grant the group holds, including grants made outside Terraform |
| `anyscale_project` | Every direct role grant on the project, including grants made outside Terraform |
| `anyscale_iam_role_binding` | Every direct grant on its scope, whoever made it and whether or not the policy names it. It keeps the Terraform identity's own **direct** and frozen grants, and warns naming them; see [Keeping your own access](#keeping-your-own-access) |
| `anyscale_iam_organization_invitation` | A pending invitation is revoked; an accepted one only removes a harmless record. The member is never removed |
| `anyscale_iam_organization_user` | Nothing: it cancels only a pending invitation it sent and never removes a member |

Members of a deleted group lose everything they held through it. Changing a project's `name` or
`cloud_id` replaces the project, so an ordinary apply can delete it and every direct grant on it;
check the plan for "must be replaced" or "will be destroyed".

### Stop managing something and keep the access

`terraform state rm <address>` removes it from Terraform state only; the live grant, group or
membership stays. In Terraform 1.7 or later, a `removed` block stops managing it declaratively
without destroying it:

```hcl
removed {
  from = anyscale_iam_role_grant.team_deploys_compute

  lifecycle {
    destroy = false
  }
}
```

A `removed` block covers the whole resource, with all its `for_each` instances: add the `removed`
block and delete its resource block in the same change. To let go of one `for_each` key, run
`terraform state rm 'anyscale_iam_role_grant.team_runs_workloads["Job operator"]'` first, then
remove the key before the next apply. Removing the key first plans a revoke; if the key stays
after `state rm`, the next apply creates it again and fails with "Role Grant Already Exists".

**Keep everyone's access in the Create a new team configuration.** Release the group, its members
and every grant together:

1. Add a `removed` block with `lifecycle { destroy = false }` for each of
   `anyscale_iam_user_group.team`, `anyscale_iam_user_group_members.team`, and the three grant
   resources `anyscale_iam_role_grant.team_runs_workloads`, `team_deploys_compute` and
   `team_uses_images`.
2. Delete those five resource blocks in the same change.
3. Apply only if the plan shows `0 to destroy`.

Releasing the grants first and then deleting the group still deletes the group and every grant
it holds.

### Cost of reading membership

Reading membership fetches the whole organization's group memberships once per
`anyscale_iam_user_group_members`, so each plan scales with the number of groups you manage.

See [`examples/resources/anyscale_iam_user_group_members`](https://github.com/anyscale/terraform-provider-anyscale/tree/main/examples/resources/anyscale_iam_user_group_members)
for a runnable configuration.

### Managing a team without groups

Groups are one way to model a team. When you only need each person's *organization role*, which
groups do not manage, a `locals` map keyed by email can drive both the invitation loop and the role
loop. `anyscale_organization_user_role` works in
[unconverted organizations](#organization-access-mode) only:

Using the same `terraform` and `provider` blocks as
[Before you start](#before-you-start):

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

## Role bindings (beta)

~> **Beta, behind a feature flag.** Role bindings are a Beta feature. Beta resources can change
incompatibly between provider versions, so pin the minor version you have tested (patch releases
only), for example `version = "~> 0.50.0"` in the provider's `required_providers` block, and read
the changelog before upgrading; every breaking change is listed there. Anyscale enables them per organization while
customers migrate: contact support@anyscale.com for access. Without the flag, every call fails with
"Role bindings are not enabled". The organization must also be [converted](#organization-access-mode).

Each API object is a role binding with an `rb_` ID, and one `anyscale_iam_role_grant` creates
exactly one, so an `rb_` ID traced from the console or API corresponds to one grant resource.

`anyscale_iam_role_grant` grants **one role to one user group or one user on one scope** - exactly one of
`user_group_id` or `user_id`, and exactly one of `cloud_id`,
`project_id`, or `organization_id`. Look up the role with the [`anyscale_iam_role`](../data-sources/iam_role.md)
data source, which resolves a role by its exact, case-sensitive `name`. For the roles to give a
common need, see [Choose a role](#choose-a-role); the
[roles reference](https://docs.anyscale.com/iam/access-control/roles) lists every built-in role.
Some organizations still list `Admin` under its former name, `Organization owner`; the data source
resolves either name to the same role. For a complete configuration, see
[First grant](#first-grant-an-existing-group-on-an-existing-project).

### Each grant cannot be edited, only replaced

The API has no update, so changing any argument replaces the grant. Set `lifecycle { create_before_destroy = true }` when changing `role_id` so the
group is never briefly without access.

`anyscale_iam_role_grant` is **not authoritative**: Terraform manages only the grants you
declare. Declaring one that already exists fails with a conflict; see
[Adopting access that already exists](#adopting-access-that-already-exists).

`terraform destroy` plans the configuration first, and that plan reads every data source in it under
the identity running the destroy - so destroy with an identity that can read each data source the
configuration uses, such as role lookups.

### Managing every grant on a scope: `anyscale_iam_role_binding`

`anyscale_iam_role_binding` is the authoritative alternative. It owns **every direct binding on one
organization, cloud or project**, as a map from role ID to the users and user groups that hold it. It is
the Terraform form of `anyscale role-binding policy generate` and `apply`. Use it when one team owns all
access to a scope; use `anyscale_iam_role_grant` when several owners share it.

- **An apply revokes every direct binding the policy does not name**, including ones Anyscale grants
  itself, such as the Admin binding a project or cloud creator receives. The first apply on a scope
  that already has bindings is no exception. When the scope ID and every role and principal are known
  at plan time, the plan dry-runs the policy: a refusal an apply would report fails the plan instead,
  and a create warns naming each grant the first apply revokes - read it before you apply. A policy
  aimed at a project or cloud this same configuration creates is first checked at apply, not plan.
- **Bindings on a parent scope are not part of the policy** and are never touched.
- **Name your own binding.** Anyscale refuses a policy that revokes the identity Terraform runs as, so if
  that identity holds a direct binding on the scope, list it under its role (see the
  [example](../resources/iam_role_binding.md#example-usage)). Name the role the identity actually holds
  on that scope, not a fixed one: today a project or cloud creator holds the `Admin` role on it;
  scopes created earlier may carry
  a different role. Check with `anyscale role-binding policy generate` when unsure. An identity cannot grant
  itself a role, so one that reaches the scope only through a group needs no entry of its own. If
  that group's binding is on this same scope, name it: otherwise the apply revokes it, Anyscale
  does not refuse, and the identity can lose its permission to manage access. A group binding on a
  parent scope is not touched.
- **Never manage one scope with this resource and `anyscale_iam_role_grant` or a CLI `policy apply`.** Each
  revokes or re-creates the other's bindings on every apply.
- **Destroy revokes everything Anyscale allows.** It keeps the identity's own bindings and any frozen
  binding, and warns naming what it kept; the destroy plan lists what it will revoke and keep. An
  organization policy can hold group bindings other members rely on, so read that plan before
  destroying one.
- **Import** with `<scope_type>/<scope_id>`, for example `project/prj_...`.
- Like `anyscale_iam_role_grant`, it needs a [converted organization](#organization-access-mode).

### Keeping your own access

~> **Do not revoke your own way in.** Anyscale refuses adding a role to the organization admin
group and refuses revoking any of its bindings. A converted organization freezes those bindings: an
`anyscale_iam_role_binding` apply that would revoke one fails with "Policy Would Revoke a Frozen
Role Binding" (name the binding in `roles` to keep it), and a destroy keeps it; the destroy plan
lists what it keeps. Revoking the provider's own direct binding is refused too. Removing a *group*
binding that gives the Terraform identity its permission to manage access is not refused: if the
identity depends on a group binding you destroy, later applies fail until someone restores it in the
console. Keep the grant the Terraform identity relies on out of any configuration you might destroy,
or bind that identity directly.

### Role and scope must make sense together

The API does not check that a role suits the scope: binding an organization-only role to a cloud is
accepted and has no effect. Roles are referenced by ID, so renaming a role never replaces a binding.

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
lists the members it could not grant the declared role, and `unmanaged_grants` lists the grants it could not
revoke, each with a reason. Alert on `length(...) > 0` for either one: a non-empty `ungranted_members` means
someone lacks access your configuration declares, and a non-empty `unmanaged_grants` means someone has access
Terraform intends them not to have.

While `ungranted_members` is non-empty, the apply skips every revoke, so `unmanaged_grants` can also list
grants that were skipped rather than refused. State for an affected member shows the planned values, not the
granted ones, until the next plan retries.

In a converted organization the API refuses these writes outright; see [Diagnostics](#diagnostics), so the apply fails
at the first refused write instead. At project scope only the projects your configuration names are covered, so
an empty `unmanaged_grants` does not prove there is no access elsewhere.
