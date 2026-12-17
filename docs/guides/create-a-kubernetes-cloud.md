---
page_title: "Create a Kubernetes Cloud (AWS EKS)"
subcategory: "Getting Started"
description: |-
  A first-time walkthrough of registering an AWS EKS cloud with Anyscale, including the Anyscale Operator and Gateway install, building up to the runnable aws-eks-basic example.
---

# Create a Kubernetes cloud (AWS EKS)

This walks through registering a new AWS **Kubernetes (EKS) cloud** with Anyscale: provisioning an EKS cluster, registering it as an `anyscale_cloud`, then installing the Anyscale Operator (the in-cluster component that connects the cluster to Anyscale) so the cloud can run workloads. A Kubernetes cloud is a bigger lift than a VM cloud; read [Create a VM cloud](./create-a-vm-cloud.md) first for the basic provider and `anyscale_cloud` shape.

What to expect:

- It is still the **all-in-one pattern** (one `anyscale_cloud`, `compute_stack = "K8S"`), but the cloud needs a running Kubernetes cluster and the [Anyscale Operator](https://docs.anyscale.com/clouds/kubernetes/gateway-envoy) installed in it before it can do anything.
- Installing the Operator takes **two `terraform apply` runs**, not one. The Kubernetes provider resolves custom resources against the live cluster at plan time (Step 5 explains).
- The full apply takes 15-25 minutes and creates around 100 AWS resources.

The complete, runnable configuration is [`examples/aws-eks-basic`](https://github.com/anyscale/terraform-provider-anyscale/tree/main/examples/aws-eks-basic). Its [README](https://github.com/anyscale/terraform-provider-anyscale/blob/main/examples/aws-eks-basic/README.md) has the exact command sequence, the variable and output reference, and troubleshooting. Use this guide as the orientation and that README as the manual.

## What you'll need

- Terraform >= 1.10.
- The AWS CLI, installed and authenticated. The `kubernetes` and `helm` provider blocks fetch a short-lived cluster token by running `aws eks get-token` at apply time, because one apply here outlives a token fetched up front.
- AWS credentials that can create VPCs, EKS clusters, IAM roles and S3 buckets.
- Anyscale credentials (`ANYSCALE_CLI_TOKEN` or `~/.anyscale/credentials.json`).
- `helm` installed locally, to download one chart by hand (Step 5).

Unlike the VM guide, you need no Anyscale organization ID or external ID: those build the IAM trust policy for VM clouds. A K8S cloud authenticates through the Operator's own IAM identity (Step 3).

## Step 1: Configure the providers

A Kubernetes cloud needs two more providers than a VM cloud, `kubernetes` and `helm`, to install the Operator and its Gateway into the new cluster.

```terraform
terraform {
  required_providers {
    anyscale = {
      source = "anyscale/anyscale"
    }
    aws = {
      source  = "hashicorp/aws"
      version = ">= 6.52.0, < 7.0.0"
    }
    helm = {
      source  = "hashicorp/helm"
      version = "~> 2.17"
    }
    kubernetes = {
      source  = "hashicorp/kubernetes"
      version = "~> 2.35"
    }
  }
}

provider "aws" {
  region = "us-east-2"
}

provider "anyscale" {}
```

The `kubernetes` and `helm` blocks must authenticate to a cluster that does not exist until partway through the apply. The example's `versions.tf` shows the exec-plugin wiring that makes that work.

## Step 2: Provision the EKS cluster and supporting AWS infrastructure

The same shape as the VM guide, scaled up: a VPC from Anyscale's [cloud foundation modules](https://github.com/anyscale/terraform-aws-anyscale-cloudfoundation-modules), an S3 bucket for object storage, and an EKS cluster from [`terraform-aws-modules/eks`](https://registry.terraform.io/modules/terraform-aws-modules/eks/aws/latest). The example's `aws_eks.tf` adds node groups for cluster components, CPU workloads and optional GPU workloads; see its README for the details.

## Step 3: Give the Operator its own IAM identity

The Operator runs as a **pod**, so it cannot reuse your node group's IAM role: that role's trust policy lets only `ec2.amazonaws.com` assume it, not `pods.eks.amazonaws.com`. Without a role that trusts the latter, the Operator pod fails to start with an IMDS or credentials error that does not mention trust policies.

The fix is [EKS Pod Identity](https://docs.aws.amazon.com/eks/latest/userguide/pod-identities.html): a dedicated role trusted by `pods.eks.amazonaws.com`, associated with the Operator's namespace and service account:

```terraform
resource "aws_iam_role" "anyscale_operator" {
  name = "anyscale-operator"

  assume_role_policy = jsonencode({
    Version = "2012-10-17"
    Statement = [{
      Effect    = "Allow"
      Principal = { Service = "pods.eks.amazonaws.com" }
      Action    = ["sts:AssumeRole", "sts:TagSession"]
    }]
  })
}

resource "aws_eks_pod_identity_association" "anyscale_operator" {
  cluster_name    = module.eks.cluster_name
  namespace       = "anyscale-operator"
  service_account = "anyscale-operator"
  role_arn        = aws_iam_role.anyscale_operator.arn

  depends_on = [module.eks] # requires the eks-pod-identity-agent addon
}
```

The role also needs read and write access to the object storage bucket, which the Operator checks at startup. The example attaches that policy as `aws_iam_role_policy.anyscale_operator_s3` in `anyscale_operator_iam.tf`; the next steps depend on it so it is created first and destroyed last.

## Step 4: Register the cloud

```terraform
resource "anyscale_cloud" "primary" {
  # Keep the Operator role's policy until the cloud is destroyed; a role
  # ARN reference alone does not order the policy.
  depends_on = [aws_iam_role_policy.anyscale_operator_s3]

  name           = "my-first-k8s-cloud"
  cloud_provider = "AWS"
  region         = "us-east-2"
  compute_stack  = "K8S"

  kubernetes_config {
    anyscale_operator_iam_identity = aws_iam_role.anyscale_operator.arn
    zones                          = module.anyscale_vpc.availability_zones
  }

  object_storage {
    bucket_name = module.anyscale_s3.s3_bucket_id
    region      = "us-east-2"
  }
}
```

`anyscale_operator_iam_identity` is the role from Step 3, **not** the node group's role. The `depends_on` keeps the role's policy in place until the cloud is destroyed, so teardown happens in order. After apply, the cloud's `cloud_resource_id` attribute holds the ID you give the Operator in the next step.

## Step 5: Install the gateway and the Anyscale Operator

The cloud does nothing until the Operator runs in the cluster and is reachable from outside it.

**Why two applies:** the Operator's ingress path uses Gateway API objects (a `Gateway` and a `GatewayClass`) that need [Envoy Gateway](https://gateway.envoyproxy.io/)'s CRDs (custom resource definitions) to be registered first. Terraform checks a `kubernetes_manifest` against the live cluster at plan time, so one apply cannot both install the CRDs with `helm_release` and plan a `kubernetes_manifest` that needs them. This is a limitation of the Kubernetes provider, gated here by a boolean variable:

- **First apply** (`install_gateway_resources = false`, the default): creates the EKS cluster, registers the cloud, and installs Envoy Gateway's CRDs and controller with `helm_release`.
- **Second apply** (`install_gateway_resources = true`): creates the `Gateway` and `GatewayClass` objects and installs the Anyscale Operator with `helm_release`, pointed at the cloud from Step 4:

  ```terraform
  resource "helm_release" "anyscale_operator" {
    name             = "anyscale-operator"
    repository       = "https://anyscale.github.io/helm-charts"
    chart            = "anyscale-operator"
    namespace        = "anyscale-operator"
    create_namespace = false

    # Install after the Gateway, the cloud, Pod Identity and the S3 policy
    # exist, and uninstall before they go. A role ARN reference alone does
    # not order the policy.
    depends_on = [
      kubernetes_manifest.gateway,
      anyscale_cloud.primary,
      aws_eks_pod_identity_association.anyscale_operator,
      aws_iam_role_policy.anyscale_operator_s3,
    ]

    values = [
      yamlencode({
        global = {
          # The helm key is literally "cloudDeploymentId" but the value it wants
          # is the cloud RESOURCE id from Step 4.
          cloudDeploymentId = anyscale_cloud.primary.cloud_resource_id
          cloudProvider     = "aws"
          aws               = { region = "us-east-2" }
        }
        networking = {
          gateway = {
            enabled   = true
            name      = "anyscale-gateway"
            namespace = "anyscale-operator"
            hostname  = "<the Gateway's load balancer address>"
          }
        }
      })
    ]
  }
  ```

The example fills in `hostname` by reading the Gateway's address once it is `Programmed`. It also handles that the Operator's Helm values want `cloud_resource_id` in its raw underscored form, while the TLS certificate it creates uses the same ID with underscores swapped for dashes. See `gateway_operator.tf` and the README's troubleshooting section.

**One-time prerequisite before either apply:** at the time of writing, the Terraform Helm provider cannot pull the Envoy Gateway chart from its OCI registry (an upstream provider limitation, not a config issue), so pull it yourself once:

```bash
helm pull oci://docker.io/envoyproxy/gateway-helm --version 1.8.2 -d examples/aws-eks-basic/.charts
```

Without it, the first apply stops immediately with a message telling you to run this command.

## Running it

```bash
cd examples/aws-eks-basic
helm pull oci://docker.io/envoyproxy/gateway-helm --version 1.8.2 -d .charts
terraform init

# First apply: cluster + cloud + Gateway CRDs/controller.
terraform apply

# Second apply, once the first has finished: Gateway objects + Operator.
terraform apply -var install_gateway_resources=true
```

## Cleaning up

```bash
terraform destroy
```

## See also

- The [`examples/aws-eks-basic`](https://github.com/anyscale/terraform-provider-anyscale/tree/main/examples/aws-eks-basic) README: variable and output reference, Bottlerocket and GPU node groups, and troubleshooting.
- [Cloud Resources guide](./cloud-resources.md): provider support and known limitations across every cloud shape.
- [Create a VM cloud (AWS)](./create-a-vm-cloud.md): the simpler sibling to this guide.
- [Kitchen Sink tour](./kitchen-sink-tour.md): a tour of representative resources and data sources, including a second cloud resource sharing this EKS cluster's VPC.
- [Anyscale's Gateway (Envoy) setup documentation](https://docs.anyscale.com/clouds/kubernetes/gateway-envoy): the manual equivalent of Step 5.
