---
page_title: "Create a VM Cloud (GCP)"
subcategory: "Getting Started"
description: |-
  A first-time walkthrough of registering a GCP VM cloud with Anyscale from scratch, including provisioning a brand-new GCP project, building up to the runnable gcp-vm-basic example.
---

# Create a VM cloud (GCP)

This walks through registering a new GCP **VM cloud** with Anyscale: provisioning the GCP infrastructure it needs, including a brand-new GCP project, then creating the [`anyscale_cloud`](../resources/cloud.md) resource. You end with a cloud you can launch Ray clusters against.

It uses the **all-in-one pattern**: one `anyscale_cloud` with an embedded `gcp_config` block, the same shape as the [Create a VM Cloud (AWS)](./create-a-vm-cloud.md) guide. The GCP differences are a project created from scratch and workload identity federation in place of cross-account IAM role assumption. VM means Anyscale schedules Ray clusters onto Compute Engine instances it manages, not onto a Kubernetes cluster you provide; see the [Cloud Resources guide](./cloud-resources.md) for the other shapes.

To skip the explanation, copy the complete configuration from [`examples/gcp-vm-basic`](https://github.com/anyscale/terraform-provider-anyscale/tree/main/examples/gcp-vm-basic).

## What you'll need

- Terraform >= 1.10.
- GCP credentials (for example `gcloud auth application-default login`) that can create a project under your folder, associate it with your billing account, and create VPCs, service accounts and a GCS bucket in it. This guide creates everything new; it does not attach to an existing project.
- A GCP billing account ID and the number of the folder to create the project under. Look them up yourself, for example with `gcloud billing accounts list` and `gcloud resource-manager folders list`.
- An Anyscale API token: set `ANYSCALE_CLI_TOKEN`, or run `anyscale login` to populate `~/.anyscale/credentials.json`. The provider picks up either with no configuration. See the [Anyscale API keys documentation](https://docs.anyscale.com/auth/api-keys).

## Step 1: Configure the providers

```terraform
terraform {
  required_providers {
    anyscale = {
      source = "anyscale/anyscale"
    }
    google = {
      source  = "hashicorp/google"
      version = "~> 5.0"
    }
  }
}

provider "google" {
  region = "us-central1"
}

provider "anyscale" {}
```

The `anyscale` block can be empty: without a `token` argument it falls back to `ANYSCALE_CLI_TOKEN`, then `~/.anyscale/credentials.json`. The `google` block sets a default `region` but no `project`, because the project does not exist until Step 2. Resources that need one take it from the module's `project_id` output. The `google` provider authenticates with Application Default Credentials.

## Step 2: Provision the GCP infrastructure

Anyscale publishes a [Terraform module](https://github.com/anyscale/terraform-google-anyscale-cloudfoundation-modules) that creates what a VM cloud needs, including the GCP project:

```terraform
# The organization your token authenticates against.
data "anyscale_organization" "current" {}

module "google_anyscale_v2" {
  source = "anyscale/anyscale-cloudfoundation-modules/google"

  anyscale_organization_id = data.anyscale_organization.current.id

  anyscale_project_billing_account = var.billing_account_id
  anyscale_project_folder_id       = var.root_folder_number

  anyscale_vpc_public_subnet_cidr               = "10.100.0.0/16"
  anyscale_vpc_firewall_allow_access_from_cidrs = var.customer_ingress_cidr_ranges

  # This example skips Filestore and Memorystore - the module can create those too, but a basic
  # VM cloud doesn't need either.
  enable_anyscale_filestore   = false
  enable_anyscale_memorystore = false
}
```

Before you run it:

- `billing_account_id` and `root_folder_number` have no default, because the module creates a **brand-new GCP project** under that folder and bills it to that account. Unlike the AWS guide's module, which only creates a VPC in an existing account, this one needs both of them.
- `anyscale_vpc_firewall_allow_access_from_cidrs` (fed from `customer_ingress_cidr_ranges`) takes a single CIDR block as a string, not a list, despite the plural name.
- There is no external ID to invent, unlike AWS. A workload identity pool provider establishes trust directly, with no long-lived service-account key on either side. See [Google's Workload Identity Federation documentation](https://cloud.google.com/iam/docs/workload-identity-federation).
- The module creates **two** service accounts: one Anyscale's control plane assumes through workload identity federation to manage clusters, and one attached to the Ray cluster nodes. Both feed the `anyscale_cloud` resource in the next step, like the AWS guide's two IAM roles.

## Step 3: Register the cloud

```terraform
resource "anyscale_cloud" "primary" {
  # Keep the module's service accounts and IAM policies until the cloud is
  # destroyed: Anyscale needs them to terminate clusters and delete load balancers.
  depends_on = [module.google_anyscale_v2]

  name           = "my-first-gcp-vm-cloud"
  cloud_provider = "GCP"
  region         = "us-central1"
  compute_stack  = "VM"

  is_private_cloud = false
  auto_add_user    = false

  gcp_config {
    project_id    = module.google_anyscale_v2.project_id
    provider_name = module.google_anyscale_v2.iam_workload_identity_provider_name
    vpc_name      = module.google_anyscale_v2.vpc_name
    subnet_names  = [module.google_anyscale_v2.public_subnet_name]

    controlplane_service_account_email = module.google_anyscale_v2.iam_anyscale_access_service_acct_email
    dataplane_service_account_email    = module.google_anyscale_v2.iam_anyscale_cluster_node_service_acct_email

    firewall_policy_names = [module.google_anyscale_v2.vpc_firewall_policy_name]
  }

  object_storage {
    bucket_name = module.google_anyscale_v2.cloudstorage_bucket_name
    region      = "us-central1"
  }
}
```

The `depends_on` sets teardown order: without it, `terraform destroy` can remove the IAM policies before Anyscale finishes terminating clusters and deleting load balancers, and the destroy fails.

This resource calls the Anyscale API. Everything in `gcp_config` and `object_storage` comes from the module's outputs, so it only tells Anyscale about the infrastructure you already created.

`is_private_cloud` and `auto_add_user` default to `false`; they are set here only because the full example wires them from variables. `subnet_names` and `firewall_policy_names` are lists holding one entry each; VM compute can spread across more than one subnet if you configure more.

## Step 4: Apply

```bash
terraform init
terraform plan
terraform apply
```

The plan should show the module's GCP resources, including the new project, plus the `anyscale_cloud` resource. If `apply` fails partway with a permission or billing error, check that your credentials have **both** project-creation permission on `root_folder_number` **and** the right to associate a new project with `billing_account_id`. These are separate IAM grants, and if either is missing, the apply fails.

Once `apply` succeeds, the cloud is ready for Ray clusters.

## Next: add a compute config and a project

A compute config defines what a cluster launched on the cloud looks like:

```terraform
resource "anyscale_compute_config" "default" {
  name     = "my-first-compute-config"
  cloud_id = anyscale_cloud.primary.id

  head_node = {
    instance_type = "n2-standard-8"
  }

  worker_nodes = [
    {
      instance_type = "n2-standard-16"
      min_nodes     = 0
      max_nodes     = 3
    }
  ]
}
```

See the [Compute Config guide](./compute-config.md) for versioning and the less obvious attributes. A cloud also needs at least one [`anyscale_project`](../resources/project.md) to run anything:

```terraform
resource "anyscale_project" "default" {
  name     = "my-first-project"
  cloud_id = anyscale_cloud.primary.id
}
```

This resource does not manage project access. See the [`anyscale_project` resource page](../resources/project.md) for a timing limitation on `destroy` shortly after `apply`.

## Cleaning up

```bash
terraform destroy
```

This deregisters the cloud from Anyscale and destroys every GCP resource the module created: the VPC, the GCS bucket, both service accounts, and **the project itself**, not just resources inside a project you keep.

Google Cloud keeps a deleted project for 30 days, recoverable with `gcloud projects undelete <project-id>` (see [Google's project deletion documentation](https://cloud.google.com/resource-manager/docs/delete-restore-projects)). That is not a safety net for everything: some services, including Cloud Storage, can purge their contents in as little as 7 days.

Unlike the AWS guide, this example has no force-destroy flag for the GCS bucket. If a workload left objects in it, `terraform destroy` can fail on the bucket; empty it first.

## See also

- [Create a VM cloud (AWS)](./create-a-vm-cloud.md): the same pattern on AWS
- [`examples/gcp-vm-basic`](https://github.com/anyscale/terraform-provider-anyscale/tree/main/examples/gcp-vm-basic): the runnable version, with an additional compute config variation
- [Cloud Resources guide](./cloud-resources.md): provider support, naming differences and known limitations
- [Compute Config guide](./compute-config.md): versioning model and write-only fields
