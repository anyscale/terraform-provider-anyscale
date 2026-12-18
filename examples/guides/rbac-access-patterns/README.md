# RBAC access patterns

Runnable configurations for common access needs. Each subdirectory is a
separate Terraform configuration; copy the one that matches your need.
The [RBAC guide](../../../docs/guides/rbac.md) explains the model and
links each pattern.

| Directory | Grants |
|---|---|
| `team-project-access` | `Project writer` on one project to a team group |
| `read-only-production` | `Project reader` on a production project to an analysts group |
| `shared-cloud` | `Cloud collaborator` on a shared cloud, plus `Project writer` on one project |
| `service-account-automation` | `Job operator` on a project, `Compute config deployer` on the cloud, `Custom image deployer` on the organization |
| `group-based-grants` | `Project writer` on several projects, all through one group |
| `org-admin` | `Admin` on the organization, through a group you control |

## Before you apply

- The organization must be converted to role bindings. Role grants and
  role bindings are a Beta feature enabled per organization.
- Every email must belong to someone who has already accepted their
  invitation. Invite people first, then add them to a group.
- Apply as an identity that can manage access at each scope you change.
  An identity cannot grant a role to itself, so grant through a group
  or apply as a different identity.
- Set the variables each configuration declares, for example
  `TF_VAR_cloud_name` and `TF_VAR_team_emails`.
