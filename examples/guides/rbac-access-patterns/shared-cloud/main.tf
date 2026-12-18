# Shared cloud: a platform group manages the cloud, application groups
# work inside their own projects.
#
# A cloud-scope grant reaches every project on the cloud. A project-scope
# grant reaches only that project. Give each team the narrowest scope its
# work needs.

data "anyscale_cloud" "shared" {
  name = var.cloud_name
}

data "anyscale_iam_role" "cloud_collaborator" {
  name = "Cloud collaborator"
}

data "anyscale_iam_role" "project_writer" {
  name = "Project writer"
}

# Platform: manages compute configs and creates projects on the cloud.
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

# Application team: writes in its own project, and has no cloud-wide role.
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
