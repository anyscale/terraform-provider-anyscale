package provider

// Descriptions shared by anyscale_cloud and anyscale_cloud_resource. Each pair of
// attributes carries identical behavior, so one constant keeps the two from drifting.

const cloudSubnetsFileStorageGuideLink = "[Subnets and file storage](../guides/cloud-resources.md#subnets-and-file-storage)"

const cloudSubnetIDsToAZDescriptionHead = "Map of subnet ID to availability zone, for example `{\"subnet-123\" = \"us-east-2a\"}`. " +
	"Preferred over `subnet_ids` when both are set. Unlike `subnet_ids`, it can change after creation, " +
	"and apply reverts a change made outside Terraform."

const cloudSubnetIDsToAZDescriptionTail = " VM compute only: rejected on a Kubernetes cloud, whose networking comes from " +
	"`kubernetes_config.zones`. See " + cloudSubnetsFileStorageGuideLink + "."

const cloudFileStorageDescription = "File storage settings (EFS, Filestore and similar). If omitted, Anyscale uses the object " +
	"storage bucket for shared storage. On GCP, Filestore is optional, is not created by default, and must be in " +
	"the cloud's VPC region. Imported automatically when Anyscale reports one. See the " +
	"[Anyscale shared storage documentation](https://docs.anyscale.com/storage/shared)."

// cloudFileStorageCannotCombine states the shared-storage exclusivity rule once for every
// attribute it covers. others lists the attributes it cannot be combined with; several means
// "any of them".
func cloudFileStorageCannotCombine(others string, several bool) string {
	which := "either of them"
	if several {
		which = "any of them"
	}
	return "Cannot be combined with " + others + "; a configuration that sets this attribute with " + which +
		" is rejected at plan time, before anything is created or changed."
}

const cloudFileStorageKubernetesPair = "`persistent_volume_claim` or `csi_ephemeral_volume_driver`"

var cloudFileStorageMountPathDescription = "GCP Filestore and Azure/generic NFS only; AWS rejects it. " +
	"On GCP with `mount_targets` unset, Anyscale fills in the share name. " +
	"Terraform keeps the create or import value. " +
	cloudFileStorageCannotCombine(cloudFileStorageKubernetesPair, false) + " See " + cloudSubnetsFileStorageGuideLink + "."

var cloudFileStorageMountTargetsDescription = "NFS mount addresses, each with an optional zone. " +
	"Follows `file_storage_id` when unset; set it only to pin an address. " +
	"Terraform keeps the create or import value. " +
	cloudFileStorageCannotCombine(cloudFileStorageKubernetesPair, false) + " See " + cloudSubnetsFileStorageGuideLink + "."

var cloudFileStorageIDDescription = "The file storage ID (EFS ID, Filestore name, etc.). " +
	cloudFileStorageCannotCombine(cloudFileStorageKubernetesPair, false)

var cloudFileStoragePVCDescription = "Name of a Kubernetes PersistentVolumeClaim to mount for shared storage (Kubernetes cloud resources only). " +
	cloudFileStorageCannotCombine("`csi_ephemeral_volume_driver`, `file_storage_id`, `mount_path` or `mount_targets`", true)

var cloudFileStorageCSIDescription = "CSI driver name for an ephemeral inline volume to use for shared storage (Kubernetes cloud resources only). " +
	cloudFileStorageCannotCombine("`persistent_volume_claim`, `file_storage_id`, `mount_path` or `mount_targets`", true)

// Descriptions shared by anyscale_cloud and anyscale_cloud_resource for the blocks
// and attributes both resources carry.

const cloudAzureTenantIDDescription = "The Azure tenant ID (maps to the Anyscale API's AzureConfig.tenant_id, and the CLI's `--azure-tenant-id`)."
const cloudBucketNameDescription = "The bucket name (e.g., my-bucket for S3, gs://my-bucket for GCP). Updated in place. A bare name and its scheme-prefixed form (s3://, gs://) are treated as the same bucket for plan purposes, so a bucket written with either form imports without a diff."
const cloudControlplaneIAMRoleARNDescription = "IAM role ARN for Anyscale control plane (cross-account access). See the [Anyscale AWS IAM documentation](https://docs.anyscale.com/iam/aws) for the trust policy and permissions this role needs."
const cloudDataplaneIAMRoleARNDescription = "IAM role ARN for Anyscale data plane (cluster nodes). See the [Anyscale AWS IAM documentation](https://docs.anyscale.com/iam/aws) for the trust policy and permissions this role needs."
const cloudDataplaneInstanceProfileARNDescription = "IAM instance profile ARN attached to Ray cluster nodes. Defaults to the instance profile with the same name as `dataplane_iam_role_arn` when unset - set this explicitly only if your IAM tooling generates a profile name that differs from the role name."
const cloudFirewallPolicyNamesDescription = "List of firewall policy names."
const cloudGCPProjectIDDescription = "The GCP project ID."
const cloudHostProjectIDDescription = "The host project ID for shared VPCs (optional)."
const cloudKubernetesConfigDescription = "Kubernetes-specific configuration. Required when compute_stack is K8S. See the [Anyscale Kubernetes documentation](https://docs.anyscale.com/clouds/kubernetes) for cluster requirements and how these fields map to the Anyscale Operator installation."
const cloudKubernetesZonesDescription = "List of availability zones for the Kubernetes cluster."
const cloudMemoryDBClusterARNDescription = "MemoryDB cluster ARN. On VM clouds, derived from `memorydb_cluster_name` when unset and recorded at create; the API does not return it at import, so import leaves it null, and setting the name only plans no change on a VM import. On Kubernetes clouds, set it with `memorydb_cluster_name` and `memorydb_cluster_endpoint`: the API rejects a name without them, and import does not recover `aws_config`. On VM clouds, set it only to pin a value. See the [Anyscale head node fault tolerance documentation](https://docs.anyscale.com/administration/resource-management/head-node-fault-tolerance) for cluster requirements."
const cloudMemoryDBClusterEndpointDescription = "MemoryDB cluster endpoint address, formatted as `<name>.<random>.clustercfg.memorydb.<region>.amazonaws.com:6379`. Requires TLS: use a `rediss://` prefix. On VM clouds, derived from `memorydb_cluster_name` when unset and recorded at create, like `memorydb_cluster_arn`; the API does not return it at import, so import leaves it null, and setting the name only plans no change on a VM import. On Kubernetes clouds, set it with `memorydb_cluster_name` and `memorydb_cluster_arn`: the API rejects a name without them, and import does not recover `aws_config`. On VM clouds, set it only to pin a value. Conflicts with `kubernetes_config.redis_endpoint` (Anyscale rejects more than one GCS fault-tolerance store per cloud). See the [Anyscale head node fault tolerance documentation](https://docs.anyscale.com/administration/resource-management/head-node-fault-tolerance) for cluster requirements."
const cloudMemoryDBClusterNameDescription = "MemoryDB cluster name for Ray GCS fault tolerance. On VM clouds, the control-plane role needs `memorydb:DescribeClusters` so Anyscale can look up the cluster's ARN and endpoint from the name. On Kubernetes clouds, also set `memorydb_cluster_arn` and `memorydb_cluster_endpoint`: the API rejects a name without them, and import does not recover `aws_config`. See the [Anyscale head node fault tolerance documentation](https://docs.anyscale.com/administration/resource-management/head-node-fault-tolerance) for cluster requirements."
const cloudMemorystoreInstanceNameDescription = "Memorystore instance name for Ray GCS fault tolerance."
const cloudMountTargetIPDescription = "The IP address or DNS name of the mount target."
const cloudMountTargetZoneDescription = "The zone of the mount target (optional)."
const cloudObjectStorageDescription = "Object storage configuration (S3, GCS, Azure Blob, or S3-compatible). Recovered automatically when importing an existing cloud/resource, whenever the live resource actually has one configured. See the Anyscale documentation for bucket setup: [S3](https://docs.anyscale.com/storage/s3) for AWS, [GCS](https://docs.anyscale.com/storage/gcs) for GCP, [Azure Blob/ADLS](https://docs.anyscale.com/clouds/azure/storage) for Azure."
const cloudOperatorIAMIdentityDescription = "AWS EKS: the ARN of an IAM role whose trust policy allows `pods.eks.amazonaws.com`; a node group's role will not work, and a wrong role fails at runtime, not at plan. See [Anyscale EKS IAM](https://docs.anyscale.com/iam/eks) and [Step 3 of the EKS guide](../guides/create-a-kubernetes-cloud.md#step-3-give-the-operator-its-own-iam-identity). GCP GKE: a service account email. Azure AKS: the managed identity's principal ID, not its client ID."
const cloudRedisEndpointDescription = "Endpoint of a Redis service reachable from the data plane (e.g. `redis.ray-system.svc.cluster.local:6379`). Used for Ray GCS fault tolerance. Conflicts with `aws_config.memorydb_cluster_endpoint` and `gcp_config.memorystore_endpoint` - Anyscale rejects more than one GCS fault-tolerance backing store on the same cloud."
const cloudS3EndpointDescription = "Custom S3-compatible endpoint (for MinIO, etc.). Updated in place; removing it clears it in Anyscale."
const cloudSecurityGroupIDsDescription = "List of security group IDs for Anyscale resources. Missing the required rules causes the cluster to fail silently rather than erroring at plan or apply time - Anyscale needs at minimum an inbound rule for port 443 and a self-referencing rule allowing all traffic."
const cloudSubnetIDsDescription = "Subnet IDs, compared as a set: reordering is not a change. Changing which subnets it contains is rejected at plan time, so rewrite the new ones as `subnet_ids_to_az` (it wins when both are set). See [Subnets and file storage](../guides/cloud-resources.md#subnets-and-file-storage). VM compute only: a Kubernetes cloud takes its networking from `kubernetes_config.zones`. VPC membership and capacity are not checked."
const cloudSubnetNamesDescription = "List of subnet names within the VPC for Anyscale resources. VM compute only: GKE networking comes from `kubernetes_config.zones`, so setting this on a Kubernetes cloud is rejected at plan time. More than one subnet is supported; Anyscale spreads instances across them."
const cloudVPCIDDescription = "The VPC ID where Anyscale resources will be deployed. Updates in place only together with a subnet change (the subnets must live in the new VPC); changing it without one, or removing it, is rejected at plan time."
const cloudVPCNetworkNameDescription = "The VPC network name."
