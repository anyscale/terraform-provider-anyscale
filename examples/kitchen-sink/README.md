# Kitchen sink example

A representative subset of this provider's resources and data sources, wired together into one
comprehensive, multi-cloud configuration. [What it covers and what it leaves out](#what-is-included-gated-and-excluded)
is listed below. It includes multiple resource deployments on one cloud as one piece of a larger
build. Use the other, smaller examples in this directory for a focused look at any one piece.

> [!WARNING]
> **This is not a "-basic" example.** Building fresh via modules means this apply creates a real
> VPC and a real EKS cluster, not just Anyscale-side resources. Expect a noticeably longer apply
> (the EKS cluster alone can take 15-20+ minutes to become ready) and real AWS spend for as long as
> the infrastructure exists. Read the whole "Before you apply" section below before running this.

## What this creates

**Shared infrastructure (built once, fed into everything below):** one AWS VPC, one S3 bucket, and
one EKS cluster, built via the same module pattern as [aws-eks-basic](../aws-eks-basic/) - in
`infra_aws.tf` and `infra_eks.tf`. Both Anyscale Clouds and all three cloud resources point at this
one set of infrastructure; nothing here provisions a second VPC, bucket, or cluster.

IAM roles are the one exception: Cloud A's VM leg and Cloud B each get their own IAM role module
call rather than sharing one. Not a missed optimization - Anyscale requires each cloud's
`external_id` to be unique within your organization, so two clouds can't present the identical value. Both role sets
derive their `external_id` from the same `var.anyscale_external_id` you set once (it must start with your
Organization ID, e.g. `org_abc123xyz-kitchen-sink`; the AWS IAM module rejects anything else at plan time), suffixed `-a`
and `-b` internally, so you still only supply one value. These are cheap, fast IAM resources
(seconds, not the VPC/EKS/S3 layer's minutes), so splitting them doesn't undercut "one shared VPC."
Cloud A's EKS leg is unaffected either way - `kubernetes_config` has no `external_id` field at all;
that path authenticates via in-cluster pod identity, not a cross-account assume-role.

**Two Anyscale Clouds, three resource deployments:**

| Resource | What it does here |
| --- | --- |
| `anyscale_cloud` (Cloud A) | Empty cloud, BYOC/multi-resource cloud pattern, `compute_stack` omitted on the parent |
| `anyscale_cloud_resource` (`a_vm`) | A VM compute stack attached to Cloud A, on the shared VPC. Created first, which is what makes it the primary/default deployment - Anyscale makes whichever resource lands first the primary, and you can't set it directly. |
| `anyscale_cloud_resource` (`a_eks`) | A K8S (EKS) compute stack attached to the *same* Cloud A, on the *same* shared VPC - this is the multiple-resources-on-one-cloud and mixed-compute-stack coverage in one place. `depends_on` the VM resource so it's created second and never mistaken for the primary. |
| `anyscale_cloud` (Cloud B) | A second, independent cloud - all-in-one VM pattern (`aws_config` embedded directly), also on the shared VPC |

See the [Cloud Resources guide](../../docs/guides/cloud-resources.md#multiple-resource-deployments-on-one-cloud)
for the cardinality rules Cloud A's two resources rely on (BYOC-only, per-cloud-unique `name`,
no "adopt" on a collision).

**Three compute configs - `anyscale_compute_config`, one per targeting style:**

| Compute config | Targets | Demonstrates |
| --- | --- | --- |
| `cc_a_default` | Cloud A, no `cloud_resource` set | The default: lands on Cloud A's primary (VM) deployment |
| `cc_a_eks` | Cloud A, `cloud_resource = anyscale_cloud_resource.a_eks.name` | Targeting a *specific*, non-primary deployment by name - the hook that makes multiple resource deployments actually usable |
| `cc_b` | Cloud B | An ordinary single-resource cloud, for contrast |

Every one of these lists `worker_nodes` explicitly - omitting it launches zero workers rather than
falling back to a sane default; see the [Compute Config guide](../../docs/guides/compute-config.md).

**Container images, projects, and org resources:**

| Resource | What it does here |
| --- | --- |
| `anyscale_container_image_build` | A training image built from an inline Containerfile |
| `anyscale_container_image_registry` | A base image registered from a public registry |
| `anyscale_project.a` | A project scoped to Cloud A |
| `anyscale_project.b` | A project scoped to Cloud B |
| `anyscale_iam_organization_invitation` | **Opt-in.** Zero instances unless you set `var.invite_email`; see below |
| `anyscale_iam_organization_user` | **Opt-in.** Zero instances unless you set `var.org_user_email`; see below |

`anyscale_iam_organization_user` manages a member's membership, not their role (with
`enable_role_binding`, `anyscale_iam_role_grant` grants that member a role). Set `org_user_email` to an existing member to adopt them;
an address that is not a member yet is sent a real invitation. Destroy never removes a member
(it cancels a still-pending invitation). See
[`organization_user_workflow`](../resources/organization_user_workflow/main.tf) for the full
invite -> wait -> adopt -> manage lifecycle.

**Data sources** (`data_sources.tf`): most read back what the resources above just created - the
singular lookups one record, the plural ones the whole set. `anyscale_user` and
`anyscale_organization` are different: they take no arguments and read the identity and
organization your token authenticates as (see the
[`anyscale_organization` data source docs](../../docs/data-sources/organization.md) for why those
two attributes live there and not on every resource). The data sources that only appear once you
set a gate are listed under [What is included, gated, and excluded](#what-is-included-gated-and-excluded).

`anyscale_projects` filtered to Cloud A will show **2** projects, not 1 - Anyscale creates a
`default` project for every new cloud, in addition to `project.a`. Not a bug and not
something this data source got wrong; if you're counting projects per cloud elsewhere, expect that
implicit extra one.

`anyscale_services` (filtered to `anyscale_project.b`) and `anyscale_service` read back the
`anyscale_service.hello` this example creates, so both always apply.

## What is included, gated, and excluded

**Included.** Every resource in [What this creates](#what-this-creates) that is not marked opt-in
applies by default; on top of those, the extras below also apply:

- `anyscale_runtime_env_package` packages `./app`, and `anyscale_service` runs it as a Ray Serve
  hello-world on the built image. Apply waits for `RUNNING`; destroy terminates the service.
- `anyscale_cloud_iam_mapping` maps jobs and services to Cloud B's own node role (a no-op at runtime).
- `anyscale_warm_pool` on Cloud A's VM deployment keeps idle worker hosts for reuse, and
  `cc_a_default`'s worker group names it in `warm_pool`. Nothing is pre-warmed, and `cc_a_default`
  never launches, so the pool holds no hosts and adds no spend.
- Data source `anyscale_cloud_iam_mapping`; `anyscale_system_cluster` is gated (below).

**Gated (zero instances unless you set the variable):**

| Variable | Enables | Needs |
| --- | --- | --- |
| `enable_system_cluster` | `anyscale_system_cluster` (Cloud B) and its data source | Nothing extra. Destroying the cloud terminates the System Cluster; destroying only `anyscale_system_cluster` does not stop it |
| `read_scheduler_config` | Data source `anyscale_scheduler_config` | An organization with the Scheduler enabled that has applied a config; the read fails otherwise |
| `invite_email` | `anyscale_iam_organization_invitation` | An address you own or control - it receives a real invitation |
| `org_user_email` | `anyscale_iam_organization_user`, and its data source's `.member` lookup. That data source's `.self` lookup is ungated - it always reads the identity running Terraform | An existing member's email (a non-member gets a real invitation) |
| `enable_user_groups` | `anyscale_iam_user_group`, `anyscale_iam_user_group_members`, and the `anyscale_iam_user_group` / `anyscale_iam_user_groups` data sources | User groups enabled for your org (org-wide objects behind a feature flag). `user_group_member_emails` sets the membership, and each email must be an accepted org member |
| `enable_role_binding` | `anyscale_iam_role_grant` (the group on Cloud B and on its project; `org_user_email`'s member on that project, when set), `anyscale_iam_role_binding` (every binding on Cloud A's project), and the `anyscale_iam_role` / `anyscale_iam_role_binding` data sources | `enable_user_groups`, and an org on role bindings (converted); orgs not yet converted answer `409`. `org_user_email` must not be the identity running Terraform, which cannot grant itself a role |

For a step-by-step introduction to the role-binding types `enable_role_binding` turns on, see
[`role_binding_workflow`](../resources/role_binding_workflow/).

**Excluded (never declared here):**

- `anyscale_scheduler_config` resource (its data source is gated above) - an org-wide singleton
  with no delete; destroy cannot undo it.
- `anyscale_organization_default_cloud` - an org-wide setting the API cannot clear.
- `anyscale_cloud_access`, `anyscale_organization_user_role`, and `anyscale_cloud.auto_add_user` - the
  deprecated access resources and attributes.
- Ephemeral `anyscale_service_credentials` - an example teaches, it does not test: an apply-time check
  would need `curl` in a copied config and fail until the service is ready. Terraform itself never
  writes an ephemeral resource's values to state or plan, and its acceptance tests check that the
  returned token is correct and authenticates against a real service; see
  [its own example](../ephemeral-resources/anyscale_service_credentials/).

## Before you apply

1. **Real AWS cost and apply time.** Like every scenario example in this directory, this one builds
   its own infrastructure from scratch rather than assuming you already have some to point at - but
   it does more of it than any single "-basic" example: a shared VPC plus both a VM leg and an EKS
   cluster for Cloud A, and a second VM leg for Cloud B, all via the same modules
   [aws-eks-basic](../aws-eks-basic/) uses. Budget real time (EKS cluster creation alone is commonly
   15-20+ minutes) and real AWS spend for as long as you leave it up.
   `make test-kitchen-sink` runs the full cycle as a test (unique `name_prefix`, empty-plan and
   import checks, destroy, and a cleanup trap if a step fails). Run by hand, it is a plain
   `terraform apply`/`terraform destroy`: this repo's sweeper only reaches Anyscale-side
   resources, never your AWS account, so an abandoned apply leaves a real VPC and EKS cluster
   billing. Track your own state and tear it down when you're done.
2. **This creates two real clouds, two projects, three compute configs, two container images, and a
   running Ray Serve service** in your Anyscale org, plus the AWS infrastructure above.
3. **The real invitation email is opt-in, not automatic.** Leave `invite_email` unset (the
   default) and `anyscale_iam_organization_invitation` applies zero instances. Set it to an address you
   own or control if you want to exercise that resource - it will receive a real invitation.
4. **Org-wide pieces are opt-in.** `org_user_email`, `enable_user_groups`, `user_group_member_emails`
   and `enable_role_binding` (see [the gated table](#what-is-included-gated-and-excluded)) default to
   off. User groups and role bindings are org-wide objects; set them only in an org you can change.
5. **Re-applying against the same org**: every name is derived from `var.name_prefix` (default
   `kitchen-sink`) and is stable across reapplies - nothing timestamp-based. Either
   `terraform destroy` between runs or change `name_prefix` to avoid the `409` collision the
   [Cloud Resources guide](../../docs/guides/cloud-resources.md#multiple-resource-deployments-on-one-cloud)
   describes for a duplicate `anyscale_cloud_resource` name on the same cloud.
6. **Already have your own VPC and EKS cluster?** The module wiring lives entirely in
   `infra_aws.tf` and `infra_eks.tf`, feeding the `anyscale_*` resources through a small number of
   outputs (VPC/subnet/security-group IDs, IAM role ARNs, the EKS operator identity and zones).
   Swap those two files for variables holding your existing infrastructure's IDs and the rest of
   the configuration is unaffected - though no example in this repo demonstrates that swap today
   (every example here, including [aws-vm-basic](../aws-vm-basic/) and
   [gcp-gke-basic](../gcp-gke-basic/), builds its infrastructure fresh via modules). This is a
   structural note, not a second maintained code path.

## Known limitations this example runs into

- **A first apply may need one retry for Cloud A's project and default compute config.**
  `anyscale_project.a` and `anyscale_compute_config.cc_a_default` are both scoped to Cloud A, and
  if Terraform schedules their creation only moments after Cloud A itself, they can fail with a
  bare `403 Permission denied` - a permission-propagation lag in Anyscale right after a cloud is created,
  not anything wrong with your configuration. Re-running `terraform apply` with no changes
  resolves it; a second `terraform plan` afterward shows no diff. This isn't specific to
  `cc_a_default` or `project.a` by name - it's a timing race tied to *how soon* a cloud-scoped
  resource is created after its parent cloud, so it can in principle land on any resource attached
  to a just-created cloud, not only the ones named here. If a retry doesn't resolve it, that's a
  different, more persistent case worth reporting rather than retrying indefinitely.
- **Replacing the EKS resource can return an `HTTP 500` error.** A destroy-then-recreate of `a_eks`
  (any change to a `RequiresReplace` attribute) can fail on the re-attach step - a known issue in
  Anyscale, specific to the AWS + multi-resource + K8S combination this example uses. Initial creation is unaffected,
  and it's under investigation upstream; it is not a bug in this provider. See the
  [Cloud Resources guide](../../docs/guides/cloud-resources.md) for the full note.
- **This proves attachment and configuration, not a running workload.** `infra_eks.tf`'s node
  group is sized for cluster system components, not Ray workloads, and confirming that the
  Anyscale Operator is installed and actually running one is a distinct validation step, still in
  progress upstream. `cc_a_eks` demonstrates a `cloud_resource`-scoped compute config resolving and
  applying cleanly against the EKS deployment - treat that as the extent of what's verified here,
  not already a known-good story, if you extend this example to submit real workloads.

## The one Terraform gotcha this example exists to show

The singular data sources below that look up a resource this configuration created - for example
`anyscale_cloud.lookup_a` and `anyscale_compute_config.lookup` - do it **by referencing that
resource's own attribute**, such as `name = anyscale_cloud.a.name`, not by repeating the same
literal string in both places. That attribute reference is what gives Terraform a dependency edge:
it defers the data source read until after the resource exists. Hardcode the same name in both
blocks instead and there's no such edge - on a first apply, Terraform is free to read the data
source before the resource is created, and the lookup 404s. The same rule is why `cc_a_eks`
references `anyscale_cloud_resource.a_eks.name` instead of a literal string for `cloud_resource`:
without that reference, Terraform has no reason to wait for `a_eks` to exist first. See the comment
at the top of `data_sources.tf` for the list-lookup equivalent (`depends_on`, since there's no
attribute to reference).

## Usage

```bash
cp terraform.tfvars.example terraform.tfvars
# edit terraform.tfvars with your own AWS account details

terraform plan
terraform apply
```

## See also

- [Kitchen Sink tour guide](../../docs/guides/kitchen-sink-tour.md) - a curated tour of this example, condensed from this README
- [Cloud Resources guide](../../docs/guides/cloud-resources.md)
- [Compute Config guide](../../docs/guides/compute-config.md)
- [Container Images guide](../../docs/guides/container-images.md)
- [aws-eks-basic](../aws-eks-basic/) - the module wiring this example's shared VPC/EKS cluster is
  based on, in isolation
- [`organization_user_workflow`](../resources/organization_user_workflow/main.tf) - the invite/
  import lifecycle for `anyscale_iam_organization_user`
- Any `examples/resources/anyscale_*` or `examples/data-sources/anyscale_*` directory for a
  minimal, single-resource look at one schema in isolation
