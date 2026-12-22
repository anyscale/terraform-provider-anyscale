# Team project access: one group, one project, and the cloud roles that
# make the project usable.
#
# The project roles are scoped to the project. They grant nothing on the
# cloud, so the group also needs Compute config deployer on the cloud to
# run workloads there; it includes viewing the cloud.

data "anyscale_cloud" "this" {
  name = var.cloud_name
}

data "anyscale_organization" "current" {}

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

data "anyscale_iam_role" "compute_config_deployer" {
  name = "Compute config deployer"
}

data "anyscale_iam_role" "base_image_deployer" {
  name = "Base image deployer"
}

resource "anyscale_project" "team" {
  name     = var.project_name
  cloud_id = data.anyscale_cloud.this.id
}

resource "anyscale_iam_user_group" "team" {
  name = "${var.project_name}-team"
}

# AUTHORITATIVE: anyone in the group but not listed here is removed on
# every apply, including people added in the Anyscale console.
resource "anyscale_iam_user_group_members" "team" {
  user_group_id = anyscale_iam_user_group.team.id
  members       = var.team_emails
}

# Project scope: run workspaces, jobs and services in this project.
# ADDITIVE: each grant adds one role on one project and never removes other
# grants. Changing any argument replaces the grant, so create the
# replacement first to avoid a gap in access.
resource "anyscale_iam_role_grant" "team_runs_workloads" {
  for_each      = data.anyscale_iam_role.project_operator
  user_group_id = anyscale_iam_user_group.team.id
  role_id       = each.value.id
  project_id    = anyscale_project.team.id

  lifecycle {
    create_before_destroy = true
  }
}

# Cloud scope: a project grant does not reach the cloud. Compute config
# deployer lets the group deploy the cloud's compute configs for its
# workloads and includes viewing the cloud.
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
