# Read-only production access: the Project reader role on one project,
# plus Viewer on its cloud.
#
# Project reader can read the project and its workspaces, jobs and
# services, and cannot change them. It grants nothing on the cloud, so the
# group also needs Viewer there to see the cloud the project sits in.
# Grant read access on the production project only, never on the
# organization.

data "anyscale_cloud" "this" {
  name = var.cloud_name
}

data "anyscale_project" "production" {
  name       = var.production_project_name
  cloud_name = var.cloud_name
}

data "anyscale_iam_role" "project_reader" {
  name = "Project reader"
}

data "anyscale_iam_role" "viewer" {
  name = "Viewer"
}

resource "anyscale_iam_user_group" "analysts" {
  name = "analysts"
}

resource "anyscale_iam_user_group_members" "analysts" {
  user_group_id = anyscale_iam_user_group.analysts.id
  members       = var.analyst_emails
}

resource "anyscale_iam_role_grant" "analysts_read_production" {
  user_group_id = anyscale_iam_user_group.analysts.id
  role_id       = data.anyscale_iam_role.project_reader.id
  project_id    = data.anyscale_project.production.id
}

resource "anyscale_iam_role_grant" "analysts_view_cloud" {
  user_group_id = anyscale_iam_user_group.analysts.id
  role_id       = data.anyscale_iam_role.viewer.id
  cloud_id      = data.anyscale_cloud.this.id
}
