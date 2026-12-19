package provider

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"sort"

	"github.com/hashicorp/terraform-plugin-framework-jsontypes/jsontypes"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/datasource/schema"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-log/tflog"
)

// Ensure provider defined types fully satisfy framework interfaces.
var (
	_ datasource.DataSource              = &ComputeConfigDataSource{}
	_ datasource.DataSourceWithConfigure = &ComputeConfigDataSource{}
)

// NewComputeConfigDataSource returns a new compute config data source.
func NewComputeConfigDataSource() datasource.DataSource {
	return &ComputeConfigDataSource{}
}

// ComputeConfigDataSource defines the data source implementation.
type ComputeConfigDataSource struct {
	client *Client
}

// ComputeConfigDataSourceModel describes the data source data model.
type ComputeConfigDataSourceModel struct {
	// Input - either ID or Name must be specified
	ID   types.String `tfsdk:"id"`
	Name types.String `tfsdk:"name"`

	// Cloud identification - can provide either ID or Name as input, also computed as output
	CloudID   types.String `tfsdk:"cloud_id"`
	CloudName types.String `tfsdk:"cloud_name"`

	// Computed outputs (excluding CloudID and CloudName which are above)
	ConfigID               types.String `tfsdk:"config_id"`    // Version-specific API ID
	NameVersion            types.String `tfsdk:"name_version"` // Formatted as "name:version" for use with Anyscale APIs
	Versions               types.List   `tfsdk:"versions"`     // List of available version numbers
	Region                 types.String `tfsdk:"region"`
	IdleTerminationMinutes types.Int64  `tfsdk:"idle_termination_minutes"`
	MaximumUptimeMinutes   types.Int64  `tfsdk:"maximum_uptime_minutes"`
	EnableCrossZoneScaling types.Bool   `tfsdk:"enable_cross_zone_scaling"`
	AutoSelectWorkerConfig types.Bool   `tfsdk:"auto_select_worker_config"`
	ProjectID              types.String `tfsdk:"project_id"`
	Version                types.Int64  `tfsdk:"version"`
	CreatedAt              types.String `tfsdk:"created_at"`
	LastModifiedAt         types.String `tfsdk:"last_modified_at"`

	// Cluster-level fields shared with the resource. CloudResource/MinResources/
	// MaxResources are resolved fresh every Read, same as the resource; Flags and
	// AdvancedInstanceConfig follow the resource's ImportState recovery path,
	// since a data source has no prior config to echo the way the resource's
	// ordinary Read does for these two - see Read below.
	CloudResource          types.String  `tfsdk:"cloud_resource"`
	MinResources           types.Map     `tfsdk:"min_resources"`
	MaxResources           types.Map     `tfsdk:"max_resources"`
	Flags                  types.Dynamic `tfsdk:"flags"`
	AdvancedInstanceConfig types.Dynamic `tfsdk:"advanced_instance_config"`

	// Node topology, same shape as the resource (NodeConfigModel /
	// WorkerNodeConfigModel), all Computed-only here.
	Zones       types.List   `tfsdk:"zones"`
	HeadNode    types.Object `tfsdk:"head_node"`
	WorkerNodes types.List   `tfsdk:"worker_nodes"`

	// Multi-resource parity with the resource. Computed-only,
	// same shape as AdditionalResourceModel - see additionalResourceAttrTypes.
	AdditionalResources types.List `tfsdk:"additional_resources"`
}

// Metadata returns the data source type name.
func (d *ComputeConfigDataSource) Metadata(ctx context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_compute_config"
}

// Schema defines the data source schema.
func (d *ComputeConfigDataSource) Schema(ctx context.Context, req datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "Use this data source to retrieve information about an existing Anyscale Compute Configuration. You can look up a compute config by its ID or name. See the [Compute Config guide](../guides/compute-config.md) for the versioning model and other cross-cutting behavior not obvious from the schema alone.",

		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				Optional:            true,
				Computed:            true,
				MarkdownDescription: "The unique identifier of the compute config. Either `id` or `name` must be specified.",
			},
			"name": schema.StringAttribute{
				Optional:            true,
				Computed:            true,
				MarkdownDescription: "The name of the compute config. Either `id` or `name` must be specified. This field is computed when looking up by ID. If multiple compute configs have the same name, the most recently created non-archived one is returned; an archived config is used, with a warning, only when no non-archived one matches.",
			},

			// Computed fields
			"cloud_id": schema.StringAttribute{
				Optional:            true,
				Computed:            true,
				MarkdownDescription: "The ID of the Anyscale cloud. Can be used to filter compute configs when looking up by name. Either `cloud_id` or `cloud_name` can be specified.",
			},
			"cloud_name": schema.StringAttribute{
				Optional:            true,
				Computed:            true,
				MarkdownDescription: "The name of the Anyscale cloud. Can be used to filter compute configs when looking up by name. Either `cloud_id` or `cloud_name` can be specified. If provided, will be resolved to cloud_id.",
			},
			"cloud_resource": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "The name of the cloud resource this compute config targets, matching the resource's `cloud_resource` attribute. Null when a config without `additional_resources` targets the cloud's default resource; with `additional_resources` the name is reported. It can also be null, with a warning, when a config without `additional_resources` names a resource that has been removed or that you lack read access to.",
			},
			"config_id": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "The version-specific API ID of the compute config. This is the API identifier for the specific version.",
			},
			"name_version": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "The compute config name and version formatted as `name:version` for use with Anyscale APIs. Null for anonymous compute configs (created without a name).",
			},
			"versions": schema.ListAttribute{
				ElementType:         types.Int64Type,
				Computed:            true,
				MarkdownDescription: "List of all available version numbers for this compute config, sorted in ascending order.",
			},
			"region": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "The region to launch clusters in. Null if the API doesn't report a region for this compute config.",
			},
			"idle_termination_minutes": schema.Int64Attribute{
				Computed:            true,
				MarkdownDescription: "Number of minutes after which idle clusters will be terminated. 0 means disabled.",
			},
			"maximum_uptime_minutes": schema.Int64Attribute{
				Computed:            true,
				MarkdownDescription: "Maximum uptime in minutes before cluster termination.",
			},
			"advanced_instance_config": schema.DynamicAttribute{
				Computed:            true,
				MarkdownDescription: "Cluster-level advanced instance configuration passed through to the cloud provider, matching the resource's top-level `advanced_instance_config` attribute. Distinct from the per-node `advanced_instance_config` under `head_node`/`worker_nodes` above, which is a JSON string rather than a structured value. Null if the compute config sets none.",
			},
			"enable_cross_zone_scaling": schema.BoolAttribute{
				Computed:            true,
				MarkdownDescription: "Whether instances can run across multiple availability zones.",
			},
			"auto_select_worker_config": schema.BoolAttribute{
				Computed:            true,
				MarkdownDescription: "Whether worker node groups are automatically selected based on workload.",
			},
			"flags": schema.DynamicAttribute{
				Computed:            true,
				MarkdownDescription: "Cluster-level advanced flags, matching the resource's top-level `flags` attribute. Excludes the entries that surface as their own attributes here (`min_resources`, `max_resources`, `enable_cross_zone_scaling`). Distinct from the per-node `flags` under `head_node`/`worker_nodes` above, which is a JSON string rather than a structured value. Null if the compute config sets no other flags.",
			},
			"project_id": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "The project ID this compute config is associated with.",
			},
			"version": schema.Int64Attribute{
				Computed:            true,
				MarkdownDescription: "The version number of this compute config. Null if the API doesn't report a version number.",
			},
			"created_at": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "The timestamp when the compute config was created. Null if the API doesn't report a creation timestamp.",
			},
			"last_modified_at": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "The timestamp when the compute config was last modified. Null if the API doesn't report a last-modified timestamp.",
			},
			"zones": schema.ListAttribute{
				ElementType:         types.StringType,
				Computed:            true,
				MarkdownDescription: "Availability zones considered for this cluster.",
			},
			"min_resources": schema.MapAttribute{
				ElementType:         types.Float64Type,
				Computed:            true,
				MarkdownDescription: "Total minimum logical resources across all nodes in the cluster, matching the resource's `min_resources` attribute. Null if unset.",
			},
			"max_resources": schema.MapAttribute{
				ElementType:         types.Float64Type,
				Computed:            true,
				MarkdownDescription: "Total maximum logical resources across all nodes in the cluster, matching the resource's `max_resources` attribute. Null if unset.",
			},
			"head_node": schema.SingleNestedAttribute{
				Computed:            true,
				MarkdownDescription: "Configuration for the head node of the cluster.",
				Attributes:          dataSourceNodeAttributes(""),
			},
			"worker_nodes": schema.ListNestedAttribute{
				Computed:            true,
				MarkdownDescription: "Configuration for the worker nodes of the cluster.",
				NestedObject: schema.NestedAttributeObject{
					Attributes: dataSourceWorkerNodeAttributes(""),
				},
			},
			"additional_resources": schema.ListNestedAttribute{
				Computed:            true,
				MarkdownDescription: "Additional cloud resources this compute config can also launch clusters on, beyond the primary one described by the top-level attributes (`zones`, `min_resources`, `max_resources`, `enable_cross_zone_scaling`, `advanced_instance_config`, `flags`, `auto_select_worker_config`, `head_node`, `worker_nodes`), matching the resource's `additional_resources` attribute. Empty for the common single-resource case.",
				NestedObject: schema.NestedAttributeObject{
					Attributes: dataSourceAdditionalResourceAttributes(),
				},
			},
		},
	}
}

// dataSourceNodeAttributes mirrors the resource's nodeConfigAttributes shape
// (internal/provider/resource_compute_config.go), Computed-only: a data
// source has no Optional/Required distinction, and datasource/schema types
// are a distinct Go type from resource/schema even where structurally
// identical, so the two cannot share a single schema.Attribute map.
func dataSourceNodeAttributes(nestedUnder string) map[string]schema.Attribute {
	return map[string]schema.Attribute{
		"warm_pool": schema.StringAttribute{
			Computed:            true,
			MarkdownDescription: nodeAttrDesc(nestedUnder, "warm_pool", "Name of the warm pool this node group's nodes run on, matching the resource's `warm_pool` attribute. `null` when the node names none."),
		},
		"instance_type": schema.StringAttribute{
			Computed:            true,
			MarkdownDescription: nodeAttrDesc(nestedUnder, "instance_type", "Cloud provider instance type (e.g., `m5.2xlarge` on AWS, `n2-standard-8` on GCP)."),
		},
		"resources": schema.MapAttribute{
			ElementType:         types.Float64Type,
			Computed:            true,
			MarkdownDescription: nodeAttrDesc(nestedUnder, "resources", "Logical resources available on this node."),
		},
		"required_resources": schema.SingleNestedAttribute{
			Computed:            true,
			MarkdownDescription: nodeAttrDesc(nestedUnder, "required_resources", "Explicit hardware requirements for custom instance types (free pod shapes)."),
			Attributes: map[string]schema.Attribute{
				"cpu":              schema.Int64Attribute{Computed: true, MarkdownDescription: nodeAttrDesc(nestedUnder, "required_resources.cpu", "Number of CPUs allocated.")},
				"memory":           schema.StringAttribute{Computed: true, CustomType: MemoryQuantityType{}, MarkdownDescription: nodeAttrDesc(nestedUnder, "required_resources.memory", "Amount of memory allocated. The API only stores a raw byte count, so this reports that count as a string rather than reconstructing a unit-string like `4Gi`.")},
				"gpu":              schema.Int64Attribute{Computed: true, MarkdownDescription: nodeAttrDesc(nestedUnder, "required_resources.gpu", "Number of GPUs allocated.")},
				"accelerator":      schema.StringAttribute{Computed: true, MarkdownDescription: nodeAttrDesc(nestedUnder, "required_resources.accelerator", "Type of accelerator (e.g., `T4`, `L4`, `A100`, `H100`, `TPU-V6E`).")},
				"tpu":              schema.Int64Attribute{Computed: true, MarkdownDescription: nodeAttrDesc(nestedUnder, "required_resources.tpu", "Number of TPUs allocated.")},
				"tpu_hosts":        schema.Int64Attribute{Computed: true, MarkdownDescription: nodeAttrDesc(nestedUnder, "required_resources.tpu_hosts", "Number of TPU hosts.")},
				"cpu_architecture": schema.StringAttribute{Computed: true, MarkdownDescription: nodeAttrDesc(nestedUnder, "required_resources.cpu_architecture", "CPU architecture, e.g. `x86_64` or `arm64`.")},
			},
		},
		"labels": schema.MapAttribute{
			ElementType:         types.StringType,
			Computed:            true,
			MarkdownDescription: nodeAttrDesc(nestedUnder, "labels", "Labels associated with the node for scheduling purposes."),
		},
		"required_labels": schema.MapAttribute{
			ElementType:         AcceleratorLabelType{},
			Computed:            true,
			MarkdownDescription: nodeAttrDesc(nestedUnder, "required_labels", "Required labels that must be present on the node for scheduling purposes, matching the resource's `required_labels` attribute."),
		},
		"advanced_instance_config": schema.StringAttribute{
			CustomType:          jsontypes.NormalizedType{},
			Computed:            true,
			MarkdownDescription: nodeAttrDesc(nestedUnder, "advanced_instance_config", "Advanced instance configuration passed through to the cloud provider, as a JSON string."),
		},
		"flags": schema.StringAttribute{
			CustomType:          jsontypes.NormalizedType{},
			Computed:            true,
			MarkdownDescription: nodeAttrDesc(nestedUnder, "flags", "Node-level flags, as a JSON string."),
		},
		"cloud_deployment": schema.SingleNestedAttribute{
			Computed:            true,
			MarkdownDescription: nodeAttrDesc(nestedUnder, "cloud_deployment", "Cloud deployment selectors for this node."),
			Attributes: map[string]schema.Attribute{
				"provider":     schema.StringAttribute{Computed: true, MarkdownDescription: nodeAttrDesc(nestedUnder, "cloud_deployment.provider", "Cloud provider name, e.g., `aws` or `gcp`.")},
				"region":       schema.StringAttribute{Computed: true, MarkdownDescription: nodeAttrDesc(nestedUnder, "cloud_deployment.region", "Cloud provider region, e.g., `us-west-2`.")},
				"machine_pool": schema.StringAttribute{Computed: true, MarkdownDescription: nodeAttrDesc(nestedUnder, "cloud_deployment.machine_pool", "Machine pool name.")},
				"id":           schema.StringAttribute{Computed: true, MarkdownDescription: nodeAttrDesc(nestedUnder, "cloud_deployment.id", "The target cloud resource's ID.")},
			},
		},
	}
}

// dataSourceWorkerNodeAttributes mirrors the resource's
// workerNodeConfigAttributes: dataSourceNodeAttributes plus the
// worker-specific fields.
func dataSourceWorkerNodeAttributes(nestedUnder string) map[string]schema.Attribute {
	attrs := dataSourceNodeAttributes(nestedUnder)
	attrs["name"] = schema.StringAttribute{Computed: true, MarkdownDescription: nodeAttrDesc(nestedUnder, "name", "Unique name of this worker group.")}
	attrs["min_nodes"] = schema.Int64Attribute{Computed: true, MarkdownDescription: nodeAttrDesc(nestedUnder, "min_nodes", "Minimum number of nodes of this type kept running.")}
	attrs["max_nodes"] = schema.Int64Attribute{Computed: true, MarkdownDescription: nodeAttrDesc(nestedUnder, "max_nodes", "Maximum number of nodes of this type.")}
	attrs["market_type"] = schema.StringAttribute{Computed: true, MarkdownDescription: nodeAttrDesc(nestedUnder, "market_type", "ON_DEMAND, SPOT, or PREFER_SPOT.")}
	return attrs
}

// dataSourceAdditionalResourceAttributes mirrors the resource's
// additionalResourceAttributes shape, Computed-only - same
// reasoning as dataSourceNodeAttributes above. advanced_instance_config and
// flags stay String (not Dynamic) for the same reason as the resource:
// additional_resources is a list, and Terraform doesn't support a dynamic
// type nested inside one.
func dataSourceAdditionalResourceAttributes() map[string]schema.Attribute {
	return map[string]schema.Attribute{
		"cloud_resource": schema.StringAttribute{
			Computed:            true,
			MarkdownDescription: "The cloud resource this entry targets, matching the resource's `additional_resources[].cloud_resource` attribute.",
		},
		"zones": schema.ListAttribute{
			ElementType:         types.StringType,
			Computed:            true,
			MarkdownDescription: "Availability zones considered for this entry.",
		},
		"min_resources": schema.MapAttribute{
			ElementType:         types.Float64Type,
			Computed:            true,
			MarkdownDescription: "Total minimum logical resources across all nodes launched on this entry's cloud resource.",
		},
		"max_resources": schema.MapAttribute{
			ElementType:         types.Float64Type,
			Computed:            true,
			MarkdownDescription: "Total maximum logical resources across all nodes launched on this entry's cloud resource.",
		},
		"enable_cross_zone_scaling": schema.BoolAttribute{
			Computed:            true,
			MarkdownDescription: "Whether instances launched on this entry's cloud resource can run across multiple zones.",
		},
		"advanced_instance_config": schema.StringAttribute{
			CustomType:          jsontypes.NormalizedType{},
			Computed:            true,
			MarkdownDescription: "Advanced instance configurations for this entry, as a JSON string.",
		},
		"flags": schema.StringAttribute{
			CustomType:          jsontypes.NormalizedType{},
			Computed:            true,
			MarkdownDescription: "Advanced cluster-level flags for this entry, as a JSON string.",
		},
		"auto_select_worker_config": schema.BoolAttribute{
			Computed:            true,
			MarkdownDescription: "Whether worker node groups for this entry are chosen automatically based on workload.",
		},
		"head_node": schema.SingleNestedAttribute{
			Computed:            true,
			MarkdownDescription: "Configuration for the head node launched on this entry's cloud resource.",
			Attributes:          dataSourceNodeAttributes("head_node"),
		},
		"worker_nodes": schema.ListNestedAttribute{
			Computed:            true,
			MarkdownDescription: "Configuration for the worker nodes launched on this entry's cloud resource.",
			NestedObject: schema.NestedAttributeObject{
				Attributes: dataSourceWorkerNodeAttributes("worker_nodes"),
			},
		},
	}
}

// Configure adds the provider configured client to the data source.
func (d *ComputeConfigDataSource) Configure(ctx context.Context, req datasource.ConfigureRequest, resp *datasource.ConfigureResponse) {
	if client, ok := clientFromProviderData(req.ProviderData, "Unexpected Data Source Configure Type", &resp.Diagnostics); ok {
		d.client = client
	}
}

// Read refreshes the Terraform state with the latest data.
func (d *ComputeConfigDataSource) Read(ctx context.Context, req datasource.ReadRequest, resp *datasource.ReadResponse) {
	var config ComputeConfigDataSourceModel

	resp.Diagnostics.Append(req.Config.Get(ctx, &config)...)
	if resp.Diagnostics.HasError() {
		return
	}

	// Validate that either ID or Name is provided
	if config.ID.IsNull() && config.Name.IsNull() {
		AddConfigError(&resp.Diagnostics,
			"Missing Required Attribute",
			"Either 'id' or 'name' must be specified to look up a compute config.",
		)
		return
	}

	var configID string
	var err error

	if !config.ID.IsNull() {
		// Look up by ID
		configID = config.ID.ValueString()
		tflog.Info(ctx, "Looking up compute config by ID", map[string]any{"id": configID})
	} else {
		// Look up by name
		name := config.Name.ValueString()
		cloudID := ""

		// Resolve cloud_id from either cloud_id or cloud_name
		if !config.CloudID.IsNull() {
			cloudID = config.CloudID.ValueString()
		} else if !config.CloudName.IsNull() {
			cloudName := config.CloudName.ValueString()
			tflog.Info(ctx, "Resolving cloud_name to cloud_id", map[string]any{"cloud_name": cloudName})

			cloudID, err = ResolveCloudNameToID(ctx, d.client, cloudName)
			if err != nil {
				AddConfigError(&resp.Diagnostics,
					"Cloud Name Resolution Failed",
					fmt.Sprintf("Failed to resolve cloud name '%s' to ID: %s", cloudName, err.Error()),
				)
				return
			}
		}

		tflog.Info(ctx, "Looking up compute config by name", map[string]any{"name": name, "cloud_id": cloudID})

		var archived bool
		configID, archived, err = d.findComputeConfigByName(ctx, name, cloudID, &resp.Diagnostics)
		if err != nil {
			AddAPIError(&resp.Diagnostics, "find compute config", err)
			return
		}

		if archived {
			resp.Diagnostics.AddWarning(
				"Compute Config Is Archived",
				fmt.Sprintf("No non-archived compute config named '%s' exists, so this lookup resolved to the archived config '%s'. "+
					"An archived compute config has most likely been destroyed. If that is unexpected, recreate the compute config "+
					"or point this lookup at a live one by name or id.", name, configID),
			)
		}

		if configID == "" {
			AddConfigError(&resp.Diagnostics,
				"Compute Config Not Found",
				fmt.Sprintf("No compute config found with name '%s'", name),
			)
			return
		}
	}

	// Fetch and parse with the same typed structs the resource uses
	// (computeTemplateResponse/computeTemplate/computeTemplateConfig, see
	// resource_compute_config.go), against the same api/v2 endpoint.
	// Only http.StatusOK is accepted, deliberately (the resource's Read and
	// ImportState do the same): DoRequestAndParse returns a non-nil
	// zero-valued result on a 404 whose body happens to decode without error
	// (json.Unmarshal doesn't fail on an unrecognized-shape object), so an
	// "accept 404, check result == nil" pattern would silently miss
	// not-found. With StatusOK alone, a real 404 fails isStatusExpected and
	// produces a genuine err != nil, which flows into AddAPIError below.
	computeResp, err := DoRequestAndParse[computeTemplateResponse](
		ctx,
		d.client,
		"GET",
		fmt.Sprintf("/api/v2/compute_templates/%s", configID),
		nil,
		http.StatusOK,
	)
	if err != nil {
		tflog.Error(ctx, "Failed to fetch compute config", map[string]any{"error": err.Error()})
		AddAPIError(&resp.Diagnostics, "fetch compute config", err)
		return
	}

	resultData := computeResp.Result

	config.ID = types.StringValue(resultData.ID)
	config.ConfigID = types.StringValue(resultData.ID) // Also set config_id for consistency with resource

	configName := resultData.Name
	if configName != "" {
		config.Name = types.StringValue(configName)
	}

	// Explicit null on the else branch - version numbers are 1-indexed,
	// so 0 means absent, matching computeTemplate.Version's own convention.
	if resultData.Version > 0 {
		config.Version = types.Int64Value(resultData.Version)
		config.NameVersion = types.StringValue(fmt.Sprintf("%s:%d", configName, resultData.Version))
	} else {
		config.Version = types.Int64Null()
		config.NameVersion = types.StringNull()
	}

	// Fetch all versions of this compute config. Names are unique per cloud,
	// not per organization, so the search is scoped to the resolved config's
	// own cloud - otherwise a same-named config in another cloud would merge
	// its version numbers into this one's.
	if configName != "" {
		versions, err := d.fetchComputeConfigVersions(ctx, configName, resultData.Config.CloudID, &resp.Diagnostics)
		if err != nil {
			tflog.Warn(ctx, "Failed to fetch versions list", map[string]any{"error": err.Error()})
			config.Versions = types.ListNull(types.Int64Type)
		} else {
			versionsList, diags := types.ListValueFrom(ctx, types.Int64Type, versions)
			resp.Diagnostics.Append(diags...)
			config.Versions = versionsList
		}
	} else {
		config.Versions = types.ListNull(types.Int64Type)
	}

	// Explicit stringOrNull instead of leaving the else case to an
	// implicit zero-value types.String (which happens to equal null today,
	// but is fragile - not obviously so to a future reader/refactor).
	config.CreatedAt = stringOrNull(resultData.CreatedAt)
	config.LastModifiedAt = stringOrNull(resultData.LastModifiedAt)

	config.ProjectID = stringOrNull(resultData.ProjectID)

	configData := resultData.Config
	if configData.CloudID != "" {
		config.CloudID = types.StringValue(configData.CloudID)

		cloudResp, err := DoRequestAndParse[CloudResponse](
			ctx,
			d.client,
			"GET",
			fmt.Sprintf("/api/v2/clouds/%s", configData.CloudID),
			nil,
			http.StatusOK,
		)
		if err == nil {
			config.CloudName = types.StringValue(cloudResp.Result.Name)
		} else {
			// If we can't fetch cloud name, just leave it null - it's not critical
			tflog.Debug(ctx, "Could not fetch cloud name", map[string]any{"cloud_id": configData.CloudID})
		}
	}

	// Cluster-level fields, so read straight off configData rather than through
	// resolveEffectiveComputeConfig (see effectiveComputeConfig in
	// resource_compute_config.go).
	config.IdleTerminationMinutes = types.Int64PointerValue(configData.IdleTerminationMinutes)
	config.MaximumUptimeMinutes = types.Int64PointerValue(configData.MaximumUptimeMinutes)
	// Explicit stringOrNull, same reasoning as created_at/last_modified_at above.
	config.Region = stringOrNull(configData.Region)

	// A data source lookup has no prior state at all (always a cold read),
	// so - like ImportState - every deployment_configs entry is "unmatched":
	// the deterministic fallback in splitDeploymentConfigsForRead (first in
	// API response order becomes primary, the rest become additional,
	// name-sorted) decides the split. This also closes a silent-truncation
	// gap on this surface: previously, a multi-resource config looked up via
	// the data source silently returned only the first entry with no signal
	// at all that anything was dropped.
	var eff effectiveComputeConfig
	if len(configData.DeploymentConfigs) <= 1 {
		eff = resolveEffectiveComputeConfig(configData)
		// A lone entry named only by id is resolved like import does: null
		// means "the cloud's primary resource", so a non-default id must
		// come back as its name. Unlike import, a resource that no longer
		// exists or cannot be listed (403) only warns: this read runs on
		// every plan, destroy included.
		singleName, warning, resolveErr := resolveSingleIDOnlyPrimaryNameForRead(ctx, d.client, resultData.Name, configData.CloudID, configData.DeploymentConfigs)
		if resolveErr != nil {
			AddConfigError(&resp.Diagnostics, "Cannot Resolve Compute Config Cloud Resources", resolveErr.Error())
			return
		}
		if warning != "" {
			resp.Diagnostics.AddWarning("Compute Config Cloud Resource Unresolved", warning)
		}
		if singleName != "" {
			eff.CloudDeployment = singleName
		}
		config.AdditionalResources = types.ListNull(types.ObjectType{AttrTypes: additionalResourceAttrTypes()})
	} else {
		filledEntries, _, _, fillErr := fillCloudDeploymentNames(ctx, d.client, configData.CloudID, configData.DeploymentConfigs)
		if fillErr != nil {
			AddConfigError(&resp.Diagnostics, "Cannot Resolve Compute Config Cloud Resources", fillErr.Error())
			return
		}
		configData.DeploymentConfigs = filledEntries
		primaryEntry, additionalEntries, ok := splitDeploymentConfigsForRead(configData.DeploymentConfigs, "", nil, nil)
		if !ok {
			AddConfigError(&resp.Diagnostics, "Ambiguous Multi-Resource Compute Config",
				fmt.Sprintf("Compute config %q has multiple deployment_configs entries, but at least one has no cloud_deployment name, so this provider cannot determine which entry is primary versus which are additional_resources. This shape is not supported - only entries with a resolvable cloud_deployment name can be represented.", configID))
			return
		}
		eff = resolveEffectiveComputeConfigWithOverride(configData, primaryEntry)
		// forImport=true: a data source lookup has no prior config to defer
		// to (same reasoning as flags/advanced_instance_config below already
		// documents for the top-level case), so each additional entry's own
		// flags/advanced_instance_config are recovered directly from the API.
		config.AdditionalResources = buildAdditionalResourcesList(ctx, additionalEntries, nil, true, &resp.Diagnostics)
	}

	config.EnableCrossZoneScaling = types.BoolValue(false)
	if eff.Flags != nil {
		if enableCrossZone, ok := eff.Flags["allow-cross-zone-autoscaling"].(bool); ok {
			config.EnableCrossZoneScaling = types.BoolValue(enableCrossZone)
		}
	}
	config.AutoSelectWorkerConfig = types.BoolValue(eff.AutoSelect)

	// Cluster-level field parity with the resource (min_resources,
	// max_resources, cloud_resource, top-level flags/advanced_instance_config).
	// cloud_resource/min_resources/max_resources are genuinely Computed,
	// resolved fresh every Read exactly like enable_cross_zone_scaling above.
	// flags/advanced_instance_config instead adapt the resource's ImportState
	// recovery path (see resource_compute_config.go), not its ordinary Read:
	// the resource's Read intentionally never reads these two back from the
	// API (they are config-echo fields there), but a data source has no
	// config to echo, so recovering them straight from the API - with no
	// prior-state masking, same as import - is the only option that makes
	// sense here.
	config.CloudResource = stringOrNull(eff.CloudDeployment)

	minResourcesRaw, _ := eff.Flags["min_resources"].(map[string]interface{})
	minResourcesMap, minResourcesDiags := InterfaceMapToFloat64(ctx, minResourcesRaw)
	resp.Diagnostics.Append(minResourcesDiags...)
	config.MinResources = minResourcesMap

	maxResourcesRaw, _ := eff.Flags["max_resources"].(map[string]interface{})
	maxResourcesMap, maxResourcesDiags := InterfaceMapToFloat64(ctx, maxResourcesRaw)
	resp.Diagnostics.Append(maxResourcesDiags...)
	config.MaxResources = maxResourcesMap

	flagsDynamic, err := InterfaceToDynamic(ctx, userFlagsFrom(eff.Flags))
	if err != nil {
		AddConfigError(&resp.Diagnostics, "Failed to Convert Flags", err.Error())
		return
	}
	config.Flags = flagsDynamic

	advancedInstanceConfigDynamic, err := InterfaceToDynamic(ctx, eff.AdvancedConfig)
	if err != nil {
		AddConfigError(&resp.Diagnostics, "Failed to Convert Advanced Instance Config", err.Error())
		return
	}
	config.AdvancedInstanceConfig = advancedInstanceConfigDynamic

	// Node topology parity with the resource. A data source has no
	// prior state to mask Computed sub-attributes against (there is nothing
	// analogous to "the user left this null on purpose" for a read-only
	// lookup), so these report exactly what the API returns, unmasked --
	// unlike the resource, which nulls resources/required_resources/etc. that
	// were never explicitly configured to avoid perpetual plan drift. A data
	// source has no plan to drift.
	if len(eff.AllowedAZs) > 0 {
		zonesList, diags := stringListOrNull(ctx, eff.AllowedAZs)
		resp.Diagnostics.Append(diags...)
		config.Zones = zonesList
	} else {
		config.Zones = types.ListNull(types.StringType)
	}

	config.HeadNode = types.ObjectNull(nodeConfigAttrTypes())
	if eff.HeadNodeType != nil {
		headNodeObj, headNodeDiags := apiNodeTypeToTerraform(ctx, eff.HeadNodeType)
		resp.Diagnostics.Append(headNodeDiags...)
		if !resp.Diagnostics.HasError() {
			config.HeadNode = headNodeObj
		}
	}

	config.WorkerNodes = types.ListNull(types.ObjectType{AttrTypes: workerNodeConfigAttrTypes()})
	if len(eff.WorkerNodeTypes) > 0 {
		workerNodesList, workerNodesDiags := apiWorkerNodeTypesToTerraform(ctx, eff.WorkerNodeTypes)
		resp.Diagnostics.Append(workerNodesDiags...)
		if !resp.Diagnostics.HasError() {
			config.WorkerNodes = workerNodesList
		}
	}

	tflog.Info(ctx, "Successfully retrieved compute config", map[string]any{
		"id":   configID,
		"name": config.Name.ValueString(),
	})

	// Set state
	resp.Diagnostics.Append(resp.State.Set(ctx, &config)...)
}

// searchComputeTemplatesPaged pages through POST /api/v2/compute_templates/search until every
// page is exhausted. This endpoint's pagination is split across two transports - the filter
// fields in basePayload are a JSON POST body (ComputeTemplateQuery), but count/paging_token are a
// FastAPI Depends(required_pagination_large) that reads them from the URL QUERY STRING, not the
// body (product compute_templates_router.py search_compute_templates and
// common_parameters.py required_pagination_large). Sending paging/paging_token in the body would
// get HTTP 200 back and silently paginate wrong (always page 1). PaginatedRequestWithBody keeps
// the split.
func searchComputeTemplatesPaged(
	ctx context.Context,
	client *Client,
	basePayload map[string]interface{},
	diags *diag.Diagnostics,
) ([]computeConfigSearchResult, error) {
	body, err := json.Marshal(basePayload)
	if err != nil {
		return nil, fmt.Errorf("failed to marshal request body: %w", err)
	}
	var total *int64
	results, err := PaginatedRequestWithBody(
		ctx, client, "POST", "/api/v2/compute_templates/search",
		url.Values{"count": []string{"100"}}, body,
		func(pageBody []byte) ([]computeConfigSearchResult, *string, error) {
			items, next, pageTotal, err := decodeComputeConfigSearchPage(pageBody)
			total = pageTotal
			return items, next, err
		},
	)
	if err != nil {
		return nil, err
	}
	if msg := computeSearchGapMessage(total, len(results)); msg != "" {
		tflog.Warn(ctx, msg)
		if diags != nil {
			diags.AddWarning("Compute Config Search Dropped Rows", msg)
		}
	}
	return results, nil
}

// computeSearchGapMessage describes the gap between metadata.total (the count across all pages)
// and the rows a search returned, or "" when there is none. The backend builds each row inside
// a suppress(Exception), so a compute config whose stored config no longer passes today's
// validation is counted in total but omitted from results (and a GET of it answers 500). A
// by-name lookup can then miss the newest version, versions comes back short, and a sweep skips
// the row. The gap is not the provider's to repair, so it is reported, not raised as an error.
func computeSearchGapMessage(total *int64, rows int) string {
	if total == nil || *total <= int64(rows) {
		return ""
	}
	return fmt.Sprintf("The Anyscale API counted %d matching compute config(s) but returned %d. "+
		"The backend omits a compute config it can no longer load, so a lookup may report it as "+
		"missing and a versions list may be short. Contact Anyscale support if this persists.",
		*total, rows)
}

// computeConfigSearchResult is the shape shared by both search call sites below.
type computeConfigSearchResult struct {
	ID        string  `json:"id"`
	Name      string  `json:"name"`
	CreatedAt string  `json:"created_at"`
	Anonymous bool    `json:"anonymous"`
	Version   float64 `json:"version"`
	// Config.CloudID is only used by the ambiguous-name-across-clouds check in
	// resolveComputeConfigImportID - every other caller of this struct
	// ignores it.
	Config struct {
		CloudID string `json:"cloud_id"`
	} `json:"config"`
}

// decodeComputeConfigSearchPage decodes one page of a compute_templates/search response. total
// is metadata.total, nil when the response omits it.
func decodeComputeConfigSearchPage(body []byte) (results []computeConfigSearchResult, next *string, total *int64, err error) {
	var resp struct {
		Results  []computeConfigSearchResult `json:"results"`
		Metadata struct {
			NextPagingToken *string `json:"next_paging_token"`
			Total           *int64  `json:"total"`
		} `json:"metadata"`
	}
	if err := json.Unmarshal(body, &resp); err != nil {
		return nil, nil, nil, err
	}
	return resp.Results, resp.Metadata.NextPagingToken, resp.Metadata.Total, nil
}

// findComputeConfigByName looks for a compute config with the given name using the search API,
// paging through every result (count is 100 per page, so a name with more than
// 100 versions/anonymous variants could otherwise miss the real newest match).
//
// Non-archived configs are preferred: api/v2 search filters by archive_status
// (ARCHIVED/NOT_ARCHIVED/ALL, backend/server/common/models/common_parameters.py ArchiveStatus),
// and an archived config is normally one that was destroyed. Only when no non-archived config
// matches does the lookup fall back to ALL, in which case every match is archived and archived
// is true so the caller can warn rather than silently resolve a destroyed config.
func (d *ComputeConfigDataSource) findComputeConfigByName(ctx context.Context, name string, cloudID string, diags *diag.Diagnostics) (string, bool, error) {
	configID, err := d.searchComputeConfigByName(ctx, name, cloudID, "NOT_ARCHIVED", diags)
	if err != nil || configID != "" {
		return configID, false, err
	}

	configID, err = d.searchComputeConfigByName(ctx, name, cloudID, "ALL", diags)
	if err != nil || configID == "" {
		return configID, false, err
	}
	return configID, true, nil
}

// searchComputeConfigByName runs one by-name search with the given archive_status and returns
// the most recently created match, or "" when nothing matches.
func (d *ComputeConfigDataSource) searchComputeConfigByName(ctx context.Context, name, cloudID, archiveStatus string, diags *diag.Diagnostics) (string, error) {
	searchPayload := map[string]interface{}{
		"name": map[string]string{
			"equals": name,
		},
		"include_anonymous": false,
		"archive_status":    archiveStatus,
	}

	// Add cloud_id filter if provided
	if cloudID != "" {
		searchPayload["cloud_id"] = cloudID
	}

	results, err := searchComputeTemplatesPaged(ctx, d.client, searchPayload, diags)
	if err != nil {
		return "", err
	}

	if len(results) == 0 {
		return "", nil // Not found
	}

	// The search API already exact-matches name server-side, so every result here is a
	// genuine match - pick the most recently created one on duplicates.
	matchedConfigID := PickMostRecentMatch(ctx, "compute config", name, results,
		func(cfg computeConfigSearchResult) bool { return true },
		func(cfg computeConfigSearchResult) string { return cfg.ID },
		func(cfg computeConfigSearchResult) string { return cfg.CreatedAt },
	)

	tflog.Info(ctx, "Found compute config by name", map[string]any{
		"name":           name,
		"config_id":      matchedConfigID,
		"archive_status": archiveStatus,
	})

	return matchedConfigID, nil
}

// fetchComputeConfigVersions retrieves all version numbers for the compute config with the
// given name in the given cloud.
//
// version: -2 is the documented "do not filter by version" sentinel; omitting version (or -1)
// returns only the latest version (backend/server/services/dao/compute_templates_dao_models.py,
// ComputeTemplateQuery.version). cloud_id scopes the search to one cloud: names are unique per
// cloud, not per organization (the backend numbers new versions by cloud+name), and the search
// filters by cloud only when cloud_id is set (compute_templates_dao.py
// _apply_filters_to_list_compute_template_query), so without it a same-named config in another
// cloud would contribute its version numbers here. archive_status ALL so an archived config -
// reachable by id or by the by-name fallback - still reports its own versions.
func (d *ComputeConfigDataSource) fetchComputeConfigVersions(ctx context.Context, name string, cloudID string, diags *diag.Diagnostics) ([]int64, error) {
	searchPayload := map[string]interface{}{
		"name": map[string]string{
			"equals": name,
		},
		"include_anonymous": false,
		"version":           -2,
		"archive_status":    "ALL",
	}
	if cloudID != "" {
		searchPayload["cloud_id"] = cloudID
	}

	results, err := searchComputeTemplatesPaged(ctx, d.client, searchPayload, diags)
	if err != nil {
		return nil, err
	}

	// Collect unique version numbers and sort them
	versionSet := make(map[int64]bool)
	for _, cfg := range results {
		versionSet[int64(cfg.Version)] = true
	}

	versions := make([]int64, 0, len(versionSet))
	for v := range versionSet {
		versions = append(versions, v)
	}

	sort.Slice(versions, func(i, j int) bool { return versions[i] < versions[j] })

	tflog.Debug(ctx, "Found compute config versions", map[string]any{
		"name":     name,
		"cloud_id": cloudID,
		"versions": versions,
	})

	return versions, nil
}
