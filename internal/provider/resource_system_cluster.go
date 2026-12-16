package provider

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/hashicorp/terraform-plugin-framework-timeouts/resource/timeouts"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/booldefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-log/tflog"
)

// defaultSystemClusterCreateTimeout is sized against a live smoke
// test (~49s to reach Running on the static fixture cloud) with generous
// real-world headroom - see the timeouts block's CreateDescription.
const defaultSystemClusterCreateTimeout = 20 * time.Minute

// defaultSystemClusterDeleteTimeout bounds destroy's wait for the cluster to read Terminated.
// A real terminate takes about 30 seconds; the rest is headroom.
const defaultSystemClusterDeleteTimeout = 10 * time.Minute

// systemClusterStateTerminated is the state Delete waits for.
const systemClusterStateTerminated = "Terminated"

// Ensure provider defined types fully satisfy framework interfaces.
var (
	_ resource.Resource                 = &SystemClusterResource{}
	_ resource.ResourceWithConfigure    = &SystemClusterResource{}
	_ resource.ResourceWithImportState  = &SystemClusterResource{}
	_ resource.ResourceWithUpgradeState = &SystemClusterResource{}
)

// NewSystemClusterResource creates a new System Cluster resource. Named
// SystemClusterResource/SystemClusterResourceModel (not a bare
// "SystemCluster*" prefix) to stay clearly distinct from
// CloudResourceModel's EnableSystemCluster-shaped history - see the design
// record for the naming-collision ruling.
func NewSystemClusterResource() resource.Resource {
	return &SystemClusterResource{}
}

// SystemClusterResource defines the resource implementation.
type SystemClusterResource struct {
	client *Client
}

// SystemClusterResourceModel describes the resource data model. Shared with
// the data source (data_source_system_cluster.go) since both surface the
// same observed fields.
type SystemClusterResourceModel struct {
	ID                 types.String   `tfsdk:"id"`
	CloudID            types.String   `tfsdk:"cloud_id"`
	ClusterID          types.String   `tfsdk:"cluster_id"`
	State              types.String   `tfsdk:"state"`
	IsEnabled          types.Bool     `tfsdk:"is_enabled"`
	WorkloadServiceURL types.String   `tfsdk:"workload_service_url"`
	TerminateOnDestroy types.Bool     `tfsdk:"terminate_on_destroy"`
	Timeouts           timeouts.Value `tfsdk:"timeouts"`
}

func (r *SystemClusterResource) Metadata(ctx context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_system_cluster"
}

func (r *SystemClusterResource) Schema(ctx context.Context, req resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Version: 1,
		MarkdownDescription: `Enables and starts the System Cluster for an Anyscale Cloud - the always-on cluster that backs the task and actor observability dashboards - and waits until it reaches ` + "`Running`" + `. Only creation does this: a later apply does not restart a cluster that has since terminated (use ` + "`terraform apply -replace`" + `).

This resource manages the System Cluster of the cloud's primary ` + "`anyscale_cloud_resource`" + `. A secondary cloud resource has its own System Cluster only if Anyscale has enabled multi-resource support for the cloud. Terraform cannot see that setting, so this resource does not manage those clusters.

~> **` + "`terraform destroy`" + ` stops the System Cluster.** It turns off the cloud's System Cluster and terminates it, then waits until it has stopped (up to ` + "`timeouts.delete`" + `, default 10 minutes). Turning it off applies to the whole cloud, so neither the dashboards nor Anyscale restart it afterward. To leave it running, set ` + "`terminate_on_destroy = false`" + `. To stop managing it in Terraform without stopping it, use a ` + "`removed`" + ` block with ` + "`destroy = false`" + `.`,
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				Computed: true,
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
				},
				MarkdownDescription: "Mirrors `cloud_id`. Present for import/tooling convention; use `cloud_id` for the real identity.",
			},
			"cloud_id": schema.StringAttribute{
				Required: true,
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.RequiresReplace(),
				},
				MarkdownDescription: "The ID of the Anyscale Cloud whose System Cluster this resource manages (its primary `anyscale_cloud_resource` - see the top-level description). Changing this value replaces the resource.",
			},
			"cluster_id": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "The System Cluster's identifier. Null until the cluster has been created.",
			},
			"state": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "The System Cluster's current status (e.g. `Running`, `StartingUp`, `Terminated`, `Terminating`, `StartupErrored`), which Terraform reads again on every plan and apply. If the cluster is terminated outside Terraform, from the console, the CLI, or an idle timeout Anyscale sets for the cloud, this shows `Terminated` and Terraform does not restart it; run `terraform apply -replace` to start it again.",
			},
			"is_enabled": schema.BoolAttribute{
				Computed:            true,
				MarkdownDescription: "Whether the System Cluster is enabled for this cloud. `true` after create; becomes `false` if the cluster is disabled outside Terraform. `true` with a non-running `state` is valid (enabled, then terminated).",
			},
			"terminate_on_destroy": schema.BoolAttribute{
				Optional:            true,
				Computed:            true,
				Default:             booldefault.StaticBool(true),
				MarkdownDescription: "Whether `terraform destroy` turns off and terminates the System Cluster. Defaults to `true`. Set `false` to leave it running when this resource is destroyed or replaced.",
			},
			"workload_service_url": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "The URL the observability dashboards use to reach this System Cluster. Null until the cluster has been created and Anyscale has assigned the URL.",
			},
		},
		Blocks: map[string]schema.Block{
			"timeouts": timeouts.Block(ctx, timeouts.Opts{
				Create:            true,
				CreateDescription: "Maximum time to wait for the System Cluster to reach `Running` after create (e.g. `10m`, `30m`). Defaults to `20m`. Controls only how long Terraform waits; never sent to Anyscale.",
				Delete:            true,
				DeleteDescription: "Maximum time to wait for the System Cluster to reach `Terminated` on destroy. Defaults to `10m`. Applies only when `terminate_on_destroy` is `true`; controls only how long Terraform waits.",
			}),
		},
	}
}

func (r *SystemClusterResource) Configure(ctx context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	if client, ok := clientFromProviderData(req.ProviderData, "Unexpected Resource Configure Type", &resp.Diagnostics); ok {
		r.client = client
	}
}

// Create ensures the System Cluster is enabled and running: enable, wait for
// that enable to actually propagate, THEN start. Both orderings matter:
// starting a disabled cluster is a silent no-op, and starting immediately
// after enable with no propagation check can ALSO silently no-op even when
// is_enabled will shortly read true - a cloud's first-ever enable commits
// across two separate backend transactions, and a start request landing in
// that gap reads the pre-commit false value. Persist state immediately once
// cluster_id is known (before the poll, so a later timeout/failure never
// orphans a real backend cluster with zero Terraform record - mirrors
// resource_service.go's Create), then poll to Running.
func (r *SystemClusterResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan SystemClusterResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}

	timeout, diags := plan.Timeouts.Create(ctx, defaultSystemClusterCreateTimeout)
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}

	cloudID := plan.CloudID.ValueString()

	tflog.Info(ctx, "Enabling System Cluster", map[string]any{"cloud_id": cloudID})
	if err := enableSystemCluster(ctx, r.client, cloudID, true); err != nil {
		AddAPIError(&resp.Diagnostics, "enable system cluster", err)
		return
	}

	tflog.Info(ctx, "Waiting for System Cluster enable to propagate", map[string]any{"cloud_id": cloudID})
	if err := waitForSystemClusterEnabled(ctx, r.client, cloudID, defaultEnabledPropagationTimeout); err != nil {
		AddAPIError(&resp.Diagnostics, "wait for system cluster enable to propagate", err)
		return
	}

	tflog.Info(ctx, "Starting System Cluster", map[string]any{"cloud_id": cloudID})
	started, err := describeSystemWorkload(ctx, r.client, cloudID, true)
	if err != nil {
		AddAPIError(&resp.Diagnostics, "start system cluster", err)
		return
	}

	populateSystemClusterResourceModel(&plan, started)
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}

	final, err := waitForSystemClusterState(ctx, r.client, cloudID, systemClusterStateRunning, timeout)
	if final != nil {
		populateSystemClusterResourceModel(&plan, final)
		resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
	}
	if err != nil {
		AddAPIError(&resp.Diagnostics, "wait for system cluster to start", err)
		return
	}
}

// Read is the side-effect-free two-call oracle+status flow: decorated_sessions
// (via findSystemWorkloadCluster) confirms existence without ever risking the
// create-on-read hazard (which only fires when no cluster yet exists);
// describeSystemWorkload with startCluster=false is then safe unconditionally,
// since existence is already confirmed. Not-found removes the resource from
// state, mirroring resource_service.go's 404 handling - a System Cluster
// whose underlying session is gone entirely (not just Terminated, which
// decorated_sessions still finds) is a heavier drift than this resource's
// reflect-only design covers.
func (r *SystemClusterResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state SystemClusterResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	cloudID := state.CloudID.ValueString()

	found, err := findSystemWorkloadCluster(ctx, r.client, cloudID)
	if err != nil {
		AddAPIError(&resp.Diagnostics, "check for system cluster", err)
		return
	}
	if found == nil {
		tflog.Warn(ctx, "System Cluster not found, removing from state", map[string]any{"cloud_id": cloudID})
		resp.State.RemoveResource(ctx)
		return
	}

	described, err := describeSystemWorkload(ctx, r.client, cloudID, false)
	if err != nil {
		AddAPIError(&resp.Diagnostics, "read system cluster", err)
		return
	}

	populateSystemClusterResourceModel(&state, described)
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

// Update runs for a timeouts-only or terminate_on_destroy change (cloud_id is
// RequiresReplace), so it needs no enable/start call, just an accurate refresh of the Computed
// fields alongside adopting the new configured values.
func (r *SystemClusterResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan SystemClusterResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}

	cloudID := plan.CloudID.ValueString()

	found, err := findSystemWorkloadCluster(ctx, r.client, cloudID)
	if err != nil {
		AddAPIError(&resp.Diagnostics, "check for system cluster", err)
		return
	}
	if found == nil {
		AddAPIError(&resp.Diagnostics, "update system cluster", fmt.Errorf("system cluster for cloud %s was not found - it may have been removed outside Terraform; re-import or replace this resource", cloudID))
		return
	}

	described, err := describeSystemWorkload(ctx, r.client, cloudID, false)
	if err != nil {
		AddAPIError(&resp.Diagnostics, "read system cluster", err)
		return
	}

	populateSystemClusterResourceModel(&plan, described)
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

// Delete turns the cloud's System Cluster off and terminates it, then waits for Terminated,
// when terminate_on_destroy is true. A null or false value leaves the cluster running and only
// drops the resource from state: null is state written before terminate_on_destroy existed, and
// it keeps that destroy behavior until the owner applies the plan that sets the attribute.
//
// Order matters. Disabling first stops anything from restarting the cluster once it is
// terminated: the keepalive reconciler and the console's observability pages both call describe
// with start_cluster=true, which revives a terminated cluster of an enabled cloud. Disabling does
// not stop a running cluster by itself, so terminate follows. The wait polls with
// start_cluster=false only; true would restart it. On failure or timeout the resource stays in
// state, and a second destroy is safe: terminate answers 409 for an already-terminated cluster,
// which counts as done.
func (r *SystemClusterResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state SystemClusterResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	cloudID := state.CloudID.ValueString()

	if !state.TerminateOnDestroy.ValueBool() {
		tflog.Info(ctx, "Removing System Cluster from Terraform state only (terminate_on_destroy is not true)", map[string]any{"cloud_id": cloudID})
		return
	}

	timeout, diags := state.Timeouts.Delete(ctx, defaultSystemClusterDeleteTimeout)
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}

	tflog.Info(ctx, "Turning off System Cluster", map[string]any{"cloud_id": cloudID})
	if err := enableSystemCluster(ctx, r.client, cloudID, false); err != nil {
		var statusErr *UnexpectedStatusError
		if errors.As(err, &statusErr) && statusErr.StatusCode == http.StatusNotFound {
			// The cloud is gone (deleted outside Terraform), so there is nothing to stop and
			// nothing left to wait for; let destroy clear the stale resource.
			tflog.Info(ctx, "Cloud no longer exists, nothing to turn off", map[string]any{"cloud_id": cloudID})
			return
		}
		AddAPIError(&resp.Diagnostics, "turn off system cluster", err)
		return
	}

	tflog.Info(ctx, "Terminating System Cluster", map[string]any{"cloud_id": cloudID})
	if err := terminateSystemCluster(ctx, r.client, cloudID); err != nil {
		var statusErr *UnexpectedStatusError
		switch {
		case errors.As(err, &statusErr) && statusErr.StatusCode == http.StatusNotFound:
			tflog.Info(ctx, "System Cluster does not exist, nothing to terminate", map[string]any{"cloud_id": cloudID})
			return
		case errors.As(err, &statusErr) && statusErr.StatusCode == http.StatusConflict:
			tflog.Info(ctx, "System Cluster is already terminated", map[string]any{"cloud_id": cloudID})
		default:
			AddAPIError(&resp.Diagnostics, "terminate system cluster", err)
			return
		}
	}

	if _, err := waitForSystemClusterState(ctx, r.client, cloudID, systemClusterStateTerminated, timeout); err != nil {
		AddAPIError(&resp.Diagnostics, "wait for system cluster to terminate", err)
		return
	}
}

// ImportState imports by cloud_id alone - the resource's real identity
// (confirmed DB-unique, exactly-one-per-cloud). No compound ID needed,
// unlike anyscale_cloud_resource's cloud_id:name form.
func (r *SystemClusterResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	resource.ImportStatePassthroughID(ctx, path.Root("cloud_id"), req, resp)
	// An import has no earlier behavior to preserve, so it starts at the attribute's default
	// (destroy terminates). Only state written before terminate_on_destroy existed holds null,
	// which Delete treats as false.
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("terminate_on_destroy"), true)...)
}

// populateSystemClusterResourceModel writes a describeSystemWorkload result
// into the model's Computed fields, including id (always mirrors cloud_id -
// see the schema doc). Shared by Create/Read/Update so all three stay
// consistent - a divergence here (e.g. Read forgetting to set id, which
// Create originally did inline) is exactly the kind of easy-to-miss bug that
// only surfaces later as an ImportStateVerify mismatch, confirmed by
// TestAccSystemClusterResource_ImportByCloudID failing before this fix.
func populateSystemClusterResourceModel(m *SystemClusterResourceModel, d *DescribeSystemWorkloadResult) {
	m.ID = m.CloudID
	m.ClusterID = types.StringPointerValue(d.ClusterID)
	m.State = types.StringPointerValue(d.Status)
	m.IsEnabled = types.BoolValue(d.IsEnabled)
	m.WorkloadServiceURL = types.StringPointerValue(d.WorkloadServiceURL)
}
