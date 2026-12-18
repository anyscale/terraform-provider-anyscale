# Team project access: one group, one project role.
#
# Every member of the group can write in this project, and nothing wider.
# Change who has access by editing team_emails, not the grant.

data "anyscale_cloud" "this" {
  name = var.cloud_name
}

data "anyscale_iam_role" "project_writer" {
  name = "Project writer"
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
