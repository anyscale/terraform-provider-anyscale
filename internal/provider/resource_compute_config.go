package provider

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math"
	"net/http"
	"sort"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework-jsontypes/jsontypes"
	"github.com/hashicorp/terraform-plugin-framework-validators/int64validator"
	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/booldefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/int64default"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/int64planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringdefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-framework/types/basetypes"
	"github.com/hashicorp/terraform-plugin-log/tflog"
)

// Ensure provider defined types fully satisfy framework interfaces.
var _ resource.Resource = &ComputeConfigResource{}
var _ resource.ResourceWithImportState = &ComputeConfigResource{}
var _ resource.ResourceWithValidateConfig = &ComputeConfigResource{}
var _ resource.ResourceWithModifyPlan = &ComputeConfigResource{}

// NewComputeConfigResource returns a new compute config resource.
func NewComputeConfigResource() resource.Resource {
	return &ComputeConfigResource{}
}

// ComputeConfigResource defines the resource implementation.
type ComputeConfigResource struct {
	client *Client
}

// ComputeConfigResourceModel describes the resource data model.
type ComputeConfigResourceModel struct {
	ID                     types.String  `tfsdk:"id"`           // Terraform resource ID (same as name for stability across versions)
	ConfigID               types.String  `tfsdk:"config_id"`    // Version-specific API ID (changes with each version)
	NameVersion            types.String  `tfsdk:"name_version"` // Formatted as "name:version" for use with Anyscale APIs
	Name                   types.String  `tfsdk:"name"`
	CloudID                types.String  `tfsdk:"cloud_id"`
	CloudResource          types.String  `tfsdk:"cloud_resource"` // Target specific cloud resource within a cloud
	Zones                  types.List    `tfsdk:"zones"`          // List of String
	MinResources           types.Map     `tfsdk:"min_resources"`  // Map of Float64
	MaxResources           types.Map     `tfsdk:"max_resources"`  // Map of Float64
	EnableCrossZoneScaling types.Bool    `tfsdk:"enable_cross_zone_scaling"`
	IdleTerminationMinutes types.Int64   `tfsdk:"idle_termination_minutes"`
	MaximumUptimeMinutes   types.Int64   `tfsdk:"maximum_uptime_minutes"`
	AdvancedInstanceConfig types.Dynamic `tfsdk:"advanced_instance_config"` // Dynamic (supports nested objects with mixed types)
	AutoSelectWorkerConfig types.Bool    `tfsdk:"auto_select_worker_config"`
	Flags                  types.Dynamic `tfsdk:"flags"` // Dynamic (supports mixed value types) - KEY FEATURE!
	Version                types.Int64   `tfsdk:"version"`
	CreatedAt              types.String  `tfsdk:"created_at"`
	LastModifiedAt         types.String  `tfsdk:"last_modified_at"`
	HeadNode               types.Object  `tfsdk:"head_node"`            // Single NodeConfigModel
	WorkerNodes            types.List    `tfsdk:"worker_nodes"`         // List of WorkerNodeConfigModel
	AdditionalResources    types.List    `tfsdk:"additional_resources"` // List of AdditionalResourceModel
}

// AdditionalResourceModel describes one additional_resources entry: the
// per-entry node-config core, keyed by cloud_resource. Deliberately does NOT
// embed NodeConfigModel the way WorkerNodeConfigModel does - the
// shared fields here (zones/min_resources/max_resources/
// enable_cross_zone_scaling/auto_select_worker_config) are the TOP-LEVEL
// cluster-level fields' shape, not NodeConfigModel's per-node fields (this
// entry has its OWN head_node/worker_nodes, which is where NodeConfigModel
// actually applies).
type AdditionalResourceModel struct {
	CloudResource          types.String `tfsdk:"cloud_resource"`
	Zones                  types.List   `tfsdk:"zones"`
	MinResources           types.Map    `tfsdk:"min_resources"`
	MaxResources           types.Map    `tfsdk:"max_resources"`
	EnableCrossZoneScaling types.Bool   `tfsdk:"enable_cross_zone_scaling"`
	AdvancedInstanceConfig types.String `tfsdk:"advanced_instance_config"` // JSON string, not Dynamic (nested in a list)
	Flags                  types.String `tfsdk:"flags"`                    // JSON string, not Dynamic (nested in a list)
	AutoSelectWorkerConfig types.Bool   `tfsdk:"auto_select_worker_config"`
	HeadNode               types.Object `tfsdk:"head_node"`    // Single NodeConfigModel
	WorkerNodes            types.List   `tfsdk:"worker_nodes"` // List of WorkerNodeConfigModel
}

// NodeConfigModel describes a node configuration.
type NodeConfigModel struct {
	InstanceType           types.String         `tfsdk:"instance_type"`
	WarmPool               types.String         `tfsdk:"warm_pool"`
	Resources              types.Map            `tfsdk:"resources"`                // Map of Float64
	RequiredResources      types.Object         `tfsdk:"required_resources"`       // RequiredResourcesModel
	Labels                 types.Map            `tfsdk:"labels"`                   // Map of String
	RequiredLabels         types.Map            `tfsdk:"required_labels"`          // Map of String
	AdvancedInstanceConfig jsontypes.Normalized `tfsdk:"advanced_instance_config"` // JSON string, compared semantically
	Flags                  jsontypes.Normalized `tfsdk:"flags"`                    // JSON string, compared semantically
	CloudDeployment        types.Object         `tfsdk:"cloud_deployment"`         // CloudDeploymentModel
}

// RequiredResourcesModel describes explicit hardware requirements for custom instances.
// Named required_resources to match the Anyscale API; the API rejects the older
// physical_resources key outright (see resource_compute_config_upgrade.go for
// migrating prior state that still has it).
type RequiredResourcesModel struct {
	CPU             types.Int64         `tfsdk:"cpu"`
	Memory          MemoryQuantityValue `tfsdk:"memory"`
	GPU             types.Int64         `tfsdk:"gpu"`
	Accelerator     types.String        `tfsdk:"accelerator"`
	TPU             types.Int64         `tfsdk:"tpu"`
	TPUHosts        types.Int64         `tfsdk:"tpu_hosts"`
	CPUArchitecture types.String        `tfsdk:"cpu_architecture"`
}

// CloudDeploymentModel describes cloud deployment selector.
type CloudDeploymentModel struct {
	Provider    types.String `tfsdk:"provider"`
	Region      types.String `tfsdk:"region"`
	MachinePool types.String `tfsdk:"machine_pool"`
	ID          types.String `tfsdk:"id"`
}

// WorkerNodeConfigModel extends NodeConfigModel with worker-specific fields. Embeds
// NodeConfigModel rather than repeating its fields - terraform-plugin-framework's reflection
// promotes tfsdk-tagged fields from a value-embedded struct the same as if they were declared
// directly here (embedding by pointer is the only unsupported form).
type WorkerNodeConfigModel struct {
	Name       types.String `tfsdk:"name"`
	MinNodes   types.Int64  `tfsdk:"min_nodes"`
	MaxNodes   types.Int64  `tfsdk:"max_nodes"`
	MarketType types.String `tfsdk:"market_type"`
	NodeConfigModel
}

type computeTemplateRequest struct {
	Name       string                `json:"name"`
	ProjectID  string                `json:"project_id,omitempty"`
	Config     computeTemplateConfig `json:"config"`
	Anonymous  bool                  `json:"anonymous"`
	NewVersion bool                  `json:"new_version"`
}

type computeTemplateConfig struct {
	CloudID                    string                         `json:"cloud_id"`
	Region                     string                         `json:"region,omitempty"` // read-only today: decoded so the data source can expose it, not settable on the resource
	DeploymentConfigs          []cloudDeploymentComputeConfig `json:"deployment_configs,omitempty"`
	AllowedAZs                 []string                       `json:"allowed_azs,omitempty"`
	HeadNodeType               map[string]interface{}         `json:"head_node_type,omitempty"`
	WorkerNodeTypes            []map[string]interface{}       `json:"worker_node_types,omitempty"`
	AutoSelectWorkerConfig     bool                           `json:"auto_select_worker_config,omitempty"`
	Flags                      map[string]interface{}         `json:"flags,omitempty"`
	AdvancedConfigurationsJSON map[string]interface{}         `json:"advanced_configurations_json,omitempty"`
	AWSAdvancedConfigurations  map[string]interface{}         `json:"aws_advanced_configurations_json,omitempty"`
	GCPAdvancedConfigurations  map[string]interface{}         `json:"gcp_advanced_configurations_json,omitempty"`
	IdleTerminationMinutes     *int64                         `json:"idle_termination_minutes,omitempty"`
	MaximumUptimeMinutes       *int64                         `json:"maximum_uptime_minutes,omitempty"`
}

type cloudDeploymentComputeConfig struct {
	CloudDeployment            string                   `json:"cloud_deployment,omitempty"`
	CloudResourceID            string                   `json:"cloud_resource_id,omitempty"`
	AllowedAZs                 []string                 `json:"allowed_azs,omitempty"`
	HeadNodeType               map[string]interface{}   `json:"head_node_type,omitempty"`
	WorkerNodeTypes            []map[string]interface{} `json:"worker_node_types,omitempty"`
	AdvancedConfigurationsJSON map[string]interface{}   `json:"advanced_configurations_json,omitempty"`
	AutoSelectWorkerConfig     bool                     `json:"auto_select_worker_config,omitempty"`
	Flags                      map[string]interface{}   `json:"flags,omitempty"`
}

type computeTemplateResponse struct {
	Result computeTemplate `json:"result"`
}

type computeTemplate struct {
	ID             string                `json:"id"`
	Name           string                `json:"name"`
	ProjectID      string                `json:"project_id,omitempty"` // read-only today: decoded so the data source can expose it, not settable on the resource
	Version        int64                 `json:"version"`
	CreatedAt      string                `json:"created_at"`
	LastModifiedAt string                `json:"last_modified_at"`
	ArchivedAt     string                `json:"archived_at"`
	Config         computeTemplateConfig `json:"config"`
}

// setComputeTemplateIdentity copies a created or updated template's identity
// and timestamps onto the plan. Version, created_at and last_modified_at are
// copied only when the API sent them, so a plan value is never replaced by a
// zero value.
func setComputeTemplateIdentity(plan *ComputeConfigResourceModel, t computeTemplate) {
	plan.ID = types.StringValue(t.Name)
	plan.ConfigID = types.StringValue(t.ID)
	if t.Version > 0 {
		plan.Version = types.Int64Value(t.Version)
		plan.NameVersion = types.StringValue(fmt.Sprintf("%s:%d", t.Name, t.Version))
	}
	if t.CreatedAt != "" {
		plan.CreatedAt = types.StringValue(t.CreatedAt)
	}
	if t.LastModifiedAt != "" {
		plan.LastModifiedAt = types.StringValue(t.LastModifiedAt)
	}
}

func (r *ComputeConfigResource) Metadata(ctx context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_compute_config"
}

func (r *ComputeConfigResource) Schema(ctx context.Context, req resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "Manages an Anyscale compute configuration for Ray clusters. See the [Compute Config guide](../guides/compute-config.md) for the versioning model, write-only fields, and other cross-cutting behavior not obvious from the schema alone.",
		// Version 1: physical_resources was renamed to required_resources (head_node and
		// worker_nodes) to match the field the Anyscale API actually accepts. See UpgradeState.
		Version: 1,
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				Computed:            true,
				Description:         "The unique identifier of the compute config (same as name, stable across versions).",
				MarkdownDescription: "The unique identifier of the compute config (same as name, stable across versions).",
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
				},
			},
			"config_id": schema.StringAttribute{
				Computed:            true,
				Description:         "The version-specific API ID of the compute config. Changes with each version update.",
				MarkdownDescription: "The version-specific API ID of the compute config. Changes with each version update.",
			},
			"name_version": schema.StringAttribute{
				Computed:            true,
				Description:         "The compute config name and version formatted as 'name:version' for use with Anyscale APIs.",
				MarkdownDescription: "The compute config name and version formatted as `name:version` for use with Anyscale APIs.",
			},
			"name": schema.StringAttribute{
				Required:            true,
				Description:         "The name of the compute config, unique within its cloud. Creating one under a name that already exists fails: import its latest version, edit it, and apply to publish the next one (see the Compute Config: Creating Under an Existing Name guide). Destroying it archives every version, and the name cannot be reused. Changing this replaces the resource.",
				MarkdownDescription: "The name of the compute config, unique within its cloud. Creating one under a name that already exists fails: import its latest version, edit it, and apply to publish the next one (see [Compute Config: Creating Under an Existing Name](../guides/compute-config-existing-name.md)). Destroying it archives every version, and the name cannot be reused. Changing this replaces the resource.",
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.RequiresReplace(),
				},
			},
			"cloud_id": schema.StringAttribute{
				Required:            true,
				Description:         "The ID of the Anyscale cloud to use for launching clusters. The cloud is immutable once set: changing it to a genuinely different cloud is rejected at apply time. To reference a cloud by name instead of by id, look it up with the anyscale_cloud data source (cloud_id = data.anyscale_cloud.example.id).",
				MarkdownDescription: "The ID of the Anyscale cloud to use for launching clusters. The cloud is immutable once set: changing it to a genuinely different cloud is rejected at apply time. To reference a cloud by name instead of by id, look it up with the [`anyscale_cloud` data source](../data-sources/cloud.md) (`cloud_id = data.anyscale_cloud.example.id`).",
			},
			"cloud_resource": schema.StringAttribute{
				Optional:            true,
				Description:         "The cloud resource to use for this workload. Defaults to the primary cloud resource of the Cloud. Use this to target a specific deployment within a cloud that has multiple resources.",
				MarkdownDescription: "The cloud resource to use for this workload. Defaults to the primary cloud resource of the Cloud. Use this to target a specific deployment within a cloud that has multiple resources.",
			},

			"zones": schema.ListAttribute{
				ElementType:         types.StringType,
				Optional:            true,
				Description:         "Availability zones to consider for this cluster. Defaults to all zones in the cloud's region.",
				MarkdownDescription: "Availability zones to consider for this cluster. Defaults to all zones in the cloud's region.",
			},
			"min_resources": schema.MapAttribute{
				ElementType:         types.Float64Type,
				Optional:            true,
				Description:         "Total minimum logical resources across all nodes in the cluster (e.g., {\"CPU\": 4, \"GPU\": 1}).",
				MarkdownDescription: "Total minimum logical resources across all nodes in the cluster (e.g., `{\"CPU\": 4, \"GPU\": 1}`).",
			},
			"max_resources": schema.MapAttribute{
				ElementType:         types.Float64Type,
				Optional:            true,
				Description:         "Total maximum logical resources across all nodes in the cluster (e.g., {\"CPU\": 100, \"GPU\": 8}).",
				MarkdownDescription: "Total maximum logical resources across all nodes in the cluster (e.g., `{\"CPU\": 100, \"GPU\": 8}`).",
			},
			"enable_cross_zone_scaling": schema.BoolAttribute{
				Optional:            true,
				Computed:            true,
				Default:             booldefault.StaticBool(false),
				Description:         "Allow instances in the cluster to be run across multiple zones. Defaults to false. Recommended for production services.",
				MarkdownDescription: "Allow instances in the cluster to be run across multiple zones. Defaults to `false`. Recommended for production services.",
			},
			"idle_termination_minutes": schema.Int64Attribute{
				Optional: true,
				Computed: true,
				// No static Default: the backend defaults this to 120 on
				// create, but a static Default here would silently force an
				// existing config's real value (e.g. imported, or set before
				// this attribute existed) back to 120 on the next apply
				// whenever the user's config omits it -- the same silent
				// overwrite ImportState's flags recovery avoids. UseStateForUnknown
				// plus populating from the API response in Create/Update
				// (mirroring Read) is the correct idiom for a server-defaulted
				// value: it reflects whatever the backend actually set, once,
				// and then holds steady across plans that do not touch it.
				PlanModifiers: []planmodifier.Int64{
					int64planmodifier.UseStateForUnknown(),
				},
				Validators: []validator.Int64{
					int64validator.AtLeast(0),
				},
				Description:         "Number of minutes after which idle clusters using this compute config will be terminated. 0 disables idle termination. If never set, Anyscale's default (120) applies. Removing it from configuration later keeps the current value; set 120 explicitly to restore the default.",
				MarkdownDescription: "Number of minutes after which idle clusters using this compute config will be terminated. `0` disables idle termination. If never set, Anyscale's default (120) applies. Removing it from configuration later keeps the current value; set `120` explicitly to restore the default.",
			},
			"maximum_uptime_minutes": schema.Int64Attribute{
				// Optional only: the backend applies no default and returns null
				// when it is unset, so omitting it means "no maximum".
				Optional: true,
				Validators: []validator.Int64{
					int64validator.AtLeast(1),
				},
				Description:         "Maximum uptime in minutes before clusters using this compute config are forcibly terminated. Unset means no maximum; removing it from configuration removes the maximum on the next apply.",
				MarkdownDescription: "Maximum uptime in minutes before clusters using this compute config are forcibly terminated. Unset means no maximum; removing it from configuration removes the maximum on the next apply.",
			},
			"advanced_instance_config": schema.DynamicAttribute{
				Optional:            true,
				Description:         "Advanced instance configurations for this compute config to pass to the cloud provider when launching instances. Supports nested objects and mixed types.",
				MarkdownDescription: "Advanced instance configurations for this compute config to pass to the cloud provider when launching instances. Supports nested objects and mixed types.",
			},
			"auto_select_worker_config": schema.BoolAttribute{
				Optional:            true,
				Computed:            true,
				Default:             booldefault.StaticBool(false),
				Description:         "Defaults to false. If set to true, worker node groups are chosen at cluster launch time from an organization-level pool that Anyscale manages outside this compute config, instead of from worker_nodes. This pool is not tailored to a specific workload, is empty by default for organizations that have not configured one (in which case the cluster still launches with no worker nodes even though this is true), and its chosen node groups are never written back into worker_nodes in Terraform state.",
				MarkdownDescription: "Defaults to `false`. If set to true, worker node groups are chosen at cluster launch time from an organization-level pool that Anyscale manages outside this compute config, instead of from `worker_nodes`. This pool is not tailored to a specific workload, is empty by default for organizations that have not configured one (in which case the cluster still launches with no worker nodes even though this is true), and its chosen node groups are never written back into `worker_nodes` in Terraform state.",
			},
			"flags": schema.DynamicAttribute{
				Optional:            true,
				Description:         "A set of advanced cluster-level flags that can be used to configure a particular workload. Supports strings, numbers, and booleans.",
				MarkdownDescription: "A set of advanced cluster-level flags that can be used to configure a particular workload. Supports strings, numbers, and booleans.",
			},
			"version": schema.Int64Attribute{
				Computed:            true,
				Description:         "The version number of this compute config.",
				MarkdownDescription: "The version number of this compute config.",
			},
			"created_at": schema.StringAttribute{
				Computed:            true,
				Description:         "The timestamp when the compute config was created.",
				MarkdownDescription: "The timestamp when the compute config was created.",
			},
			"last_modified_at": schema.StringAttribute{
				Computed:            true,
				Description:         "The timestamp when the compute config was last modified.",
				MarkdownDescription: "The timestamp when the compute config was last modified.",
			},
			"head_node": schema.SingleNestedAttribute{
				Required:            true,
				Description:         "Configuration for the head node of the cluster.",
				MarkdownDescription: "Configuration for the head node of the cluster.",
				Attributes:          nodeConfigAttributes(),
			},
			"worker_nodes": schema.ListNestedAttribute{
				Optional:            true,
				Description:         "Configuration for the worker nodes of the cluster. If not provided, the cluster has no worker nodes (head node only). See auto_select_worker_config for a way to request an organization-managed worker pool instead of listing worker node types explicitly here.",
				MarkdownDescription: "Configuration for the worker nodes of the cluster. If not provided, the cluster has no worker nodes (head node only). See `auto_select_worker_config` for a way to request an organization-managed worker pool instead of listing worker node types explicitly here.",
				NestedObject: schema.NestedAttributeObject{
					Attributes: workerNodeConfigAttributes(),
				},
			},
			"additional_resources": schema.ListNestedAttribute{
				Optional:            true,
				Description:         "Additional cloud resources this compute config should also be able to launch clusters on, beyond the primary one described by the top-level attributes. Each entry is a full, independent deployment configuration keyed by cloud_resource. Omit this entirely for the common single-resource case - the top-level attributes are unaffected either way.",
				MarkdownDescription: "Additional cloud resources this compute config should also be able to launch clusters on, beyond the primary one described by the top-level attributes (`zones`, `min_resources`, `max_resources`, `enable_cross_zone_scaling`, `advanced_instance_config`, `flags`, `auto_select_worker_config`, `head_node`, `worker_nodes`). Each entry is a full, independent deployment configuration keyed by `cloud_resource`. Omit this entirely for the common single-resource case - the top-level attributes are unaffected either way, and existing single-resource configs remain byte-identical.",
				NestedObject: schema.NestedAttributeObject{
					Attributes: additionalResourceAttributes(),
				},
			},
		},
	}
}

// additionalResourceAttributes returns the schema attributes for one
// additional_resources entry: the per-entry node-config core -
// everything from the top-level schema EXCEPT the shared cluster-level
// fields (cloud_id, idle_termination_minutes, maximum_uptime_minutes),
// which stay top-level and apply to every entry.
func additionalResourceAttributes() map[string]schema.Attribute {
	return map[string]schema.Attribute{
		"cloud_resource": schema.StringAttribute{
			Required:            true,
			Description:         "The cloud resource this entry targets. Must be unique across additional_resources, and distinct from the top-level cloud_resource when that is also explicitly set (validated at plan time). If the top-level cloud_resource is left unset, this is not checked against the cloud's implicit default resource, and a collision would only surface as an error from Anyscale at apply.",
			MarkdownDescription: "The cloud resource this entry targets. Must be unique across `additional_resources`, and distinct from the top-level `cloud_resource` when that is also explicitly set (validated at plan time). If the top-level `cloud_resource` is left unset, this is not checked against the cloud's implicit default resource, and a collision would only surface as an error from Anyscale at apply.",
		},
		"zones": schema.ListAttribute{
			ElementType:         types.StringType,
			Optional:            true,
			Description:         "Availability zones to consider for this entry. Defaults to all zones in the cloud's region.",
			MarkdownDescription: "Availability zones to consider for this entry. Defaults to all zones in the cloud's region.",
		},
		"min_resources": schema.MapAttribute{
			ElementType:         types.Float64Type,
			Optional:            true,
			Description:         "Total minimum logical resources across all nodes launched on this entry's cloud resource.",
			MarkdownDescription: "Total minimum logical resources across all nodes launched on this entry's cloud resource.",
		},
		"max_resources": schema.MapAttribute{
			ElementType:         types.Float64Type,
			Optional:            true,
			Description:         "Total maximum logical resources across all nodes launched on this entry's cloud resource.",
			MarkdownDescription: "Total maximum logical resources across all nodes launched on this entry's cloud resource.",
		},
		"enable_cross_zone_scaling": schema.BoolAttribute{
			Optional:            true,
			Computed:            true,
			Default:             booldefault.StaticBool(false),
			Description:         "Allow instances launched on this entry's cloud resource to run across multiple zones. Defaults to false.",
			MarkdownDescription: "Allow instances launched on this entry's cloud resource to run across multiple zones. Defaults to `false`.",
		},
		"advanced_instance_config": schema.StringAttribute{
			Optional:            true,
			Description:         "Advanced instance configurations for this entry, passed through to the cloud provider, as a JSON string. Use jsonencode() for HCL objects. Unlike the top-level advanced_instance_config, this can't be a native/dynamic value: additional_resources is a list, and Terraform doesn't support a dynamic type nested inside a list.",
			MarkdownDescription: "Advanced instance configurations for this entry, passed through to the cloud provider, as a JSON string. Use `jsonencode()` for HCL objects. Unlike the top-level `advanced_instance_config`, this can't be a native/dynamic value: `additional_resources` is a list, and Terraform doesn't support a dynamic type nested inside a list.",
		},
		"flags": schema.StringAttribute{
			Optional:            true,
			Description:         "Advanced cluster-level flags for this entry, as a JSON string. Use jsonencode() for HCL objects. Unlike the top-level flags, this can't be a native/dynamic value, for the same reason as advanced_instance_config above.",
			MarkdownDescription: "Advanced cluster-level flags for this entry, as a JSON string. Use `jsonencode()` for HCL objects. Unlike the top-level `flags`, this can't be a native/dynamic value, for the same reason as `advanced_instance_config` above.",
		},
		"auto_select_worker_config": schema.BoolAttribute{
			Optional:            true,
			Computed:            true,
			Default:             booldefault.StaticBool(false),
			Description:         "If set to true, worker node groups for this entry are chosen automatically based on workload, instead of from this entry's worker_nodes.",
			MarkdownDescription: "If set to true, worker node groups for this entry are chosen automatically based on workload, instead of from this entry's `worker_nodes`.",
		},
		"head_node": schema.SingleNestedAttribute{
			Required:            true,
			Description:         "Configuration for the head node launched on this entry's cloud resource.",
			MarkdownDescription: "Configuration for the head node launched on this entry's cloud resource.",
			Attributes:          nodeConfigAttributes(),
		},
		"worker_nodes": schema.ListNestedAttribute{
			Optional:            true,
			Description:         "Configuration for the worker nodes launched on this entry's cloud resource. If not provided, this entry has no worker nodes (head node only).",
			MarkdownDescription: "Configuration for the worker nodes launched on this entry's cloud resource. If not provided, this entry has no worker nodes (head node only).",
			NestedObject: schema.NestedAttributeObject{
				Attributes: workerNodeConfigAttributes(),
			},
		},
	}
}

// nodeConfigAttributes returns the schema attributes for a node configuration.
func nodeConfigAttributes() map[string]schema.Attribute {
	return map[string]schema.Attribute{
		"instance_type": schema.StringAttribute{
			Required:            true,
			Description:         "Cloud provider instance type (e.g., m5.2xlarge on AWS, n2-standard-8 on GCP). Use 'custom' when required_resources is provided.",
			MarkdownDescription: "Cloud provider instance type (e.g., `m5.2xlarge` on AWS, `n2-standard-8` on GCP). Use `custom` when `required_resources` is provided.",
		},
		"warm_pool": schema.StringAttribute{
			Optional:            true,
			Description:         "Name of an anyscale_warm_pool that already exists in the same cloud; apply fails otherwise. Set instance_type to the pool's instance type. See Warm pools in the Compute Config guide.",
			MarkdownDescription: "Name of an [`anyscale_warm_pool`](../resources/warm_pool.md) that already exists in the same cloud; apply fails otherwise. Set `instance_type` to the pool's instance type. See [Warm pools](../guides/compute-config.md#warm-pools).",
		},
		"resources": schema.MapAttribute{
			// Optional only: the backend never fills it in when omitted, so
			// omitting it means "use the instance's capacity".
			ElementType:         types.Float64Type,
			Optional:            true,
			Description:         "The logical resources Ray schedules against for this node group (CPU, GPU, memory, and custom resources). Leave it unset to fall back to the instance's actual capacity; set it to override what Ray sees, independent of the instance's real hardware.",
			MarkdownDescription: "The logical resources Ray schedules against for this node group (CPU, GPU, memory, and custom resources). Leave it unset to fall back to the instance's actual capacity; set it to override what Ray sees, independent of the instance's real hardware.",
		},
		"required_resources": schema.SingleNestedAttribute{
			Optional:            true,
			Description:         "Explicit hardware requirements for custom instance types (free pod shapes).",
			MarkdownDescription: "Explicit hardware requirements for custom instance types (free pod shapes).",
			Attributes: map[string]schema.Attribute{
				"cpu": schema.Int64Attribute{
					Optional:            true,
					Description:         "Number of CPUs to allocate.",
					MarkdownDescription: "Number of CPUs to allocate.",
				},
				"memory": schema.StringAttribute{
					Optional:            true,
					CustomType:          MemoryQuantityType{},
					Description:         "Amount of memory to allocate. Can be specified as bytes (int) or as a string with units (e.g., '4Gi', '1024Mi'). State may show this in either form (a plain byte count after import, or your own unit-string on the next apply) - both are treated as the same value, so this never produces a plan diff on its own.",
					MarkdownDescription: "Amount of memory to allocate. Can be specified as bytes (int) or as a string with units (e.g., `4Gi`, `1024Mi`). State may show this in either form (a plain byte count after import, or your own unit-string on the next apply) - both are treated as the same value, so this never produces a plan diff on its own.",
				},
				"gpu": schema.Int64Attribute{
					Optional:            true,
					Description:         "Number of GPUs to allocate.",
					MarkdownDescription: "Number of GPUs to allocate.",
				},
				"accelerator": schema.StringAttribute{
					Optional:            true,
					Description:         "Type of accelerator (e.g., 'T4', 'L4', 'A100', 'H100', 'TPU-V6E').",
					MarkdownDescription: "Type of accelerator (e.g., `T4`, `L4`, `A100`, `H100`, `TPU-V6E`).",
				},
				"tpu": schema.Int64Attribute{
					Optional:            true,
					Description:         "Number of TPUs to allocate.",
					MarkdownDescription: "Number of TPUs to allocate.",
				},
				"tpu_hosts": schema.Int64Attribute{
					Optional:            true,
					Description:         "Number of TPU hosts (for anyscale/tpu_hosts custom resource).",
					MarkdownDescription: "Number of TPU hosts (for `anyscale/tpu_hosts` custom resource).",
				},
				"cpu_architecture": schema.StringAttribute{
					Optional:            true,
					Description:         "CPU architecture to select, e.g. x86_64 or arm64. Defaults to x86_64 when unset.",
					MarkdownDescription: "CPU architecture to select, e.g. `x86_64` or `arm64`. Defaults to `x86_64` when unset.",
				},
			},
		},
		"labels": schema.MapAttribute{
			ElementType:         types.StringType,
			Optional:            true,
			Description:         "Labels to associate the node with for scheduling purposes.",
			MarkdownDescription: "Labels to associate the node with for scheduling purposes.",
		},
		"required_labels": schema.MapAttribute{
			ElementType:         AcceleratorLabelType{},
			Optional:            true,
			PlanModifiers:       []planmodifier.Map{keepEquivalentAcceleratorLabels{}},
			Description:         "Required labels that must be present on the node for scheduling purposes. Only 'ray.io/accelerator-type' and 'ray.io/tpu-topology' are supported; any other key is rejected. An accelerator type and a GPU or TPU count require each other. See the Accelerators and GPUs section of the compute config guide.",
			MarkdownDescription: "Required labels that must be present on the node for scheduling purposes. Only `ray.io/accelerator-type` and `ray.io/tpu-topology` are supported; any other key is rejected. An accelerator type and a GPU or TPU count require each other. See [Accelerators and GPUs](../guides/compute-config.md#accelerators-and-gpus).",
		},
		"advanced_instance_config": schema.StringAttribute{
			CustomType:          jsontypes.NormalizedType{},
			Optional:            true,
			Description:         "Advanced instance configurations that will be passed through to the cloud provider as a JSON string. Use jsonencode() for HCL objects. Unlike the top-level advanced_instance_config, this can't be a native/dynamic value: it's also used inside the worker_nodes list, and Terraform doesn't support a dynamic type nested inside a list.",
			MarkdownDescription: "Advanced instance configurations that will be passed through to the cloud provider as a JSON string. Use `jsonencode()` for HCL objects. Unlike the top-level `advanced_instance_config`, this can't be a native/dynamic value: it's also used inside the `worker_nodes` list, and Terraform doesn't support a dynamic type nested inside a list.",
		},
		"flags": schema.StringAttribute{
			CustomType:          jsontypes.NormalizedType{},
			Optional:            true,
			Description:         "Node-level flags specifying advanced or experimental options as a JSON string. Use jsonencode() for HCL objects. Unlike the top-level flags, this can't be a native/dynamic value: it's also used inside the worker_nodes list, and Terraform doesn't support a dynamic type nested inside a list.",
			MarkdownDescription: "Node-level flags specifying advanced or experimental options as a JSON string. Use `jsonencode()` for HCL objects. Unlike the top-level `flags`, this can't be a native/dynamic value: it's also used inside the `worker_nodes` list, and Terraform doesn't support a dynamic type nested inside a list.",
		},
		"cloud_deployment": schema.SingleNestedAttribute{
			Optional:            true,
			Description:         "Cloud deployment selectors for this node; one or more selectors may be passed to target a specific deployment.",
			MarkdownDescription: "Cloud deployment selectors for this node; one or more selectors may be passed to target a specific deployment.",
			Attributes: map[string]schema.Attribute{
				"provider": schema.StringAttribute{
					Optional:            true,
					Description:         "Cloud provider name, e.g., aws or gcp.",
					MarkdownDescription: "Cloud provider name, e.g., `aws` or `gcp`.",
				},
				"region": schema.StringAttribute{
					Optional:            true,
					Description:         "Cloud provider region, e.g., us-west-2.",
					MarkdownDescription: "Cloud provider region, e.g., `us-west-2`.",
				},
				"machine_pool": schema.StringAttribute{
					Optional:            true,
					Description:         "Machine pool name.",
					MarkdownDescription: "Machine pool name.",
				},
				"id": schema.StringAttribute{
					Optional:            true,
					Description:         "The target cloud resource's ID. Unlike the top-level cloud_resource attribute (which takes a name), this is matched by ID.",
					MarkdownDescription: "The target cloud resource's ID. Unlike the top-level `cloud_resource` attribute (which takes a name), this is matched by ID.",
				},
			},
		},
	}
}

// workerNodeConfigAttributes returns the schema attributes for a worker node configuration.
func workerNodeConfigAttributes() map[string]schema.Attribute {
	attrs := nodeConfigAttributes()

	// Add worker-specific fields
	attrs["name"] = schema.StringAttribute{
		Optional:            true,
		Computed:            true,
		Description:         "Unique name of this worker group. Defaults to the worker's instance_type when not set.",
		MarkdownDescription: "Unique name of this worker group. Defaults to the worker's `instance_type` when not set.",
		PlanModifiers: []planmodifier.String{
			// Reuses the prior name only for the same worker group at this
			// index; a shifted or brand-new element stays unknown and takes the
			// name the API assigns. See compute_config_worker_plan_modifiers.go.
			workerNameUseStateForSameWorker(),
		},
	}
	attrs["min_nodes"] = schema.Int64Attribute{
		Optional:            true,
		Computed:            true,
		Default:             int64default.StaticInt64(0),
		Description:         "Minimum number of nodes of this type that will be kept running in the cluster.",
		MarkdownDescription: "Minimum number of nodes of this type that will be kept running in the cluster.",
	}
	attrs["max_nodes"] = schema.Int64Attribute{
		Optional:            true,
		Computed:            true,
		Default:             int64default.StaticInt64(10),
		Description:         "Maximum number of nodes of this type that can be running in the cluster.",
		MarkdownDescription: "Maximum number of nodes of this type that can be running in the cluster.",
	}
	attrs["market_type"] = schema.StringAttribute{
		Optional:            true,
		Computed:            true,
		Default:             stringdefault.StaticString("ON_DEMAND"),
		Description:         "The type of instances to use: ON_DEMAND (standard pricing), SPOT (discounted, interruptible), or PREFER_SPOT (prefer spot with on-demand fallback).",
		MarkdownDescription: "The type of instances to use: `ON_DEMAND` (standard pricing), `SPOT` (discounted, interruptible), or `PREFER_SPOT` (prefer spot with on-demand fallback).",
		// The wire has no market_type field, only the use_spot/fallback_to_ondemand
		// pair workerNodeConfigToAPI derives from these three values. Anything else
		// would send neither, read back as ON_DEMAND, and fail the apply as an
		// inconsistent result after the version was already created.
		Validators: []validator.String{
			stringvalidator.OneOf("ON_DEMAND", "SPOT", "PREFER_SPOT"),
		},
	}

	return attrs
}

func (r *ComputeConfigResource) Configure(ctx context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	if client, ok := clientFromProviderData(req.ProviderData, "Unexpected Resource Configure Type", &resp.Diagnostics); ok {
		r.client = client
	}
}

// customResourceNamedSlots are the resource-map keys the API models as
// dedicated numeric fields (matching resourceMapToAPI's own cpu/gpu/memory/
// object_store_memory split) - these accept fractional values. Every other
// key is a "custom resource" the backend stores as a whole integer.
var customResourceNamedSlots = map[string]struct{}{
	"cpu": {}, "gpu": {}, "memory": {}, "object_store_memory": {},
}

// ValidateConfig runs the compute_config-specific plan-time checks the
// backend doesn't reliably enforce for us: rejecting a non-integer custom
// resource amount (hard - the backend truncates a fractional custom resource
// amount, and since these are plain Optional Map(Float64) attributes,
// Terraform Core's own post-apply consistency check then crashes the apply
// on the resulting config-vs-state mismatch, live-confirmed; a plan-time
// warning cannot prevent that crash, so this one must reject), worker node
// bounds (hard - the backend already 422s this, so this is free hardening,
// just earlier and clearer), and instance_type/required_resources conflicts
// (warning - the backend accepts them today, so a hard reject here would
// newly break a currently-applying config).
func (r *ComputeConfigResource) ValidateConfig(ctx context.Context, req resource.ValidateConfigRequest, resp *resource.ValidateConfigResponse) {
	var data ComputeConfigResourceModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &data)...)
	if resp.Diagnostics.HasError() {
		return
	}

	// The whole-number custom resource check is scoped to per-node resources
	// only (the confirmed crash case, below) - min_resources/max_resources
	// already fail cleanly today on a fractional value (a real 422, just a
	// more technical message than ideal), so they are deliberately left out
	// of scope here rather than guessed at with the wrong constraint shape
	// (min/max_resources appears to require whole numbers even for named
	// slots like CPU, unlike per-node resources).

	if !data.HeadNode.IsNull() && !data.HeadNode.IsUnknown() {
		var headNode NodeConfigModel
		headDiags := data.HeadNode.As(ctx, &headNode, basetypes.ObjectAsOptions{})
		resp.Diagnostics.Append(headDiags...)
		if !headDiags.HasError() {
			resp.Diagnostics.Append(validateNodeConfig(ctx, path.Root("head_node"), headNode)...)
		}
	}

	resp.Diagnostics.Append(validateCloudResourceUniqueness(ctx, data)...)
	resp.Diagnostics.Append(validateAdditionalResourceNodes(ctx, data.AdditionalResources)...)

	if data.WorkerNodes.IsNull() || data.WorkerNodes.IsUnknown() {
		return
	}

	// Track every worker's EFFECTIVE name (explicit if set, else the
	// instance_type it would default to) so a collision warning covers both
	// shapes: (a) 2+ unnamed workers that would derive the identical default
	// - disambiguateDefaultedWorkerNames auto-fixes this one, this just
	// explains it happened; (b) 2+ workers with the SAME EXPLICIT name (or
	// an explicit name that happens to match another worker's default) -
	// nothing auto-fixes this one (renaming a user's explicit value would
	// misrepresent config-vs-state, the same rule the whole-number custom
	// resource crash taught us), so a plan-time warning is the ONLY place
	// this ever surfaces: the backend silently stores both (live-confirmed)
	// and Ray's name-keyed autoscaler dict would shadow one of them at
	// cluster launch with no error anywhere.
	type effectiveNameUser struct {
		explicit bool
	}
	effectiveNames := map[string][]effectiveNameUser{}

	for i, workerValue := range data.WorkerNodes.Elements() {
		workerObj, ok := workerValue.(types.Object)
		if !ok {
			continue
		}
		var worker WorkerNodeConfigModel
		workerDiags := workerObj.As(ctx, &worker, basetypes.ObjectAsOptions{})
		resp.Diagnostics.Append(workerDiags...)
		if workerDiags.HasError() {
			continue
		}

		workerPath := path.Root("worker_nodes").AtListIndex(i)
		resp.Diagnostics.Append(validateNodeConfig(ctx, workerPath, worker.NodeConfigModel)...)
		resp.Diagnostics.Append(validateWorkerNodeBounds(workerPath, worker.MinNodes, worker.MaxNodes)...)

		switch {
		case !worker.Name.IsNull() && !worker.Name.IsUnknown():
			name := worker.Name.ValueString()
			effectiveNames[name] = append(effectiveNames[name], effectiveNameUser{explicit: true})
		case !worker.InstanceType.IsNull() && !worker.InstanceType.IsUnknown():
			name := worker.InstanceType.ValueString()
			effectiveNames[name] = append(effectiveNames[name], effectiveNameUser{explicit: false})
		}
	}

	for name, users := range effectiveNames {
		if len(users) < 2 {
			continue
		}
		anyExplicit := false
		for _, u := range users {
			if u.explicit {
				anyExplicit = true
				break
			}
		}
		if anyExplicit {
			resp.Diagnostics.AddAttributeWarning(
				path.Root("worker_nodes"),
				"Multiple Worker Groups Share the Same Name",
				fmt.Sprintf(
					"%d worker groups would resolve to the name %q, at least one of them explicitly configured. This provider does NOT rename an explicitly-set worker name, and the backend accepts duplicate names without error - but the cluster autoscaler indexes worker groups by name, so only one of these is likely to actually run. Give each worker group a distinct name to avoid this.",
					len(users), name,
				),
			)
		} else {
			resp.Diagnostics.AddAttributeWarning(
				path.Root("worker_nodes"),
				"Multiple Worker Groups Would Derive the Same Name",
				fmt.Sprintf(
					"%d worker groups use instance_type %q and leave name unset. Each would otherwise derive the identical default name (the instance_type itself), which the backend's cluster autoscaler indexes by name - this provider automatically appends a disambiguating suffix (e.g. \"-2\") to keep them distinct, but setting explicit, distinct names is recommended for clarity.",
					len(users), name,
				),
			)
		}
	}
}

// validateAdditionalResourceNodes runs the per-node checks on the head and worker nodes of every
// additional_resources entry, which the backend validates like the primary nodes (they become
// deployment_configs entries of the same compute config). Entries, nodes and lists that are
// not yet known are skipped. Diagnostics carry the nested attribute path.
func validateAdditionalResourceNodes(ctx context.Context, additional types.List) diag.Diagnostics {
	var diags diag.Diagnostics
	if additional.IsNull() || additional.IsUnknown() {
		return diags
	}
	for i, v := range additional.Elements() {
		obj, ok := v.(types.Object)
		if !ok || obj.IsNull() || obj.IsUnknown() {
			continue
		}
		var entry AdditionalResourceModel
		if d := obj.As(ctx, &entry, basetypes.ObjectAsOptions{}); d.HasError() {
			diags.Append(d...)
			continue
		}
		entryPath := path.Root("additional_resources").AtListIndex(i)

		if !entry.HeadNode.IsNull() && !entry.HeadNode.IsUnknown() {
			var head NodeConfigModel
			if d := entry.HeadNode.As(ctx, &head, basetypes.ObjectAsOptions{}); d.HasError() {
				diags.Append(d...)
			} else {
				diags.Append(validateNodeConfig(ctx, entryPath.AtName("head_node"), head)...)
			}
		}

		if entry.WorkerNodes.IsNull() || entry.WorkerNodes.IsUnknown() {
			continue
		}
		for j, wv := range entry.WorkerNodes.Elements() {
			wobj, ok := wv.(types.Object)
			if !ok || wobj.IsNull() || wobj.IsUnknown() {
				continue
			}
			var worker WorkerNodeConfigModel
			if d := wobj.As(ctx, &worker, basetypes.ObjectAsOptions{}); d.HasError() {
				diags.Append(d...)
				continue
			}
			diags.Append(validateNodeConfig(ctx, entryPath.AtName("worker_nodes").AtListIndex(j), worker.NodeConfigModel)...)
		}
	}
	return diags
}

// validateCloudResourceUniqueness ensures the top-level cloud_resource and
// every additional_resources[].cloud_resource are pairwise distinct: each
// cloud_resource identifies a single deployment_configs entry, so a
// duplicate would be genuinely ambiguous - both at the backend (which entry
// "wins") and in this provider's own read-back matching.
func validateCloudResourceUniqueness(ctx context.Context, data ComputeConfigResourceModel) diag.Diagnostics {
	var diags diag.Diagnostics

	users := map[string][]path.Path{}
	if !data.CloudResource.IsNull() && !data.CloudResource.IsUnknown() {
		if name := data.CloudResource.ValueString(); name != "" {
			users[name] = append(users[name], path.Root("cloud_resource"))
		}
	}

	if !data.AdditionalResources.IsNull() && !data.AdditionalResources.IsUnknown() {
		for i, entryValue := range data.AdditionalResources.Elements() {
			entryObj, ok := entryValue.(types.Object)
			if !ok {
				continue
			}
			var entry AdditionalResourceModel
			entryDiags := entryObj.As(ctx, &entry, basetypes.ObjectAsOptions{})
			diags.Append(entryDiags...)
			if entryDiags.HasError() {
				continue
			}
			if entry.CloudResource.IsNull() || entry.CloudResource.IsUnknown() {
				continue
			}
			if name := entry.CloudResource.ValueString(); name != "" {
				entryPath := path.Root("additional_resources").AtListIndex(i).AtName("cloud_resource")
				users[name] = append(users[name], entryPath)
			}
		}
	}

	for name, paths := range users {
		if len(paths) < 2 {
			continue
		}
		for _, p := range paths {
			diags.AddAttributeError(
				p,
				"Duplicate cloud_resource",
				fmt.Sprintf(
					"cloud_resource %q is used by %d entries (the top-level cloud_resource and/or additional_resources). Each cloud_resource identifies a single deployment configuration and may be used by at most one entry - give each a distinct cloud_resource.",
					name, len(paths),
				),
			)
		}
	}

	return diags
}

// validateNodeConfig runs the checks shared by head_node and each
// worker_nodes element.
func validateNodeConfig(ctx context.Context, nodePath path.Path, node NodeConfigModel) diag.Diagnostics {
	var diags diag.Diagnostics
	diags.Append(validateWholeNumberCustomResources(nodePath.AtName("resources"), node.Resources)...)
	diags.Append(validateInstanceTypeXORRequiredResources(nodePath, node.InstanceType, node.RequiredResources)...)
	diags.Append(validateWarmPool(nodePath, node.WarmPool, node.InstanceType)...)
	diags.Append(validateRequiredLabels(ctx, nodePath, node.RequiredLabels, node.Labels, node.RequiredResources)...)
	diags.Append(validateGPUAcceleratorConsistency(ctx, nodePath, node.RequiredLabels, node.Labels, node.RequiredResources)...)
	return diags
}

// allowedRequiredLabelKeys mirrors the backend's own ALLOWED_REQUIRED_LABEL_KEYS
// constant (compute_templates.py) - the only two keys the API accepts here.
var allowedRequiredLabelKeys = map[string]struct{}{
	"ray.io/accelerator-type": {},
	"ray.io/tpu-topology":     {},
}

// validateRequiredLabels implements GPU/TPU cross-validation, mirroring
// the backend's own root_validators (check_required_labels_keys,
// check_gpu_accelerator_consistency, check_tpu_accelerator_consistency) so a
// misconfigured required_labels value fails at plan time with the same
// actionable message, rather than waiting for the apply-time 422. This is a
// HARD error: required_labels is a brand new attribute with no existing
// usage through this provider to protect, so there is no currently-applying
// config this could break.
func validateRequiredLabels(ctx context.Context, nodePath path.Path, requiredLabels types.Map, labels types.Map, requiredResources types.Object) diag.Diagnostics {
	var diags diag.Diagnostics
	if requiredLabels.IsNull() || requiredLabels.IsUnknown() {
		return diags
	}

	elements := requiredLabels.Elements()

	var unsupportedKeys []string
	for key := range elements {
		if _, ok := allowedRequiredLabelKeys[key]; !ok {
			unsupportedKeys = append(unsupportedKeys, key)
		}
	}
	if len(unsupportedKeys) > 0 {
		sort.Strings(unsupportedKeys)
		diags.AddAttributeError(
			nodePath.AtName("required_labels"),
			"Unsupported required_labels Key",
			fmt.Sprintf(
				"required_labels has unsupported key(s): %s. Only \"ray.io/accelerator-type\" and \"ray.io/tpu-topology\" are supported.",
				strings.Join(unsupportedKeys, ", "),
			),
		)
		return diags // further checks below assume only allowed keys are present
	}

	// Any input that is not yet known defers its part of the check to a later plan, rather than
	// being read as missing: a node whose required_resources or label values come from another
	// resource must not fail before they resolve.
	acceleratorType, _, typeKnown := acceleratorTypeFromLabels(nodePath, requiredLabels, labels)
	if !typeKnown || acceleratorType == "" {
		return diags
	}

	if strings.HasPrefix(strings.ToUpper(acceleratorType), "TPU") {
		var missing []string
		if !requiredResources.IsUnknown() {
			var reqRes RequiredResourcesModel
			if !requiredResources.IsNull() {
				reqResDiags := requiredResources.As(ctx, &reqRes, basetypes.ObjectAsOptions{})
				diags.Append(reqResDiags...)
				if reqResDiags.HasError() {
					return diags
				}
			}
			if !reqRes.TPU.IsUnknown() && (reqRes.TPU.IsNull() || reqRes.TPU.ValueInt64() <= 0) {
				missing = append(missing, "required_resources.tpu (> 0)")
			}
			if !reqRes.TPUHosts.IsUnknown() && (reqRes.TPUHosts.IsNull() || reqRes.TPUHosts.ValueInt64() <= 0) {
				missing = append(missing, "required_resources.tpu_hosts (> 0)")
			}
		}
		if topology, _, topologyKnown := firstLabel("ray.io/tpu-topology", requiredLabels, labels); topologyKnown && topology == "" {
			missing = append(missing, "ray.io/tpu-topology (in required_labels or labels)")
		}
		if len(missing) > 0 {
			diags.AddAttributeError(
				nodePath.AtName("required_labels"),
				"Incomplete TPU Configuration",
				fmt.Sprintf(
					"required_labels sets ray.io/accelerator-type to %q, a TPU accelerator type, but is missing: %s.",
					acceleratorType, strings.Join(missing, ", "),
				),
			)
		}
		return diags
	}

	// A non-TPU accelerator type needs a GPU count; that pairing is validated, in both
	// directions, by validateGPUAcceleratorConsistency.
	return diags
}

// validateGPUAcceleratorConsistency mirrors the part of the backend's
// check_gpu_accelerator_consistency that every backend version enforces: a
// ray.io/accelerator-type label with no GPU count, or a GPU count above 0 that names no
// accelerator at all. It reads only what the node submits - required_resources.gpu, the label from
// required_labels else labels, and required_resources.accelerator - and never instance_type, so an
// unset gpu means "no GPU" here exactly as it does there. A label may be one model or a set such
// as in(A10G,L4); either needs a GPU count. required_resources.accelerator names the accelerator
// too, so a GPU count beside it alone passes: newer backends accept that and older ones answer
// with their own error, which is a better arbiter than a plan-time guess. A label that disagrees
// with required_resources.accelerator, a set beside either alias, and a malformed or TPU-named set
// are also left to the API, whose answer differs between backend versions. A TPU accelerator type
// (starting with "TPU") is exempt and validated by the TPU check in validateRequiredLabels.
//
// Anything not yet known - either label map, a label value, required_resources, gpu or accelerator
// - defers the check to a later plan rather than being read as absent or as zero.
func validateGPUAcceleratorConsistency(ctx context.Context, nodePath path.Path, requiredLabels types.Map, labels types.Map, requiredResources types.Object) diag.Diagnostics {
	var diags diag.Diagnostics

	acceleratorType, typePath, typeKnown := acceleratorTypeFromLabels(nodePath, requiredLabels, labels)
	if !typeKnown {
		return diags
	}
	if strings.HasPrefix(strings.ToUpper(acceleratorType), "TPU") {
		return diags
	}

	var gpu int64
	aliasSet := false
	switch {
	case requiredResources.IsUnknown():
		return diags
	case !requiredResources.IsNull():
		var reqRes RequiredResourcesModel
		if asDiags := requiredResources.As(ctx, &reqRes, basetypes.ObjectAsOptions{}); asDiags.HasError() {
			diags.Append(asDiags...)
			return diags
		}
		if reqRes.GPU.IsUnknown() {
			return diags
		}
		if !reqRes.GPU.IsNull() {
			gpu = reqRes.GPU.ValueInt64()
		}
		if reqRes.Accelerator.IsUnknown() {
			return diags
		}
		aliasSet = !reqRes.Accelerator.IsNull() && reqRes.Accelerator.ValueString() != ""
	}

	hasGPU, hasType := gpu > 0, acceleratorType != ""
	switch {
	case hasType && !hasGPU:
		diags.AddAttributeError(
			typePath,
			"Missing GPU Count for Accelerator Type",
			fmt.Sprintf(
				"ray.io/accelerator-type is set to %q, which requires required_resources.gpu to be set to a value greater than 0.",
				acceleratorType,
			),
		)
	case hasGPU && !hasType && !aliasSet:
		diags.AddAttributeError(
			nodePath.AtName("required_resources").AtName("gpu"),
			"Missing Accelerator Type for GPU Count",
			fmt.Sprintf(
				"required_resources.gpu is %d, which requires ray.io/accelerator-type to be set in required_labels (or labels). "+
					"Example: required_labels = { \"ray.io/accelerator-type\" = \"T4\" }.",
				gpu,
			),
		)
	}
	return diags
}

// firstLabel resolves a label key across maps in order, the way the backend resolves
// ray.io/accelerator-type: the first map holding a non-empty value for key wins. known is false
// when an unknown map or an unknown value is met before one is found, since it could still supply
// the key. from indexes the map the value came from.
func firstLabel(key string, maps ...types.Map) (value string, from int, known bool) {
	for i, m := range maps {
		if m.IsUnknown() {
			return "", 0, false
		}
		if m.IsNull() {
			continue
		}
		v, ok := m.Elements()[key]
		if !ok {
			continue
		}
		str, isStr := labelElementString(v)
		if !isStr || str.IsUnknown() {
			return "", 0, false
		}
		if !str.IsNull() && str.ValueString() != "" {
			return str.ValueString(), i, true
		}
	}
	return "", 0, true
}

// acceleratorTypeFromLabels resolves ray.io/accelerator-type from required_labels, else labels.
// typePath is the attribute that supplied a non-empty type; for an absent type it is
// required_labels, the attribute a practitioner would add it to.
func acceleratorTypeFromLabels(nodePath path.Path, requiredLabels, labels types.Map) (acceleratorType string, typePath path.Path, known bool) {
	acceleratorType, from, known := firstLabel("ray.io/accelerator-type", requiredLabels, labels)
	typePath = nodePath.AtName("required_labels")
	if known && acceleratorType != "" && from == 1 {
		typePath = nodePath.AtName("labels")
	}
	return acceleratorType, typePath, known
}

// validateWholeNumberCustomResources rejects a non-integer value on any
// resource-map key the backend doesn't treat as a named numeric slot.
func validateWholeNumberCustomResources(mapPath path.Path, resources types.Map) diag.Diagnostics {
	var diags diag.Diagnostics
	if resources.IsNull() || resources.IsUnknown() {
		return diags
	}

	for key, value := range resources.Elements() {
		floatVal, ok := value.(types.Float64)
		if !ok || floatVal.IsNull() || floatVal.IsUnknown() {
			continue
		}
		if _, isNamedSlot := customResourceNamedSlots[strings.ToLower(key)]; isNamedSlot {
			continue
		}

		v := floatVal.ValueFloat64()
		if v == math.Trunc(v) {
			continue
		}

		diags.AddAttributeError(
			mapPath.AtMapKey(key),
			"Custom Resource Amount Must Be a Whole Number",
			fmt.Sprintf(
				"The backend stores custom resource amounts as whole integers, so %g would be silently truncated to %d - which Terraform Core then rejects as an inconsistent result after apply, since %v is a plain (non-Computed) attribute. Use a whole number instead (e.g. %d).",
				v, int64(math.Trunc(v)), mapPath, int64(math.Trunc(v)),
			),
		)
	}
	return diags
}

// validateWorkerNodeBounds enforces that max_nodes must be at least 1 and at
// least min_nodes. The backend already 422s both violations today, so this is
// free hardening - a HARD error, not a warning.
func validateWorkerNodeBounds(workerPath path.Path, minNodes, maxNodes types.Int64) diag.Diagnostics {
	var diags diag.Diagnostics
	if maxNodes.IsNull() || maxNodes.IsUnknown() {
		return diags
	}

	max := maxNodes.ValueInt64()
	if max < 1 {
		diags.AddAttributeError(
			workerPath.AtName("max_nodes"),
			"Invalid max_nodes",
			fmt.Sprintf("max_nodes must be at least 1, got %d.", max),
		)
		return diags
	}

	if minNodes.IsNull() || minNodes.IsUnknown() {
		return diags
	}
	if min := minNodes.ValueInt64(); max < min {
		diags.AddAttributeError(
			workerPath.AtName("max_nodes"),
			"Invalid max_nodes",
			fmt.Sprintf("max_nodes (%d) must be greater than or equal to min_nodes (%d).", max, min),
		)
	}
	return diags
}

// validateWarmPool checks a node's warm_pool: the name grammar, and that instance_type is set
// beside it, which the backend's check_warm_pool_has_instance_type requires. Whether the pool
// exists, is in the cloud, or has this instance type is left to the API. Unknown values defer.
func validateWarmPool(nodePath path.Path, warmPool, instanceType types.String) diag.Diagnostics {
	var diags diag.Diagnostics
	if warmPool.IsNull() || warmPool.IsUnknown() {
		return diags
	}
	if !warmPoolNamePattern.MatchString(warmPool.ValueString()) {
		diags.AddAttributeError(
			nodePath.AtName("warm_pool"),
			"Invalid warm_pool",
			fmt.Sprintf("warm_pool %q is not a valid warm pool name: a name %s. Set it to the name of an anyscale_warm_pool, or remove it.", warmPool.ValueString(), warmPoolNameRule),
		)
	}
	if !instanceType.IsUnknown() && (instanceType.IsNull() || instanceType.ValueString() == "") {
		diags.AddAttributeError(
			nodePath.AtName("instance_type"),
			"Missing instance_type for warm_pool",
			"warm_pool is set, so instance_type must also be set to the pool's instance type.",
		)
	}
	return diags
}

// validateInstanceTypeXORRequiredResources warns (not errors) when both
// instance_type and required_resources are set: the backend accepts both
// today (live-confirmed - it stores both side-by-side with no deterministic
// preference), so rejecting this outright would newly break a
// currently-applying config. instance_type == "custom" is the documented
// pairing with required_resources, not a conflict.
func validateInstanceTypeXORRequiredResources(nodePath path.Path, instanceType types.String, requiredResources types.Object) diag.Diagnostics {
	var diags diag.Diagnostics

	hasInstanceType := !instanceType.IsNull() && !instanceType.IsUnknown() &&
		instanceType.ValueString() != "" && instanceType.ValueString() != "custom"
	hasRequiredResources := !requiredResources.IsNull() && !requiredResources.IsUnknown()

	if hasInstanceType && hasRequiredResources {
		diags.AddAttributeWarning(
			nodePath.AtName("required_resources"),
			"instance_type and required_resources Both Set",
			fmt.Sprintf(
				"Both instance_type (%q) and required_resources are set on %v. The backend stores both values side-by-side; which one actually governs node selection at cluster launch is not deterministic. Set only one to avoid ambiguity - use required_resources with instance_type left unset (or set to \"custom\") for a free pod shape, or set instance_type alone otherwise.",
				instanceType.ValueString(), nodePath,
			),
		)
	}
	return diags
}

// buildComputeConfigRequest builds the API request body for creating/updating a compute config.
// Returns the request body and cloud_id, or an error via diagnostics.
func (r *ComputeConfigResource) buildComputeConfigRequest(
	ctx context.Context,
	plan *ComputeConfigResourceModel,
	diags *diag.Diagnostics,
) (*computeTemplateRequest, string) {
	// cloud_id is Required now (cloud_name removed) - no presence validation
	// or name-to-id resolution needed, Terraform Core already guarantees a
	// concrete value here.
	cloudID := plan.CloudID.ValueString()

	// Build the API request
	tflog.Debug(ctx, "Building compute config request", map[string]any{
		"cloud_id": cloudID,
		"name":     plan.Name.ValueString(),
	})

	createConfig := computeTemplateConfig{
		CloudID: cloudID,
	}

	// idle/max-uptime are top-level only (see effectiveComputeConfig). Guard
	// on IsUnknown too, not just
	// IsNull: both attributes are Optional+Computed with UseStateForUnknown
	// and no static Default, so an omitted value is Unknown (not Null)
	// whenever there is no prior state to carry forward (i.e. on Create).
	// Sending ValueInt64() of an Unknown value would marshal a meaningless 0
	// instead of just omitting the field.
	if !plan.IdleTerminationMinutes.IsNull() && !plan.IdleTerminationMinutes.IsUnknown() {
		idleMinutes := plan.IdleTerminationMinutes.ValueInt64()
		createConfig.IdleTerminationMinutes = &idleMinutes
	}
	if !plan.MaximumUptimeMinutes.IsNull() && !plan.MaximumUptimeMinutes.IsUnknown() {
		maxUptimeMinutes := plan.MaximumUptimeMinutes.ValueInt64()
		createConfig.MaximumUptimeMinutes = &maxUptimeMinutes
	}

	var zones []string
	if !plan.Zones.IsNull() {
		zonesResult, zonesDiags := StringListToInterface(ctx, plan.Zones)
		diags.Append(zonesDiags...)
		if diags.HasError() {
			return nil, ""
		}
		if len(zonesResult) > 0 {
			zones = zonesResult
			createConfig.AllowedAZs = zonesResult
		}
	}

	autoSelectWorkerConfig := false
	if !plan.AutoSelectWorkerConfig.IsNull() {
		autoSelectWorkerConfig = plan.AutoSelectWorkerConfig.ValueBool()
		createConfig.AutoSelectWorkerConfig = autoSelectWorkerConfig
	}

	if !plan.AdvancedInstanceConfig.IsNull() {
		advancedConfig, err := DynamicToInterface(ctx, plan.AdvancedInstanceConfig)
		if err != nil {
			AddConfigError(diags, "Failed to Convert Advanced Instance Config", err.Error())
			return nil, ""
		}
		if advancedConfig != nil {
			createConfig.AdvancedConfigurationsJSON = advancedConfig
		}
	}

	flags := make(map[string]interface{})
	if !plan.Flags.IsNull() {
		var err error
		flags, err = DynamicToInterface(ctx, plan.Flags)
		if err != nil {
			AddConfigError(diags, "Failed to Convert Flags", err.Error())
			return nil, ""
		}
		if flags == nil {
			flags = make(map[string]interface{})
		}
	}

	if !plan.EnableCrossZoneScaling.IsNull() {
		flags["allow-cross-zone-autoscaling"] = plan.EnableCrossZoneScaling.ValueBool()
	}

	if !plan.MinResources.IsNull() {
		minResourcesMap := make(map[string]interface{})
		for key, value := range plan.MinResources.Elements() {
			if float64Val, ok := value.(types.Float64); ok && !float64Val.IsNull() {
				minResourcesMap[key] = float64Val.ValueFloat64()
			}
		}
		if len(minResourcesMap) > 0 {
			flags["min_resources"] = minResourcesMap
		}
	}

	if !plan.MaxResources.IsNull() {
		maxResourcesMap := make(map[string]interface{})
		for key, value := range plan.MaxResources.Elements() {
			if float64Val, ok := value.(types.Float64); ok && !float64Val.IsNull() {
				maxResourcesMap[key] = float64Val.ValueFloat64()
			}
		}
		if len(maxResourcesMap) > 0 {
			flags["max_resources"] = maxResourcesMap
		}
	}

	if len(flags) > 0 {
		createConfig.Flags = flags
	}

	if !plan.HeadNode.IsNull() {
		headNodeConfig, err := nodeConfigToAPI(ctx, plan.HeadNode)
		if err != nil {
			AddConfigError(diags, "Failed to Convert Head Node", err.Error())
			return nil, ""
		}
		if headNodeConfig != nil {
			createConfig.HeadNodeType = headNodeConfig
		}
	}

	if !plan.WorkerNodes.IsNull() {
		workerNodeElements := plan.WorkerNodes.Elements()
		workerConfigs := make([]map[string]interface{}, 0, len(workerNodeElements))
		// Indices into workerConfigs whose "name" we derived ourselves
		// (the user left it unset) - these are the only ones safe to rename
		// on a collision. A name the user set explicitly must reach the API
		// unchanged: name is Optional+Computed with UseNonNullStateForUnknown,
		// which still requires an explicitly-configured value to survive
		// verbatim, so silently renaming one would hit the same Core
		// rejection as a fractional custom_resources value does.
		var defaultedNameIndices []int

		for _, workerNodeValue := range workerNodeElements {
			workerNodeObj, ok := workerNodeValue.(types.Object)
			if !ok {
				AddConfigError(diags, "Invalid Worker Node", "Expected types.Object for worker node")
				return nil, ""
			}

			workerConfig, err := workerNodeConfigToAPI(ctx, workerNodeObj)
			if err != nil {
				AddConfigError(diags, "Failed to Convert Worker Node", err.Error())
				return nil, ""
			}
			if workerConfig != nil {
				// A fresh Create leaves an omitted name UNKNOWN,
				// not null (UseNonNullStateForUnknown has no prior state yet
				// to fall back on) - IsNull() alone missed that case, so a
				// worker whose name we're about to default (see
				// workerNodeConfigToAPI above) was never recorded as
				// defaulted here either, and disambiguateDefaultedWorkerNames
				// never got a chance to rename it on collision.
				if nameAttr, ok := workerNodeObj.Attributes()["name"].(types.String); ok && (nameAttr.IsNull() || nameAttr.IsUnknown()) {
					defaultedNameIndices = append(defaultedNameIndices, len(workerConfigs))
				}
				workerConfigs = append(workerConfigs, workerConfig)
			}
		}

		disambiguateDefaultedWorkerNames(workerConfigs, defaultedNameIndices)

		if len(workerConfigs) > 0 {
			createConfig.WorkerNodeTypes = workerConfigs
		}
	}

	deploymentConfig := cloudDeploymentComputeConfig{
		AllowedAZs:                 zones,
		HeadNodeType:               createConfig.HeadNodeType,
		WorkerNodeTypes:            createConfig.WorkerNodeTypes,
		AutoSelectWorkerConfig:     autoSelectWorkerConfig,
		Flags:                      createConfig.Flags,
		AdvancedConfigurationsJSON: createConfig.AdvancedConfigurationsJSON,
	}

	if !plan.CloudResource.IsNull() {
		deploymentConfig.CloudDeployment = plan.CloudResource.ValueString()
	}

	deploymentConfigs := []cloudDeploymentComputeConfig{deploymentConfig}

	// additional_resources: each entry becomes its own deployment_configs
	// entry alongside the primary one above. The current Create path already
	// unconditionally sends a one-entry deployment_configs list (the
	// primary, built above) for every single-resource config, so this
	// EXTENDS that existing mechanism rather than introducing it - the
	// common (no additional_resources) case is unaffected.
	if !plan.AdditionalResources.IsNull() {
		for _, entryValue := range plan.AdditionalResources.Elements() {
			entryObj, ok := entryValue.(types.Object)
			if !ok {
				AddConfigError(diags, "Invalid additional_resources Entry", "Expected types.Object for additional_resources entry")
				return nil, ""
			}
			var entry AdditionalResourceModel
			entryDiags := entryObj.As(ctx, &entry, basetypes.ObjectAsOptions{})
			diags.Append(entryDiags...)
			if entryDiags.HasError() {
				return nil, ""
			}

			additionalDeploymentConfig, err := additionalResourceToDeploymentConfig(ctx, entry)
			if err != nil {
				AddConfigError(diags, "Failed to Convert additional_resources Entry", err.Error())
				return nil, ""
			}
			deploymentConfigs = append(deploymentConfigs, additionalDeploymentConfig)
		}
	}

	createConfig.DeploymentConfigs = deploymentConfigs

	createRequest := &computeTemplateRequest{
		Name:       plan.Name.ValueString(),
		Config:     createConfig,
		Anonymous:  false,
		NewVersion: true,
	}

	return createRequest, cloudID
}

func (r *ComputeConfigResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan ComputeConfigResourceModel

	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}

	// Capture what the user actually configured before it's overwritten below,
	// so head_node/worker_nodes' Computed sub-attributes (e.g. resources) the
	// user left null stay null in state, keeping state equal to config -
	// mirroring Read's prior-state masking, using the plan itself as "prior"
	// since this is the resource's first apply.
	priorHeadNode := plan.HeadNode
	priorWorkerNodes := plan.WorkerNodes

	// Build the request
	createRequest, _ := r.buildComputeConfigRequest(ctx, &plan, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}

	// Refuse a name that already has a live lineage in this cloud. Sent with
	// new_version=true, a create extends an existing (name, cloud) lineage: the
	// backend answers with version N+1 instead of an error, so without this check
	// an apply would silently take over a config created by the CLI, the console
	// or another state, and destroy would then archive it. A failed lookup stops
	// the apply rather than skipping the check. The request itself goes out with
	// new_version=false (below), so a lineage created after this lookup is
	// refused too.
	existing, err := findLiveComputeConfigLineage(ctx, r.client, plan.Name.ValueString(), plan.CloudID.ValueString(), &resp.Diagnostics)
	if err != nil {
		AddAPIError(&resp.Diagnostics, "check whether the compute config name is already in use", err)
		return
	}
	if existing != nil {
		AddConfigError(&resp.Diagnostics, "Compute Config Already Exists",
			fmt.Sprintf(
				"A compute config named %q already exists in cloud %q (latest version %d, config_id %s), "+
					"so creating one would add a version to it instead of creating a new config. "+
					"To publish a new version of it, import its latest version "+
					"(`terraform import anyscale_compute_config.<name> %s`), edit the configuration, and apply: "+
					"the apply publishes the next version of the same config. "+
					"Destroying this config archives every version, and its name cannot be reused. "+
					"Otherwise choose a different name. "+
					"See https://registry.terraform.io/providers/anyscale/anyscale/latest/docs/guides/compute-config-existing-name.",
				plan.Name.ValueString(), plan.CloudID.ValueString(), int64(existing.Version), existing.ID, existing.ID,
			))
		return
	}

	// Create never extends a lineage: with new_version=false the backend answers an
	// existing (name, cloud) with 409 instead of version N+1, so a config created by
	// someone else between the lookup above and this POST is refused, not adopted.
	// Update keeps new_version=true, since adding a version is what an update is.
	createRequest.NewVersion = false

	// Make API call to create compute config
	reqBody, err := MarshalRequestBody(createRequest)
	if err != nil {
		AddJSONError(&resp.Diagnostics, "marshal", "compute config request", err)
		return
	}

	log.Printf("[DEBUG] POST /api/v2/compute_templates/ - Creating compute config")

	apiResult, err := DoRequestAndParse[computeTemplateResponse](
		ctx, r.client, "POST", "/api/v2/compute_templates/", reqBody,
		http.StatusOK, http.StatusCreated,
	)
	if err != nil {
		// The name is taken, and the live-lineage lookup above found nothing. Either an
		// archived lineage holds it (it keeps its name, and cannot be imported), or
		// another creator made it after the lookup.
		var statusErr *UnexpectedStatusError
		if errors.As(err, &statusErr) && statusErr.StatusCode == http.StatusConflict {
			backendDetail, ok := backendErrorDetail(statusErr.Body)
			if !ok {
				backendDetail = strings.TrimSpace(statusErr.Body)
			}
			AddConfigError(&resp.Diagnostics, "Compute Config Name Unavailable",
				fmt.Sprintf(
					"The Anyscale API refused the name %q in cloud %q as already in use. "+
						"Either an archived compute config (for example one destroyed earlier) holds it, which keeps its name and cannot be reused or imported, "+
						"or a config with that name was created just now. Choose a different name, or run apply again: if a live config has the name, the error will then say how to import it. API response: %s",
					plan.Name.ValueString(), plan.CloudID.ValueString(), backendDetail,
				))
			return
		}
		AddAPIError(&resp.Diagnostics, "create compute config", err)
		return
	}

	resultData := apiResult.Result

	if resultData.ID == "" {
		AddConfigError(&resp.Diagnostics, "Invalid Response", "API did not return an ID")
		return
	}

	setComputeTemplateIdentity(&plan, resultData)
	log.Printf("[INFO] Created compute config: name=%s, config_id=%s", resultData.Name, resultData.ID)

	// head_node/worker_nodes are Required/Optional blocks, but sub-attributes
	// like resources are Optional+Computed (the API fills them in from
	// instance_type); idle_termination_minutes/maximum_uptime_minutes are the
	// same story at the top level. Populate all of them from the create
	// response the same way Read does, or they are left Unknown and Terraform
	// rejects the apply with "Provider returned invalid result object".
	populateComputedFieldsFromResponse(ctx, r.client, resultData.Config, priorHeadNode, priorWorkerNodes, &plan, &resp.Diagnostics)

	// Set state with all fields populated
	resp.Diagnostics.Append(resp.State.Set(ctx, plan)...)
}

// populateComputedFieldsFromResponse resolves the Computed fields a
// create/update API response is the only source of truth for: head_node and
// worker_nodes' Computed sub-attributes (name, resources, ...), masked
// against prior the same way Read does, plus the top-level
// idle_termination_minutes/maximum_uptime_minutes. Both Create and
// Update must call this: unlike Read, they have no earlier chance to observe
// these values, and any Computed attribute left Unknown when state is Set
// causes Terraform to reject the apply with "Provider produced inconsistent
// result after apply".
func populateComputedFieldsFromResponse(
	ctx context.Context,
	client *Client,
	configData computeTemplateConfig,
	priorHeadNode types.Object,
	priorWorkerNodes types.List,
	plan *ComputeConfigResourceModel,
	diags *diag.Diagnostics,
) {
	// idle_termination_minutes is top-level only (see effectiveComputeConfig)
	// and Optional+Computed+UseStateForUnknown with no Default, so it is
	// Unknown here whenever config omits it and must be resolved from the
	// response, explicitly null included, or the apply fails as an
	// inconsistent result. maximum_uptime_minutes is Optional only: the plan
	// already holds the configured value, so it is left alone.
	plan.IdleTerminationMinutes = types.Int64PointerValue(configData.IdleTerminationMinutes)

	// Same primary/additional split Read uses, but matched against the
	// PLAN's own cloud_resource/additional_resources as "prior" instead of
	// state - this is the resource's first apply (Create) or a brand-new
	// version (Update), so there is no state to lean on yet, same reasoning as
	// priorHeadNode/priorWorkerNodes above. cloud_resource is Required on
	// additional_resources, so the plan always has a real name to match each
	// response entry against - no ambiguity the way a stale/absent state
	// value could introduce.
	var eff effectiveComputeConfig
	if len(configData.DeploymentConfigs) <= 1 {
		eff = resolveEffectiveComputeConfig(configData)
		plan.AdditionalResources = types.ListNull(types.ObjectType{AttrTypes: additionalResourceAttrTypes()})
	} else {
		priorByName, priorOrder := additionalResourcesToPriorMap(ctx, plan.AdditionalResources, diags)
		filledEntries, _, _, fillErr := fillCloudDeploymentNames(ctx, client, configData.CloudID, configData.DeploymentConfigs)
		if fillErr != nil {
			AddConfigError(diags, "Cannot Resolve Compute Config Cloud Resources", fillErr.Error())
			return
		}
		configData.DeploymentConfigs = filledEntries
		primaryEntry, additionalEntries, ok := splitDeploymentConfigsForRead(configData.DeploymentConfigs, plan.CloudResource.ValueString(), priorByName, priorOrder)
		if !ok {
			// This provider only ever sends entries with a real
			// cloud_deployment name (buildComputeConfigRequest always sets
			// one), so an unnamed entry coming back here means the backend
			// itself returned a shape we don't understand - surface it loudly
			// rather than guess.
			AddConfigError(diags, "Ambiguous Multi-Resource Compute Config",
				"The API response has multiple deployment_configs entries, but at least one has no cloud_deployment name, so this provider cannot determine which entry is primary versus which are additional_resources.")
			return
		}
		eff = resolveEffectiveComputeConfigWithOverride(configData, primaryEntry)
		// forImport=false: the plan already has each entry's real
		// advanced_instance_config/flags (they are plain Optional attributes,
		// not write-only), so carry them forward from the matched prior
		// exactly like head_node/worker_nodes' sub-attributes do, rather than
		// re-deriving from the response.
		plan.AdditionalResources = buildAdditionalResourcesList(ctx, additionalEntries, priorByName, false, diags)
	}

	setNodesFromResponse(ctx, eff, priorHeadNode, priorWorkerNodes, plan, diags)
}

// setNodesFromResponse sets head_node and worker_nodes from the response,
// masked against their prior values so attributes the user omitted stay null.
// Each is left unchanged when the response has none, or when diags already
// holds an error.
func setNodesFromResponse(ctx context.Context, eff effectiveComputeConfig, priorHeadNode types.Object, priorWorkerNodes types.List, model *ComputeConfigResourceModel, diags *diag.Diagnostics) {
	if eff.HeadNodeType != nil {
		headNodeObj, headNodeDiags := apiNodeTypeToTerraform(ctx, eff.HeadNodeType)
		diags.Append(headNodeDiags...)
		if !diags.HasError() {
			model.HeadNode = maskNodeFromPrior(ctx, headNodeObj, priorHeadNode, diags)
		}
	}

	if len(eff.WorkerNodeTypes) > 0 {
		workerNodesList, workerNodesDiags := apiWorkerNodeTypesToTerraform(ctx, eff.WorkerNodeTypes)
		diags.Append(workerNodesDiags...)
		if !diags.HasError() {
			model.WorkerNodes = maskWorkerNodesFromPrior(ctx, workerNodesList, priorWorkerNodes, diags)
		}
	}
}

func (r *ComputeConfigResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state ComputeConfigResourceModel

	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	// Capture the prior nested objects so nested fields that were null in prior
	// state (e.g. resources/required_resources the user omitted) stay null,
	// keeping state equal to config.
	priorHeadNode := state.HeadNode
	priorWorkerNodes := state.WorkerNodes
	priorMinResources := state.MinResources
	priorMaxResources := state.MaxResources
	// Prior cloud_resource/additional_resources, used to match
	// deployment_configs entries back to their roles on a multi-resource read.
	priorCloudResourceForSplit := state.CloudResource.ValueString()
	priorAdditionalResources := state.AdditionalResources

	// Use ConfigID for API lookup (version-specific ID)
	// Fall back to ID if ConfigID is not set (for backwards compatibility or import)
	lookupID := state.ConfigID.ValueString()
	if lookupID == "" {
		lookupID = state.ID.ValueString()
	}

	// Make API call to get compute config
	// StatusNotFound is deliberately NOT in the accepted list - a genuine
	// 404 must come back as an error (wrapped in ErrNotFound by
	// DoRequestRaw), not a "successful" zero-valued response, or this Read
	// would silently do nothing for a config deleted out of band.
	apiResult, err := DoRequestAndParse[computeTemplateResponse](
		ctx, r.client, "GET", fmt.Sprintf("/api/v2/compute_templates/%s", lookupID), nil,
		http.StatusOK,
	)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			log.Printf("[WARN] Compute config not found, removing from state: config_id=%s", lookupID)
			resp.State.RemoveResource(ctx)
			return
		}
		// Anything other than a genuine 404 - a transient 500, a
		// network error, a permission loss - must surface as a diagnostic,
		// not silently remove an otherwise-healthy resource from state.
		AddAPIError(&resp.Diagnostics, "read compute config", err)
		return
	}

	resultData := apiResult.Result

	// A config archived out of band (e.g. via the console, or archived
	// alongside a rename replace) returns 200 with archived_at populated, not
	// a 404 -- without this check it would linger in state forever instead of
	// planning a clean recreate, same as the existing 404/removed path below.
	if resultData.ArchivedAt != "" {
		log.Printf("[WARN] Compute config archived, removing from state: config_id=%s", lookupID)
		resp.State.RemoveResource(ctx)
		return
	}

	if resultData.ID != "" {
		state.ConfigID = types.StringValue(resultData.ID)
	}

	if resultData.Name != "" {
		state.Name = types.StringValue(resultData.Name)
		state.ID = types.StringValue(resultData.Name)
	}

	if resultData.Version > 0 {
		state.Version = types.Int64Value(resultData.Version)
		state.NameVersion = types.StringValue(fmt.Sprintf("%s:%d", resultData.Name, resultData.Version))
	}

	if resultData.CreatedAt != "" {
		state.CreatedAt = types.StringValue(resultData.CreatedAt)
	}

	if resultData.LastModifiedAt != "" {
		state.LastModifiedAt = types.StringValue(resultData.LastModifiedAt)
	}

	configData := resultData.Config
	if configData.CloudID != "" {
		state.CloudID = types.StringValue(configData.CloudID)
	}

	// Read directly off configData rather than through
	// resolveEffectiveComputeConfig, unlike flags/head_node/worker_nodes below:
	// these two live only on the top-level config (see effectiveComputeConfig).
	state.IdleTerminationMinutes = types.Int64PointerValue(configData.IdleTerminationMinutes)
	state.MaximumUptimeMinutes = types.Int64PointerValue(configData.MaximumUptimeMinutes)

	// 0 or 1 deployment_configs entries is the common single-resource
	// case, resolved exactly as before this fix - byte-identical, untouched.
	// 2+ entries means additional_resources is in play: figure out which entry
	// is primary (by name against prior state, not position - the backend's
	// response order is not guaranteed) and flatten the rest into
	// additional_resources.
	var eff effectiveComputeConfig
	// Names this read filled in from cloud_resource_id (see fillCloudDeploymentNames).
	var primaryResourceNameFilled map[string]bool
	if len(configData.DeploymentConfigs) <= 1 {
		eff = resolveEffectiveComputeConfig(configData)
		state.AdditionalResources = types.ListNull(types.ObjectType{AttrTypes: additionalResourceAttrTypes()})
	} else {
		priorByName, priorOrder := additionalResourcesToPriorMap(ctx, priorAdditionalResources, &resp.Diagnostics)
		filledEntries, filledNames, _, fillErr := fillCloudDeploymentNames(ctx, r.client, configData.CloudID, configData.DeploymentConfigs)
		if fillErr != nil {
			AddConfigError(&resp.Diagnostics, "Cannot Resolve Compute Config Cloud Resources", fillErr.Error())
			return
		}
		configData.DeploymentConfigs = filledEntries
		primaryResourceNameFilled = filledNames
		primaryEntry, additionalEntries, ok := splitDeploymentConfigsForRead(configData.DeploymentConfigs, priorCloudResourceForSplit, priorByName, priorOrder)
		if !ok {
			// An entry with no cloud_deployment name can't be placed as
			// either primary or additional - surface a loud diagnostic rather
			// than silently landing on partial/misleading state.
			AddConfigError(&resp.Diagnostics, "Ambiguous Multi-Resource Compute Config",
				fmt.Sprintf("Compute config %q has multiple deployment_configs entries, but at least one has no cloud_deployment name, so this provider cannot determine which entry is primary versus which are additional_resources. This shape is not supported for read - only entries with a resolvable cloud_deployment name can be represented.", lookupID))
			return
		}
		eff = resolveEffectiveComputeConfigWithOverride(configData, primaryEntry)
		state.AdditionalResources = buildAdditionalResourcesList(ctx, additionalEntries, priorByName, false, &resp.Diagnostics)
	}

	// A top-level cloud_resource that was left unset stays unset: the primary's
	// name was resolved here only to place the entries, not because config named it.
	if eff.CloudDeployment != "" && (priorCloudResourceForSplit != "" || !primaryResourceNameFilled[eff.CloudDeployment]) {
		state.CloudResource = types.StringValue(eff.CloudDeployment)
	}

	if len(eff.AllowedAZs) > 0 {
		if len(eff.AllowedAZs) == 1 && strings.EqualFold(eff.AllowedAZs[0], "any") {
			state.Zones = types.ListNull(types.StringType)
		} else {
			zonesList, diags := stringListOrNull(ctx, eff.AllowedAZs)
			resp.Diagnostics.Append(diags...)
			state.Zones = zonesList
		}
	}

	state.AutoSelectWorkerConfig = types.BoolValue(eff.AutoSelect)

	// A nil Flags map reads as absent keys below.
	if minResources, ok := eff.Flags["min_resources"].(map[string]interface{}); ok {
		minResourcesMap, diags := InterfaceMapToFloat64(ctx, minResources)
		resp.Diagnostics.Append(diags...)
		state.MinResources = restoreMapKeyCasing(ctx, minResourcesMap, priorMinResources)
	}

	if maxResources, ok := eff.Flags["max_resources"].(map[string]interface{}); ok {
		maxResourcesMap, diags := InterfaceMapToFloat64(ctx, maxResources)
		resp.Diagnostics.Append(diags...)
		state.MaxResources = restoreMapKeyCasing(ctx, maxResourcesMap, priorMaxResources)
	}

	// allow-cross-zone-autoscaling: resolve unconditionally, not just when
	// the key is present. The backend omits this flag entirely once it is false (confirmed
	// live: a freshly created config that never touched cross-zone
	// scaling comes back with an empty flags object, no key at all), so
	// "only assign when present" silently relied on prior state already
	// being correct. That holds for ordinary Create/Read (Create always
	// resolves the schema Default to a real false before Create even
	// runs), but not for ImportState, which starts with nothing set --
	// absent key there meant permanently null instead of settling on
	// false, a phantom diff forever. False-if-absent is correct on every
	// entry path, not just import.
	if enableCrossZone, ok := eff.Flags["allow-cross-zone-autoscaling"].(bool); ok {
		state.EnableCrossZoneScaling = types.BoolValue(enableCrossZone)
	} else {
		state.EnableCrossZoneScaling = types.BoolValue(false)
	}

	// NOTE: We intentionally do NOT read user-defined flags from the API response
	// The flags field should only reflect what's in the user's configuration
	// We extract special flags (min_resources, max_resources, allow-cross-zone-autoscaling) above,
	// but user's custom flags are preserved as-is from their configuration.
	//
	// The one exception is ImportState, which populates the top-level flags and
	// advanced_instance_config from the API exactly once, since that is the
	// only point where recovered-at-import and genuinely-never-configured are
	// not ambiguous. Read leaves them on prior state untouched either way, so
	// whatever ImportState seeds persists through every later refresh.
	// Per-node flags and advanced_instance_config are different: the node
	// conversion below reads them, and maskNodeFromPrior keeps them null only
	// where prior state was null - so after an import, with no prior, they come
	// back exactly as the API sent them.

	setNodesFromResponse(ctx, eff, priorHeadNode, priorWorkerNodes, &state, &resp.Diagnostics)

	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

// maskNodeFromPrior preserves null on nested node attributes (resources,
// required_resources, labels, advanced_instance_config, flags, cloud_deployment)
// that were null in the prior state, keeping state equal to config for fields
// the user omitted, and restores the prior key casing of resources.
func maskNodeFromPrior(ctx context.Context, apiNode types.Object, priorNode types.Object, diags *diag.Diagnostics) types.Object {
	if priorNode.IsNull() || priorNode.IsUnknown() || apiNode.IsNull() {
		return apiNode
	}

	priorAttrs := priorNode.Attributes()
	masked := apiNode.Attributes()

	for _, name := range []string{"warm_pool", "resources", "required_resources", "labels", "required_labels", "advanced_instance_config", "flags", "cloud_deployment"} {
		if prior, ok := priorAttrs[name]; ok && prior != nil && prior.IsNull() {
			if apiVal, ok := masked[name]; ok {
				masked[name] = nullValueOf(apiVal)
			}
		}
	}

	// `required_resources = {}` sets no hardware requirement, so commonNodeFieldsToAPI sends none
	// and the API returns the attribute unset (a backend that does receive an all-null object
	// also returns it unset). Keep the configured empty object, or Terraform reports the null
	// as an inconsistent result after apply.
	if priorRR, ok := priorAttrs["required_resources"].(types.Object); ok && isEmptyRequiredResources(priorRR) {
		if apiRR, ok := masked["required_resources"].(types.Object); ok && apiRR.IsNull() {
			masked["required_resources"] = priorRR
		}
	}

	// resourceMapToAPI canonicalizes well-known resource keys to lowercase
	// (cpu/gpu/memory/object_store_memory) before sending, so a configured
	// "CPU" round-trips from the API as "cpu". Restore the user's casing here
	// instead of at the request layer, so state matches plan.
	if priorResources, ok := priorAttrs["resources"].(types.Map); ok {
		if apiResources, ok := masked["resources"].(types.Map); ok {
			masked["resources"] = restoreMapKeyCasing(ctx, apiResources, priorResources)
		}
	}

	// required_resources.memory's crash (config "4Gi" vs state's parsed byte
	// count on a non-Computed string) is fixed at the TYPE level instead of
	// here - see MemoryQuantityType/MemoryQuantityValue's StringSemanticEquals
	// (memory_quantity_type.go). That fixes Create/Update/Read AND cold
	// import uniformly, which a mask-to-prior fix here could not: import has
	// no prior to mask against, so a masking-only fix would still leave a
	// "4Gi"-configured resource re-diffing after import.

	obj, objDiags := types.ObjectValue(apiNode.AttributeTypes(ctx), masked)
	diags.Append(objDiags...)
	return obj
}

// restoreMapKeyCasing returns apiMap with each key's casing replaced by the
// case-insensitively matching key from priorMap, where one exists. Anyscale's
// API normalizes some map keys (e.g. resource type names) regardless of how
// they were configured; without this, state drifts from plan on every read.
// Keys with no case-insensitive match in priorMap (new keys, or import with no
// prior to match against) are left as the API returned them.
func restoreMapKeyCasing(ctx context.Context, apiMap types.Map, priorMap types.Map) types.Map {
	if apiMap.IsNull() || apiMap.IsUnknown() || priorMap.IsNull() || priorMap.IsUnknown() {
		return apiMap
	}

	priorElems := priorMap.Elements()
	if len(priorElems) == 0 {
		return apiMap
	}

	priorCasing := make(map[string]string, len(priorElems))
	for k := range priorElems {
		priorCasing[strings.ToLower(k)] = k
	}

	apiElems := apiMap.Elements()
	restored := make(map[string]attr.Value, len(apiElems))
	for k, v := range apiElems {
		if orig, ok := priorCasing[strings.ToLower(k)]; ok {
			restored[orig] = v
		} else {
			restored[k] = v
		}
	}

	mapVal, mapDiags := types.MapValue(apiMap.ElementType(ctx), restored)
	if mapDiags.HasError() {
		return apiMap
	}
	return mapVal
}

// maskWorkerNodesFromPrior applies maskNodeFromPrior elementwise on the
// worker_nodes list, matching prior elements by index.
func maskWorkerNodesFromPrior(ctx context.Context, apiWorkers types.List, priorWorkers types.List, diags *diag.Diagnostics) types.List {
	if priorWorkers.IsNull() || priorWorkers.IsUnknown() || apiWorkers.IsNull() {
		return apiWorkers
	}

	// Reorder by name before pairing elements positionally below (see
	// reorderWorkersToMatchPrior), or a plain index pairing would mismatch
	// which prior element masks which API element.
	apiWorkers = reorderWorkersToMatchPrior(ctx, apiWorkers, priorWorkers)

	apiElems := apiWorkers.Elements()
	priorElems := priorWorkers.Elements()
	if len(apiElems) == 0 {
		return apiWorkers
	}

	masked := make([]attr.Value, 0, len(apiElems))
	for i, apiVal := range apiElems {
		apiObj, ok := apiVal.(types.Object)
		if !ok {
			masked = append(masked, apiVal)
			continue
		}
		var priorObj types.Object
		if i < len(priorElems) {
			if obj, ok := priorElems[i].(types.Object); ok {
				priorObj = obj
			}
		}
		masked = append(masked, maskNodeFromPrior(ctx, apiObj, priorObj, diags))
	}

	listVal, listDiags := types.ListValue(apiWorkers.ElementType(ctx), masked)
	diags.Append(listDiags...)
	return listVal
}

// isEmptyRequiredResources reports a configured required_resources object with every attribute
// null, which is what `required_resources = {}` decodes to.
func isEmptyRequiredResources(o types.Object) bool {
	if o.IsNull() || o.IsUnknown() {
		return false
	}
	for _, v := range o.Attributes() {
		if !v.IsNull() {
			return false
		}
	}
	return true
}

// nullValueOf returns a typed null value matching the type of v.
func nullValueOf(v attr.Value) attr.Value {
	switch t := v.(type) {
	case types.Map:
		return types.MapNull(t.ElementType(context.Background()))
	case types.List:
		return types.ListNull(t.ElementType(context.Background()))
	case types.Object:
		return types.ObjectNull(t.AttributeTypes(context.Background()))
	case types.String:
		return types.StringNull()
	case jsontypes.Normalized:
		return jsontypes.NewNormalizedNull()
	case types.Bool:
		return types.BoolNull()
	case types.Int64:
		return types.Int64Null()
	case types.Float64:
		return types.Float64Null()
	default:
		return v
	}
}

func (r *ComputeConfigResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan ComputeConfigResourceModel
	var state ComputeConfigResourceModel

	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	// Capture what the user configured before it's overwritten below, same
	// reasoning as Create: this is what tells populateComputedFieldsFromResponse
	// which Computed sub-attributes (resources, ...) the user left unset.
	priorHeadNode := plan.HeadNode
	priorWorkerNodes := plan.WorkerNodes

	// Anyscale compute configs support versioning - updates create a new version with the same name.
	// The API handles this via POST with new_version=true and the same name.
	// This gives us a new ID and incremented version number.

	tflog.Info(ctx, "Updating compute config by creating new version", map[string]any{
		"name":          plan.Name.ValueString(),
		"old_config_id": state.ConfigID.ValueString(),
		"old_version":   state.Version.ValueInt64(),
	})

	// Build the request using the same helper as Create.
	updateRequest, _ := r.buildComputeConfigRequest(ctx, &plan, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}

	// The cloud is immutable in place. A compute config's identity is
	// tied to the cloud it was created under; unlike Cloud resources, there is
	// no per-field PATCH here, so an in-place cloud change would silently
	// create a new version under the NEW cloud while leaving the old
	// version's cloud unmanaged and unaware anything moved -- the same shape
	// of orphan that name's RequiresReplace prevents for renames, just not
	// detectable at plan time
	// (only an apply-time comparison catches it).
	if !state.CloudID.IsNull() && plan.CloudID.ValueString() != state.CloudID.ValueString() {
		AddConfigError(&resp.Diagnostics,
			"Compute Config Cloud Is Immutable",
			fmt.Sprintf(
				"This compute config is on cloud %q and cannot be moved to a different cloud in place: doing so would silently create a new version under the new cloud while leaving the existing version's cloud unmanaged. To intentionally move this compute config to a different cloud, replace the resource instead (terraform apply -replace, or taint it before applying).",
				state.CloudID.ValueString(),
			),
		)
		return
	}

	// Make API call to create new version
	reqBody, err := MarshalRequestBody(updateRequest)
	if err != nil {
		AddJSONError(&resp.Diagnostics, "marshal", "compute config update request", err)
		return
	}

	log.Printf("[DEBUG] POST /api/v2/compute_templates/ - Creating new version of compute config")

	apiResult, err := DoRequestAndParse[computeTemplateResponse](
		ctx, r.client, "POST", "/api/v2/compute_templates/", reqBody,
		http.StatusOK, http.StatusCreated,
	)
	if err != nil {
		AddAPIError(&resp.Diagnostics, "update compute config (create new version)", err)
		return
	}

	resultData := apiResult.Result

	if resultData.ID == "" {
		AddConfigError(&resp.Diagnostics, "Invalid Response", "API did not return an ID for the new version")
		return
	}

	tflog.Info(ctx, "Created new compute config version", map[string]any{
		"name":          resultData.Name,
		"new_config_id": resultData.ID,
		"new_version":   resultData.Version,
	})

	setComputeTemplateIdentity(&plan, resultData)

	// Same as Create: resolve head_node/worker_nodes' Computed sub-attributes
	// (and idle_termination_minutes/maximum_uptime_minutes) from the response,
	// or a value left Unknown (e.g. a brand-new nameless worker group added in
	// this update, or max_uptime omitted entirely) makes Terraform reject the
	// apply.
	populateComputedFieldsFromResponse(ctx, r.client, resultData.Config, priorHeadNode, priorWorkerNodes, &plan, &resp.Diagnostics)

	// Set updated state
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

func (r *ComputeConfigResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state ComputeConfigResourceModel

	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	// Use ConfigID for the archive API call (version-specific ID)
	configID := state.ConfigID.ValueString()
	if configID == "" {
		// Fallback to ID for backwards compatibility
		configID = state.ID.ValueString()
	}

	log.Printf("[INFO] Archiving compute config: name=%s, config_id=%s", state.Name.ValueString(), configID)

	_, err := DoRequestRaw(
		ctx, r.client, "POST", fmt.Sprintf("/api/v2/compute_templates/%s/archive", configID), nil,
		http.StatusOK, http.StatusNoContent, http.StatusNotFound,
	)
	if err != nil {
		// Azure control planes reject every archive. Failing here would make
		// destroy impossible there, so the config is left in place with a
		// warning instead - the same handling container images get.
		var statusErr *UnexpectedStatusError
		if errors.As(err, &statusErr) && statusErr.StatusCode == http.StatusBadRequest &&
			strings.Contains(statusErr.Body, "not supported on Azure Control Plane") {
			resp.Diagnostics.AddWarning(
				"Compute Config Left In Place",
				fmt.Sprintf("Compute config %q (%s) was removed from Terraform state but not archived: "+
					"archiving compute configs is not supported on this Azure control plane. "+
					"The config remains in Anyscale.", state.Name.ValueString(), configID),
			)
			return
		}
		AddAPIError(&resp.Diagnostics, "delete compute config", err)
		return
	}

	log.Printf("[INFO] Archived compute config successfully")
}

func (r *ComputeConfigResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	// Classify BEFORE any API call (see classifyComputeConfigImportID).
	kind, name, version := classifyComputeConfigImportID(req.ID)

	configID := req.ID
	switch kind {
	case importIDKindMalformed:
		AddConfigError(&resp.Diagnostics, "Unrecognized Import ID",
			fmt.Sprintf("%q is not a recognized compute config import id. Use the version-specific config_id (e.g. `cpt_abc123`) or `name:version` (e.g. `my-compute-config:3`).", req.ID))
		return
	case importIDKindNameVersion:
		resolvedID, err := resolveComputeConfigImportID(ctx, r.client, name, version, &resp.Diagnostics)
		if err != nil {
			AddAPIError(&resp.Diagnostics, "resolve compute config name:version", err)
			return
		}
		if resolvedID == "" {
			AddConfigError(&resp.Diagnostics, "Compute Config Not Found",
				fmt.Sprintf("No compute config named %q exists at version %d.", name, version))
			return
		}
		configID = resolvedID
	}

	// Import accepts the version-specific config ID (e.g., "cpt_xxx"), or a
	// name:version resolved to one just above. We set it as config_id,
	// and Read will populate id (name) from the API response.
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("config_id"), configID)...)
	if resp.Diagnostics.HasError() {
		return
	}

	// Fetch the config once, here, to recover the top-level write-only fields
	// (flags, advanced_instance_config) that ordinary Read intentionally never
	// reads back (see the NOTE comments in Read). Import is the one place recovering them is unambiguous: there is
	// no prior state yet to confuse "recovered at import" with "genuinely
	// never configured", and Read always preserves whatever these fields
	// already say in prior state, so whatever is seeded here survives every
	// later refresh untouched.
	//
	// This fetch doubles as an early, clear rejection of importing an
	// already-archived config, instead of importing a phantom that Read would
	// silently remove on the very next refresh.
	// StatusNotFound deliberately excluded, same reasoning as Read - see there.
	apiResult, err := DoRequestAndParse[computeTemplateResponse](
		ctx, r.client, "GET", fmt.Sprintf("/api/v2/compute_templates/%s", configID), nil,
		http.StatusOK,
	)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			AddConfigError(&resp.Diagnostics, "Compute Config Not Found",
				fmt.Sprintf("No compute config exists with ID %q. Find the correct config_id via the anyscale_compute_config data source or `anyscale compute-config get <name>`.", configID))
			return
		}
		AddAPIError(&resp.Diagnostics, "import compute config", err)
		return
	}

	resultData := apiResult.Result
	if resultData.ArchivedAt != "" {
		AddConfigError(&resp.Diagnostics, "Compute Config Archived",
			fmt.Sprintf("Compute config %q has been archived and cannot be imported. If you intended a different, non-archived version, look up available versions via the anyscale_compute_config data source's `versions` attribute or the CLI, and import that version's config_id instead.", configID))
		return
	}

	// Same primary/additional split as Read (see the comment there), but
	// with no prior state at all to match against - every entry is
	// "unmatched", so the deterministic fallback (first entry in response
	// order = primary, rest = additional, name-sorted) decides the split for a
	// cold multi-resource import. There is no signal in an import ID alone
	// that could indicate which entry the user intends as top-level; this is
	// a disclosed limitation, not an oversight.
	// The primary's cloud_resource is recorded on import unless the primary is
	// provably the cloud's default resource. Leaving a non-default primary
	// unset would be worse than an in-place plan: the provider writes an
	// unnamed primary as "the cloud's default resource", so the first update
	// after such an import would silently move the primary to the default.
	// A default primary is the exception because an unset cloud_resource
	// already means exactly that, so it keeps importing null and plans clean.
	var eff effectiveComputeConfig
	if len(resultData.Config.DeploymentConfigs) <= 1 {
		eff = resolveEffectiveComputeConfig(resultData.Config)
		// A lone id-only entry is resolved through the shared helper (one GET,
		// at import only). A failed or empty lookup fails the import rather
		// than leaving cloud_resource null: null means "the cloud's default
		// resource", which would silently move a non-default primary.
		name, resolveErr := resolveSingleIDOnlyPrimaryName(ctx, r.client, resultData.Config.CloudID, resultData.Config.DeploymentConfigs)
		if resolveErr != nil {
			AddConfigError(&resp.Diagnostics, "Cannot Resolve Compute Config Cloud Resources", resolveErr.Error())
			return
		}
		if name != "" {
			resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("cloud_resource"), name)...)
		}
	} else {
		filledEntries, filledNames, defaults, fillErr := fillCloudDeploymentNames(ctx, r.client, resultData.Config.CloudID, resultData.Config.DeploymentConfigs)
		if fillErr != nil {
			AddConfigError(&resp.Diagnostics, "Cannot Resolve Compute Config Cloud Resources", fillErr.Error())
			return
		}
		resultData.Config.DeploymentConfigs = filledEntries
		primaryEntry, additionalEntries, ok := splitDeploymentConfigsForRead(resultData.Config.DeploymentConfigs, "", nil, nil)
		if !ok {
			AddConfigError(&resp.Diagnostics, "Ambiguous Multi-Resource Compute Config",
				fmt.Sprintf("Compute config %q has multiple deployment_configs entries, but at least one has no cloud_deployment name, so this provider cannot determine which entry is primary versus which are additional_resources. This shape is not supported for import - only entries with a resolvable cloud_deployment name can be represented.", configID))
			return
		}
		eff = resolveEffectiveComputeConfigWithOverride(resultData.Config, primaryEntry)

		// Record the primary's name unless it is provably the cloud's default:
		// an unnamed primary is what the provider writes when config omits
		// cloud_resource, so a default primary stays null and plans clean,
		// while a non-default one has to be recorded or a later update would
		// silently move it to the default.
		if name := primaryEntry.CloudDeployment; name != "" && (!filledNames[name] || !defaults[name]) {
			resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("cloud_resource"), name)...)
		}

		// The same import-only recovery applies per-entry: recover each additional entry's own
		// flags/advanced_instance_config directly from the API here, exactly
		// once - ordinary Read never refreshes them (see the NOTE below), so
		// import is the only unambiguous chance for these entries just like it
		// is for the primary/top-level ones.
		additionalList := buildAdditionalResourcesList(ctx, additionalEntries, nil, true, &resp.Diagnostics)
		resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("additional_resources"), additionalList)...)
	}

	// Top-level flags: recover everything except the keys that surface as
	// their own attributes (min_resources, max_resources, cross-zone
	// scaling), matching the remainder Read always leaves for the user.
	if userFlags := userFlagsFrom(eff.Flags); len(userFlags) > 0 {
		flagsDynamic, err := InterfaceToDynamic(ctx, userFlags)
		if err != nil {
			AddConfigError(&resp.Diagnostics, "Failed to Recover Flags", err.Error())
			return
		}
		resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("flags"), flagsDynamic)...)
	}

	if len(eff.AdvancedConfig) > 0 {
		advDynamic, err := InterfaceToDynamic(ctx, eff.AdvancedConfig)
		if err != nil {
			AddConfigError(&resp.Diagnostics, "Failed to Recover Advanced Instance Config", err.Error())
			return
		}
		resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("advanced_instance_config"), advDynamic)...)
	}

	// head_node and worker_nodes need nothing here. Core always runs Read
	// right after ImportState, and Read's maskNodeFromPrior /
	// maskWorkerNodesFromPrior mask only against a non-null prior: with the
	// null prior an import leaves, they return every per-node field
	// (resources, labels, flags, advanced_instance_config, ...) exactly as the
	// API sent it. The backend never auto-fills those fields when omitted, so
	// nothing invented can come back this way.
}

// Helper functions for converting nested objects

func resourceMapToAPI(resources types.Map) map[string]interface{} {
	if resources.IsNull() || resources.IsUnknown() {
		return nil
	}

	elements := resources.Elements()
	if len(elements) == 0 {
		return nil
	}

	apiResources := make(map[string]interface{})
	customResources := make(map[string]interface{})

	for key, value := range elements {
		floatValue, ok := value.(types.Float64)
		if !ok || floatValue.IsNull() {
			continue
		}

		switch strings.ToLower(key) {
		case "cpu":
			apiResources["cpu"] = floatValue.ValueFloat64()
		case "gpu":
			apiResources["gpu"] = floatValue.ValueFloat64()
		case "memory":
			apiResources["memory"] = floatValue.ValueFloat64()
		case "object_store_memory":
			apiResources["object_store_memory"] = floatValue.ValueFloat64()
		default:
			customResources[key] = floatValue.ValueFloat64()
		}
	}

	if len(customResources) > 0 {
		apiResources["custom_resources"] = customResources
	}

	if len(apiResources) == 0 {
		return nil
	}

	return apiResources
}

// commonNodeFieldsToAPI populates the API request fields shared by nodeConfigToAPI and
// workerNodeConfigToAPI: resources, required_resources, labels, advanced_configurations_json,
// cloud_deployment, and flags. Each caller merges the returned map with its own node-type-
// specific fields (name/instance_type for head; name/instance_type/min_workers/max_workers/
// use_spot/fallback_to_ondemand for worker).
//
// Returns a fresh map per call (never shared/aliased between head and worker conversions).
// A flags or advanced_instance_config value that is not a JSON object is an error naming the
// attribute; both are validated as JSON at plan time, so this only catches valid JSON that is
// not an object.
func commonNodeFieldsToAPI(ctx context.Context, resources types.Map, requiredResources types.Object, labels types.Map, requiredLabels types.Map, advancedInstanceConfig jsontypes.Normalized, cloudDeployment types.Object, flags jsontypes.Normalized) (map[string]interface{}, error) {
	config := map[string]interface{}{}

	if resourcesMap := resourceMapToAPI(resources); len(resourcesMap) > 0 {
		config["resources"] = resourcesMap
	}

	// Add required_resources
	if !requiredResources.IsNull() {
		var reqRes RequiredResourcesModel
		diags := requiredResources.As(ctx, &reqRes, basetypes.ObjectAsOptions{})
		if !diags.HasError() {
			requiredResourcesMap := make(map[string]interface{})

			if !reqRes.CPU.IsNull() {
				requiredResourcesMap["cpu"] = reqRes.CPU.ValueInt64()
			}
			if !reqRes.Memory.IsNull() {
				// The real API only accepts an integer byte count, even
				// though our schema documents (and the SDK accepts) a
				// Kubernetes-style unit string like "4Gi".
				memoryBytes, err := parseMemoryToBytes(reqRes.Memory.ValueString())
				if err != nil {
					return nil, err
				}
				requiredResourcesMap["memory"] = memoryBytes
			}
			if !reqRes.GPU.IsNull() {
				requiredResourcesMap["gpu"] = reqRes.GPU.ValueInt64()
			}
			if !reqRes.Accelerator.IsNull() {
				requiredResourcesMap["accelerator"] = reqRes.Accelerator.ValueString()
			}
			if !reqRes.TPU.IsNull() {
				requiredResourcesMap["tpu"] = reqRes.TPU.ValueInt64()
			}
			if !reqRes.TPUHosts.IsNull() {
				requiredResourcesMap["anyscale/tpu_hosts"] = reqRes.TPUHosts.ValueInt64()
			}
			if !reqRes.CPUArchitecture.IsNull() {
				requiredResourcesMap["cpu_architecture"] = reqRes.CPUArchitecture.ValueString()
			}

			if len(requiredResourcesMap) > 0 {
				config["required_resources"] = requiredResourcesMap
			}
		}
	}

	// Add labels
	if !labels.IsNull() {
		labelsMap := make(map[string]interface{})
		elements := labels.Elements()
		for key, value := range elements {
			if strVal, ok := labelElementString(value); ok && !strVal.IsNull() {
				labelsMap[key] = strVal.ValueString()
			}
		}
		if len(labelsMap) > 0 {
			config["labels"] = labelsMap
		}
	}

	// required_labels uses the same conversion shape as labels.
	if !requiredLabels.IsNull() {
		requiredLabelsMap := make(map[string]interface{})
		elements := requiredLabels.Elements()
		for key, value := range elements {
			if strVal, ok := labelElementString(value); ok && !strVal.IsNull() {
				requiredLabelsMap[key] = strVal.ValueString()
			}
		}
		if len(requiredLabelsMap) > 0 {
			config["required_labels"] = requiredLabelsMap
		}
	}

	// Add advanced_instance_config (JSON string) - map to API field name
	if !advancedInstanceConfig.IsNull() && advancedInstanceConfig.ValueString() != "" {
		var advancedConfig map[string]interface{}
		if err := json.Unmarshal([]byte(advancedInstanceConfig.ValueString()), &advancedConfig); err != nil {
			return nil, fmt.Errorf("advanced_instance_config is not a JSON object: %w", err)
		}
		config["advanced_configurations_json"] = advancedConfig
	}

	flagsMap := map[string]interface{}{}
	if !flags.IsNull() && flags.ValueString() != "" {
		if err := json.Unmarshal([]byte(flags.ValueString()), &flagsMap); err != nil {
			return nil, fmt.Errorf("flags is not a JSON object: %w", err)
		}
	}

	// cloud_deployment has no top-level field on the real API's node
	// model (ComputeNodeType) - it must be nested inside this node's flags
	// under the literal key "cloud_deployment", matching how the backend and
	// our own flatten (apiCloudDeploymentToTerraform) already read it back.
	// Setting it as a config[...] sibling instead 422s ("extra fields not
	// permitted") every single time.
	if !cloudDeployment.IsNull() {
		var cloudDep CloudDeploymentModel
		diags := cloudDeployment.As(ctx, &cloudDep, basetypes.ObjectAsOptions{})
		if !diags.HasError() {
			cloudDepMap := make(map[string]interface{})

			if !cloudDep.Provider.IsNull() {
				cloudDepMap["provider"] = cloudDep.Provider.ValueString()
			}
			if !cloudDep.Region.IsNull() {
				cloudDepMap["region"] = cloudDep.Region.ValueString()
			}
			if !cloudDep.MachinePool.IsNull() {
				cloudDepMap["machine_pool"] = cloudDep.MachinePool.ValueString()
			}
			if !cloudDep.ID.IsNull() {
				cloudDepMap["id"] = cloudDep.ID.ValueString()
			}

			if len(cloudDepMap) > 0 {
				flagsMap["cloud_deployment"] = cloudDepMap
			}
		}
	}

	if len(flagsMap) > 0 {
		config["flags"] = flagsMap
	}

	return config, nil
}

// nodeConfigToAPI converts a head_node object to API format
func nodeConfigToAPI(ctx context.Context, nodeObj types.Object) (map[string]interface{}, error) {
	if nodeObj.IsNull() || nodeObj.IsUnknown() {
		return nil, nil
	}

	var node NodeConfigModel
	diags := nodeObj.As(ctx, &node, basetypes.ObjectAsOptions{})
	if diags.HasError() {
		return nil, fmt.Errorf("failed to convert node config: %v", diags)
	}

	config, err := commonNodeFieldsToAPI(ctx, node.Resources, node.RequiredResources, node.Labels, node.RequiredLabels, node.AdvancedInstanceConfig, node.CloudDeployment, node.Flags)
	if err != nil {
		return nil, err
	}

	config["name"] = "head"
	config["instance_type"] = node.InstanceType.ValueString()
	setWarmPool(config, node.WarmPool)

	return config, nil
}

// setWarmPool sends warm_pool only when set: the API drops an unset key, and an empty string is
// not a pool name.
func setWarmPool(config map[string]interface{}, warmPool types.String) {
	if !warmPool.IsNull() && !warmPool.IsUnknown() && warmPool.ValueString() != "" {
		config["warm_pool"] = warmPool.ValueString()
	}
}

// workerNodeConfigToAPI converts a worker_node object to API format
func workerNodeConfigToAPI(ctx context.Context, workerObj types.Object) (map[string]interface{}, error) {
	if workerObj.IsNull() || workerObj.IsUnknown() {
		return nil, nil
	}

	var worker WorkerNodeConfigModel
	diags := workerObj.As(ctx, &worker, basetypes.ObjectAsOptions{})
	if diags.HasError() {
		return nil, fmt.Errorf("failed to convert worker node config: %v", diags)
	}

	config, err := commonNodeFieldsToAPI(ctx, worker.Resources, worker.RequiredResources, worker.Labels, worker.RequiredLabels, worker.AdvancedInstanceConfig, worker.CloudDeployment, worker.Flags)
	if err != nil {
		return nil, err
	}

	// Start with base node config
	instanceType := worker.InstanceType.ValueString()
	config["instance_type"] = instanceType
	setWarmPool(config, worker.WarmPool)

	// Add worker-specific fields with API translations
	// Name: Default to instance type if not provided (per CLI behavior).
	// On a fresh Create, an omitted name is UNKNOWN (the
	// UseNonNullStateForUnknown plan modifier has no prior state yet to fall
	// back on), not null - checking IsNull() alone let Unknown fall through
	// to worker.Name.ValueString(), which silently returns "" for an unknown
	// value. Two same-instance_type workers with no name both went out as
	// literally empty string, never recognized as ones we defaulted, so
	// disambiguateDefaultedWorkerNames never got a chance to run at all.
	if !worker.Name.IsNull() && !worker.Name.IsUnknown() {
		config["name"] = worker.Name.ValueString()
	} else {
		config["name"] = instanceType
	}

	// Translate min_nodes → min_workers (per API schema)
	if !worker.MinNodes.IsNull() {
		config["min_workers"] = worker.MinNodes.ValueInt64()
	}

	// Translate max_nodes → max_workers (per API schema)
	if !worker.MaxNodes.IsNull() {
		config["max_workers"] = worker.MaxNodes.ValueInt64()
	}

	// Translate market_type → use_spot + fallback_to_ondemand (per CLI behavior)
	if !worker.MarketType.IsNull() {
		marketType := worker.MarketType.ValueString()
		switch marketType {
		case "SPOT":
			config["use_spot"] = true
			config["fallback_to_ondemand"] = false
		case "PREFER_SPOT":
			config["use_spot"] = true
			config["fallback_to_ondemand"] = true
		case "ON_DEMAND":
			config["use_spot"] = false
			config["fallback_to_ondemand"] = false
		}
	} else {
		// Default to ON_DEMAND
		config["use_spot"] = false
		config["fallback_to_ondemand"] = false
	}

	return config, nil
}

// commonNodeAttrsFromAPI extracts the API response fields shared by apiNodeTypeToTerraform and
// apiWorkerNodeTypeToTerraform: instance_type, resources, required_resources, labels,
// advanced_instance_config (from advanced_configurations_json), flags (with cloud_deployment
// stripped out), and cloud_deployment (extracted from flags, per CLI behavior). Returns a fresh
// attr.Value map per call; each caller merges in its own node-type-specific fields (none for
// head; name/min_nodes/max_nodes/market_type for worker) before building its final
// types.Object.
func commonNodeAttrsFromAPI(ctx context.Context, apiMap map[string]interface{}) (map[string]attr.Value, diag.Diagnostics) {
	var diags diag.Diagnostics

	// Extract instance_type
	instanceType := types.StringNull()
	if it, ok := apiMap["instance_type"].(string); ok {
		instanceType = types.StringValue(it)
	}

	warmPool := types.StringNull()
	if wp, ok := apiMap["warm_pool"].(string); ok && wp != "" {
		warmPool = types.StringValue(wp)
	}

	// Extract resources (logical resources)
	resources := types.MapNull(types.Float64Type)
	if res, ok := apiMap["resources"].(map[string]interface{}); ok {
		resourcesMap, resourcesDiags := apiResourcesToTerraformMap(ctx, res)
		diags.Append(resourcesDiags...)
		resources = resourcesMap
	}

	requiredResources := types.ObjectNull(requiredResourcesAttrTypes())
	if rr, ok := apiMap["required_resources"].(map[string]interface{}); ok {
		reqResObj, reqResDiags := apiRequiredResourcesToTerraform(ctx, rr)
		diags.Append(reqResDiags...)
		requiredResources = reqResObj
	}

	labels := types.MapNull(types.StringType)
	if lbl, ok := apiMap["labels"].(map[string]interface{}); ok {
		labelsMap, labelsDiags := InterfaceMapToString(ctx, lbl)
		diags.Append(labelsDiags...)
		labels = labelsMap
	}

	// required_labels uses the same shape/handling as labels.
	requiredLabels := types.MapNull(AcceleratorLabelType{})
	if reqLbl, ok := apiMap["required_labels"].(map[string]interface{}); ok {
		reqLabelsMap, reqLabelsDiags := interfaceMapToAcceleratorLabels(reqLbl)
		diags.Append(reqLabelsDiags...)
		requiredLabels = reqLabelsMap
	}

	// Extract advanced_instance_config from advanced_configurations_json
	advancedInstanceConfig := jsontypes.NewNormalizedNull()
	if advConfig := getAdvancedConfigJSON(apiMap); advConfig != nil {
		if jsonBytes, err := json.Marshal(advConfig); err == nil {
			advancedInstanceConfig = jsontypes.NewNormalizedValue(string(jsonBytes))
		}
	}

	// Extract flags (excluding cloud_deployment which is handled separately)
	flagsStr := jsontypes.NewNormalizedNull()
	if flagsMap, ok := apiMap["flags"].(map[string]interface{}); ok {
		// Remove cloud_deployment from flags for separate handling
		flagsCopy := make(map[string]interface{})
		for k, v := range flagsMap {
			if k != "cloud_deployment" {
				flagsCopy[k] = v
			}
		}
		if len(flagsCopy) > 0 {
			if jsonBytes, err := json.Marshal(flagsCopy); err == nil {
				flagsStr = jsontypes.NewNormalizedValue(string(jsonBytes))
			}
		}
	}

	// Extract cloud_deployment from flags (per CLI behavior)
	cloudDeployment := types.ObjectNull(cloudDeploymentAttrTypes())
	if flagsMap, ok := apiMap["flags"].(map[string]interface{}); ok {
		if cdMap, ok := flagsMap["cloud_deployment"].(map[string]interface{}); ok {
			cdObj, cdDiags := apiCloudDeploymentToTerraform(ctx, cdMap)
			diags.Append(cdDiags...)
			cloudDeployment = cdObj
		}
	}

	return map[string]attr.Value{
		"instance_type":            instanceType,
		"warm_pool":                warmPool,
		"resources":                resources,
		"required_resources":       requiredResources,
		"labels":                   labels,
		"required_labels":          requiredLabels,
		"advanced_instance_config": advancedInstanceConfig,
		"flags":                    flagsStr,
		"cloud_deployment":         cloudDeployment,
	}, diags
}

// apiNodeTypeToTerraform converts an API head_node_type response to a Terraform types.Object
func apiNodeTypeToTerraform(ctx context.Context, apiNode map[string]interface{}) (types.Object, diag.Diagnostics) {
	nodeAttrTypes := nodeConfigAttrTypes()

	nodeAttrs, diags := commonNodeAttrsFromAPI(ctx, apiNode)

	nodeObj, objDiags := types.ObjectValue(nodeAttrTypes, nodeAttrs)
	diags.Append(objDiags...)

	return nodeObj, diags
}

// apiWorkerNodeTypesToTerraform converts API worker_node_types to a Terraform types.List
func apiWorkerNodeTypesToTerraform(ctx context.Context, apiWorkers []map[string]interface{}) (types.List, diag.Diagnostics) {
	var diags diag.Diagnostics

	workerAttrTypes := workerNodeConfigAttrTypes()

	if len(apiWorkers) == 0 {
		return types.ListNull(types.ObjectType{AttrTypes: workerAttrTypes}), diags
	}

	workerObjs := make([]attr.Value, 0, len(apiWorkers))

	for _, workerMap := range apiWorkers {
		workerObj, workerDiags := apiWorkerNodeTypeToTerraform(ctx, workerMap)
		diags.Append(workerDiags...)
		if !diags.HasError() {
			workerObjs = append(workerObjs, workerObj)
		}
	}

	workerList, listDiags := types.ListValue(types.ObjectType{AttrTypes: workerAttrTypes}, workerObjs)
	diags.Append(listDiags...)

	return workerList, diags
}

// apiWorkerNodeTypeToTerraform converts a single API worker_node_type to Terraform types.Object
func apiWorkerNodeTypeToTerraform(ctx context.Context, apiWorker map[string]interface{}) (types.Object, diag.Diagnostics) {
	workerAttrTypes := workerNodeConfigAttrTypes()

	workerAttrs, diags := commonNodeAttrsFromAPI(ctx, apiWorker)

	// Extract worker-specific fields
	name := types.StringNull()
	if n, ok := apiWorker["name"].(string); ok {
		name = types.StringValue(n)
	}

	// min_workers → min_nodes
	minNodes := types.Int64Value(0) // Default
	if mw, ok := apiWorker["min_workers"].(float64); ok {
		minNodes = types.Int64Value(int64(mw))
	}

	// max_workers → max_nodes
	maxNodes := types.Int64Value(10) // Default
	if mw, ok := apiWorker["max_workers"].(float64); ok {
		maxNodes = types.Int64Value(int64(mw))
	}

	// use_spot + fallback_to_ondemand → market_type
	marketType := types.StringValue("ON_DEMAND") // Default
	useSpot, hasSpot := apiWorker["use_spot"].(bool)
	fallback, hasFallback := apiWorker["fallback_to_ondemand"].(bool)
	if hasSpot && useSpot {
		if hasFallback && fallback {
			marketType = types.StringValue("PREFER_SPOT")
		} else {
			marketType = types.StringValue("SPOT")
		}
	}

	workerAttrs["name"] = name
	workerAttrs["min_nodes"] = minNodes
	workerAttrs["max_nodes"] = maxNodes
	workerAttrs["market_type"] = marketType

	workerObj, objDiags := types.ObjectValue(workerAttrTypes, workerAttrs)
	diags.Append(objDiags...)

	return workerObj, diags
}

// Helper functions for type definitions

func requiredResourcesObjectType() types.ObjectType {
	return types.ObjectType{AttrTypes: requiredResourcesAttrTypes()}
}

func requiredResourcesAttrTypes() map[string]attr.Type {
	return map[string]attr.Type{
		"cpu":              types.Int64Type,
		"memory":           MemoryQuantityType{},
		"gpu":              types.Int64Type,
		"accelerator":      types.StringType,
		"tpu":              types.Int64Type,
		"tpu_hosts":        types.Int64Type,
		"cpu_architecture": types.StringType,
	}
}

func cloudDeploymentObjectType() types.ObjectType {
	return types.ObjectType{AttrTypes: cloudDeploymentAttrTypes()}
}

func cloudDeploymentAttrTypes() map[string]attr.Type {
	return map[string]attr.Type{
		"provider":     types.StringType,
		"region":       types.StringType,
		"machine_pool": types.StringType,
		"id":           types.StringType,
	}
}

// nodeConfigAttrTypes returns the attr.Type shape matching NodeConfigModel
// (head_node). Mirrors nodeConfigAttributes' schema one level down, at the
// attr.Type level needed for types.Object/types.ObjectValueFrom conversions.
func nodeConfigAttrTypes() map[string]attr.Type {
	return map[string]attr.Type{
		"instance_type":            types.StringType,
		"warm_pool":                types.StringType,
		"resources":                types.MapType{ElemType: types.Float64Type},
		"required_resources":       requiredResourcesObjectType(),
		"labels":                   types.MapType{ElemType: types.StringType},
		"required_labels":          requiredLabelsMapType(),
		"advanced_instance_config": jsontypes.NormalizedType{},
		"flags":                    jsontypes.NormalizedType{},
		"cloud_deployment":         cloudDeploymentObjectType(),
	}
}

// workerNodeConfigAttrTypes returns the attr.Type shape matching
// WorkerNodeConfigModel: nodeConfigAttrTypes plus the worker-specific fields.
func workerNodeConfigAttrTypes() map[string]attr.Type {
	attrs := nodeConfigAttrTypes()
	attrs["name"] = types.StringType
	attrs["min_nodes"] = types.Int64Type
	attrs["max_nodes"] = types.Int64Type
	attrs["market_type"] = types.StringType
	return attrs
}

// additionalResourceAttrTypes returns the attr.Type shape matching
// AdditionalResourceModel (the additional_resources entry).
func additionalResourceAttrTypes() map[string]attr.Type {
	return map[string]attr.Type{
		"cloud_resource":            types.StringType,
		"zones":                     types.ListType{ElemType: types.StringType},
		"min_resources":             types.MapType{ElemType: types.Float64Type},
		"max_resources":             types.MapType{ElemType: types.Float64Type},
		"enable_cross_zone_scaling": types.BoolType,
		"advanced_instance_config":  types.StringType,
		"flags":                     types.StringType,
		"auto_select_worker_config": types.BoolType,
		"head_node":                 types.ObjectType{AttrTypes: nodeConfigAttrTypes()},
		"worker_nodes":              types.ListType{ElemType: types.ObjectType{AttrTypes: workerNodeConfigAttrTypes()}},
	}
}

// apiResourcesToTerraformMap converts API resources to Terraform Map of Float64
func apiResourcesToTerraformMap(ctx context.Context, apiRes map[string]interface{}) (types.Map, diag.Diagnostics) {
	var diags diag.Diagnostics

	if len(apiRes) == 0 {
		return types.MapNull(types.Float64Type), diags
	}

	// Convert API resources format to flat map
	// API format: {cpu: X, gpu: Y, memory: Z, object_store_memory: W, custom_resources: {...}}
	// Terraform format: {cpu: X, gpu: Y, memory: Z, object_store_memory: W, ...custom}
	flatMap := make(map[string]interface{})

	if cpu, ok := apiRes["cpu"].(float64); ok {
		flatMap["cpu"] = cpu
	}
	if gpu, ok := apiRes["gpu"].(float64); ok {
		flatMap["gpu"] = gpu
	}
	if memory, ok := apiRes["memory"].(float64); ok {
		flatMap["memory"] = memory
	}
	if osm, ok := apiRes["object_store_memory"].(float64); ok {
		flatMap["object_store_memory"] = osm
	}
	if custom, ok := apiRes["custom_resources"].(map[string]interface{}); ok {
		for k, v := range custom {
			if fv, ok := v.(float64); ok {
				flatMap[k] = fv
			}
		}
	}

	return InterfaceMapToFloat64(ctx, flatMap)
}

func apiRequiredResourcesToTerraform(ctx context.Context, apiPR map[string]interface{}) (types.Object, diag.Diagnostics) {
	var diags diag.Diagnostics

	cpu := types.Int64Null()
	if c, ok := apiPR["cpu"].(float64); ok {
		cpu = types.Int64Value(int64(c))
	}

	memory := MemoryQuantityValueNull()
	if m, ok := apiPR["memory"].(float64); ok {
		memory = NewMemoryQuantityValue(fmt.Sprintf("%d", int64(m)))
	} else if m, ok := apiPR["memory"].(string); ok {
		memory = NewMemoryQuantityValue(m)
	}

	gpu := types.Int64Null()
	if g, ok := apiPR["gpu"].(float64); ok {
		gpu = types.Int64Value(int64(g))
	}

	accelerator := types.StringNull()
	if a, ok := apiPR["accelerator"].(string); ok {
		accelerator = types.StringValue(a)
	}

	tpu := types.Int64Null()
	if t, ok := apiPR["tpu"].(float64); ok {
		tpu = types.Int64Value(int64(t))
	}

	tpuHosts := types.Int64Null()
	if th, ok := apiPR["anyscale/tpu_hosts"].(float64); ok {
		tpuHosts = types.Int64Value(int64(th))
	} else if th, ok := apiPR["anyscale_tpu_hosts"].(float64); ok {
		tpuHosts = types.Int64Value(int64(th))
	}

	cpuArchitecture := types.StringNull()
	if ca, ok := apiPR["cpu_architecture"].(string); ok {
		cpuArchitecture = types.StringValue(ca)
	}

	attrs := map[string]attr.Value{
		"cpu":              cpu,
		"memory":           memory,
		"gpu":              gpu,
		"accelerator":      accelerator,
		"tpu":              tpu,
		"tpu_hosts":        tpuHosts,
		"cpu_architecture": cpuArchitecture,
	}

	obj, objDiags := types.ObjectValue(requiredResourcesAttrTypes(), attrs)
	diags.Append(objDiags...)

	return obj, diags
}

// apiCloudDeploymentToTerraform converts API cloud_deployment to Terraform object
func apiCloudDeploymentToTerraform(ctx context.Context, apiCD map[string]interface{}) (types.Object, diag.Diagnostics) {
	var diags diag.Diagnostics

	provider := types.StringNull()
	if p, ok := apiCD["provider"].(string); ok {
		provider = types.StringValue(p)
	}

	region := types.StringNull()
	if r, ok := apiCD["region"].(string); ok {
		region = types.StringValue(r)
	}

	machinePool := types.StringNull()
	if mp, ok := apiCD["machine_pool"].(string); ok {
		machinePool = types.StringValue(mp)
	}

	id := types.StringNull()
	if i, ok := apiCD["id"].(string); ok {
		id = types.StringValue(i)
	}

	attrs := map[string]attr.Value{
		"provider":     provider,
		"region":       region,
		"machine_pool": machinePool,
		"id":           id,
	}

	obj, objDiags := types.ObjectValue(cloudDeploymentAttrTypes(), attrs)
	diags.Append(objDiags...)

	return obj, diags
}

// getAdvancedConfigJSON extracts advanced configurations from API response
func getAdvancedConfigJSON(apiNode map[string]interface{}) map[string]interface{} {
	// Check advanced_configurations_json first
	if ac, ok := apiNode["advanced_configurations_json"].(map[string]interface{}); ok {
		return ac
	}
	// Fall back to cloud-specific fields
	if ac, ok := apiNode["aws_advanced_configurations_json"].(map[string]interface{}); ok {
		return ac
	}
	if ac, ok := apiNode["gcp_advanced_configurations_json"].(map[string]interface{}); ok {
		return ac
	}
	return nil
}
