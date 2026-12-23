---
page_title: "Kitchen Sink: A Tour of the Provider"
subcategory: "Concepts & Reference"
description: |-
  A curated tour of the kitchen-sink example - a representative subset of this provider's resources and data sources, wired together, with the non-obvious Terraform patterns it exists to demonstrate.
---

# Kitchen sink: a tour of the provider

[`examples/kitchen-sink`](https://github.com/anyscale/terraform-provider-anyscale/tree/main/examples/kitchen-sink)
wires a representative subset of this provider's resources and data sources into one configuration.
It covers a running `anyscale_service`, `anyscale_cloud_iam_mapping` and an `anyscale_warm_pool`;
`anyscale_system_cluster`, the `anyscale_scheduler_config` data source and org-wide pieces
(`anyscale_iam_organization_user`, user groups, role bindings) are off by default behind variables.
It leaves out the `anyscale_scheduler_config` resource, `anyscale_organization_default_cloud` and the
deprecated access model that only an unconverted organization uses (`anyscale_cloud_access`,
`anyscale_organization_user_role`) because they are org-wide or deprecated; see the example's README
for each reason.
It's not a getting-started example - if you haven't yet, read [Create a VM
cloud](./create-a-vm-cloud.md) or [Create a Kubernetes cloud](./create-a-kubernetes-cloud.md)
first. This guide is a tour of what kitchen-sink demonstrates and why, for when you're ready to see
how the pieces compose - not a step-by-step walkthrough of its own.

**Read this before applying it, not after:** like every scenario example in this directory,
kitchen-sink builds its own infrastructure from scratch rather than assuming you already have some
to point at - but it does more of it than any single `-basic` example: a shared VPC, S3 bucket, and
EKS cluster, via the same modules [aws-eks-basic](./create-a-kubernetes-cloud.md) uses, feeding two
Anyscale Clouds and three cloud resource deployments. Expect a 15-20+ minute apply, real ongoing AWS
spend for as long as it stays up, and note that this example - unlike the `-basic` examples - has no
`make test-kitchen-sink` wrapper or automatic destroy-on-failure trap. You track and tear down your
own state here.

## The core pattern: one cloud, multiple resource deployments

Kitchen-sink's Cloud A is the BYOC/multi-resource pattern: an empty `anyscale_cloud` with two
separate `anyscale_cloud_resource` deployments attached to it - a VM leg and an EKS (K8S) leg, both
on the same shared VPC. This is the one way to mix compute stacks under a single cloud:

```terraform
resource "anyscale_cloud" "a" {
  name           = "${var.name_prefix}-cloud-a"
  cloud_provider = "AWS"
  region         = var.aws_region
  # compute_stack intentionally omitted - a multi-resource cloud derives its stack from
  # whichever resource(s) end up attached to it.
}

resource "anyscale_cloud_resource" "a_vm" {
  cloud_id      = anyscale_cloud.a.id
  name          = "${var.name_prefix}-cloud-a-vm"
  compute_stack = "VM"
  # ...aws_config, object_storage
}

resource "anyscale_cloud_resource" "a_eks" {
  depends_on    = [anyscale_cloud_resource.a_vm] # see below
  cloud_id      = anyscale_cloud.a.id
  name          = "${var.name_prefix}-cloud-a-eks"
  compute_stack = "K8S"
  # ...kubernetes_config, object_storage
}
```

Only a multi-resource cloud accepts a second `anyscale_cloud_resource` at all - an all-in-one cloud
(like the ones the VM/Kubernetes guides build) rejects one outright. The `depends_on` on `a_eks`
isn't decorative: which resource is "primary" for the cloud is assigned by Anyscale to whichever
one was created first, not a field you set, so this ordering is what keeps the VM leg primary. See
the [Cloud Resources guide](./cloud-resources.md#multiple-resource-deployments-on-one-cloud) for the
full cardinality rules this relies on.

## Targeting a specific deployment from compute config

With two resource deployments on one cloud, a compute config needs a way to say which one it means:

```terraform
resource "anyscale_compute_config" "cc_a_default" {
  cloud_id = anyscale_cloud.a.id
  # No cloud_resource set - resolves to Cloud A's primary (VM) deployment.

  head_node    = { instance_type = var.head_node_instance_type }
  worker_nodes = [{ instance_type = var.worker_instance_type, min_nodes = 0, max_nodes = 5 }]
}

resource "anyscale_compute_config" "cc_a_eks" {
  cloud_id       = anyscale_cloud.a.id
  cloud_resource = anyscale_cloud_resource.a_eks.name # targets the EKS leg specifically

  head_node    = { instance_type = var.head_node_instance_type }
  worker_nodes = [{ instance_type = var.worker_instance_type, min_nodes = 0, max_nodes = 5 }]
}
```

`cloud_resource` takes the deployment's *name*, and it's an attribute reference here
(`anyscale_cloud_resource.a_eks.name`), not a hardcoded string - which matters for the next section.

## The most important lesson: data source dependency edges

The example's own README calls this out as the one Terraform gotcha it exists to demonstrate, and
it's worth internalizing beyond just this example. Every data source lookup here references the
resource's own attribute:

```terraform
data "anyscale_cloud" "lookup_a" {
  name = anyscale_cloud.a.name # not a literal "kitchen-sink-cloud-a" string
}
```

Referencing `anyscale_cloud.a.name` (rather than repeating the same literal name in both blocks)
gives Terraform an explicit dependency edge: it defers reading the data source until after the
resource exists. Hardcode the identical string in both places instead, and there's no such edge -
Terraform is free to run the data source read *before* the resource is created on a first apply,
and the lookup 404s. Where there's no natural attribute to borrow (a list-lookup like
`anyscale_clouds`, filtering rather than looking up by name), the example adds an explicit
`depends_on` instead to get the same guarantee. This single pattern - prefer a real attribute
reference, fall back to `depends_on` only when there's nothing to reference - is the difference
between a config that works reliably on a first apply and one that's one lucky scheduling order
away from a 404.

## The rest of the tour

- **Container images** - `anyscale_container_image_build` (built from an inline Containerfile) and
  `anyscale_container_image_registry` (registered from a public registry), the two ways to get an
  image into Anyscale. See the [Container Images guide](./container-images.md).
- **Projects and org resources** - one project per cloud, plus
  `anyscale_iam_organization_user`, user groups and role bindings, each off by default behind a variable
  (`org_user_email`, `enable_user_groups`, `enable_role_binding`); `anyscale_iam_organization_user` adopts an
  existing member (a new address gets a real invitation); see
  [`organization_user_workflow`](https://github.com/anyscale/terraform-provider-anyscale/blob/main/examples/resources/organization_user_workflow/main.tf)
  for the invite -> wait for acceptance -> grant roles flow.
- **Warm pools** - `anyscale_warm_pool` on Cloud A's VM deployment, named by `cc_a_default`'s
  worker group. A pool holds no hosts until a node that names it ends, so an unused one adds no
  spend. See the [Compute Config guide](./compute-config.md#warm-pools).
- **Most data sources**, in one file, including the zero-argument connection-level singletons such
  as `anyscale_user` and `anyscale_organization`, which depend on nothing else in the config.
- **The `anyscale_iam_organization_invitation` resource is opt-in**: set `invite_email` to actually send
  one. A fresh `terraform apply` with it unset creates zero instances.

## Known limitations worth knowing before you extend this

- A first apply can hit a transient `403` on Cloud A's project or default compute config - an
  Anyscale permission-propagation lag on a freshly-created cloud, not a config problem. Re-applying
  with no changes resolves it.
- This proves attachment and configuration for the EKS leg, not a running workload - its node group
  is sized for cluster components, not Ray jobs.

See the full [README](https://github.com/anyscale/terraform-provider-anyscale/blob/main/examples/kitchen-sink/README.md)
for the complete list, including an Anyscale `500` known issue on replacing the EKS resource.

## Running it

```bash
cd examples/kitchen-sink
cp terraform.tfvars.example terraform.tfvars
# edit terraform.tfvars with your own AWS account details
terraform plan
terraform apply
```

## See also

- The full [`examples/kitchen-sink`](https://github.com/anyscale/terraform-provider-anyscale/tree/main/examples/kitchen-sink)
  README - complete variable reference, every known limitation, and the opt-in resource details
  this tour condensed
- [Create a VM cloud](./create-a-vm-cloud.md) and [Create a Kubernetes cloud](./create-a-kubernetes-cloud.md) -
  read these first if you haven't
- [Cloud Resources guide](./cloud-resources.md) - the multi-resource cardinality rules Cloud A relies on
- [Compute Config guide](./compute-config.md) and [Container Images guide](./container-images.md)
