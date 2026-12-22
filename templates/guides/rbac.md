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

- **New to Anyscale access control?** Read [Before you start](#before-you-start), then
  [The model](#the-model), then work through
  [First grant: an existing group on an existing project](#first-grant-an-existing-group-on-an-existing-project).
- **Know what access you need and want the Terraform?** See
  [Choose a role](#choose-a-role) and [Common access patterns](#common-access-patterns).
- **Granting one person access?** See [One person: grant a user, not a group](#one-person-grant-a-user-not-a-group).
- **Moving from the collaborator permission model?** Read
  [Migrating from the collaborator permission model](#migrating-from-the-collaborator-permission-model)
  before you write configuration.
- **Looking up a resource or an error?** Start at
  [Which resource manages what](#which-resource-manages-what), then [Diagnostics](#diagnostics).

The [Anyscale access control documentation](https://docs.anyscale.com/iam/access-control/)
covers the console and the API; this guide covers the Terraform provider. The
[roles reference](https://docs.anyscale.com/iam/access-control/roles) lists what each built-in
role allows.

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

   If you are previewing a migration, exit the preview first: a preview shows the converted menu
   before anything has changed. Opening the Migration page changes nothing; do not apply a preview
   just to check, because migrating is permanent. If you cannot open Users & IAM, ask an
   organization admin.
2. **Role bindings are enabled for your organization.** They are Beta and enabled per
   organization. Check with `data "anyscale_iam_role" { name = "Viewer" }`: if it returns an ID,
   role bindings are enabled. An error "Role bindings are not enabled" means the feature flag is
   off; contact support@anyscale.com. See [Role bindings (beta)](#role-bindings-beta).
3. **Your token can manage access on each scope you change.** Check by reading the scope's grants
   with the `anyscale_iam_role_binding` data source: if it succeeds, the token manages access
   there; "Role Binding Not Readable" (HTTP 403) means it does not. Writes otherwise fail with
   "Not Allowed to Manage Access". A successful read does not allow granting a role to yourself,
   or changing the Super Admins group's grants. Apply as an organization owner, or a holder of the
   Admin role on each scope you change.
4. **The token points at the organization you mean.** The token decides which organization a run
   changes; `data "anyscale_organization"` shows its name.
5. **People are already members.** Group members and direct grantees must have accepted their
   invitation. `data "anyscale_iam_organization_user" { email = "person@example.com" }` succeeds
   only for an existing member with exactly that email (ignoring case; service accounts included).
   Otherwise invite first with
   [`anyscale_iam_organization_invitation`](../resources/iam_organization_invitation.md).
6. **Terraform 1.10 or later, with credentials.** `terraform version` shows the version.
   Credentials come from `anyscale login` or `ANYSCALE_CLI_TOKEN`.
7. **Not an Anyscale control plane in Azure.** On `console.azure.anyscale.com`, access is managed
   with Azure RBAC in the Azure portal, and the write resources here fail at plan with "RBAC Is
   Managed in Azure" - see [Organization access mode](#organization-access-mode).

Change the names and email to your own and run this configuration in an empty directory. It reads
only. It is also at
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

data "anyscale_project" "this" {
  name       = "my-project"
  cloud_name = "my-cloud"
}

# 1. Is role bindings enabled? An error here means the feature flag is off.
data "anyscale_iam_role" "viewer" {
  name = "Viewer"
}

# 2. Can this token manage access on the project? A 403 here means it cannot.
data "anyscale_iam_role_binding" "project" {
  project_id = data.anyscale_project.this.id
}

# 3. Is this email already a member? An error here means invite them first.
data "anyscale_iam_organization_user" "person" {
  email = "person@example.com"
}

output "organization" {
  value       = data.anyscale_organization.current.name
  description = "Name of the organization the token points at"
}

output "role_id" {
  value       = data.anyscale_iam_role.viewer.id
  description = "The Viewer role ID; an error means role bindings are off"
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
`Project reader` - to one **principal** on one **scope**. You do not need to know any IDs: look
each one up by name.

| Term | What it is | You know it by | How Terraform gets its ID |
|---|---|---|---|
| **Role** | A named set of permissions | Exact name, `Project writer` | `data.anyscale_iam_role` |
| **Principal: group** | A team | Group name | `data.anyscale_iam_user_group` |
| **Principal: user** | One person | Email | `data.anyscale_iam_organization_user`, attribute `user_id` |
| **Principal: service account** | An automation identity | Exact email | `data.anyscale_iam_organization_user`, attribute `user_id` |
| **Scope: project** | One project | Project and cloud name | `data.anyscale_project` |
| **Scope: cloud** | A cloud and its projects | Cloud name | `data.anyscale_cloud` |
| **Scope: organization** | Everything | Set by your token | `data.anyscale_organization` |
| **Grant** | One role, one principal, one scope. The API calls it a *role binding* | n/a | Created for you |

This guide is about a **converted** organization: one that uses role bindings. New organizations
start converted; an older organization is switched by an admin, one way, in **Users & IAM**. See
[Organization access mode](#organization-access-mode). A **direct** grant is one made on that exact
scope; a grant inherited from a parent scope is not direct.

Two resources write grants, and you never use both on the same scope:

| Resource | Manages | Removes grants it did not create? | Use when |
|---|---|---|---|
| [`anyscale_iam_role_grant`](../resources/iam_role_grant.md) | One grant | **No.** Additive. | Several teams or tools share access to a scope |
| [`anyscale_iam_role_binding`](../resources/iam_role_binding.md) | **Every** direct grant on one scope | **Yes.** Anything not listed is revoked. | One team owns all access to a scope |

**Scopes inherit downward, not upward.** A grant on the organization reaches every cloud and
project in it; a grant on a cloud reaches its projects; a grant on a project reaches only that
project. A grant on a project gives nothing on its cloud, so bind `Viewer` on the cloud for people
who work in its projects. Grant the narrowest scope that does the job.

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

**Membership is separate from access.** In a converted organization, joining grants a person
nothing: a new member holds no role until an admin grants one, usually to a group the person
belongs to - most broadly the All Users group every member joins automatically. A service account
also starts with no roles. The `owner`/`collaborator` base roles apply only in an unconverted
organization; see [Organization access mode](#organization-access-mode).

For a runnable, end-to-end tutorial of every RBAC resource, see
[`examples/resources/role_binding_workflow`](https://github.com/anyscale/terraform-provider-anyscale/tree/main/examples/resources/role_binding_workflow);
for the unconverted-organization equivalent,
[`examples/resources/organization_user_workflow`](https://github.com/anyscale/terraform-provider-anyscale/tree/main/examples/resources/organization_user_workflow).

## First grant: an existing group on an existing project

The common case: the team already exists as an Anyscale user group, and the project already exists
on a cloud. This configuration reads them by name and grants the group what it needs to work in
that project. Change the four names and apply; every value comes from a data source, and you do
not need any IDs. Read [Before you start](#before-you-start) first.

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
  name       = "my-project"
  cloud_name = "my-cloud"
}

data "anyscale_iam_user_group" "team" {
  name = "my-team"
}

data "anyscale_iam_role" "project_writer" {
  name = "Project writer"
}

data "anyscale_iam_role" "viewer" {
  name = "Viewer"
}

data "anyscale_iam_role" "compute_config_deployer" {
  name = "Compute config deployer"
}

data "anyscale_iam_role" "base_image_deployer" {
  name = "Base image deployer"
}

# ADDITIVE: this grants one role on one project and never removes other
# grants. Changing any argument replaces the grant, so create the
# replacement first to avoid a gap in access.
# Project scope: Project writer includes workspaces, jobs and services.
resource "anyscale_iam_role_grant" "team_writes_project" {
  user_group_id = data.anyscale_iam_user_group.team.id
  role_id       = data.anyscale_iam_role.project_writer.id
  project_id    = data.anyscale_project.this.id

  lifecycle {
    create_before_destroy = true
  }
}

# Cloud scope: a project grant gives nothing on its cloud. Viewer lets the
# group see the cloud; Compute config deployer lets it deploy compute
# configs there.
resource "anyscale_iam_role_grant" "team_views_cloud" {
  user_group_id = data.anyscale_iam_user_group.team.id
  role_id       = data.anyscale_iam_role.viewer.id
  cloud_id      = data.anyscale_cloud.this.id
}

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

- **What this grants.** The group can edit the project and launch jobs, services and workspaces
  in it. It gets nothing on other projects, other clouds, or the organization beyond using images.
- **What destroy removes.** `anyscale_iam_role_grant` never removes a grant made elsewhere. Deleting
  the group or the project does: every grant the group holds and every direct grant on the project
  goes too, including grants made outside this configuration, and members lose everything they had
  through a deleted group. That happens on `terraform destroy`, and also on an ordinary apply that
  removes either resource from the configuration or replaces the project - changing the project's
  `name` or `cloud_id` replaces it. Look for "must be replaced" or "will be destroyed" in the plan.
  Access people hold in other ways is not touched.
- **If the team is not a group yet,** create it and list its members with
  [`anyscale_iam_user_group`](../resources/iam_user_group.md) and
  [`anyscale_iam_user_group_members`](../resources/iam_user_group_members.md), or copy
  [`team-project-access`](https://github.com/anyscale/terraform-provider-anyscale/tree/main/examples/guides/rbac-access-patterns/team-project-access).
- **If the group only edits and does not launch workloads,** grant `Project writer` and `Viewer`;
  the cloud deployer and image roles are for running workloads. See [Choose a role](#choose-a-role).
- **Role names are exact and case-sensitive.** Check the name against the
  [roles reference](https://docs.anyscale.com/iam/access-control/roles); [Choose a role](#choose-a-role)
  explains which roles fit.
- **Adding a person later:** add them to the group's `members`; no grant changes.

The full configuration is also at
[`first-grant`](https://github.com/anyscale/terraform-provider-anyscale/tree/main/examples/guides/rbac-access-patterns/first-grant).

## Baseline access for everyone (optional)

**Optional.** This gives every current and future member read access to every cloud and project,
production included. Skip it unless you want that.

In a converted organization, joining grants a new member only what the All Users group holds. The
group holds every member automatically (people, not service accounts). `Reader` on the
organization shows everything in it, read-only; `Reader` on one cloud shows that cloud and
everything in it; `Viewer` on a cloud only shows that the cloud exists.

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
takes write access away, from every member on the cloud, and only a member of Super Admins could
revoke it.

## Common access patterns

Each pattern below is a runnable configuration under
[`examples/guides/rbac-access-patterns`](https://github.com/anyscale/terraform-provider-anyscale/tree/main/examples/guides/rbac-access-patterns).
They are separate configurations: copy the one that matches your need. Read
[Before you start](#before-you-start) first: role grants need a converted organization and the
role bindings feature flag.

| Need | Roles and scopes | Example |
|---|---|---|
| A team works in its own project | `Project writer` on the project; `Viewer` and `Compute config deployer` on the cloud; `Base image deployer` on the organization | [`team-project-access`](https://github.com/anyscale/terraform-provider-anyscale/tree/main/examples/guides/rbac-access-patterns/team-project-access) |
| Analysts read production | `Project reader` on the production project; `Viewer` on the cloud. This grants read access; it does not remove write access someone already holds (see below) | [`read-only-production`](https://github.com/anyscale/terraform-provider-anyscale/tree/main/examples/guides/rbac-access-patterns/read-only-production) |
| One person reads one project | `Project reader` on the project; `Viewer` on its cloud. See [One person](#one-person-grant-a-user-not-a-group) | [`one-person`](https://github.com/anyscale/terraform-provider-anyscale/tree/main/examples/guides/rbac-access-patterns/one-person) |
| Two teams share one cloud | `Cloud collaborator` on the cloud for the platform group; for the application group, `Project writer` on its project, `Viewer` and `Compute config deployer` on the cloud, and `Base image deployer` on the organization | [`shared-cloud`](https://github.com/anyscale/terraform-provider-anyscale/tree/main/examples/guides/rbac-access-patterns/shared-cloud) |
| Automation runs jobs and deploys compute | `Job operator` on the project, `Compute config deployer` on the cloud, `Custom image deployer` on the organization | [`service-account-automation`](https://github.com/anyscale/terraform-provider-anyscale/tree/main/examples/guides/rbac-access-patterns/service-account-automation) |
| One group holds the same role on several projects | `Project writer` on each project; `Viewer` and `Compute config deployer` on the cloud; `Base image deployer` on the organization | [`group-based-grants`](https://github.com/anyscale/terraform-provider-anyscale/tree/main/examples/guides/rbac-access-patterns/group-based-grants) |
| Organization administrators | `Admin` on the organization, through a group you control | [`org-admin`](https://github.com/anyscale/terraform-provider-anyscale/tree/main/examples/guides/rbac-access-patterns/org-admin) |

Three rules apply to every pattern:

- **Prefer groups.** Bind a role to a group once, then add and remove people by editing the
  group's member list. No grant changes when a person joins or leaves.
- **Grant the narrowest scope.** A role on the organization reaches every cloud and project in
  it; a role on a cloud reaches its projects; a role on a project reaches only that project.
- **Bind on both sides of the project boundary.** A project role gives nothing on its cloud. Add
  `Viewer` on the cloud so the group can see it, and to run workloads add `Compute config deployer`
  on the cloud and an image deployer on the organization. See
  [Roles for running workloads](https://docs.anyscale.com/iam/access-control/access-patterns#run-workloads).

**A read-only pattern is not a restriction.** `anyscale_iam_role_grant` never removes another
grant. (Granting a deny role does reduce what the principal can do.) If someone already holds a
write role on the project, directly, through another group, or inherited from the cloud or
organization, granting `Project reader` leaves that write access in place. To see what actually
applies, look the principal up on the Users page in **Users & IAM**. The
[`anyscale_iam_role_binding`](../data-sources/iam_role_binding.md) data source shows only the
direct bindings on the one scope you name: a project lookup misses bindings on its cloud and
organization, and it does not resolve group membership. To remove other grants, use the
authoritative `anyscale_iam_role_binding` resource: an apply revokes every direct binding its
policy does not name, so read
[Managing every grant on a scope](#managing-every-grant-on-a-scope-anyscale_iam_role_binding)
before you use it.

### Choose a role

| Goal | Role | Scope |
|---|---|---|
| Read one project | `Project reader` (or `Reader`, which includes all of it) | the project |
| | `Viewer` | its cloud |
| Write one project, without launching | `Project writer` | the project |
| | `Viewer` | its cloud |
| Run jobs, services or workspaces | `Job operator`, `Service operator` or `Workspace operator`; or `Project writer`, which covers all three | the project |
| | `Compute config deployer` | its cloud |
| | `Base image deployer` (Anyscale base images) and/or `Custom image deployer` (your images) | the organization |
| Manage a cloud and everything in it, including access | `Admin` | the cloud |
| Manage only the cloud, its access and compute configs, with no access inside existing projects | `Cloud owner` | the cloud |
| Administer the organization | `Admin`, through a group | the organization |

- `Viewer` beside `Compute config deployer` is optional: the deployer role already includes
  viewing the cloud. Without a deployer role, `Viewer` is needed for the group to see the cloud.
- Defining a compute config inline in a job, service or workspace needs `Cloud collaborator` on the
  cloud. It includes deploying, creating and viewing configs, so it replaces both `Viewer` and
  `Compute config deployer` on the cloud. It also allows creating projects, and archiving and
  deleting compute configs.
- Registering a new custom image needs `Custom image operator` on the organization; `Custom image
  deployer` only uses existing images.
- `Project *` and `Cloud *` roles may not be listed in the console of an organization created on
  role bindings, but they work by exact name in Terraform. The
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
  name       = "my-project"
  cloud_name = "my-cloud"
}

data "anyscale_iam_organization_user" "person" {
  email = "alice@example.com"
}

data "anyscale_iam_role" "project_reader" {
  name = "Project reader"
}

data "anyscale_iam_role" "viewer" {
  name = "Viewer"
}

resource "anyscale_iam_role_grant" "person_reads_project" {
  user_id    = data.anyscale_iam_organization_user.person.user_id
  role_id    = data.anyscale_iam_role.project_reader.id
  project_id = data.anyscale_project.this.id
}

# A project grant gives nothing on its cloud; Viewer lets the person see it.
resource "anyscale_iam_role_grant" "person_views_cloud" {
  user_id  = data.anyscale_iam_organization_user.person.user_id
  role_id  = data.anyscale_iam_role.viewer.id
  cloud_id = data.anyscale_cloud.this.id
}
```

- `user_id` can be null for a user who has no user ID yet; apply the binding once it is set.
- The email lookup matches the whole address, ignoring case, and covers service accounts too. A
  wrong email fails the plan.
- **When production is a whole cloud,** grant `Reader` on that cloud instead of `Project reader` on
  each project in it. `Reader` on the cloud shows the cloud and everything in it, read-only.
- Resources that take an email (`anyscale_iam_user_group_members`) and grants that take an ID
  cannot share a variable; keep emails and IDs in separate places.
- Prefer a group for a team: a direct user grant is for one person, and a read-only grant does not
  remove write access they already hold elsewhere (see
  [Common access patterns](#common-access-patterns)).

### Service accounts

A service account is a principal like a user: a grant takes its `user_id`. It starts with no roles,
so grant exactly what its automation does. Look it up by exact email with the same
`anyscale_iam_organization_user` data source as above. If you know only its name, use the
`anyscale_iam_organization_users` data source with `is_service_account = true` and keep only the
exact name, because its `name` filter is a partial match:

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

data "anyscale_iam_organization_users" "ci" {
  name               = "ci"
  is_service_account = true
}

# No exact match gives null, and reading user_id from it fails the plan.
locals {
  ci = one([
    for u in data.anyscale_iam_organization_users.ci.users : u if u.name == "ci"
  ])
}

data "anyscale_cloud" "this" {
  name = "my-cloud"
}

data "anyscale_project" "this" {
  name       = "my-project"
  cloud_name = "my-cloud"
}

data "anyscale_iam_role" "job_operator" {
  name = "Job operator"
}

resource "anyscale_iam_role_grant" "automation_runs_jobs" {
  user_id    = local.ci.user_id
  role_id    = data.anyscale_iam_role.job_operator.id
  project_id = data.anyscale_project.this.id
}
```

The
[`service-account-automation`](https://github.com/anyscale/terraform-provider-anyscale/tree/main/examples/guides/rbac-access-patterns/service-account-automation)
example is a complete configuration that grants a service account a project role and the cloud
and image roles its jobs need.

## Adding and removing people

**Add a person** (a converted organization):

1. Invite them with [`anyscale_iam_organization_invitation`](../resources/iam_organization_invitation.md)
   - one resource per person; see
   [Inviting people](#inviting-people-limits-single-sign-on-directory-sync) for rate limits,
   single sign-on, and directory sync, which decide whether Terraform can invite at all.
2. Wait for the emailed invitation to be accepted. The invitation's `status` attribute (`pending`,
   `accepted`, `expired`) shows where the person is; a plan while it is pending shows no diff.
3. Add their email to the team group's `members`. The plan shows one in-place update; after the
   apply the person holds every role the group holds, plus any
   [baseline](#baseline-access-for-everyone-optional) granted to All Users. Nothing else in the
   configuration changes.

**Remove a person** from a team: delete their email from `members`. They leave the group on the
next apply and lose every role that group held. They may still have access through another group
or a direct grant. Removing a person from the **organization** is not possible with this
provider: destroying any membership resource never evicts anyone - see
[Inviting people](#inviting-people-limits-single-sign-on-directory-sync).

**Change what someone may do:** edit the grants, not the people. A new role for the group is a new
`anyscale_iam_role_grant` (or a second role ID in an `anyscale_iam_role_binding` policy);
a narrower one replaces the old grant with `create_before_destroy`, as in the example above.
An individual's organization-level base role is the one role you can give a person directly in
an unconverted organization - see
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

Do not create a duplicate of a grant that already exists - the API refuses with "Role Grant
Already Exists", and the message names the import ID to adopt it instead:

```text
<scope_type>/<scope_id>/<principal_type>/<principal_id>/<role_id>
```

where `scope_type` is `organization`, `cloud` or `project` and `principal_type` is `user` or
`user_group`. The binding's own ID (`rb_...`) works too, and an `import` block with `for_each`
adopts many at once (Terraform 1.7 or later).

To adopt a grant that already exists, write the grant with name lookups and build the import ID
from the same lookups. This complete configuration adopts the `Project writer` grant for the
group on the project:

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
  name       = "my-project"
  cloud_name = "my-cloud"
}

data "anyscale_iam_user_group" "team" {
  name = "my-team"
}

data "anyscale_iam_role" "project_writer" {
  name = "Project writer"
}

resource "anyscale_iam_role_grant" "team_writes_project" {
  user_group_id = data.anyscale_iam_user_group.team.id
  role_id       = data.anyscale_iam_role.project_writer.id
  project_id    = data.anyscale_project.this.id
}

import {
  to = anyscale_iam_role_grant.team_writes_project
  id = "project/${data.anyscale_project.this.id}/user_group/${data.anyscale_iam_user_group.team.id}/${data.anyscale_iam_role.project_writer.id}"
}
```

Every part of the ID must already exist and be readable at plan time. If the group or project is
created in the same configuration, its ID is only known after apply and Terraform rejects the
import ID argument; create it first, then add the `import` block. The "Role Grant Already Exists"
error prints the existing grant's import ID, which you can paste into the block unchanged.

The common case is an organization just converted to role bindings: conversion creates bindings
for the access people already had, so import those rather than re-creating them. The full
conversion sequence, and which bindings conversion creates, is in
[Organization access mode](#organization-access-mode).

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
| "Not Allowed to Manage Access" | This identity does not manage IAM on the scope the write targeted. | Apply with an identity that does - for example an organization owner or one holding the `Admin` role there - or ask an admin. |
| "Role Grant Already Exists" | The principal already holds that role on that scope; the message names the existing grant's import ID. | Import it instead of creating it, or remove the duplicate declaration. See [Adopting access that already exists](#adopting-access-that-already-exists). |
| "Organization Uses Role Bindings" | The organization is converted; this collaborator-model resource cannot write there. | Stop managing that access with this resource and use `anyscale_iam_role_grant` on a user group or user. Destroying `anyscale_organization_user_role` only warns. |
| "RBAC Is Managed in Azure" | An Anyscale control plane in Azure manages access with Azure RBAC. | Manage access in the Azure portal. Creating, changing or importing the access resources fails at plan; destroying one or a no-change plan still works. |
| "Organization Is Converting to Role Bindings" | The conversion is still running, so writes through the deprecated resources are refused. | Retry after the conversion finishes. |
| "Role Grant Revoked Outside Terraform" (warning) | A grant you declare was revoked elsewhere; the plan shows it as a create. | Review and apply to recreate it, or remove the grant from configuration. |
| "Role Not Found" | The role name is not an exact, case-sensitive match, or the role is archived. | Use the exact name from the [roles reference](https://docs.anyscale.com/iam/access-control/roles). Archived roles cannot be looked up or granted. |
| "Role Is Archived" | The role cannot be newly assigned. | Pick another role. |
| "User Group Name Already Exists" | Group names match ignoring letter case and spacing, so the message may quote your spelling while the existing group is spelled differently. | Find its exact name or ID with the `anyscale_iam_user_groups` data source. To grant a role to the existing group, read it with the `anyscale_iam_user_group` data source; you do not need to import it. To manage its members too (not possible for directory-synced groups), copy the data source's `members` emails into your configuration first, then import both resources by group ID. |
| "Role or User Group Not Found" | An `anyscale_iam_role_binding` policy or grant names a role or group that does not exist (a deleted group is reported this way). A group that exists but that this identity cannot see is reported as "Not Allowed to Manage Access", not as missing. | Check the role and group names; recreate a deleted group. |
| "Organization Admin Group Is Managed by Anyscale" | A role grant named the organization admin group, tried to remove one of its bindings, or a policy tried to add a role to it. | The platform owns its bindings; the error says which change to make. Use a group you control, as in [`org-admin`](https://github.com/anyscale/terraform-provider-anyscale/tree/main/examples/guides/rbac-access-patterns/org-admin). |
| "Policy Would Revoke a Frozen Role Binding" | An `anyscale_iam_role_binding` policy would remove a binding Anyscale froze, including the Super Admins group's. | The error names the binding; add it to `roles` to keep it. |
| "Policy Would Revoke Your Own Role Binding" | The policy omits a direct binding this identity holds; the API never lets an identity revoke its own. | Name it in `roles` to keep it, or apply with a different identity. |
| "Cannot Manage User Group" | The group exists but this identity cannot change it: it does not manage IAM on at least one scope the group's grants reach. Nothing was changed. | Use an organization admin token, or manage the group outside Terraform. |
| "Cannot Grant a Role to the Provider's Own Identity" | The API refuses to let an identity grant itself a role. | Bind a user group the identity belongs to, or apply with a different identity. |
| "Cannot Revoke the Provider's Own Role Grant" | The API never lets an identity revoke its own grant. | Revoke it in the console or with a different identity, or run `terraform state rm`. |
| "Role Grant Not Readable", "Role Binding Not Readable" | This identity does not manage IAM on the cloud or project, which still exists (HTTP 403). A missing or deleted scope ID returns HTTP 404 "not found" instead. State is kept. | Restore that access, or run the destroy as an identity that has it, or run `terraform state rm` for the grant. The `anyscale_iam_role_binding` data source fails on a deleted scope as well. |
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
| Joining the organization grants the collaborator level | Joining grants nothing; the All Users group replaces auto-add |
| A read-only owner could still write on that cloud | A deny always wins, so the deny role `Deny workload operation` (formerly `Cloud read-only`) takes write away there, from admins too |
| Organization owners administer access | A Super Admins group holds the organization's frozen Admin bindings |

### How to think about it in the new world

- **You grant roles at scopes, not levels.** Decide which role a principal needs and on which
  organization, cloud or project. Most migration work is mapping an old level to the narrowest
  role that matches it.
- **`anyscale_iam_role_grant` is additive; `anyscale_iam_role_binding` is authoritative.** A
  grant adds one binding and leaves others alone. A binding owns every direct binding on its
  scope, so an apply revokes what its policy does not name. Do not manage one scope with both.
- **Groups carry access; membership stays separate.** Move people between teams by editing
  `anyscale_iam_user_group_members`, and change what a team may do by editing grants.
- **A service account starts with no roles.** After conversion, grant it exactly what its
  automation needs.

### What to do before and after converting

1. **Inventory what writes access today.** Find scripts, CI jobs and service accounts that call
   the collaborator or policy endpoints. The migration page lists the calls that stop working.
2. **Write the replacement configuration.** Declare `anyscale_iam_role_grant` resources for the
   access Terraform should keep, and import bindings the conversion creates instead of creating
   duplicates. Role-binding writes are accepted only after conversion, so have the configuration
   ready to apply immediately afterward.
3. **If your groups come from an identity provider (SCIM), talk to your Anyscale team before
   scheduling.** Directory groups keep their names and membership, the wizard offers different
   options for them, and the cutover runs in a quiet window.
4. **Convert in Users & IAM.** The wizard previews each option: Keep current structure,
   Auto-convert to new groups, or Build from scratch. Conversion writes bindings for the access
   it carries over. A grant that already exists fails with "Role Grant Already Exists", so import
   it.
5. **Expect the deny role `Deny workload operation` (formerly `Cloud read-only`) to take write
   away.** In the collaborator model, an organization owner could write on a cloud they were
   read-only on. In role bindings a deny wins, so even an `Admin` loses write access on the
   cloud. The wizard asks you to acknowledge it.
6. **Grant roles to new service accounts.** A service account created after conversion starts
   with no roles: it belongs to the All Service Accounts group, and joining grants it nothing.
7. **Verify on the Users page in Users & IAM.** Check each person's and service account's access, then run a job
   or workspace as a sample member. See [Choose a role](#choose-a-role) for the roles a workload
   needs: an operator role or `Project writer` on the project, `Compute config deployer` on the
   cloud, and an image deployer on the organization. People who only read or browse a project
   still need `Viewer` on its cloud.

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

In a converted organization, destroying `anyscale_organization_user_role` changes nothing: the existing
role is left in place, a declared `deny_roles` cannot be cleared because the API refuses, and the
resource leaves state with a warning.

Terraform **cannot detect** a conversion in advance, and does not have to. Once it has happened every
member reads with no base role, so a read of `anyscale_organization_user_role` keeps the `base_role`
and `deny_roles` it last recorded and warns: `plan` shows no changes, while the access that matters now
lives in role bindings. The next write is what fails.

Role-binding writes are refused until the organization converts, so the move happens in this order:

1. Convert in Users & IAM. Conversion writes role bindings for your existing access, so most grants you
   would declare already exist.
2. Run `terraform state rm` for `anyscale_organization_user_role` (or destroy it, which only warns), and remove it
   from your configuration.
3. Declare an `anyscale_iam_role_grant` for each grant you want Terraform to manage, and **import** the
   existing binding instead of creating one. Creating a grant that already exists fails with "Role Grant
   Already Exists". You do not need to look up the binding ID: import by what the binding grants,
   `<scope_type>/<scope_id>/<principal_type>/<principal_id>/<role_id>`, where `scope_type` is `organization`,
   `cloud` or `project`, and `principal_type` is `user` or `user_group`. Import fails, and creates nothing,
   if no such binding exists. An `import` block with `for_each` imports many at once and needs Terraform 1.7
   or later.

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
  name       = "my-project"
  cloud_name = "my-cloud"
}

data "anyscale_iam_user_group" "analysts" {
  name = "analysts"
}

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
configuration, its ID is not known until apply and Terraform rejects the import ID argument;
create it first, then import.

The binding ID (`rb_...`) also works as the import ID.

Which bindings conversion creates depends on the option chosen in the migration wizard, so expect to
find some grants missing and create those normally.

## Inviting people: limits, single sign-on, directory sync

`anyscale_iam_organization_user` and `anyscale_iam_organization_invitation` both send invitations, and both
are subject to the same constraints.

- **Apply success is not access.** A person who is not yet a member has only been *invited*; they
  have access once they accept the emailed link. Read the `anyscale_iam_organization_user` data source
  to see where they are.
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
change is listed in the changelog. Pin the provider version if you depend on these resources, for
example `version = "~> 0.49"` in the provider's `required_providers` block, and read the changelog
before upgrading.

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
other configuration. A group holding either identity-provider ID reports `scim`, and
Anyscale refuses to edit it. All Users reports `source` `user` even though Anyscale manages it, so
read it with the data source rather than importing it. All Service Accounts reports null; an
ordinary group with no recorded creator (from an older Anyscale release) also reports null and is
fully manageable.

### Destroying

Destroying `anyscale_iam_user_group_members` removes every member and leaves the group, so its
members lose every role they held through it. Destroying `anyscale_iam_user_group` removes the
members first, then deletes the group. Deleting the group also deletes every role grant it holds,
including grants made outside Terraform.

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
it in a second run once invitations are accepted. See the full staged workflow in
[`examples/resources/organization_user_workflow`](https://github.com/anyscale/terraform-provider-anyscale/tree/main/examples/resources/organization_user_workflow).

## Deprecated access resources and attributes

The resources and attributes that manage or report access through collaborator and policy records
are deprecated. They keep working in an unconverted organization, a converted organization refuses
or ignores them, and they will be removed in a future release once every organization can convert.
None is available on an Azure control plane (see [Organization access mode](#organization-access-mode)).

| Deprecated | In a converted organization | Use instead |
|---|---|---|
| `anyscale_organization_user_role` | Writes fail with "Organization Uses Role Bindings" | `anyscale_iam_role_grant` |
| `anyscale_cloud.auto_add_user` | Setting it fails | An `anyscale_iam_role_grant` of the `Cloud collaborator` role on the cloud for the All Users group - in a converted organization a joining member no longer gets this automatically |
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
incompatibly between provider versions, so pin the provider version, for example
`version = "~> 0.49"` in the provider's `required_providers` block, and read the changelog before
upgrading; every breaking change is listed there. Anyscale enables them per organization while
customers migrate: contact support@anyscale.com for access. Without the flag, every call fails with
"Role bindings are not enabled". The organization must also be [converted](#organization-access-mode).

`anyscale_iam_role_grant` is additive: it grants only what you declare and never removes other
grants. `anyscale_iam_role_binding` is authoritative over every direct grant on one scope. Each API
object is a role binding with an `rb_` ID, and one `anyscale_iam_role_grant` creates exactly one, so
an `rb_` ID traced from the console or API corresponds to one grant resource.

`anyscale_iam_role_grant` grants **one role to one user group or one user on one scope** - exactly one of
`user_group_id` or `user_id`, and exactly one of `cloud_id`,
`project_id`, or `organization_id`. Look up the role with the [`anyscale_iam_role`](../data-sources/iam_role.md)
data source, which resolves a role by its exact, case-sensitive `name`. For the roles to give a
common need, see [Choose a role](#choose-a-role); the
[roles reference](https://docs.anyscale.com/iam/access-control/roles) lists every built-in role.
Some organizations still list `Admin` under its former name, `Organization owner`; the data source
resolves either name to the same role. For a complete configuration, see
[First grant](#first-grant-an-existing-group-on-an-existing-project).

Prefer groups: bind the role to the group once, then add or remove people by editing `members`; every
member gets the role.

New to role bindings? [`examples/resources/role_binding_workflow`](https://github.com/anyscale/terraform-provider-anyscale/tree/main/examples/resources/role_binding_workflow) is a runnable, step-by-step
walkthrough of every role-binding resource and data source, with the expected output.

### Each grant cannot be edited, only replaced

The API has no update, so changing any argument replaces the grant. Set `lifecycle { create_before_destroy = true }` when changing `role_id` so the
group is never briefly without access.

`anyscale_iam_role_grant` is **not authoritative**: Terraform manages only the grants you declare, never every grant
on a cloud, project, or organization. Declaring a grant that already exists fails with a conflict;
`terraform import anyscale_iam_role_grant.<name> <binding id>` to adopt it.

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
  `Project owner` or `Cloud owner` instead. Check with `anyscale role-binding policy generate` when unsure. An identity cannot grant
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

### Directory-synced groups

Directory-synced (SCIM) groups can be named in grants and `anyscale_iam_role_binding` policies. The
identity provider keeps owning the group's membership.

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
