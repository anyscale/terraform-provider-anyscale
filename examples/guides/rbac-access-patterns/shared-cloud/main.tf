# Shared cloud: a platform group manages the cloud, application groups
# work inside their own projects.
#
# A cloud-scope grant reaches every project on the cloud. A project-scope
# grant reaches only that project, and gives nothing on the cloud. Give
# each team the narrowest scope its work needs, in both places.

data "anyscale_organization" "current" {}

data "anyscale_cloud" "shared" {
  name = var.cloud_name
}

data "anyscale_iam_role" "cloud_collaborator" {
  name = "Cloud collaborator"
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

# Platform: manages compute configs and creates projects on the cloud.
# Cloud collaborator includes viewing the cloud.
resource "anyscale_iam_user_group" "platform" {
  name = "platform"
}

resource "anyscale_iam_user_group_members" "platform" {
  user_group_id = anyscale_iam_user_group.platform.id
  members       = var.platform_emails
}

resource "anyscale_iam_role_grant" "platform_manages_cloud" {
  user_group_id = anyscale_iam_user_group.platform.id
  role_id       = data.anyscale_iam_role.cloud_collaborator.id
  cloud_id      = data.anyscale_cloud.shared.id
}

# Application team: writes in its own project, and gets the cloud roles a
# project grant cannot supply.
resource "anyscale_project" "app" {
  name     = var.app_project_name
  cloud_id = data.anyscale_cloud.shared.id
}

resource "anyscale_iam_user_group" "app" {
  name = "application"
}

resource "anyscale_iam_user_group_members" "app" {
  user_group_id = anyscale_iam_user_group.app.id
  members       = var.app_emails
}

resource "anyscale_iam_role_grant" "app_writes_project" {
  user_group_id = anyscale_iam_user_group.app.id
  role_id       = data.anyscale_iam_role.project_writer.id
  project_id    = anyscale_project.app.id

  lifecycle {
    create_before_destroy = true
  }
}

# Cloud scope: see the cloud the project sits in.
resource "anyscale_iam_role_grant" "app_views_cloud" {
  user_group_id = anyscale_iam_user_group.app.id
  role_id       = data.anyscale_iam_role.viewer.id
  cloud_id      = data.anyscale_cloud.shared.id
}

# Cloud scope: deploy the cloud's compute configs when running workloads.
resource "anyscale_iam_role_grant" "app_deploys_compute" {
  user_group_id = anyscale_iam_user_group.app.id
  role_id       = data.anyscale_iam_role.compute_config_deployer.id
  cloud_id      = data.anyscale_cloud.shared.id
}

# Organization scope: permission to use base images. Add or swap in
# Custom image deployer to use custom images. See
# https://docs.anyscale.com/iam/access-control/access-patterns#run-workloads
resource "anyscale_iam_role_grant" "app_uses_images" {
  user_group_id   = anyscale_iam_user_group.app.id
  role_id         = data.anyscale_iam_role.base_image_deployer.id
  organization_id = data.anyscale_organization.current.id
}
