---
page_title: "Cloud Resources: Provider Support, Naming, and Known Limitations"
subcategory: "Concepts & Reference"
description: |-
  Cloud provider support, naming differences between the Cloud resources and data sources, and known limitations.
---

# Cloud resources: provider support, naming, and known limitations

How the Cloud resources ([`anyscale_cloud`](../resources/cloud.md), [`anyscale_cloud_resource`](../resources/cloud_resource.md)) and data sources ([`anyscale_cloud`](../data-sources/cloud.md), [`anyscale_clouds`](../data-sources/clouds.md)) behave in practice: supported providers and compute stacks, renaming, deleting, importing, multiple resources per cloud, deprecated attributes and known gaps.

New to Anyscale clouds? Start with the [Create a VM Cloud](./create-a-vm-cloud.md) walkthrough; come back here for specifics.

## Supported cloud providers

**AWS** and **GCP** support both VM and Kubernetes (EKS and GKE) compute stacks. **Azure** supports Kubernetes only. Setting `cloud_provider = "AZURE"` (directly, via `azure_config`, or by auto-detection) with any `compute_stack` other than `"K8S"`, including the default when it is omitted, fails at plan time. `cloud_provider = "GENERIC"` is not supported for any compute stack and fails the same way.

`azure_config` takes a single field, `tenant_id`. AKS setup creates no VNet or subnet resources, and authentication is workload-identity federation through `kubernetes_config.anyscale_operator_iam_identity`, using the managed identity's **principal ID** (the client ID belongs only in the Operator's own `values.yaml`). Azure object storage uses `abfss://<container>@<account>.dfs.core.windows.net`; pass the complete URI in `object_storage.bucket_name`, since the provider adds or removes no scheme for Azure. A bucket name that does not start with `abfss://` fails at plan time.

Kubernetes (`compute_stack = "K8S"`) works on AWS, GCP and Azure in either of two patterns:

- **All-in-one:** an `anyscale_cloud` with an embedded `kubernetes_config` block.
- **Multi-resource:** an empty `anyscale_cloud` plus a separate `anyscale_cloud_resource`, both with `compute_stack = "K8S"`.

See the [Anyscale Kubernetes documentation](https://docs.anyscale.com/clouds/kubernetes) for cluster requirements and how `kubernetes_config` maps to the Anyscale Operator (the in-cluster component that connects the cluster to Anyscale) installation.

How far each platform has been tested:

- **EKS:** cloud creation, and the full Envoy Gateway plus Anyscale Operator install in the [`aws-eks-basic`](https://github.com/anyscale/terraform-provider-anyscale/tree/main/examples/aws-eks-basic) example, have been run end to end against a real cluster, including a clean second plan and a clean destroy.
- **GKE:** cloud creation is confirmed against the real API. The Operator install in [`gcp-gke-basic`](https://github.com/anyscale/terraform-provider-anyscale/tree/main/examples/gcp-gke-basic) has not had the same end-to-end validation, so treat it as still being verified.
- **AKS:** tested only against mocks, with no real-subscription coverage. Try [`azure-aks-basic`](https://github.com/anyscale/terraform-provider-anyscale/tree/main/examples/azure-aks-basic) in your own subscription before relying on it.

In the multi-resource pattern, the parent `anyscale_cloud` records whether the cloud is Kubernetes when it is created and never changes it. A parent whose primary resource will be `K8S` needs `compute_stack = "K8S"` from the start; without it the cloud stays non-Kubernetes, which breaks Kubernetes-specific handling such as its services' DNS names. The provider refuses to add a `K8S` resource to such a parent at apply time, so the resource is never created; the plan shows no error. This check applies only while the parent has no resources other than machine pools. If one apply creates both a `VM` and a `K8S` resource, the `K8S` one can be refused because the `VM` one does not exist yet; apply again.

An all-in-one `anyscale_cloud` (one with `aws_config`, `gcp_config`, `azure_config` or `kubernetes_config`) is checked before any cloud is created. It needs `compute_stack`, a `region` (inferred only from `aws_config.subnet_ids_to_az`, so set it explicitly otherwise), and the blocks its provider and compute stack require. A gap fails at plan time when the values are known, otherwise at the start of apply, and either way leaves no cloud behind. The checks are skipped when a cloud with the same `name` already exists, since apply adopts it; a plan that would otherwise fail looks the name up to find out, and fails with the lookup error if the listing fails.

### A cloud registered as non-Kubernetes

If the `anyscale_cloud` data source shows `is_k8s = false` for a cloud that runs Kubernetes, set `compute_stack = "K8S"` on the `anyscale_cloud` and run `terraform apply -replace=anyscale_cloud.<name>`. This deletes and recreates the cloud and its cloud resources, with new IDs. Setting `compute_stack` without `-replace` changes nothing: the cloud's `compute_stack` already reports `K8S`. A VM cloud needs no such step; omit `compute_stack` or set it to `"VM"`, and it reports `is_k8s = false`, which is expected.

## Renaming a cloud

`anyscale_cloud.name` cannot change after creation; Anyscale has no rename endpoint. Changing it fails at plan time ("Cloud Name Is Immutable") instead of updating or replacing. The provider does not mark `name` as requiring replacement, because that would destroy a live cloud on `apply` with no chance to review it. To rename, destroy and recreate the cloud deliberately.

`auto_add_user`, `lineage_tracking_enabled` and `aggregated_logs_enabled` update in place, each through its own API call made only when its value changes. The System Cluster is managed by [`anyscale_system_cluster`](../resources/system_cluster.md).

## Looking a cloud up by name

A cloud's `name` is unique among clouds that are not deleted, so a lookup matches at most one cloud. A `DELETING` cloud has not finished deleting and still holds its name.

Creating an `anyscale_cloud` whose `name` already exists adopts that cloud into state instead of making a duplicate, which is how an interrupted create recovers. A `DELETING` cloud is not adopted: create fails with a 409 saying the name is taken, until deletion finishes.

The `anyscale_cloud` data source and the `cloud_name` filter on the compute config, project and service data sources skip `DELETING` and `DELETED` clouds, so a name held only by a cloud that is shutting down reports no cloud found. A cloud in `CREATING` still matches.

## Kubernetes operator status

`anyscale_cloud_resource` has three read-only attributes reported by the Anyscale Operator running in the cluster: `operator_status`, `operator_version` and `reported_at`. All three are null for VM resources, and for a Kubernetes resource whose Operator has not reported in yet.

## Multiple resource deployments on one cloud

A cloud can have several `anyscale_cloud_resource`s, for example a second AWS region or a second compute stack. The [`kitchen-sink`](https://github.com/anyscale/terraform-provider-anyscale/tree/main/examples/kitchen-sink) example attaches both a VM and a K8S resource to one cloud.

- **Only registered (bring-your-own-cloud) clouds accept additional resources.** A cloud that Anyscale manages end to end rejects a second `anyscale_cloud_resource` at apply time with a `400`.
- **`name` is required and unique per cloud, not globally.** There is no default, so a missing `name` fails at plan time.
- **A duplicate `name` on the same cloud fails with the API's `409`:** `A cloud deployment with the name <name> already exists in this cloud.` The provider never adopts an existing resource. If you reached this page from that error, look for a duplicate `name` among the `anyscale_cloud_resource` blocks for the same `cloud_id`, including other `.tf` files and workspaces.
- **After state loss, use `terraform import`, not a re-apply.** If the state entry is lost while the resource still exists, `apply` sends the same `name` and hits the same `409`. See [Import](../resources/cloud_resource.md#import) for the `cloud_id:name` syntax.

## Naming differences between resources and data sources

- **Private networking:** `is_private_cloud` on `anyscale_cloud` describes the cloud as a whole; `is_private` on `anyscale_cloud_resource` describes that one resource. They are distinct attributes, not a typo. Both are self-asserted flags: setting either to `true` does not configure or verify any VPN or PrivateLink connectivity, which remains your responsibility.
- **Lineage tracking and log ingestion:** all three cloud surfaces use `lineage_tracking_enabled` and `aggregated_logs_enabled`.

## Deprecated and removed attributes

### Kubernetes fields sent to Anyscale

Only `anyscale_operator_iam_identity`, `zones` and `redis_endpoint` in `kubernetes_config` are sent to Anyscale.

### `is_k8s` on the `anyscale_cloud` and `anyscale_clouds` data sources

`is_k8s` exists on both data sources but not on the resources. It is the flag Anyscale stored when the cloud was created, and it can differ from `compute_stack`, which reports the stack of the cloud's primary resource: a Kubernetes cloud created by a provider version before 0.45.0 reports `compute_stack = "K8S"` but `is_k8s = false`. Use `compute_stack` for what a cloud runs, and `is_k8s` to check whether Anyscale registered it as Kubernetes. To correct a mismatch, see [A cloud registered as non-Kubernetes](#a-cloud-registered-as-non-kubernetes). On a cloud that declares its own `kubernetes_config`, `compute_stack` is already `K8S`, so `terraform apply -replace=anyscale_cloud.<name>` alone is enough.

## Credentials handling

The provider does not read `anyscale_cloud.credentials` back from Anyscale, and import does not recover it, so changes made outside Terraform never show as drift. Changing it in configuration replaces the cloud (see [Importing an existing cloud](#importing-an-existing-cloud) for the one exception). Neither data source exposes it. The attribute is marked sensitive, but treat the value (an AWS IAM role ARN, or a JSON blob for GCP) as sensitive in your own tooling too.

If you do not set `credentials`, the provider derives one: from `aws_config` or `gcp_config` for a VM cloud, or from `kubernetes_config.anyscale_operator_iam_identity` for a Kubernetes cloud on any provider. The Kubernetes value is valid but not used for authentication, which is the Operator's own workload identity.

If derivation finds nothing, the provider generates a placeholder so `apply` can succeed, and the cloud cannot provision real infrastructure. This happens when a VM cloud's config block omits the role or service-account field, or a Kubernetes cloud omits `anyscale_operator_iam_identity`. An all-in-one cloud warns ("Placeholder Credentials Generated"). The empty-cloud pattern does not warn, and the placeholder is not replaced when an `anyscale_cloud_resource` is attached, yet Anyscale uses the cloud's own credentials to create and tear down its service load balancers. On AWS, set `credentials` yourself (see [Split pattern](#split-pattern-an-empty-cloud-plus-a-cloud-resource)).

## Split pattern: an empty cloud plus a cloud resource

Set `cloud_provider`, `region` and `credentials` on the empty `anyscale_cloud` to match the `anyscale_cloud_resource` you attach. Left unset, the cloud is recorded as AWS in `us-east-1` with a placeholder role, and services on it fail to create their load balancer.

**AWS:** `credentials` is the control-plane role's ARN. The role does not exist yet when the cloud is created, so give the IAM module a fixed role name and build the ARN from it. Leave the external ID unset (it then defaults to the cloud ID); a custom `org_...` external ID needs the all-in-one pattern, because the empty cloud cannot record one. See `examples/aws-vm-basic-resource`.

**GCP:** `credentials` is a JSON object with `provider_id` (the workload identity provider), `project_id` and `service_account_email`, built from the Google module's outputs. Don't pass the cloud ID to the module (the cloud reads its outputs), and add `depends_on = [module...]` to the cloud so the module outlives it. See `examples/gcp-vm`.

## Deleting a cloud

Anyscale stops a cloud's clusters and tears down its load balancers with the cloud's control-plane role, so the role and its policy attachments must outlive the cloud. A role ARN reference orders only the role, not its policies, so instances and load balancers can be left running and block the VPC delete. Make the resource that registers the role (`anyscale_cloud` or `anyscale_cloud_resource`) `depends_on` the IAM module. If the module takes the empty cloud's ID (the AWS split pattern), the cloud cannot depend on it without a cycle, so put the `depends_on` on `anyscale_cloud_resource` only.

```terraform
resource "anyscale_cloud" "this" {
  # ...
  depends_on = [module.anyscale_iam_roles]
}
```

Deleting an `anyscale_cloud` first tries to detach its machine pools, then deletes the cloud. Detaching needs update permission on the cloud, so a destroy run by a principal that can manage machine pools but not update the cloud leaves the pools attached. If a detach fails, the delete still goes ahead and the apply warns (naming the pool, or saying the pools could not be listed). If the delete then fails because a pool is still attached, detach it with the Anyscale CLI or console and apply again.

For a cloud whose primary resource is an AWS or GCP VM, Anyscale first tears down the cloud's service load balancers, which takes several minutes. This runs when `anyscale_cloud` is destroyed or, in the split pattern, when the primary `anyscale_cloud_resource` is; `timeouts { delete }` (default `30m`) bounds each teardown. Once Anyscale accepts the first teardown request, the cloud is already `DELETING`, which cannot be undone; while it waits, the provider repeats the teardown request about every minute. If the teardown times out, run `terraform destroy` again, and raise `timeouts.delete` if it needs longer. If it fails with another error, fix what the error names first. Terminate any services and clusters still running in the cloud before the destroy: a running service keeps its load balancer up, and each repeat can interrupt a running service's traffic. Kubernetes primaries and clouds with no resource skip the teardown.

If the teardown times out because the control-plane role or its policies were already destroyed, neither a second destroy nor a longer timeout will help. Delete these resources yourself and check that they are gone. Then run `terraform state rm` on the cloud (in the split pattern, on the primary `anyscale_cloud_resource` and its `anyscale_cloud`), and `anyscale cloud delete --cloud-id <cloud ID>`:

- **AWS:** the cloud's load balancer, target groups and ACM certificate, all carrying the `anyscale-cloud-id` tag with the cloud ID (names are truncated, so don't rely on them).
- **GCP:** the cloud's firewall rule, forwarding rule, HTTP or HTTPS proxy, certificate map entry, certificate, certificate map, DNS authorization, URL map, `backend services`, health checks, and instance groups or network endpoint groups, in that order (every name includes the last five characters of the cloud ID in lowercase, and the default resources and certificate names also include the whole cloud ID in lowercase with underscores as hyphens; check each one belongs to this cloud before deleting it).

Anyscale can turn on deletion protection for a cloud it runs for you (its name starts with `anymgd-`). While it is on, removing a secondary resource, the primary's load-balancer teardown, and deleting the cloud are refused with a 409; Anyscale support turns protection off.

Destroying a primary `anyscale_cloud_resource` deletes its cloud. A change that would replace one fails at plan time; replace the cloud instead (`terraform apply -replace=anyscale_cloud.<name>`). Terraform cannot catch removing the block, renaming it without a `moved` block, `-replace` or taint on it, or `destroy -target`: each starts the teardown.

## Subnets and file storage

Subnets are compared as a set, so reordering them is never a change. Changing the set in `subnet_ids` is rejected at plan time, because Anyscale derives the zones itself and can pair them with the wrong subnets. Rewrite the new subnets as `subnet_ids_to_az`, which sets each subnet's zone and applies the change in place; it wins when both forms are set. A change made outside Terraform shows up as that plan-time error on `subnet_ids`, or as a diff on `subnet_ids_to_az` that apply reverts. Subnets are VM compute only (a Kubernetes cloud takes its networking from `kubernetes_config.zones`), and the provider does not check that they belong to the VPC or that the VPC has capacity.

File storage's `mount_path` and `mount_targets` are not read back from Anyscale after create or import, so Terraform keeps the value it had then. A later change to the live cloud's file storage shows up as a `terraform plan` warning rather than a diff. Applying a new value corrects it in place. If your configuration already equals the value Terraform holds there is nothing to apply, so re-import the cloud instead.

## Importing an existing cloud

`terraform import` on `anyscale_cloud` or `anyscale_cloud_resource` recovers the cloud's configuration blocks from the live resource, so the first plan after import does not try to replace a live cloud. Upgrading changes nothing for state you already manage, because only `terraform import` touches these blocks, never a regular plan or apply.

- A **VM** cloud or resource recovers `aws_config` or `gcp_config` (whichever matches its provider), plus `object_storage` and `file_storage` when the live resource has them. Azure has no VM variant.
- A **K8S** cloud or resource recovers `kubernetes_config` and `object_storage`, plus `file_storage` when the live resource has it.
- `aws_config`, `gcp_config` and `azure_config` are **never** recovered for a K8S cloud or resource, even if you configured one. Add them to your `.tf` after importing if you use them, and expect a replace on the next `apply`; there is no way around that for these blocks.

Import needs the cloud's resource listing, so `terraform import anyscale_cloud` fails if that request fails; retry it.

If the cloud's configuration lives in separate `anyscale_cloud_resource`s and the `anyscale_cloud` itself sets none of `aws_config`, `gcp_config` or `kubernetes_config`, import it as `cloud_id:empty`. Import then recovers none of those blocks and the plan is empty unless you set `credentials` (see below). Without `:empty`, the plan shows a one-time in-place update that removes the recovered blocks from state. Import each `anyscale_cloud_resource` separately.

Import does not recover `credentials`. If your configuration sets it, the first plan after import shows an in-place update with a "Value Recorded Without Replacement" warning. Applying records the value and sends nothing; the cloud is unchanged. Use `-replace` only if you want to recreate the cloud with new credentials. Omitting `credentials` plans clean. Changing `credentials` on a cloud created by this provider version or later still replaces it.

Import records whatever exists on the live cloud, not what your `.tf` declares. If a cloud's storage was auto-provisioned or configured outside Terraform and never written into your `.tf`, the next `plan` shows a one-time diff. That reviewable diff is intentional, preferable to a destructive replace. Import also recovers a bucket's `region` only when it differs from the cloud's own region, so a `.tf` that leaves `region` unset plans clean.

Details:

- **On AWS and GCP, `bucket_name` with and without its scheme (`s3://`, `gs://`) counts as the same value**, right after import and on any later plan, so a scheme-only difference never forces a diff or replacement. **Azure is different:** `abfss://...` has no bare form, so write the exact URI (see [Supported cloud providers](#supported-cloud-providers)).
- **`aws_config.subnet_ids` and `subnet_ids_to_az` describe the same subnets, and import records the map form.** A config that writes the list form against an imported cloud shows a one-time in-place update that records the list form. Changing which subnets exist is covered in [Subnets and file storage](#subnets-and-file-storage).
- **`aws_config.memorydb_cluster_arn`, `memorydb_cluster_endpoint` and `gcp_config.memorystore_endpoint`** are looked up by Anyscale from `memorydb_cluster_name` (AWS) or `memorystore_instance_name` (GCP) on **VM** clouds when unset, and Terraform records them at create. The API does not return them when listing, so import leaves them null; set only the name, so a VM import plans no change. An explicit value on a VM cloud then plans a replacement, which is blocked for a primary cloud resource; set one only to pin a value at create. On **Kubernetes** clouds, set the name together with its ARN and endpoint (GCP: the endpoint): the API refuses a name without them, and import does not recover `aws_config` or `gcp_config`.
- **`file_storage.mount_path` has a real value only on GCP, Azure and Generic.** On AWS it is null and import leaves it null. On GCP, if `mount_targets` is not also set, Anyscale looks the Filestore instance up and replaces whatever you configured with its file share name; import recovers that value. A `.tf` that leaves `mount_path` unset plans clean.
- **`file_storage.mount_targets` plans clean whether or not your configuration sets it.** A configuration that declares only `file_storage_id` adopts the recovered address. When you create a cloud through Terraform it is still a valid input (source it from your EFS or Filestore module, as the aws-vm and gcp-vm examples do), and an explicit value is compared against the real one as normal. It is a create-or-import snapshot; see [Subnets and file storage](#subnets-and-file-storage).
- **`compute_stack` comes from the cloud's attached primary resource,** falling back to the cloud-level field only when no resource can be listed. With exactly one resource, that resource is used even if nothing is flagged as the default. A cold import of a Kubernetes cloud registered outside Terraform (for example with the CLI) therefore never shows `compute_stack = "VM"`.
- **An `anyscale_cloud` created empty but with a resource already attached looks, to the API, like an all-in-one cloud,** so import recovers that resource's config into the cloud's own configuration. To get resource-level configuration into the right place, also import the `anyscale_cloud_resource`.

## Known gaps (not yet supported)

- **VPC peering** (`vpc_peering_ip_range`, `vpc_peering_target_project_id`, `vpc_peering_target_vpc_id`) is not exposed on any Cloud resource or data source.
- **External Kubernetes connectors** (the KubeRay-based connector configuration, including OIDC/JWKS settings) are not supported.
- **Informational platform fields** are not exposed: `external_id`, `availability_zones`, `cluster_management_stack_version`, and the infrastructure IDs Anyscale creates when provisioning a cloud (AWS CloudFormation stack ID; GCP Deployment Manager and Infrastructure Manager IDs).
- **`max_stopped_instances`** (an instance-reuse cap) is not exposed: only cloud creation accepts it and no endpoint updates it afterward, so it could be set once and never changed in place.
- **The Operator's individual health checks** (`check_results` in the API's `operator_status_details`) are not exposed; see [Kubernetes operator status](#kubernetes-operator-status) for what is.
