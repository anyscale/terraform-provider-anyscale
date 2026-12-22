# Send an invitation to a new user. There's no role argument here,
# because the invitations API has no way to set one at invite time.
# In a converted organization, a new member gets only what the All
# Users group holds, plus any roles and groups chosen for them in the
# console when they were invited; grant more with
# anyscale_iam_role_grant.
# In an unconverted organization, an accepted invitation grants default
# collaborator access. To grant a different role there, wait for them to
# accept, then set anyscale_organization_user_role.base_role for them
# (see its own example, or organization_user_workflow for the full
# lifecycle).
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
