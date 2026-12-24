# anyscale_iam_organization_user manages MEMBERSHIP only - whether
# someone is in the organization. Its only writable attributes are
# email and reinvite_if_expired.
#
# This resource works in every organization. To grant access, use
# anyscale_iam_role_grant where the organization is converted to role
# bindings and role bindings are enabled; a grant fails in an
# unconverted organization or when the feature is off. For example,
# grant Reader on a project plus Viewer on its cloud, as in
# examples/guides/rbac-access-patterns/one-person.

# Keyed by email, which names the same person before and after they
# accept an invitation (identity_id and user_id exist only afterward).
# An existing member is adopted with no API write or email; you can
# import them instead:
#   terraform import \
#     anyscale_iam_organization_user.existing_user user@example.com
#
# Someone who is not yet a member and has a pending invitation
# this token can find is adopted with no email, leaving the existing
# invitation and its link unchanged; otherwise an invitation is
# sent, and they must accept it before they have access. A token
# that cannot list pending invitations (HTTP 403) tries to send
# another, with a warning; a successful one cancels the earlier
# link. Destroying this resource never removes a member: an adopted
# member keeps full access and a warning says so, and an invitation
# Terraform has no record of sending or importing is left standing.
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

output "user_email" {
  value       = anyscale_iam_organization_user.existing_user.email
  description = "Email address of the member"
}

output "user_id" {
  value       = anyscale_iam_organization_user.existing_user.user_id
  description = "The member's user ID (usr_...); null until they accept an invitation; pass to anyscale_iam_role_grant.user_id"
}
