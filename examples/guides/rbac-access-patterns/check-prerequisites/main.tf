# Read-only checks for the role-grant prerequisites. terraform plan makes
# no changes. Change the names and email below.

data "anyscale_organization" "current" {}

data "anyscale_project" "this" {
  name       = "my-project"
  cloud_name = "my-cloud"
}

# 1. Is role bindings enabled? An error here means the feature flag is
# off.
data "anyscale_iam_role" "viewer" {
  name = "Viewer"
}

# 2. Can this token manage access on the project? A 403 here means it
# cannot.
data "anyscale_iam_role_binding" "project" {
  project_id = data.anyscale_project.this.id
}

# 3. Is this email already a member? An error here means invite them
# first.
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
