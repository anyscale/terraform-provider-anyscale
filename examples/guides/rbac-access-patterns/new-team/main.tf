# Create a new team: a user group with its full member list and the
# grants it needs on an existing project. Change the three names and the
# emails below.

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
# every apply, including people added in the console. Everyone listed
# must already have accepted an invitation; one bad email fails the apply
# and no member is added or removed.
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

resource "anyscale_iam_role_grant" "team_views_cloud" {
  user_group_id = anyscale_iam_user_group.team.id
  role_id       = data.anyscale_iam_role.viewer.id
  cloud_id      = data.anyscale_cloud.this.id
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
