# Look up by email - the most common way to find a user before
# granting them access or importing the member resource
data "anyscale_iam_organization_user" "by_email" {
  email = "user@example.com"
}

# Look up by user_id instead
data "anyscale_iam_organization_user" "by_user_id" {
  user_id = "usr_abc123"
}

output "user_identity_id" {
  value       = data.anyscale_iam_organization_user.by_email.id
  description = "Read-only identity_id; not the import key (email is)"
}

output "user_email_by_user_id" {
  value       = data.anyscale_iam_organization_user.by_user_id.email
  description = "The user's email when looking up by user_id"
}

output "user_id" {
  value       = data.anyscale_iam_organization_user.by_email.user_id
  description = "The user ID (usr_...); pass to anyscale_iam_role_grant.user_id"
}
