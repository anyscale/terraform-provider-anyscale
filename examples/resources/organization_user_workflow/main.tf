# Complete workflow: invite people, wait for acceptance, then add them
# to groups and grant the groups roles.
#
# Step 1 sends the invitations. After every invitation is accepted
# (check its status), uncomment steps 2 and 3 and apply again: step 2
# looks up the project and cloud, creates the groups and grants their
# roles from local.ml_team; step 3 brings membership under Terraform
# management.
#
# Steps 2 and 3 of this example need different organization setup:
# step 2 needs a converted organization with role bindings enabled;
# step 3 works in every organization.
#
# Compared with the old collaborator role, these grants do not give:
# managing images, machines and machine pools; creating integrations; or
# viewing organization members and settings.

terraform {
  required_providers {
    anyscale = {
      source = "anyscale/anyscale"
    }
  }
}

locals {
  # Addresses to invite. Leave an address here after it is accepted:
  # an accepted invitation is a harmless record.
  invited_emails = toset([
    "dev1@example.com",
    "dev2@example.com",
    "lead@example.com",
  ])
}

# Step 1: invite everyone. In an unconverted organization, accepting an
# invitation grants the default collaborator role; in a converted
# organization it grants only what the All Users group holds, plus any
# roles and groups chosen in the console at invite time.
resource "anyscale_iam_organization_invitation" "team_members" {
  for_each = local.invited_emails

  email = each.key
}

output "team_invitations" {
  value = {
    for email, invitation in
    anyscale_iam_organization_invitation.team_members :
    email => {
      id         = invitation.id
      status     = invitation.status
      expires_at = invitation.expires_at
    }
  }
  description = "Status of all team member invitations"
  sensitive   = true
}

# Step 2: after every invitation above is accepted, uncomment this block
# and apply again. Change my-cloud and my-project to your own names.
#
# locals {
#   # Only people whose invitation status is accepted, or who were
#   # already members. Everyone in it is in ml-team; leads are also in
#   # ml-leads.
#   ml_team = {
#     "dev1@example.com" = "member"
#     "dev2@example.com" = "member"
#     "lead@example.com" = "lead"
#   }
#   leads = [
#     for email, kind in local.ml_team : email if kind == "lead"
#   ]
# }
#
# data "anyscale_organization" "current" {}
#
# data "anyscale_cloud" "this" {
#   name = "my-cloud"
# }
#
# data "anyscale_project" "this" {
#   name     = "my-project"
#   cloud_id = data.anyscale_cloud.this.id
# }
#
# data "anyscale_iam_role" "job_operator" {
#   name = "Job operator"
# }
#
# data "anyscale_iam_role" "compute_config_deployer" {
#   name = "Compute config deployer"
# }
#
# data "anyscale_iam_role" "base_image_deployer" {
#   name = "Base image deployer"
# }
#
# data "anyscale_iam_role" "admin" {
#   name = "Admin"
# }
#
# # ml-team holds everyone in local.ml_team.
# resource "anyscale_iam_user_group" "members" {
#   name = "ml-team"
# }
#
# # AUTHORITATIVE: anyone in the group but not in members is removed on
# # every apply, including people added in the console.
# resource "anyscale_iam_user_group_members" "members" {
#   user_group_id = anyscale_iam_user_group.members.id
#   members       = keys(local.ml_team)
# }
#
# # ml-leads is the extra group for entries marked "lead".
# resource "anyscale_iam_user_group" "leads" {
#   name = "ml-leads"
# }
#
# resource "anyscale_iam_user_group_members" "leads" {
#   user_group_id = anyscale_iam_user_group.leads.id
#   members       = local.leads
# }
#
# # Team members: Job operator on the project, Compute config deployer
# # on the cloud and Base image deployer on the organization.
# resource "anyscale_iam_role_grant" "members_run_jobs" {
#   user_group_id = anyscale_iam_user_group.members.id
#   role_id       = data.anyscale_iam_role.job_operator.id
#   project_id    = data.anyscale_project.this.id
#
#   lifecycle {
#     create_before_destroy = true
#   }
# }
#
# resource "anyscale_iam_role_grant" "members_deploy_compute" {
#   user_group_id = anyscale_iam_user_group.members.id
#   role_id       = data.anyscale_iam_role.compute_config_deployer.id
#   cloud_id      = data.anyscale_cloud.this.id
#
#   lifecycle {
#     create_before_destroy = true
#   }
# }
#
# resource "anyscale_iam_role_grant" "members_use_base_images" {
#   user_group_id   = anyscale_iam_user_group.members.id
#   role_id         = data.anyscale_iam_role.base_image_deployer.id
#   organization_id = data.anyscale_organization.current.id
#
#   lifecycle {
#     create_before_destroy = true
#   }
# }
#
# # A lead also gets Admin on the project: it manages access and can
# # delete the project. An organization owner is Admin on the
# # organization; for real organization administrators, see
# # examples/guides/rbac-access-patterns/org-admin instead.
# resource "anyscale_iam_role_grant" "leads_admin_project" {
#   user_group_id = anyscale_iam_user_group.leads.id
#   role_id       = data.anyscale_iam_role.admin.id
#   project_id    = data.anyscale_project.this.id
#
#   lifecycle {
#     create_before_destroy = true
#   }
# }

# To add someone later: add the address to local.invited_emails and
# apply. When its status in team_invitations is accepted, add it to
# local.ml_team and apply again. Adding it to local.ml_team too early
# fails that group's update, and with step 3 active also sends a second
# invitation that cancels the first.

# Step 3 (optional): manage those accepted members' organization
# membership with Terraform. This needs the locals block in step 2 for
# local.ml_team. Declaring an existing member adopts them without
# changing anything or sending an invitation; destroying the resource
# never removes them from the organization. Uncomment after acceptance.
#
# resource "anyscale_iam_organization_user" "team_members" {
#   for_each = local.ml_team
#
#   email = each.key
# }
#
# output "team_member_user_ids" {
#   value = {
#     for email, user in anyscale_iam_organization_user.team_members :
#     email => user.user_id
#   }
#   description = "User ID of each member; null until acceptance"
# }
