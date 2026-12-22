# One person reads one project, and sees its cloud.
#
# A grant to a user takes user_id, not the email. Change the two names
# and the email below.

data "anyscale_cloud" "this" {
  name = "my-cloud"
}

data "anyscale_project" "this" {
  name     = "my-project"
  cloud_id = data.anyscale_cloud.this.id
}

data "anyscale_iam_organization_user" "person" {
  email = "alice@example.com"
}

data "anyscale_iam_role" "reader" {
  name = "Reader"
}

data "anyscale_iam_role" "viewer" {
  name = "Viewer"
}

resource "anyscale_iam_role_grant" "person_reads_project" {
  user_id    = data.anyscale_iam_organization_user.person.user_id
  role_id    = data.anyscale_iam_role.reader.id
  project_id = data.anyscale_project.this.id
}

# A project grant gives nothing on its cloud; Viewer lets the person see
# it.
resource "anyscale_iam_role_grant" "person_views_cloud" {
  user_id  = data.anyscale_iam_organization_user.person.user_id
  role_id  = data.anyscale_iam_role.viewer.id
  cloud_id = data.anyscale_cloud.this.id
}

output "granted_to" {
  value       = data.anyscale_iam_organization_user.person.email
  description = "Email the grants target; check it in the plan before applying"
}
