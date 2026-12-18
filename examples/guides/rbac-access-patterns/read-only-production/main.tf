# Read-only production access: the Project reader role on one project.
#
# Project reader can read the project and its workspaces, jobs and
# services, and cannot change them. Grant it on the production project
# only, never on the organization or the cloud.

data "anyscale_project" "production" {
  name       = var.production_project_name
  cloud_name = var.cloud_name
}

data "anyscale_iam_role" "project_reader" {
  name = "Project reader"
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
