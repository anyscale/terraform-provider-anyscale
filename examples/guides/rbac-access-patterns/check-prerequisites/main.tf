# Read-only checks for the role-grant prerequisites. terraform plan makes
# no changes. Change the names and email below. Expected: every output
# except person_user_id is set; person_user_id is null until the person is
# a member.

data "anyscale_organization" "current" {}

data "anyscale_cloud" "this" {
  name = "my-cloud"
}

data "anyscale_project" "this" {
  name     = "my-project"
  cloud_id = data.anyscale_cloud.this.id
}

data "anyscale_iam_role" "viewer" {
  name = "Viewer"
}

data "anyscale_iam_role_binding" "organization" {
  organization_id = data.anyscale_organization.current.id
}

data "anyscale_iam_role_binding" "cloud" {
  cloud_id = data.anyscale_cloud.this.id
}

data "anyscale_iam_role_binding" "project" {
  project_id = data.anyscale_project.this.id
}

data "anyscale_iam_organization_users" "person" {
  email = "person@example.com"
}

# The email filter is a partial match, so keep only the exact address.
locals {
  person = one([
    for u in data.anyscale_iam_organization_users.person.users :
    u if lower(u.email) == lower("person@example.com")
  ])
}

output "organization" {
  value       = data.anyscale_organization.current.name
  description = "Name of the organization the token points at"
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
  value       = try(local.person.user_id, null)
  description = "The user ID of the email, or null if it is not a member"
}
