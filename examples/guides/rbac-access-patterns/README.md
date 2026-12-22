# RBAC access patterns

Runnable configurations for common access needs. Each subdirectory is a
separate Terraform configuration; copy the one that matches your need.
The [RBAC guide](../../../docs/guides/rbac.md) explains the model and
links each pattern.

| Directory | Grants |
|---|---|
| `check-prerequisites` | Read-only checks: role bindings enabled, token can manage the organization, cloud and project, email is already a member. Makes no changes |
| `first-grant` | An existing group on an existing project, looked up by name: `Workspace operator`, `Job operator` and `Service operator` (delete unused ones) on the project; `Compute config deployer` on the cloud; `Base image deployer` on the organization |
| `new-team` | Create a group with its full member list on an existing project: `Workspace operator`, `Job operator` and `Service operator` (delete unused ones) on the project; `Compute config deployer` on the cloud; `Base image deployer` on the organization |
| `team-project-access` | `Workspace operator`, `Job operator`, `Service operator` (delete unused ones) on one project; `Compute config deployer` on the cloud; `Base image deployer` on the organization |
| `read-only-production` | `Reader` on a production project; `Viewer` on the cloud. Adds read access; does not remove write access someone already holds |
| `one-person` | One person reads one project: `Reader` on the project; `Viewer` on its cloud. A user grant takes `user_id` from the email lookup |
| `shared-cloud` | `Admin` on a shared cloud for the platform group (manages access and reaches every project on the cloud, including the application team's); for the application group, `Workspace operator`, `Job operator`, `Service operator` (delete unused ones) on its project, `Compute config deployer` on the cloud, and `Base image deployer` on the organization |
| `service-account-automation` | `Job operator` on a project, `Compute config deployer` on the cloud, `Custom image deployer` on the organization |
| `group-based-grants` | `Workspace operator`, `Job operator`, `Service operator` (delete unused ones) on several projects; `Compute config deployer` on the cloud; `Base image deployer` on the organization |
| `org-admin` | `Admin` on the organization, through a group you control |

A project role grants nothing on its cloud. Every pattern that runs
workloads in a project also binds the cloud roles the work needs and an
image deployer on the organization; read-only access still needs `Viewer`
on the cloud. See
[Roles for running workloads](https://docs.anyscale.com/iam/access-control/access-patterns#run-workloads).

`read-only-production` is additive. It grants read access and leaves any
write role someone already holds in place, so check effective access on the
Users page in Users & IAM and remove other grants if you need a true
read-only guarantee. The authoritative `anyscale_iam_role_binding` revokes
every direct binding its policy does not name.

## Before you apply

Run the read-only `check-prerequisites` configuration first: it checks the
conditions below without changing anything. It does not check whether the
organization is converted; use the console menu in the RBAC guide. In an
unconverted organization it can succeed with empty grants.

- The organization must be converted to role bindings. Role grants and
  role bindings are a Beta feature enabled per organization.
- Every email must belong to someone who has already accepted their
  invitation. Invite people first, then add them to a group.
- Apply as an identity that can manage access at each scope you change.
  An identity cannot grant a role to itself, so grant through a group
  or apply as a different identity.
- Set the variables each configuration declares, for example
  `TF_VAR_cloud_name` and `TF_VAR_team_emails`.
