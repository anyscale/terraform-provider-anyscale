package provider

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/boolplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-log/tflog"
)

// Ensure provider defined types fully satisfy framework interfaces.
var (
	_ resource.Resource                = &ProjectResource{}
	_ resource.ResourceWithConfigure   = &ProjectResource{}
	_ resource.ResourceWithImportState = &ProjectResource{}
	_ resource.ResourceWithModifyPlan  = &ProjectResource{}
)

// projectNameRegexp matches exactly the names the API stores unchanged. On
// create the API slugifies the name: it transliterates to ASCII, drops every
// character other than letters, digits, underscores, whitespace and hyphens,
// trims, and collapses each run of hyphens and whitespace into one hyphen.
// The names that survive that unchanged are the ones over [A-Za-z0-9_-] with
// no "--". Any other name is created under a different name, and the apply
// then fails as an inconsistent result.
var projectNameRegexp = regexp.MustCompile(`^-?([A-Za-z0-9_]+-?)*$`)

// NewProjectResource creates a new project resource.
func NewProjectResource() resource.Resource {
	return &ProjectResource{}
}

// ProjectResource defines the resource implementation.
type ProjectResource struct {
	client *Client
}

// ProjectResourceModel describes the resource data model.
type ProjectResourceModel struct {
	// Identity
	ID types.String `tfsdk:"id"`

	// Cloud reference
	CloudID types.String `tfsdk:"cloud_id"`

	// Core attributes
	Name        types.String `tfsdk:"name"`
	Description types.String `tfsdk:"description"`

	// Computed fields
	CreatorID       types.String `tfsdk:"creator_id"`
	CreatedAt       types.String `tfsdk:"created_at"`
	LastUsedCloudID types.String `tfsdk:"last_used_cloud_id"`
	IsDefault       types.Bool   `tfsdk:"is_default"`
	DirectoryName   types.String `tfsdk:"directory_name"`
}

// Metadata returns the resource type name.
func (r *ProjectResource) Metadata(ctx context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_project"
}

// Schema defines the schema for the resource.
func (r *ProjectResource) Schema(ctx context.Context, req resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		// Version 1: the collaborator block was removed (v0.25.0). Prior state
		// still carries a `collaborator` attribute and cannot be marshalled
		// against this schema without the v0 -> v1 upgrader in
		// resource_project_upgrade.go - see that file for why every existing
		// anyscale_project state is affected, not just ones that used the block.
		Version: 2,
		MarkdownDescription: "Manages an Anyscale Project. Projects organize workspaces and resources within a cloud. Destroying the project deletes its direct role grants, including grants made outside Terraform. Changing `name` or `cloud_id` replaces the project, so an ordinary apply that changes either deletes them too.\n\n" +
			"Deleting a project created in the last five minutes can pause up to 90 seconds while Anyscale retries a transient permission-check race; set `TF_LOG=WARN` to see the retries. A real permission problem is not masked: an older project, or one with active jobs or services, fails immediately instead.",

		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "The unique identifier of the project.",
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
				},
			},

			// Cloud reference
			"cloud_id": schema.StringAttribute{
				Required:            true,
				MarkdownDescription: "The cloud ID for this project. Changing it replaces the project and deletes the project's direct role grants. If Anyscale later reports no associated cloud (an inconsistent state), the value is null rather than an empty string. To reference a cloud by name instead of by id, look it up with the [`anyscale_cloud` data source](../data-sources/cloud.md) (`cloud_id = data.anyscale_cloud.example.id`).",
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.RequiresReplace(),
				},
			},

			// Core attributes
			"name": schema.StringAttribute{
				Required:            true,
				MarkdownDescription: "The name of the project. Changing it replaces the project and deletes the project's direct role grants. Use only ASCII letters, digits, `_` and single `-`: the API rewrites any other name into that form (a space becomes `-`, other characters are dropped), so such a name is rejected at plan time. The names `-` and `default` (case-insensitive) are reserved.",
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.RequiresReplace(),
				},
				Validators: []validator.String{
					stringvalidator.NoneOfCaseInsensitive("-", "default"),
					stringvalidator.RegexMatches(projectNameRegexp,
						"must contain only ASCII letters, digits, underscores and single hyphens; "+
							"the API rewrites any other name (for example, \"my project\" becomes \"my-project\"), which would fail the apply"),
				},
			},
			"description": schema.StringAttribute{
				Optional:            true,
				Computed:            true,
				MarkdownDescription: "Description of the project. If omitted on create, the API generates one; an empty string is rejected at plan time, so a description cannot be cleared. Changing this value updates the project in place; removing the attribute from the configuration leaves the stored description unchanged. A cloud's default project cannot be modified, so changing its description errors at plan time.",
				Validators: []validator.String{
					stringvalidator.LengthAtLeast(1),
				},
				PlanModifiers: []planmodifier.String{
					// There is deliberately no RequiresReplace* here: changing
					// the description updates in place (only the default
					// project cannot; ModifyPlan refuses that at plan time).
					// UseStateForUnknown keeps an unconfigured value stable
					// across unrelated updates.
					stringplanmodifier.UseStateForUnknown(),
				},
			},

			// Computed fields
			"creator_id": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "The ID of the user who created the project.",
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
				},
			},
			"created_at": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "Timestamp when the project was created.",
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
				},
			},
			"last_used_cloud_id": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "The ID of the cloud last used by this project.",
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
				},
			},
			"is_default": schema.BoolAttribute{
				Computed:            true,
				MarkdownDescription: "Whether this is the default project for its cloud. Anyscale creates one default project per cloud, not one per organization.",
				PlanModifiers: []planmodifier.Bool{
					boolplanmodifier.UseStateForUnknown(),
				},
			},
			"directory_name": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "The directory name used for this project's storage.",
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
				},
			},
		},
	}
}

// Configure adds the provider configured client to the resource.
func (r *ProjectResource) Configure(ctx context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	if client, ok := clientFromProviderData(req.ProviderData, "Unexpected Resource Configure Type", &resp.Diagnostics); ok {
		r.client = client
	}
}

// Create creates the resource and sets the initial Terraform state.
func (r *ProjectResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan ProjectResourceModel

	// Read Terraform plan data into the model
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}

	// cloud_id is Required now (cloud_name removed) - Terraform Core already
	// guarantees a concrete value here.
	cloudID := plan.CloudID.ValueString()

	// Build create request
	desc := plan.Description.ValueString()
	createReq := CreateProjectRequest{
		Name:          plan.Name.ValueString(),
		ParentCloudID: cloudID,
		Description:   &desc,
	}

	// Marshal request to JSON
	reqBody, err := MarshalRequestBody(createReq)
	if err != nil {
		AddJSONError(&resp.Diagnostics, "marshal", "project create request", err)
		return
	}

	tflog.Debug(ctx, "Creating project", map[string]any{
		"name":            createReq.Name,
		"parent_cloud_id": createReq.ParentCloudID,
	})

	// Create project
	projectResp, err := DoRequestAndParse[ProjectResponse](
		ctx,
		r.client,
		"POST",
		"/api/v2/projects/",
		reqBody,
		http.StatusCreated,
		http.StatusOK,
	)
	if err != nil {
		AddAPIError(&resp.Diagnostics, "create project", err)
		return
	}

	projectID := projectResp.Result.ID
	plan.ID = types.StringValue(projectID)

	tflog.Info(ctx, "Project created successfully", map[string]any{"project_id": projectID})

	// Read back full state
	if err := r.readProject(ctx, projectID, &plan); err != nil {
		AddAPIError(&resp.Diagnostics, "read project after create", err)
		return
	}

	// Save data into Terraform state
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

// Read refreshes the Terraform state with the latest data.
func (r *ProjectResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state ProjectResourceModel

	// Read Terraform prior state data into the model
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	projectID := state.ID.ValueString()

	// Read project
	if err := r.readProject(ctx, projectID, &state); err != nil {
		if isGoneOrForbidden(err) {
			tflog.Warn(ctx, "Project not found, removing from state", map[string]any{"project_id": projectID})
			addForbiddenTreatedAsDeletedWarning(&resp.Diagnostics, "Project", projectID, err)
			resp.State.RemoveResource(ctx)
			return
		}

		AddAPIError(&resp.Diagnostics, "read project", err)
		return
	}

	// Save updated data into Terraform state
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

// Update updates the resource and sets the updated Terraform state on success.
//
// No attribute on this resource is updatable in place any more: every writable
// attribute is RequiresReplace (or RequiresReplaceIfConfigured), and the rest
// are Computed. Terraform Core therefore never plans an Update for this
// resource in practice - the method exists only to satisfy resource.Resource,
// and refreshes state from the API rather than issuing any write, so that if
// Core ever does route an update here the resulting state still reflects
// reality instead of a silently stale plan.
func (r *ProjectResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan, state ProjectResourceModel

	// Read Terraform plan data into the model
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	projectID := state.ID.ValueString()

	tflog.Info(ctx, "Updating project", map[string]any{"project_id": projectID})

	// The description is the only updatable attribute: send PATCH
	// /api/v2/projects/{id} with exactly {"description": <plan value>}. The
	// route rejects any other key (422 extra_forbidden) and a null value
	// (422 string_type), so the body is a dedicated struct, never the full
	// model. LengthAtLeast(1) on the schema keeps "" out of the plan, and a
	// null cannot reach here: the attribute is Optional+Computed, so Core
	// plans an unconfigured description from prior state, which is never
	// null after create.
	if !plan.Description.Equal(state.Description) {
		patchReq := struct {
			Description string `json:"description"`
		}{Description: plan.Description.ValueString()}

		reqBody, err := MarshalRequestBody(patchReq)
		if err != nil {
			AddJSONError(&resp.Diagnostics, "marshal", "project description update request", err)
			return
		}

		tflog.Debug(ctx, "PATCH /api/v2/projects/"+projectID, map[string]any{
			"description": patchReq.Description,
		})

		if _, err := DoRequestAndParse[ProjectResponse](
			ctx,
			r.client,
			"PATCH",
			fmt.Sprintf("/api/v2/projects/%s", projectID),
			reqBody,
			http.StatusOK,
		); err != nil {
			if isHTTPStatus(err, http.StatusMethodNotAllowed) {
				// Some control planes predate the PATCH route (405). Never
				// fall back to replace: the plan already committed to an
				// in-place update, and destroying a project for a description
				// edit is never what the practitioner asked for.
				resp.Diagnostics.AddError(
					"Project Description Cannot Be Updated",
					"This Anyscale control plane does not support updating a project's description yet, and the provider does not replace a project for a description change. "+
						"No changes were made. Revert the description in your configuration to its stored value, or remove the project from Terraform management to change the description out of band.",
				)
				return
			}
			AddAPIError(&resp.Diagnostics, "update project description", err)
			return
		}
	}

	// Read back full state as Create does: the PATCH response is discarded in
	// favor of the same GET the rest of the resource trusts.
	if err := r.readProject(ctx, projectID, &plan); err != nil {
		AddAPIError(&resp.Diagnostics, "read project after update", err)
		return
	}

	// Save updated data into Terraform state
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

// ModifyPlan refuses a description change on a default project: the API
// answers it with 403 ("A default project cannot be modified."), so failing
// at plan time is the only place the refusal helps the practitioner. This
// guard is traced from the API's source and error contract, not probed live.
func (r *ProjectResource) ModifyPlan(ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse) {
	// Create (no prior state) and destroy (no plan) have no current project
	// to protect.
	if req.State.Raw.IsNull() || req.Plan.Raw.IsNull() {
		return
	}

	var plan, state ProjectResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	// An unknown description (from another resource's output) may yet equal
	// the current one, and Create/Update resolves it before any write runs -
	// refusing a default-project change here would fail a plan on a value
	// that never turns out to be a change.
	if state.IsDefault.ValueBool() && !plan.Description.IsUnknown() && !plan.Description.Equal(state.Description) {
		resp.Diagnostics.AddError(
			"Default Project Description Cannot Be Changed",
			"Anyscale refuses to modify a default project (the API returns: \"A default project cannot be modified.\"), so its description cannot be updated in place, and the provider does not replace a project for a description change. No changes were made.",
		)
	}
}

// Delete deletes the resource and removes the Terraform state on success.
func (r *ProjectResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state ProjectResourceModel

	// Read Terraform prior state data into the model
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	projectID := state.ID.ValueString()

	tflog.Info(ctx, "Deleting project", map[string]any{"project_id": projectID})

	err := r.deleteProjectWithRetry(ctx, projectID, state.CreatedAt.ValueString())
	if err != nil {
		if isHTTPStatus(err, http.StatusConflict) {
			resp.Diagnostics.AddError(
				"Project Has Active Resources",
				fmt.Sprintf("Cannot delete project %s: it still has unarchived jobs or services. Terminated ones count until their records are archived, so terminate them, archive those records, then retry. (%s)", projectID, err.Error()),
			)
			return
		}
		if isKnownNonTransient403(err) {
			resp.Diagnostics.AddError(
				"Project Has Active Resources",
				fmt.Sprintf("Cannot delete project %s: it still has unarchived jobs or services. Terminated ones count until their records are archived, so terminate them, archive those records, then retry. (%s)", projectID, err.Error()),
			)
			return
		}
		// Reached only after deleteProjectWithRetry has ridden out the just-created permission
		// race, or for a project outside its window, so a fresh project is not dropped early.
		if isHTTPStatus(err, http.StatusForbidden) {
			confirmGoneAfterForbiddenDelete(ctx, &resp.Diagnostics, "Project", projectID, err,
				readBackByGET(ctx, r.client, fmt.Sprintf("/api/v2/projects/%s", projectID)))
			return
		}
		AddAPIError(&resp.Diagnostics, "delete project", err)
		return
	}

	tflog.Info(ctx, "Project deleted successfully", map[string]any{"project_id": projectID})
}

// recentlyCreatedRetryWindow bounds how new a project must be (per its own
// created_at) to qualify for the delete-time 403 retry below.
const recentlyCreatedRetryWindow = 5 * time.Minute

// deleteProjectRetryInitialInterval, deleteProjectRetryMaxInterval, and deleteProjectRetryMaxWait
// are vars, not consts, so tests can override them to near-zero for the duration of a test
// (save, shrink, defer-restore) and keep the exhaust-path/retry-then-succeed unit tests instant
// instead of really sleeping for the production ~90s. Real acctests hitting the live API are
// unaffected either way.
//
// Capped exponential backoff: 1s, 2s, 4s, 8s, then HELD at the 8s cap for the rest of the 90s
// ceiling (~14-15 attempts total). Two properties this shape is chosen for, together: (1) short
// lags are still detected fast via the initial ramp (same fast-catch property a fixed fine
// interval gives), and (2) overshoot past the actual convergence moment stays bounded to
// roughly the cap size (~8s) rather than growing with the ceiling, unlike UNCAPPED exponential
// (1,2,4,8,16,32...) whose late steps get large enough to badly overshoot a step-function
// convergence event (observed once in practice at ~15.2s) - e.g. a convergence at ~17s under an
// uncapped schedule isn't rechecked until the 32s step. Capping keeps the per-step overshoot
// small at any ceiling while still reaching a much longer ceiling in far fewer calls than a
// fixed-fine-interval schedule, which would need roughly 3x as many calls to reach the same ceiling.
var (
	deleteProjectRetryInitialInterval = 1 * time.Second
	deleteProjectRetryMaxInterval     = 8 * time.Second
	deleteProjectRetryMaxWait         = 90 * time.Second
)

// SetProjectDeleteRetryScheduleForTest shortens the project-delete 403 retry schedule for
// acceptance tests in another package, returning a func that restores it. Not safe for parallel
// tests: it mutates package-level vars.
func SetProjectDeleteRetryScheduleForTest(initial, maxInterval, maxWait time.Duration) (restore func()) {
	origInitial, origMax, origWait := deleteProjectRetryInitialInterval, deleteProjectRetryMaxInterval, deleteProjectRetryMaxWait
	deleteProjectRetryInitialInterval, deleteProjectRetryMaxInterval, deleteProjectRetryMaxWait = initial, maxInterval, maxWait
	return func() {
		deleteProjectRetryInitialInterval, deleteProjectRetryMaxInterval, deleteProjectRetryMaxWait = origInitial, origMax, origWait
	}
}

// deleteProjectNonTransient403Messages holds substrings of 403 error bodies known to indicate a
// genuine, non-transient rejection rather than the delete-time permission-check consistency
// race, even on a recently-created project. This is a NEGATIVE exclusion, not a positive "this
// text proves it's the race" inference - the race and a permanent denial share the identical
// bare "Permission denied" text, so text can never prove transience, and this list does not try
// to. It only ever NARROWS an already-eligible retry: an unrecognized 403 message still retries
// by default, so the primary race-fix stays unweakened. Best-effort and deliberately brittle: if
// the backend rewords one of these messages, matching silently lapses and that case just falls
// back to the full 90s wait - the same behavior as before this exclusion existed, not worse.
var deleteProjectNonTransient403Messages = []string{
	"You cannot delete a project unless it has no jobs or services",
}

// isKnownNonTransient403 reports whether err's body matches one of
// deleteProjectNonTransient403Messages.
func isKnownNonTransient403(err error) bool {
	for _, msg := range deleteProjectNonTransient403Messages {
		if strings.Contains(err.Error(), msg) {
			return true
		}
	}
	return false
}

// deleteProjectWithRetry is a thin wrapper so the resource's own Delete goes through the exact
// same exported schedule as the acctest package's out-of-band deletion helper - see
// DeleteProjectWithRetry's doc comment.
func (r *ProjectResource) deleteProjectWithRetry(ctx context.Context, projectID, createdAt string) error {
	return DeleteProjectWithRetry(ctx, r.client, projectID, createdAt)
}

// DeleteProjectWithRetry issues DELETE /api/v2/projects/{projectID}, retrying a 403 on a
// bounded capped-exponential schedule ONLY when createdAt shows the project was created very
// recently (within recentlyCreatedRetryWindow).
//
// This targets a known backend race: the delete-time permission check is
// SpiceDB-backed and its CheckPermission call does not request a
// fully-consistent read, so it can read a stale replica shortly after the
// create-time permission grant (no zookie is threaded from the create write
// to the delete-time check) — see the project-delete-403 investigation notes.
// A genuine, long-standing permission denial is indistinguishable from this
// race by status code or message alone (both are a bare 403 "Permission
// denied"), so this does NOT retry every 403 — only ones on a project new
// enough that the race is a plausible explanation. A project that has existed
// longer than the window is not retried at all and surfaces its error
// immediately, exactly as before this change.
//
// A recent project can still 403 for a reason that is neither the race nor an identity-level
// denial: it has active jobs or services, which the backend also reports as a bare 403 (not the
// 409 used for the narrower active-session case below), and is exactly as textually
// indistinguishable from the race as a genuine permission denial is. Unlike a permission denial
// though, this message is specific and known, so deleteProjectNonTransient403Messages excludes
// it from eligibility - see that var's doc comment for why this is a safe, retry-narrowing-only
// exclusion rather than a rule that positively decides some other 403 is "fine."
//
// The bounded ~90s ceiling is deliberate and must stay bounded, not grow unbounded: a project
// whose owner-grant tuple was genuinely never written (a separate, backend-config-caused
// failure mode, not this lag) is textually identical to a slow-but-real lag and will also
// exhaust this retry before surfacing its 403 - correct, since no client-side wait can produce a
// tuple that doesn't exist. That case needs a backend tuple backfill, not a longer wait here.
//
// Exported (and package-external callers pass createdAt = time.Now() rather than a bare
// "always eligible" flag) so the acctest package's TestAccProjectResource_Disappears helper -
// which provokes the identical race from outside the provider by deleting a project the same
// test just created - shares this exact schedule and eligibility check instead of a second copy
// that could silently drift out of sync with this one.
func DeleteProjectWithRetry(ctx context.Context, client *Client, projectID, createdAt string) error {
	eligible := isRecentlyCreated(createdAt, recentlyCreatedRetryWindow)
	_, err := retryOn403(ctx, eligible, isKnownNonTransient403,
		func() ([]byte, error) {
			return DoRequestRaw(
				ctx, client, "DELETE", fmt.Sprintf("/api/v2/projects/%s", projectID), nil,
				http.StatusOK, http.StatusNoContent, http.StatusNotFound,
			)
		},
		func(attempt int, next time.Duration) {
			tflog.Warn(ctx, "Delete project got a 403 shortly after creation; retrying (known delete-time permission-check consistency race)", map[string]any{
				"project_id": projectID,
				"attempt":    attempt,
				"created_at": createdAt,
				"next_wait":  next,
			})
		},
	)
	return err
}

// retryOn403 issues doRequest repeatedly on the bounded capped-exponential schedule above
// (deleteProjectRetryInitialInterval et al.) while it keeps failing with a 403, stopping as soon
// as doRequest succeeds, fails with a non-403 error, is excluded by isNonTransient, or the
// schedule is exhausted. onRetry is called just before each sleep so a caller can log its own
// site-specific context (project ID, attempt, etc). isNonTransient may be nil (no exclusions -
// every eligible 403 retries).
//
// Shared core so every call site targeting this family of bug (a permission check reading a
// just-written grant before it has propagated) uses one schedule instead of a hand-copied loop
// per site. DeleteProjectWithRetry is the only caller today; the parameters stay generic
// (accepted statuses and exclusion list are the caller's, not this helper's) so a future site
// hitting the same race reuses this schedule rather than copying it.
func retryOn403(
	ctx context.Context,
	eligible bool,
	isNonTransient func(error) bool,
	doRequest func() ([]byte, error),
	onRetry func(attempt int, next time.Duration),
) ([]byte, error) {
	var lastErr error
	interval := deleteProjectRetryInitialInterval
	var elapsed time.Duration

	for attempt := 1; ; attempt++ {
		body, err := doRequest()
		if err == nil {
			return body, nil
		}
		lastErr = err

		if !eligible || !isHTTPStatus(err, http.StatusForbidden) || (isNonTransient != nil && isNonTransient(err)) || elapsed >= deleteProjectRetryMaxWait {
			return nil, lastErr
		}

		if onRetry != nil {
			onRetry(attempt, interval)
		}

		select {
		case <-ctx.Done():
			return nil, lastErr
		case <-time.After(interval):
		}
		elapsed += interval

		interval *= 2
		if interval > deleteProjectRetryMaxInterval {
			interval = deleteProjectRetryMaxInterval
		}
	}
}

// isRecentlyCreated reports whether createdAt (RFC3339) is within window of
// now. An unparseable or empty createdAt is treated as NOT recent (fails
// closed to no-retry), since the retry should only activate when the timing
// signal is actually known-good, not when it's missing or malformed.
func isRecentlyCreated(createdAt string, window time.Duration) bool {
	t, err := time.Parse(time.RFC3339, createdAt)
	if err != nil {
		return false
	}
	return time.Since(t) < window
}

// ImportState imports the resource into Terraform state.
func (r *ProjectResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	projectID := req.ID

	var model ProjectResourceModel
	if err := r.readProject(ctx, projectID, &model); err != nil {
		if errors.Is(err, ErrNotFound) {
			AddConfigError(&resp.Diagnostics, "Project Not Found",
				fmt.Sprintf("No project exists with ID %q.", projectID))
			return
		}
		AddAPIError(&resp.Diagnostics, "read project for import", err)
		return
	}

	resp.Diagnostics.Append(resp.State.Set(ctx, &model)...)
}

// Helper functions

// getProjectByID fetches a single project by ID. A missing project is
// reported as an error wrapping ErrNotFound.
func getProjectByID(ctx context.Context, client *Client, projectID string) (*ProjectResult, error) {
	projectResp, err := DoRequestAndParse[ProjectResponse](
		ctx, client, "GET", fmt.Sprintf("/api/v2/projects/%s", projectID), nil, http.StatusOK,
	)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return nil, fmt.Errorf("%w: project not found", ErrNotFound)
		}
		return nil, fmt.Errorf("failed to get project: %w", err)
	}

	return &projectResp.Result, nil
}

// readProject reads a project's details into the model.
func (r *ProjectResource) readProject(ctx context.Context, projectID string, model *ProjectResourceModel) error {
	tflog.Debug(ctx, "Reading project", map[string]any{"project_id": projectID})

	result, err := getProjectByID(ctx, r.client, projectID)
	if err != nil {
		return err
	}

	// Map to model
	model.ID = types.StringValue(result.ID)
	model.Name = types.StringValue(result.Name)

	// parent_cloud_id is genuinely nullable server-side in principle, but
	// cloud_id is Required on this resource, so every config has a concrete value on create and this
	// is a stable non-null refresh in practice. types.StringPointerValue
	// rather than types.StringValue defensively handles the case the
	// backend ever does report a null parent_cloud_id on an existing
	// project (reads as null rather than an empty string, per the schema
	// description) - this cannot currently be constructed through
	// Terraform, since parent_cloud_id is required on create.
	model.CloudID = types.StringPointerValue(result.ParentCloudID)

	model.Description = types.StringPointerValue(result.Description)
	model.CreatorID = types.StringPointerValue(result.CreatorID)
	model.CreatedAt = types.StringValue(result.CreatedAt)
	model.LastUsedCloudID = types.StringPointerValue(result.LastUsedCloudID)

	model.IsDefault = types.BoolValue(result.IsDefault)
	model.DirectoryName = types.StringValue(result.DirectoryName)

	return nil
}
