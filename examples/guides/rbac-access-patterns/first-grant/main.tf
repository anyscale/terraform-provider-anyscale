# First grant: an existing group on an existing project, by name.
#
# Change the four names below and apply. Every value comes from a data
# source; no IDs are needed.

data "anyscale_organization" "current" {}

data "anyscale_cloud" "this" {
  name = "my-cloud"
}

data "anyscale_project" "this" {
  name       = "my-project"
  cloud_name = "my-cloud"
}

data "anyscale_iam_user_group" "team" {
  name = "my-team"
}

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

# ADDITIVE: this grants one role on one project and never removes other
# grants. Changing any argument replaces the grant, so create the
# replacement first to avoid a gap in access.
# Project scope: Project writer includes workspaces, jobs and services.
resource "anyscale_iam_role_grant" "team_writes_project" {
  user_group_id = data.anyscale_iam_user_group.team.id
  role_id       = data.anyscale_iam_role.project_writer.id
  project_id    = data.anyscale_project.this.id

  lifecycle {
    create_before_destroy = true
  }
}

# Cloud scope: a project grant gives nothing on its cloud. Viewer lets the
# group see the cloud; Compute config deployer lets it deploy compute
# configs there.
resource "anyscale_iam_role_grant" "team_views_cloud" {
  user_group_id = data.anyscale_iam_user_group.team.id
  role_id       = data.anyscale_iam_role.viewer.id
  cloud_id      = data.anyscale_cloud.this.id
}

resource "anyscale_iam_role_grant" "team_deploys_compute" {
  user_group_id = data.anyscale_iam_user_group.team.id
  role_id       = data.anyscale_iam_role.compute_config_deployer.id
  cloud_id      = data.anyscale_cloud.this.id
}

# Organization scope: use Anyscale base images. For your own images, use
# Custom image deployer instead.
resource "anyscale_iam_role_grant" "team_uses_images" {
  user_group_id   = data.anyscale_iam_user_group.team.id
  role_id         = data.anyscale_iam_role.base_image_deployer.id
  organization_id = data.anyscale_organization.current.id
}
