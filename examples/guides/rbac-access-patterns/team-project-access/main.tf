# Team project access: one group, one project, and the cloud roles that
# make the project usable.
#
# The project role is scoped to the project. It grants nothing on the
# cloud, so the group also needs Viewer on the cloud to see it, and the
# roles that let it run workloads.

data "anyscale_cloud" "this" {
  name = var.cloud_name
}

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

# Project scope: Project writer includes the workspace, job and service
# families, so the group can create and run workloads in this project.
# ADDITIVE: this grants one role on one project and never removes other
# grants. Changing any argument replaces the grant, so create the
# replacement first to avoid a gap in access.
resource "anyscale_iam_role_grant" "team_writes_project" {
  user_group_id = anyscale_iam_user_group.team.id
  role_id       = data.anyscale_iam_role.project_writer.id
  project_id    = anyscale_project.team.id

  lifecycle {
    create_before_destroy = true
  }
}

# Cloud scope: a project grant does not reach the cloud. Viewer lets the
# group see the cloud its project sits in. Compute config deployer also
# includes viewing the cloud, but keep Viewer so the group can still see
# the cloud if the deployer grant is removed.
resource "anyscale_iam_role_grant" "team_views_cloud" {
  user_group_id = anyscale_iam_user_group.team.id
  role_id       = data.anyscale_iam_role.viewer.id
  cloud_id      = data.anyscale_cloud.this.id
}

# Cloud scope: deploy the cloud's compute configs when running workloads.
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
