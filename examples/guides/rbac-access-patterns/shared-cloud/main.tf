# Shared cloud: a platform group reads the cloud, application groups work
# inside their own projects.
#
# A cloud-scope grant reaches every project on the cloud. A project-scope
# grant reaches only that project, and gives nothing on the cloud. Give
# each team the narrowest scope its work needs, in both places.
#
# The platform group gets Reader on the cloud: it sees the cloud and
# every project on it, and changes nothing directly. Projects, compute
# configs and access change through Terraform, so whoever can run or
# approve this configuration has the access of the identity it runs as.

data "anyscale_organization" "current" {}

data "anyscale_cloud" "shared" {
  name = var.cloud_name
}

data "anyscale_iam_role" "reader" {
  name = "Reader"
}

# Delete any of the three operator roles the application team does not
# need; keep at least one. To swap one for another later, add the new
# role, apply, then remove the old one: the names are for_each keys, so
# swapping them in place destroys one grant and creates another with no
# order between them.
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

# Platform: reads the cloud and every project on it, including the
# application team's, and changes nothing directly.
resource "anyscale_iam_user_group" "platform" {
  name = "platform"
}

resource "anyscale_iam_user_group_members" "platform" {
  user_group_id = anyscale_iam_user_group.platform.id
  members       = var.platform_emails
}

resource "anyscale_iam_role_grant" "platform_reads_cloud" {
  user_group_id = anyscale_iam_user_group.platform.id
  role_id       = data.anyscale_iam_role.reader.id
  cloud_id      = data.anyscale_cloud.shared.id
}

# Application team: runs workloads in its own project, and gets the cloud
# role a project grant cannot supply.
#
# The identity running Terraform gets Admin on this project, as its
# creator. No compute config is created here: instance types depend on
# the cloud; see anyscale_compute_config.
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

resource "anyscale_iam_role_grant" "app_runs_workloads" {
  for_each      = data.anyscale_iam_role.project_operator
  user_group_id = anyscale_iam_user_group.app.id
  role_id       = each.value.id
  project_id    = anyscale_project.app.id

  lifecycle {
    create_before_destroy = true
  }
}

# Cloud scope: deploy the cloud's compute configs for its workloads;
# this includes viewing the cloud.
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
