package provider

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework-jsontypes/jsontypes"
	"github.com/hashicorp/terraform-plugin-framework-validators/int64validator"
	"github.com/hashicorp/terraform-plugin-framework-validators/setvalidator"
	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/int64default"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/setdefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/setplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringdefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-log/tflog"
)

var (
	_ resource.Resource                = &WarmPoolResource{}
	_ resource.ResourceWithConfigure   = &WarmPoolResource{}
	_ resource.ResourceWithImportState = &WarmPoolResource{}
)

// NewWarmPoolResource creates a new warm pool resource.
func NewWarmPoolResource() resource.Resource {
	return &WarmPoolResource{}
}

// WarmPoolResource manages one warm pool of a cloud.
type WarmPoolResource struct {
	client *Client
}

// WarmPoolResourceModel describes the resource data model.
type WarmPoolResourceModel struct {
	ID                     types.String         `tfsdk:"id"`
	CloudID                types.String         `tfsdk:"cloud_id"`
	Name                   types.String         `tfsdk:"name"`
	InstanceType           types.String         `tfsdk:"instance_type"`
	CloudResource          types.String         `tfsdk:"cloud_resource"`
	CloudResourceID        types.String         `tfsdk:"cloud_resource_id"`
	Market                 types.String         `tfsdk:"market"`
	Zones                  types.Set            `tfsdk:"zones"`
	AdvancedInstanceConfig jsontypes.Normalized `tfsdk:"advanced_instance_config"`
	IdleTimeoutSeconds     types.Int64          `tfsdk:"idle_timeout_seconds"`
	MaxHostAgeSeconds      types.Int64          `tfsdk:"max_host_age_seconds"`
}

func (r *WarmPoolResource) Metadata(ctx context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_warm_pool"
}

func (r *WarmPoolResource) Schema(ctx context.Context, req resource.SchemaRequest, resp *resource.SchemaResponse) {
	replace := []planmodifier.String{stringplanmodifier.RequiresReplace()}
	resp.Schema = schema.Schema{
		MarkdownDescription: "Manages a warm pool: VM hosts of one instance type that a cloud keeps for reuse. " +
			"Nothing pre-warms a pool. A host stays after its node ends, up to `idle_timeout_seconds`, and is retired past `max_host_age_seconds`, so a later node whose node group names the pool can start on it. " +
			"A compute config refers to a pool by its name. " +
			"Only `idle_timeout_seconds` and `max_host_age_seconds` change in place; changing any other argument replaces the pool. " +
			"Deleting a pool terminates its idle hosts, and each busy host once its node ends. " +
			"The API rejects pools on Anyscale-hosted clouds, on clouds that do not run on VMs or are not AWS or GCP, and for instance types that use an old GCP GPU name. " +
			"This resource wraps an Anyscale feature in beta; it may change.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "The warm pool ID.",
				PlanModifiers:       []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"cloud_id": schema.StringAttribute{
				Required:            true,
				MarkdownDescription: "The ID of the cloud that holds the pool (`cld_...`).",
				PlanModifiers:       replace,
			},
			"name": schema.StringAttribute{
				Required:            true,
				MarkdownDescription: "The pool's name, unique in the cloud: up to 63 lowercase letters, digits and hyphens, starting and ending with a letter or digit, and not the reserved name `new`. Node groups select the pool by this name. A pool re-created outside Terraform under the same name is a different pool: Terraform drops the old entry on the next plan, and apply fails until you rename it or import the replacement.",
				PlanModifiers:       replace,
				Validators: []validator.String{
					stringvalidator.RegexMatches(warmPoolNamePattern, warmPoolNameRule),
					stringvalidator.NoneOf("new"),
				},
			},
			"instance_type": schema.StringAttribute{
				Required:            true,
				MarkdownDescription: "The pool's host instance type, such as `g5.xlarge`. A node group that names this pool must set `instance_type` to the same value.",
				PlanModifiers:       replace,
				Validators:          []validator.String{stringvalidator.RegexMatches(warmPoolOneWordPattern, "must be one word with no spaces")},
			},
			"cloud_resource": schema.StringAttribute{
				Optional:            true,
				Computed:            true,
				MarkdownDescription: "The name of the cloud resource the hosts launch in. Omit it when only one of the cloud's cloud resources can hold a pool; the API then picks it and this reports its name.",
				PlanModifiers:       []planmodifier.String{stringplanmodifier.UseStateForUnknown(), stringplanmodifier.RequiresReplace()},
			},
			"cloud_resource_id": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "The ID of the cloud resource the hosts launch in.",
				PlanModifiers:       []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"market": schema.StringAttribute{
				Optional:            true,
				Computed:            true,
				Default:             stringdefault.StaticString("ON_DEMAND"),
				MarkdownDescription: "`ON_DEMAND` (default) or `SPOT`. A head node cannot use a spot pool.",
				PlanModifiers:       replace,
				Validators:          []validator.String{stringvalidator.OneOf("ON_DEMAND", "SPOT")},
			},
			"zones": schema.SetAttribute{
				Optional:            true,
				Computed:            true,
				ElementType:         types.StringType,
				Default:             setdefault.StaticValue(types.SetValueMust(types.StringType, []attr.Value{})),
				MarkdownDescription: "The zones the hosts may launch in. Empty (default) lets the scheduler choose.",
				PlanModifiers:       []planmodifier.Set{setplanmodifier.RequiresReplace()},
				Validators:          []validator.Set{setvalidator.ValueStringsAre(stringvalidator.RegexMatches(warmPoolOneWordPattern, "must be one word with no spaces"))},
			},
			"advanced_instance_config": schema.StringAttribute{
				Optional:            true,
				CustomType:          jsontypes.NormalizedType{},
				MarkdownDescription: "Default cloud launch settings for the hosts, as JSON (use `jsonencode()`), including a capacity reservation or capacity block. It cannot set the instance type, market or zone. Must not be an empty object; omit it instead.",
				PlanModifiers:       replace,
				Validators:          []validator.String{nonEmptyJSONObjectValidator{attrName: "advanced_instance_config"}},
			},
			"idle_timeout_seconds": schema.Int64Attribute{
				Optional:            true,
				Computed:            true,
				Default:             int64default.StaticInt64(600),
				MarkdownDescription: "How long a host may run without a node before it is terminated, from 0 (as soon as it is idle) to 86400. Defaults to 600.",
				Validators:          []validator.Int64{int64validator.Between(0, 86400)},
			},
			"max_host_age_seconds": schema.Int64Attribute{
				Optional:            true,
				MarkdownDescription: "A host older than this is terminated the next time it is idle. No limit when unset.",
				Validators:          []validator.Int64{int64validator.Between(1, 2147483647)},
			},
		},
	}
}

func (r *WarmPoolResource) Configure(ctx context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	if client, ok := clientFromProviderData(req.ProviderData, "Unexpected Resource Configure Type", &resp.Diagnostics); ok {
		r.client = client
	}
}

func (r *WarmPoolResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan WarmPoolResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	body, ok := plan.toRequest(ctx, &resp.Diagnostics, true)
	if !ok {
		return
	}
	pool, err := createWarmPool(ctx, r.client, plan.CloudID.ValueString(), body)
	if err != nil {
		AddAPIError(&resp.Diagnostics, "create warm pool", err)
		return
	}
	tflog.Info(ctx, "Warm pool created", map[string]any{"warm_pool_id": pool.ID})
	resp.Diagnostics.Append(plan.fromAPI(ctx, pool, r.cloudResourceName(ctx, pool))...)
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

func (r *WarmPoolResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state WarmPoolResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	pool, err := getWarmPool(ctx, r.client, state.CloudID.ValueString(), state.Name.ValueString())
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			tflog.Warn(ctx, "Warm pool not found, removing from state", map[string]any{"name": state.Name.ValueString()})
			resp.State.RemoveResource(ctx)
			return
		}
		AddAPIError(&resp.Diagnostics, "read warm pool", err)
		return
	}
	// Pools are addressed by name, so a pool deleted and re-created under the
	// same name is a different pool. Adopting it would point later updates and
	// deletes at a pool this state never created. A first import has no ID and
	// adopts.
	if !state.ID.IsNull() && state.ID.ValueString() != pool.ID {
		resp.Diagnostics.AddWarning("Warm Pool Was Replaced Outside Terraform",
			fmt.Sprintf("Warm pool %q in state has ID %s, but the pool of that name is now %s. Applying the configuration fails while that pool holds the name: rename the pool in the configuration, or, to manage the replacement, run `terraform state rm <resource address>` if the old entry is still in state, then `terraform import <resource address> %s/%s`.",
				state.Name.ValueString(), state.ID.ValueString(), pool.ID, pool.CloudID, pool.Name))
		resp.State.RemoveResource(ctx)
		return
	}
	resp.Diagnostics.Append(state.fromAPI(ctx, pool, r.cloudResourceName(ctx, pool))...)
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

// currentPoolMatches reads the pool of the state's name and reports whether it
// still has the state's ID. gone is true when no pool has the name.
func (r *WarmPoolResource) currentPoolMatches(ctx context.Context, state WarmPoolResourceModel) (current *warmPoolAPI, gone bool, err error) {
	pool, err := getWarmPool(ctx, r.client, state.CloudID.ValueString(), state.Name.ValueString())
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return nil, true, nil
		}
		return nil, false, err
	}
	return pool, false, nil
}

func (r *WarmPoolResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan, state WarmPoolResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	// Only the two limits can change; the rest of the body must repeat the
	// pool as it is, or the API answers 409 (for example, a changed
	// instance_type). The body carries no name: the path has it.
	current, gone, err := r.currentPoolMatches(ctx, state)
	switch {
	case err != nil:
		AddAPIError(&resp.Diagnostics, "read warm pool before update", err)
		return
	case gone:
		resp.Diagnostics.AddError("Warm Pool No Longer Exists",
			fmt.Sprintf("Warm pool %q (%s) was deleted outside Terraform. Run terraform plan again to create it.", state.Name.ValueString(), state.ID.ValueString()))
		return
	case current.ID != state.ID.ValueString():
		resp.Diagnostics.AddError("Warm Pool Was Replaced Outside Terraform",
			fmt.Sprintf("Warm pool %q in state has ID %s, but the pool of that name is now %s. Nothing was changed. Rename the pool in the configuration, or, to manage the replacement, run `terraform state rm <resource address>` first, then `terraform import <resource address> %s/%s`.",
				state.Name.ValueString(), state.ID.ValueString(), current.ID, current.CloudID, current.Name))
		return
	}
	body, ok := plan.toRequest(ctx, &resp.Diagnostics, false)
	if !ok {
		return
	}
	resourceID := state.CloudResourceID.ValueString()
	body.CloudResource = &resourceID
	pool, err := applyWarmPool(ctx, r.client, state.CloudID.ValueString(), state.Name.ValueString(), body)
	if err != nil {
		AddAPIError(&resp.Diagnostics, "update warm pool", err)
		return
	}
	resp.Diagnostics.Append(plan.fromAPI(ctx, pool, r.cloudResourceName(ctx, pool))...)
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

func (r *WarmPoolResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state WarmPoolResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	current, gone, err := r.currentPoolMatches(ctx, state)
	switch {
	case err != nil:
		AddAPIError(&resp.Diagnostics, "read warm pool before delete", err)
		return
	case gone:
		return
	case current.ID != state.ID.ValueString():
		resp.Diagnostics.AddWarning("Warm Pool Was Replaced Outside Terraform",
			fmt.Sprintf("Warm pool %q in state has ID %s, but the pool of that name is now %s. The pool in state is already gone, so nothing was deleted.",
				state.Name.ValueString(), state.ID.ValueString(), current.ID))
		return
	}
	if err := deleteWarmPool(ctx, r.client, state.CloudID.ValueString(), state.Name.ValueString()); err != nil {
		if errors.Is(err, ErrNotFound) {
			return
		}
		AddAPIError(&resp.Diagnostics, "delete warm pool", err)
	}
}

func (r *WarmPoolResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	cloudID, name, ok := strings.Cut(req.ID, "/")
	if !ok || cloudID == "" || name == "" || strings.Contains(name, "/") {
		AddConfigError(&resp.Diagnostics, "Invalid Warm Pool Import ID",
			fmt.Sprintf("Expected <cloud_id>/<pool_name>, got %q.", req.ID))
		return
	}
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("cloud_id"), cloudID)...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("name"), name)...)
}

// toRequest builds the create or apply body from the plan.
func (m *WarmPoolResourceModel) toRequest(ctx context.Context, diags *diag.Diagnostics, create bool) (warmPoolSettingsRequest, bool) {
	req := warmPoolSettingsRequest{
		InstanceType:       m.InstanceType.ValueString(),
		Market:             m.Market.ValueString(),
		Zones:              []string{},
		IdleTimeoutSeconds: m.IdleTimeoutSeconds.ValueInt64(),
	}
	if create {
		req.Name = m.Name.ValueString()
	}
	if !m.CloudResource.IsNull() && !m.CloudResource.IsUnknown() {
		v := m.CloudResource.ValueString()
		req.CloudResource = &v
	}
	diags.Append(m.Zones.ElementsAs(ctx, &req.Zones, false)...)
	if !m.MaxHostAgeSeconds.IsNull() {
		v := m.MaxHostAgeSeconds.ValueInt64()
		req.MaxHostAgeSeconds = &v
	}
	if !m.AdvancedInstanceConfig.IsNull() && !m.AdvancedInstanceConfig.IsUnknown() {
		if err := json.Unmarshal([]byte(m.AdvancedInstanceConfig.ValueString()), &req.AdvancedInstanceConfig); err != nil {
			AddConfigError(diags, "Invalid advanced_instance_config", err.Error())
		}
	}
	return req, !diags.HasError()
}

// fromAPI copies the pool into the model. cloud_resource keeps the value in
// config or state; it is filled from the pool only when unset (omitted in
// config, or just imported).
func (m *WarmPoolResourceModel) fromAPI(ctx context.Context, pool *warmPoolAPI, cloudResourceName *string) diag.Diagnostics {
	var diags diag.Diagnostics
	m.ID = types.StringValue(pool.ID)
	m.CloudID = types.StringValue(pool.CloudID)
	m.Name = types.StringValue(pool.Name)
	m.InstanceType = types.StringValue(pool.InstanceType)
	m.CloudResourceID = types.StringValue(pool.CloudResourceID)
	if m.CloudResource.IsNull() || m.CloudResource.IsUnknown() {
		m.CloudResource = types.StringPointerValue(cloudResourceName)
	}
	m.Market = types.StringValue(pool.Market)
	zones := make([]attr.Value, 0, len(pool.Zones))
	for _, z := range pool.Zones {
		zones = append(zones, types.StringValue(z))
	}
	var zd diag.Diagnostics
	m.Zones, zd = types.SetValue(types.StringType, zones)
	diags.Append(zd...)
	cfg, err := warmPoolAdvancedConfigJSON(pool.AdvancedInstanceConfig)
	if err != nil {
		diags.AddError("Invalid advanced_instance_config from API", err.Error())
	}
	if cfg == nil {
		m.AdvancedInstanceConfig = jsontypes.NewNormalizedNull()
	} else if m.AdvancedInstanceConfig.IsNull() || m.AdvancedInstanceConfig.IsUnknown() {
		m.AdvancedInstanceConfig = jsontypes.NewNormalizedValue(*cfg)
	} else if eq, _ := m.AdvancedInstanceConfig.StringSemanticEquals(ctx, jsontypes.NewNormalizedValue(*cfg)); !eq {
		m.AdvancedInstanceConfig = jsontypes.NewNormalizedValue(*cfg)
	}
	m.IdleTimeoutSeconds = types.Int64Value(pool.IdleTimeoutSeconds)
	m.MaxHostAgeSeconds = types.Int64PointerValue(pool.MaxHostAgeSeconds)
	return diags
}

// cloudResourceName is the pool's cloud resource name: the pool's own, or the
// one the cloud's warm pool cloud resource list gives for its ID. Nil when
// neither names it.
func (r *WarmPoolResource) cloudResourceName(ctx context.Context, pool *warmPoolAPI) *string {
	if pool.CloudResourceName != nil && *pool.CloudResourceName != "" {
		return pool.CloudResourceName
	}
	resources, err := listWarmPoolCloudResources(ctx, r.client, pool.CloudID)
	if err != nil {
		tflog.Warn(ctx, "Could not look up the warm pool's cloud resource name", map[string]any{"error": err.Error()})
		return nil
	}
	for _, cr := range resources {
		if cr.ID == pool.CloudResourceID && cr.Name != nil && *cr.Name != "" {
			return cr.Name
		}
	}
	return nil
}

var (
	warmPoolOneWordPattern = regexp.MustCompile(`^\S+$`)
)
