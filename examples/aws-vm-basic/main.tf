# AWS Basic Test Scenario
# No EFS, No MemoryDB - Minimal AWS cloud configuration

resource "anyscale_cloud" "primary" {
  # Keep the IAM roles and their policies until everything under the
  # cloud is destroyed: Anyscale needs them to terminate clusters and
  # tear down load balancers. A role ARN reference alone does not
  # order the policy attachments.
  depends_on = [module.aws_anyscale_v2]

  # Common Fields
  name           = var.cloud_name
  cloud_provider = "AWS"
  region         = var.aws_region
  compute_stack  = "VM"

  is_private_cloud = var.is_private_cloud
  auto_add_user    = var.auto_add_user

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

  # No file_storage attribute - EFS disabled

}
