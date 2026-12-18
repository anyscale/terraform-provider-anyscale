# Terraform provider for Anyscale - examples

Example configurations for the Anyscale Terraform provider. The generated reference for every
resource and data source is under [`docs/`](../docs/).

## Prerequisites and run steps

Every example needs:

- Terraform 1.10 or later.
- Anyscale credentials: set `ANYSCALE_CLI_TOKEN`, or have `~/.anyscale/credentials.json` in the
  format `anyscale login` writes.
- Cloud provider credentials for the cloud the example creates (AWS, GCP or Azure). Each
  example's README says what it needs.

Variables with no default must be supplied. Copy the example's `terraform.tfvars.example` to
`terraform.tfvars` (gitignored) and edit it, or pass values with `-var` or `TF_VAR_*`.

From the example's directory, run:

```bash
cd examples/<example>
terraform init
terraform plan
terraform apply
```

`terraform destroy` removes what the apply created. Run it yourself: the repo's sweeper reaches
only Anyscale-side resources, never the cloud provider infrastructure.

Where an example's README names a `make test-<example>` target, the wrapper applies with a unique
`cloud_name` suffix, checks that a second plan is empty, destroys, and checks that the cloud is
gone, with a cleanup trap on failure. It still needs your own variables.

The examples with paired targets are `aws-vm-basic`, `aws-vm` (under `full`), `gcp-vm-basic`,
`gcp-vm` (under `full`), `aws-eks-basic` and `gcp-gke-basic`. Use the target names their READMEs
give with a shared `SUFFIX` to run one half of the cycle:

```bash
make apply-<example> SUFFIX=dev1
make destroy-<example> SUFFIX=dev1
```

Each example's README lists its required variables, any extra Makefile overrides, cost notes and
troubleshooting.

## Available examples

### Cloud resources

| Example | What it does |
|---|---|
| [`aws-vm-basic`](./aws-vm-basic/) | Minimal AWS VM cloud, all-in-one pattern: fresh VPC, IAM roles and S3 bucket via the cloud foundation module, no EFS or MemoryDB. |
| [`aws-vm`](./aws-vm/) | Full AWS VM cloud, multi-resource pattern, with EFS and MemoryDB toggles. |
| [`aws-vm-basic-resource`](./aws-vm-basic-resource/) | Minimal AWS VM cloud, multi-resource pattern: an empty cloud plus one `anyscale_cloud_resource`. |
| [`gcp-vm-basic`](./gcp-vm-basic/) | Minimal GCP VM cloud, all-in-one, with no Filestore or Memorystore. |
| [`gcp-vm`](./gcp-vm/) | Full GCP VM cloud, multi-resource pattern, with Filestore and Memorystore toggles. |

### Kubernetes

| Example | What it does |
|---|---|
| [`aws-eks-basic`](./aws-eks-basic/) | AWS EKS cloud, all-in-one: creates a VPC, IAM roles and an EKS cluster, then installs Envoy Gateway and the Anyscale Operator. |
| [`gcp-gke-basic`](./gcp-gke-basic/) | GCP GKE cloud, multi-resource: an empty cloud plus an `anyscale_cloud_resource` with a `kubernetes_config`. |
| [`azure-aks-basic`](./azure-aks-basic/) | Azure AKS cloud, all-in-one. Validated, but not applied in this provider's test environment. |

### Advanced

| Example | What it does |
|---|---|
| [`kitchen-sink`](./kitchen-sink/) | Most resource and data source types in one applyable configuration, including two cloud resources on one VPC and EKS cluster. |
| [`container-image-compute-config`](./container-image-compute-config/) | Build a container image and a compute config side by side, and use `name_version` as the job or service identifier. |

### Guides

| Example | What it does |
|---|---|
| [`guides/rbac-access-patterns`](./guides/rbac-access-patterns/) | Runnable configurations for common role-binding access needs; the [RBAC guide](../docs/guides/rbac.md) explains them. |

### Data sources

Each data source has its own example under [`data-sources/`](./data-sources/). The reference for
every data source is in [`docs/data-sources/`](../docs/data-sources/).

### Resource examples

| Example | What it does |
|---|---|
| [`resources/anyscale_cloud`](./resources/anyscale_cloud/) | Minimal `anyscale_cloud` configuration. |
| [`resources/anyscale_cloud_access`](./resources/anyscale_cloud_access/) | Minimal `anyscale_cloud_access` configuration. |
| [`resources/anyscale_cloud_iam_mapping`](./resources/anyscale_cloud_iam_mapping/) | Minimal `anyscale_cloud_iam_mapping` configuration. |
| [`resources/anyscale_cloud_resource`](./resources/anyscale_cloud_resource/) | Minimal `anyscale_cloud_resource` configuration. |
| [`resources/anyscale_compute_config`](./resources/anyscale_compute_config/) | Minimal `anyscale_compute_config` configuration. |
| [`resources/anyscale_container_image_build`](./resources/anyscale_container_image_build/) | Build a container image from a Containerfile. |
| [`resources/anyscale_container_image_registry`](./resources/anyscale_container_image_registry/) | Register an existing container image. |
| [`resources/anyscale_iam_organization_invitation`](./resources/anyscale_iam_organization_invitation/) | Invite a new member to the organization. |
| [`resources/anyscale_iam_organization_user`](./resources/anyscale_iam_organization_user/) | Adopt an existing organization member; no import required. |
| [`resources/anyscale_iam_role_binding`](./resources/anyscale_iam_role_binding/) | Own every direct role binding on one scope. |
| [`resources/anyscale_iam_role_grant`](./resources/anyscale_iam_role_grant/) | Grant one role to one user group or user on one scope. |
| [`resources/anyscale_iam_user_group`](./resources/anyscale_iam_user_group/) | Create a user group. |
| [`resources/anyscale_iam_user_group_members`](./resources/anyscale_iam_user_group_members/) | Set a user group's complete member list. |
| [`resources/anyscale_organization_default_cloud`](./resources/anyscale_organization_default_cloud/) | Set the organization's default cloud. |
| [`resources/anyscale_organization_user_role`](./resources/anyscale_organization_user_role/) | Set one member's organization role and deny roles (unconverted organizations). |
| [`resources/anyscale_project`](./resources/anyscale_project/) | Minimal `anyscale_project` configuration. |
| [`resources/anyscale_runtime_env_package`](./resources/anyscale_runtime_env_package/) | Upload a runtime environment package. |
| [`resources/anyscale_scheduler_config`](./resources/anyscale_scheduler_config/) | Minimal `anyscale_scheduler_config` configuration. |
| [`resources/anyscale_service`](./resources/anyscale_service/) | Minimal `anyscale_service` configuration. |
| [`resources/anyscale_system_cluster`](./resources/anyscale_system_cluster/) | Minimal `anyscale_system_cluster` configuration. |
| [`resources/anyscale_warm_pool`](./resources/anyscale_warm_pool/) | Minimal `anyscale_warm_pool` configuration. |
| [`resources/organization_user_workflow`](./resources/organization_user_workflow/) | Walkthrough: invite, wait for acceptance, import, then manage an organization member. |
| [`resources/role_binding_workflow`](./resources/role_binding_workflow/) | Step-by-step role bindings walkthrough, one file per step; `make test-role-binding-workflow`. |
| [`resources/scheduler_config_composition`](./resources/scheduler_config_composition/) | Split a scheduler config across purpose-named files. |

### Ephemeral resources

| Example | What it does |
|---|---|
| [`ephemeral-resources/anyscale_service_credentials`](./ephemeral-resources/anyscale_service_credentials/) | Read a running service's credentials without writing them to state. |

### Provider configuration

| Example | What it does |
|---|---|
| [`provider`](./provider/) | Basic provider configuration. |

## Example comparison

| Example | Cloud Provider | Compute Stack | Pattern | Infrastructure Creation |
|---------|---------------|---------------|---------|------------------------|
| `aws-vm-basic` | AWS | VM | All-in-one | Creates via modules |
| `aws-vm` | AWS | VM | Multi-Resource | Creates via modules |
| `aws-vm-basic-resource` | AWS | VM | Multi-Resource | Creates via modules |
| `gcp-vm-basic` | GCP | VM | All-in-one | Creates via modules |
| `gcp-vm` | GCP | VM | Multi-Resource | Creates via modules |
| `aws-eks-basic` | AWS | K8S | All-in-one | Creates via modules |
| `gcp-gke-basic` | GCP | K8S | Multi-Resource | Creates via modules |
| `azure-aks-basic` | Azure | K8S | All-in-one | Creates via modules |
| `kitchen-sink` | AWS | Mixed (VM + K8S) | Mixed (Multi-Resource + All-in-one) | Creates via modules |

## Common variables

Most examples use these variables:

| Variable | Description | Example |
|----------|-------------|---------|
| `cloud_name` | Name for the Anyscale cloud | `"my-terraform-cloud"` |
| `anyscale_external_id` | External ID for IAM; must start with your organization ID | `"org_abc123xyz-ext"` |
| `aws_region` / `gcp_region` / `azure_location` | Cloud provider region (the name differs by cloud; check the example's `variables.tf`) | `"us-east-2"` (AWS) or `"us-central1"` (GCP) |

## Support

- Check the example's own directory for its README.
- Refer to the [main provider README](../README.md).
- Review the [Anyscale documentation](https://docs.anyscale.com/).

## Contributing

To add a new example:

1. Create a new subdirectory under `examples/`.
2. Include at minimum `main.tf` (or resource-specific `.tf` files), `variables.tf`, `outputs.tf`
   and `versions.tf`.
3. Add a `README.md` with its required variables and run steps.
4. Name it `*-basic` for simple examples, or a descriptive name for a specific use case.
