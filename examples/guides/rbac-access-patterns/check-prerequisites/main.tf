# Read-only checks for the role-grant prerequisites. terraform plan makes
# no changes. Change the names and email below.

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
