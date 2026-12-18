# AWS EKS basic example

Creates a new Amazon EKS cluster and registers it with Anyscale as a `K8S` cloud, all in a
single `terraform apply`. Unlike `aws-vm-basic`, this example does **not** assume you already
have infrastructure to point at - it provisions the VPC, S3 bucket, IAM roles, and the EKS
cluster itself, then wires the result into one `anyscale_cloud` resource with an embedded
`kubernetes_config`.

If you already have a running EKS cluster and just want to register it with Anyscale, this
example will create a second, redundant cluster rather than adopt yours. Neither Kubernetes
example in this repo supports that today - [gcp-gke-basic](../gcp-gke-basic/) also provisions a
brand new cluster via modules; it only differs from this example in using the multi-resource
cloud pattern instead of all-in-one. Open an issue if a bring-your-own-cluster
example would help.

## What this creates

- A VPC with public and private subnets, via Anyscale's [cloud foundation
  modules](https://github.com/anyscale/terraform-aws-anyscale-cloudfoundation-modules)
- An S3 bucket for Anyscale object storage, named from `eks_cluster_name`, `aws_region`, and your
  AWS account ID - S3 bucket names are globally unique across every AWS account, not just within
  yours, so the account ID is baked in to guarantee that by construction rather than relying on
  you (or a test harness) to pick a globally-unique `eks_cluster_name` yourself
- An optional EFS filesystem for shared node storage (`enable_efs`)
- IAM roles/policies for the cluster autoscaler and the AWS Load Balancer Controller, attached to
  the `default` node group's role - the pattern where a pod inherits the node role's credentials
  through the instance metadata service (IMDS). Nodes run with an IMDS hop limit of 1, so a pod
  cannot reach those credentials: give either controller an EKS Pod Identity association if you
  deploy it onto this cluster. The Anyscale Operator is unaffected: it authenticates
  through its own IAM role and `aws_eks_pod_identity_association` (`anyscale_operator_iam.tf`).
- An EKS cluster ([`terraform-aws-modules/eks`](https://registry.terraform.io/modules/terraform-aws-modules/eks/aws/latest) v21) with:
  - Four explicitly-managed cluster addons - `vpc-cni` and `eks-pod-identity-agent` (both
    `before_compute = true`, so they exist before any node joins), plus `coredns` and
    `kube-proxy`. This example must list `vpc-cni` itself: the module hardcodes
    `bootstrap_self_managed_addons = false`, so EKS does not install the default networking
    addons for you.
  - Five kinds of managed node groups, all running [Bottlerocket](https://bottlerocket.dev/)
    (`BOTTLEROCKET_x86_64` for CPU groups, `BOTTLEROCKET_x86_64_NVIDIA` for GPU groups - see
    "Bottlerocket node groups" below if you haven't used it before): `default` (small on-demand
    nodes for cluster components - CoreDNS, autoscaler, ingress, the Anyscale Operator),
    `ondemand_cpu` / `spot_cpu` (general-purpose CPU capacity for Ray workloads), and
    `ondemand_gpu_<type>` / `spot_gpu_<type>` (one pair of node groups per entry in
    `gpu_instance_types`, generated automatically)
- An `anyscale_cloud` resource with `compute_stack = "K8S"`, pointing its `kubernetes_config` at the EKS cluster's operator IAM identity and availability zones
- [Envoy Gateway](https://gateway.envoyproxy.io/) and the Anyscale Operator itself, installed via
  Terraform (`helm_release`/`kubernetes_manifest`) rather than left as a manual post-apply step -
  see "Running the example" below for the two-apply flow this requires and "Known limitation"
  for a required one-time Helm chart prerequisite. The operator chart version is pinned in
  `gateway_operator.tf`; to move to a newer one, run
  `helm search repo anyscale/anyscale-operator --versions`, set `version`, and check
  `helm show values` for changed keys

For capacity-reserved GPU capacity (ODCR), see the [targeted ODCR
pattern](https://aws-ia.github.io/terraform-aws-eks-blueprints/patterns/machine-learning/targeted-odcr/)
referenced at the top of `aws_eks.tf` - it's a complement to this example, not something this
example sets up for you.

### Bottlerocket node groups

The `ondemand_cpu`, `spot_cpu`, and GPU node groups run
[Bottlerocket](https://bottlerocket.dev/) rather than a general-purpose Linux AMI. Bottlerocket is
only the *node host OS* - the operating system EC2 runs to join the EC2 instance to the cluster
and run `containerd`. It has no bearing on what your Ray workloads themselves run: a Ray
container (Ubuntu-based or otherwise, including whatever image you pass via `image_uri`) runs as
a normal Kubernetes pod scheduled onto the node, the same way it would on any other EKS-optimized
AMI. Bottlerocket's node-level restrictions don't reach into your workload containers.

Two things are worth knowing about the node host OS itself if this is your first time with it:

- **It's container-only, on purpose.** There's no shell, package manager, or SSH access the way
  you'd get on Amazon Linux - Bottlerocket boots straight into a container runtime with a small,
  locked-down host OS. If you need to inspect a node directly, use its [admin
  container](https://github.com/bottlerocket-os/bottlerocket#admin-container) or SSM Session
  Manager, not `ssh`.
- **Storage is two volumes, not one.** Bottlerocket splits the OS (small, fixed, read-only-ish)
  from workload data (container images, ephemeral storage) onto separate EBS volumes. See
  `node_group_disk_size` in the variables table below - it sizes the *data* volume, not the OS
  volume, which is what you actually want for ML workloads with large container images.

The `default` (management) node group also runs Bottlerocket but keeps its unsized, small
default data volume - it runs on small instance types and is meant for the cluster's own
components, so it doesn't need the explicit sizing the workload node groups get.

Only x86_64 GPU instance types are covered today (`BOTTLEROCKET_x86_64_NVIDIA`). If you add an
ARM-based GPU instance type (e.g. `g5g`), you'll need `BOTTLEROCKET_ARM_64_NVIDIA` instead - this
example doesn't handle that automatically.

## Prerequisites

- Terraform >= 1.10
- AWS credentials with permission to create VPCs, EKS clusters, IAM roles, and S3 buckets
- Anyscale credentials - either:
  - `export ANYSCALE_CLI_TOKEN="your-token"`, or
  - `~/.anyscale/credentials.json` (same format `anyscale login` produces)

Unlike the AWS VM examples, you do **not** need `anyscale_org_id` or `anyscale_external_id`
here. Those exist to build an AWS IAM trust policy for VM clouds; K8S clouds authenticate
through the Anyscale Operator's IAM identity instead, which this example wires up for you via
`kubernetes_config.anyscale_operator_iam_identity`.

**Known limitation: Envoy Gateway chart pull.** This example installs [Envoy
Gateway](https://gateway.envoyproxy.io/) via Terraform's `helm_release` resource, but the
`terraform-provider-helm` v2.17.0 cannot pull Envoy Gateway's chart directly from its OCI
registry - it fails with `insufficient_scope: authorization failed`, even though the chart is
public and the standalone `helm` CLI pulls it fine on the same host. This is a real bug in the
provider's own OCI client (see
[hashicorp/terraform-provider-helm#1397](https://github.com/hashicorp/terraform-provider-helm/issues/1397)
for the same class of issue against a different registry), not something this example's
configuration can route around - there's no credential to configure for an anonymous public
pull. Work around it with one manual pre-step, once per chart version:

```bash
helm pull oci://docker.io/envoyproxy/gateway-helm --version 1.8.2 -d examples/aws-eks-basic/.charts
```

If you skip this, `terraform plan`/`apply` fails fast with a clear message telling you to run
the command above, rather than a cryptic OCI error partway through applying.

(Pinned to `1.8.2`, the latest stable at time of writing - newer than the `v1.7.0` [Anyscale's own
Gateway setup guide](https://docs.anyscale.com/clouds/kubernetes/gateway-envoy) references, since
that guide predates this chart version. Re-verify against Envoy Gateway's own [release
notes](https://github.com/envoyproxy/gateway/releases) before bumping it here.)

## Running the example

Bringing this example up to a fully workload-capable cloud is **two `terraform apply`s**, not
one. This is a deliberate, loudly-documented two-phase design, not a silent "just run it twice"
gotcha: `kubernetes_manifest` resolves the target Kubernetes CRD against the *live cluster* at
**plan time**, so a single apply can't both install Envoy Gateway's CRDs and create a Gateway
object that depends on them - the CRD isn't registered yet when the same apply's plan step needs
to resolve it. This is a documented limitation of the Kubernetes provider itself (see
`gateway_operator.tf`), not a bug in this example.

```bash
cd examples/aws-eks-basic

# One-time prerequisite - see "Known limitation" above.
helm pull oci://docker.io/envoyproxy/gateway-helm --version 1.8.2 -d .charts

terraform init

# First apply: creates the EKS cluster, registers the Anyscale cloud, and
# installs Envoy Gateway's CRDs + controller. install_gateway_resources stays
# at its default (false).
terraform plan
terraform apply

# Second apply: flip install_gateway_resources to true (in terraform.tfvars,
# or -var install_gateway_resources=true) to create the Gateway objects and
# install the Anyscale Operator, now that the CRDs exist.
terraform apply -var install_gateway_resources=true
```

Or use the repo's Makefile wrapper, which pulls the chart if it is missing, runs both applies with
a unique `cloud_name` suffix, checks that the plan is empty before and after re-importing the
cloud, destroys, and confirms the cloud is gone, with a cleanup trap if any step fails:

```bash
make test-aws-eks-basic
```

Expect the full first apply (cluster + all node groups + Envoy Gateway) to take **15-25
minutes**, and plan on roughly **112 resources** being created; the second apply (Gateway objects
+ Operator) is fast, typically under a minute. Real AWS costs apply for as long as resources stay
up: the EKS control plane bills hourly, and the `default` node group runs 2x `t3.medium` on
demand out of the box. The CPU and GPU node groups all default to `desired_size = 0`, so you
won't pay for that capacity until something scales them up.

If you only need one half of the cycle (for example, debugging a failed apply without
re-destroying working resources), use the paired targets directly with a shared `SUFFIX`:

```bash
make apply-aws-eks-basic SUFFIX=dev1
# ... inspect, iterate ...
make destroy-aws-eks-basic SUFFIX=dev1
```

## Key variables

| Variable | Description | Default |
|----------|-------------|---------|
| `aws_region` | AWS region for all resources | `us-east-2` |
| `eks_cluster_name` | Name for the EKS cluster (and prefix for related resource names) | `anyscale-eks-public` |
| `eks_cluster_version` | Kubernetes version | `1.36` |
| `gpu_instance_types` | Map of GPU node group definitions to generate; see [`gpu_instances.tfvars.example`](./gpu_instances.tfvars.example) for more types (L4, L40S, A100, H100) | `{ T4 = ... }` |
| `node_group_disk_size` | Size in GB of the Bottlerocket *data* volume (`/dev/xvdb`) on `ondemand_cpu`, `spot_cpu`, and GPU node groups - not the OS volume. See "Bottlerocket node groups" above | `500` |
| `enable_efs` | Create a shared EFS filesystem | `false` |
| `cloud_name` | Name of the Anyscale cloud to create | `tf-aws-eks-test` |
| `anyscale_s3_force_destroy` | Allow `terraform destroy` to delete a non-empty S3 bucket | `true` |
| `install_gateway_resources` | Set `true` on a **second** `terraform apply` to install the Gateway + Anyscale Operator. See "Running the example" below | `false` |

`anyscale_s3_force_destroy` defaults to `true` here for test convenience - flip it to `false`
before pointing this example at a bucket that will hold real data you care about.

## Outputs

| Output | Description |
|--------|-------------|
| `cloud_id` | ID of the created Anyscale cloud |
| `cloud_name` | Name of the created Anyscale cloud |
| `cloud_resource_id` | The registered cloud's resource ID (wired automatically into the Operator's helm values - see "Running the example") |
| `eks_cluster_name` | Name of the EKS cluster |
| `gateway_address` | The Envoy Gateway's external load balancer address. Null until the second apply (`install_gateway_resources = true`) has run |

## Troubleshooting

**Nodes stuck in `NotReady`, Anyscale Operator never schedules, apply otherwise "succeeded"** -
the `vpc-cni` addon is missing or not ordered `before_compute`. This example ships it correctly;
if you see this, check `kubectl get nodes` and `kubectl get pods -n kube-system` directly, since
`terraform plan`/`apply` will not warn you about it.

**`kubernetes_config.anyscale_operator_iam_identity` is null or empty in the plan** - this reads
`aws_iam_role.anyscale_operator.arn` (see `anyscale_operator_iam.tf`), which only resolves once
Terraform has created that role. If you're applying with `-target` or the apply partially failed, make
sure `aws_iam_role.anyscale_operator` applied successfully before this value is expected to be
populated.

**`InsufficientInstanceCapacity` or vCPU limit errors on GPU node groups** - most AWS accounts
start with a very low (often zero) service quota for `g4dn`/`g5`/`p4d`/`p5` instance families.
Request a quota increase for the relevant "Running On-Demand P/G instances" quota in the AWS
console before scaling a GPU node group above `desired_size = 0`.

**Nodes fail to join, or Ray/container images silently run out of disk space** - on a
Bottlerocket node group, check that `block_device_mappings` targets `/dev/xvdb` (the data
volume) with `volume_size = var.node_group_disk_size`, not `/dev/xvda` (the small, fixed OS
volume) and not a plain `disk_size` argument, which only ever resizes the OS volume on
Bottlerocket.

**Destroy leaves an EFS or S3 bucket behind** - check `enable_efs` and
`anyscale_s3_force_destroy`; a non-empty bucket with `force_destroy = false` will fail
`terraform destroy` rather than silently delete your data.

**Second apply fails on a Helm/OCI error instead of the chart-missing message** - you already ran
`helm pull` but pointed it at the wrong directory, or pulled a different chart version than
`1.8.2`. `gateway_operator.tf`'s `local.envoy_gateway_chart_path` expects exactly
`.charts/gateway-helm-1.8.2.tgz` under this example's directory - no `v` prefix, even though the
OCI tag you pulled was `v1.8.2`; that's just what `helm pull` names the file.

**Gateway never reaches `Programmed`, or the load balancer stays `<pending>`** - confirm you
didn't change the EnvoyProxy's Service annotations away from
`service.beta.kubernetes.io/aws-load-balancer-type: nlb`. The AWS Load Balancer Controller value,
`external`, is deliberately not used here - this example doesn't install that controller, so
`external` leaves the Service with no address, forever, with no error.

**HTTPS listener stuck at `ResolvedRefs: False` after the Operator installs** - the Operator
creates a TLS Secret named after the cloud's resource ID with underscores swapped for dashes
(`anyscale-<dashed-id>-certificate`); the Gateway's `certificateRefs` must reference that same
dashed form, not the raw underscored `cloud_resource_id`. Both forms are load-bearing in
different places - see the comments in `gateway_operator.tf`.

## See also

- [Create a Kubernetes cloud guide](../../docs/guides/create-a-kubernetes-cloud.md) - a narrated, step-by-step walkthrough of this same example
- [gcp-gke-basic](../gcp-gke-basic/) - the multi-resource cloud pattern equivalent for GCP/GKE
- [Cloud resource documentation](../../docs/resources/cloud.md)
- [terraform-aws-modules/eks](https://registry.terraform.io/modules/terraform-aws-modules/eks/aws/latest) - upstream module docs
- [Anyscale Gateway (Envoy) setup](https://docs.anyscale.com/clouds/kubernetes/gateway-envoy) - the manual/CLI equivalent of what this example automates
- [Anyscale documentation](https://docs.anyscale.com/)
