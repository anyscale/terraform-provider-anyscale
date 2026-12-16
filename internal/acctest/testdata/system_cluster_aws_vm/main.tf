# Throwaway all-in-one AWS VM cloud for TestAccSystemClusterResource_RealInfraAWSVMCloud, in the
# shape of examples/aws-vm-basic (no EFS, no MemoryDB), plus an optional anyscale_system_cluster.
#
# It spells out the AWS side as plain resources instead of using the registry module because
# terraform-plugin-testing refuses any state that contains a module, and a test that cannot read
# its state cannot run its post-test destroy. The policy documents are in policies.tf.
#
# Every AWS resource carries the tfacc-run tag (provider default_tags) and a name that starts with
# var.common_prefix, so a leak can be found without the state.

variable "aws_region" {
  description = "AWS region of the throwaway cloud."
  type        = string
}

variable "cloud_name" {
  description = "Name of the Anyscale cloud."
  type        = string
}

variable "common_prefix" {
  description = "Name prefix of every AWS resource of the run; it ends in a hyphen."
  type        = string
}

variable "run_id" {
  description = "Run identifier; the tfacc-run tag value on every AWS resource."
  type        = string
}

# 1 creates the System Cluster; 0 removes it, which runs the resource's destroy.
variable "system_cluster_count" {
  description = "1 creates the System Cluster, 0 removes it."
  type        = number
}

variable "terminate_on_destroy" {
  description = "terminate_on_destroy of the System Cluster."
  type        = bool
  default     = true
}

terraform {
  required_providers {
    aws = {
      source  = "hashicorp/aws"
      version = ">= 6.37.0, < 7.0.0"
    }
  }
}

provider "aws" {
  region = var.aws_region

  default_tags {
    tags = {
      tfacc-run = var.run_id
      tfacc     = "system-cluster-destroy"
    }
  }
}

data "aws_caller_identity" "current" {}

data "aws_availability_zones" "available" {
  state = "available"
}

data "anyscale_organization" "current" {}

locals {
  account_id  = data.aws_caller_identity.current.account_id
  external_id = "${data.anyscale_organization.current.id}-${var.common_prefix}"
  azs         = slice(data.aws_availability_zones.available.names, 0, 3)

  # No cloud ID exists before the cloud is created, so the policies use their unscoped branches.
  anyscale_cloud_id              = null
  cloud_id_provided              = false
  create_elb_service_linked_role = true
  # Anyscale's public control-plane AWS account: the principal every customer's cross-account role
  # trusts, and the default of the registry module's anyscale_default_trusted_role_arns (v0.40.1).
  anyscale_trusted_role_arns            = ["arn:aws:iam::525325868955:root"]
  role_sts_externalid                   = [local.external_id]
  anyscale_cluster_role_arn             = aws_iam_role.node.arn
  anyscale_cluster_instance_profile_arn = aws_iam_instance_profile.node.arn

  anyscale_services_v2_policy_body = templatefile(
    "${path.module}/anyscale-control_plane-services-v2.tmpl",
    {
      account_id                     = local.account_id
      cloud_id_provided              = local.cloud_id_provided
      anyscale_cloud_id              = local.anyscale_cloud_id
      create_elb_service_linked_role = local.create_elb_service_linked_role
    }
  )
  s3_bucket_access_policy_body = templatefile(
    "${path.module}/s3-bucket-access.tmpl",
    { anyscale_s3_bucket_arn = aws_s3_bucket.anyscale.arn }
  )
}

# --- network -------------------------------------------------------------------------------------

resource "aws_vpc" "anyscale" {
  cidr_block           = "172.24.0.0/16"
  enable_dns_hostnames = true
  enable_dns_support   = true
  tags                 = { Name = var.common_prefix }
}

resource "aws_subnet" "public" {
  count                   = 3
  vpc_id                  = aws_vpc.anyscale.id
  cidr_block              = "172.24.${21 + count.index}.0/24"
  availability_zone       = local.azs[count.index]
  map_public_ip_on_launch = true
  tags                    = { Name = "${var.common_prefix}public-${count.index}" }
}

resource "aws_internet_gateway" "anyscale" {
  vpc_id = aws_vpc.anyscale.id
  tags   = { Name = var.common_prefix }
}

resource "aws_route_table" "public" {
  vpc_id = aws_vpc.anyscale.id
  tags   = { Name = "${var.common_prefix}public" }
}

resource "aws_route" "public_internet" {
  route_table_id         = aws_route_table.public.id
  destination_cidr_block = "0.0.0.0/0"
  gateway_id             = aws_internet_gateway.anyscale.id
}

resource "aws_route_table_association" "public" {
  count          = 3
  subnet_id      = aws_subnet.public[count.index].id
  route_table_id = aws_route_table.public.id
}

resource "aws_vpc_endpoint" "s3" {
  vpc_id            = aws_vpc.anyscale.id
  service_name      = "com.amazonaws.${var.aws_region}.s3"
  vpc_endpoint_type = "Gateway"
  route_table_ids   = [aws_route_table.public.id]
  tags              = { Name = "${var.common_prefix}s3" }
}

resource "aws_security_group" "anyscale" {
  name        = var.common_prefix
  description = "Anyscale clusters of the system_cluster destroy test"
  vpc_id      = aws_vpc.anyscale.id
  tags        = { Name = var.common_prefix }
}

resource "aws_security_group_rule" "https" {
  security_group_id = aws_security_group.anyscale.id
  type              = "ingress"
  protocol          = "tcp"
  from_port         = 443
  to_port           = 443
  cidr_blocks       = ["203.0.113.0/24"]
  description       = "https"
}

resource "aws_security_group_rule" "ssh" {
  security_group_id = aws_security_group.anyscale.id
  type              = "ingress"
  protocol          = "tcp"
  from_port         = 22
  to_port           = 22
  cidr_blocks       = ["203.0.113.0/24"]
  description       = "ssh"
}

resource "aws_security_group_rule" "self" {
  security_group_id = aws_security_group.anyscale.id
  type              = "ingress"
  protocol          = "-1"
  from_port         = 0
  to_port           = 0
  self              = true
  description       = "all traffic within the group"
}

resource "aws_security_group_rule" "egress" {
  security_group_id = aws_security_group.anyscale.id
  type              = "egress"
  protocol          = "-1"
  from_port         = 0
  to_port           = 0
  cidr_blocks       = ["0.0.0.0/0"]
  description       = "all outbound traffic"
}

# --- object storage ------------------------------------------------------------------------------

resource "aws_s3_bucket" "anyscale" {
  bucket        = trimsuffix(var.common_prefix, "-")
  force_destroy = true
}

resource "aws_s3_bucket_server_side_encryption_configuration" "anyscale" {
  bucket = aws_s3_bucket.anyscale.id
  rule {
    apply_server_side_encryption_by_default {
      sse_algorithm = "AES256"
    }
  }
}

resource "aws_s3_bucket_cors_configuration" "anyscale" {
  bucket = aws_s3_bucket.anyscale.id
  cors_rule {
    allowed_headers = ["*"]
    allowed_methods = ["GET", "POST", "PUT", "HEAD", "DELETE"]
    allowed_origins = ["https://*.anyscale.com"]
  }
}

resource "aws_s3_bucket_public_access_block" "anyscale" {
  bucket                  = aws_s3_bucket.anyscale.id
  block_public_acls       = true
  block_public_policy     = true
  ignore_public_acls      = true
  restrict_public_buckets = true
}

resource "aws_s3_bucket_policy" "anyscale" {
  bucket = aws_s3_bucket.anyscale.id
  policy = jsonencode({
    Version = "2012-10-17"
    Statement = [
      {
        Sid       = "AllowSSLRequestsOnly"
        Effect    = "Deny"
        Action    = ["s3:*"]
        Resource  = [aws_s3_bucket.anyscale.arn, "${aws_s3_bucket.anyscale.arn}/*"]
        Condition = { Bool = { "aws:SecureTransport" = "false" } }
        Principal = "*"
      },
      {
        Sid    = "AllowAnyscaleResources"
        Effect = "Allow"
        Action = [
          "s3:PutObject",
          "s3:DeleteObject",
          "s3:GetObject",
          "s3:ListBucket",
          "s3:ListBucketMultipartUploads",
          "s3:ListMultipartUploadParts",
          "s3:AbortMultipartUpload",
          "s3:GetBucketLocation",
        ]
        Resource  = [aws_s3_bucket.anyscale.arn, "${aws_s3_bucket.anyscale.arn}/*"]
        Principal = { AWS = [aws_iam_role.access.arn, aws_iam_role.node.arn] }
      },
    ]
  })
}

# --- IAM -----------------------------------------------------------------------------------------

resource "aws_iam_role" "access" {
  name               = "${var.common_prefix}crossacct-iam-role"
  description        = "Anyscale control plane role for the system_cluster destroy test"
  assume_role_policy = data.aws_iam_policy_document.iam_anyscale_crossacct_assumerole_policy.json
}

resource "aws_iam_policy" "steadystate" {
  name   = "${var.common_prefix}crossacct-steadystate-policy"
  policy = data.aws_iam_policy_document.iam_anyscale_steadystate_policy.json
}

resource "aws_iam_policy" "servicesv2" {
  name   = "${var.common_prefix}crossacct-servicesv2-policy"
  policy = data.aws_iam_policy_document.iam_anyscale_services_v2.json
}

resource "aws_iam_policy" "s3" {
  name   = "${var.common_prefix}s3-policy"
  policy = data.aws_iam_policy_document.iam_anyscale_s3_bucket_access.json
}

resource "aws_iam_role_policy_attachment" "access_steadystate" {
  role       = aws_iam_role.access.name
  policy_arn = aws_iam_policy.steadystate.arn
}

resource "aws_iam_role_policy_attachment" "access_servicesv2" {
  role       = aws_iam_role.access.name
  policy_arn = aws_iam_policy.servicesv2.arn
}

resource "aws_iam_role_policy_attachment" "access_s3" {
  role       = aws_iam_role.access.name
  policy_arn = aws_iam_policy.s3.arn
}

resource "aws_iam_role_policy_attachment" "access_ecr" {
  role       = aws_iam_role.access.name
  policy_arn = "arn:aws:iam::aws:policy/AmazonEC2ContainerRegistryReadOnly"
}

resource "aws_iam_role" "node" {
  name               = "${var.common_prefix}cluster-node-role"
  description        = "Anyscale cluster node role for the system_cluster destroy test"
  assume_role_policy = data.aws_iam_policy_document.iam_anyscale_cluster_node_assumerole_policy.json
}

resource "aws_iam_instance_profile" "node" {
  name = "${var.common_prefix}cluster-node-role"
  role = aws_iam_role.node.name
}

resource "aws_iam_role_policy_attachment" "node_s3" {
  role       = aws_iam_role.node.name
  policy_arn = aws_iam_policy.s3.arn
}

resource "aws_iam_role_policy_attachment" "node_ecr" {
  role       = aws_iam_role.node.name
  policy_arn = "arn:aws:iam::aws:policy/AmazonEC2ContainerRegistryReadOnly"
}

# --- Anyscale ------------------------------------------------------------------------------------

resource "anyscale_cloud" "test" {
  depends_on = [
    aws_iam_role_policy_attachment.access_steadystate,
    aws_iam_role_policy_attachment.access_servicesv2,
    aws_iam_role_policy_attachment.access_s3,
    aws_iam_role_policy_attachment.access_ecr,
    aws_iam_role_policy_attachment.node_s3,
    aws_iam_role_policy_attachment.node_ecr,
    aws_s3_bucket_policy.anyscale,
    aws_s3_bucket_cors_configuration.anyscale,
    aws_vpc_endpoint.s3,
    aws_route_table_association.public,
    aws_route.public_internet,
    aws_security_group_rule.egress,
    aws_security_group_rule.self,
  ]

  name           = var.cloud_name
  cloud_provider = "AWS"
  region         = var.aws_region
  compute_stack  = "VM"

  aws_config {
    vpc_id = aws_vpc.anyscale.id
    subnet_ids_to_az = {
      for s in aws_subnet.public : s.id => s.availability_zone
    }
    security_group_ids        = [aws_security_group.anyscale.id]
    controlplane_iam_role_arn = aws_iam_role.access.arn
    dataplane_iam_role_arn    = aws_iam_role.node.arn
    external_id               = local.external_id
  }

  object_storage {
    bucket_name = aws_s3_bucket.anyscale.id
  }
}

resource "anyscale_system_cluster" "test" {
  count = var.system_cluster_count

  cloud_id             = anyscale_cloud.test.id
  terminate_on_destroy = var.terminate_on_destroy

  timeouts {
    create = "30m"
    delete = "15m"
  }
}
