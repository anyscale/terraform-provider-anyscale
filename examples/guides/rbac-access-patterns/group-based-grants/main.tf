# Group-based grants: bind roles to one group, then manage the team by
# editing its member list.
#
# The same group holds different roles on different scopes. Adding or
# removing a person changes their access everywhere the group holds a
# role, with no grant to edit.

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

  # One grant per project and operator.
  grants = {
    for pair in setproduct(toset(var.project_names), local.project_roles) :
    "${pair[0]}-${pair[1]}" => {
      project = pair[0]
      role    = pair[1]
    }
  }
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

# Project scope: the same operators on each project.
resource "anyscale_iam_role_grant" "team_runs_workloads" {
  for_each = local.grants

  user_group_id = anyscale_iam_user_group.team.id
  role_id       = data.anyscale_iam_role.project_operator[each.value.role].id
  project_id    = data.anyscale_project.team[each.value.project].id

  lifecycle {
    create_before_destroy = true
  }
}

# Cloud scope: a project grant does not reach the cloud. Compute config
# deployer lets the group run workloads there and includes viewing the
# cloud.
data "anyscale_cloud" "this" {
  name = var.cloud_name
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
