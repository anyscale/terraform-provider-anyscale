# AWS Basic Test Scenario - Resource Based
# No EFS, No MemoryDB - Minimal AWS cloud configuration

data "aws_caller_identity" "current" {}

resource "anyscale_cloud" "primary" {
  # Common Fields
  name = var.cloud_name

  # Name the control-plane role and region up front. Without them the
  # empty cloud gets a placeholder role, and Anyscale cannot create or
  # tear down the cloud's service load balancers.
  cloud_provider = "AWS"
  region         = var.aws_region
  credentials    = "arn:aws:iam::${data.aws_caller_identity.current.account_id}:role/${local.access_role_name}"
  # No file_storage attribute - EFS disabled
  auto_add_user = var.auto_add_user
}

resource "anyscale_cloud_resource" "primary" {
  # Keep the IAM roles and their policies until everything under the
  # cloud is destroyed: Anyscale needs them to terminate clusters and
  # tear down load balancers. A role ARN reference alone does not
  # order the policy attachments.
  depends_on = [module.aws_anyscale_v2]

  name = var.cloud_name

  cloud_id      = anyscale_cloud.primary.id
  region        = var.aws_region
  compute_stack = "VM"
  is_private    = var.is_private_cloud

  # AWS Configuration
  aws_config = {
    vpc_id           = module.aws_anyscale_v2.anyscale_vpc_id
    subnet_ids_to_az = module.aws_anyscale_v2.anyscale_vpc_public_subnet_ids_az_map

    security_group_ids = [module.aws_anyscale_v2.anyscale_security_group_id]

    controlplane_iam_role_arn = module.aws_anyscale_v2.anyscale_iam_role_arn
    dataplane_iam_role_arn    = module.aws_anyscale_v2.anyscale_iam_role_cluster_node_arn
    external_id               = module.aws_anyscale_v2.anyscale_iam_role_external_id
  }

  # Object Storage (S3)
  object_storage = {
    bucket_name = module.aws_anyscale_v2.anyscale_s3_bucket_id
  }

}
