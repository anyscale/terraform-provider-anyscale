# Group-based grants: bind roles to one group, then manage the team by
# editing its member list.
#
# The same group can hold different roles on different scopes. Adding or
# removing a person changes their access everywhere the group holds a
# role, with no grant to edit.

data "anyscale_iam_role" "project_writer" {
  name = "Project writer"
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

# One grant per project, all through the same group.
resource "anyscale_iam_role_grant" "team_writes_project" {
  for_each = data.anyscale_project.team

  user_group_id = anyscale_iam_user_group.team.id
  role_id       = data.anyscale_iam_role.project_writer.id
  project_id    = each.value.id

  lifecycle {
    create_before_destroy = true
  }
}
