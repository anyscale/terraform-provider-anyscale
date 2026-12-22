# anyscale_iam_organization_user manages MEMBERSHIP only - whether
# someone is in the organization. Its only writable attributes are
# email and reinvite_if_expired.
# In an unconverted organization, to manage what a member can DO, use
# anyscale_organization_user_role, which owns base_role and deny_roles.
# In a converted organization, a new member gets only what the All
# Users group holds, plus any roles and groups chosen for them in the
# console when they were invited; grant more with
# anyscale_iam_role_grant.
#
# The split is deliberate: only one resource ever writes a member's
# role.

# Keyed by email, which names the same person before and after they
# accept an invitation (identity_id and user_id exist only afterward).
# An existing member is adopted with no API write or email; you can
# import them instead:
#   terraform import \
#     anyscale_iam_organization_user.existing_user user@example.com
#
# Someone who is not yet a member is sent an invitation, and must accept
# it before they have access. Destroying this resource never removes a
# member: an adopted member keeps full access and a warning says so.
# Remove members from the Anyscale console, or through your identity
# provider if the organization uses directory sync.
resource "anyscale_iam_organization_user" "existing_user" {
  email = "user@example.com"
}

# prevent_destroy protects the state entry, not the person: destroying
# is harmless to their access but stops Terraform tracking them.
resource "anyscale_iam_organization_user" "admin" {
  email = "admin@example.com"

  lifecycle {
    prevent_destroy = true
  }
}

# In an unconverted organization, set the member's role with the
# companion resource:
resource "anyscale_organization_user_role" "existing_user" {
  email     = anyscale_iam_organization_user.existing_user.email
  base_role = "collaborator"

  # deny_roles is omitted here, which leaves any existing
  # container-image restrictions untouched and keeps this resource on
  # the ungated endpoint that works in every organization. Set it -
  # including to [] - only when you want Terraform to own that set.
}

# Read a member's current role without managing it:
data "anyscale_iam_organization_user" "existing_user" {
  email = anyscale_iam_organization_user.existing_user.email
}

output "user_email" {
  value       = anyscale_iam_organization_user.existing_user.email
  description = "Email address of the member"
}

output "user_base_role" {
  value = (
    data.anyscale_iam_organization_user.existing_user.base_role
  )
  description = "The member's base role, read from the data source"
}

output "user_additional_roles" {
  value = (
    data.anyscale_iam_organization_user.existing_user.additional_roles
  )
  description = "Image deny roles (the API's additional_roles field)"
}
