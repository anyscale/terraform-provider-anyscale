# Group-based grants: bind roles to one group, then manage the team by
# editing its member list.
#
# The same group holds different roles on different scopes. Adding or
# removing a person changes their access everywhere the group holds a
# role, with no grant to edit.

data "anyscale_organization" "current" {}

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

data "anyscale_project" "team" {
  for_each = toset(var.project_names)

  name       = each.value
  cloud_name = var.cloud_name
}

resource "anyscale_iam_user_group" "team" {
  name = var.group_name
}

# AUTHORITATIVE: this list is the group's whole membership.
resource "anyscale_iam_user_group_members" "team" {
  user_group_id = anyscale_iam_user_group.team.id
  members       = var.team_emails
}

# Project scope: one grant per project, all through the same group.
resource "anyscale_iam_role_grant" "team_writes_project" {
  for_each = data.anyscale_project.team

  user_group_id = anyscale_iam_user_group.team.id
  role_id       = data.anyscale_iam_role.project_writer.id
  project_id    = each.value.id

  lifecycle {
    create_before_destroy = true
  }
}

# Cloud scope: a project grant does not reach the cloud. Viewer lets the
# group see it, and Compute config deployer lets it run workloads there.
data "anyscale_cloud" "this" {
  name = var.cloud_name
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

# Organization scope: permission to use base images. Add or swap in
# Custom image deployer to use custom images. See
# https://docs.anyscale.com/iam/access-control/access-patterns#run-workloads
resource "anyscale_iam_role_grant" "team_uses_images" {
  user_group_id   = anyscale_iam_user_group.team.id
  role_id         = data.anyscale_iam_role.base_image_deployer.id
  organization_id = data.anyscale_organization.current.id
}
