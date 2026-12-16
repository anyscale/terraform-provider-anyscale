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
	which := "both"
	if several {
		which = "any of them"
	}
	return "Cannot be combined with " + others + "; a configuration that sets " + which +
		" is rejected at plan time, before anything is created or changed."
}

const cloudFileStorageKubernetesPair = "`persistent_volume_claim` or `csi_ephemeral_volume_driver`"

var cloudFileStorageMountPathDescription = "GCP Filestore and Azure or generic NFS only; AWS rejects it. " +
	"On GCP with `mount_targets` unset, Anyscale uses the file share name. " +
	"Terraform keeps the create or import value. " +
	cloudFileStorageCannotCombine(cloudFileStorageKubernetesPair, false) + " See " + cloudSubnetsFileStorageGuideLink + "."

var cloudFileStorageMountTargetsDescription = "NFS mount addresses, each with an optional zone. " +
	"Derived from `file_storage_id` when unset and re-derived when it changes; set it only to pin an address. " +
	"Terraform keeps the create or import value. " +
	cloudFileStorageCannotCombine(cloudFileStorageKubernetesPair, false) + " See " + cloudSubnetsFileStorageGuideLink + "."

var cloudFileStorageIDDescription = "The file storage ID (EFS ID, Filestore name, etc.). " +
	cloudFileStorageCannotCombine(cloudFileStorageKubernetesPair, false)

var cloudFileStoragePVCDescription = "Name of a Kubernetes PersistentVolumeClaim to mount for shared storage (Kubernetes cloud resources only). " +
	cloudFileStorageCannotCombine("`csi_ephemeral_volume_driver`, `file_storage_id`, `mount_path` or `mount_targets`", true)

var cloudFileStorageCSIDescription = "CSI driver name for an ephemeral inline volume to use for shared storage (Kubernetes cloud resources only). " +
	cloudFileStorageCannotCombine("`persistent_volume_claim`, `file_storage_id`, `mount_path` or `mount_targets`", true)
