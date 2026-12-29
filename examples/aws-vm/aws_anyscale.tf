# AWS VM Scenario - Cloud Foundation Module
# Consolidated example with optional EFS and MemoryDB

locals {
  # Fixed, per-deployment role name (common_prefix is at most 30
  # characters, well inside IAM's 64). anyscale_cloud.credentials names
  # this role by ARN before the module creates it.
  access_role_name = "${trimsuffix(coalesce(var.common_prefix, var.cloud_name), "-")}-access"

  full_tags = merge(tomap({
    anyscale-cloud-id           = anyscale_cloud.primary.id,
    anyscale-deploy-environment = var.anyscale_deploy_env
    }),
    var.tags
  )
}

# The organization the token authenticates against; the module's trust
# policy is scoped to it.
data "anyscale_organization" "current" {}

module "aws_anyscale_v2" {
  source = "anyscale/anyscale-cloudfoundation-modules/aws"
  tags   = local.full_tags

  anyscale_deploy_env = var.anyscale_deploy_env
  anyscale_cloud_id   = anyscale_cloud.primary.id
  anyscale_org_id     = data.anyscale_organization.current.id

  # A fixed role name lets anyscale_cloud.credentials name the role before
  # the module creates it. See main.tf.
  anyscale_iam_access_role_name = local.access_role_name

  # VPC Configuration
  anyscale_vpc_cidr_block     = var.vpc_cidr_block
  anyscale_vpc_public_subnets = var.vpc_public_subnets

  common_prefix   = var.common_prefix
  use_common_name = true

  # Security Group Configuration
  security_group_ingress_allow_access_from_cidr_range = var.customer_ingress_cidr_ranges

  # EFS: Controlled by variable
  create_efs_resources = var.enable_efs

  # MemoryDB: Controlled by variable
  create_memorydb_resources = var.enable_memorydb

  # Anyscale looks up the MemoryDB cluster's ARN and endpoint from its name,
  # using the control-plane role. The module's default policies don't allow it.
  anyscale_accessrole_custom_policy = var.enable_memorydb ? jsonencode({
    Version = "2012-10-17"
    Statement = [{
      Sid      = "ReadMemoryDB"
      Effect   = "Allow"
      Action   = "memorydb:DescribeClusters"
      Resource = "*"
    }]
  }) : null

  # S3 Configuration
  anyscale_s3_force_destroy = var.anyscale_s3_force_destroy
}
