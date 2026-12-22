# Service account for automation: grant it the roles its jobs need.
#
# A service account is a principal like a user, so grants take its
# user_id, not its email. It starts with only what the All Service
# Accounts group holds. Grant exactly what the automation does. The roles
# below let it run jobs, deploy compute configs on the cloud, and deploy
# custom images.

data "anyscale_iam_organization_users" "automation" {
  email              = var.service_account_email
  is_service_account = true
}

# The email filter is a partial match, so keep only the exact address
# (ignoring case). No exact match gives null, and reading user_id from it
# fails the plan instead of granting another account.
locals {
  service_account = one([
    for u in data.anyscale_iam_organization_users.automation.users :
    u if lower(u.email) == lower(var.service_account_email)
  ])
}

data "anyscale_organization" "current" {}

data "anyscale_cloud" "this" {
  name = var.cloud_name
}

data "anyscale_project" "automation" {
  name       = var.project_name
  cloud_name = var.cloud_name
}

data "anyscale_iam_role" "job_operator" {
  name = "Job operator"
}

data "anyscale_iam_role" "compute_config_deployer" {
  name = "Compute config deployer"
}

data "anyscale_iam_role" "custom_image_deployer" {
  name = "Custom image deployer"
}

# Project scope: create and run jobs in this project.
# Use Workspace operator or Service operator instead when the automation
# runs workspaces or services.
resource "anyscale_iam_role_grant" "automation_runs_jobs" {
  user_id    = local.service_account.user_id
  role_id    = data.anyscale_iam_role.job_operator.id
  project_id = data.anyscale_project.automation.id
}

# Cloud scope: deploy compute configs on the cloud.
resource "anyscale_iam_role_grant" "automation_deploys_compute" {
  user_id  = local.service_account.user_id
  role_id  = data.anyscale_iam_role.compute_config_deployer.id
  cloud_id = data.anyscale_cloud.this.id
}

# Organization scope: deploy custom images.
resource "anyscale_iam_role_grant" "automation_deploys_images" {
  user_id         = local.service_account.user_id
  role_id         = data.anyscale_iam_role.custom_image_deployer.id
  organization_id = data.anyscale_organization.current.id
}
