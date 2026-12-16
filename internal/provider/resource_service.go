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
	"github.com/hashicorp/terraform-plugin-framework-validators/int64validator"
	"github.com/hashicorp/terraform-plugin-framework-validators/listvalidator"
	"github.com/hashicorp/terraform-plugin-framework-validators/resourcevalidator"
	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/booldefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/dynamicplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringdefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-log/tflog"
)

// Rollout strategies accepted by the backend's ApplyProductionServiceV2Model. MULTI_VERSION
// exists upstream but is out of scope for v1 of this resource, so it is deliberately not a
// valid value here.
const (
	serviceRolloutStrategyRollout = "ROLLOUT"
	serviceRolloutStrategyInPlace = "IN_PLACE"
)

// defaultServiceRolloutTimeout governs create, update and delete alike. Anyscale sets no
// deadline on an unconstrained rollout (services_v2_rollout_duration_threshold_sec is defined but
// never read), so this is the only limit; 60m matches the backend's in-place update bound.
const defaultServiceRolloutTimeout = 60 * time.Minute

// Ensure provider defined types fully satisfy framework interfaces.
var (
	_ resource.Resource                     = &ServiceResource{}
	_ resource.ResourceWithConfigure        = &ServiceResource{}
	_ resource.ResourceWithImportState      = &ServiceResource{}
	_ resource.ResourceWithModifyPlan       = &ServiceResource{}
	_ resource.ResourceWithUpgradeState     = &ServiceResource{}
	_ resource.ResourceWithValidateConfig   = &ServiceResource{}
	_ resource.ResourceWithConfigValidators = &ServiceResource{}
)

// NewServiceResource creates a new service resource.
func NewServiceResource() resource.Resource {
	return &ServiceResource{}
}

// ServiceResource defines the resource implementation.
type ServiceResource struct {
	client *Client
}

// ServiceResourceModel describes the resource data model.
type ServiceResourceModel struct {
	// Required inputs (build_id or image_uri, exactly one)
	Name                types.String  `tfsdk:"name"`
	RayServeConfig      types.Dynamic `tfsdk:"ray_serve_config"`
	BuildID             types.String  `tfsdk:"build_id"`
	ImageURI            types.String  `tfsdk:"image_uri"`
	RegistryLoginSecret types.String  `tfsdk:"registry_login_secret"`
	ComputeConfigID     types.String  `tfsdk:"compute_config_id"`

	// Optional service-level inputs
	Description types.String `tfsdk:"description"`
	ProjectID   types.String `tfsdk:"project_id"`
	Tags        types.Map    `tfsdk:"tags"`

	// Optional rollout inputs
	RolloutStrategy types.String   `tfsdk:"rollout_strategy"`
	MaxSurgePercent types.Int64    `tfsdk:"max_surge_percent"`
	CanaryPercent   types.Int64    `tfsdk:"canary_percent"`
	ConnectionIDs   types.List     `tfsdk:"connection_ids"`
	VersionName     types.String   `tfsdk:"version_name"`
	Timeouts        timeouts.Value `tfsdk:"timeouts"`

	// Stopped asks for the service to be terminated but kept (service_stopped.go).
	Stopped types.Bool `tfsdk:"stopped"`

	// Service config inputs, sent together as the apply body's `config` (serviceConfigFromModel).
	QueryAuthTokenEnabled types.Bool `tfsdk:"query_auth_token_enabled"`
	GRPCServiceNames      types.List `tfsdk:"grpc_service_names"`
	EnvVars               types.Map  `tfsdk:"env_vars"`

	// Per-version settings sent on every deploy and never read back (service_gcs_tracing.go).
	RayGCSExternalStorageConfig types.Object `tfsdk:"ray_gcs_external_storage_config"`
	TracingConfig               types.Object `tfsdk:"tracing_config"`
	TrafficPolicy               types.Object `tfsdk:"traffic_policy"`

	// Computed outputs. The four nested-object fields are typed as types.Object rather than the
	// concrete ServiceObservabilityURLsModel/ServiceVersionModel/ServiceStatusChecklistModel
	// structs the data sources use for the SAME shape: a plain Go
	// struct/pointer cannot represent Unknown, and on Create (and on Update/ModifyPlan before an
	// apply has run) these Computed-only nested objects are genuinely Unknown in the plan -
	// req.Plan.Get decoding them into a bare struct field crashes with "Value Conversion Error"
	// on every single create. types.Object/types.List natively hold Unknown/Null/Known, so decoding
	// works at every call site (Plan.Get, State.Get, State.Set) with no other change needed.
	// Converted to/from the reused ServiceObservabilityURLsModel/ServiceVersionModel/
	// ServiceStatusChecklistModel structs via the attr-type maps
	// below and populateServiceResourceModelComputed - the shared service_conversion.go mapping
	// helpers themselves are untouched.
	ID                       types.String `tfsdk:"id"`
	CloudID                  types.String `tfsdk:"cloud_id"`
	Hostname                 types.String `tfsdk:"hostname"`
	BaseURL                  types.String `tfsdk:"base_url"`
	CurrentState             types.String `tfsdk:"current_state"`
	GoalState                types.String `tfsdk:"goal_state"`
	CreatorID                types.String `tfsdk:"creator_id"`
	CreatedAt                types.String `tfsdk:"created_at"`
	EndedAt                  types.String `tfsdk:"ended_at"`
	IsMultiVersion           types.Bool   `tfsdk:"is_multi_version"`
	AutoRolloutEnabled       types.Bool   `tfsdk:"auto_rollout_enabled"`
	ErrorMessage             types.String `tfsdk:"error_message"`
	ServiceObservabilityURLs types.Object `tfsdk:"service_observability_urls"`
	PrimaryVersion           types.Object `tfsdk:"primary_version"`
	CanaryVersion            types.Object `tfsdk:"canary_version"`
	ServiceStatusChecklist   types.Object `tfsdk:"service_status_checklist"`
}

// Attr-type maps mirroring the wire shape of the nested Computed objects above -
// service_status_checklist_item's shape is shared by both the "shared" and "items" (within
// per_version) lists, matching serviceStatusChecklistItemResourceAttributes(). Kept in sync by
// hand with serviceVersionResourceAttributes()/serviceStatusChecklistItemResourceAttributes()
// (the schema.Attribute definitions) since attr.Type and schema.Attribute are different framework
// types with no automatic conversion between them.
//
// serviceObservabilityURLsAttrTypes and serviceVersionAttrTypes live in service_conversion.go
// instead of here - both are shared with the anyscale_service/anyscale_services data sources
// (one canonical definition each), unlike the two maps below, which only this resource needs.

var serviceStatusChecklistItemAttrTypes = map[string]attr.Type{
	"kind":        types.StringType,
	"label":       types.StringType,
	"state":       types.StringType,
	"message":     types.StringType,
	"version_id":  types.StringType,
	"observed_at": types.StringType,
}

var serviceVersionChecklistAttrTypes = map[string]attr.Type{
	"version_id": types.StringType,
	"items":      types.ListType{ElemType: types.ObjectType{AttrTypes: serviceStatusChecklistItemAttrTypes}},
}

var serviceStatusChecklistAttrTypes = map[string]attr.Type{
	"shared":      types.ListType{ElemType: types.ObjectType{AttrTypes: serviceStatusChecklistItemAttrTypes}},
	"per_version": types.ListType{ElemType: types.ObjectType{AttrTypes: serviceVersionChecklistAttrTypes}},
}

// Metadata returns the resource type name.
func (r *ServiceResource) Metadata(ctx context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_service"
}

// Schema defines the schema for the resource.
func (r *ServiceResource) Schema(ctx context.Context, req resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Version: 1,
		MarkdownDescription: `Deploys an Anyscale Service. With the default ` + "`ROLLOUT`" + ` strategy, changing an input that defines the deployed version rolls out a new version, and ` + "`terraform apply`" + ` waits until it serves all traffic. If Anyscale rolls the new version back, the apply fails and the change stays in the plan. See the [services guide](../guides/services.md) for rollouts, rolling back, stopping, query auth, and import.

~> **Note:** Every rollout sends the service's whole config, and Anyscale resets any setting it omits. Before managing a service deployed with the Anyscale CLI, read [Owning config for imported services](../guides/services.md#owning-config-for-imported-services).

~> **Note:** ` + "`terraform destroy`" + ` deletes the service permanently. To turn it off but keep its id and hostname, set ` + "`stopped = true`" + ` instead.`,

		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "The unique identifier of the service.",
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
				},
			},

			// ─── Required inputs ───
			"name": schema.StringAttribute{
				Required:            true,
				MarkdownDescription: "The name of the service. Unique only within `project_id`, not organization-wide. Changing it replaces the service.",
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.RequiresReplace(),
				},
			},
			"ray_serve_config": schema.DynamicAttribute{
				Required:            true,
				MarkdownDescription: "The Ray Serve application config, as a native HCL object. Changing it rolls out a new version. The live copy is `primary_version.ray_serve_config`; this attribute is overwritten from it only when the running version is not the one Terraform last deployed, or after import, so the next plan shows the difference. See [Out-of-band changes](../guides/services.md#out-of-band-changes).",
				PlanModifiers: []planmodifier.Dynamic{
					dynamicplanmodifier.UseStateForUnknown(),
				},
			},
			"build_id": schema.StringAttribute{
				Optional:            true,
				Computed:            true,
				MarkdownDescription: "The ID of the container image build this service runs, e.g. from `anyscale_container_image_build` or `anyscale_container_image_registry`. Set this or `image_uri`; with `image_uri`, it is the build that URI resolved to. Changing it rolls out a new version; it is not a replace.",
			},
			"image_uri": schema.StringAttribute{
				Optional:            true,
				MarkdownDescription: "Container image to run: `anyscale/ray:<tag>`, `anyscale/image/<name>:<revision>`, or a registry URI; set this or `build_id`. Resolved to a build at apply time and recorded in `build_id`; each plan checks the build still matches. Needs permission to create images, even for base images. For an image `anyscale_container_image_registry` manages, use its `build_id`: a registry URI here registers a separate copy.",
			},
			"registry_login_secret": schema.StringAttribute{
				Optional:            true,
				Sensitive:           true,
				MarkdownDescription: "Name of the secret holding credentials for the private registry in `image_uri`. Requires `image_uri`.",
				Validators: []validator.String{
					stringvalidator.AlsoRequires(path.MatchRoot("image_uri")),
				},
			},
			"compute_config_id": schema.StringAttribute{
				Required: true,
				MarkdownDescription: "The ID of the compute config this service uses: `anyscale_compute_config`'s `config_id` output, not its `id` (the name). A value without the `cpt_` prefix is rejected before the service deploys. " +
					"Determines the cloud, so there is no `cloud_id` argument. Changing it rolls out a new service version, not a replace. See `project_id` for the cloud-mismatch check.",
				Validators: []validator.String{
					computeConfigIDValidator{},
				},
			},

			// ─── Optional service-level inputs ───
			"description": schema.StringAttribute{
				Optional:            true,
				MarkdownDescription: "Description of the service. Null if not set. Changing it rolls out a new version under `ROLLOUT` and is rejected at plan time under `IN_PLACE`.",
			},
			"project_id": schema.StringAttribute{
				Optional:            true,
				Computed:            true,
				MarkdownDescription: "The ID of the project this service starts clusters in. If unset, your organization's default project for the compute config's cloud is used and recorded here. Changing it replaces the service. Its cloud must match `compute_config_id`'s, which plan checks; to move to a compute config on another cloud, change `project_id` in the same apply.",
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
					stringplanmodifier.RequiresReplace(),
				},
			},
			"tags": schema.MapAttribute{
				ElementType:         types.StringType,
				Optional:            true,
				MarkdownDescription: "Tags to associate with the service. Terraform reads them back from Anyscale, and a key removed from this map is deleted from the service.",
			},

			// ─── Optional rollout inputs ───
			"rollout_strategy": schema.StringAttribute{
				Optional:            true,
				Computed:            true,
				Default:             stringdefault.StaticString(serviceRolloutStrategyRollout),
				MarkdownDescription: "`ROLLOUT` (default) starts a new cluster and shifts traffic to it. `IN_PLACE` upgrades the existing cluster, which is faster but allows changing only `ray_serve_config`; plan rejects any other change that rolls out. A change takes effect on the next rollout, and the first deploy always uses `ROLLOUT`. Drift is not detected. See [Rollout strategy](../guides/services.md#rollout-strategy).",
				Validators: []validator.String{
					stringvalidator.OneOf(serviceRolloutStrategyRollout, serviceRolloutStrategyInPlace),
				},
			},
			"max_surge_percent": schema.Int64Attribute{
				Optional:            true,
				MarkdownDescription: "Extra capacity, 0-100 percent, to allocate during a rollout. It paces the rollout but does not hold it. Requires resource-constrained upgrades, which Anyscale support enables per cloud; without them, every rollout after create fails with a 400. Drift is not detected; a change takes effect on the next rollout.",
				Validators: []validator.Int64{
					int64validator.Between(0, 100),
				},
			},
			"canary_percent": schema.Int64Attribute{
				Optional:            true,
				MarkdownDescription: "Traffic share, 0-100 percent, for a new version while it rolls out. When set, a deploy holds the new version at this share, and changing it shifts traffic. Remove it to finish the rollout; `100` also finishes it where Anyscale completes manual rollouts. No effect on create or restart. See [Canary rollouts](../guides/services.md#canary-rollouts).",
				Validators: []validator.Int64{
					int64validator.Between(0, 100),
				},
			},
			"connection_ids": schema.ListAttribute{
				ElementType:         types.StringType,
				Optional:            true,
				MarkdownDescription: "Connection IDs for the new service version. Null (the default) keeps the attached connections, federated connection configs included; a list replaces all of them, and `[]` removes them all. Terraform does not read them back, so null keeps meaning \"leave them alone\". `primary_version.connection_ids` omits federated configs, which this provider cannot re-attach: leave this null if the service has them. Changing it rolls out a new version, which `IN_PLACE` rejects.",
			},

			"version_name": schema.StringAttribute{
				Optional:            true,
				Computed:            true,
				MarkdownDescription: "Name of the version a rollout creates. If unset, Anyscale generates one and it is recorded here. Changing it rolls out a new version. A name can be used once per service, including by failed or rolled-back versions, so a value set here must change with every rollout. See [Version names](../guides/services.md#version-names).",
				Validators: []validator.String{
					stringvalidator.LengthAtLeast(1),
				},
			},
			"stopped": schema.BoolAttribute{
				Optional:            true,
				Computed:            true,
				Default:             booldefault.StaticBool(false),
				MarkdownDescription: "Set `true` to terminate the service but keep its id and hostname; `false` (the default) restarts it under the same id as a new version. Terraform reads it from the service's goal state, so a service terminated outside Terraform, or by Anyscale after its cluster failed, plans a restart. Cannot be `true` on create. While `true`, inputs that define the deployed version cannot change. See [Stopping and restarting](../guides/services.md#stopping-and-restarting).",
			},
			"query_auth_token_enabled": schema.BoolAttribute{
				Optional:            true,
				Computed:            true,
				Default:             booldefault.StaticBool(true),
				MarkdownDescription: "Whether requests to the service must carry a bearer token. Defaults to `true`. Changing it rolls out a new version that issues a new token or clears it; read the token with the `anyscale_service_credentials` ephemeral resource.",
			},

			"grpc_service_names": schema.ListAttribute{
				ElementType:         types.StringType,
				Optional:            true,
				MarkdownDescription: "gRPC service names the load balancer routes to the service, by path prefix `/<name>`. Null or empty disables gRPC routing. At most one name while `query_auth_token_enabled` is `true`, two otherwise. Set Ray Serve's side in `ray_serve_config`'s `grpc_options`. Terraform does not read it back: the API does not return it. Changing it rolls out a new version.",
				Validators: []validator.List{
					listvalidator.ValueStringsAre(stringvalidator.LengthAtLeast(1)),
				},
			},

			"env_vars": schema.MapAttribute{
				ElementType:         types.StringType,
				Optional:            true,
				MarkdownDescription: "Environment variables Anyscale sets for Ray on the service's cluster nodes. Unlike the Anyscale CLI, this does not also copy them into each application's `runtime_env`; set those in `ray_serve_config`. Terraform does not read it back: the API does not return it. Changing it rolls out a new version.",
			},
			"ray_gcs_external_storage_config": serviceRayGCSSchemaAttribute(),
			"tracing_config":                  serviceTracingSchemaAttribute(),
			"traffic_policy":                  serviceTrafficPolicySchemaAttribute(),

			// ─── Computed outputs (reused from the anyscale_service data source's model - see
			// service_conversion.go and populateServiceResourceModelComputed below) ───
			"cloud_id": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "The ID of the cloud this service runs in, derived from `compute_config_id`.",
			},
			"hostname": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "The hostname of the service.",
			},
			"base_url": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "The base URL of this service.",
			},
			"current_state": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "The current state of this service (e.g. `RUNNING`, `UNHEALTHY`, `TERMINATED`).",
			},
			"goal_state": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "The goal state of this service: `RUNNING`, or `TERMINATED` while it is stopped (see `stopped`).",
			},
			"creator_id": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "The ID of the user who created the service.",
			},
			"created_at": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "Timestamp when the service was created.",
			},
			"ended_at": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "Timestamp when the service was terminated. Null while the service is active.",
			},
			"is_multi_version": schema.BoolAttribute{
				Computed:            true,
				MarkdownDescription: "Whether this service has several active versions with no single canary. Always `false` for a service this resource manages.",
			},
			"auto_rollout_enabled": schema.BoolAttribute{
				Computed:            true,
				MarkdownDescription: "Whether this service uses automatic rollout.",
			},
			"error_message": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "Error message from processing the most recent API request against this service, if any. Null otherwise.",
			},
			"service_observability_urls": schema.SingleNestedAttribute{
				Computed:            true,
				MarkdownDescription: "Dashboard URLs for this service. Null until the service finishes its first reconcile; once present, each URL is null if Anyscale has none to report yet.",
				Attributes: map[string]schema.Attribute{
					"service_dashboard_url": schema.StringAttribute{
						Computed:            true,
						MarkdownDescription: "URL to a dashboard with graphs about the entire service.",
					},
					"service_dashboard_embedding_url": schema.StringAttribute{
						Computed:            true,
						MarkdownDescription: "Embeddable variant of `service_dashboard_url`.",
					},
					"serve_deployment_dashboard_url": schema.StringAttribute{
						Computed:            true,
						MarkdownDescription: "URL to a dashboard with graphs about a single deployment or replica of the service.",
					},
					"serve_deployment_dashboard_embedding_url": schema.StringAttribute{
						Computed:            true,
						MarkdownDescription: "Embeddable variant of `serve_deployment_dashboard_url`.",
					},
				},
			},
			"primary_version": schema.SingleNestedAttribute{
				Computed:            true,
				MarkdownDescription: "The version serving traffic, as last read from Anyscale. Its `ray_serve_config` and `connection_ids` are the live values; compare them with this resource's inputs to spot drift. Null until Anyscale reports it.",
				Attributes:          serviceVersionResourceAttributes(),
			},
			"canary_version": schema.SingleNestedAttribute{
				Computed:            true,
				MarkdownDescription: "The version an in-progress rollout is moving traffic to. Null once the rollout finishes, so use it for monitoring, not as an input to other resources.",
				Attributes:          serviceVersionResourceAttributes(),
			},
			"service_status_checklist": schema.SingleNestedAttribute{
				Computed:            true,
				MarkdownDescription: "Per-component status from Anyscale's most recent check. Null for a terminated service and briefly after a new one is created.",
				Attributes: map[string]schema.Attribute{
					"shared": schema.ListNestedAttribute{
						Computed:            true,
						MarkdownDescription: "Components shared across all versions (load balancer, listener rule, DNS, TLS certificate). Empty (not null) if none.",
						NestedObject: schema.NestedAttributeObject{
							Attributes: serviceStatusChecklistItemResourceAttributes(),
						},
					},
					"per_version": schema.ListNestedAttribute{
						Computed:            true,
						MarkdownDescription: "Per-version components (cluster, application, target group), one entry per active service version. Empty (not null) if none.",
						NestedObject: schema.NestedAttributeObject{
							Attributes: map[string]schema.Attribute{
								"version_id": schema.StringAttribute{
									Computed:            true,
									MarkdownDescription: "The service version these checklist items belong to.",
								},
								"items": schema.ListNestedAttribute{
									Computed:            true,
									MarkdownDescription: "Per-component statuses for this version. Empty (not null) if none.",
									NestedObject: schema.NestedAttributeObject{
										Attributes: serviceStatusChecklistItemResourceAttributes(),
									},
								},
							},
						},
					},
				},
			},
		},
		Blocks: map[string]schema.Block{
			"timeouts": timeouts.Block(ctx, timeouts.Opts{
				Create:            true,
				Update:            true,
				Delete:            true,
				CreateDescription: "How long to wait for the first deploy to reach `RUNNING`, e.g. `45m` or `2h`. Defaults to `60m`. See [Timeouts](../guides/services.md#timeouts).",
				UpdateDescription: "How long to wait for a rollout, restart, or stop. Defaults to `60m`. A rollout still running at the timeout continues, and the next plan records its result.",
				DeleteDescription: "Maximum time to wait for termination before deleting. Defaults to `60m`.",
			}),
		},
	}
}

// serviceVersionResourceAttributes returns the resource-schema equivalent of
// schema_shared_attributes.go's serviceVersionAttributes(). Framework resource and data source
// schema attributes are distinct Go types (resource/schema.Attribute vs
// datasource/schema.Attribute), so the data sources' map cannot be reused directly here even
// though every field/description is identical - kept byte-for-byte in sync with that function
// by hand since there is no framework-level sharing mechanism across the two schema packages.
// Returns a fresh map on every call for the same reason serviceVersionAttributes does (primary_
// version and canary_version each need their own independent map value).
func serviceVersionResourceAttributes() map[string]schema.Attribute {
	return map[string]schema.Attribute{
		"id": schema.StringAttribute{
			Computed:            true,
			MarkdownDescription: "The unique identifier of this service version.",
		},
		"created_at": schema.StringAttribute{
			Computed:            true,
			MarkdownDescription: "Timestamp when this version was created.",
		},
		"version": schema.StringAttribute{
			Computed:            true,
			MarkdownDescription: "The version string identifier for this version.",
		},
		"current_state": schema.StringAttribute{
			Computed:            true,
			MarkdownDescription: "The current state of this service version (e.g. `RUNNING`, `STARTING`, `UNHEALTHY`).",
		},
		"weight": schema.Int64Attribute{
			Computed:            true,
			MarkdownDescription: "The configured traffic weight currently stored for this version, 0-100. During rollouts this may be an intermediate desired load-balancer weight rather than the live figure - see `current_weight`.",
		},
		"current_weight": schema.Int64Attribute{
			Computed:            true,
			MarkdownDescription: "The current percentage of live traffic observed for this version, 0-100. Null if not currently observed.",
		},
		"target_weight": schema.Int64Attribute{
			Computed:            true,
			MarkdownDescription: "The intended final traffic weight for this version, 0-100, when known. Null otherwise.",
		},
		"build_id": schema.StringAttribute{
			Computed:            true,
			MarkdownDescription: "The ID of the cluster environment build (container image) this version runs.",
		},
		"compute_config_id": schema.StringAttribute{
			Computed:            true,
			MarkdownDescription: "The ID of the compute configuration this version uses.",
		},
		"production_job_ids": schema.ListAttribute{
			ElementType:         types.StringType,
			Computed:            true,
			MarkdownDescription: "The production job IDs associated with this service version. Empty (not null) if none.",
		},
		"connection_ids": schema.ListAttribute{
			ElementType:         types.StringType,
			Computed:            true,
			MarkdownDescription: "The connection IDs associated with this service version. Null if the API does not report connections for this version.",
		},
		"ray_serve_config": schema.StringAttribute{
			Computed:            true,
			MarkdownDescription: "The Ray Serve config for this version, as a JSON string. Use `jsondecode()` to read its fields.",
		},
	}
}

// serviceStatusChecklistItemResourceAttributes is the resource-schema equivalent of
// schema_shared_attributes.go's serviceStatusChecklistItemAttributes() - see
// serviceVersionResourceAttributes' doc comment for why this cannot be shared directly.
func serviceStatusChecklistItemResourceAttributes() map[string]schema.Attribute {
	return map[string]schema.Attribute{
		"kind": schema.StringAttribute{
			Computed:            true,
			MarkdownDescription: "The kind of resource this checklist row represents (e.g. `SERVICE`, `SERVICE_VERSION`, `LOAD_BALANCER`).",
		},
		"label": schema.StringAttribute{
			Computed:            true,
			MarkdownDescription: "User-facing label for this resource (e.g. `Cluster`, `Load Balancer`).",
		},
		"state": schema.StringAttribute{
			Computed:            true,
			MarkdownDescription: "The state of this resource (e.g. `RUNNING`, `UNHEALTHY`, `STARTING`).",
		},
		"message": schema.StringAttribute{
			Computed:            true,
			MarkdownDescription: "Reconciler-provided message describing the current state. Empty string, not null, when Anyscale has no message to report.",
		},
		"version_id": schema.StringAttribute{
			Computed:            true,
			MarkdownDescription: "The service version this item belongs to. Null for items shared across versions (e.g. cloud networking).",
		},
		"observed_at": schema.StringAttribute{
			Computed:            true,
			MarkdownDescription: "When this row's state was last observed by the cluster manager. Null when the snapshot is missing a timestamp (older event).",
		},
	}
}

// Configure adds the provider configured client to the resource.
func (r *ServiceResource) Configure(ctx context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	if client, ok := clientFromProviderData(req.ProviderData, "Unexpected Resource Configure Type", &resp.Diagnostics); ok {
		r.client = client
	}
}

// ConfigValidators requires exactly one image source. Config-level, so a build_id that state
// recorded from image_uri does not count.
func (r *ServiceResource) ConfigValidators(context.Context) []resource.ConfigValidator {
	return []resource.ConfigValidator{
		resourcevalidator.ExactlyOneOf(path.MatchRoot("build_id"), path.MatchRoot("image_uri")),
	}
}

// ValidateConfig rejects more gRPC service names than the backend accepts for the configured
// bearer-auth setting, which it would otherwise reject only at apply.
func (r *ServiceResource) ValidateConfig(ctx context.Context, req resource.ValidateConfigRequest, resp *resource.ValidateConfigResponse) {
	validateServiceCanaryPercentStrategy(ctx, req.Config, &resp.Diagnostics)

	var names types.List
	var auth types.Bool
	resp.Diagnostics.Append(req.Config.GetAttribute(ctx, path.Root("grpc_service_names"), &names)...)
	resp.Diagnostics.Append(req.Config.GetAttribute(ctx, path.Root("query_auth_token_enabled"), &auth)...)
	if resp.Diagnostics.HasError() || names.IsNull() || names.IsUnknown() || auth.IsUnknown() {
		return
	}
	bearer := auth.IsNull() || auth.ValueBool()
	if limit := serviceMaxGRPCServiceNames(bearer); len(names.Elements()) > limit {
		resp.Diagnostics.AddAttributeError(path.Root("grpc_service_names"), "Too Many gRPC Service Names",
			fmt.Sprintf("Anyscale accepts at most %d gRPC service name(s) when query_auth_token_enabled is %t; got %d. "+
				"Each name is a path condition on the service's load balancer rule, which has a fixed condition limit.",
				limit, bearer, len(names.Elements())))
	}
}

// validateServiceCanaryPercentStrategy rejects canary_percent with rollout_strategy IN_PLACE: an
// in-place upgrade has no second version to split traffic with, and Anyscale rejects the pair.
func validateServiceCanaryPercentStrategy(ctx context.Context, config tfsdk.Config, diags *diag.Diagnostics) {
	var canary types.Int64
	var strategy types.String
	diags.Append(config.GetAttribute(ctx, path.Root("canary_percent"), &canary)...)
	diags.Append(config.GetAttribute(ctx, path.Root("rollout_strategy"), &strategy)...)
	if diags.HasError() || canary.IsNull() || canary.IsUnknown() || strategy.ValueString() != serviceRolloutStrategyInPlace {
		return
	}
	diags.AddAttributeError(path.Root("canary_percent"), "canary_percent Requires ROLLOUT",
		"canary_percent holds a new version beside the current one, which rollout_strategy = \"IN_PLACE\" never creates. "+
			"Remove canary_percent, or use rollout_strategy = \"ROLLOUT\" (the default).")
}

// ModifyPlan enforces the backend's IN_PLACE invariant at plan time rather than letting a
// PUT /apply 422 (traced: services_dao.upgrade_service_in_place hash-compares the whole version
// config excluding ray_serve_config) opaquely surface during apply. Only relevant to Update -
// Create has no prior state to compare against, and Destroy has no planned new state.
func (r *ServiceResource) ModifyPlan(ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse) {
	if req.Plan.Raw.IsNull() {
		return // destroy
	}

	var plan ServiceResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}

	if req.State.Raw.IsNull() {
		// Create: nothing to diff against, so always attempt the cloud-match check (the
		// IN_PLACE invariant below is inherently update-only and simply doesn't apply here).
		if plan.Stopped.ValueBool() {
			addServiceCreateStoppedError(&resp.Diagnostics)
			return
		}
		if detail, mismatch := r.projectComputeConfigCloudMismatch(ctx, &plan); mismatch {
			addServiceCloudMatchWarning(&resp.Diagnostics, detail)
		}
		return
	}

	var state ServiceResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	// Only worth 2 extra API calls when one of the two ids is actually changing - an unrelated
	// plan (e.g. only ray_serve_config changed) gets neither the cost nor the check, since the
	// combination already passed this same check whenever it was last set.
	if !plan.ProjectID.Equal(state.ProjectID) || !plan.ComputeConfigID.Equal(state.ComputeConfigID) {
		if detail, mismatch := r.projectComputeConfigCloudMismatch(ctx, &plan); mismatch {
			addServiceCloudMatchWarning(&resp.Diagnostics, detail)
		}
	}

	if r.planServiceBuildID(ctx, req.Config, &plan, &state) {
		resp.Diagnostics.Append(resp.Plan.SetAttribute(ctx, path.Root("build_id"), plan.BuildID)...)
		if plan.BuildID.IsUnknown() {
			// When build_id is the only difference (image drift), the framework has not marked
			// anything else unknown, and the rollout changes the service's state attributes.
			markServiceRolloutAttributesUnknown(ctx, resp)
		}
	}

	restart := serviceRestartRequired(&plan, &state)
	planServiceVersionName(ctx, req.Config, &plan, &state, restart, resp)
	rejectServiceVersionNameWhileHeld(&plan, &state, restart, &resp.Diagnostics)
	if !restart && serviceCanaryHeld(&state) && serviceDeployFieldsChanged(&plan, &state) {
		if tracking, _ := getServiceVersionTracking(ctx, req.Private); serviceHeldCanaryID(&state, tracking) != "" {
			resp.Diagnostics.AddWarning("Held Canary Will Be Rolled Back",
				fmt.Sprintf("This plan deploys new config while canary version %q is held, so apply rolls that canary back first "+
					"and then deploys the new config.", state.VersionName.ValueString()))
		}
	}

	if restart {
		// The restart is always a standard deploy (see Update), so the IN_PLACE invariant below
		// does not apply to it. stopped differs from state (Read refreshes it from goal_state),
		// so the framework has already marked the service-state attributes unknown.
		return
	}

	if plan.Stopped.ValueBool() {
		// Stopping or staying stopped deploys nothing, so it covers every deploy field and
		// subsumes the IN_PLACE check below.
		if changed := serviceDeployFieldChanges(&plan, &state); len(changed) > 0 {
			addServiceStoppedFieldsError(&resp.Diagnostics, changed, serviceIsTerminated(state.GoalState))
		}
		return
	}

	if plan.RolloutStrategy.ValueString() != serviceRolloutStrategyInPlace {
		return
	}

	changed := serviceInPlaceFrozenChanges(&plan, &state)
	if len(changed) > 0 {
		AddConfigError(&resp.Diagnostics, "Invalid Change Under IN_PLACE Rollout Strategy",
			fmt.Sprintf(
				"rollout_strategy = \"IN_PLACE\" permits changing only ray_serve_config. The following attribute(s) changed: %s. "+
					"Anyscale refuses such an in-place upgrade (\"non-ray-serve config has been altered\"), or ignores the change, as it does for traffic_policy. "+
					"Use rollout_strategy = \"ROLLOUT\" (the default) to change them, or revert this change.",
				strings.Join(changed, ", "),
			))
	}
}

// serviceCanaryHeld reports whether the service in state has a canary held at a manual traffic
// share: a canary version is present and Anyscale is not rolling it out automatically.
func serviceCanaryHeld(state *ServiceResourceModel) bool {
	return !state.CanaryVersion.IsNull() && !state.CanaryVersion.IsUnknown() &&
		!state.AutoRolloutEnabled.IsNull() && !state.AutoRolloutEnabled.ValueBool()
}

// rejectServiceVersionNameWhileHeld rejects renaming the held canary. With the deploy fields
// unchanged the next apply only re-sends the held version, and Anyscale keeps that version's name
// whatever is sent, so the new name would be recorded without ever being applied.
func rejectServiceVersionNameWhileHeld(plan, state *ServiceResourceModel, restart bool, diags *diag.Diagnostics) {
	if restart || !serviceCanaryHeld(state) || plan.VersionName.IsUnknown() || plan.VersionName.Equal(state.VersionName) {
		return
	}
	nameOnly := *plan
	nameOnly.VersionName = state.VersionName
	if serviceDeployFieldsChanged(&nameOnly, state) {
		return // a new deploy replaces the held canary, so its name is applied
	}
	diags.AddAttributeError(path.Root("version_name"), "Cannot Rename a Held Canary",
		fmt.Sprintf("version_name cannot change while a canary is held (current name %q): Anyscale keeps the held version's name. "+
			"Finish the rollout first, or change it together with a deploy field such as ray_serve_config.", state.VersionName.ValueString()))
}

// planServiceBuildID plans build_id when image_uri sources it, and reports whether it set
// plan.BuildID. A plain modifier cannot: Read refreshes build_id from the live primary version, so
// an out-of-band deploy moves build_id while image_uri stays put. The planned value is the current
// build when that build still is the image (no resolve, no rollout), and unknown otherwise, which
// makes apply resolve image_uri and roll out only if the result differs.
func (r *ServiceResource) planServiceBuildID(ctx context.Context, config tfsdk.Config, plan, state *ServiceResourceModel) bool {
	var configBuildID types.String
	if diags := config.GetAttribute(ctx, path.Root("build_id"), &configBuildID); diags.HasError() ||
		!configBuildID.IsNull() || plan.ImageURI.IsNull() {
		return false
	}
	if plan.ImageURI.IsUnknown() || plan.RegistryLoginSecret.IsUnknown() || state.BuildID.ValueString() == "" {
		plan.BuildID = types.StringUnknown()
		return true
	}
	satisfied, ok := serviceBuildSatisfiesImage(ctx, r.client, state.BuildID.ValueString(),
		plan.ImageURI.ValueString(), plan.RegistryLoginSecret)
	if !ok {
		// Best effort: an unreadable build keeps the current one unless the image inputs changed.
		satisfied = plan.ImageURI.Equal(state.ImageURI) && plan.RegistryLoginSecret.Equal(state.RegistryLoginSecret)
	}
	if satisfied {
		plan.BuildID = state.BuildID
	} else {
		plan.BuildID = types.StringUnknown()
	}
	return true
}

// planServiceVersionName plans version_name, which must be settled after build_id because it
// depends on whether the plan deploys. Unset in config, it keeps the current name unless a version
// is rolled out, when the backend generates one (unknown). The framework marks it unknown on any
// change, so a tags-only plan must restore it here. Set in config, it must differ from the
// current name whenever a version is rolled out: the backend rejects a name the service has used.
// IN_PLACE keeps the primary's name, so there it changes only through the frozen-set check.
func planServiceVersionName(ctx context.Context, config tfsdk.Config, plan, state *ServiceResourceModel, restart bool, resp *resource.ModifyPlanResponse) {
	var configured types.String
	if diags := config.GetAttribute(ctx, path.Root("version_name"), &configured); diags.HasError() || configured.IsUnknown() {
		return
	}
	inPlace := !restart && plan.RolloutStrategy.ValueString() == serviceRolloutStrategyInPlace
	if configured.IsNull() {
		plan.VersionName = state.VersionName
		if !inPlace && (restart || serviceDeployFieldsChanged(plan, state)) {
			plan.VersionName = types.StringUnknown()
		}
		resp.Diagnostics.Append(resp.Plan.SetAttribute(ctx, path.Root("version_name"), plan.VersionName)...)
		return
	}
	if !inPlace && configured.Equal(state.VersionName) && (restart || serviceDeployFieldsChanged(plan, state)) {
		resp.Diagnostics.AddAttributeError(path.Root("version_name"), "Version Name Must Change",
			fmt.Sprintf("version_name %q is already the current version, and this plan rolls out a new one. A rollout "+
				"needs a new name: change version_name, or remove it to let Anyscale generate one.", configured.ValueString()))
	}
}

// resolvePlannedServiceBuild resolves image_uri into plan.BuildID when the plan left it unknown.
func (r *ServiceResource) resolvePlannedServiceBuild(ctx context.Context, plan *ServiceResourceModel, diags *diag.Diagnostics) bool {
	if !plan.BuildID.IsUnknown() {
		return true
	}
	buildID, err := resolveServiceImageBuild(ctx, r.client, plan.ImageURI.ValueString(), plan.RegistryLoginSecret,
		plan.ComputeConfigID.ValueString())
	if err != nil {
		summary := "Failed to Resolve image_uri"
		var archived *archivedImageURIError
		if errors.As(err, &archived) {
			summary = "image_uri Blocked by an Archived Image"
		}
		diags.AddAttributeError(path.Root("image_uri"), summary, err.Error())
		return false
	}
	plan.BuildID = types.StringValue(buildID)
	return true
}

// markServiceRolloutAttributesUnknown marks unknown the Computed service-state attributes a
// rollout or restart changes. The framework does so itself only when config differs from state;
// a deploy that ModifyPlan forces on an otherwise unchanged plan must do it here, or apply fails
// with "produced an unexpected new value".
func markServiceRolloutAttributesUnknown(ctx context.Context, resp *resource.ModifyPlanResponse) {
	unknowns := map[string]attr.Value{
		"current_state":            types.StringUnknown(),
		"goal_state":               types.StringUnknown(),
		"ended_at":                 types.StringUnknown(),
		"error_message":            types.StringUnknown(),
		"primary_version":          types.ObjectUnknown(serviceVersionAttrTypes),
		"canary_version":           types.ObjectUnknown(serviceVersionAttrTypes),
		"service_status_checklist": types.ObjectUnknown(serviceStatusChecklistAttrTypes),
	}
	for name, v := range unknowns {
		resp.Diagnostics.Append(resp.Plan.SetAttribute(ctx, path.Root(name), v)...)
	}
}

// validateProjectComputeConfigCloudMatch guards a real, confirmed footgun: the backend's
// cluster-creation check (check_cloud_id_of_project_and_cluster_match) flatly rejects a service's
// cluster whenever project_id's own home cloud doesn't match compute_config_id's cloud - a plain
// DB comparison with no regard for identity or permissions. Left unguarded, this surfaces only as
// an opaque runtime failure: the service reaches UNHEALTHY with a generic, misleadingly
// identity-flavored 403 ("user removed from organization") that is actually a catch-all for any
// bare 403 from that check, not a real diagnosis. Confirmed against a real backend: a
// mismatched project 403'd every time, while the identical shape against a correctly-scoped
// project reached RUNNING.
//
// Can only run when BOTH ids are already known: project_id is Optional+Computed (Unknown at plan
// when omitted, until Create resolves the backend's default project), and compute_config_id,
// though Required, can still be Unknown when it references another resource's own computed
// output (e.g. anyscale_compute_config.x.id). In either case this validator silently skips -
// the same opaque runtime failure as today, not a regression, just not yet closable at plan time
// for those specific shapes.
// projectComputeConfigCloudMismatch reports the cloud-match detail when the
// planned compute_config_id and project_id belong to different clouds, and
// whether the check determined an answer at all. Unreadable ids fail open:
// a real problem with either id still surfaces from Create/Update.
func (r *ServiceResource) projectComputeConfigCloudMismatch(ctx context.Context, plan *ServiceResourceModel) (detail string, determined bool) {
	if plan.ProjectID.IsNull() || plan.ProjectID.IsUnknown() ||
		plan.ComputeConfigID.IsNull() || plan.ComputeConfigID.IsUnknown() {
		return "", false
	}

	computeConfigID := plan.ComputeConfigID.ValueString()
	computeConfigResp, err := DoRequestAndParse[computeTemplateResponse](
		ctx, r.client, "GET", fmt.Sprintf("/api/v2/compute_templates/%s", computeConfigID), nil, http.StatusOK,
	)
	if err != nil {
		// Best-effort early warning, not the source of truth - a real problem with this id
		// (typo, deleted config) still surfaces clearly from Create/Update with full context.
		// Warn rather than stay fully silent, so a systematic failure here (endpoint moved,
		// perms) is diagnosable via TF_LOG instead of invisibly disabling the guard.
		tflog.Warn(ctx, "Could not fetch compute config for plan-time cloud-match check, skipping", map[string]any{
			"compute_config_id": computeConfigID, "error": err.Error(),
		})
		return
	}
	computeConfigCloudID := computeConfigResp.Result.Config.CloudID

	projectID := plan.ProjectID.ValueString()
	projectResp, err := DoRequestAndParse[ProjectResponse](
		ctx, r.client, "GET", fmt.Sprintf("/api/v2/projects/%s", projectID), nil, http.StatusOK,
	)
	if err != nil {
		tflog.Warn(ctx, "Could not fetch project for plan-time cloud-match check, skipping", map[string]any{
			"project_id": projectID, "error": err.Error(),
		})
		return "", false
	}
	// ParentCloudID is genuinely nullable server-side - a project with no cloud
	// association has nothing to compare against, so skip rather than treat nil as a mismatch.
	if projectResp.Result.ParentCloudID == nil || *projectResp.Result.ParentCloudID == "" {
		return "", false
	}
	projectCloudID := *projectResp.Result.ParentCloudID

	if computeConfigCloudID == "" || computeConfigCloudID == projectCloudID {
		return "", false
	}

	return fmt.Sprintf(
		"compute_config_id %q targets cloud %q, but project_id %q belongs to cloud %q. "+
			"A service's cluster can only be created in a project whose own cloud matches the compute config's "+
			"cloud - the backend rejects this combination with an opaque failure at apply time (the service "+
			"reaches UNHEALTHY with a misleading, identity-flavored error) rather than a clear message. "+
			"Point project_id at a project on cloud %[2]s, or use a compute_config_id on cloud %[4]s.",
		computeConfigID, computeConfigCloudID, projectID, projectCloudID,
	), true
}

// addServiceCloudMatchWarning reports the mismatch at plan: a forecast of the
// apply's refusal, never a reason the plan cannot exist - erroring here also
// blocked 'terraform destroy', which plans the configuration first in a pass
// indistinguishable from an ordinary plan. The apply itself refuses with the
// same text (addServiceCloudMatchError).
func addServiceCloudMatchWarning(diags *diag.Diagnostics, detail string) {
	diags.AddAttributeWarning(
		path.Root("project_id"),
		"Project/Compute Config Cloud Mismatch",
		"If applied, this change fails. "+detail+
			"\n\nA terraform destroy also plans the configuration first and may show this warning; the destroy itself is not affected.",
	)
}

// addServiceCloudMatchError is the apply-side refusal: the backend fails a
// mismatched pair opaquely, so the provider refuses here, before any write,
// with the clear message the plan-time forecast already showed.
func addServiceCloudMatchError(diags *diag.Diagnostics, detail string) {
	diags.AddAttributeError(
		path.Root("project_id"),
		"Project/Compute Config Cloud Mismatch",
		detail,
	)
}

// checkServiceCloudMatchAtApply fails an apply whose project_id and
// compute_config_id belong to different clouds, before any write: the
// roles write would otherwise fail opaque and late.
func (r *ServiceResource) checkServiceCloudMatchAtApply(ctx context.Context, plan *ServiceResourceModel, diags *diag.Diagnostics) {
	if detail, mismatch := r.projectComputeConfigCloudMismatch(ctx, plan); mismatch {
		addServiceCloudMatchError(diags, detail)
	}
}

// Create creates the service and sets the initial Terraform state.
func (r *ServiceResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan ServiceResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}

	// ModifyPlan rejects this unless stopped was unknown at plan time.
	if plan.Stopped.ValueBool() {
		addServiceCreateStoppedError(&resp.Diagnostics)
		return
	}

	// The cloud-match pair refused at plan (as a forecast) refuses here, as an
	// error, before any write.
	r.checkServiceCloudMatchAtApply(ctx, &plan, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}

	timeout, diags := plan.Timeouts.Create(ctx, defaultServiceRolloutTimeout)
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}

	name := plan.Name.ValueString()
	projectID := plan.ProjectID.ValueString()

	// Create-adoption guard: PUT /apply is create-or-update keyed by (name, project_id) with
	// no id in the path, so without this check a fresh `terraform apply` would silently take
	// over an unrelated pre-existing service rather than creating a new one. ANY match errors
	// here, since adopting even a single match risks reconfiguring someone else's running
	// service, unlike a cloud recovering its own interrupted create.
	existingMatches, err := findExistingServiceIDs(ctx, r.client, name, projectID, "")
	if err != nil {
		AddAPIError(&resp.Diagnostics, "check for existing service", err)
		return
	}
	if len(existingMatches) == 0 && projectID != "" {
		// The listing hides archived services by default, and PUT /apply rejects a name held
		// by an archived service in the same project. The list results carry no archived
		// marker, so ask for archived services separately. Only with project_id set: without
		// it the search spans every project, and an archived name in another project does not
		// block the apply.
		archivedMatches, err := findExistingServiceIDs(ctx, r.client, name, projectID, "ARCHIVED")
		if err != nil {
			AddAPIError(&resp.Diagnostics, "check for an archived service with the same name", err)
			return
		}
		if len(archivedMatches) > 0 {
			AddConfigError(&resp.Diagnostics, "Archived Service Has This Name",
				fmt.Sprintf("A service named %q in project %s is archived (%s); the API rejects applying to it (\"Archived services cannot be updated\"). Use a different name.",
					name, archivedMatches[0].ProjectID, archivedMatches[0].ID))
			return
		}
	}
	if len(existingMatches) > 0 {
		var collisions []string
		for _, m := range existingMatches {
			collisions = append(collisions, fmt.Sprintf("%s (project %s)", m.ID, m.ProjectID))
		}

		detail := fmt.Sprintf(
			"A service named %q already exists: %s. PUT /apply is create-or-update by (name, project_id), "+
				"so creating this resource would silently take over that service's existing configuration rather "+
				"than creating a new one.",
			name, strings.Join(collisions, ", "),
		)
		if projectID == "" {
			// project_id was omitted, so this search could only check
			// by name across every project the token can see - broader than what the backend
			// will actually collide against once it resolves a specific default project (see
			// findExistingServiceIDs' doc comment). Name the fix for that specific case: set
			// project_id to a project that does NOT already have this name, alongside the
			// general import escape hatch.
			detail += fmt.Sprintf(
				" If you intended a different project than the one(s) listed, set project_id explicitly. "+
					"If this is the service you intend to manage, import it instead: "+
					"terraform import anyscale_service.<resource_name> %s",
				existingMatches[0].ID,
			)
		} else {
			detail += fmt.Sprintf(
				" If this is the service you intend to manage, import it instead: "+
					"terraform import anyscale_service.<resource_name> %s",
				existingMatches[0].ID,
			)
		}

		AddConfigError(&resp.Diagnostics, "Service Already Exists", detail)
		return
	}

	// rollout_strategy governs how UPDATES roll in a new version - the initial create has no
	// existing cluster to upgrade in place, and the backend rejects IN_PLACE on create outright
	// (confirmed via a real 404: "service does not exist"). Rather than reject that at plan time
	// (which would force editing rollout_strategy between the create and the first update - a
	// non-idiomatic, non-declarative config edit), the initial apply always requests a standard
	// deploy regardless of what's configured; state still stores the user's real plan value
	// (including IN_PLACE) unchanged, since rollout_strategy is never part of the server's read
	// model (see Read) - so a config that already sets IN_PLACE from the start
	// stays stable across create and every later update.
	if !r.resolvePlannedServiceBuild(ctx, &plan, &resp.Diagnostics) {
		return
	}

	createRequestPlan := plan
	createRequestPlan.RolloutStrategy = types.StringValue(serviceRolloutStrategyRollout)

	applyBody, err := buildApplyServiceRequest(ctx, &createRequestPlan)
	if err != nil {
		AddConfigError(&resp.Diagnostics, "Invalid Service Configuration", err.Error())
		return
	}

	reqBody, err := MarshalRequestBody(applyBody)
	if err != nil {
		AddJSONError(&resp.Diagnostics, "marshal", "service apply request", err)
		return
	}

	tflog.Info(ctx, "Applying service", map[string]any{"name": name})

	applyResp, err := DoRequestAndParse[ServiceResponse](
		ctx, r.client, "PUT", "/api/v2/services-v2/apply", reqBody, http.StatusAccepted,
	)
	if err != nil {
		AddAPIError(&resp.Diagnostics, "apply service", err)
		return
	}

	service := applyResp.Result
	plan.ID = types.StringValue(service.ID)
	setGeneratedServiceVersionName(&plan, &service, serviceAppliedVersionID(&service, "", false))
	// project_id is Optional+Computed: when the user omits it, the plan value is unknown until
	// resolved here from the backend's default-project pick (traced: check_and_get_resources /
	// get_default_project). Must be set to a known value before any State.Set below.
	plan.ProjectID = types.StringValue(service.ProjectID)

	// Persist state now that the service exists remotely, before doing anything else that could
	// fail (tags sync below, then the potentially long-running rollout wait) - without this, a
	// later failure would leave the service orphaned in the backend with no Terraform record to
	// destroy it. Mirrors resource_container_image_build.go's Create.
	tflog.Debug(ctx, "Service apply response versions", serviceApplyVersionFields(&service, "", ""))
	diags = populateServiceResourceModelComputed(ctx, &plan, &service)
	resp.Diagnostics.Append(diags...)
	if service.PrimaryVersion != nil {
		resp.Diagnostics.Append(setServiceVersionTracking(ctx, resp.Private,
			&serviceVersionTracking{VersionID: service.PrimaryVersion.ID})...)
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}

	// tags always go through the dedicated tags endpoints (see syncServiceTags), never through
	// apply - there is nothing previously configured to remove on a fresh Create, so this is
	// upsert-only in practice, but calling the same shared helper keeps Create and Update
	// consistent rather than each hand-rolling its own tags write. Deliberately after the
	// persist above, not before: the service is already safely tracked in state by this point,
	// so a tags failure here surfaces as a plain error rather than orphaning anything.
	newTags, tagsDiags := tagsMapFromModel(ctx, plan.Tags)
	resp.Diagnostics.Append(tagsDiags...)
	if resp.Diagnostics.HasError() {
		return
	}
	if err := syncServiceTags(ctx, r.client, service.ID, map[string]string{}, newTags); err != nil {
		AddAPIError(&resp.Diagnostics, "sync service tags", err)
		return
	}

	finalService, err := waitForServiceRollout(ctx, r.client, service.ID, timeout, nil)
	if finalService != nil {
		diags := populateServiceResourceModelComputed(ctx, &plan, finalService)
		resp.Diagnostics.Append(diags...)
		refreshServiceTagsIntoModel(ctx, r.client, finalService.ID, &plan.Tags)
		resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
	}
	var heldErr *serviceErrorHeldError
	if errors.As(err, &heldErr) {
		// The service is in state, so this error taints it.
		resp.Diagnostics.AddError("Service Failed to Start", fmt.Sprintf(
			"Service %s has reported %s for %s while its version is RUNNING: %s. Fix the cause, then run terraform untaint on this resource; otherwise the next apply replaces the service.",
			service.ID, heldErr.State, heldErr.Held, strings.TrimSuffix(heldErr.Detail, ".")))
		return
	}
	if err != nil {
		AddAPIError(&resp.Diagnostics, "wait for service rollout", err)
		return
	}
	if finalService != nil && finalService.PrimaryVersion != nil {
		resp.Diagnostics.Append(setServiceVersionTracking(ctx, resp.Private,
			&serviceVersionTracking{VersionID: finalService.PrimaryVersion.ID})...)
	}
	// A warning, not an error: an error here would taint a healthy new service, and the next
	// refresh records the observed false, so the next plan shows the difference.
	if finalService != nil && serviceAuthTokenMissing(&plan, finalService) {
		resp.Diagnostics.AddAttributeWarning(path.Root("query_auth_token_enabled"),
			serviceAuthTokenMissingSummary, serviceAuthTokenMissingDetail(finalService.ID))
	}
}

// Read refreshes the Terraform state with the latest data.
func (r *ServiceResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state ServiceResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	serviceID := state.ID.ValueString()

	service, err := getServiceByID(ctx, r.client, serviceID)
	if err != nil {
		if isGoneOrForbidden(err) {
			tflog.Warn(ctx, "Service not found, removing from state", map[string]any{"service_id": serviceID})
			addForbiddenTreatedAsDeletedWarning(&resp.Diagnostics, "Service", serviceID, err)
			resp.State.RemoveResource(ctx)
			return
		}
		AddAPIError(&resp.Diagnostics, "read service", err)
		return
	}

	diags := populateServiceResourceModelComputed(ctx, &state, service)
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}

	// Version tracking (service_rollout_outcome.go): ray_serve_config is refreshed from the live
	// primary only when the primary is a version Terraform did not deploy (out-of-band deploy or
	// rollback, or a rolled-back rollout an interrupted apply left behind).
	tracking, trackDiags := getServiceVersionTracking(ctx, req.Private)
	resp.Diagnostics.Append(trackDiags...)
	nextTracking, drift := reconcileServiceVersionTracking(tracking, service)
	if drift {
		live, err := serviceRayServeConfigFromVersion(ctx, service.PrimaryVersion)
		if err != nil {
			AddConfigError(&resp.Diagnostics, "Failed to Convert Live ray_serve_config", err.Error())
			return
		}
		tflog.Warn(ctx, "Service primary version is not the one Terraform deployed; refreshing ray_serve_config from it", map[string]any{
			"service_id": serviceID, "primary_version_id": service.PrimaryVersion.ID,
		})
		state.RayServeConfig = live
	}
	if nextTracking != nil {
		resp.Diagnostics.Append(setServiceVersionTracking(ctx, resp.Private, nextTracking)...)
	}

	// Refresh the plain, un-normalized inputs the API can meaningfully report drift for.
	// Deliberately NOT refreshed here (state keeps whatever was last applied/imported):
	//   - ray_serve_config (except on version drift above), connection_ids: see their schema
	//     MarkdownDescriptions - the server's live copies are visible via primary_version
	//     instead, refreshing the authoring copies would either fight config with a spurious
	//     diff (ray_serve_config) or silently flip a null "preserve" directive into an active
	//     "remove everything" one (connection_ids).
	//   - rollout_strategy, max_surge_percent: not returned by this endpoint (or any endpoint) at
	//     all, nothing to refresh from - see their schema MarkdownDescriptions.
	//   - timeouts: purely local to this provider, never sent to or read from the API.
	state.Name = types.StringValue(service.Name)
	state.Description = types.StringPointerValue(service.Description)
	// GET returns no `config`; token presence is the only readable signal of bearer auth (the CLI
	// derives it the same way).
	state.QueryAuthTokenEnabled = types.BoolValue(service.AuthToken != nil)
	// A terminated service, whoever terminated it, is stopped: a config that wants it running
	// then plans stopped true -> false, which restarts it.
	state.Stopped = types.BoolValue(service.GoalState == serviceStateTerminated)
	// primary_version can be transiently wire-null (a service still STARTING, before any version
	// has ever gone healthy - see populateServiceResourceModelComputed). build_id/compute_config_id
	// are Required, so there is no null to fall back to here - leave the prior state value alone
	// rather than overwrite it with a wrong placeholder; the next Read once primary_version is
	// populated will refresh it for real. While a canary is rolling out the primary is still the
	// old version, so refreshing from it would report the in-flight change as drift. image_uri and
	// registry_login_secret are never refreshed (the service GET has no image URI); ModifyPlan
	// compares the refreshed build_id against them.
	if service.PrimaryVersion != nil && service.CanaryVersion == nil {
		state.BuildID = types.StringValue(service.PrimaryVersion.BuildID)
		state.ComputeConfigID = types.StringValue(service.PrimaryVersion.ComputeConfigID)
		state.VersionName = types.StringValue(service.PrimaryVersion.Version)
	} else if c := service.CanaryVersion; c != nil && tracking != nil && tracking.HeldVersionID == c.ID && state.BuildID.IsNull() {
		// A held canary adopted at import: state's deploy fields describe the held version
		// (ImportState seeded ray_serve_config from it), so seed the rest from it once.
		state.BuildID = types.StringValue(c.BuildID)
		state.ComputeConfigID = types.StringValue(c.ComputeConfigID)
		state.VersionName = types.StringValue(c.Version)
	}
	// canary_percent is the held canary's target share, refreshed only for a canary this resource
	// holds (ImportState adopts a held canary as this resource's). A canary held from outside
	// Terraform is not this resource's rollout, so the prior value is kept. State without tracking
	// predates canary_percent, so any canary it sees was held from outside.
	if c := service.CanaryVersion; c != nil && !service.AutoRolloutEnabled && c.TargetWeight != nil &&
		tracking != nil && tracking.HeldVersionID == c.ID {
		state.CanaryPercent = types.Int64Value(*c.TargetWeight)
	}
	// project_id must be refreshed here even though it is
	// RequiresReplace and Create/Update already set it - ImportState seeds only id and
	// ray_serve_config, so without this the post-import Read would leave project_id null.
	// Writing the real project_id into config afterward would then read as null->value, which
	// RequiresReplace turns into a destroy+recreate of the service that was just imported.
	state.ProjectID = types.StringValue(service.ProjectID)

	// tags lives entirely outside the service GET response (a separate system - see
	// fetchServiceTags), so refreshing it needs its own call.
	refreshServiceTagsIntoModel(ctx, r.client, serviceID, &state.Tags)

	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

// serviceConnectionIDsChanged reports whether the planned connection_ids differ from what the
// service actually has. connection_ids is never refreshed from the API, so after an import the
// prior state value is null even though connections are attached. A configured list is then
// compared against the live set in primary_version.connection_ids, so importing into a config
// that declares the attached connections is not read as a change (which would roll out a new
// version, or be rejected under IN_PLACE). A null plan means "leave connections alone" and
// never counts as a change against a null prior value.
func serviceConnectionIDsChanged(plan, state *ServiceResourceModel) bool {
	if !state.ConnectionIDs.IsNull() || plan.ConnectionIDs.IsNull() || plan.ConnectionIDs.IsUnknown() {
		return !plan.ConnectionIDs.Equal(state.ConnectionIDs)
	}
	if state.PrimaryVersion.IsNull() || state.PrimaryVersion.IsUnknown() {
		return true
	}
	live, ok := state.PrimaryVersion.Attributes()["connection_ids"].(types.List)
	if !ok || live.IsNull() || live.IsUnknown() {
		return true
	}
	return !plan.ConnectionIDs.Equal(live)
}

// serviceDeployFieldsChanged reports whether any field that requires a new PUT /apply + rollout
// wait differs between plan and state. timeouts (purely local
// to this provider) and tags (its own always-run sync via syncServiceTags, independent of
// whether a deploy happens) are deliberately excluded: neither has a version/rollout concept,
// so changing only one of them must not redeploy an otherwise-unchanged, healthy running
// service. name/project_id are RequiresReplace and so cannot differ here at all (Update is
// never called with either changed - that goes through Create+Delete instead).
//
// rollout_strategy and max_surge_percent are excluded too: they control HOW a deploy happens,
// not WHAT is deployed, and neither is readable back from the API. Counting them made import
// redeploy the service - max_surge_percent is null after ImportState (rollout_strategy was null
// too before it was seeded there), so the first apply of an unchanged config looked like a
// deploy-field change. A change to only these two is therefore a state-only update that takes
// effect on the next real deploy; when a real deploy field changes alongside them, Update builds
// the PUT /apply body from the plan, so the new values are sent with that deploy.
func serviceDeployFieldsChanged(plan, state *ServiceResourceModel) bool {
	return !plan.RayServeConfig.Equal(state.RayServeConfig) ||
		!plan.BuildID.Equal(state.BuildID) ||
		!plan.ComputeConfigID.Equal(state.ComputeConfigID) ||
		serviceConnectionIDsChanged(plan, state) ||
		!plan.Description.Equal(state.Description) ||
		serviceAuthChanged(plan, state) ||
		serviceStringCollectionChanged(plan.GRPCServiceNames, state.GRPCServiceNames) ||
		serviceStringCollectionChanged(plan.EnvVars, state.EnvVars) ||
		serviceGCSTracingChanged(plan, state) ||
		serviceTrafficPolicyChanged(plan, state) ||
		!plan.VersionName.Equal(state.VersionName)
}

// setGeneratedServiceVersionName records the name of the version an apply created when the plan
// left version_name to the backend.
func setGeneratedServiceVersionName(plan *ServiceResourceModel, applied *ServiceResult, versionID string) {
	if !plan.VersionName.IsUnknown() {
		return
	}
	plan.VersionName = types.StringNull()
	for _, v := range []*ServiceVersionResult{applied.CanaryVersion, applied.PrimaryVersion} {
		if v != nil && versionID != "" && v.ID == versionID {
			plan.VersionName = types.StringValue(v.Version)
		}
	}
}

// serviceVersionNameInUse reports the backend's 409 for a version name the service already used
// (services_dao._duplicate_version_name_detail). Its text names the CLI flag, so it is replaced.
func serviceVersionNameInUse(err error) bool {
	var statusErr *UnexpectedStatusError
	return errors.As(err, &statusErr) && statusErr.StatusCode == http.StatusConflict &&
		strings.Contains(statusErr.Body, "already exists for service")
}

// serviceStringCollectionChanged compares a list or map input whose null and empty values send
// the same request, so switching between them is not a deploy.
func serviceStringCollectionChanged[T interface {
	attr.Value
	IsUnknown() bool
	Elements() E
}, E interface {
	~[]attr.Value | ~map[string]attr.Value
}](plan, state T) bool {
	if !plan.IsUnknown() && !state.IsUnknown() && len(plan.Elements()) == 0 && len(state.Elements()) == 0 {
		return false
	}
	return !plan.Equal(state)
}

// serviceAuthChanged reports a change to query_auth_token_enabled. A null prior value (state
// written before the attribute existed, not yet refreshed) is not a change.
func serviceAuthChanged(plan, state *ServiceResourceModel) bool {
	return !state.QueryAuthTokenEnabled.IsNull() && !plan.QueryAuthTokenEnabled.Equal(state.QueryAuthTokenEnabled)
}

// serviceInPlaceFrozenChanges lists the deploy fields (serviceDeployFieldsChanged) a plan changes
// that IN_PLACE cannot apply: all of them except ray_serve_config. Removing ray_gcs_external_storage_config
// or tracing_config is not one: an IN_PLACE deploy keeps the live value (carryLiveServiceConfigForInPlace),
// while adding or changing one is refused by the backend and so rejected here. The IN_PLACE backend path
// (services_dao.upgrade_service_in_place) rejects a changed build, compute config or connection
// set, and silently ignores the rest (description, and everything in the service config).
func serviceInPlaceFrozenChanges(plan, state *ServiceResourceModel) []string {
	var changed []string
	if !plan.BuildID.Equal(state.BuildID) {
		if plan.BuildID.IsUnknown() && !plan.ImageURI.IsNull() {
			changed = append(changed, "image_uri (resolves to a new build)")
		} else {
			changed = append(changed, "build_id")
		}
	}
	if !plan.ComputeConfigID.Equal(state.ComputeConfigID) {
		changed = append(changed, "compute_config_id")
	}
	if serviceConnectionIDsChanged(plan, state) {
		changed = append(changed, "connection_ids")
	}
	if !plan.Description.Equal(state.Description) {
		changed = append(changed, "description")
	}
	if serviceAuthChanged(plan, state) {
		changed = append(changed, "query_auth_token_enabled")
	}
	if serviceStringCollectionChanged(plan.GRPCServiceNames, state.GRPCServiceNames) {
		changed = append(changed, "grpc_service_names")
	}
	if serviceStringCollectionChanged(plan.EnvVars, state.EnvVars) {
		changed = append(changed, "env_vars")
	}
	if !plan.RayGCSExternalStorageConfig.IsNull() && !plan.RayGCSExternalStorageConfig.Equal(state.RayGCSExternalStorageConfig) {
		changed = append(changed, "ray_gcs_external_storage_config")
	}
	if !plan.TracingConfig.IsNull() && !plan.TracingConfig.Equal(state.TracingConfig) {
		changed = append(changed, "tracing_config")
	}
	// Any change, removal included: the backend ignores traffic_policy on an in-place upgrade, so a
	// removal would leave the live version's weights in place while state read null.
	if serviceTrafficPolicyChanged(plan, state) {
		changed = append(changed, "traffic_policy")
	}
	if !plan.VersionName.Equal(state.VersionName) {
		changed = append(changed, "version_name")
	}
	return changed
}

// Update applies a new service version and waits for it to become healthy - but only when a
// deploy-affecting field actually changed (see serviceDeployFieldsChanged). Tags are synced
// unconditionally beforehand since they carry no version/rollout concept of their own.
func (r *ServiceResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan, state ServiceResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	serviceID := state.ID.ValueString()
	plan.ID = state.ID

	// The cloud-match pair refused at plan (as a forecast) refuses here, as an
	// error, before any write.
	r.checkServiceCloudMatchAtApply(ctx, &plan, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}

	// Resolve first: whether anything deploys depends on the build image_uri resolves to.
	if !r.resolvePlannedServiceBuild(ctx, &plan, &resp.Diagnostics) {
		return
	}

	restart := serviceRestartRequired(&plan, &state)
	// An unknown version_name only says "generate one if this deploys"; it is not itself a change.
	deployCheck := plan
	if deployCheck.VersionName.IsUnknown() {
		deployCheck.VersionName = state.VersionName
	}
	// ModifyPlan rejects this unless a value was unknown at plan time; checked before anything
	// changes remotely.
	if plan.Stopped.ValueBool() {
		if changed := serviceDeployFieldChanges(&deployCheck, &state); len(changed) > 0 {
			addServiceStoppedFieldsError(&resp.Diagnostics, changed, serviceIsTerminated(state.GoalState))
			return
		}
		plan.VersionName = state.VersionName
	}

	oldTags, oldDiags := tagsMapFromModel(ctx, state.Tags)
	resp.Diagnostics.Append(oldDiags...)
	newTags, newDiags := tagsMapFromModel(ctx, plan.Tags)
	resp.Diagnostics.Append(newDiags...)
	if resp.Diagnostics.HasError() {
		return
	}
	if err := syncServiceTags(ctx, r.client, serviceID, oldTags, newTags); err != nil {
		AddAPIError(&resp.Diagnostics, "sync service tags", err)
		return
	}

	if serviceStopRequired(&plan, &state) {
		timeout, diags := plan.Timeouts.Update(ctx, defaultServiceRolloutTimeout)
		resp.Diagnostics.Append(diags...)
		if !resp.Diagnostics.HasError() {
			r.stopService(ctx, &plan, timeout, resp)
		}
		return
	}

	// A canary this resource holds (canary_percent): a percent-only change shifts its traffic, and
	// a deploy rolls it back first. See service_canary.go.
	priorTracking, trackDiags := getServiceVersionTracking(ctx, req.Private)
	resp.Diagnostics.Append(trackDiags...)
	heldID := ""
	if !restart {
		heldID = serviceHeldCanaryID(&state, priorTracking)
	}

	if !restart && !serviceDeployFieldsChanged(&deployCheck, &state) {
		plan.VersionName = state.VersionName
		if heldID != "" && !plan.CanaryPercent.Equal(state.CanaryPercent) {
			r.shiftHeldCanary(ctx, &plan, &state, priorTracking, heldID, resp)
			return
		}
		// Nothing that requires a new version changed - e.g. only
		// timeouts, only tags (already synced above), or only rollout_strategy/max_surge_percent
		// (persisted from plan below, sent with the next real deploy) - so skip the PUT /apply +
		// rollout wait against an otherwise-unchanged, healthy running service.
		// serviceDeployFieldsChanged deliberately never compares Timeouts - a
		// timeouts-only change must never look like a deploy-affecting one.
		//
		// Still need a fresh GET to populate the computed outputs
		// before persisting. Every Computed attribute without a UseStateForUnknown plan
		// modifier (cloud_id, hostname, current_state, primary_version, etc. - everything
		// except id/ray_serve_config/project_id) is Unknown in this plan, since no apply ran
		// to resolve it. Setting state with those still-Unknown values would error post-apply
		// ("provider produced inconsistent result... value is unknown"). Deliberately NOT
		// fixed by adding UseStateForUnknown to those attributes instead: current_state,
		// goal_state, primary_version, etc. are volatile and server-controlled, so pinning them
		// to prior state would hide real drift rather than report it (the Computed+
		// UseStateForUnknown volatile hazard) - a fresh read is the correct fix, not a plan
		// modifier that dodges the symptom.
		service, err := getServiceByID(ctx, r.client, serviceID)
		if err != nil {
			AddAPIError(&resp.Diagnostics, "read service", err)
			return
		}
		diags := populateServiceResourceModelComputed(ctx, &plan, service)
		resp.Diagnostics.Append(diags...)
		refreshServiceTagsIntoModel(ctx, r.client, serviceID, &plan.Tags)
		resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
		return
	}

	timeout, diags := plan.Timeouts.Update(ctx, defaultServiceRolloutTimeout)
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}

	// A failed PUT /apply must leave state describing what is still deployed, so the next plan
	// shows the change again. State is set explicitly rather than relying on the framework
	// pre-populating the response with prior state. Tags were already synced above.
	unchanged := state
	unchanged.Tags = plan.Tags
	resp.Diagnostics.Append(resp.State.Set(ctx, &unchanged)...)
	if resp.Diagnostics.HasError() {
		return
	}

	requestPlan := plan
	var restartFederated []string
	if restart {
		var ok bool
		if restartFederated, ok = r.prepareServiceRestart(ctx, &state, &requestPlan, timeout, &resp.Diagnostics); !ok {
			return
		}
	}

	applyBody, err := buildApplyServiceRequest(ctx, &requestPlan)
	if err != nil {
		AddConfigError(&resp.Diagnostics, "Invalid Service Configuration", err.Error())
		return
	}
	if len(restartFederated) > 0 {
		applyBody.ConnectionConfigIDs = &restartFederated
	}

	// The config deployed before a canary is held, so a later deploy back to it can be told apart.
	preCanaryFingerprint := ""
	if heldID != "" {
		preCanaryFingerprint = priorTracking.PreCanaryFingerprint
	} else if priorBody, err := buildApplyServiceRequest(ctx, &state); err == nil {
		preCanaryFingerprint, _ = serviceApplyFingerprint(priorBody)
	}
	if heldID != "" {
		if done := r.rollBackHeldCanaryForDeploy(ctx, &plan, applyBody, priorTracking, timeout, resp); done {
			return
		}
	}
	holdPercent, hold := serviceHoldPercent(&plan)
	hold = hold && !restart
	// A 100 cutover is a held manual canary until it completes, so a later null can finish it.
	cutover := !restart && !plan.CanaryPercent.IsNull() && plan.CanaryPercent.ValueInt64() == serviceCanaryCutover
	if !restart && !plan.CanaryPercent.IsNull() && !plan.CanaryPercent.IsUnknown() {
		v := plan.CanaryPercent.ValueInt64()
		applyBody.CanaryPercent = &v
	}

	if !restart && applyBody.RolloutStrategy == serviceRolloutStrategyInPlace {
		// Anyscale ignores traffic_policy on an in-place upgrade; the plan already refused a change.
		applyBody.Config.TrafficPolicy = nil
		if err := carryLiveServiceConfigForInPlace(ctx, r.client, serviceID, applyBody); err != nil {
			AddAPIError(&resp.Diagnostics, "read the live service before an in-place update", err)
			return
		}
	}

	reqBody, err := MarshalRequestBody(applyBody)
	if err != nil {
		AddJSONError(&resp.Diagnostics, "marshal", "service apply request", err)
		return
	}

	tflog.Info(ctx, "Applying service update", map[string]any{
		"service_id": serviceID,
		"name":       plan.Name.ValueString(),
		"restart":    restart,
	})

	applyResp, err := DoRequestAndParse[ServiceResponse](
		ctx, r.client, "PUT", "/api/v2/services-v2/apply", reqBody, http.StatusAccepted,
	)
	if err != nil {
		if serviceVersionNameInUse(err) {
			resp.Diagnostics.AddAttributeError(path.Root("version_name"), "Version Name Already Used",
				fmt.Sprintf("version_name %q was already used by this service (names of failed or rolled-back versions "+
					"cannot be reused). Choose a new name, or remove version_name to let Anyscale generate one.",
					requestPlan.VersionName.ValueString()))
			return
		}
		AddAPIError(&resp.Diagnostics, "apply service update", err)
		return
	}

	service := applyResp.Result
	plan.ID = types.StringValue(service.ID)
	plan.ProjectID = types.StringValue(service.ProjectID)

	// Identify the version this apply created, then record it as pending before the wait, so an
	// interrupted wait (timeout, ctrl-C) leaves the next Read able to tell whether it won.
	preApplyPrimaryID := serviceVersionIDFromObject(state.PrimaryVersion)
	inPlace := !restart && requestPlan.RolloutStrategy.ValueString() == serviceRolloutStrategyInPlace
	newVersionID := serviceAppliedVersionID(&service, preApplyPrimaryID, inPlace)
	setGeneratedServiceVersionName(&plan, &service, newVersionID)
	tflog.Debug(ctx, "Service apply response versions", serviceApplyVersionFields(&service, preApplyPrimaryID, newVersionID))
	pending := &serviceVersionTracking{VersionID: preApplyPrimaryID, Pending: true, PendingVersionID: newVersionID}
	if priorTracking != nil && priorTracking.VersionID != "" {
		pending.VersionID = priorTracking.VersionID
	}
	if hold || cutover {
		pending.HeldVersionID = newVersionID
		pending.PreCanaryFingerprint = preCanaryFingerprint
	}
	resp.Diagnostics.Append(setServiceVersionTracking(ctx, resp.Private, pending)...)

	// Persist immediately for the same orphan-avoidance reason as Create.
	diags = populateServiceResourceModelComputed(ctx, &plan, &service)
	resp.Diagnostics.Append(diags...)
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}

	if hold {
		r.waitForHeldCanary(ctx, &plan, &state, service.ID, newVersionID, holdPercent, timeout, resp)
		return
	}

	observer := newServiceRolloutObserver(newVersionID)
	observer.observe(&service)
	finalService, err := waitForServiceRollout(ctx, r.client, service.ID, timeout, serviceCutoverObserver(observer.observeUntilRolledBack, cutover))
	if finalService != nil {
		diags := populateServiceResourceModelComputed(ctx, &plan, finalService)
		resp.Diagnostics.Append(diags...)
		refreshServiceTagsIntoModel(ctx, r.client, finalService.ID, &plan.Tags)
		resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
	}
	if err != nil {
		if cutover {
			if failed := confirmCutoverFailure(ctx, r.client, service.ID, finalService); failed != nil {
				r.rollBackFailedCanary(ctx, &plan, &state, failed.CanaryVersion.ID, failed, timeout, resp)
				return
			}
		}
		// The rollout continues server-side; the pending tracking lets Read settle it later.
		AddAPIError(&resp.Diagnostics, "wait for service rollout", err)
		return
	}
	if cutover && r.settleCutover(ctx, &plan, &state, finalService, timeout, resp) {
		return
	}

	if finalService.PrimaryVersion == nil {
		return // nothing to compare; the next Read seeds tracking once a primary is reported
	}
	settled := &serviceVersionTracking{VersionID: finalService.PrimaryVersion.ID}
	resp.Diagnostics.Append(setServiceVersionTracking(ctx, resp.Private, settled)...)

	if serviceRolloutRolledBack(finalService, newVersionID, preApplyPrimaryID) {
		rolledBack := withPriorServiceDeployFields(plan, state)
		resp.Diagnostics.Append(resp.State.Set(ctx, &rolledBack)...)
		resp.Diagnostics.AddError("Service Rollout Rolled Back", serviceRolledBackDetail(serviceID, observer, finalService))
		return
	}

	if serviceAuthTokenMissing(&plan, finalService) {
		plan.QueryAuthTokenEnabled = types.BoolValue(false)
		resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
		resp.Diagnostics.AddAttributeError(path.Root("query_auth_token_enabled"),
			serviceAuthTokenMissingSummary, serviceAuthTokenMissingDetail(serviceID))
	}
}

const serviceAuthTokenMissingSummary = "Bearer Token Not Issued"

// serviceAuthTokenMissing reports a service that has no bearer token although the plan asked for
// one. Anyscale can force tokens off for a cloud or project regardless of the request (the
// services_v2_generate_auth_token flag, services_dao._should_use_bearer_token).
func serviceAuthTokenMissing(plan *ServiceResourceModel, s *ServiceResult) bool {
	return plan.QueryAuthTokenEnabled.ValueBool() && s.AuthToken == nil
}

func serviceAuthTokenMissingDetail(serviceID string) string {
	return fmt.Sprintf("Anyscale did not issue a bearer token for service %s; bearer authentication may be disabled "+
		"for this cloud or project. Set query_auth_token_enabled = false, or contact Anyscale support.", serviceID)
}

// prepareServiceRestart readies a PUT /apply that restarts a terminated service. The backend
// restarts only a fully TERMINATED service (409 while still terminating), accepts only a standard
// deploy for it, and does not carry the previous version's connections forward on that path, so
// a null connection_ids ("leave connections alone") sends the last version's connections
// explicitly: connection_ids on requestPlan, and the federated connection_config_ids as the
// returned list, which the apply body carries beside it. The response keeps the two apart and the
// backend replaces every attached connection whenever either is sent, so resending only
// connection_ids would detach the federated ones. requestPlan is the apply body source only;
// state keeps the configured values.
func (r *ServiceResource) prepareServiceRestart(ctx context.Context, state, requestPlan *ServiceResourceModel, timeout time.Duration, diags *diag.Diagnostics) (federated []string, ok bool) {
	if state.CurrentState.ValueString() != serviceStateTerminated {
		if _, err := waitForServiceState(ctx, r.client, state.ID.ValueString(), serviceStateTerminated, timeout); err != nil {
			AddAPIError(diags, "wait for service termination before restart", err)
			return nil, false
		}
	}

	requestPlan.RolloutStrategy = types.StringValue(serviceRolloutStrategyRollout)

	if !requestPlan.ConnectionIDs.IsNull() {
		return nil, true
	}
	live, err := getServiceByID(ctx, r.client, state.ID.ValueString())
	if err != nil {
		AddAPIError(diags, "read the service's connections before restart", err)
		return nil, false
	}
	if live.PrimaryVersion == nil {
		return nil, true
	}
	if live.PrimaryVersion.ConnectionIDs != nil {
		ids, d := types.ListValueFrom(ctx, types.StringType, live.PrimaryVersion.ConnectionIDs)
		diags.Append(d...)
		if d.HasError() {
			return nil, false
		}
		requestPlan.ConnectionIDs = ids
	}
	return live.PrimaryVersion.ConnectionConfigIDs, true
}

// carryLiveServiceConfigForInPlace fills an IN_PLACE apply body's ray_gcs_external_storage_config
// and tracing_config from the live primary version for each one the plan leaves unset; a set
// attribute is sent as written. The backend refuses an in-place upgrade whose non-ray-serve config
// differs from the live version's ("non-ray-serve config has been altered"), so an unset attribute
// must resend what is running. A null or absent live GCS config is sent as {"enable": false}: the
// backend stores disabled fault tolerance as null but recomputes the default (enabled, with the
// cloud's registered Redis) for an omitted field, which would then differ from the live null. A null
// tracing config stays out of the request (omitted maps to null). ROLLOUT never calls this: an
// unset attribute omits the key and gets Anyscale's default.
func carryLiveServiceConfigForInPlace(ctx context.Context, client *Client, serviceID string, body *applyServiceRequest) error {
	if body.RayGCSExternalStorageConfig != nil && body.TracingConfig != nil {
		return nil
	}
	live, err := getServiceByID(ctx, client, serviceID)
	if err != nil {
		return err
	}
	if live.PrimaryVersion == nil {
		return nil
	}
	if body.RayGCSExternalStorageConfig == nil {
		body.RayGCSExternalStorageConfig = nonNullRawJSON(live.PrimaryVersion.RayGCSExternalStorageConfig)
		if body.RayGCSExternalStorageConfig == nil {
			body.RayGCSExternalStorageConfig = json.RawMessage(`{"enable":false}`)
		}
	}
	if body.TracingConfig == nil {
		body.TracingConfig = nonNullRawJSON(live.PrimaryVersion.TracingConfig)
	}
	return nil
}

// nonNullRawJSON returns raw, or nil when it is absent or the JSON null, so omitempty drops it.
func nonNullRawJSON(raw json.RawMessage) json.RawMessage {
	if t := bytes.TrimSpace(raw); len(t) == 0 || bytes.Equal(t, []byte("null")) {
		return nil
	}
	return raw
}

// Delete terminates the service, waits for termination to land, then deletes the record.
// Traced (services_dao.delete_service): DELETE /{id} 400s unless the service is already
// TERMINATED, and initiate_termination is itself an async transition - so a bare
// terminate-then-immediate-DELETE would fail in practice. initiate_termination is also
// idempotent on an already-terminated goal_state (traced), so re-running Delete after a
// partial failure is safe.
func (r *ServiceResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state ServiceResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	serviceID := state.ID.ValueString()

	// Timeouts.Delete resolves a null/unknown/unparseable value to
	// defaultServiceRolloutTimeout, so no separate fallback is needed here.
	timeout, diags := state.Timeouts.Delete(ctx, defaultServiceRolloutTimeout)
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}

	tflog.Info(ctx, "Terminating service", map[string]any{"service_id": serviceID})

	// StatusNotFound must NOT be in the accepted list here - if it
	// were, a 404 would make err nil (api_helpers.go's isStatusExpected treats any listed
	// status as success), making the errors.Is(err, ErrNotFound) guard below unreachable dead
	// code. That would fall through to waitForServiceState against an already-gone service,
	// which 404s there instead and turns an idempotent "already deleted" destroy into a
	// failure. Only StatusAccepted is a real success here; a 404 must produce a real error for
	// the guard below to catch.
	_, err := DoRequestRaw(
		ctx, r.client, "POST", fmt.Sprintf("/api/v2/services-v2/%s/terminate", serviceID), nil,
		http.StatusAccepted,
	)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			tflog.Info(ctx, "Service already gone", map[string]any{"service_id": serviceID})
			return
		}
		if isHTTPStatus(err, http.StatusForbidden) {
			confirmGoneAfterForbiddenDelete(ctx, &resp.Diagnostics, "Service", serviceID, err,
				readBackByGET(ctx, r.client, fmt.Sprintf("/api/v2/services-v2/%s", serviceID)))
			return
		}
		AddAPIError(&resp.Diagnostics, "terminate service", err)
		return
	}

	if _, err := waitForServiceState(ctx, r.client, serviceID, serviceStateTerminated, timeout); err != nil {
		// The backend can remove the service while it terminates; the wait's GET then answers
		// 404, or 403 under the newer access model.
		if isGoneOrForbidden(err) {
			tflog.Info(ctx, "Service gone while waiting for termination", map[string]any{"service_id": serviceID})
			addForbiddenTreatedAsDeletedOnDestroyWarning(&resp.Diagnostics, "Service", serviceID, err)
			return
		}
		AddAPIError(&resp.Diagnostics, "wait for service termination", err)
		return
	}

	tflog.Info(ctx, "Deleting service", map[string]any{"service_id": serviceID})

	// http.StatusNotFound is deliberately in expectedStatuses here (unlike the terminate
	// call above): an already-gone service is a successful, idempotent delete, so a real
	// 404 is treated as an accepted status and DoRequestRaw returns a nil error - err below
	// can therefore never be a not-found condition. It can only be some other genuinely
	// unexpected status or a transport failure; apart from a 403, which counts as gone, it belongs in AddAPIError. (A prior
	// version of this code also string-matched "404" here as if it needed separate handling;
	// that check could never fire for a real 404 for the reason above, and kept a narrow risk
	// of misclassifying an unrelated error whose body text happened to contain "404" as a
	// successful delete instead of surfacing it.)
	_, err = DoRequestRaw(
		ctx, r.client, "DELETE", fmt.Sprintf("/api/v2/services-v2/%s", serviceID), nil,
		http.StatusNoContent, http.StatusNotFound,
	)
	if isHTTPStatus(err, http.StatusForbidden) {
		confirmGoneAfterForbiddenDelete(ctx, &resp.Diagnostics, "Service", serviceID, err,
			readBackByGET(ctx, r.client, fmt.Sprintf("/api/v2/services-v2/%s", serviceID)))
		return
	}
	if err != nil {
		AddAPIError(&resp.Diagnostics, "delete service", err)
		return
	}
}

// ImportState imports the resource by service ID.
func (r *ServiceResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	resource.ImportStatePassthroughID(ctx, path.Root("id"), req, resp)
	if resp.Diagnostics.HasError() {
		return
	}

	// ray_serve_config is Required but Read deliberately never refreshes it (see its schema
	// MarkdownDescription) - on a fresh import there is no prior applied value to preserve at
	// all, so it must be seeded here, once, from the server's stored version. Mirrors
	// anyscale_compute_config, which special-cases its own Dynamic fields
	// (flags/advanced_instance_config) in ImportState for the identical reason.
	service, err := getServiceByID(ctx, r.client, req.ID)
	if err != nil {
		AddAPIError(&resp.Diagnostics, "read service for import", err)
		return
	}

	// primary_version can be transiently wire-null on a service still STARTING, before any
	// version has ever gone healthy - there is no config to seed ray_serve_config from yet in
	// that window. A clear, actionable error beats a nil-pointer panic or a silently-wrong seed.
	if service.PrimaryVersion == nil {
		AddConfigError(&resp.Diagnostics, "Service Has No Version Yet",
			fmt.Sprintf("Service %s has no primary_version yet (it is likely still starting up for the first time). "+
				"Wait for it to finish deploying and try the import again.", req.ID))
		return
	}

	// A manually held canary is adopted as this resource's hold: state's deploy fields then
	// describe the held version, as they do after an apply that holds one.
	seed := service.PrimaryVersion
	held := service.CanaryVersion != nil && !service.AutoRolloutEnabled
	if held {
		seed = service.CanaryVersion
	}
	rsConfigDynamic, err := serviceRayServeConfigFromVersion(ctx, seed)
	if err != nil {
		AddConfigError(&resp.Diagnostics, "Failed to Convert Imported ray_serve_config", err.Error())
		return
	}

	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("ray_serve_config"), rsConfigDynamic)...)

	// traffic_policy is recovered here and nowhere else: Read never refreshes it. The live policy is
	// exact, so a configuration that sets it imports to no change instead of a new version. Like
	// ray_serve_config, it comes from the version state's deploy fields describe.
	trafficPolicy, ok, err := serviceTrafficPolicyFromVersion(seed.TrafficPolicy)
	switch {
	case err != nil:
		AddConfigError(&resp.Diagnostics, "Failed to Convert Imported traffic_policy", err.Error())
		return
	case !ok:
		resp.Diagnostics.AddWarning("Imported traffic_policy Not Recognised",
			"The live version has a traffic policy this provider does not model, so traffic_policy is left unset. "+
				"The next ROLLOUT resets it to an even split unless you set a matching traffic_policy.")
	default:
		resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("traffic_policy"), trafficPolicy)...)
	}

	// ray_serve_config was just seeded from the primary, so that primary is the tracked version.
	// For a held canary it was seeded from the canary, which is tracked as pending exactly as an
	// apply that holds one records it: Read settles it once the rollout finishes or is rolled back,
	// and refreshes canary_percent from it meanwhile.
	tracking := &serviceVersionTracking{VersionID: service.PrimaryVersion.ID}
	if held {
		tracking.Pending = true
		tracking.PendingVersionID = service.CanaryVersion.ID
		tracking.HeldVersionID = service.CanaryVersion.ID
	}
	resp.Diagnostics.Append(setServiceVersionTracking(ctx, resp.Private, tracking)...)

	// rollout_strategy is Optional+Computed with a Default the API never returns, so leaving it
	// null makes the first plan after import show an update applying the default. Set it
	// explicitly to the Default. A configuration that sets IN_PLACE still plans a state-only
	// update, since the API has nothing to recover it from.
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("rollout_strategy"), types.StringValue(serviceRolloutStrategyRollout))...)
}

// Helper functions

// applyServiceRequest mirrors the wire fields of the backend's ApplyProductionServiceV2Model
// this resource actually sends. Fields deliberately not modeled (auto_complete_rollout,
// traffic_percent) are omitted from the request - matching Go's zero-value/omitempty behavior - so
// the backend applies its own defaults, rather than this provider re-deriving or freezing them.
// ray_gcs_external_storage_config and tracing_config are sent when configured; an IN_PLACE update
// fills an unset one from the live primary version (see carryLiveServiceConfigForInPlace). canary_percent is modeled and sent only when set;
// omitted, the rollout completes.
//
// tags is deliberately NOT one of these fields even though the backend model accepts one: this
// resource always syncs tags through the dedicated /api/v2/tags/resource endpoints instead (see
// syncServiceTags), independent of whether a deploy happens at all - see serviceDeployFieldsChanged's
// doc comment for why a tags-only change must not go through apply.
type applyServiceRequest struct {
	Name            string          `json:"name"`
	Description     *string         `json:"description,omitempty"`
	ProjectID       *string         `json:"project_id,omitempty"`
	RayServeConfig  json.RawMessage `json:"ray_serve_config"`
	BuildID         string          `json:"build_id"`
	ComputeConfigID string          `json:"compute_config_id"`
	RolloutStrategy string          `json:"rollout_strategy,omitempty"`
	MaxSurgePercent *int            `json:"max_surge_percent,omitempty"`
	// *[]string (not []string): wire semantics are null=preserve existing connections,
	// []=explicitly remove all - a plain slice cannot represent that distinction once
	// marshaled, and omitempty on a non-nil pointer to an empty slice still emits "[]".
	ConnectionIDs *[]string `json:"connection_ids,omitempty"`
	// ConnectionConfigIDs carries federated connection configs. It is set only on a restart that
	// preserves the live connections: otherwise the backend takes the connection_ids list as the
	// whole set, so it is not a configurable input.
	ConnectionConfigIDs *[]string `json:"connection_config_ids,omitempty"`
	// Version is the new version's name; omitted, the backend generates one.
	Version *string `json:"version,omitempty"`
	// CanaryPercent holds the new version at this traffic share; omitted, the rollout completes.
	CanaryPercent *int64                `json:"canary_percent,omitempty"`
	Config        *serviceConfigRequest `json:"config"`
	// RayGCSExternalStorageConfig and TracingConfig are the ray_gcs_external_storage_config and
	// tracing_config attributes as written, or absent when unset. An IN_PLACE update fills an unset
	// one from the live primary version (carryLiveServiceConfigForInPlace).
	RayGCSExternalStorageConfig json.RawMessage `json:"ray_gcs_external_storage_config,omitempty"`
	TracingConfig               json.RawMessage `json:"tracing_config,omitempty"`
}

// serviceConfigRequest is the apply body's `config` (the backend's ServiceConfig). The backend
// stores a sent config whole, with every field this provider does not send reset to its default
// (the router round-trips the request through .dict()/parse_obj, so compose_service's
// exclude_unset excludes nothing). Terraform therefore owns the entire object and sends it on
// every apply.
type serviceConfigRequest struct {
	Access    serviceAccessConfigRequest    `json:"access"`
	Protocols serviceProtocolsConfigRequest `json:"protocols"`
	// EnvVars is read by the cluster manager when it builds a node's Ray environment
	// (cluster_manager_config_service._extract_env_vars_from_job_or_service_spec).
	EnvVars map[string]string `json:"env_vars,omitempty"`
	// TrafficPolicy splits the new version's traffic across its cloud resources; omitted, Anyscale
	// splits evenly. An IN_PLACE apply never sends it (Anyscale ignores it there).
	TrafficPolicy *serviceTrafficPolicyWire `json:"traffic_policy,omitempty"`
}

type serviceAccessConfigRequest struct {
	UseBearerToken bool `json:"use_bearer_token"`
}

// serviceProtocolsConfigRequest carries only gRPC: HTTP keeps the backend default (enabled, port
// 8000), and gRPC keeps its default port (9000), as the CLI does.
type serviceProtocolsConfigRequest struct {
	GRPC serviceGRPCConfigRequest `json:"grpc"`
}

type serviceGRPCConfigRequest struct {
	Enabled      bool     `json:"enabled"`
	ServiceNames []string `json:"service_names"`
}

// serviceMaxGRPCServiceNames is the backend's cap on gRPC service names
// (ApplyProductionServiceV2Model.validate_config): the AWS listener rule allows
// MAX_AWS_RULE_CONDITIONS (5) conditions, RESERVED_AWS_RULE_CONDITIONS (3) are reserved, and the
// bearer-token header check takes one more.
func serviceMaxGRPCServiceNames(bearerAuth bool) int {
	if bearerAuth {
		return 1
	}
	return 2
}

// serviceConfigFromModel builds the apply body's `config`: the one place every service-config
// attribute is mapped.
func serviceConfigFromModel(ctx context.Context, plan *ServiceResourceModel) (*serviceConfigRequest, error) {
	grpcNames := []string{}
	if !plan.GRPCServiceNames.IsNull() && !plan.GRPCServiceNames.IsUnknown() {
		if diags := plan.GRPCServiceNames.ElementsAs(ctx, &grpcNames, false); diags.HasError() {
			return nil, fmt.Errorf("invalid grpc_service_names: %v", diags)
		}
	}
	var envVars map[string]string
	if !plan.EnvVars.IsNull() && !plan.EnvVars.IsUnknown() {
		if diags := plan.EnvVars.ElementsAs(ctx, &envVars, false); diags.HasError() {
			return nil, fmt.Errorf("invalid env_vars: %v", diags)
		}
	}
	trafficPolicy, err := serviceTrafficPolicyRequest(ctx, plan.TrafficPolicy)
	if err != nil {
		return nil, err
	}
	return &serviceConfigRequest{
		EnvVars:       envVars,
		TrafficPolicy: trafficPolicy,
		Access: serviceAccessConfigRequest{
			// Null only for a model that never went through the schema default.
			UseBearerToken: plan.QueryAuthTokenEnabled.IsNull() || plan.QueryAuthTokenEnabled.ValueBool(),
		},
		Protocols: serviceProtocolsConfigRequest{
			GRPC: serviceGRPCConfigRequest{Enabled: len(grpcNames) > 0, ServiceNames: grpcNames},
		},
	}, nil
}

// buildApplyServiceRequest converts a plan/config model into the PUT /apply request body shared
// by Create and Update.
func buildApplyServiceRequest(ctx context.Context, plan *ServiceResourceModel) (*applyServiceRequest, error) {
	rsConfig, err := DynamicToInterface(ctx, plan.RayServeConfig)
	if err != nil {
		return nil, fmt.Errorf("invalid ray_serve_config: %w", err)
	}
	rsConfigJSON, err := json.Marshal(rsConfig)
	if err != nil {
		return nil, fmt.Errorf("failed to marshal ray_serve_config: %w", err)
	}

	body := &applyServiceRequest{
		Name:            plan.Name.ValueString(),
		RayServeConfig:  rsConfigJSON,
		BuildID:         plan.BuildID.ValueString(),
		ComputeConfigID: plan.ComputeConfigID.ValueString(),
	}

	body.Description = plan.Description.ValueStringPointer()

	// Unknown when Optional+Computed and omitted by the user (not yet resolved by the
	// backend) - send nothing and let the backend pick its default project, same as a
	// genuinely-omitted config value. Known on every call after Create resolves it once.
	if !plan.ProjectID.IsNull() && !plan.ProjectID.IsUnknown() {
		projectID := plan.ProjectID.ValueString()
		body.ProjectID = &projectID
	}

	if !plan.RolloutStrategy.IsNull() {
		body.RolloutStrategy = plan.RolloutStrategy.ValueString()
	}

	if !plan.MaxSurgePercent.IsNull() {
		v := int(plan.MaxSurgePercent.ValueInt64())
		body.MaxSurgePercent = &v
	}

	connIDs, diags := connectionIDsToAPI(ctx, plan.ConnectionIDs)
	if diags.HasError() {
		return nil, fmt.Errorf("invalid connection_ids: %v", diags)
	}
	body.ConnectionIDs = connIDs

	// IN_PLACE keeps the primary version's name and ignores this one.
	if !plan.VersionName.IsNull() && !plan.VersionName.IsUnknown() && body.RolloutStrategy != serviceRolloutStrategyInPlace {
		body.Version = plan.VersionName.ValueStringPointer()
	}

	body.Config, err = serviceConfigFromModel(ctx, plan)
	if err != nil {
		return nil, err
	}

	// A set attribute is sent as written. Unset, the key is omitted so Anyscale's default
	// applies; an IN_PLACE update then carries the live value instead (Update).
	if body.RayGCSExternalStorageConfig, err = serviceRayGCSRequest(ctx, plan.RayGCSExternalStorageConfig); err != nil {
		return nil, err
	}
	if body.TracingConfig, err = serviceTracingRequest(ctx, plan.TracingConfig); err != nil {
		return nil, err
	}

	return body, nil
}

// connectionIDsToAPI converts the connection_ids attribute to the *[]string the wire format
// needs, preserving null (preserve existing connections) vs non-null-empty (remove all) - see
// connection_ids' schema MarkdownDescription.
func connectionIDsToAPI(ctx context.Context, list types.List) (*[]string, diag.Diagnostics) {
	if list.IsNull() || list.IsUnknown() {
		return nil, nil
	}

	// Initialized non-nil so an empty HCL list ([]) still marshals to "[]", not "null" -
	// ElementsAs on a zero-element list otherwise leaves a nil slice untouched.
	ids := []string{}
	diags := list.ElementsAs(ctx, &ids, false)
	return &ids, diags
}

// resourceTagsResponse mirrors GET /api/v2/tags/resource's Response[ResourceTagsList] wrapper.
type resourceTagsResponse struct {
	Result struct {
		Tags []struct {
			Key   string `json:"key"`
			Value string `json:"value"`
		} `json:"tags"`
	} `json:"result"`
}

// deleteResourceTagsRequest mirrors DeleteResourceTagsRequest, the body DELETE
// /api/v2/tags/resource expects.
type deleteResourceTagsRequest struct {
	ResourceType string   `json:"resource_type"`
	ResourceID   string   `json:"resource_id"`
	Keys         []string `json:"keys"`
}

// serviceTagsResourceType is the ResourceTagResourceType enum value for services ("service"),
// traced against resource_tags_dao.py - the generic tags system's own resource-type discriminator,
// unrelated to this provider's ServiceResult.
const serviceTagsResourceType = "service"

// tagsMapFromModel converts the tags attribute to a plain Go map, treating null/unknown as
// empty - used for diffing prior vs desired tags in Update, where "no tags configured" and
// "tags explicitly cleared" both mean "nothing should remain".
func tagsMapFromModel(ctx context.Context, m types.Map) (map[string]string, diag.Diagnostics) {
	if m.IsNull() || m.IsUnknown() {
		return map[string]string{}, nil
	}
	tags := make(map[string]string, len(m.Elements()))
	diags := m.ElementsAs(ctx, &tags, false)
	return tags, diags
}

// fetchServiceTags reads a service's tags from the generic tags system (`/api/v2/tags/resource`)
// - a completely separate endpoint from the service GET/list this provider otherwise reads from,
// since the Service read model itself omits tags entirely (traced: BaseProductionServiceV2Model
// has no tags field). Confirmed real and current-generation (api/v2), not assumed.
func fetchServiceTags(ctx context.Context, client *Client, serviceID string) (map[string]string, error) {
	path := fmt.Sprintf("/api/v2/tags/resource?resource_type=%s&resource_id=%s",
		serviceTagsResourceType, url.QueryEscape(serviceID))

	tagsResp, err := DoRequestAndParse[resourceTagsResponse](ctx, client, "GET", path, nil, http.StatusOK)
	if err != nil {
		return nil, fmt.Errorf("failed to fetch service tags: %w", err)
	}

	tags := make(map[string]string, len(tagsResp.Result.Tags))
	for _, t := range tagsResp.Result.Tags {
		tags[t.Key] = t.Value
	}
	return tags, nil
}

// removedTagKeys returns the keys present in oldTags but absent from newTags - a pure,
// independently-testable predicate for reconcileServiceTags, mirroring
// evaluateServiceState's split between predicate and effectful caller.
func removedTagKeys(oldTags, newTags map[string]string) []string {
	var removed []string
	for k := range oldTags {
		if _, stillPresent := newTags[k]; !stillPresent {
			removed = append(removed, k)
		}
	}
	return removed
}

// upsertResourceTagsRequest mirrors UpsertResourceTagsRequest, the body PUT
// /api/v2/tags/resource expects.
type upsertResourceTagsRequest struct {
	ResourceType string            `json:"resource_type"`
	ResourceID   string            `json:"resource_id"`
	Tags         map[string]string `json:"tags"`
}

// reconcileServiceTags deletes any tag key present in oldTags but absent from newTags - the
// delete half of syncServiceTags, split out because it is independently useful (e.g. Create
// calling it with an empty oldTags is always a no-op, cheap to keep symmetric with Update).
//
// This half exists because the tags system has no replace-all endpoint (traced:
// ResourceTagsDAO.upsert_tags/upsert_resource_tags only add/update keys present in the request -
// `if not tags: return []` short-circuits an empty map as a no-op rather than clearing existing
// tags). Without it, removing a key from `tags` in HCL would upsert nothing, Read would keep
// observing the stale key via fetchServiceTags, and the plan would want to remove it again on
// every subsequent apply - a permanent, unfixable-via-apply diff, which is worse than not
// tracking tags at all.
func reconcileServiceTags(ctx context.Context, client *Client, serviceID string, oldTags, newTags map[string]string) error {
	keys := removedTagKeys(oldTags, newTags)
	if len(keys) == 0 {
		return nil
	}

	body, err := MarshalRequestBody(deleteResourceTagsRequest{
		ResourceType: serviceTagsResourceType,
		ResourceID:   serviceID,
		Keys:         keys,
	})
	if err != nil {
		return fmt.Errorf("failed to marshal tag deletion request: %w", err)
	}

	if _, err := DoRequestRaw(ctx, client, "DELETE", "/api/v2/tags/resource", body, http.StatusOK); err != nil {
		return fmt.Errorf("failed to delete removed tags %v: %w", keys, err)
	}
	return nil
}

// upsertServiceTagsMap adds/updates every key in tags (a harmless no-op for any key whose value
// is unchanged) - the upsert half of syncServiceTags. A no-op on an empty map (nothing to add).
func upsertServiceTagsMap(ctx context.Context, client *Client, serviceID string, tags map[string]string) error {
	if len(tags) == 0 {
		return nil
	}

	body, err := MarshalRequestBody(upsertResourceTagsRequest{
		ResourceType: serviceTagsResourceType,
		ResourceID:   serviceID,
		Tags:         tags,
	})
	if err != nil {
		return fmt.Errorf("failed to marshal tag upsert request: %w", err)
	}

	if _, err := DoRequestRaw(ctx, client, "PUT", "/api/v2/tags/resource", body, http.StatusOK, http.StatusNoContent); err != nil {
		return fmt.Errorf("failed to upsert tags: %w", err)
	}
	return nil
}

// syncServiceTags reconciles a service's tags to exactly match newTags: deletes anything
// removed, then upserts everything desired. Called independently of whether a deploy happens
// - unlike ray_serve_config/build_id/compute_config_id, tags live in a
// system with no version/rollout concept at all, so a tags-only change must not trigger a
// PUT /apply + rollout wait on an otherwise-unchanged, healthy running service.
func syncServiceTags(ctx context.Context, client *Client, serviceID string, oldTags, newTags map[string]string) error {
	if err := reconcileServiceTags(ctx, client, serviceID, oldTags, newTags); err != nil {
		return err
	}
	return upsertServiceTagsMap(ctx, client, serviceID, newTags)
}

// refreshServiceTagsIntoModel fetches a service's current tags and overwrites *target with them
// - but only when the fetch found at least one tag. An empty result is genuinely ambiguous
// between "no tags were ever configured" (target should stay null) and "tags were explicitly
// set to {}" (target should stay a real, empty, non-null map) - the tags system has no way to
// distinguish those two states, so this leaves *target untouched rather than collapsing a
// legitimate empty map to null or vice versa. A fetch failure is logged and non-fatal (tolerates
// this secondary call failing without losing the rest of a Create/Read/Update), matching this
// provider's tolerant-secondary-fetch convention elsewhere.
func refreshServiceTagsIntoModel(ctx context.Context, client *Client, serviceID string, target *types.Map) {
	tags, err := fetchServiceTags(ctx, client, serviceID)
	if err != nil {
		tflog.Warn(ctx, "Failed to refresh service tags, leaving prior value", map[string]any{
			"service_id": serviceID, "error": err.Error(),
		})
		return
	}

	if len(tags) == 0 {
		// An empty *fetch* is still ambiguous (see doc comment above),
		// but *target already resolves that ambiguity for us - if it was null (never
		// configured), leave it null; otherwise it was a real (possibly non-empty) map, so
		// collapse it to a real empty map rather than leaving a stale non-empty value in place.
		// This is what catches full-removal-of-all-tags-out-of-band as drift; a partial removal
		// was already caught by the non-empty branch below.
		if target.IsNull() {
			return
		}
		emptyValue, diags := types.MapValueFrom(ctx, types.StringType, map[string]string{})
		if diags.HasError() {
			tflog.Warn(ctx, "Failed to build empty tags map, leaving prior value", map[string]any{"service_id": serviceID})
			return
		}
		*target = emptyValue
		return
	}

	tagsValue, diags := types.MapValueFrom(ctx, types.StringType, tags)
	if diags.HasError() {
		tflog.Warn(ctx, "Failed to convert fetched service tags, leaving prior value", map[string]any{"service_id": serviceID})
		return
	}
	*target = tagsValue
}

// existingServiceMatch identifies one Create-adoption-guard collision - both fields are named
// in the resulting error so the fix is self-service even in the
// broader, project_id-omitted search (see findExistingServiceIDs' own doc comment).
type existingServiceMatch struct {
	ID        string
	ProjectID string
}

// findExistingServiceIDs lists services matching (name, project_id) for the Create-adoption
// guard. Unlike ServiceDataSource.findServiceByName, this returns every matching ID rather than
// resolving/erroring internally - Create decides that any match at all is a hard stop.
//
// If projectID is empty (the user omitted project_id, letting the backend resolve a default -
// see project_id's schema MarkdownDescription), this can only filter by name across every
// project the token can see, which is broader than what the backend will actually collide
// against once it resolves a specific default project. This over-blocks rather than
// under-checks: a false-positive block on an unrelated same-named service in another project is
// judged safer than silently adopting a real collision, consistent with why this guard exists.
func findExistingServiceIDs(ctx context.Context, client *Client, name, projectID, archiveStatus string) ([]existingServiceMatch, error) {
	params := url.Values{}
	params.Add("name", name)
	if projectID != "" {
		params.Add("project_id", projectID)
	}
	if archiveStatus != "" {
		params.Add("archive_status", archiveStatus)
	}

	results, err := listServices(ctx, client, params)
	if err != nil {
		return nil, fmt.Errorf("failed to list services: %w", err)
	}

	var matches []existingServiceMatch
	for _, s := range results {
		if s.Name != name {
			continue
		}
		if projectID != "" && s.ProjectID != projectID {
			continue
		}
		matches = append(matches, existingServiceMatch{ID: s.ID, ProjectID: s.ProjectID})
	}
	return matches, nil
}

// populateServiceResourceModelComputed maps a ServiceResult into the resource model's computed
// output fields ONLY (not the authored inputs - callers handle those). Delegates to the SAME
// service_conversion.go helpers the anyscale_service/anyscale_services data sources use
// (serviceVersionResultToModel, serviceObservabilityURLsToModel, serviceStatusChecklistToModel)
// rather than re-implementing the mapping, so this resource inherits their null-vs-empty and
// enum discipline instead of re-litigating it.
func populateServiceResourceModelComputed(ctx context.Context, m *ServiceResourceModel, s *ServiceResult) diag.Diagnostics {
	var diags diag.Diagnostics

	m.ID = types.StringValue(s.ID)
	m.CloudID = types.StringValue(s.CloudID)
	m.Hostname = types.StringValue(s.Hostname)
	m.BaseURL = types.StringValue(s.BaseURL)
	m.CurrentState = types.StringValue(s.CurrentState)
	m.GoalState = types.StringValue(s.GoalState)
	m.CreatorID = types.StringValue(s.CreatorID)
	m.CreatedAt = types.StringValue(s.CreatedAt)
	m.EndedAt = types.StringPointerValue(s.EndedAt)
	m.IsMultiVersion = types.BoolValue(s.IsMultiVersion)
	m.AutoRolloutEnabled = types.BoolValue(s.AutoRolloutEnabled)
	m.ErrorMessage = types.StringPointerValue(s.ErrorMessage)

	obsURLsObj, obsDiags := serviceObservabilityURLsToObject(ctx, s.ServiceObservabilityURLs)
	diags.Append(obsDiags...)
	m.ServiceObservabilityURLs = obsURLsObj

	// primary_version can be genuinely wire-null (a service still STARTING, before any version
	// has ever gone healthy - confirmed via a real CI acceptance-test crash, see models.go's
	// ServiceResult.PrimaryVersion doc comment). types.Object represents that null cleanly; do
	// NOT synthesize a fake empty-string version instead.
	primaryObj, primaryObjDiags := serviceVersionObject(ctx, s.PrimaryVersion)
	diags.Append(primaryObjDiags...)
	m.PrimaryVersion = primaryObj

	canaryObj, canaryObjDiags := serviceVersionObject(ctx, s.CanaryVersion)
	diags.Append(canaryObjDiags...)
	m.CanaryVersion = canaryObj

	if checklist := serviceStatusChecklistToModel(s.ServiceStatusChecklist); checklist != nil {
		checklistObj, chkDiags := types.ObjectValueFrom(ctx, serviceStatusChecklistAttrTypes, *checklist)
		diags.Append(chkDiags...)
		m.ServiceStatusChecklist = checklistObj
	} else {
		m.ServiceStatusChecklist = types.ObjectNull(serviceStatusChecklistAttrTypes)
	}

	return diags
}
