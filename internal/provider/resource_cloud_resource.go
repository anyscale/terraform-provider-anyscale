package provider

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/hashicorp/terraform-plugin-framework-timeouts/resource/timeouts"
	"github.com/hashicorp/terraform-plugin-framework-validators/listvalidator"
	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/booldefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/boolplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-framework/types/basetypes"
	"github.com/hashicorp/terraform-plugin-log/tflog"
)

// Ensure provider defined types fully satisfy framework interfaces.
var (
	_ resource.Resource                   = &CloudResourceResource{}
	_ resource.ResourceWithConfigure      = &CloudResourceResource{}
	_ resource.ResourceWithImportState    = &CloudResourceResource{}
	_ resource.ResourceWithValidateConfig = &CloudResourceResource{}
	_ resource.ResourceWithModifyPlan     = &CloudResourceResource{}
)

// statusDeprecationMessage documented status (removed at v1->v2, see
// resource_cloud_resource_upgrade.go) before its removal: it and
// operator_status were set from the same underlying value in
// readCloudResource; status was also always null for VM cloud resources,
// making operator_status the clearer name. Kept only for
// cloudResourceResourceSchemaV1's frozen historical schema, which must
// describe the real v1 schema byte-for-byte, DeprecationMessage included -
// no longer referenced by the live schema. cloud_resource only -
// anyscale_cloud/its data source's status/state fields are the distinct
// cloud lifecycle status, not an operator_status duplicate.
const statusDeprecationMessage = "Duplicates `operator_status` (identical value; always null for VM cloud resources). Will be removed in a future major release - use `operator_status` instead."

// NewCloudResourceResource returns a new cloud resource resource.
func NewCloudResourceResource() resource.Resource {
	return &CloudResourceResource{}
}

// CloudResourceResource defines the resource implementation.
type CloudResourceResource struct {
	client *Client
}

// CloudResourceResourceModel describes the resource data model.
type CloudResourceResourceModel struct {
	// Parent reference
	CloudID types.String `tfsdk:"cloud_id"`

	// Resource identity
	Name types.String `tfsdk:"name"`

	// Compute configuration
	CloudProvider types.String `tfsdk:"cloud_provider"`
	ComputeStack  types.String `tfsdk:"compute_stack"`
	Region        types.String `tfsdk:"region"`
	IsPrivate     types.Bool   `tfsdk:"is_private"`

	// Provider-specific configurations (nested)
	AWSConfig        types.Object `tfsdk:"aws_config"`
	GCPConfig        types.Object `tfsdk:"gcp_config"`
	AzureConfig      types.Object `tfsdk:"azure_config"`
	KubernetesConfig types.Object `tfsdk:"kubernetes_config"`

	// Storage configurations
	ObjectStorage types.Object `tfsdk:"object_storage"`
	FileStorage   types.Object `tfsdk:"file_storage"`

	// Computed fields
	CloudResourceID types.String `tfsdk:"cloud_resource_id"`
	OperatorStatus  types.String `tfsdk:"operator_status"`
	OperatorVersion types.String `tfsdk:"operator_version"`
	ReportedAt      types.String `tfsdk:"reported_at"`
	IsDefault       types.Bool   `tfsdk:"is_default"`

	// Internal
	ID types.String `tfsdk:"id"`

	Timeouts timeouts.Value `tfsdk:"timeouts"`
}

// AWSConfigModel represents AWS-specific configuration.
type AWSConfigModel struct {
	VPCID                    types.String `tfsdk:"vpc_id"`
	SubnetIDs                types.List   `tfsdk:"subnet_ids"`
	SubnetIDsToAZ            types.Map    `tfsdk:"subnet_ids_to_az"`
	SecurityGroupIDs         types.List   `tfsdk:"security_group_ids"`
	ControlplaneIAMRoleARN   types.String `tfsdk:"controlplane_iam_role_arn"`
	DataplaneIAMRoleARN      types.String `tfsdk:"dataplane_iam_role_arn"`
	ClusterInstanceProfileID types.String `tfsdk:"cluster_instance_profile_id"`
	ExternalID               types.String `tfsdk:"external_id"`
	MemoryDBClusterName      types.String `tfsdk:"memorydb_cluster_name"`
	MemoryDBClusterARN       types.String `tfsdk:"memorydb_cluster_arn"`
	MemoryDBClusterEndpoint  types.String `tfsdk:"memorydb_cluster_endpoint"`
}

// GCPConfigModel represents GCP-specific configuration.
type GCPConfigModel struct {
	ProjectID                       types.String `tfsdk:"project_id"`
	HostProjectID                   types.String `tfsdk:"host_project_id"`
	ProviderName                    types.String `tfsdk:"provider_name"`
	VPCName                         types.String `tfsdk:"vpc_name"`
	SubnetNames                     types.List   `tfsdk:"subnet_names"`
	ControlplaneServiceAccountEmail types.String `tfsdk:"controlplane_service_account_email"`
	DataplaneServiceAccountEmail    types.String `tfsdk:"dataplane_service_account_email"`
	FirewallPolicyNames             types.List   `tfsdk:"firewall_policy_names"`
	MemorystoreInstanceName         types.String `tfsdk:"memorystore_instance_name"`
	MemorystoreEndpoint             types.String `tfsdk:"memorystore_endpoint"`
}

// KubernetesConfigModel represents Kubernetes-specific configuration.
type KubernetesConfigModel struct {
	AnyscaleOperatorIAMIdentity types.String `tfsdk:"anyscale_operator_iam_identity"`
	Zones                       types.List   `tfsdk:"zones"`
	RedisEndpoint               types.String `tfsdk:"redis_endpoint"`
}

// ObjectStorageModel represents object storage configuration.
type ObjectStorageModel struct {
	BucketName types.String `tfsdk:"bucket_name"`
	Region     types.String `tfsdk:"region"`
	Endpoint   types.String `tfsdk:"endpoint"`
}

// FileStorageModel represents file storage configuration.
type FileStorageModel struct {
	FileStorageID            types.String `tfsdk:"file_storage_id"`
	MountPath                types.String `tfsdk:"mount_path"`
	PersistentVolumeClaim    types.String `tfsdk:"persistent_volume_claim"`
	CSIEphemeralVolumeDriver types.String `tfsdk:"csi_ephemeral_volume_driver"`
	MountTargets             types.List   `tfsdk:"mount_targets"`
}

// MountTargetModel represents a mount target.
type MountTargetModel struct {
	Address types.String `tfsdk:"address"`
	Zone    types.String `tfsdk:"zone"`
}

// Metadata returns the resource type name.
func (r *CloudResourceResource) Metadata(ctx context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_cloud_resource"
}

// Schema defines the resource schema.
func (r *CloudResourceResource) Schema(ctx context.Context, req resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		// v1: mount_targets converted from a block to a list-of-objects
		// attribute, and the 5 inert kubernetes_config bookkeeping fields
		// were removed - see resource_cloud_resource_upgrade.go's v0->v1
		// UpgradeState.
		// v2: status removed (duplicated operator_status; see
		// statusDeprecationMessage) - see the same file's v1->v2 UpgradeState.
		Version:             2,
		MarkdownDescription: "Manages an Anyscale Cloud Resource deployment, which attaches infrastructure configuration to an existing Anyscale Cloud. A cloud's primary resource cannot be replaced: a change that would replace it fails at plan time. On an AWS or GCP VM cloud, destroying the primary resource, which includes removing its block or renaming it without a `moved` block, tears down the cloud's service load balancers and marks the cloud `DELETING`, which cannot be undone. A deletion-protected hosted cloud (`anymgd-`) refuses resource removal with a 409. See [Deleting a cloud](../guides/cloud-resources.md#deleting-a-cloud).",

		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "Composite identifier in format cloud_id:name",
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
				},
			},

			// ─── Parent Reference ─────────────────────────────────
			"cloud_id": schema.StringAttribute{
				Required:            true,
				MarkdownDescription: "The cloud ID to attach this resource to. To reference a cloud by name instead of by id, look it up with the [`anyscale_cloud` data source](../data-sources/cloud.md) (`cloud_id = data.anyscale_cloud.example.id`).",
				PlanModifiers: []planmodifier.String{
					guardPrimaryString(stringplanmodifier.RequiresReplace()),
				},
			},

			// ─── Resource Identity ────────────────────────────────
			"name": schema.StringAttribute{
				Required:            true,
				MarkdownDescription: "The name of the cloud resource. Must be a non-empty string, distinct among resources on the same cloud. Part of the resource's identity - used in the `cloud_id:name` import ID - so changing it requires replacing the resource. If Terraform state is lost, re-applying does not recover the existing resource: a configuration with the same name fails with a duplicate-name error. Use `terraform import` to recover state instead.",
				PlanModifiers: []planmodifier.String{
					guardPrimaryString(stringplanmodifier.RequiresReplace()),
				},
				Validators: []validator.String{
					stringvalidator.LengthAtLeast(1),
				},
			},

			// ─── Compute Configuration ────────────────────────────
			"cloud_provider": schema.StringAttribute{
				Optional:            true,
				Computed:            true,
				MarkdownDescription: "Cloud provider: AWS, GCP, or AZURE. Required for K8S compute_stack when aws_config/gcp_config/azure_config is not provided. Inferred from aws_config/gcp_config/azure_config if not specified. AWS and GCP support both VM and K8S compute stacks; AZURE supports K8S only (AKS) - Anyscale does not support Azure VM clouds, and setting azure_config with any other compute_stack is a plan-time error. GENERIC is not yet supported by this provider.",
				PlanModifiers: []planmodifier.String{
					guardPrimaryString(stringplanmodifier.RequiresReplace()),
					stringplanmodifier.UseStateForUnknown(),
				},
			},

			"compute_stack": schema.StringAttribute{
				Optional:            true,
				Computed:            true,
				MarkdownDescription: "Compute stack type: VM or K8S. When omitted, this reflects the compute stack of the cloud's primary resource as reported by the API (typically VM).",
				PlanModifiers: []planmodifier.String{
					guardPrimaryString(stringplanmodifier.RequiresReplace()),
					stringplanmodifier.UseStateForUnknown(),
				},
				Validators: []validator.String{
					stringvalidator.OneOf("VM", "K8S"),
				},
			},

			"region": schema.StringAttribute{
				Optional:            true,
				Computed:            true,
				MarkdownDescription: "The region for this cloud resource. Inferred from the cloud/provider configuration when not specified. For AWS, Anyscale does not support the China or GovCloud partitions.",
				PlanModifiers: []planmodifier.String{
					guardPrimaryString(stringplanmodifier.RequiresReplace()),
					stringplanmodifier.UseStateForUnknown(),
				},
			},

			"is_private": schema.BoolAttribute{
				Optional:            true,
				Computed:            true,
				Default:             booldefault.StaticBool(false),
				MarkdownDescription: "Whether to register this specific resource deployment as private - the same concept as `is_private_cloud` on the `anyscale_cloud` resource (see its schema description for the full explanation of what \"private\" does and does not mean), scoped to this one resource rather than the cloud as a whole. This is a self-asserted flag: setting `true` does not itself verify, configure, or provision any VPN or PrivateLink connectivity - arranging that separately remains your own responsibility. Changing this value after creation requires replacement.",
				PlanModifiers: []planmodifier.Bool{
					guardPrimaryBool(boolplanmodifier.RequiresReplace()),
				},
			},

			// ─── Computed Fields ──────────────────────────────────
			"cloud_resource_id": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "The unique cloud resource ID assigned by Anyscale when this resource deployment was registered. This is what you pass to the Anyscale operator during installation for a K8S cloud (as `global.cloudDeploymentId` in the operator's Helm values, despite the key's name - the value is this resource id). `anyscale_cloud`'s own `cloud_resource_id` attribute exposes the same populated identifier for the all-in-one pattern. Stable for the life of this resource deployment - it does not move out of band between applies.",
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
				},
			},

			"operator_status": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "The status of the Anyscale Operator (Kubernetes cloud resources only; null for VM).",
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
				},
			},

			"operator_version": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "The version of the Anyscale Operator that last reported status (Kubernetes cloud resources only; null for VM, or if the operator has not yet reported).",
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
				},
			},

			"reported_at": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "Timestamp when the Anyscale Operator last reported status (Kubernetes cloud resources only; null for VM, or if the operator has not yet reported).",
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
				},
			},

			"is_default": schema.BoolAttribute{
				Computed:            true,
				MarkdownDescription: "Whether this is the default resource for the cloud.",
				PlanModifiers: []planmodifier.Bool{
					boolplanmodifier.UseStateForUnknown(),
				},
			},
		},

		Blocks: map[string]schema.Block{
			// ─── AWS Configuration ────────────────────────────────
			"aws_config": schema.SingleNestedBlock{
				MarkdownDescription: "AWS-specific configuration. See the [Anyscale AWS cloud configuration documentation](https://docs.anyscale.com/clouds/aws/configure) for the full set of resources Anyscale expects (VPC, subnets, IAM roles, security groups) and how they map to the fields below.",
				Attributes: map[string]schema.Attribute{
					"vpc_id": schema.StringAttribute{
						Optional:            true,
						MarkdownDescription: "The VPC ID where Anyscale resources will be deployed. Updates in place only together with a subnet change (the subnets must live in the new VPC); changing it without one, or removing it, is rejected at plan time.",
					},
					"subnet_ids": schema.ListAttribute{
						ElementType:         types.StringType,
						Optional:            true,
						MarkdownDescription: "List of subnet IDs, compared as a set: reordering alone is never a change; changing which subnets it contains is rejected at plan time because Anyscale derives the zones itself and can pair them with the wrong subnets - change subnets in place by rewriting them as `subnet_ids_to_az` (it wins when both are set). A subnet change made outside Terraform also surfaces as this error. VPC membership and capacity are not verified by the provider. VM compute only: rejected on a Kubernetes cloud, whose networking comes from `kubernetes_config.zones`.",
						PlanModifiers: []planmodifier.List{
							awsSubnetIDsPlanModifier{},
						},
					},
					"subnet_ids_to_az": schema.MapAttribute{
						ElementType:         types.StringType,
						Optional:            true,
						MarkdownDescription: "Map of subnet ID to availability zone (e.g., {\"subnet-123\": \"us-east-2a\"}). Preferred over `subnet_ids` and used instead of it when both are set. The only subnet form that can change after creation: a change applies in place with each subnet paired to the zone named here, and apply reverts a subnet change made outside Terraform. VPC membership and capacity are not verified by the provider. VM compute only: rejected on a Kubernetes cloud, whose networking comes from `kubernetes_config.zones`.",
					},
					"security_group_ids": schema.ListAttribute{
						ElementType:         types.StringType,
						Optional:            true,
						MarkdownDescription: "List of security group IDs for Anyscale resources. Missing the required rules causes the cluster to fail silently rather than erroring at plan or apply time - Anyscale needs at minimum an inbound rule for port 443 and a self-referencing rule allowing all traffic.",
					},
					"controlplane_iam_role_arn": schema.StringAttribute{
						Optional:            true,
						MarkdownDescription: "IAM role ARN for Anyscale control plane (cross-account access). See the [Anyscale AWS IAM documentation](https://docs.anyscale.com/iam/aws) for the trust policy and permissions this role needs.",
						PlanModifiers: []planmodifier.String{
							guardPrimaryString(stringplanmodifier.RequiresReplace()),
						},
					},
					"dataplane_iam_role_arn": schema.StringAttribute{
						Optional:            true,
						MarkdownDescription: "IAM role ARN for Anyscale data plane (cluster nodes). See the [Anyscale AWS IAM documentation](https://docs.anyscale.com/iam/aws) for the trust policy and permissions this role needs.",
					},
					"cluster_instance_profile_id": schema.StringAttribute{
						Optional:            true,
						MarkdownDescription: "IAM instance profile ARN attached to Ray cluster nodes. Defaults to the instance profile with the same name as `dataplane_iam_role_arn` when unset - set this explicitly only if your IAM tooling generates a profile name that differs from the role name.",
					},
					"external_id": schema.StringAttribute{
						Optional:            true,
						MarkdownDescription: "External ID Anyscale passes when assuming the control-plane role for this resource; it must match the role's trust policy. Anyscale external IDs start with your organization ID (e.g. `org_1234567890abcdef-1234567890abcdef`). The cloud-level external ID, which services use, is set by `anyscale_cloud`'s `aws_config.external_id`. See the [Anyscale AWS IAM documentation](https://docs.anyscale.com/iam/aws) for the full trust policy.",
						PlanModifiers: []planmodifier.String{
							guardPrimaryString(stringplanmodifier.RequiresReplace()),
						},
					},
					"memorydb_cluster_name": schema.StringAttribute{
						Optional:            true,
						MarkdownDescription: "MemoryDB cluster name for Ray GCS fault tolerance. See the [Anyscale head node fault tolerance documentation](https://docs.anyscale.com/administration/resource-management/head-node-fault-tolerance) for cluster requirements.",
						PlanModifiers: []planmodifier.String{
							guardPrimaryString(stringplanmodifier.RequiresReplace()),
						},
					},
					"memorydb_cluster_arn": schema.StringAttribute{
						Optional:            true,
						Computed:            true,
						MarkdownDescription: "MemoryDB cluster ARN. Derived from `memorydb_cluster_name` when unset (recorded at create, recovered at import); set it only to pin a value. See the [Anyscale head node fault tolerance documentation](https://docs.anyscale.com/administration/resource-management/head-node-fault-tolerance) for cluster requirements.",
						PlanModifiers: []planmodifier.String{
							stringplanmodifier.UseStateForUnknown(),
							guardPrimaryString(stringplanmodifier.RequiresReplace()),
						},
					},
					"memorydb_cluster_endpoint": schema.StringAttribute{
						Optional:            true,
						Computed:            true,
						MarkdownDescription: "MemoryDB cluster endpoint address, formatted as `<name>.<random>.clustercfg.memorydb.<region>.amazonaws.com:6379`. Requires TLS: use a `rediss://` prefix. Derived from `memorydb_cluster_name` when unset, like `memorydb_cluster_arn`; set it only to pin a value. Conflicts with `kubernetes_config.redis_endpoint` (the backend rejects more than one GCS fault-tolerance store per cloud). See the [Anyscale head node fault tolerance documentation](https://docs.anyscale.com/administration/resource-management/head-node-fault-tolerance) for cluster requirements.",
						PlanModifiers: []planmodifier.String{
							stringplanmodifier.UseStateForUnknown(),
							guardPrimaryString(stringplanmodifier.RequiresReplace()),
						},
					},
				},
			},

			// ─── GCP Configuration ────────────────────────────────
			"gcp_config": schema.SingleNestedBlock{
				MarkdownDescription: "GCP-specific configuration. See the [Anyscale GCP cloud configuration documentation](https://docs.anyscale.com/clouds/gcp/configure) for the full set of resources Anyscale expects (VPC, subnets, service accounts, firewall policies) and how they map to the fields below.",
				Attributes: map[string]schema.Attribute{
					"project_id": schema.StringAttribute{
						Optional:            true,
						MarkdownDescription: "The GCP project ID.",
						PlanModifiers: []planmodifier.String{
							guardPrimaryString(stringplanmodifier.RequiresReplace()),
						},
					},
					"host_project_id": schema.StringAttribute{
						Optional:            true,
						MarkdownDescription: "The host project ID for shared VPCs (optional).",
						PlanModifiers: []planmodifier.String{
							guardPrimaryString(stringplanmodifier.RequiresReplace()),
						},
					},
					"provider_name": schema.StringAttribute{
						Optional:            true,
						MarkdownDescription: "Workload Identity Federation provider name.",
						PlanModifiers: []planmodifier.String{
							guardPrimaryString(stringplanmodifier.RequiresReplace()),
						},
					},
					"vpc_name": schema.StringAttribute{
						Optional:            true,
						MarkdownDescription: "The VPC network name.",
						PlanModifiers: []planmodifier.String{
							guardPrimaryString(stringplanmodifier.RequiresReplace()),
						},
					},
					"subnet_names": schema.ListAttribute{
						ElementType:         types.StringType,
						Optional:            true,
						MarkdownDescription: "List of subnet names within the VPC for Anyscale resources. VM compute only: GKE networking comes from `kubernetes_config.zones`, so setting this on a Kubernetes cloud is rejected at plan time. More than one subnet is supported; Anyscale spreads instances across them.",
					},
					"controlplane_service_account_email": schema.StringAttribute{
						Optional:            true,
						MarkdownDescription: "Service account email for Anyscale control plane. See the [Anyscale Google Cloud IAM documentation](https://docs.anyscale.com/iam/google-cloud) for the roles this service account needs.",
						PlanModifiers: []planmodifier.String{
							guardPrimaryString(stringplanmodifier.RequiresReplace()),
						},
					},
					"dataplane_service_account_email": schema.StringAttribute{
						Optional:            true,
						MarkdownDescription: "Service account email for Ray cluster nodes. See the [Anyscale Google Cloud IAM documentation](https://docs.anyscale.com/iam/google-cloud) for the roles this service account needs.",
					},
					"firewall_policy_names": schema.ListAttribute{
						ElementType:         types.StringType,
						Optional:            true,
						MarkdownDescription: "List of firewall policy names.",
					},
					"memorystore_instance_name": schema.StringAttribute{
						Optional:            true,
						MarkdownDescription: "Memorystore instance name for Ray GCS fault tolerance.",
						PlanModifiers: []planmodifier.String{
							guardPrimaryString(stringplanmodifier.RequiresReplace()),
						},
					},
					"memorystore_endpoint": schema.StringAttribute{
						Optional:            true,
						Computed:            true,
						MarkdownDescription: "Memorystore endpoint address (no TLS, unlike AWS MemoryDB). Derived from `memorystore_instance_name` when unset. Conflicts with `kubernetes_config.redis_endpoint`: the backend rejects more than one GCS fault-tolerance backing store per cloud. See the [Anyscale head node fault tolerance documentation](https://docs.anyscale.com/administration/resource-management/head-node-fault-tolerance) for cluster requirements.",
						PlanModifiers: []planmodifier.String{
							stringplanmodifier.UseStateForUnknown(),
							guardPrimaryString(stringplanmodifier.RequiresReplace()),
						},
					},
				},
			},

			// ─── Azure Configuration ──────────────────────────────
			"azure_config": schema.SingleNestedBlock{
				MarkdownDescription: "Azure-specific configuration. Required when cloud_provider is AZURE. Azure clouds are Kubernetes-only (AKS) - Anyscale does not support Azure VM clouds, so compute_stack must be \"K8S\"; setting azure_config with any other compute_stack is a plan-time error. Unlike aws_config/gcp_config, this has a single field: AKS setup creates no VNet/subnet resources of its own, and real authentication is operator workload-identity federation (see kubernetes_config.anyscale_operator_iam_identity), not network or IAM-role wiring.",
				Attributes: map[string]schema.Attribute{
					"tenant_id": schema.StringAttribute{
						Optional:            true,
						MarkdownDescription: "The Azure tenant ID (maps to the Anyscale API's AzureConfig.tenant_id, and the CLI's `--azure-tenant-id`).",
						PlanModifiers: []planmodifier.String{
							guardPrimaryString(stringplanmodifier.RequiresReplace()),
						},
					},
				},
			},

			// ─── Kubernetes Configuration ─────────────────────────
			"kubernetes_config": schema.SingleNestedBlock{
				MarkdownDescription: "Kubernetes-specific configuration. Required when compute_stack is K8S. See the [Anyscale Kubernetes documentation](https://docs.anyscale.com/clouds/kubernetes) for cluster requirements and how these fields map to the Anyscale Operator installation.",
				Attributes: map[string]schema.Attribute{
					"anyscale_operator_iam_identity": schema.StringAttribute{
						Optional:            true,
						MarkdownDescription: "The IAM identity for the Anyscale operator. AWS EKS: the ARN of an IAM role whose trust policy allows `pods.eks.amazonaws.com`, wired to the operator through an `aws_eks_pod_identity_association` (see the [Anyscale EKS IAM documentation](https://docs.anyscale.com/iam/eks)). A node group's IAM role will NOT work (it trusts `ec2.amazonaws.com`), and the provider cannot see trust policies, so a wrong role fails at runtime, not at `terraform plan`. GCP GKE: service account email (see the [Anyscale GKE IAM documentation](https://docs.anyscale.com/iam/gke)). Azure AKS: the managed identity's principal ID, not its client ID (the client ID belongs only in the operator's own values.yaml).",
					},
					"zones": schema.ListAttribute{
						ElementType:         types.StringType,
						Optional:            true,
						MarkdownDescription: "List of availability zones for the Kubernetes cluster.",
					},
					"redis_endpoint": schema.StringAttribute{
						Optional:            true,
						MarkdownDescription: "Endpoint of a Redis service reachable from the data plane (e.g. `redis.ray-system.svc.cluster.local:6379`). Used for Ray GCS fault tolerance. Conflicts with `aws_config.memorydb_cluster_endpoint` and `gcp_config.memorystore_endpoint` - the backend rejects more than one GCS fault-tolerance backing store on the same cloud.",
						Validators: []validator.String{
							stringvalidator.ConflictsWith(
								path.MatchRoot("aws_config").AtName("memorydb_cluster_endpoint"),
								path.MatchRoot("gcp_config").AtName("memorystore_endpoint"),
							),
						},
					},
				},
			},

			// ─── Object Storage ───────────────────────────────────
			"object_storage": schema.SingleNestedBlock{
				MarkdownDescription: "Object storage configuration (S3, GCS, Azure Blob, or S3-compatible). Recovered automatically when importing an existing cloud/resource, whenever the live resource actually has one configured. See the Anyscale documentation for bucket setup: [S3](https://docs.anyscale.com/storage/s3) for AWS, [GCS](https://docs.anyscale.com/storage/gcs) for GCP, [Azure Blob/ADLS](https://docs.anyscale.com/clouds/azure/storage) for Azure.",
				Attributes: map[string]schema.Attribute{
					"bucket_name": schema.StringAttribute{
						Optional:            true,
						MarkdownDescription: "The bucket name (e.g., my-bucket for S3, gs://my-bucket for GCP). Updated in place. A bare name and its scheme-prefixed form (s3://, gs://) are treated as the same bucket for plan purposes, so a bucket written with either form imports without a diff.",
						PlanModifiers: []planmodifier.String{
							bucketNameSemanticEqualPlanModifier{},
						},
					},
					"region": schema.StringAttribute{
						Optional:            true,
						MarkdownDescription: "Bucket region, if different from the cloud resource's region. Updated in place. A value equal to the cloud resource's own region is equivalent to leaving it unset: the backend cannot store the two apart, and both read back as null. A cloud resource from an older provider version with a null value reconciles with a one-time in-place update, never a replace.",
						PlanModifiers: []planmodifier.String{
							// See the doc comment on
							// regionSemanticEqualPlanModifier (cloud_helpers.go).
							regionSemanticEqualPlanModifier{},
						},
					},
					"endpoint": schema.StringAttribute{
						Optional:            true,
						MarkdownDescription: "Custom S3-compatible endpoint (for MinIO, etc.). Updated in place; removing it clears it on the backend.",
					},
				},
			},

			// ─── File Storage ─────────────────────────────────────
			"file_storage": schema.SingleNestedBlock{
				MarkdownDescription: "File storage configuration (EFS, Filestore, etc.). If omitted, Anyscale falls back to using the object storage bucket for shared storage. On GCP, Filestore is optional and not created by default, and must be in the same region as the cloud's VPC when used. Recovered automatically when importing an existing cloud/resource, whenever the live resource actually has one configured. See the [Anyscale shared storage documentation](https://docs.anyscale.com/storage/shared) for how this is used across a cluster.",
				Attributes: map[string]schema.Attribute{
					"file_storage_id": schema.StringAttribute{
						Optional:            true,
						MarkdownDescription: "The file storage ID (EFS ID, Filestore name, etc.). Setting it with `persistent_volume_claim` or `csi_ephemeral_volume_driver` is rejected at plan time.",
						Validators: []validator.String{
							stringvalidator.ConflictsWith(
								path.MatchRoot("file_storage").AtName("persistent_volume_claim"),
								path.MatchRoot("file_storage").AtName("csi_ephemeral_volume_driver"),
							),
						},
					},
					"mount_path": schema.StringAttribute{
						Optional:            true,
						Computed:            true,
						MarkdownDescription: "The mount path for the file storage. Only meaningful on GCP Filestore and Azure/Generic NFS-backed clouds: AWS rejects it at plan time, and it is ignored with `persistent_volume_claim`/`csi_ephemeral_volume_driver` (mutually exclusive with both). Null when the backend has no value. On GCP, if `mount_targets` is unset Anyscale auto-discovers the Filestore share and overwrites this value. `file_storage` is not refreshed on read, so state keeps the import-time value and `terraform plan` warns on drift; see [Importing an existing cloud](../guides/cloud-resources.md#importing-an-existing-cloud). Applying a new value corrects state in place; if config already equals the stale value, re-import.",
						PlanModifiers: []planmodifier.String{
							fileStorageDerivedStringModifier{},
						},
						Validators: []validator.String{
							stringvalidator.ConflictsWith(
								path.MatchRoot("file_storage").AtName("persistent_volume_claim"),
								path.MatchRoot("file_storage").AtName("csi_ephemeral_volume_driver"),
							),
						},
					},
					"persistent_volume_claim": schema.StringAttribute{
						Optional:            true,
						MarkdownDescription: "Name of a Kubernetes PersistentVolumeClaim to mount for shared storage (Kubernetes cloud resources only). Setting it with `csi_ephemeral_volume_driver`, `mount_path`, `mount_targets` or `file_storage_id` is rejected at plan time: Anyscale accepts only one shared-storage mechanism.",
						Validators: []validator.String{
							stringvalidator.ConflictsWith(
								path.MatchRoot("file_storage").AtName("csi_ephemeral_volume_driver"),
								path.MatchRoot("file_storage").AtName("mount_path"),
							),
						},
					},
					"csi_ephemeral_volume_driver": schema.StringAttribute{
						Optional:            true,
						MarkdownDescription: "CSI driver name for an ephemeral inline volume to use for shared storage (Kubernetes cloud resources only). Setting it with `persistent_volume_claim`, `mount_path`, `mount_targets` or `file_storage_id` is rejected at plan time: Anyscale accepts only one shared-storage mechanism.",
						Validators: []validator.String{
							stringvalidator.ConflictsWith(
								path.MatchRoot("file_storage").AtName("persistent_volume_claim"),
								path.MatchRoot("file_storage").AtName("mount_path"),
							),
						},
					},
					"mount_targets": schema.ListNestedAttribute{
						Optional:            true,
						Computed:            true,
						MarkdownDescription: "Mount targets for NFS-style storage, each an address with an optional zone. Setting it with `persistent_volume_claim` or `csi_ephemeral_volume_driver` is rejected at plan time. Derived from `file_storage_id` when unset (and re-derived when that ID changes); set it only to pin a value, e.g. a sibling EFS/Filestore module output (see the aws-vm/gcp-vm examples). `file_storage` is not refreshed on read, so this is a create/import-time snapshot and `terraform plan` warns if the address later changes; see [Importing an existing cloud](../guides/cloud-resources.md#importing-an-existing-cloud). Applying a new value corrects state in place; if config already equals the stale value, re-import.",
						PlanModifiers: []planmodifier.List{
							fileStorageDerivedListModifier{},
						},
						Validators: []validator.List{
							listvalidator.ConflictsWith(
								path.MatchRoot("file_storage").AtName("persistent_volume_claim"),
								path.MatchRoot("file_storage").AtName("csi_ephemeral_volume_driver"),
							),
						},
						NestedObject: schema.NestedAttributeObject{
							Attributes: map[string]schema.Attribute{
								"address": schema.StringAttribute{
									Optional:            true,
									MarkdownDescription: "The IP address or DNS name of the mount target.",
								},
								"zone": schema.StringAttribute{
									Optional:            true,
									MarkdownDescription: "The zone of the mount target (optional).",
								},
							},
						},
					},
				},
			},
			"timeouts": timeouts.Block(ctx, timeouts.Opts{
				Create:            true,
				CreateDescription: "Maximum time to wait for a newly created cloud resource to become ready (e.g. `20m`, `1h`). Defaults to `30m`. Purely local to this provider - never sent to or read from the Anyscale API.",
				Delete:            true,
				DeleteDescription: "Maximum time for destroying a primary cloud resource, which tears down the cloud's service load balancers. Defaults to `30m`.",
			}),
		},
	}
}

// Configure adds the provider configured client to the resource.
func (r *CloudResourceResource) Configure(ctx context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	if client, ok := clientFromProviderData(req.ProviderData, "Unexpected Resource Configure Type", &resp.Diagnostics); ok {
		r.client = client
	}
}

// ValidateConfig is CloudResource.ValidateConfig's counterpart for the
// multi-resource cloud (empty cloud + separately-attached resource) pattern. Unlike
// CloudResource, this resource has no is-empty escape hatch - Create always
// resolves a provider and always calls buildProviderConfig unconditionally
// (see Create below), so no hasEmbeddedCloudConfig-style gating is needed.
func (r *CloudResourceResource) ValidateConfig(ctx context.Context, req resource.ValidateConfigRequest, resp *resource.ValidateConfigResponse) {
	var data CloudResourceResourceModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &data)...)
	if resp.Diagnostics.HasError() {
		return
	}

	provider := strings.ToUpper(data.CloudProvider.ValueString())
	if provider == "" {
		// mirrors Create()'s own auto-detect order (AWS, then GCP, then
		// Azure) - needed so the AWS mount_path check below fires even when
		// a user relies on aws_config presence alone, without also setting
		// cloud_provider explicitly.
		switch {
		case !data.AWSConfig.IsNull():
			provider = "AWS"
		case !data.GCPConfig.IsNull():
			provider = "GCP"
		case !data.AzureConfig.IsNull():
			provider = "AZURE"
		}
	}

	switch provider {
	case "AZURE":
		resp.Diagnostics.Append(validateAzureK8SOnly(ctx, data.ComputeStack.ValueString(), data.ObjectStorage)...)
	case "GENERIC":
		resp.Diagnostics.AddAttributeError(path.Root("cloud_provider"), "Generic Clouds Not Yet Supported", genericCloudNotSupportedMessage)
	}

	if !data.FileStorage.IsNull() && !data.FileStorage.IsUnknown() {
		var fsModel FileStorageModel
		fsDiags := data.FileStorage.As(ctx, &fsModel, basetypes.ObjectAsOptions{})
		resp.Diagnostics.Append(fsDiags...)
		if !fsDiags.HasError() {
			resp.Diagnostics.Append(validateMountPathSupported(provider, &fsModel)...)
		}
	}

	if !data.GCPConfig.IsNull() && !data.GCPConfig.IsUnknown() {
		var gcpModel GCPConfigModel
		gcpDiags := data.GCPConfig.As(ctx, &gcpModel, basetypes.ObjectAsOptions{})
		resp.Diagnostics.Append(gcpDiags...)
		if !gcpDiags.HasError() {
			resp.Diagnostics.Append(validateSubnetNamesSupported(data.ComputeStack.ValueString(), &gcpModel)...)
		}
	}

	if !data.AWSConfig.IsNull() && !data.AWSConfig.IsUnknown() {
		var awsModel AWSConfigModel
		awsDiags := data.AWSConfig.As(ctx, &awsModel, basetypes.ObjectAsOptions{})
		resp.Diagnostics.Append(awsDiags...)
		if !awsDiags.HasError() {
			resp.Diagnostics.Append(validateSubnetIDsSupported(data.ComputeStack.ValueString(), &awsModel)...)
		}
	}
}

// rejectK8sResourceOnNonK8sEmptyParent errors when a K8S resource would become
// the primary resource of a cloud created without is_k8s. The backend accepts
// the add, and the cloud then reports compute_stack K8S, but is_k8s is stored
// once at creation and never changes, so Kubernetes-only behavior (such as
// per-cloud domains) stays off. Only a replacement of the parent fixes it.
// A parent that already has a non-PCP resource is not checked: the primary is
// that resource (get_cloud_primary_compute_stack skips PCP), so a K8S resource
// added later is an additional one.
func (r *CloudResourceResource) rejectK8sResourceOnNonK8sEmptyParent(ctx context.Context, cloudID, computeStack string, diags *diag.Diagnostics) {
	if !strings.EqualFold(computeStack, "K8S") {
		return
	}
	cloudResp, err := DoRequestAndParse[CloudResponse](ctx, r.client, "GET", fmt.Sprintf("/api/v2/clouds/%s", cloudID), nil, http.StatusOK)
	if err != nil {
		AddAPIError(diags, "read the parent cloud", err)
		return
	}
	if cloudResp.Result.IsK8s {
		return
	}
	resources, err := listCloudResources(ctx, r.client, cloudID)
	if err != nil {
		AddAPIError(diags, "list the parent cloud's resources", err)
		return
	}
	for _, res := range resources {
		if !strings.EqualFold(res.Provider, "PCP") {
			return
		}
	}
	// The list is a point-in-time read: a concurrent create can land after it,
	// and dependents of the parent (anyscale_cloud_access, ...) are replaced
	// with it, so the message tells the user to review the plan rather than
	// claiming the replacement is free.
	reviewNote := "Review the replacement plan first: some resources that reference the parent, such as anyscale_cloud_access, are replaced too."
	if len(resources) > 0 {
		reviewNote += " Replacing the parent also removes its machine-pool (PCP) resources."
	}
	diags.AddError("K8S Resource Needs a Kubernetes Parent Cloud",
		fmt.Sprintf("Cloud %s was created with is_k8s = false and, when checked, had no resources other than machine-pool (PCP) ones, so this K8S resource would be its primary one on a cloud Anyscale treats as non-Kubernetes. That flag is fixed at creation. Set compute_stack = \"K8S\" on the parent anyscale_cloud (this recreates it with is_k8s = true), then apply again. %s", cloudID, reviewNote))
}

// Create creates the resource and sets the initial Terraform state.
func (r *CloudResourceResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan CloudResourceResourceModel

	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}

	// cloud_id is Required now (cloud_name removed) - Terraform Core already
	// guarantees a concrete value here.
	cloudID := plan.CloudID.ValueString()

	region := plan.Region.ValueString()
	computeStack := plan.ComputeStack.ValueString()
	isPrivate := plan.IsPrivate.ValueBool()

	networkingMode := "PUBLIC"
	if isPrivate {
		networkingMode = "PRIVATE"
	}

	// Determine cloud provider from explicit field or infer from config blocks
	provider := plan.CloudProvider.ValueString()
	if provider == "" {
		if !plan.AWSConfig.IsNull() {
			provider = "AWS"
		} else if !plan.GCPConfig.IsNull() {
			provider = "GCP"
		} else if !plan.AzureConfig.IsNull() {
			provider = "AZURE"
		}
	}

	if provider == "" {
		AddConfigError(&resp.Diagnostics,
			"Provider Required",
			"cloud_provider must be specified, or aws_config/gcp_config must be provided to infer the provider")
		return
	}

	// Set inferred provider in state
	plan.CloudProvider = types.StringValue(provider)

	name := plan.Name.ValueString()

	// Refuse before any write, so nothing is left half-created.
	r.rejectK8sResourceOnNonK8sEmptyParent(ctx, cloudID, computeStack, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}

	tflog.Info(ctx, "Creating Anyscale Cloud Resource",
		map[string]any{
			"cloud_id":      cloudID,
			"name":          name,
			"provider":      provider,
			"region":        region,
			"compute_stack": computeStack,
		})

	// Build deployment request
	deployReq := CloudDeploymentRequest{
		Name:           name,
		Provider:       provider,
		ComputeStack:   computeStack,
		Region:         region,
		NetworkingMode: networkingMode,
	}

	// mount_targets is Computed - if config omitted it, plan.FileStorage's
	// mount_targets is still Unknown here (add_resource, which resolves it,
	// hasn't run yet). buildProviderConfig below expands file_storage into
	// the outgoing request; resolve to a safe null placeholder first so
	// that expand sees a known (null) value instead of Unknown, mirroring
	// resource_cloud.go's identical placeholder before its own
	// buildProviderConfig call. The real merge below (using the add_resource
	// response) overwrites this placeholder for the final State.Set.
	if fileStorage, d := mergeFileStorageDerivedFields(plan.FileStorage, nil, true); !d.HasError() {
		plan.FileStorage = fileStorage
	} else {
		resp.Diagnostics.Append(d...)
	}

	// Add provider-specific configuration
	if err := buildProviderConfig(ctx, &deployReq, provider, computeStack, plan.AWSConfig, plan.GCPConfig, plan.AzureConfig, plan.KubernetesConfig, plan.ObjectStorage, plan.FileStorage); err != nil {
		AddConfigError(&resp.Diagnostics, "Configuration Error", err.Error())
		return
	}

	if resp.Diagnostics.HasError() {
		return
	}

	jsonData, err := marshalRequestJSON(deployReq)
	if err != nil {
		AddJSONError(&resp.Diagnostics, "marshal", "cloud resource request", err)
		return
	}
	reqBody := bytes.NewReader(jsonData)

	// Log sanitized request (redact sensitive fields like credentials)
	tflog.Debug(ctx, "PUT /api/v2/clouds/"+cloudID+"/add_resource", map[string]any{"request": SanitizeJSONForLog(string(jsonData))})

	// add_resource registers real cloud infrastructure server-side and can
	// legitimately run well past DoRequest's default deadline.
	addResourceCtx, cancel := context.WithTimeout(ctx, addResourceRequestTimeout)
	defer cancel()

	deployResp, err := DoRequestAndParse[CloudDeploymentResponse](
		addResourceCtx,
		r.client,
		"PUT",
		fmt.Sprintf("/api/v2/clouds/%s/add_resource", cloudID),
		reqBody,
		http.StatusOK,
		http.StatusCreated,
	)
	if err != nil {
		AddAPIError(&resp.Diagnostics, "add cloud resource", err)
		return
	}

	// Set state from response
	resourceName := deployResp.Result.Name
	plan.ID = types.StringValue(fmt.Sprintf("%s:%s", cloudID, resourceName))
	plan.Name = types.StringValue(resourceName)
	plan.CloudResourceID = types.StringValue(deployResp.Result.CloudResourceID)

	// Fill memorydb/memorystore fields the plan left unset from the response
	// we already received and, until now, discarded the rest of (see
	// mergeAWSDerivedFields/mergeGCPDerivedFields doc comments). Must happen
	// before the early State.Set below - these 3 fields are now
	// Computed, and an omitted-in-config value is still Unknown at this
	// point, same reasoning as the OperatorStatus/IsDefault defensive block
	// immediately following this one.
	if awsConfig, d := mergeAWSDerivedFields(plan.AWSConfig, deployResp.Result.AWSConfig); !d.HasError() {
		plan.AWSConfig = awsConfig
	} else {
		resp.Diagnostics.Append(d...)
	}
	if gcpConfig, d := mergeGCPDerivedFields(plan.GCPConfig, deployResp.Result.GCPConfig); !d.HasError() {
		plan.GCPConfig = gcpConfig
	} else {
		resp.Diagnostics.Append(d...)
	}
	if fileStorage, d := mergeFileStorageDerivedFields(plan.FileStorage, deployResp.Result.FileStorage, true); !d.HasError() {
		plan.FileStorage = fileStorage
	} else {
		resp.Diagnostics.Append(d...)
	}

	// Same reasoning for the remaining operator/default fields: none of them
	// are set yet at this point, so without this they'd still be Unknown at
	// the early State.Set below - Terraform Core rejects a post-apply state
	// with Unknown attributes, so a failure between here and the read-back
	// would produce an "invalid result object" diagnostic per field left
	// this way, independent of whatever caused that failure.
	if plan.OperatorStatus.IsUnknown() {
		plan.OperatorStatus = types.StringNull()
	}
	if plan.OperatorVersion.IsUnknown() {
		plan.OperatorVersion = types.StringNull()
	}
	if plan.ReportedAt.IsUnknown() {
		plan.ReportedAt = types.StringNull()
	}
	if plan.IsDefault.IsUnknown() {
		plan.IsDefault = types.BoolValue(false)
	}

	// compute_stack/region may still be unknown here (e.g. omitted in config);
	// the create response already reports the backend's resolved values.
	if plan.ComputeStack.IsUnknown() {
		plan.ComputeStack = types.StringValue(deployResp.Result.ComputeStack)
	}
	if plan.Region.IsUnknown() {
		plan.Region = types.StringValue(deployResp.Result.Region)
	}

	// Persist state now that the cloud resource exists remotely, before any
	// subsequent step (wait, read-back) that can fail. Without this, a
	// mid-create failure below would leave the resource orphaned in the
	// backend with no Terraform record to destroy it.
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}

	tflog.Info(ctx, "Cloud resource created successfully", map[string]any{"id": plan.ID.ValueString()})

	// Wait for the parent cloud to become ready
	createTimeout, timeoutDiags := plan.Timeouts.Create(ctx, 30*time.Minute)
	resp.Diagnostics.Append(timeoutDiags...)
	if resp.Diagnostics.HasError() {
		return
	}
	if err := waitForCloudReady(ctx, r.client, cloudID, createTimeout); err != nil {
		tflog.Error(ctx, "Failed waiting for parent cloud to be ready", map[string]any{"error": err.Error()})
		AddAPIError(&resp.Diagnostics, "wait for cloud to be ready", err)
		return
	}

	// Read back the resource to get all computed fields
	if _, err := r.readCloudResource(ctx, cloudID, resourceName, &plan, nil); err != nil {
		AddAPIError(&resp.Diagnostics, "read cloud resource after creation", err)
		return
	}

	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

// Read refreshes the Terraform state with the latest data.
func (r *CloudResourceResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state CloudResourceResourceModel

	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	cloudID, resourceName, err := parseCloudResourceID(state.ID.ValueString())
	if err != nil {
		AddConfigError(&resp.Diagnostics, "Parse Error", err.Error())
		return
	}

	tflog.Info(ctx, "Reading Anyscale Cloud Resource", map[string]any{"cloud_id": cloudID, "name": resourceName})

	foundResource, err := r.readCloudResource(ctx, cloudID, resourceName, &state, &resp.Diagnostics)
	if err != nil {
		if isGoneOrForbidden(err) {
			tflog.Warn(ctx, "Cloud resource not found, removing from state", map[string]any{"cloud_id": cloudID, "name": resourceName})
			addForbiddenTreatedAsDeletedWarning(&resp.Diagnostics, "Cloud Resource", state.ID.ValueString(), err)
			resp.State.RemoveResource(ctx)
			return
		}
		AddAPIError(&resp.Diagnostics, "read cloud resource", err)
		return
	}

	// Read-only subnet drift refresh - Read only, never the Create/Update
	// readback (the same reasoning as anyscale_cloud's config blocks:
	// writing a config value on the apply readback makes Core reject the
	// apply as inconsistent). Only the subnet attribute the state already
	// uses is touched. The in-place attributes refresh the same way, from
	// the same rule (a null - unmanaged - state attribute is never adopted
	// from the live record).
	refreshedAWS, refreshDiags := refreshSubnetDrift(ctx, state.AWSConfig, foundResource)
	resp.Diagnostics.Append(refreshDiags...)
	if !refreshDiags.HasError() {
		state.AWSConfig = refreshedAWS
	}
	refreshed, refreshDiags := refreshInPlaceAttributes(ctx, inPlaceBlocks{
		stateAWS:         state.AWSConfig,
		stateGCP:         state.GCPConfig,
		stateKubernetes:  state.KubernetesConfig,
		stateObjectStore: state.ObjectStorage,
	}, foundResource)
	resp.Diagnostics.Append(refreshDiags...)
	if !refreshDiags.HasError() {
		state.AWSConfig = refreshed.stateAWS
		state.GCPConfig = refreshed.stateGCP
		state.KubernetesConfig = refreshed.stateKubernetes
		state.ObjectStorage = refreshed.stateObjectStore
	}
	if resp.Diagnostics.HasError() {
		return
	}

	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

// ModifyPlan surfaces the Anyscale-managed refusals (file_storage and aws_config.subnet_ids_to_az) at plan time rather than letting
// the apply discover it - see docs/decisions/cloud-file-storage-lifecycle/README.md.
func (r *CloudResourceResource) ModifyPlan(ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse) {
	// Null state is a create and null plan is a destroy; neither updates in place.
	if req.State.Raw.IsNull() || req.Plan.Raw.IsNull() {
		return
	}

	var plan, state CloudResourceResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	cloudID, _, err := parseCloudResourceID(state.ID.ValueString())
	if err != nil {
		// A malformed ID is Update's problem to report, not a plan-time refusal's.
		return
	}

	blocks := inPlaceBlocks{
		planAWS:           plan.AWSConfig,
		stateAWS:          state.AWSConfig,
		planGCP:           plan.GCPConfig,
		stateGCP:          state.GCPConfig,
		planKubernetes:    plan.KubernetesConfig,
		stateKubernetes:   state.KubernetesConfig,
		planObjectStorage: plan.ObjectStorage,
		stateObjectStore:  state.ObjectStorage,
	}
	refuseUnsupportedInPlaceChanges(ctx, blocks, &resp.Diagnostics)
	refuseInPlaceCloudChangeOnManagedCloud(ctx, r.client, &resp.Diagnostics,
		cloudID, state.CloudResourceID.ValueString(), plan.FileStorage, state.FileStorage, blocks)
}

func (r *CloudResourceResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	// Most fields are ForceNew; file_storage is the one in-place-updatable field.
	var plan, state CloudResourceResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	cloudID, resourceName, err := parseCloudResourceID(state.ID.ValueString())
	if err != nil {
		AddConfigError(&resp.Diagnostics, "Parse Error", err.Error())
		return
	}

	// See docs/decisions/cloud-file-storage-lifecycle/README.md and
	// docs/decisions/cloud-resource-inplace-update/README.md. One PUT carries
	// file_storage, the plan's explicit subnet pairs and every changed
	// in-place block attribute.
	blocks := inPlaceBlocks{
		planAWS:           plan.AWSConfig,
		stateAWS:          state.AWSConfig,
		planGCP:           plan.GCPConfig,
		stateGCP:          state.GCPConfig,
		planKubernetes:    plan.KubernetesConfig,
		stateKubernetes:   state.KubernetesConfig,
		planObjectStorage: plan.ObjectStorage,
		stateObjectStore:  state.ObjectStorage,
	}
	_, liveFileStorage := updateCloudResourceIfChanged(ctx, r.client, &resp.Diagnostics, cloudID, state.CloudResourceID.ValueString(),
		plan.FileStorage, state.FileStorage, blocks, plan.IsPrivate.ValueBool(),
		state.CloudProvider.ValueString(), state.ComputeStack.ValueString(), state.Region.ValueString())
	if resp.Diagnostics.HasError() {
		return
	}

	// file_storage and timeouts are the only fields that update in place, and readCloudResource
	// refreshes neither, so carry the applied values into state. Otherwise state keeps the
	// pre-update values and Terraform rejects the apply as inconsistent.
	fileStorage, d := mergeFileStorageDerivedFields(plan.FileStorage, liveFileStorage, false)
	resp.Diagnostics.Append(d...)
	if resp.Diagnostics.HasError() {
		return
	}
	state.FileStorage = fileStorage
	state.Timeouts = plan.Timeouts

	// readCloudResource does not refresh the config blocks, so record the
	// planned forms: the subnet forms (a switch between subnet_ids and
	// subnet_ids_to_az), then every other in-place attribute the plan
	// changed. Without this, state keeps the pre-update values and Terraform
	// rejects the apply as inconsistent.
	awsConfig, d := carryAWSSubnetForms(state.AWSConfig, plan.AWSConfig)
	resp.Diagnostics.Append(d...)
	if resp.Diagnostics.HasError() {
		return
	}
	state.AWSConfig = awsConfig
	carried, cd := copyPlannedInPlaceValuesIntoState(ctx, inPlaceBlocks{
		planAWS:           plan.AWSConfig,
		stateAWS:          state.AWSConfig,
		planGCP:           plan.GCPConfig,
		stateGCP:          state.GCPConfig,
		planKubernetes:    plan.KubernetesConfig,
		stateKubernetes:   state.KubernetesConfig,
		planObjectStorage: plan.ObjectStorage,
		stateObjectStore:  state.ObjectStorage,
	})
	resp.Diagnostics.Append(cd...)
	if resp.Diagnostics.HasError() {
		return
	}
	state.AWSConfig = carried.stateAWS
	state.GCPConfig = carried.stateGCP
	state.KubernetesConfig = carried.stateKubernetes
	state.ObjectStorage = carried.stateObjectStore

	if _, err := r.readCloudResource(ctx, cloudID, resourceName, &state, nil); err != nil {
		AddAPIError(&resp.Diagnostics, "read cloud resource", err)
		return
	}

	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

// Delete deletes the resource and removes the Terraform state on success.
func (r *CloudResourceResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state CloudResourceResourceModel

	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	cloudID, resourceName, err := parseCloudResourceID(state.ID.ValueString())
	if err != nil {
		AddConfigError(&resp.Diagnostics, "Parse Error", err.Error())
		return
	}

	tflog.Info(ctx, "Deleting Anyscale Cloud Resource", map[string]any{"cloud_id": cloudID, "name": resourceName})

	// A primary resource cannot be removed on its own: it goes when the cloud is deleted.
	// But the cloud's service load balancers are torn down with the cloud's control-plane
	// role, and in the split pattern that role is destroyed before the anyscale_cloud (the IAM
	// module takes the cloud ID), so that teardown has to happen here, while the role still
	// exists. The primary depends on the role, so Terraform destroys it first.
	tearDownForPrimary := func() {
		deleteTimeout, timeoutDiags := state.Timeouts.Delete(ctx, defaultCloudDeleteTimeout)
		resp.Diagnostics.Append(timeoutDiags...)
		if resp.Diagnostics.HasError() {
			return
		}
		teardownCtx, cancel := context.WithTimeout(ctx, deleteTimeout)
		defer cancel()
		markedDeleting, err := tearDownCloudLoadBalancers(teardownCtx, r.client, cloudID)
		if err != nil {
			addCloudLBTeardownError(&resp.Diagnostics,
				fmt.Sprintf("Primary cloud resource %s was not destroyed", state.ID.ValueString()),
				"this cloud resource and its anyscale_cloud", cloudID, state.CloudProvider.ValueString(), deleteTimeout, markedDeleting, err)
			return
		}
		tflog.Info(ctx, "Primary cloud resource: load balancers torn down; the resource is deleted with its cloud",
			map[string]any{"cloud_id": cloudID, "name": resourceName, "marked_deleting": markedDeleting})
	}

	if state.IsDefault.ValueBool() {
		tearDownForPrimary()
		return
	}

	deleteURL := fmt.Sprintf("/api/v2/clouds/%s/remove_resource?cloud_resource_name=%s",
		cloudID, url.QueryEscape(resourceName))

	_, err = DoRequestRaw(ctx, r.client, "DELETE", deleteURL, nil, http.StatusOK, http.StatusNoContent)
	if errors.Is(err, ErrNotFound) {
		// A 404 does not by itself mean the resource is gone: the endpoint also
		// 404s for a cloud with no primary resource, after it has found the named
		// one. Confirm with the lookup Read uses rather than matching the detail,
		// which would break silently if the backend rewords it.
		r.confirmCloudResourceGoneAfter404(ctx, cloudID, resourceName, err, &resp.Diagnostics)
		return
	}
	if isHTTPStatus(err, http.StatusForbidden) {
		// Read back with the same listing the 404 path confirms against.
		confirmGoneAfterForbiddenDelete(ctx, &resp.Diagnostics, "Cloud Resource", state.ID.ValueString(), err,
			func() error {
				results, listErr := listCloudResources(ctx, r.client, cloudID)
				if listErr != nil {
					return listErr
				}
				if findCloudResourceByName(results, resourceName) == nil {
					return ErrNotFound
				}
				return nil
			})
		return
	}
	if err != nil {
		// The backend refuses to remove the primary resource with a 400. That
		// resource's lifecycle belongs to the cloud, so this takes the same path
		// as the IsDefault branch above - reached when is_default in state is
		// stale (e.g. destroy -refresh=false).
		var statusErr *UnexpectedStatusError
		if errors.As(err, &statusErr) && statusErr.StatusCode == http.StatusBadRequest &&
			strings.Contains(statusErr.Body, "is the primary resource and cannot be removed") {
			tearDownForPrimary()
			return
		}

		tflog.Error(ctx, "Failed to delete cloud resource", map[string]any{"error": err.Error()})
		AddAPIError(&resp.Diagnostics, "delete cloud resource", err)
		return
	}

	tflog.Info(ctx, "Cloud resource deleted successfully", map[string]any{"cloud_id": cloudID, "name": resourceName})
}

// confirmCloudResourceGoneAfter404 decides a Delete that got a 404. The delete
// succeeded if the cloud is gone or no longer lists the resource. If the
// resource is still listed, or the lookup fails, the destroy fails: treating
// it as gone would drop a live resource from state with nothing left to
// manage or report it.
func (r *CloudResourceResource) confirmCloudResourceGoneAfter404(ctx context.Context, cloudID, resourceName string, deleteErr error, diags *diag.Diagnostics) {
	results, err := listCloudResources(ctx, r.client, cloudID)
	if isGoneOrForbidden(err) {
		tflog.Info(ctx, "Cloud no longer exists; treating cloud resource as deleted", map[string]any{"cloud_id": cloudID, "name": resourceName})
		addForbiddenTreatedAsDeletedOnDestroyWarning(diags, "Cloud Resource", cloudID+":"+resourceName, err)
		return
	}
	if err != nil {
		diags.AddError(
			"Could Not Confirm Cloud Resource Deletion",
			fmt.Sprintf("Removing cloud resource %q from cloud %s returned 404 (%s), and listing the cloud's resources to confirm it is gone failed: %s. Retry the destroy.",
				resourceName, cloudID, extractAPIErrorDetail(deleteErr), extractAPIErrorDetail(err)),
		)
		return
	}
	if findCloudResourceByName(results, resourceName) != nil {
		diags.AddError(
			"Cloud Resource Was Not Deleted",
			fmt.Sprintf("Removing cloud resource %q from cloud %s returned 404 (%s), but the cloud still lists the resource, so it still exists. Contact Anyscale support with this message; to stop managing the resource without deleting it, run terraform state rm.",
				resourceName, cloudID, extractAPIErrorDetail(deleteErr)),
		)
		return
	}
	tflog.Info(ctx, "Cloud resource already deleted", map[string]any{"cloud_id": cloudID, "name": resourceName})
}

// ImportState imports an existing resource into Terraform state.
//
// This is the ONLY place that recovers aws_config/gcp_config/
// kubernetes_config/object_storage/file_storage from the API - never Create
// or Read (see readCloudResource). Provider config stays compute-stack-
// REQUIRED-only; object_storage/file_storage are recovered on every stack
// whenever the API has the data - see requiredImportConfigBlocks' own doc
// (cloud_config_flatten.go) and anyscale_cloud's ImportState for the full
// reasoning, identical here since both resources share that one function. A
// cloud_resource is never "empty" the way a cloud can be, but the
// Create-time plan-consistency hazard applies here identically, since these
// blocks are not Computed either.
func (r *CloudResourceResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	// ID format: cloud_id:name
	cloudID, resourceName, err := parseCloudResourceID(req.ID)
	if err != nil {
		AddConfigError(&resp.Diagnostics,
			"Import Error",
			fmt.Sprintf("Invalid import ID format. Expected 'cloud_id:name', got '%s'", req.ID))
		return
	}

	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), req.ID)...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("cloud_id"), cloudID)...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("name"), resourceName)...)
	if resp.Diagnostics.HasError() {
		return
	}

	results, err := listCloudResources(ctx, r.client, cloudID)
	if err != nil {
		tflog.Warn(ctx, "Failed to list cloud resources during import; config blocks will not be recovered - the subsequent Read will surface any real error", map[string]any{"cloud_id": cloudID, "error": err.Error()})
		return
	}

	found := findCloudResourceByName(results, resourceName)
	if found == nil {
		return // subsequent Read surfaces the not-found error
	}

	blocks, diags := requiredImportConfigBlocks(ctx, found.Provider, found)
	resp.Diagnostics.Append(diags...)
	for attrName, obj := range blocks {
		resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root(attrName), obj)...)
	}
}

// ─── Helper Functions ─────────────────────────────────────────────────────────

// parseCloudResourceID parses a composite ID in format "cloud_id:name"
func parseCloudResourceID(id string) (cloudID, resourceName string, err error) {
	parts := strings.SplitN(id, ":", 2)
	if len(parts) != 2 {
		return "", "", fmt.Errorf("invalid cloud resource ID format: expected 'cloud_id:name', got '%s'", id)
	}
	return parts[0], parts[1], nil
}

// readCloudResource reads the cloud resource from the API and updates the
// state model.
//
// driftDiags is the opt-in hook for file_storage drift warnings: nil from Create/Update (see readCloudState
// in resource_cloud.go, same reasoning), &resp.Diagnostics from Read.
func (r *CloudResourceResource) readCloudResource(ctx context.Context, cloudID, resourceName string, state *CloudResourceResourceModel, driftDiags *diag.Diagnostics) (*CloudDeploymentResult, error) {
	// listCloudResources pages through every page rather than just the first:
	// Read calls this and removes the resource from state on a "not found", so
	// a resource whose name only appears past page 1 would otherwise be
	// phantom-deleted from state - the same bug class as organization_user's
	// collaborator lookup.
	results, err := listCloudResources(ctx, r.client, cloudID)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return nil, fmt.Errorf("%w: cloud not found", ErrNotFound)
		}
		return nil, err
	}

	foundResource := findCloudResourceByName(results, resourceName)

	if foundResource == nil {
		// A client-side scan miss (the list call itself succeeded), not an HTTP 404 - still
		// wrapped in the same sentinel, mirroring the precedent in
		// findOrgCollaboratorByEmail (resource_organization_user_role.go), so a caller can
		// treat "this named resource isn't in the list" the same as "the cloud is gone"
		// without needing a second, string-matched condition.
		return nil, fmt.Errorf("%w: cloud resource not found", ErrNotFound)
	}

	// Update state from API response
	state.CloudID = types.StringValue(cloudID)
	state.Name = types.StringValue(foundResource.Name)
	state.CloudResourceID = types.StringValue(foundResource.CloudResourceID)
	state.ComputeStack = types.StringValue(foundResource.ComputeStack)
	state.Region = types.StringValue(foundResource.Region)
	state.IsDefault = types.BoolValue(foundResource.IsDefault)
	if foundResource.Provider != "" {
		state.CloudProvider = types.StringValue(foundResource.Provider)
	}

	state.OperatorStatus = types.StringPointerValue(foundResource.OperatorStatus)

	// operator_version/reported_at are only present once a K8s
	// resource's operator has reported in at least once - null for VM,
	// and null for a K8s resource that hasn't reported yet.
	if foundResource.OperatorStatusDetails != nil {
		state.OperatorVersion = stringPtrOrNull(foundResource.OperatorStatusDetails.OperatorVersion)
		state.ReportedAt = stringPtrOrNull(foundResource.OperatorStatusDetails.ReportedAt)
	} else {
		state.OperatorVersion = types.StringNull()
		state.ReportedAt = types.StringNull()
	}

	if foundResource.NetworkingMode == "PRIVATE" {
		state.IsPrivate = types.BoolValue(true)
	} else {
		state.IsPrivate = types.BoolValue(false)
	}

	// foundResource is already this resource's live snapshot - zero
	// extra API calls. Only Read wires driftDiags non-nil.
	if driftDiags != nil {
		driftDiags.Append(checkFileStorageDrift(ctx, state.FileStorage, foundResource.FileStorage, fmt.Sprintf("cloud_resource %s:%s", cloudID, resourceName))...)
	}

	tflog.Info(ctx, "Cloud resource read successfully", map[string]any{"cloud_id": cloudID, "name": resourceName})
	return foundResource, nil
}

// expandAWSConfig extracts AWS configuration from the Terraform plan
func expandAWSConfig(ctx context.Context, obj types.Object) (*AWSConfig, error) {
	if obj.IsNull() || obj.IsUnknown() {
		return nil, nil
	}

	var awsModel AWSConfigModel
	diags := obj.As(ctx, &awsModel, basetypes.ObjectAsOptions{})
	if diags.HasError() {
		return nil, fmt.Errorf("failed to convert aws_config: %v", diags)
	}

	awsConfig := &AWSConfig{
		VPCID:             awsModel.VPCID.ValueString(),
		AnyscaleIAMRoleID: awsModel.ControlplaneIAMRoleARN.ValueString(),
		ClusterIAMRoleID:  awsModel.DataplaneIAMRoleARN.ValueString(),
	}

	// Handle subnet_ids_to_az map (preferred) or subnet_ids list
	if !awsModel.SubnetIDsToAZ.IsNull() {
		subnetAZMap := make(map[string]string)
		diags = awsModel.SubnetIDsToAZ.ElementsAs(ctx, &subnetAZMap, false)
		if diags.HasError() {
			return nil, fmt.Errorf("failed to convert subnet_ids_to_az: %v", diags)
		}
		if len(subnetAZMap) > 0 {
			awsConfig.SubnetIDs = make([]string, 0, len(subnetAZMap))
			awsConfig.Zones = make([]string, 0, len(subnetAZMap))
			for subnetID, az := range subnetAZMap {
				awsConfig.SubnetIDs = append(awsConfig.SubnetIDs, subnetID)
				awsConfig.Zones = append(awsConfig.Zones, az)
			}
		}
	} else if !awsModel.SubnetIDs.IsNull() {
		var subnetIDs []string
		diags = awsModel.SubnetIDs.ElementsAs(ctx, &subnetIDs, false)
		if diags.HasError() {
			return nil, fmt.Errorf("failed to convert subnet_ids: %v", diags)
		}
		awsConfig.SubnetIDs = subnetIDs
	}

	// Security Group IDs
	if !awsModel.SecurityGroupIDs.IsNull() {
		var sgIDs []string
		diags = awsModel.SecurityGroupIDs.ElementsAs(ctx, &sgIDs, false)
		if diags.HasError() {
			return nil, fmt.Errorf("failed to convert security_group_ids: %v", diags)
		}
		awsConfig.SecurityGroupIDs = sgIDs
	}

	// Optional fields
	awsConfig.ExternalID = awsModel.ExternalID.ValueString()
	awsConfig.ClusterInstanceProfileID = awsModel.ClusterInstanceProfileID.ValueStringPointer()
	awsConfig.MemoryDBClusterName = awsModel.MemoryDBClusterName.ValueStringPointer()
	// Optional+Computed and unset at Create (no prior state for UseStateForUnknown to carry
	// forward) plans Unknown, not Null - an IsNull()-only guard would read that as a
	// user-supplied value and send an explicit empty string instead of omitting the field.
	// Matches expandFileStorage's MountTargets guard below, the same Optional+Computed shape.
	if !awsModel.MemoryDBClusterARN.IsNull() && !awsModel.MemoryDBClusterARN.IsUnknown() {
		arn := awsModel.MemoryDBClusterARN.ValueString()
		awsConfig.MemoryDBClusterARN = &arn
	}
	if !awsModel.MemoryDBClusterEndpoint.IsNull() && !awsModel.MemoryDBClusterEndpoint.IsUnknown() {
		endpoint := awsModel.MemoryDBClusterEndpoint.ValueString()
		awsConfig.MemoryDBClusterEndpoint = &endpoint
	}

	return awsConfig, nil
}

// expandGCPConfig extracts GCP configuration from the Terraform plan
func expandGCPConfig(ctx context.Context, obj types.Object) (*GCPConfig, error) {
	if obj.IsNull() || obj.IsUnknown() {
		return nil, nil
	}

	var gcpModel GCPConfigModel
	diags := obj.As(ctx, &gcpModel, basetypes.ObjectAsOptions{})
	if diags.HasError() {
		return nil, fmt.Errorf("failed to convert gcp_config: %v", diags)
	}

	gcpConfig := &GCPConfig{
		ProjectID:                   gcpModel.ProjectID.ValueString(),
		ProviderName:                gcpModel.ProviderName.ValueString(),
		VPCName:                     gcpModel.VPCName.ValueString(),
		AnyscaleServiceAccountEmail: gcpModel.ControlplaneServiceAccountEmail.ValueString(),
		ClusterServiceAccountEmail:  gcpModel.DataplaneServiceAccountEmail.ValueString(),
	}

	// Subnet names
	if !gcpModel.SubnetNames.IsNull() {
		var subnetNames []string
		diags = gcpModel.SubnetNames.ElementsAs(ctx, &subnetNames, false)
		if diags.HasError() {
			return nil, fmt.Errorf("failed to convert subnet_names: %v", diags)
		}
		gcpConfig.SubnetNames = subnetNames
	}

	// Firewall policy names
	if !gcpModel.FirewallPolicyNames.IsNull() {
		var fwPolicies []string
		diags = gcpModel.FirewallPolicyNames.ElementsAs(ctx, &fwPolicies, false)
		if diags.HasError() {
			return nil, fmt.Errorf("failed to convert firewall_policy_names: %v", diags)
		}
		gcpConfig.FirewallPolicyNames = fwPolicies
	}

	// Optional fields
	gcpConfig.HostProjectID = gcpModel.HostProjectID.ValueString()
	gcpConfig.MemorystoreInstanceName = gcpModel.MemorystoreInstanceName.ValueString()
	// Same Optional+Computed Unknown-at-Create guard as MemoryDBClusterARN/Endpoint above.
	if !gcpModel.MemorystoreEndpoint.IsNull() && !gcpModel.MemorystoreEndpoint.IsUnknown() {
		gcpConfig.MemorystoreEndpoint = gcpModel.MemorystoreEndpoint.ValueString()
	}

	return gcpConfig, nil
}

// expandAzureConfig extracts Azure configuration from the Terraform plan.
// tenant_id is the only field - see AzureConfig in models.go for why.
func expandAzureConfig(ctx context.Context, obj types.Object) (*AzureConfig, error) {
	if obj.IsNull() || obj.IsUnknown() {
		return nil, nil
	}

	var azureModel AzureConfigModel
	diags := obj.As(ctx, &azureModel, basetypes.ObjectAsOptions{})
	if diags.HasError() {
		return nil, fmt.Errorf("failed to convert azure_config: %v", diags)
	}

	return &AzureConfig{
		TenantID: azureModel.TenantID.ValueString(),
	}, nil
}

// expandKubernetesConfig extracts Kubernetes configuration from the Terraform plan
func expandKubernetesConfig(ctx context.Context, obj types.Object) (*KubernetesConfig, error) {
	if obj.IsNull() || obj.IsUnknown() {
		return nil, nil
	}

	var k8sModel KubernetesConfigModel
	diags := obj.As(ctx, &k8sModel, basetypes.ObjectAsOptions{})
	if diags.HasError() {
		return nil, fmt.Errorf("failed to convert kubernetes_config: %v", diags)
	}

	k8sConfig := &KubernetesConfig{
		AnyscaleOperatorIAMIdentity: k8sModel.AnyscaleOperatorIAMIdentity.ValueString(),
		RedisEndpoint:               k8sModel.RedisEndpoint.ValueString(),
	}

	// Zones
	if !k8sModel.Zones.IsNull() {
		var zones []string
		diags = k8sModel.Zones.ElementsAs(ctx, &zones, false)
		if diags.HasError() {
			return nil, fmt.Errorf("failed to convert zones: %v", diags)
		}
		k8sConfig.Zones = zones
	}

	return k8sConfig, nil
}

// expandObjectStorage extracts object storage configuration from the Terraform plan
func expandObjectStorage(ctx context.Context, obj types.Object) (*ObjectStorage, error) {
	if obj.IsNull() || obj.IsUnknown() {
		return nil, nil
	}

	var storageModel ObjectStorageModel
	diags := obj.As(ctx, &storageModel, basetypes.ObjectAsOptions{})
	if diags.HasError() {
		return nil, fmt.Errorf("failed to convert object_storage: %v", diags)
	}

	storage := &ObjectStorage{
		BucketName: storageModel.BucketName.ValueString(),
	}

	storage.Region = storageModel.Region.ValueStringPointer()
	storage.Endpoint = storageModel.Endpoint.ValueStringPointer()

	return storage, nil
}

// expandFileStorage extracts file storage configuration from the Terraform plan
func expandFileStorage(ctx context.Context, obj types.Object) (*FileStorage, error) {
	if obj.IsNull() || obj.IsUnknown() {
		return nil, nil
	}

	var storageModel FileStorageModel
	diags := obj.As(ctx, &storageModel, basetypes.ObjectAsOptions{})
	if diags.HasError() {
		return nil, fmt.Errorf("failed to convert file_storage: %v", diags)
	}

	storage := &FileStorage{
		FileStorageID: storageModel.FileStorageID.ValueString(),
	}

	if !storageModel.MountPath.IsNull() && !storageModel.MountPath.IsUnknown() {
		storage.MountPath = storageModel.MountPath.ValueString()
	}

	storage.PersistentVolumeClaim = storageModel.PersistentVolumeClaim.ValueString()
	storage.CSIEphemeralVolumeDriver = storageModel.CSIEphemeralVolumeDriver.ValueString()

	if !storageModel.MountTargets.IsNull() && !storageModel.MountTargets.IsUnknown() {
		var mountTargetModels []MountTargetModel
		diags = storageModel.MountTargets.ElementsAs(ctx, &mountTargetModels, false)
		if diags.HasError() {
			return nil, fmt.Errorf("failed to convert mount_targets: %v", diags)
		}

		storage.MountTargets = make([]MountTarget, len(mountTargetModels))
		for i, model := range mountTargetModels {
			storage.MountTargets[i] = MountTarget{
				Address: model.Address.ValueString(),
				Zone:    model.Zone.ValueString(),
			}
		}
	}

	return storage, nil
}

// waitForCloudReady polls for cloud readiness using exponential backoff.
// It waits until the cloud state is ACTIVE and status is ready, or until timeout.
// A VERIFICATION_FAILED state ends the wait immediately with an error.
func waitForCloudReady(ctx context.Context, client *Client, cloudID string, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	pollCount := 0

	// Exponential backoff configuration
	const (
		initialBackoff = 5 * time.Second
		maxBackoff     = 60 * time.Second
		backoffFactor  = 2.0
	)
	currentBackoff := initialBackoff
	cloudPath := fmt.Sprintf("/api/v2/clouds/%s", cloudID)

	tflog.Info(ctx, "Waiting for cloud to be ready", map[string]any{"cloud_id": cloudID, "timeout": timeout.String()})

	for time.Now().Before(deadline) {
		pollCount++
		tflog.Debug(ctx, "Polling cloud status", map[string]any{"poll_count": pollCount, "cloud_id": cloudID})

		bodyBytes, err := DoRequestRaw(ctx, client, "GET", cloudPath, nil, http.StatusOK)
		if err != nil {
			// Handle rate limiting (429) with backoff. 429 must not be in the
			// accepted list above: an accepted 429 body would be parsed as a
			// cloud.
			if isHTTPStatus(err, http.StatusTooManyRequests) {
				tflog.Warn(ctx, "Rate limited, backing off", map[string]any{"poll_count": pollCount, "backoff": currentBackoff.String()})
				select {
				case <-ctx.Done():
					return ctx.Err()
				case <-time.After(currentBackoff):
					currentBackoff = time.Duration(float64(currentBackoff) * backoffFactor)
					if currentBackoff > maxBackoff {
						currentBackoff = maxBackoff
					}
					continue
				}
			}
			tflog.Error(ctx, "Failed to check cloud status", map[string]any{"error": err.Error()})
			return fmt.Errorf("failed to check cloud status: %w", err)
		}

		var cloudResp CloudResponse
		if err := json.Unmarshal(bodyBytes, &cloudResp); err != nil {
			return fmt.Errorf("failed to parse cloud response: %w", err)
		}

		status := cloudResp.Result.Status
		state := cloudResp.Result.State

		tflog.Info(ctx, "Cloud status check", map[string]any{"poll_count": pollCount, "status": status, "state": state})

		if status == "ready" && state == "ACTIVE" {
			tflog.Info(ctx, "Cloud is ready", map[string]any{"poll_count": pollCount})
			return nil
		}

		// VERIFICATION_FAILED is the backend's terminal failure state (CloudState); it
		// reports status "ready" alongside it, so the state is what identifies it.
		if status == "failed" || state == "FAILED" || state == "VERIFICATION_FAILED" {
			tflog.Error(ctx, "Cloud creation failed", map[string]any{"status": status, "state": state})
			return fmt.Errorf("cloud creation failed with status: %s, state: %s", status, state)
		}

		tflog.Debug(ctx, "Cloud not ready yet, waiting before next poll", map[string]any{"backoff": currentBackoff.String()})

		select {
		case <-ctx.Done():
			tflog.Error(ctx, "Context cancelled while waiting for cloud")
			return ctx.Err()
		case <-time.After(currentBackoff):
			// Increase backoff for next iteration
			currentBackoff = time.Duration(float64(currentBackoff) * backoffFactor)
			if currentBackoff > maxBackoff {
				currentBackoff = maxBackoff
			}
		}
	}

	tflog.Error(ctx, "Timeout waiting for cloud to be ready", map[string]any{"poll_count": pollCount})
	return fmt.Errorf("timeout waiting for cloud to be ready")
}
