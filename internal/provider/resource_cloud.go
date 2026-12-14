package provider

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/hashicorp/terraform-plugin-framework-timeouts/resource/timeouts"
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
	_ resource.Resource                   = &CloudResource{}
	_ resource.ResourceWithConfigure      = &CloudResource{}
	_ resource.ResourceWithImportState    = &CloudResource{}
	_ resource.ResourceWithValidateConfig = &CloudResource{}
	_ resource.ResourceWithModifyPlan     = &CloudResource{}
)

// NewCloudResource returns a new cloud resource.
func NewCloudResource() resource.Resource {
	return &CloudResource{}
}

// CloudResource defines the resource implementation.
type CloudResource struct {
	client *Client
}

// CloudResourceModel describes the resource data model.
type CloudResourceModel struct {
	// Common fields
	ID                     types.String `tfsdk:"id"`
	Name                   types.String `tfsdk:"name"`
	CloudProvider          types.String `tfsdk:"cloud_provider"`
	ComputeStack           types.String `tfsdk:"compute_stack"`
	Region                 types.String `tfsdk:"region"`
	IsPrivateCloud         types.Bool   `tfsdk:"is_private_cloud"`
	AutoAddUser            types.Bool   `tfsdk:"auto_add_user"`
	Credentials            types.String `tfsdk:"credentials"`
	LineageTrackingEnabled types.Bool   `tfsdk:"lineage_tracking_enabled"`
	AggregatedLogsEnabled  types.Bool   `tfsdk:"aggregated_logs_enabled"`

	// Provider-specific configurations (nested)
	AWSConfig        types.Object `tfsdk:"aws_config"`
	GCPConfig        types.Object `tfsdk:"gcp_config"`
	AzureConfig      types.Object `tfsdk:"azure_config"`
	KubernetesConfig types.Object `tfsdk:"kubernetes_config"`

	// Storage configurations
	ObjectStorage types.Object `tfsdk:"object_storage"`
	FileStorage   types.Object `tfsdk:"file_storage"`

	// Computed fields
	IsEmptyCloud    types.Bool   `tfsdk:"is_empty_cloud"`
	CloudResourceID types.String `tfsdk:"cloud_resource_id"`

	Timeouts timeouts.Value `tfsdk:"timeouts"`
}

// AzureConfigModel represents Azure-specific configuration. See AzureConfig
// in models.go for why tenant_id is the only field.
type AzureConfigModel struct {
	TenantID types.String `tfsdk:"tenant_id"`
}

// cloudNameImmutablePlanModifier enforces that a cloud's name cannot change
// after creation, as a clear plan-time error instead of either of the two
// wrong outcomes: RequiresReplace would destroy a live cloud on a mere
// upgrade for anyone whose .tf already has a stale/mismatched name (they are
// currently protected by Update's apply-time 405, silently relying on it);
// letting it through to Update would just 405 again with no useful message,
// since the API has no endpoint that renames a cloud at all.
type cloudNameImmutablePlanModifier struct{}

func (m cloudNameImmutablePlanModifier) Description(ctx context.Context) string {
	return "Cloud name is immutable after creation; changing it is a plan-time error, not an update or a replacement."
}

func (m cloudNameImmutablePlanModifier) MarkdownDescription(ctx context.Context) string {
	return m.Description(ctx)
}

func (m cloudNameImmutablePlanModifier) PlanModifyString(ctx context.Context, req planmodifier.StringRequest, resp *planmodifier.StringResponse) {
	// No established prior name to protect: a fresh create, or state not yet
	// populated (e.g. immediately post-import before the first Read).
	if req.StateValue.IsNull() || req.StateValue.IsUnknown() {
		return
	}
	if req.PlanValue.IsUnknown() {
		return
	}
	if req.PlanValue.ValueString() != req.StateValue.ValueString() {
		resp.Diagnostics.AddAttributeError(
			req.Path,
			"Cloud Name Is Immutable",
			fmt.Sprintf(
				"cloud name is immutable after creation; to rename, destroy and recreate deliberately. current name: %q, requested name: %q.",
				req.StateValue.ValueString(), req.PlanValue.ValueString(),
			),
		)
	}
}

// Metadata returns the resource type name.
func (r *CloudResource) Metadata(ctx context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_cloud"
}

// Schema defines the resource schema.
func (r *CloudResource) Schema(ctx context.Context, req resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		// v1: mount_targets converted from a block to a list-of-objects
		// attribute, and the 5 inert kubernetes_config bookkeeping fields
		// were removed - see resource_cloud_upgrade.go's v0->v1 UpgradeState.
		// v3: enable_lineage_tracking/enable_log_ingestion renamed to
		// lineage_tracking_enabled/aggregated_logs_enabled for uniform
		// <noun>_enabled naming across all 3 boolean toggles on this
		// resource - see resource_cloud_upgrade.go's v2->v3 UpgradeState.
		// The plural anyscale_clouds data source (which matched the
		// backend's own is_aggregated_logs_enabled before this rename) also
		// adopts aggregated_logs_enabled here, for the same reason.
		// v4: is_default removed. It mirrored volatile org-level state
		// (which cloud is the org default) as a per-cloud Computed bool with
		// no safe plan-modifier story - either it stays unpinned (correct,
		// but shows known-after-apply noise whenever any other attribute on
		// the same cloud genuinely updates) or it gets pinned via
		// UseStateForUnknown (eliminates the noise, but a live resource.Test
		// confirmed this causes a real "Provider produced inconsistent
		// result after apply" crash if the org default flips out of band
		// while a concurrent update to the same cloud is in flight). The
		// value is still correctly and safely observable via the
		// anyscale_cloud/anyscale_clouds data sources' own is_default (the
		// same auth-independent GET /clouds path this resource used) - see
		// resource_cloud_upgrade.go's v3->v4 UpgradeState and CHANGELOG.md
		// for the full rationale and migration note.
		Version:             4,
		MarkdownDescription: "Manages an Anyscale Cloud. Supports both all-in-one pattern (embedded configs) and empty cloud pattern (resources added separately via anyscale_cloud_resource). If a cloud with the same `name` already exists at apply time (for example, recovering from an interrupted create), this resource adopts it into Terraform state instead of creating a duplicate. If more than one cloud shares that name, create fails and lists the candidates: rename or delete the duplicates, or import the one you want to manage. A deletion-protected hosted cloud (`anymgd-`) fails destroy with a 409; see [Deleting a cloud](../guides/cloud-resources.md#deleting-a-cloud).",

		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "The unique identifier of the cloud.",
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
				},
			},

			// ─── Common Fields ────────────────────────────────────
			"name": schema.StringAttribute{
				Required:            true,
				MarkdownDescription: "The name of the cloud. Immutable after creation: the API has no endpoint to rename a cloud, so changing this produces a plan-time error rather than an update or a replacement.",
				PlanModifiers: []planmodifier.String{
					cloudNameImmutablePlanModifier{},
				},
			},

			"cloud_provider": schema.StringAttribute{
				Optional:            true,
				Computed:            true,
				MarkdownDescription: "Cloud provider: AWS, GCP, or AZURE. Inferred from whichever of aws_config/gcp_config/azure_config is set. An empty cloud, or one with only kubernetes_config, must set it to match the anyscale_cloud_resource you attach: it otherwise defaults to AWS, changing it later replaces the cloud, and on an empty VM cloud services then fail. AZURE supports K8S only (AKS); azure_config with any other compute_stack is a plan-time error. GENERIC is not yet supported.",
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.RequiresReplace(),
					stringplanmodifier.UseStateForUnknown(),
				},
			},

			"compute_stack": schema.StringAttribute{
				Optional:            true,
				Computed:            true,
				MarkdownDescription: "Compute stack type: VM or K8S. Required when using embedded config (aws_config, gcp_config, or kubernetes_config). When omitted, this reflects the primary resource's stack (typically VM). Kubernetes status is fixed at creation: for a K8S cloud whose resources attach separately, set `K8S` here on the parent. Changing it replaces the cloud.",
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.RequiresReplace(),
					stringplanmodifier.UseStateForUnknown(),
				},
				Validators: []validator.String{
					stringvalidator.OneOf("VM", "K8S"),
				},
			},

			"region": schema.StringAttribute{
				Optional:            true,
				Computed:            true,
				MarkdownDescription: "The region where the cloud is deployed. Inferred only from the availability zones in `aws_config.subnet_ids_to_az`, and defaults to us-east-1 for an empty cloud; every other cloud (GCP, Kubernetes, or AWS with `subnet_ids`) must set it explicitly. For AWS, Anyscale does not support the China or GovCloud partitions.",
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.RequiresReplace(),
					stringplanmodifier.UseStateForUnknown(),
				},
			},

			"is_private_cloud": schema.BoolAttribute{
				Optional:            true,
				Computed:            true,
				Default:             booldefault.StaticBool(false),
				MarkdownDescription: "Whether this cloud is private - the equivalent of `anyscale cloud register --private-network`, which places Ray clusters in private subnets. Self-asserted: the value is sent as-is and nothing validates or provisions private connectivity, so `true` without it already in place plans and applies cleanly but clusters may be unreachable. Changing it replaces the cloud.",
				PlanModifiers: []planmodifier.Bool{
					boolplanmodifier.RequiresReplace(),
				},
			},

			"auto_add_user": schema.BoolAttribute{
				Optional:            true,
				Computed:            true,
				Default:             booldefault.StaticBool(false),
				DeprecationMessage:  legacyAutoAddUserDeprecation,
				MarkdownDescription: legacyRBACAttributeNote + "Whether to automatically add users to this cloud. While enabled, the backend refuses to leave any user without cloud access, so revoking a specific user's access to this cloud fails until it is disabled.",
			},

			"credentials": schema.StringAttribute{
				Optional:            true,
				Sensitive:           true,
				MarkdownDescription: "Cloud credentials: the AWS IAM role ARN, or for GCP a JSON object with provider_id, project_id and service_account_email. Optional: derived from the config blocks when omitted (see [Credentials handling](../guides/cloud-resources.md#credentials-handling)). Changing it replaces the cloud, except the first value set after `terraform import`, which is recorded in state without being sent (see [Importing an existing cloud](../guides/cloud-resources.md#importing-an-existing-cloud)).",
				PlanModifiers: []planmodifier.String{
					RequiresReplaceUnlessUnrecoverable("credentials", "cloud"),
				},
			},

			"lineage_tracking_enabled": schema.BoolAttribute{
				Optional:            true,
				Computed:            true,
				Default:             booldefault.StaticBool(false),
				MarkdownDescription: "Whether lineage tracking is enabled for this cloud. Previously named `enable_lineage_tracking`; see CHANGELOG.md and [Naming differences](../guides/cloud-resources.md#naming-differences-between-resources-and-data-sources).",
			},

			"aggregated_logs_enabled": schema.BoolAttribute{
				Optional:            true,
				Computed:            true,
				Default:             booldefault.StaticBool(false),
				MarkdownDescription: "Whether aggregated log ingestion is enabled for this cloud. Previously named `enable_log_ingestion`; see CHANGELOG.md and [Naming differences](../guides/cloud-resources.md#naming-differences-between-resources-and-data-sources).",
			},

			// ─── Computed Fields ──────────────────────────────────
			"is_empty_cloud": schema.BoolAttribute{
				Computed:            true,
				MarkdownDescription: "Whether this cloud was created without embedded resource configuration. Use anyscale_cloud_resource to attach resources separately.",
				PlanModifiers: []planmodifier.Bool{
					boolplanmodifier.UseStateForUnknown(),
				},
			},

			"cloud_resource_id": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "The ID of this cloud's default resource, assigned by Anyscale at registration. For a K8S cloud, pass it to the Anyscale operator at install as `global.cloudDeploymentId` in its Helm values (the key's name predates this ID). Populated for both the all-in-one and multi-resource patterns, and stable for the cloud's life.",
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
				},
			},
		},

		Blocks: map[string]schema.Block{
			// ─── AWS Configuration ────────────────────────────────
			"aws_config": schema.SingleNestedBlock{
				MarkdownDescription: "AWS-specific configuration. Required when cloud_provider is AWS and using all-in-one pattern. See the [Anyscale AWS cloud configuration documentation](https://docs.anyscale.com/clouds/aws/configure) for the full set of resources Anyscale expects (VPC, subnets, IAM roles, security groups) and how they map to the fields below.",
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
						MarkdownDescription: "Map of subnet ID to availability zone (e.g., {\"subnet-123\": \"us-east-2a\"}). Preferred over `subnet_ids` and used instead of it when both are set. The only subnet form that can change after creation: a change applies in place with each subnet paired to the zone named here, and apply reverts a subnet change made outside Terraform. VPC membership and capacity are not verified by the provider. Also the source for inferring `region` on AWS. VM compute only: rejected on a Kubernetes cloud, whose networking comes from `kubernetes_config.zones`.",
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
							stringplanmodifier.RequiresReplace(),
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
						MarkdownDescription: "External ID Anyscale passes when assuming the control-plane role; it must match the role's trust policy. Start it with your organization ID (e.g. `org_1234567890abcdef-1234567890abcdef`): with any other value, services on the cloud cannot run (clusters still do), and creating the cloud warns at plan. Changing it replaces the cloud. See the [Anyscale AWS IAM documentation](https://docs.anyscale.com/iam/aws) for the full trust policy.",
						PlanModifiers: []planmodifier.String{
							stringplanmodifier.RequiresReplace(),
						},
					},
					"memorydb_cluster_name": schema.StringAttribute{
						Optional:            true,
						MarkdownDescription: "MemoryDB cluster name for Ray GCS fault tolerance. See the [Anyscale head node fault tolerance documentation](https://docs.anyscale.com/administration/resource-management/head-node-fault-tolerance) for cluster requirements.",
						PlanModifiers: []planmodifier.String{
							stringplanmodifier.RequiresReplace(),
						},
					},
					"memorydb_cluster_arn": schema.StringAttribute{
						Optional:            true,
						Computed:            true,
						MarkdownDescription: "MemoryDB cluster ARN. Derived from `memorydb_cluster_name` when unset (recorded at create, recovered at import); set it only to pin a value. See the [Anyscale head node fault tolerance documentation](https://docs.anyscale.com/administration/resource-management/head-node-fault-tolerance) for cluster requirements.",
						PlanModifiers: []planmodifier.String{
							stringplanmodifier.UseStateForUnknown(),
							stringplanmodifier.RequiresReplace(),
						},
					},
					"memorydb_cluster_endpoint": schema.StringAttribute{
						Optional:            true,
						Computed:            true,
						MarkdownDescription: "MemoryDB cluster endpoint address, formatted as `<name>.<random>.clustercfg.memorydb.<region>.amazonaws.com:6379`. Requires TLS: use a `rediss://` prefix. Derived from `memorydb_cluster_name` when unset, like `memorydb_cluster_arn`; set it only to pin a value. Conflicts with `kubernetes_config.redis_endpoint` (the backend rejects more than one GCS fault-tolerance store per cloud). See the [Anyscale head node fault tolerance documentation](https://docs.anyscale.com/administration/resource-management/head-node-fault-tolerance) for cluster requirements.",
						PlanModifiers: []planmodifier.String{
							stringplanmodifier.UseStateForUnknown(),
							stringplanmodifier.RequiresReplace(),
						},
					},
				},
			},

			// ─── GCP Configuration ────────────────────────────────
			"gcp_config": schema.SingleNestedBlock{
				MarkdownDescription: "GCP-specific configuration. Required when cloud_provider is GCP and using all-in-one pattern. See the [Anyscale GCP cloud configuration documentation](https://docs.anyscale.com/clouds/gcp/configure) for the full set of resources Anyscale expects (VPC, subnets, service accounts, firewall policies) and how they map to the fields below.",
				Attributes: map[string]schema.Attribute{
					"project_id": schema.StringAttribute{
						Optional:            true,
						MarkdownDescription: "The GCP project ID.",
						PlanModifiers: []planmodifier.String{
							stringplanmodifier.RequiresReplace(),
						},
					},
					"host_project_id": schema.StringAttribute{
						Optional:            true,
						MarkdownDescription: "The host project ID for shared VPCs (optional).",
						PlanModifiers: []planmodifier.String{
							stringplanmodifier.RequiresReplace(),
						},
					},
					"provider_name": schema.StringAttribute{
						Optional:            true,
						MarkdownDescription: "Workload Identity Federation provider name (e.g., projects/123456789/locations/global/workloadIdentityPools/anyscale-pool/providers/anyscale-provider).",
						PlanModifiers: []planmodifier.String{
							stringplanmodifier.RequiresReplace(),
						},
					},
					"vpc_name": schema.StringAttribute{
						Optional:            true,
						MarkdownDescription: "The VPC network name.",
						PlanModifiers: []planmodifier.String{
							stringplanmodifier.RequiresReplace(),
						},
					},
					"subnet_names": schema.ListAttribute{
						ElementType:         types.StringType,
						Optional:            true,
						MarkdownDescription: "List of subnet names within the VPC for Anyscale resources. VM compute only: GKE networking comes from `kubernetes_config.zones`, so setting this on a Kubernetes cloud is rejected at plan time. More than one subnet is supported; Anyscale spreads instances across them.",
					},
					"controlplane_service_account_email": schema.StringAttribute{
						Optional:            true,
						MarkdownDescription: "Service account email for Anyscale control plane (cross-project access). See the [Anyscale Google Cloud IAM documentation](https://docs.anyscale.com/iam/google-cloud) for the roles this service account needs.",
						PlanModifiers: []planmodifier.String{
							stringplanmodifier.RequiresReplace(),
						},
					},
					"dataplane_service_account_email": schema.StringAttribute{
						Optional:            true,
						MarkdownDescription: "Service account email for Ray cluster nodes (data plane). See the [Anyscale Google Cloud IAM documentation](https://docs.anyscale.com/iam/google-cloud) for the roles this service account needs.",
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
							stringplanmodifier.RequiresReplace(),
						},
					},
					"memorystore_endpoint": schema.StringAttribute{
						Optional:            true,
						Computed:            true,
						MarkdownDescription: "Memorystore endpoint address. Unlike AWS MemoryDB, Memorystore does not support TLS for this connection. Derived from `memorystore_instance_name` when unset; set it only to pin a value. Conflicts with `kubernetes_config.redis_endpoint` (the backend rejects more than one GCS fault-tolerance store per cloud). See the [Anyscale head node fault tolerance documentation](https://docs.anyscale.com/administration/resource-management/head-node-fault-tolerance) for cluster requirements.",
						PlanModifiers: []planmodifier.String{
							stringplanmodifier.UseStateForUnknown(),
							stringplanmodifier.RequiresReplace(),
						},
					},
				},
			},

			// ─── Azure Configuration ──────────────────────────────
			"azure_config": schema.SingleNestedBlock{
				MarkdownDescription: "Azure-specific configuration. Required when cloud_provider is AZURE. Azure clouds are Kubernetes-only (AKS), so compute_stack must be \"K8S\"; azure_config with any other compute_stack is a plan-time error. Unlike aws_config/gcp_config it has a single field: AKS creates no VNet/subnet of its own, and authentication is operator workload-identity federation (see kubernetes_config.anyscale_operator_iam_identity).",
				Attributes: map[string]schema.Attribute{
					"tenant_id": schema.StringAttribute{
						Optional:            true,
						MarkdownDescription: "The Azure tenant ID (maps to the Anyscale API's AzureConfig.tenant_id, and the CLI's `--azure-tenant-id`).",
						PlanModifiers: []planmodifier.String{
							stringplanmodifier.RequiresReplace(),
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
						MarkdownDescription: "Bucket region, if different from the cloud's region. Updated in place. A value equal to the cloud's own region is equivalent to leaving it unset: the backend cannot store the two apart, and both read back as null. A cloud from an older provider version with a null value reconciles with a one-time in-place update, never a replace.",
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
						MarkdownDescription: "The file storage ID (EFS ID, Filestore name, etc.).",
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
						MarkdownDescription: "Name of a Kubernetes PersistentVolumeClaim to mount for shared storage (Kubernetes cloud resources only). Mutually exclusive with `csi_ephemeral_volume_driver` - the backend rejects both being set. Also mutually exclusive with `mount_path`, which has no effect once this is set.",
						Validators: []validator.String{
							stringvalidator.ConflictsWith(
								path.MatchRoot("file_storage").AtName("csi_ephemeral_volume_driver"),
								path.MatchRoot("file_storage").AtName("mount_path"),
							),
						},
					},
					"csi_ephemeral_volume_driver": schema.StringAttribute{
						Optional:            true,
						MarkdownDescription: "CSI driver name for an ephemeral inline volume to use for shared storage (Kubernetes cloud resources only). Mutually exclusive with `persistent_volume_claim` - the backend rejects both being set. Also mutually exclusive with `mount_path`, which has no effect once this is set.",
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
						MarkdownDescription: "Mount targets, each an address with an optional zone: the NFS-style mechanism, mutually exclusive with `persistent_volume_claim`/`csi_ephemeral_volume_driver`. Derived from `file_storage_id` when unset (and re-derived when that ID changes); set it only to pin a value, e.g. a sibling EFS/Filestore module output (see the aws-vm/gcp-vm examples). `file_storage` is not refreshed on read, so this is a create/import-time snapshot and `terraform plan` warns if the address later changes; see [Importing an existing cloud](../guides/cloud-resources.md#importing-an-existing-cloud). Applying a new value corrects state in place; if config already equals the stale value, re-import.",
						PlanModifiers: []planmodifier.List{
							fileStorageDerivedListModifier{},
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
				CreateDescription: "Maximum time to wait for a newly created cloud to become ready (e.g. `20m`, `1h`). Defaults to `30m`. Purely local to this provider - never sent to or read from the Anyscale API.",
				Delete:            true,
				DeleteDescription: "Maximum time for destroy, including tearing down the cloud's service load balancers. Defaults to `30m`.",
			}),
		},
	}
}

// Configure adds the provider configured client to the resource.
func (r *CloudResource) Configure(ctx context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	if client, ok := clientFromProviderData(req.ProviderData, "Unexpected Resource Configure Type", &resp.Diagnostics); ok {
		r.client = client
	}
}

// ValidateConfig rejects, at plan time, configuration the provider can already
// tell is unsupported (AZURE VM, GENERIC, AWS mount_path, Kubernetes-only
// networking fields). It mirrors buildProviderConfig's AZURE/GENERIC rejection
// rather than replacing it: this is the plan-time preview for values already
// known in the config, while Create runs buildProviderConfig before it posts the
// cloud (see embeddedCreateRequirementError), so a provider value that is still
// unknown at plan time also fails before any cloud exists. The create-only
// requirements (compute_stack, region, required blocks) are checked in
// ModifyPlan instead, because ValidateConfig also runs for an existing cloud,
// whose omitted compute_stack and region come from state.
//
// Scoped to exactly the configurations that would reach buildProviderConfig:
// hasEmbeddedCloudConfig must be true (an empty cloud - no aws_config/
// gcp_config/azure_config/kubernetes_config at all - never calls
// addCloudResource, so cloud_provider=AZURE/GENERIC on a genuinely empty
// cloud is harmless and left alone here, matching today's real, working
// behavior for that pattern).
func (r *CloudResource) ValidateConfig(ctx context.Context, req resource.ValidateConfigRequest, resp *resource.ValidateConfigResponse) {
	var data CloudResourceModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &data)...)
	if resp.Diagnostics.HasError() {
		return
	}

	if !hasEmbeddedCloudConfig(&data) {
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

// ─── Helper Functions ─────────────────────────────────────────────────────────

// generateRandomString generates a random alphanumeric string of the given length
func generateRandomString(length int) string {
	const charset = "abcdefghijklmnopqrstuvwxyz0123456789"
	b := make([]byte, length)
	if _, err := rand.Read(b); err != nil {
		// Fallback to a simple timestamp-based string on error
		return fmt.Sprintf("fallback-%d", time.Now().UnixNano())
	}
	for i := range b {
		b[i] = charset[int(b[i])%len(charset)]
	}
	return string(b)
}

// regionRequiredForCreateError returns a diagnostic-ready error for an
// all-in-one create whose region could not be determined by the time
// addCloudResource is about to be called. A non-empty region
// produces no error.
func regionRequiredForCreateError(region string) (summary, detail string, hasError bool) {
	if region != "" {
		return "", "", false
	}
	return "Region Could Not Be Determined", "region could not be determined; set region explicitly on the anyscale_cloud.", true
}

// multipleCloudsWithNameError signals findCloudByName's ambiguity case: 2+ clouds share the
// given name, and the adopt path must hard-stop rather than guess which one to attach
// Terraform management to. Distinguished from findCloudByName's other errors (network, parse,
// non-2xx) via errors.As, not string-matching, so Create() can treat this case as a hard error
// while still treating everything else as the existing lenient "warn and fall through to a
// fresh create" case.
//
// Every other by-name site in this provider (data_source_cloud.go, cloud_helpers.go's
// ResolveCloudNameToID, data_source_compute_config.go, api_helpers.go's PickMostRecentMatch
// itself) warns and silently picks the most recent match. This is deliberately the one
// exception: this lookup gates an ADOPT decision (Create attaches Terraform management to
// whatever ID comes back), so picking the wrong one among duplicates means silently managing
// the wrong live cloud - higher stakes than a read.
type multipleCloudsWithNameError struct {
	name string
	ids  []string
}

func (e *multipleCloudsWithNameError) Error() string {
	return fmt.Sprintf(
		"found %d clouds named %q (ids: %s); refusing to guess which one to adopt - delete or "+
			"rename the duplicates, or if this create is recovering an interrupted apply, "+
			"import the specific cloud you intend to manage with "+
			"`terraform import anyscale_cloud.<name> <id>`",
		len(e.ids), e.name, strings.Join(e.ids, ", "),
	)
}

// findCloudByName looks for an existing cloud with the given name across every page of
// GET /api/v2/clouds. Returns ("", nil) if no cloud has this name, (id, nil) if exactly one
// does, or a *multipleCloudsWithNameError if 2+ do.
func (r *CloudResource) findCloudByName(ctx context.Context, name string) (string, error) {
	results, err := listAllClouds(ctx, r.client, nil)
	if err != nil {
		return "", fmt.Errorf("failed to list clouds: %w", err)
	}

	var matchIDs []string
	for _, cloud := range results {
		if cloud.Name == name {
			matchIDs = append(matchIDs, cloud.ID)
		}
	}

	switch len(matchIDs) {
	case 0:
		return "", nil
	case 1:
		return matchIDs[0], nil
	default:
		return "", &multipleCloudsWithNameError{name: name, ids: matchIDs}
	}
}

// Create creates the resource and sets the initial Terraform state.
func (r *CloudResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan CloudResourceModel

	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}

	name := plan.Name.ValueString()

	// Determine if this is an empty cloud (no embedded config)
	isEmptyCloud := !hasEmbeddedCloudConfig(&plan)

	// Auto-detect cloud provider from config blocks (AWS for an empty cloud)
	provider := plan.CloudProvider.ValueString()
	if provider == "" {
		provider = detectCloudProvider("", plan.AWSConfig, plan.GCPConfig, plan.AzureConfig)
		plan.CloudProvider = types.StringValue(provider)
	}

	// Auto-detect or default region
	region := plan.Region.ValueString()
	computeStack := plan.ComputeStack.ValueString()

	// Extract region from config blocks if not explicitly set
	if region == "" {
		region = inferRegionFromAWSConfig(ctx, plan.AWSConfig)
		// Use placeholder region for empty cloud pattern
		if region == "" && isEmptyCloud {
			region = "us-east-1"
			tflog.Info(ctx, "No region specified for empty cloud, using placeholder", map[string]any{"region": region})
		}
		plan.Region = types.StringValue(region)
	}

	tflog.Info(ctx, "Creating Anyscale Cloud", map[string]any{
		"name":          name,
		"provider":      provider,
		"region":        region,
		"compute_stack": computeStack,
		"is_empty":      isEmptyCloud,
	})

	// Check if a cloud with this name already exists (handles interrupted creates)
	existingCloudID, err := r.findCloudByName(ctx, name)
	var ambiguousCloudErr *multipleCloudsWithNameError
	if errors.As(err, &ambiguousCloudErr) {
		resp.Diagnostics.AddError("Multiple Clouds Found", ambiguousCloudErr.Error())
		return
	} else if err != nil {
		// Fail closed: creating without knowing whether a cloud with this name exists would
		// turn a transient list failure into a duplicate cloud instead of an adoption.
		AddAPIError(&resp.Diagnostics, fmt.Sprintf("check for an existing cloud named %q before creating one; no cloud was created, retry the apply", name), err)
		return
	} else if existingCloudID != "" {
		tflog.Info(ctx, "Found existing cloud, adopting", map[string]any{"name": name, "id": existingCloudID})
		plan.ID = types.StringValue(existingCloudID)
		plan.IsEmptyCloud = types.BoolValue(isEmptyCloud)

		// Same unknown-to-null init as the fresh-create path below (search
		// "Initialize CloudResourceID"): an empty cloud has no resource id,
		// and for a cloud with resources readCloudState's backfill below
		// overwrites this with the real id. Either way the State.Set below
		// must never persist an unknown value.
		if plan.CloudResourceID.IsUnknown() {
			plan.CloudResourceID = types.StringNull()
		}

		// Capture the configured settings BEFORE readCloudState overwrites
		// the model with the adopted cloud's real values: if the
		// configuration asks for a different value than the adopted cloud
		// holds, the settings are PUT so the apply does not end as an
		// inconsistent result. This provider did not create the cloud, so a
		// failure here is only ever a warning - never a delete.
		configured := cloudSettingsOf(plan)

		// Read the existing cloud to populate state
		if _, err := r.readCloudState(ctx, existingCloudID, &plan, nil); err != nil {
			AddAPIError(&resp.Diagnostics, "read existing cloud "+existingCloudID, err)
			return
		}
		r.resolveAdoptedDerivedFields(ctx, existingCloudID, &plan, &resp.Diagnostics)
		if resp.Diagnostics.HasError() {
			return
		}

		r.reconcileAdoptedCloudSettings(ctx, existingCloudID, &plan, configured, &resp.Diagnostics)

		resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
		return
	}

	// Every check that depends only on local values runs before the POST, so a config that cannot
	// succeed fails here instead of after a real cloud exists. A cloud adopted above skips these:
	// it already exists and nothing is created.
	if !isEmptyCloud {
		if summary, detail, bad := embeddedCreateRequirementError(ctx, &plan, provider, computeStack, region); bad {
			resp.Diagnostics.AddError(summary, detail)
			return
		}
	}

	// Get or generate credentials
	credentials, wasPlaceholder, err := r.getOrGenerateCredentials(ctx, &plan, provider, isEmptyCloud)
	if err != nil {
		resp.Diagnostics.AddError("Credentials Error", err.Error())
		return
	}
	// A placeholder is expected and silent for a pure empty cloud (BYOC -
	// real credentials attach later via anyscale_cloud_resource). It's
	// suspicious for an all-in-one cloud: the user supplied a config block
	// but we still couldn't derive a credential from it, most likely a
	// forgotten IAM role/service-account field - warn instead of silently
	// submitting a cloud that can never actually provision anything.
	if wasPlaceholder && !isEmptyCloud {
		resp.Diagnostics.AddWarning(
			"Placeholder Credentials Generated",
			"No credentials were provided, and none could be derived from the aws_config/gcp_config/azure_config block; "+
				"a placeholder credential was generated so the apply could proceed. This cloud will not have valid "+
				"infrastructure access until you set the credentials attribute explicitly, or supply the field the "+
				"provider derives it from (e.g. aws_config.controlplane_iam_role_arn, or the GCP/Azure equivalents).",
		)
	}

	// Step 1: Create the cloud with minimal required fields.
	//
	// is_private_cloud is set here rather than via a post-create
	// reconciliation step (contrast Step 4 below): the backend has no update
	// route for it, so this call is the only chance.
	createReq := CreateCloudRequest{
		Name:           name,
		Provider:       provider,
		Region:         region,
		Credentials:    credentials,
		ComputeStack:   computeStack,
		IsK8s:          isK8sComputeStack(computeStack),
		IsPrivateCloud: plan.IsPrivateCloud.ValueBool(),
	}

	// is_private_service_cloud mirrors is_private_cloud, but ONLY for GCP -
	// exactly matching the CLI, where register_gcp_cloud always sends both
	// (even when false) and register_aws_cloud/register_azure_or_generic_cloud
	// never reference the field at all. Left nil (omitted from the request)
	// for every other provider so is_private_cloud is the only signal there,
	// not just a value fix - matching field-for-field, not just behaviorally.
	if strings.ToUpper(provider) == "GCP" {
		isPrivateServiceCloud := plan.IsPrivateCloud.ValueBool()
		createReq.IsPrivateServiceCloud = &isPrivateServiceCloud
	}

	// The cloud record's own external_id is what the services load balancer
	// assumes the control-plane role with; when it is null the backend falls
	// back to the cloud ID, which the role's trust policy rejects. Sent for AWS
	// when set, as the CLI's register_aws_cloud does, but only when it starts
	// with the organization ID: the API refuses any other value here, and
	// sending one would fail a create that works without it (ModifyPlan warns
	// instead). The API cannot change it after create.
	if strings.ToUpper(provider) == "AWS" {
		if externalID, ok := cloudLevelExternalID(ctx, plan.AWSConfig); ok {
			createReq.ExternalID = &externalID
		}
	}

	jsonData, err := json.Marshal(createReq)
	if err != nil {
		resp.Diagnostics.AddError("JSON Marshal Error", err.Error())
		return
	}

	// Log sanitized request (redact sensitive fields like credentials)
	tflog.Debug(ctx, "POST /api/v2/clouds", map[string]any{"request": SanitizeJSONForLog(string(jsonData))})

	cloudResp, err := DoRequestAndParse[CloudResponse](ctx, r.client, "POST", "/api/v2/clouds",
		strings.NewReader(string(jsonData)), http.StatusCreated, http.StatusOK)
	if err != nil {
		tflog.Error(ctx, "Failed to create cloud", map[string]any{"error": err.Error()})
		AddAPIError(&resp.Diagnostics, "create cloud", err)
		return
	}
	tflog.Debug(ctx, "POST /api/v2/clouds succeeded", map[string]any{"cloud_id": cloudResp.Result.ID})

	cloudID := cloudResp.Result.ID
	plan.ID = types.StringValue(cloudID)
	plan.IsEmptyCloud = types.BoolValue(isEmptyCloud)

	// Initialize CloudResourceID to known null the same way: a genuinely empty
	// cloud never calls addCloudResource below and has no resource yet, so
	// null is correct there; for the all-in-one path, addCloudResource
	// overwrites this with the real id once add_resource succeeds. Needed so
	// the early State.Set immediately below never persists an unknown value.
	if plan.CloudResourceID.IsUnknown() {
		plan.CloudResourceID = types.StringNull()
	}

	// compute_stack may still be unknown here (e.g. omitted on an empty cloud).
	// The create response already reports the backend's resolved value, so use
	// it directly instead of guessing - the partial state saved below then
	// matches what readCloudState would report anyway.
	if plan.ComputeStack.IsUnknown() {
		if cloudResp.Result.ComputeStack != "" {
			plan.ComputeStack = types.StringValue(cloudResp.Result.ComputeStack)
		} else {
			plan.ComputeStack = types.StringValue("VM")
		}
	}

	// memorydb_cluster_arn/memorydb_cluster_endpoint/memorystore_endpoint/
	// mount_targets are now Computed - if config omitted them, they are
	// still Unknown here (add_resource, which resolves them, hasn't run yet
	// at this point for the all-in-one path). Resolve to a safe null
	// placeholder so the early State.Set below never persists an Unknown
	// value; addCloudResource's own merge (mergeAWSDerivedFields/
	// mergeGCPDerivedFields/mergeFileStorageDerivedFields with the real
	// response) overwrites this placeholder once add_resource succeeds.
	// object_storage.region is NOT in this set - it stays Optional (not
	// Computed); its import replace-loop fix is regionSemanticEqualPlanModifier
	// (see the schema), a plan-time fix with no merge/derive step needed.
	if awsConfig, d := mergeAWSDerivedFields(plan.AWSConfig, nil); !d.HasError() {
		plan.AWSConfig = awsConfig
	} else {
		resp.Diagnostics.Append(d...)
	}
	if gcpConfig, d := mergeGCPDerivedFields(plan.GCPConfig, nil); !d.HasError() {
		plan.GCPConfig = gcpConfig
	} else {
		resp.Diagnostics.Append(d...)
	}
	if fileStorage, d := mergeFileStorageDerivedFields(plan.FileStorage, nil, true); !d.HasError() {
		plan.FileStorage = fileStorage
	} else {
		resp.Diagnostics.Append(d...)
	}

	// Persist state now that the cloud exists remotely, before any subsequent
	// step (add_resource, wait, read-back) that can fail. Without this, a
	// mid-create failure below would leave the cloud orphaned in the backend
	// with no Terraform record to destroy it.
	//
	// Only this fresh-create path is marked. The adopt-by-name path above takes
	// over a cloud this provider did not create, so it stays unmarked like an
	// imported one.
	MarkCreatedByTerraform(ctx, resp)
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}

	tflog.Info(ctx, "Cloud created successfully", map[string]any{"id": cloudID, "name": name})

	// Step 1b: apply every configured cloud-level setting NOW, while the
	// cloud is still empty - before add_resource, before the readiness wait,
	// on empty clouds too. Every settings refusal this provider has seen
	// (converted-org auto_add_user, the lineage_tracking 403) fires at this
	// point, and the rollback DELETE is at its cheapest: no resources have
	// been added, nothing has been waited on. These settings are NOT part of
	// CreateCloudRequest/add_resource - the backend only exposes them via
	// their own single-field PUT routes (the same ones Update calls), and a
	// freshly created cloud reports all three false (confirmed against the
	// real API, 2026-11-09): each PUT goes out only where the plan holds
	// true.
	//
	// A failure here must never taint: the framework taints on ANY Create
	// error once state is set, and a tainted cloud is destroyed and
	// recreated by the next apply. So a refused setting rolls the whole
	// create back - DELETE, remove from state, error - while the DELETE is
	// still free, and if even that DELETE fails, downgrades to a warning and
	// lets the create finish (see docs/decisions/cloud-create-settings-
	// atomicity, Revision 2026-11-09).
	failedSettings := map[string]bool{}
	setting, settingErr := r.applyCreateCloudSettings(ctx, cloudID, &plan, failedSettings)
	if settingErr != nil {
		if refusal := autoAddUserRefusalFor(setting, settingErr); refusal != nil {
			if r.undoCreateRefusedAutoAddUser(ctx, cloudID, settingErr, refusal, resp) {
				return
			}
			// The rollback delete failed; the helper has already added the
			// exit-(b) warning. Finish the create with the configured
			// (refused) value recorded in state.
		} else if delErr := r.deleteJustCreatedCloud(ctx, cloudID); delErr == nil {
			resp.State.RemoveResource(ctx)
			resp.Diagnostics.AddError("Cloud Not Created",
				fmt.Sprintf("Cloud %s was not created: applying %s failed: %s. Nothing was left behind. Fix the configuration and apply again.",
					name, setting, settingErr.Error()))
			return
		} else {
			addAppliedSettingWarning(&resp.Diagnostics, cloudID, "created", setting, settingErr,
				fmt.Sprintf("rolling the create back by deleting the cloud also failed (%s)", extractAPIErrorDetail(delErr)))
			// Exit (b): the create finishes; state records the configured
			// value for the refused setting (reapplySettingsAfterReadback
			// skips it, so the warning's account stands until the next
			// refresh).
		}
	}

	if isEmptyCloud {
		// Skip add_resource call - resources will be added via anyscale_cloud_resource
		tflog.Info(ctx, "Created empty cloud - resources should be added via anyscale_cloud_resource", map[string]any{"id": cloudID})

		// Read back to get final state, then re-attempt any setting the
		// backend did not hold after all.
		plannedSettings := cloudSettingsOf(plan)
		if _, err := r.readCloudState(ctx, cloudID, &plan, nil); err != nil {
			AddAPIError(&resp.Diagnostics, "read cloud", err)
			return
		}
		reapplySettingsAfterReadback(ctx, r, cloudID, &plan, plannedSettings, failedSettings, &resp.Diagnostics)

		resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
		return
	}

	// Step 2: Build and add cloud resource/deployment
	if err := r.addCloudResource(ctx, &plan, cloudID, provider, computeStack); err != nil {
		AddAPIError(&resp.Diagnostics, "add the resource to cloud "+cloudID, err)
		return
	}

	// Step 3: Wait for cloud to be ready
	createTimeout, timeoutDiags := plan.Timeouts.Create(ctx, 30*time.Minute)
	resp.Diagnostics.Append(timeoutDiags...)
	if resp.Diagnostics.HasError() {
		return
	}
	if err := waitForCloudReady(ctx, r.client, cloudID, createTimeout); err != nil {
		tflog.Error(ctx, "Failed waiting for cloud to be ready", map[string]any{"error": err.Error()})
		resp.Diagnostics.AddError("Wait Error", err.Error())
		return
	}

	tflog.Info(ctx, "Cloud is ready", map[string]any{"id": cloudID})

	// Step 4 (readback): the settings were applied before add_resource
	// (Step 1b). Confirm the backend still holds each one and re-attempt any
	// that drifted, once, during the resource add. A mismatch that survives -
	// or a re-attempt that fails - is a warning, never an error: the create
	// has succeeded for real, and an error here would taint a fully working
	// cloud for a settings drift.
	plannedSettings := cloudSettingsOf(plan)
	if _, err := r.readCloudState(ctx, cloudID, &plan, nil); err != nil {
		AddAPIError(&resp.Diagnostics, "read cloud", err)
		return
	}
	reapplySettingsAfterReadback(ctx, r, cloudID, &plan, plannedSettings, failedSettings, &resp.Diagnostics)

	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

// autoAddUserRefusal is the wording of one 409 the API answers auto_add_user
// with in Create. Both cases roll the create back the same way; only the
// message differs, so retiring a case means deleting its value.
type autoAddUserRefusal struct {
	addError func(*diag.Diagnostics, error, string)
	// outcome closes the error once the cloud was deleted.
	outcome string
	// warnReason opens the warning when the rollback delete also failed.
	warnReason string
}

var (
	// The organization has converted: say to drop auto_add_user.
	convertedAutoAddUserRefusal = &autoAddUserRefusal{
		addError: addOrgConvertedError,
		outcome: "The cloud was not created: Terraform deleted the cloud it had just " +
			"created because Anyscale refused auto_add_user. Set auto_add_user = false or remove it from the configuration, then apply again.",
		warnReason: "Anyscale refuses auto_add_user in this organization",
	}
	// A conversion is running: say to wait it out, the refusal is temporary.
	convertingAutoAddUserRefusal = &autoAddUserRefusal{
		addError: addOrgConvertingError,
		outcome: "The cloud was not created: Terraform deleted the cloud it had just " +
			"created because Anyscale refuses auto_add_user while its conversion to role bindings runs. Retry once the conversion finishes.",
		warnReason: "Anyscale refuses auto_add_user while its conversion runs",
	}
)

// autoAddUserRefusalFor returns the refusal wording when err is an
// organization-mode 409 on auto_add_user, else nil.
func autoAddUserRefusalFor(setting string, err error) *autoAddUserRefusal {
	if setting != "auto_add_user" {
		return nil
	}
	switch {
	case isOrgConvertingConflict(err):
		return convertingAutoAddUserRefusal
	case isOrgConvertedConflict(err):
		return convertedAutoAddUserRefusal
	}
	return nil
}

// undoCreateRefusedAutoAddUser handles an organization refusing auto_add_user
// on a cloud Create just made. The refusal is deterministic, so leaving the
// cloud in state as an ERROR would taint it and the next apply would replace
// it. Instead the cloud is deleted and removed from state, and the next apply
// after the config fix is an ordinary create. Reports whether the cloud was
// deleted and removed from state: when even the delete fails, the caller takes
// exit (b) instead - a warning, the create finishes, and the recorded
// configured value surfaces the conflict again on the next plan as an update
// (which errors without tainting, the same as Update's path).
func (r *CloudResource) undoCreateRefusedAutoAddUser(ctx context.Context, cloudID string, cause error, refusal *autoAddUserRefusal, resp *resource.CreateResponse) bool {
	delErr := r.deleteJustCreatedCloud(ctx, cloudID)
	if delErr == nil {
		tflog.Info(ctx, "Deleted the cloud created in this apply after auto_add_user was refused", map[string]any{"id": cloudID})
		resp.State.RemoveResource(ctx)
		refusal.addError(&resp.Diagnostics, cause, refusal.outcome)
		return true
	}
	tflog.Error(ctx, "Failed to delete the cloud after auto_add_user was refused", map[string]any{"id": cloudID, "error": delErr.Error()})
	addAppliedSettingWarning(&resp.Diagnostics, cloudID, "created", "auto_add_user", cause,
		fmt.Sprintf("%s, and rolling the create back by deleting the cloud also failed (%s)", refusal.warnReason, extractAPIErrorDetail(delErr)))
	return false
}

// cloudSettings holds the three cloud-level boolean settings Create
// reconciles around a create or adoption: auto_add_user,
// lineage_tracking_enabled and aggregated_logs_enabled.
type cloudSettings struct {
	AutoAddUser           types.Bool
	LineageTracking       types.Bool
	AggregatedLogsEnabled types.Bool
}

// cloudSettingsOf snapshots the settings of a model, for comparing against a
// real read-back later without holding the whole model.
func cloudSettingsOf(m CloudResourceModel) cloudSettings {
	return cloudSettings{
		AutoAddUser:           m.AutoAddUser,
		LineageTracking:       m.LineageTrackingEnabled,
		AggregatedLogsEnabled: m.AggregatedLogsEnabled,
	}
}

// settingDiffers reports whether a configured settings value is known (not
// unknown, not null) and different from the cloud's real value. Unknown or
// absent config takes the remote value: no PUT is issued for it.
func settingDiffers(configured, remote types.Bool) bool {
	return !configured.IsUnknown() && !configured.IsNull() && !configured.Equal(remote)
}

// applyCreateCloudSettings PUTs each of the three cloud-level settings the
// plan holds true, in this order: auto_add_user, lineage_tracking_enabled,
// aggregated_logs_enabled. A freshly created cloud reports all three false,
// so a planned false already matches and needs no PUT. Stops at the first
// failure and records it in failed, so the caller can name it and skip its
// re-attempt at read-back.
func (r *CloudResource) applyCreateCloudSettings(ctx context.Context, cloudID string, plan *CloudResourceModel, failed map[string]bool) (string, error) {
	if plan.AutoAddUser.ValueBool() {
		if err := r.updateCloudBoolField(ctx, cloudID, "auto_add_user", true); err != nil {
			failed["auto_add_user"] = true
			return "auto_add_user", err
		}
	}
	if plan.LineageTrackingEnabled.ValueBool() {
		if err := r.updateCloudBoolField(ctx, cloudID, "lineage_tracking_enabled", true); err != nil {
			failed["lineage_tracking_enabled"] = true
			return "lineage_tracking_enabled", err
		}
	}
	if plan.AggregatedLogsEnabled.ValueBool() {
		if err := r.updateCloudAggregatedLogsConfig(ctx, cloudID, true); err != nil {
			failed["aggregated_logs_enabled"] = true
			return "aggregated_logs_enabled", err
		}
	}
	return "", nil
}

// deleteJustCreatedCloud rolls back a create whose settings were refused,
// while the cloud is still empty. A 404 counts as success: the goal is that
// nothing is left behind, and an already-absent cloud satisfies it.
func (r *CloudResource) deleteJustCreatedCloud(ctx context.Context, cloudID string) error {
	_, err := DoRequestRaw(ctx, r.client, "DELETE", fmt.Sprintf("/api/v2/clouds/%s", cloudID), nil,
		http.StatusOK, http.StatusNoContent, http.StatusNotFound)
	return err
}

// addAppliedSettingWarning is the exit-(b) diagnostic shared by every path
// where a setting could not be applied but the create must still succeed:
// adopted clouds, failed rollback deletes, and failed read-back re-attempts.
// verb distinguishes a fresh create ("created") from an adoption ("adopted") -
// the adopt path reaches this warning without anything having been created.
// State records the configured value, so until the next refresh the state
// misreports the setting (either way: over- or under-) and the next plan is an
// update of it - the warning says both.
func addAppliedSettingWarning(diags *diag.Diagnostics, cloudID, verb, setting string, err error, escalation string) {
	diags.AddWarning("Cloud Setting Not Applied",
		fmt.Sprintf("Cloud %s was %s, but applying %s failed: %s (%s). Terraform has recorded the configured value "+
			"in state, so until the next refresh the state misreports %s, and the next plan is an update of it; that "+
			"update fails with the same error until the setting, or access to it, is fixed.",
			cloudID, verb, setting, err.Error(), escalation, setting))
}

// reconcileAdoptedCloudSettings reconciles the settings of a cloud Create is
// adopting by name rather than creating: where the configuration holds a
// known value that differs from the adopted cloud's real value, PUT it, so
// the adoption does not end as an inconsistent result on a value the apply
// could have fixed. This provider did not create the cloud, so a failure
// here never deletes anything: the setting's configured value is recorded in
// state with a warning, and the next plan surfaces the conflict as an update.
func (r *CloudResource) reconcileAdoptedCloudSettings(ctx context.Context, cloudID string, plan *CloudResourceModel, configured cloudSettings, diags *diag.Diagnostics) {
	if settingDiffers(configured.AutoAddUser, plan.AutoAddUser) {
		if err := r.updateCloudBoolField(ctx, cloudID, "auto_add_user", configured.AutoAddUser.ValueBool()); err != nil {
			addAppliedSettingWarning(diags, cloudID, "adopted", "auto_add_user", err,
				"the cloud was left untouched, since this provider did not create it")
		}
		plan.AutoAddUser = configured.AutoAddUser
	}
	if settingDiffers(configured.LineageTracking, plan.LineageTrackingEnabled) {
		if err := r.updateCloudBoolField(ctx, cloudID, "lineage_tracking_enabled", configured.LineageTracking.ValueBool()); err != nil {
			addAppliedSettingWarning(diags, cloudID, "adopted", "lineage_tracking_enabled", err,
				"the cloud was left untouched, since this provider did not create it")
		}
		plan.LineageTrackingEnabled = configured.LineageTracking
	}
	if settingDiffers(configured.AggregatedLogsEnabled, plan.AggregatedLogsEnabled) {
		if err := r.updateCloudAggregatedLogsConfig(ctx, cloudID, configured.AggregatedLogsEnabled.ValueBool()); err != nil {
			addAppliedSettingWarning(diags, cloudID, "adopted", "aggregated_logs_enabled", err,
				"the cloud was left untouched, since this provider did not create it")
		}
		plan.AggregatedLogsEnabled = configured.AggregatedLogsEnabled
	}
}

// reapplySettingsAfterReadback runs after Create's final readCloudState: any
// setting the backend no longer holds (a reset during add_resource - not
// expected, see the readback log) is re-attempted exactly once. Settings
// that already failed before the resource add are skipped, and a failed or
// persisting mismatch exit-(b)s: a warning, state records the configured
// value, the create still succeeds. Never errors: by now the cloud is fully
// built and an error would taint a working cloud for a settings drift.
func reapplySettingsAfterReadback(ctx context.Context, r *CloudResource, cloudID string, plan *CloudResourceModel, planned cloudSettings, failed map[string]bool, diags *diag.Diagnostics) {
	// applySetting re-attempts a drifted setting once. failed settings are
	// not re-attempted (the fresh-create path already warned about them) but
	// STILL record the planned value: the apply promised the configured
	// value, and Core rejects a Create result that contradicts the plan.
	applySetting := func(field string, plannedValue, real types.Bool, put func(context.Context, bool) error, set func(v types.Bool)) {
		if failed[field] {
			set(plannedValue)
			return
		}
		if !settingDiffers(plannedValue, real) {
			return
		}
		if err := put(ctx, plannedValue.ValueBool()); err != nil {
			addAppliedSettingWarning(diags, cloudID, "created", field, err, "the read-back re-attempt also failed")
		}
		set(plannedValue)
	}
	applySetting("auto_add_user", planned.AutoAddUser, plan.AutoAddUser,
		func(ctx context.Context, v bool) error {
			return r.updateCloudBoolField(ctx, cloudID, "auto_add_user", v)
		},
		func(v types.Bool) { plan.AutoAddUser = v })
	applySetting("lineage_tracking_enabled", planned.LineageTracking, plan.LineageTrackingEnabled,
		func(ctx context.Context, v bool) error {
			return r.updateCloudBoolField(ctx, cloudID, "lineage_tracking_enabled", v)
		},
		func(v types.Bool) { plan.LineageTrackingEnabled = v })
	applySetting("aggregated_logs_enabled", planned.AggregatedLogsEnabled, plan.AggregatedLogsEnabled,
		func(ctx context.Context, v bool) error { return r.updateCloudAggregatedLogsConfig(ctx, cloudID, v) },
		func(v types.Bool) { plan.AggregatedLogsEnabled = v })
}

// Read refreshes the Terraform state with the latest data.
func (r *CloudResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state CloudResourceModel

	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	cloudID := state.ID.ValueString()
	tflog.Info(ctx, "Reading Anyscale Cloud", map[string]any{"id": cloudID})

	defaultResource, err := r.readCloudState(ctx, cloudID, &state, &resp.Diagnostics)
	if err != nil {
		if isGoneOrForbidden(err) {
			tflog.Warn(ctx, "Cloud not found, removing from state", map[string]any{"id": cloudID})
			addForbiddenTreatedAsDeletedWarning(&resp.Diagnostics, "Cloud", cloudID, err)
			resp.State.RemoveResource(ctx)
			return
		}
		AddAPIError(&resp.Diagnostics, "read cloud", err)
		return
	}

	// Read-only subnet drift refresh: deliberately Read, never the
	// Create/Update readback (the config blocks are not refreshed there -
	// refreshing one there makes Core reject the apply as inconsistent).
	// Only the subnet attribute the state already uses is touched; the
	// other form is never materialized. The in-place attributes refresh
	// the same way (a null - unmanaged - state attribute is never adopted
	// from the live record).
	refreshedAWS, refreshDiags := refreshSubnetDrift(ctx, state.AWSConfig, defaultResource)
	resp.Diagnostics.Append(refreshDiags...)
	if !refreshDiags.HasError() {
		state.AWSConfig = refreshedAWS
	}
	refreshed, refreshDiags := refreshInPlaceAttributes(ctx, inPlaceBlocks{
		stateAWS:         state.AWSConfig,
		stateGCP:         state.GCPConfig,
		stateKubernetes:  state.KubernetesConfig,
		stateObjectStore: state.ObjectStorage,
	}, defaultResource)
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

// refuseAutoAddUserOnAzure blocks auto_add_user, an Anyscale RBAC setting, on an Azure
// control plane: when config sets it on a create, or changes it on an update. A null value
// (the Default) and an unchanged one are fine, so existing state still plans clean.
func (r *CloudResource) refuseAutoAddUserOnAzure(ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse) {
	if r.client == nil || r.client.azureControlPlaneHost == "" {
		return
	}
	var configured, planned, prior types.Bool
	resp.Diagnostics.Append(req.Config.GetAttribute(ctx, path.Root("auto_add_user"), &configured)...)
	resp.Diagnostics.Append(req.Plan.GetAttribute(ctx, path.Root("auto_add_user"), &planned)...)
	if !req.State.Raw.IsNull() {
		resp.Diagnostics.Append(req.State.GetAttribute(ctx, path.Root("auto_add_user"), &prior)...)
	}
	if resp.Diagnostics.HasError() || configured.IsNull() {
		return
	}
	if req.State.Raw.IsNull() || !planned.Equal(prior) {
		resp.Diagnostics.AddAttributeError(path.Root("auto_add_user"), azureRBACBlockedSummary,
			azureRBACBlockedDetail(r.client.azureControlPlaneHost, "auto_add_user")+" Remove auto_add_user from the configuration.")
	}
}

// ModifyPlan runs the create-time checks of an all-in-one cloud, and on an update surfaces the
// Anyscale-managed refusals (file_storage, aws_config.subnet_ids_to_az) at plan time rather than
// letting the apply discover it - see docs/decisions/cloud-file-storage-lifecycle/README.md.
func (r *CloudResource) ModifyPlan(ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse) {
	// A null plan is a destroy; nothing to check.
	if req.Plan.Raw.IsNull() {
		return
	}

	r.refuseAutoAddUserOnAzure(ctx, req, resp)

	// A null state is a create. The embedded-config requirements are enforced here rather than in
	// ValidateConfig because ValidateConfig also runs for an imported or existing cloud, whose
	// omitted compute_stack and region legitimately come from state.
	if req.State.Raw.IsNull() {
		var config CloudResourceModel
		resp.Diagnostics.Append(req.Config.Get(ctx, &config)...)
		if !resp.Diagnostics.HasError() {
			var lookup cloudNameLookup
			if r.client != nil {
				lookup = r.findCloudByName
			}
			resp.Diagnostics.Append(validateEmbeddedCreateConfig(ctx, &config, lookup)...)
			resp.Diagnostics.Append(warnCreateExternalIDNotRecorded(ctx, &config)...)
			resp.Diagnostics.Append(warnEmptyCloudDefaults(&config)...)
		}
		return
	}

	var plan, state CloudResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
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
		state.ID.ValueString(), state.CloudResourceID.ValueString(), plan.FileStorage, state.FileStorage, blocks)
}

func (r *CloudResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan, state CloudResourceModel

	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	cloudID := plan.ID.ValueString()
	tflog.Info(ctx, "Updating Anyscale Cloud", map[string]any{"id": cloudID})

	// Issue the resources PUT before updateMutableFields - see
	// docs/decisions/cloud-file-storage-lifecycle/README.md and
	// docs/decisions/cloud-resource-inplace-update/README.md. One PUT carries
	// file_storage, the plan's explicit subnet pairs and every changed
	// in-place block attribute. No transaction spans these calls, so the
	// failure-prone one (running clusters can 400 this) goes first.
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
	updated, liveFileStorage := updateCloudResourceIfChanged(ctx, r.client, &resp.Diagnostics, cloudID, state.CloudResourceID.ValueString(),
		plan.FileStorage, state.FileStorage, blocks, plan.IsPrivateCloud.ValueBool(),
		state.CloudProvider.ValueString(), state.ComputeStack.ValueString(), state.Region.ValueString())
	if resp.Diagnostics.HasError() {
		return
	}
	if updated {
		// A changed file_storage_id leaves mount_targets/mount_path unknown in the plan; fill them
		// from the value the backend now holds, not from the PUT (which returns null).
		fileStorage, d := mergeFileStorageDerivedFields(plan.FileStorage, liveFileStorage, false)
		resp.Diagnostics.Append(d...)
		if resp.Diagnostics.HasError() {
			return
		}
		plan.FileStorage = fileStorage
	}

	if err := r.updateMutableFields(ctx, cloudID, plan, state); err != nil {
		if isOrgConvertingConflict(err) {
			addOrgConvertingError(&resp.Diagnostics, err, fmt.Sprintf("Anyscale refuses auto_add_user writes while the conversion to role "+
				"bindings runs; nothing changed on the cloud. Set auto_add_user back to its current value (%t) to stop planning the "+
				"change, and retry once the conversion finishes.", state.AutoAddUser.ValueBool()))
			return
		}
		if isOrgConvertedConflict(err) {
			addOrgConvertedError(&resp.Diagnostics, err, fmt.Sprintf("Anyscale refuses to change auto_add_user in a converted organization. "+
				"Set auto_add_user back to its current value (%t) to stop planning the change.", state.AutoAddUser.ValueBool()))
			return
		}
		AddAPIError(&resp.Diagnostics, "update cloud", err)
		return
	}

	tflog.Info(ctx, "Cloud updated successfully", map[string]any{"id": cloudID})

	// Read back updated state
	if _, err := r.readCloudState(ctx, cloudID, &plan, nil); err != nil {
		AddAPIError(&resp.Diagnostics, "read cloud after update", err)
		return
	}

	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

// updateMutableFields calls whichever of the cloud's three single-field PUT
// routes correspond to an actually-changed value between plan and state.
// There is no general PATCH on this resource (confirmed against the API
// reference: /clouds/{id} only supports GET and DELETE) - each boolean lives
// behind its own route, so each is only called when it changed, both to
// avoid redundant API calls when nothing changed and because a user might
// have permission for one of these routes but not another.
//
// name is deliberately absent here: it has no update endpoint at all, and
// the cloudNameImmutablePlanModifier on its schema attribute raises a
// plan-time error before Update is ever called with a changed name.
func (r *CloudResource) updateMutableFields(ctx context.Context, cloudID string, plan, state CloudResourceModel) error {
	if !plan.AutoAddUser.Equal(state.AutoAddUser) {
		if err := r.updateCloudBoolField(ctx, cloudID, "auto_add_user", plan.AutoAddUser.ValueBool()); err != nil {
			return fmt.Errorf("update auto_add_user: %w", err)
		}
	}
	if !plan.LineageTrackingEnabled.Equal(state.LineageTrackingEnabled) {
		if err := r.updateCloudBoolField(ctx, cloudID, "lineage_tracking_enabled", plan.LineageTrackingEnabled.ValueBool()); err != nil {
			return fmt.Errorf("update lineage_tracking_enabled: %w", err)
		}
	}
	if !plan.AggregatedLogsEnabled.Equal(state.AggregatedLogsEnabled) {
		if err := r.updateCloudAggregatedLogsConfig(ctx, cloudID, plan.AggregatedLogsEnabled.ValueBool()); err != nil {
			return fmt.Errorf("update aggregated_logs_enabled: %w", err)
		}
	}
	return nil
}

// Backoff for the transient auto_add_user 409 retry in updateCloudBoolField,
// same shape as waitForCloudReady (resource_cloud_resource.go): 5s initial,
// doubling, 60s cap, 3 minutes total. These are vars rather than consts
// purely so tests can override them to milliseconds for the duration of a
// test (save, set, defer-restore) instead of a unit test actually waiting
// out real minutes; production code never changes them.
var (
	autoAddUserRetryInitialBackoff = 5 * time.Second
	autoAddUserRetryMaxBackoff     = 60 * time.Second
	autoAddUserRetryTotalCap       = 3 * time.Minute
)

const autoAddUserRetryBackoffFactor = 2.0

// updateCloudBoolField calls one of the cloud's single-boolean PUT routes
// (auto_add_user or lineage_tracking_enabled). Both take the new value as a
// query parameter with an empty body - confirmed against the generated
// OpenAPI client (the ground truth for the wire format), since neither
// route accepts a JSON request body.
//
// auto_add_user's backend check queries pending auto-add-user reconciliation
// org-wide, not scoped to this cloud (confirmed against the product repo,
// read only), so it can 409 with a transient "still being applied, try
// again" error even when this specific cloud has no in-flight change of its
// own - a real user can hit this on an ordinary terraform apply, not just
// concurrent CI runs. Retrying that one documented condition here fixes the
// real UX, not just a test flake; every other error, including any other
// 409, still propagates on the first attempt. Sharing this retry with
// lineage_tracking_enabled is fine: it keys on the specific error message,
// not the field name, so it only ever engages for the auto_add_user case.
//
// Retrying is safe here ONLY because this specific PUT is idempotent -
// setting the same boolean value twice has no side effect - and because the
// retry condition below matches narrowly on the one documented transient
// 409, not on 409s or errors in general. This is not a general-purpose
// retry-on-failure; do not widen the match to make other errors retry too.
func (r *CloudResource) updateCloudBoolField(ctx context.Context, cloudID, fieldName string, value bool) error {
	path := fmt.Sprintf("/api/v2/clouds/%s/%s?%s=%t", cloudID, fieldName, fieldName, value)

	deadline := time.Now().Add(autoAddUserRetryTotalCap)
	currentBackoff := autoAddUserRetryInitialBackoff

	for {
		tflog.Debug(ctx, "PUT "+path)
		_, err := DoRequestRaw(ctx, r.client, "PUT", path, nil, http.StatusOK, http.StatusNoContent)
		if err == nil {
			return nil
		}
		if !isTransientAutoAddUserConflict(err) || !time.Now().Before(deadline) {
			return err
		}

		tflog.Warn(ctx, "Transient auto_add_user conflict, retrying", map[string]any{
			"cloud_id": cloudID,
			"field":    fieldName,
			"backoff":  currentBackoff.String(),
		})

		select {
		case <-ctx.Done():
			return err
		case <-time.After(currentBackoff):
		}

		currentBackoff = time.Duration(float64(currentBackoff) * autoAddUserRetryBackoffFactor)
		if currentBackoff > autoAddUserRetryMaxBackoff {
			currentBackoff = autoAddUserRetryMaxBackoff
		}
	}
}

// isTransientAutoAddUserConflict reports whether err is the documented,
// explicitly-retryable 409 from the backend's org-wide auto-add-user
// reconciliation check (see updateCloudBoolField). Any other error,
// including a differently-worded 409, must propagate immediately rather
// than be retried.
func isTransientAutoAddUserConflict(err error) bool {
	var statusErr *UnexpectedStatusError
	if !errors.As(err, &statusErr) || statusErr.StatusCode != http.StatusConflict {
		return false
	}
	return strings.Contains(statusErr.Body, "still being applied") || strings.Contains(statusErr.Body, "try again")
}

// updateCloudAggregatedLogsConfig calls the aggregated-logs PUT route. Its
// query parameter is named is_enabled, not aggregated_logs_enabled - a real
// naming mismatch confirmed against the backend router; using the schema's
// own field name here would silently no-op against the real API.
func (r *CloudResource) updateCloudAggregatedLogsConfig(ctx context.Context, cloudID string, enabled bool) error {
	path := fmt.Sprintf("/api/v2/clouds/%s/update_customer_aggregated_logs_config?is_enabled=%t", cloudID, enabled)
	tflog.Debug(ctx, "PUT "+path)
	_, err := DoRequestRaw(ctx, r.client, "PUT", path, nil, http.StatusOK, http.StatusNoContent)
	return err
}

// Delete deletes the resource and removes the Terraform state on success.
func (r *CloudResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state CloudResourceModel

	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	cloudID := state.ID.ValueString()
	tflog.Info(ctx, "Deleting Anyscale Cloud", map[string]any{"id": cloudID})

	deleteTimeout, timeoutDiags := state.Timeouts.Delete(ctx, defaultCloudDeleteTimeout)
	resp.Diagnostics.Append(timeoutDiags...)
	if resp.Diagnostics.HasError() {
		return
	}
	// One deadline for the whole destroy. The DELETE request uses it too: it can
	// take minutes, far past the client's per-request default.
	outerCtx := ctx
	ctx, cancel := context.WithTimeout(ctx, deleteTimeout)
	defer cancel()

	// Before deleting the cloud, detach any machine pools that are attached to it
	if err := r.detachMachinePoolsFromCloud(ctx, cloudID); err != nil {
		tflog.Warn(ctx, "Failed to detach machine pools from cloud", map[string]any{
			"cloud_id": cloudID,
			"error":    err.Error(),
		})
		// Continue with deletion - the API will tell us if we can't delete. Surface the failure
		// too: if the delete then fails (or succeeds), the practitioner needs to know pools may
		// still be attached.
		// A list failure cannot name a pool; a per-pool failure names the pool in err.
		summary := fmt.Sprintf("Could not detach machine pools from cloud %s before deleting it", cloudID)
		if errors.Is(err, errListMachinePools) {
			summary = fmt.Sprintf("Could not list machine pools, so any attached to cloud %s were not detached before deleting it", cloudID)
		}
		resp.Diagnostics.AddWarning(
			"Machine Pool Detach Failed",
			fmt.Sprintf("%s: %s. The delete was attempted anyway. "+
				"If it fails because a pool is still attached, detach that machine pool from the cloud with the Anyscale CLI or console and apply again.",
				summary, err.Error()),
		)
	}

	markedDeleting, err := tearDownCloudLoadBalancers(ctx, r.client, cloudID)
	if err != nil {
		addCloudLBTeardownError(&resp.Diagnostics, fmt.Sprintf("Cloud %s was not deleted", cloudID),
			"this cloud", cloudID, state.CloudProvider.ValueString(), deleteTimeout, markedDeleting, err)
		return
	}

	_, err = DoRequestRaw(ctx, r.client, "DELETE", fmt.Sprintf("/api/v2/clouds/%s", cloudID), nil,
		http.StatusOK, http.StatusNoContent, http.StatusNotFound)
	if isHTTPStatus(err, http.StatusForbidden) {
		confirmGoneAfterForbiddenDelete(ctx, &resp.Diagnostics, "Cloud", cloudID, err,
			readBackByGET(outerCtx, r.client, fmt.Sprintf("/api/v2/clouds/%s", cloudID)))
		return
	}
	if err != nil && ctx.Err() != nil {
		// The request ran out of time; the backend may still have deleted the cloud.
		readBack := readBackByGET(outerCtx, r.client, fmt.Sprintf("/api/v2/clouds/%s", cloudID))()
		if isGoneOrForbidden(readBack) {
			tflog.Info(ctx, "Cloud DELETE timed out but the cloud is gone", map[string]any{"id": cloudID})
			return
		}
		state := "the cloud can still be read"
		if readBack != nil {
			state = "reading it back to tell whether it is gone failed: " + extractAPIErrorDetail(readBack)
		}
		detail := fmt.Sprintf("Deleting cloud %s did not finish within timeouts.delete (%s), and %s. "+
			"Raise timeouts.delete and run terraform destroy again.", cloudID, deleteTimeout, state)
		if markedDeleting {
			detail += " The cloud is already marked DELETING, which cannot be undone."
		}
		resp.Diagnostics.AddError("Cloud Delete Timed Out", detail)
		return
	}
	if err != nil {
		tflog.Error(ctx, "Failed to delete cloud", map[string]any{"error": err.Error()})
		addCloudDeleteError(&resp.Diagnostics, cloudID, markedDeleting, err)
		return
	}

	tflog.Info(ctx, "Cloud deleted successfully", map[string]any{"id": cloudID})
}

// errListMachinePools marks a detach failure that happened before any pool was identified.
var errListMachinePools = errors.New("failed to list machine pools")

// detachMachinePoolsFromCloud detaches every machine pool attached to the given
// cloud, once per cloud resource the pool is attached through.
//
// A detach request without cloud_resource_id only detaches the cloud's primary
// resource, so a pool attached through a secondary resource would stay attached
// and block the cloud delete. The pool list reports the attachments per cloud
// as cloud_resource_ids; a pool that lists the cloud without any resource ids
// gets one request without cloud_resource_id, the primary-resource form.
func (r *CloudResource) detachMachinePoolsFromCloud(ctx context.Context, cloudID string) error {
	tflog.Debug(ctx, "Listing machine pools to check for attachments", map[string]any{"cloud_id": cloudID})

	// List all machine pools
	listResp, err := DoRequestAndParse[ListMachinePoolsResponse](
		ctx,
		r.client,
		"GET",
		"/api/v2/machine_pools/",
		nil,
		http.StatusOK,
	)
	if err != nil {
		return fmt.Errorf("%w: %w", errListMachinePools, err)
	}

	// Find and detach pools attached to this cloud
	for _, pool := range listResp.Result.MachinePools {
		if !slices.Contains(pool.CloudIDs, cloudID) {
			continue
		}

		// Unique, in list order. A nil entry is the primary-resource request.
		var targets []*string
		for _, id := range slices.Compact(slices.Clone(pool.CloudResourceIDs[cloudID])) {
			targets = append(targets, &id)
		}
		if len(targets) == 0 {
			targets = []*string{nil}
		}

		for _, resourceID := range targets {
			fields := map[string]any{
				"pool":     pool.MachinePoolName,
				"cloud_id": cloudID,
			}
			if resourceID != nil {
				fields["cloud_resource_id"] = *resourceID
			}
			tflog.Info(ctx, "Detaching machine pool from cloud", fields)

			reqBody, err := MarshalRequestBody(DetachMachinePoolFromCloudRequest{
				MachinePoolName: pool.MachinePoolName,
				CloudID:         cloudID,
				CloudResourceID: resourceID,
			})
			if err != nil {
				return fmt.Errorf("failed to marshal detach request: %w", err)
			}

			_, err = DoRequestRaw(
				ctx,
				r.client,
				"POST",
				"/api/v2/machine_pools/detach",
				reqBody,
				http.StatusOK,
				http.StatusNotFound,
			)
			if err != nil {
				return fmt.Errorf("failed to detach machine pool %s: %w", pool.MachinePoolName, err)
			}

			tflog.Info(ctx, "Machine pool detached from cloud", fields)
		}
	}

	return nil
}

// cloudImportRecoverOp is ImportState's op for the fail-closed listing
// refusal. It deliberately does not repeat "list cloud resources", which
// listCloudResources opens with on non-status errors and which would double
// in the diagnostic detail; named as a variable so the prefix-duplication
// test can pin the phrase through the same value production uses.
const cloudImportRecoverOp = "recover the cloud's configuration blocks during import; retry the import"

// ImportState imports an existing resource into Terraform state.
//
// This is the ONLY place that recovers aws_config/gcp_config/
// kubernetes_config/object_storage/file_storage from the API - never Create
// or Read (see backfillComputedCloudFields). ImportState runs once, before
// Terraform's plan-consistency machinery is in the loop, so setting a
// non-Computed attribute here carries none of the "provider produced
// inconsistent result" risk that populating it in Create/Read does.
//
// Provider config stays compute-stack-REQUIRED-only - VM gets aws_config or
// gcp_config (whichever the provider is), K8S gets kubernetes_config.
// Recovering the other stack's optional provider block would reintroduce
// the ambiguity this rule exists to avoid: a later Read can never safely
// distinguish "recovered at import" from "genuinely absent" for a block
// that a valid config could legitimately have never set, the way it can for
// a block a valid config could never have omitted in the first place.
//
// object_storage and file_storage are recovered on EVERY compute stack,
// whenever the API actually has the data (see requiredImportConfigBlocks'
// own doc for why this doesn't reopen that ambiguity - both flatten
// unconditionally to null for a genuinely-absent resource) - this closes a
// real customer-reported destroy-and-recreate for an AWS VM cloud with
// storage configured, since both blocks are RequiresReplace. A cloud whose
// storage was auto-provisioned and never declared in .tf will now show a
// one-time reconcile diff after import instead of silence - add the block
// to your .tf to match, or accept the diff; either is far better than the
// destructive replace this fix removes.
func (r *CloudResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	cloudID, emptyPattern, err := parseCloudImportID(req.ID)
	if err != nil {
		AddConfigError(&resp.Diagnostics, "Invalid Import ID", "Import ID "+err.Error()+".")
		return
	}
	tflog.Info(ctx, "Importing Anyscale Cloud", map[string]any{"id": cloudID, "empty_pattern": emptyPattern})

	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), cloudID)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if emptyPattern {
		// The configuration's resources are separate anyscale_cloud_resource resources, which own
		// the config blocks; recovering them here would plan their removal from this cloud.
		return
	}

	cloudResp, err := DoRequestAndParse[CloudResponse](ctx, r.client, "GET", fmt.Sprintf("/api/v2/clouds/%s", cloudID), nil, http.StatusOK)
	if err != nil {
		tflog.Warn(ctx, "Failed to read cloud during import; config blocks will not be recovered - the subsequent Read will surface any real error", map[string]any{"cloud_id": cloudID, "error": err.Error()})
		return
	}

	resources, err := listCloudResources(ctx, r.client, cloudID)
	if err != nil && isHostedCloudResourcesError(err) {
		// An Anyscale-hosted cloud has no resources to list and no blocks to recover; Read
		// tolerates the same response.
		return
	}
	if err != nil {
		// Fail closed: every config block is RequiresReplace, so importing without them would
		// look like success and then plan a replacement of the live cloud.
		AddAPIError(&resp.Diagnostics, cloudImportRecoverOp, err)
		return
	}

	defaultResource := findDefaultInCloudResources(resources)
	blocks, diags := requiredImportConfigBlocks(ctx, cloudResp.Result.Provider, defaultResource)
	resp.Diagnostics.Append(diags...)
	for attrName, obj := range blocks {
		resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root(attrName), obj)...)
	}
}

// cloudImportEmptySuffix marks an import ID whose configuration has no embedded config blocks:
// the split pattern, where each cloud resource is a separate anyscale_cloud_resource.
const cloudImportEmptySuffix = ":empty"

// parseCloudImportID splits an anyscale_cloud import ID into the cloud ID and whether the
// configuration uses the split pattern. The API cannot tell the patterns apart, so the person
// importing says which one with the ":empty" suffix. A bare ID is returned unchanged.
func parseCloudImportID(id string) (cloudID string, emptyPattern bool, err error) {
	if !strings.Contains(id, ":") {
		return id, false, nil
	}
	cloudID, found := strings.CutSuffix(id, cloudImportEmptySuffix)
	if found && cloudID != "" && !strings.Contains(cloudID, ":") {
		return cloudID, true, nil
	}
	return "", false, fmt.Errorf("got %q; expected %q for a cloud whose configuration embeds aws_config, gcp_config or kubernetes_config, or %q for a cloud whose resources are separate anyscale_cloud_resource resources",
		id, "<cloud_id>", "<cloud_id>"+cloudImportEmptySuffix)
}

// ─── Helper Functions (continued) ─────────────────────────────────────────────

// getOrGenerateCredentials extracts credentials from config or generates placeholder
// getOrGenerateCredentials resolves credentials in priority order: explicit
// plan.Credentials, then derived from the provider's config block, then a
// fabricated placeholder as a last resort (needed for the empty-cloud
// pattern, where credentials are legitimately unknown until a
// anyscale_cloud_resource is attached later).
//
// wasPlaceholder tells the caller whether the last resort fired, so it can
// decide whether to warn: a fabricated credential is expected and
// silent for a pure empty cloud, but suspicious - almost certainly a
// forgotten role/service-account field - when the user DID supply a config
// block and we still couldn't derive anything from it.
func (r *CloudResource) getOrGenerateCredentials(ctx context.Context, plan *CloudResourceModel, provider string, isEmptyCloud bool) (credentials string, wasPlaceholder bool, err error) {
	// Check explicit credentials field first
	if !plan.Credentials.IsNull() && plan.Credentials.ValueString() != "" {
		return plan.Credentials.ValueString(), false, nil
	}

	// Try to extract from config blocks (all-in-one pattern)
	switch strings.ToUpper(provider) {
	case "AWS":
		if !plan.AWSConfig.IsNull() {
			awsConfig, err := expandAWSConfig(ctx, plan.AWSConfig)
			if err != nil {
				return "", false, err
			}
			if awsConfig != nil && awsConfig.AnyscaleIAMRoleID != "" {
				return awsConfig.AnyscaleIAMRoleID, false, nil
			}
		}
		// K8S compute_stack on AWS has no aws_config at all (by design - see the
		// AZURE case below, which this mirrors): fall back to the operator
		// identity before falling through to a placeholder. Without this, every
		// correctly-configured all-in-one AWS+K8S cloud hit the placeholder path
		// and fired a "set aws_config.controlplane_iam_role_arn" warning that
		// does not apply to K8S clouds at all - confirmed on a live EKS cloud.
		if identity := operatorIdentityFromK8sConfig(ctx, plan.KubernetesConfig); identity != "" {
			return identity, false, nil
		}
	case "GCP":
		if !plan.GCPConfig.IsNull() {
			gcpConfig, err := expandGCPConfig(ctx, plan.GCPConfig)
			if err != nil {
				return "", false, err
			}
			if gcpConfig != nil {
				// For GCP, credentials must be a JSON object
				gcpCreds := map[string]string{
					"provider_id":           gcpConfig.ProviderName,
					"project_id":            gcpConfig.ProjectID,
					"service_account_email": gcpConfig.AnyscaleServiceAccountEmail,
				}
				if gcpConfig.HostProjectID != "" {
					gcpCreds["host_project_id"] = gcpConfig.HostProjectID
				}
				credsJSON, err := json.Marshal(gcpCreds)
				if err != nil {
					return "", false, fmt.Errorf("failed to marshal GCP credentials: %w", err)
				}
				return string(credsJSON), false, nil
			}
		}
		// K8S-on-GCP fallback (gcp_config is absent by design for a K8S
		// compute_stack) - NOT a bare string like the AWS/Azure cases: traced
		// against the real backend (clouds_resource.py's
		// create_cloud_without_permissions), GCP is the one provider that
		// actually parses this field - json.loads(cloud.credentials), then
		// reads provider_id/project_id/service_account_email out of it. A bare
		// operator-identity string fails that parse and breaks GCP+K8S cloud
		// creation outright (confirmed by a backend trace; this
		// AWS-mirroring form was wrong before it ever shipped). The VALUES are
		// still ceremonial for K8S (real auth is the operator's own identity),
		// but the FORM must be valid JSON - same shape as the placeholder
		// below, with the operator identity in service_account_email since
		// that's exactly what this field means on GCP (see the schema
		// description). provider_id/project_id have no equivalent in
		// kubernetes_config, so they stay placeholder-style.
		if identity := operatorIdentityFromK8sConfig(ctx, plan.KubernetesConfig); identity != "" {
			gcpCreds := map[string]string{
				"provider_id":           "projects/000000000000/locations/global/workloadIdentityPools/k8s-operator/providers/k8s-operator",
				"project_id":            "k8s-operator-identity",
				"service_account_email": identity,
			}
			credsJSON, err := json.Marshal(gcpCreds)
			if err != nil {
				return "", false, fmt.Errorf("failed to marshal GCP K8S credentials: %w", err)
			}
			return string(credsJSON), false, nil
		}
	case "AZURE":
		// Azure clouds are Kubernetes-only, so unlike AWS/GCP there is no
		// azure_config field to derive a credential from (azure_config is
		// tenant_id only, which isn't a credential) - the POST /api/v2/clouds
		// credential is largely ceremonial for K8S clouds anyway (real auth
		// is operator workload-identity federation), so mirror the AWS case
		// above and derive it from the operator identity, confirmed against
		// the backend to accept an arbitrary string here (no Azure-specific
		// credentials parser exists - see clouds_resource.py's
		// create_cloud_without_permissions, which only special-cases GCP).
		if identity := operatorIdentityFromK8sConfig(ctx, plan.KubernetesConfig); identity != "" {
			return identity, false, nil
		}
	}

	// Generate unique placeholder for empty cloud pattern
	uniqueSuffix := generateRandomString(12)
	switch strings.ToUpper(provider) {
	case "AWS":
		return fmt.Sprintf("arn:aws:iam::000000000000:role/anyscale-placeholder-%s", uniqueSuffix), true, nil
	case "GCP":
		placeholderCreds := map[string]string{
			"provider_id":           fmt.Sprintf("projects/000000000000/locations/global/workloadIdentityPools/placeholder-%s/providers/placeholder", uniqueSuffix),
			"project_id":            "placeholder-project",
			"service_account_email": fmt.Sprintf("placeholder-%s@placeholder-project.iam.gserviceaccount.com", uniqueSuffix),
		}
		credsJSON, _ := json.Marshal(placeholderCreds)
		return string(credsJSON), true, nil
	default:
		return fmt.Sprintf("placeholder-%s", uniqueSuffix), true, nil
	}
}

// operatorIdentityFromK8sConfig returns kubernetes_config.anyscale_operator_iam_identity,
// or "" when the block is null, cannot be converted, or the identity is unset
// or empty. getOrGenerateCredentials treats all of those alike: fall through
// to the next credential source.
func operatorIdentityFromK8sConfig(ctx context.Context, k8sConfig types.Object) string {
	if k8sConfig.IsNull() {
		return ""
	}
	var k8sModel KubernetesConfigModel
	if diags := k8sConfig.As(ctx, &k8sModel, basetypes.ObjectAsOptions{}); diags.HasError() {
		return ""
	}
	return k8sModel.AnyscaleOperatorIAMIdentity.ValueString()
}

// addCloudResource adds a cloud resource/deployment to an existing cloud
func (r *CloudResource) addCloudResource(ctx context.Context, plan *CloudResourceModel, cloudID, provider, computeStack string) error {
	region := plan.Region.ValueString()
	isPrivate := plan.IsPrivateCloud.ValueBool()

	networkingMode := "PUBLIC"
	if isPrivate {
		networkingMode = "PRIVATE"
	}

	deployReq := CloudDeploymentRequest{
		Name:           fmt.Sprintf("%s-%s-%s", strings.ToLower(computeStack), strings.ToLower(provider), strings.ToLower(region)),
		Provider:       provider,
		ComputeStack:   computeStack,
		Region:         region,
		NetworkingMode: networkingMode,
	}

	// Add provider-specific configuration
	if err := buildProviderConfig(ctx, &deployReq, provider, computeStack, plan.AWSConfig, plan.GCPConfig, plan.AzureConfig, plan.KubernetesConfig, plan.ObjectStorage, plan.FileStorage); err != nil {
		return err
	}

	// Note: Cloud-level settings (auto_add_user, lineage_tracking_enabled, aggregated_logs_enabled)
	// are set during cloud creation (POST /api/v2/clouds), NOT during add_resource (PUT /api/v2/clouds/{id}/add_resource)

	deployJSON, err := json.Marshal(deployReq)
	if err != nil {
		return err
	}

	tflog.Info(ctx, "Adding cloud resource/deployment", map[string]any{"cloud_id": cloudID})
	// Log sanitized request (redact sensitive fields)
	tflog.Debug(ctx, "PUT /api/v2/clouds/"+cloudID+"/add_resource", map[string]any{"request": SanitizeJSONForLog(string(deployJSON))})

	// add_resource registers real cloud infrastructure server-side and can
	// legitimately run well past DoRequest's default deadline.
	addResourceCtx, cancel := context.WithTimeout(ctx, addResourceRequestTimeout)
	defer cancel()

	deployBody, err := DoRequestRaw(addResourceCtx, r.client, "PUT", fmt.Sprintf("/api/v2/clouds/%s/add_resource", cloudID),
		strings.NewReader(string(deployJSON)), http.StatusOK)
	if err != nil {
		tflog.Error(ctx, "Failed to add cloud resource", map[string]any{"error": err.Error()})
		return err
	}

	tflog.Debug(ctx, "PUT /api/v2/clouds/"+cloudID+"/add_resource response", map[string]any{"body": SanitizeJSONForLog(string(deployBody))})

	// Parse response to get cloud_resource_id
	var deployResult CloudDeploymentResponse
	if err := json.Unmarshal(deployBody, &deployResult); err != nil {
		tflog.Warn(ctx, "Failed to parse add_resource response", map[string]any{"error": err.Error()})
	} else {
		plan.CloudResourceID = types.StringValue(deployResult.Result.CloudResourceID)

		// Fill memorydb/memorystore fields the plan left unset from the
		// response we already received and, until now, discarded the rest
		// of (see mergeAWSDerivedFields/mergeGCPDerivedFields doc comments).
		if awsConfig, d := mergeAWSDerivedFields(plan.AWSConfig, deployResult.Result.AWSConfig); !d.HasError() {
			plan.AWSConfig = awsConfig
		} else {
			tflog.Warn(ctx, "Failed to merge memorydb-derived fields into aws_config", map[string]any{"diagnostics": d.Errors()})
		}
		if gcpConfig, d := mergeGCPDerivedFields(plan.GCPConfig, deployResult.Result.GCPConfig); !d.HasError() {
			plan.GCPConfig = gcpConfig
		} else {
			tflog.Warn(ctx, "Failed to merge memorystore-derived fields into gcp_config", map[string]any{"diagnostics": d.Errors()})
		}
		if fileStorage, d := mergeFileStorageDerivedFields(plan.FileStorage, deployResult.Result.FileStorage, true); !d.HasError() {
			plan.FileStorage = fileStorage
		} else {
			tflog.Warn(ctx, "Failed to merge mount_targets-derived fields into file_storage", map[string]any{"diagnostics": d.Errors()})
		}
	}

	tflog.Info(ctx, "Cloud resource added successfully", map[string]any{"cloud_id": cloudID})
	return nil
}

// resolveAdoptedDerivedFields fills the Computed slots that the backend
// derives from another input (memorydb_cluster_arn/endpoint, memorystore_endpoint,
// mount_targets, mount_path) for a cloud adopted by name. A fresh create gets
// them from the add_resource response; an adopted cloud never calls
// add_resource, so they would otherwise stay unknown and fail the apply. Values
// come from the cloud's default resource. A slot the config set is kept, and a
// slot the backend has no value for becomes null.
//
// If the listing cannot be read, the adopt fails. Recording null instead would
// be permanent: config blocks are not refreshed by Read, so a value the
// backend does hold would never reach state or show in a plan. The adopt has
// created nothing, so re-running the apply is safe. An Anyscale-hosted cloud,
// which has no resources to list, is tolerated as ImportState tolerates it.
func (r *CloudResource) resolveAdoptedDerivedFields(ctx context.Context, cloudID string, plan *CloudResourceModel, diags *diag.Diagnostics) {
	var defaultResource *CloudDeploymentResult
	resources, err := listCloudResources(ctx, r.client, cloudID)
	switch {
	case err != nil && isHostedCloudResourcesError(err):
	case err != nil:
		AddAPIError(diags, fmt.Sprintf("list the resources of existing cloud %s, which is needed to adopt it; nothing was created, so retry the apply", cloudID), err)
		return
	default:
		defaultResource = findDefaultInCloudResources(resources)
	}

	var awsDerived *AWSConfig
	var gcpDerived *GCPConfig
	var fileStorageDerived *FileStorage
	if defaultResource != nil {
		awsDerived, gcpDerived, fileStorageDerived = defaultResource.AWSConfig, defaultResource.GCPConfig, defaultResource.FileStorage
	}

	awsConfig, d := mergeAWSDerivedFields(plan.AWSConfig, awsDerived)
	diags.Append(d...)
	plan.AWSConfig = awsConfig
	gcpConfig, d := mergeGCPDerivedFields(plan.GCPConfig, gcpDerived)
	diags.Append(d...)
	plan.GCPConfig = gcpConfig
	fileStorage, d := mergeFileStorageDerivedFields(plan.FileStorage, fileStorageDerived, false)
	diags.Append(d...)
	plan.FileStorage = fileStorage
}

// readCloudState reads the cloud from the API and updates the state model.
//
// driftDiags is the opt-in hook for file_storage drift warnings: nil from Create/Update, which
// must not warn mid-apply (Create can legitimately see a legacy mount_path value resolve, and a
// just-applied Update has nothing to warn about yet). Read passes &resp.Diagnostics so the warning
// actually surfaces.
func (r *CloudResource) readCloudState(ctx context.Context, cloudID string, state *CloudResourceModel, driftDiags *diag.Diagnostics) (*CloudDeploymentResult, error) {
	// A 403 comes back as an UnexpectedStatusError, so Read can tell it apart:
	// the API answers 403 for a deleted cloud.
	cloudResp, err := DoRequestAndParse[CloudResponse](ctx, r.client, "GET", fmt.Sprintf("/api/v2/clouds/%s", cloudID), nil, http.StatusOK)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return nil, fmt.Errorf("%w: cloud not found", ErrNotFound)
		}
		return nil, err
	}

	// Update state with API response (only update fields that aren't ForceNew or that we track)
	state.ID = types.StringValue(cloudResp.Result.ID)
	state.Name = types.StringValue(cloudResp.Result.Name)
	state.CloudProvider = types.StringValue(cloudResp.Result.Provider)
	state.Region = types.StringValue(cloudResp.Result.Region)

	// Refresh cloud-level boolean settings from the API. These are Optional+Computed
	// with a Default of false; rehydrating them keeps import round-tripping lossless.
	state.IsPrivateCloud = types.BoolValue(cloudResp.Result.IsPrivateCloud)
	state.AutoAddUser = types.BoolValue(cloudResp.Result.AutoAddUser)
	state.LineageTrackingEnabled = types.BoolValue(cloudResp.Result.LineageTrackingEnabled)
	state.AggregatedLogsEnabled = types.BoolValue(cloudResp.Result.IsAggregatedLogsEnabled)

	// Backfill ONLY the Computed fields (is_empty_cloud,
	// cloud_resource_id) from the cloud's resources. Config blocks
	// (aws_config/gcp_config/kubernetes_config/object_storage/file_storage)
	// are NOT Computed, so they may only ever equal what Create/Update saw in
	// the plan - populating them here, in the shared Create/Read path, is
	// exactly what broke a K8S-only create (aws_config/gcp_config genuinely
	// absent, optional for K8S): aws_config was injected on the very first
	// post-create Read, and Terraform hard-errored with "inconsistent result
	// after apply: .aws_config was absent, but now present" - a fresh
	// create's first Read starts with
	// null blocks exactly like a fresh import does, and this function had no
	// way to tell the two apart. Config-block recovery now lives ONLY in
	// ImportState (see there), which runs once, before Terraform's own
	// plan-consistency machinery is in the loop at all.
	resources, err := listCloudResources(ctx, r.client, cloudID)
	var defaultResource *CloudDeploymentResult
	if err != nil {
		tflog.Warn(ctx, "Failed to list cloud resources; skipping Computed-field backfill and compute_stack correction this read", map[string]any{"cloud_id": cloudID, "error": err.Error()})
		// compute_stack: no resources to consult this read. Keep the prior
		// value, since the API's own value is VM for an empty K8S cloud.
		if stack, ok := computeStackOnListFailure(cloudResp.Result, state.ComputeStack); ok {
			state.ComputeStack = types.StringValue(stack)
		}
		if driftDiags != nil {
			driftDiags.AddWarning("Could not list cloud resources", fmt.Sprintf("compute_stack was not refreshed for cloud %s: %s", cloudID, err))
		}
	} else {
		r.backfillComputedCloudFields(state, resources)

		// compute_stack: GET /clouds/{id}'s own compute_stack is backend-DERIVED
		// from whatever resource the backend considers primary, defaulting to VM
		// if it doesn't recognize one - correct for a cloud actually created VM,
		// but a real risk for a cold or non-standard import of a K8S cloud
		// (confirmed: a standard Terraform-created-then-imported K8S cloud
		// round-trips fine today, because the backend's own derivation agrees
		// with our default-resource pick in that common case - this is
		// defense-in-depth for when it doesn't). Source from the SAME
		// default-resource lookup requiredImportConfigBlocks already trusts as
		// authoritative for recovering kubernetes_config/object_storage, rather
		// than re-deriving from the cloud-level field, whenever a default
		// resource exists. Only fall back to the cloud-level derived value for
		// a genuinely empty cloud (zero resources - nothing to consult, and the
		// cloud-level VM default is correct there).
		defaultResource = findDefaultInCloudResources(resources)
		// Hardening: if nothing is flagged is_default but there is EXACTLY one
		// resource, there is no ambiguity to resolve - use it directly. This
		// guards a cold-imported cloud (e.g. registered via the CLI, never
		// Terraform-created) whose single resource might not carry the
		// is_default flag the same way a Terraform-created cloud's does;
		// without this, such a cloud would silently fall through to the
		// cloud-level field below and could still reproduce the VM
		// misclassification this fix exists to prevent.
		if defaultResource == nil && len(resources) == 1 {
			defaultResource = &resources[0]
		}
		if stack, ok := readComputeStack(cloudResp.Result, resources, defaultResource); ok {
			state.ComputeStack = types.StringValue(stack)
		}

		// Same defaultResource this block already resolved for
		// compute_stack carries the live file_storage to compare against
		// state - zero extra API calls. Only Read wires driftDiags non-nil.
		if driftDiags != nil && defaultResource != nil {
			driftDiags.Append(checkFileStorageDrift(ctx, state.FileStorage, defaultResource.FileStorage, fmt.Sprintf("cloud %s", cloudID))...)
		}
	}

	tflog.Info(ctx, "Cloud state read successfully", map[string]any{"id": cloudID, "name": cloudResp.Result.Name})
	return defaultResource, nil
}

// backfillComputedCloudFields fills in is_empty_cloud and cloud_resource_id
// from the cloud's resources. Both are Computed,
// so the provider may set them at any time without risking a
// plan-consistency error - unlike the non-Computed config blocks, which this function
// deliberately does not touch (see ImportState).
//
// is_empty_cloud is sticky: it's derived from "zero resources attached" only
// while still null/unknown (a fresh import never ran Create, so it starts
// that way); once resolved - true OR false - it is never re-derived. Without
// this, an intentionally-empty cloud that later gets a anyscale_cloud_resource
// attached would flip empty->non-empty on its next refresh.
//
// cloud_resource_id does not follow is_empty_cloud: an empty parent's primary
// resource is attached later, and the attribute documents itself as populated
// for both patterns, so it is filled whenever a primary resource exists.
func (r *CloudResource) backfillComputedCloudFields(state *CloudResourceModel, resources []CloudDeploymentResult) {
	state.IsEmptyCloud = resolveIsEmptyCloud(state.IsEmptyCloud, len(resources))

	defaultResource := findDefaultInCloudResources(resources)
	if defaultResource == nil {
		return
	}

	// cloud_resource_id is stable and confirmed non-empty on any real default
	// resource (see the schema description) - set unconditionally, same as
	// resource_cloud_resource.go's own Read path, no IsNull/empty guard needed.
	state.CloudResourceID = types.StringValue(defaultResource.CloudResourceID)
}

// readComputeStack picks the compute_stack a read reports. A primary resource
// wins. A cloud with no resources has nothing to derive a stack from, and the
// API reports its compute_stack as VM whatever it was created with, so the
// stored is_k8s flag decides: without it, a K8S parent created ahead of its
// resources would read back VM and plan a replacement.
func readComputeStack(cloud CloudResult, resources []CloudDeploymentResult, primary *CloudDeploymentResult) (string, bool) {
	switch {
	case primary != nil && primary.ComputeStack != "":
		return primary.ComputeStack, true
	case len(resources) == 0 && cloud.IsK8s:
		return "K8S", true
	case len(resources) == 0:
		return "VM", true
	case cloud.ComputeStack != "":
		return cloud.ComputeStack, true
	}
	return "", false
}

// computeStackOnListFailure picks compute_stack when the resource list is
// unavailable. A known prior value is kept: the API reports VM for an empty
// K8S cloud, so adopting it would plan a replacement. With no prior value
// (import, create), is_k8s decides, and VM from the API is never adopted for
// an is_k8s cloud.
func computeStackOnListFailure(cloud CloudResult, prior types.String) (string, bool) {
	switch {
	case !prior.IsNull() && !prior.IsUnknown() && prior.ValueString() != "":
		return prior.ValueString(), true
	case cloud.IsK8s:
		return "K8S", true
	case cloud.ComputeStack != "":
		return cloud.ComputeStack, true
	}
	return "", false
}

// isK8sComputeStack is the is_k8s value a cloud is created with. The flag is
// stored once at creation and never changes, so an empty cloud (no compute
// stack yet) is created false.
func isK8sComputeStack(computeStack string) bool {
	return strings.EqualFold(computeStack, "K8S")
}
