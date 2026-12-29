# Send an invitation to a new user. There's no role argument here,
# because the invitations API has no way to set one at invite time.
# After they accept, add them to a group that holds the roles they need
# (the new-team pattern in the RBAC guide). In an unconverted
# organization, accepting gives default collaborator access; see the
# RBAC guide.
resource "anyscale_iam_organization_invitation" "new_user" {
  email = "newuser@example.com"
}

# Output the invitation status
output "invitation_status" {
  value       = anyscale_iam_organization_invitation.new_user.status
  description = "Invitation status (pending, accepted, or expired)"
}

# Output invitation ID for tracking
output "invitation_id" {
  value       = anyscale_iam_organization_invitation.new_user.id
  description = "The unique invitation ID"
  sensitive   = true
}

# Send a second invitation to a different address -- invitations behave
# identically regardless of who they're for, so this just demonstrates
# inviting more than one person.
resource "anyscale_iam_organization_invitation" "second_user" {
  email = "admin@example.com"
}

# Check if the second invitation was accepted
output "second_user_accepted" {
  value = (
    anyscale_iam_organization_invitation.second_user.accepted_at != null
  )
  description = "Whether the second invitation has been accepted"
}
