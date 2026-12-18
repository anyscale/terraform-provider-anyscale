# Organization administrators: the Admin role on the organization,
# bound to a group you control.
#
# Admin can manage access, billing and every resource in the
# organization. Keep the group small, and do not add service accounts.
#
# Do not manage the "Super Admins" group with this configuration.
# Anyscale owns it: its bindings are frozen and it cannot be renamed,
# deleted, or emptied. Create your own group instead, as below.

data "anyscale_organization" "current" {}

data "anyscale_iam_role" "admin" {
  name = "Admin"
}

resource "anyscale_iam_user_group" "org_admins" {
  name = var.group_name
}

resource "anyscale_iam_user_group_members" "org_admins" {
  user_group_id = anyscale_iam_user_group.org_admins.id
  members       = var.admin_emails
}

resource "anyscale_iam_role_grant" "org_admins" {
  user_group_id   = anyscale_iam_user_group.org_admins.id
  role_id         = data.anyscale_iam_role.admin.id
  organization_id = data.anyscale_organization.current.id
}
