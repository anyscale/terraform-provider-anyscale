# Policy documents vendored from the anyscale/anyscale-cloudfoundation-modules/aws registry
# module, v0.40.1 (aws-anyscale-iam), with the cloud-id-not-yet-known branches that the module
# renders when it runs before the cloud exists. The test config cannot use the module itself:
# terraform-plugin-testing rejects any state that contains a module, which also stops its
# post-test destroy from running.

data "aws_iam_policy_document" "iam_anyscale_crossacct_assumerole_policy" {
  statement {
    effect  = "Allow"
    actions = ["sts:AssumeRole"]

    principals {
      type        = "AWS"
      identifiers = local.anyscale_trusted_role_arns
    }

    dynamic "condition" {
      for_each = length(local.role_sts_externalid) != 0 ? [true] : []
      content {
        test     = "StringEquals"
        variable = "sts:ExternalId"
        values   = local.role_sts_externalid
      }
    }
  }
}

#Allow wildcard resources as these are locked down in other ways
#trivy:ignore:avd-aws-0342 trivy:ignore:avd-aws-0057
#trivy:ignore:avd-aws-0342 trivy:ignore:avd-aws-0342
data "aws_iam_policy_document" "iam_anyscale_steadystate_policy" {
  #checkov:skip=CKV_AWS_111:Write access required for these items
  #checkov:skip=CKV_AWS_356:Wildcards allowed for these items

  statement {
    sid    = "IAM"
    effect = "Allow"
    actions = [
      "iam:PassRole",
      "iam:GetInstanceProfile"
    ]
    resources = [
      local.anyscale_cluster_role_arn,
      local.anyscale_cluster_instance_profile_arn
    ]
  }
  statement {
    sid    = "RetrieveGenericAWSResources"
    effect = "Allow"
    actions = [
      # Populates metadata about what is available
      # in the account.
      "ec2:DescribeAccountAttributes",
      "ec2:DescribeAvailabilityZones",
      "ec2:DescribeInstanceTypes",
      "ec2:DescribeRegions",
    ]
    resources = ["*"]
  }
  statement {
    sid    = "DescribeRunningResources"
    effect = "Allow"
    actions = [
      # Determines cluster/configuration status.
      "ec2:DescribeInstances",
      "ec2:DescribeSubnets",
      "ec2:DescribeRouteTables",
      "ec2:DescribeSecurityGroups"
    ]
    resources = ["*"]
  }

  statement {
    sid    = "CreateSpotServiceRole"
    effect = "Allow"
    actions = [
      "iam:CreateServiceLinkedRole"
    ]
    resources = [
      "arn:aws:iam::${local.account_id}:role/aws-service-role/spot.amazonaws.com/AWSServiceRoleForEC2Spot"
    ]
    condition {
      test     = "StringLike"
      variable = "iam:AWSServiceName"
      values   = ["spot.amazonaws.com"]
    }
  }

  dynamic "statement" {
    for_each = local.cloud_id_provided ? [] : [1]
    content {
      sid    = "InstanceManagementCore"
      effect = "Allow"
      actions = [
        "ec2:RunInstances",
        "ec2:StartInstances",
        "ec2:StopInstances",
        "ec2:TerminateInstances",
        # EBS Volumes
        "ec2:AttachVolume",
        "ec2:CreateVolume",
        # IAMInstanceProfiles
        "ec2:AssociateIamInstanceProfile",
        "ec2:DisassociateIamInstanceProfile",
        "ec2:ReplaceIamInstanceProfileAssociation",
      ]
      resources = ["*"]
    }
  }

  dynamic "statement" {
    for_each = local.cloud_id_provided ? [1] : []
    content {
      sid    = "RestrictInstanceStart"
      effect = "Allow"
      actions = [
        "ec2:StartInstances",
        "ec2:RunInstances"
      ]
      resources = [
        "arn:aws:ec2:*:${local.account_id}:instance/*"
      ]
      condition {
        test     = "StringEquals"
        variable = "aws:RequestTag/anyscale-cloud-id"
        values   = [local.anyscale_cloud_id]
      }
      condition {
        test     = "ForAnyValue:StringEquals"
        variable = "aws:TagKeys"
        values   = ["anyscale-cloud-id"]
      }
    }
  }

  dynamic "statement" {
    for_each = local.cloud_id_provided ? [1] : []
    content {
      sid    = "AllowRunInstancesForUntaggedResources"
      effect = "Allow"
      actions = [
        "ec2:RunInstances"
      ]
      resources = [
        "arn:aws:ec2:*::image/*",
        "arn:aws:ec2:*::snapshot/*",
        "arn:aws:ec2:*:*:subnet/*",
        "arn:aws:ec2:*:*:network-interface/*",
        "arn:aws:ec2:*:*:security-group/*",
        "arn:aws:ec2:*:*:key-pair/*",
        "arn:aws:ec2:*:*:volume/*"
      ]
    }
  }

  dynamic "statement" {
    for_each = local.cloud_id_provided ? [1] : []
    content {
      sid    = "RestrictedEbsAttachmentAccess"
      effect = "Allow"
      actions = [
        "ec2:AttachVolume",
      ]
      resources = [
        "arn:aws:ec2:*:${local.account_id}:instance/*"
      ]
      condition {
        test     = "StringEquals"
        variable = "aws:ResourceTag/anyscale-cloud-id"
        values   = [local.anyscale_cloud_id]
      }
    }
  }

  dynamic "statement" {
    for_each = local.cloud_id_provided ? [1] : []
    content {
      sid    = "RestrictedEbsCreateAccess"
      effect = "Allow"
      actions = [
        # IAMInstanceProfiles
        "ec2:CreateVolume",
      ]
      resources = [
        "arn:aws:ec2:*:${local.account_id}:volume/*"
      ]
      condition {
        test     = "StringEquals"
        variable = "aws:ResourceTag/anyscale-cloud-id"
        values   = [local.anyscale_cloud_id]
      }
    }
  }

  dynamic "statement" {
    for_each = local.cloud_id_provided ? [1] : []
    content {
      sid    = "RestrictedIamInstanceProfileAccess"
      effect = "Allow"
      actions = [
        # IAMInstanceProfiles
        "ec2:AssociateIamInstanceProfile",
        "ec2:DisassociateIamInstanceProfile",
        "ec2:ReplaceIamInstanceProfileAssociation",
      ]
      resources = [
        "arn:aws:ec2:*:${local.account_id}:instance/*"
      ]
      condition {
        test     = "StringEquals"
        variable = "aws:ResourceTag/anyscale-cloud-id"
        values   = [local.anyscale_cloud_id]
      }
    }
  }

  dynamic "statement" {
    for_each = local.cloud_id_provided ? [1] : []
    content {
      sid    = "RestrictedInstanceManagement"
      effect = "Allow"
      actions = [
        "ec2:TerminateInstances",
        "ec2:StopInstances",
        "ec2:ModifyInstanceAttribute",
      ]
      resources = [
        "arn:aws:ec2:*:${local.account_id}:instance/*"
      ]
      condition {
        test     = "StringEquals"
        variable = "aws:ResourceTag/anyscale-cloud-id"
        values   = [local.anyscale_cloud_id]
      }
    }
  }

  statement {
    sid    = "InstanceTagMangement"
    effect = "Allow"
    actions = [
      "ec2:CreateTags",
      "ec2:DeleteTags"
    ]
    resources = ["*"]
  }

  dynamic "statement" {
    for_each = local.cloud_id_provided ? [1] : []
    content {
      sid    = "DenyTaggingOnOtherInstances"
      effect = "Deny"
      actions = [
        "ec2:CreateTags",
        "ec2:DeleteTags"
      ]
      resources = ["arn:aws:ec2:*:*:instance/*"]
      condition {
        test     = "StringNotEquals"
        variable = "aws:ResourceTag/anyscale-cloud-id"
        values   = [local.anyscale_cloud_id]
      }
      condition {
        test     = "StringNotEquals"
        variable = "ec2:CreateAction"
        values = [
          "RunInstances",
          "StartInstances"
        ]
      }
    }
  }

  dynamic "statement" {
    for_each = local.cloud_id_provided ? [] : [1]
    content {
      sid    = "InstanceManagementSpot"
      effect = "Allow"
      actions = [
        # Extended Permissions to Run Instances on Anyscale.
        "ec2:CancelSpotInstanceRequests",
        "ec2:ModifyImageAttribute",
        "ec2:ModifyInstanceAttribute",
        "ec2:RequestSpotInstances",
      ]
      resources = ["*"]
    }
  }

  dynamic "statement" {
    for_each = local.cloud_id_provided ? [1] : []
    content {
      sid    = "RestrictedInstanceManagementSpot"
      effect = "Allow"
      actions = [
        "ec2:CancelSpotInstanceRequests",
        "ec2:ModifyImageAttribute",
      ]
      resources = [
        "arn:aws:ec2:*::image/*",
        "arn:aws:ec2:*:${local.account_id}:spot-instances-request/*",
      ]
      condition {
        test     = "StringEquals"
        variable = "aws:ResourceTag/anyscale-cloud-id"
        values   = [local.anyscale_cloud_id]
      }
    }
  }

  # ec2:RequestSpotInstances does not support resource-level permissions or
  # tag conditions per the AWS Service Authorization Reference, so it must
  # remain on resources = ["*"].
  dynamic "statement" {
    for_each = local.cloud_id_provided ? [1] : []
    content {
      sid       = "InstanceManagementSpotRequest"
      effect    = "Allow"
      actions   = ["ec2:RequestSpotInstances"]
      resources = ["*"]
    }
  }

  #trivy:ignore:avd-aws-0057
  statement {
    sid    = "ResourceManagementExtended"
    effect = "Allow"
    actions = [
      # Volume management
      "ec2:DescribeVolumes",
      # Placement groups
      "ec2:CreatePlacementGroup",
      # Address Management
      "ec2:AllocateAddress",
      "ec2:ReleaseAddress",
      # Additional DescribeResources
      "ec2:DescribeIamInstanceProfileAssociations",
      "ec2:DescribeInstanceStatus",
      "ec2:DescribePlacementGroups",
      "ec2:DescribePrefixLists",
      "ec2:DescribeReservedInstancesOfferings",
      "ec2:DescribeSpotInstanceRequests",
      "ec2:DescribeSpotPriceHistory",
    ]
    resources = ["*"]
  }
  statement {
    sid       = "EFSManagement"
    effect    = "Allow"
    actions   = ["elasticfilesystem:DescribeMountTargets"]
    resources = ["*"]
  }
}


data "aws_iam_policy_document" "iam_anyscale_cluster_node_assumerole_policy" {
  statement {
    effect  = "Allow"
    actions = ["sts:AssumeRole"]

    principals {
      type        = "Service"
      identifiers = ["ec2.amazonaws.com"]
    }
  }
}
data "aws_iam_policy_document" "iam_anyscale_services_v2" {
  source_policy_documents = [local.anyscale_services_v2_policy_body]
}

data "aws_iam_policy_document" "iam_anyscale_s3_bucket_access" {
  source_policy_documents = [local.s3_bucket_access_policy_body]
}
