package provider

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/hashicorp/terraform-plugin-framework-timeouts/resource/timeouts"
	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/booldefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

// defaultCloudAccessTimeout bounds one Create/Update/Delete reconcile,
// including every per-write retry the bounded policy permits
// (3 attempts per write, exponential backoff capped at
// cloudAccessRetryMaxBackoff). 5 minutes covers a large member map
// with several retried transient failures.
const defaultCloudAccessTimeout = 5 * time.Minute

// anyscale_cloud_access - AUTHORITATIVE over one cloud's entire member list.
// Full CRUD, write path enabled unconditionally.
//
// WHY THIS IS KEYED BY cloud_id AND NOT BY USER. Authority over a set requires
// one resource owning that whole set, so the resource's key must be the set's
// key. A per-user resource can't surface a member it was never told about, so
// it could enforce "these are the clouds Alice belongs to" but never "these
// are the members of cloud X" - only the second guarantee catches someone
// added out-of-band, the entire point of authoritative mode.
//
// THE NESTING IS A BACKEND INVARIANT, NOT A DISPLAY CHOICE. Projects live
// under members, not a sibling resource, because the backend enforces two
// things only a single nesting resource can check at plan time:
//  1. A project role cannot exist without a cloud role on the same cloud -
//     the backend 403s a project grant without one, and revoking the cloud
//     role cascades to delete project permissions too.
//  2. A member carrying cloud_read_only can only hold readonly on that
//     cloud's projects; anything else 422s. Split across two resources, that
//     surfaces as a confusing apply-time 422; here it's a plan-time error.

// cloudAccessReadOnlyDenyRole is the cloud deny role that constrains which
// project roles a member may hold; cloudAccessReadOnlyProjectRole is the only
// project role compatible with it. See the three-vocabulary note below before
// assuming any spelling carries across scopes.
const (
	cloudAccessReadOnlyDenyRole    = "cloud_read_only"
	cloudAccessReadOnlyProjectRole = "readonly"
)

// cloudRolesFeatureDisabled reports whether an error is the cloud roles
// endpoint's feature gate rather than a real failure.
//
// TWO SEPARATE FEATURE FLAGS gate this API - one for reading roles and one for
// writing them - and both return byte-identical 501 detail. So a 501 says the
// feature is not enabled but does NOT say which half is missing, and a diagnostic
// that names only one of them would send someone looking for the wrong thing.
//
// An earlier version of this comment, and of the diagnostic below, claimed the
// endpoint is unavailable on Azure regardless of the flags. That was unsourced and
// is not what the backend does: all three 501 sites gate on a feature flag and
// none of them reads the cloud provider. It may still be true in practice - the
// flags may simply never be enabled for Azure deployments - but that is a
// different claim with no evidence behind it, and the version that shipped told
// Azure users support could not help them, which would talk a customer out of a
// feature they might be able to have.
//
// DO NOT DELETE THIS PARAGRAPH even though it describes an absence. This claim
// was introduced on anyscale_organization_user_role in #228, shipped, and was
// never retracted - it reached this file by being copied from that released
// code. Sweeps then found it in four code sites, a test that asserted it, an
// example comment, and the generated docs page: four surfaces, three people,
// one afternoon.
//
// Matched on the typed status code, never the error text: the text includes
// the response body, which can mention any status. Same approach as the
// organization-scope equivalent.
func cloudRolesFeatureDisabled(err error) bool {
	return isHTTPStatus(err, http.StatusNotImplemented)
}

// cloudRolesDisabledSummary and cloudRolesDisabledDetail are the diagnostic
// this resource must return on EVERY path that can reach either flag, not only
// Read. The detail is deliberately operation-agnostic ("cannot proceed" rather
// than "cannot read") because the same 501 is reachable from a role write
// (setCloudAccessRole) as well as the member-list read (listCloudAccessMembers),
// and a read-flavored message on a write failure would send an operator looking
// at the wrong half of the two-flag gate.
const cloudRolesDisabledSummary = "Cloud Roles API Not Available"
const cloudRolesDisabledDetail = "The cloud roles API is not enabled for this organization, so this operation cannot " +
	"proceed.\n\nReading roles and writing them are gated by two separate feature flags that " +
	"return the same response, so this error does not say which of the two is missing - mention both when you ask. " +
	"Contact Anyscale support to have the cloud roles API enabled for your organization. Until then, manage cloud and " +
	"project access through the Anyscale console or API."

// cloudAccessProjectWriteRole is the project-scope spelling of the write tier;
// cloudAccessCloudWriteRole is the cloud ROLES spelling of an unrelated role
// that happens to be a near-homograph of it.
//
// THERE ARE THREE VOCABULARIES HERE, NOT TWO, and two of them share a spelling.
// Conflating any pair of them is the recurring mistake on this surface:
//
//  1. Cloud ROLES - base_role on PUT .../collaborators/users/{user_id}/roles.
//     Known values owner, WRITER, collaborator, project_viewer,
//     compute_config_viewer, workload_operator. This is the vocabulary this
//     resource's base_role attribute speaks.
//  2. Cloud LEGACY permission_level - on POST .../collaborators/users, the
//     bootstrap call. Enum owner / WRITE / readonly, live-confirmed. Same scope
//     as (1), different spelling, different concept; this resource only ever
//     sends "readonly" to it, as the least-privilege bridge value.
//  3. PROJECT permission_level - owner / WRITE / readonly. Same spelling as (2)
//     and a different scope again.
//
// So "write" is correct at cloud scope on the legacy endpoint and wrong as a
// project role, which is why the check below is about (1) versus (3)
// specifically rather than about "cloud versus project" in general.
//
// Only ONE direction of this confusion is rejected below - a project role of
// "writer", which the API answers with a 422. The reverse (a cloud base_role of
// "write") is deliberately NOT rejected: base_role carries no OneOf because the
// roles API is actively extended, and a validator that hard-rejects a value the
// backend might legalize later can only be unblocked by a provider release. The
// project vocabulary is a fixed three-value tier list, so it does not carry that
// risk.
const (
	cloudAccessProjectWriteRole = "write"
	cloudAccessCloudWriteRole   = "writer"
	// cloudAccessProjectOwnerRole and cloudAccessCloudOwnerRole share a spelling
	// but are different vocabularies: a project owner versus a cloud owner.
	cloudAccessProjectOwnerRole = "owner"
	cloudAccessCloudOwnerRole   = "owner"
)

var (
	_ resource.Resource                   = &CloudAccessResource{}
	_ resource.ResourceWithValidateConfig = &CloudAccessResource{}
	_ resource.ResourceWithModifyPlan     = &CloudAccessResource{}
	_ resource.ResourceWithConfigure      = &CloudAccessResource{}
	_ resource.ResourceWithImportState    = &CloudAccessResource{}
)

// NewCloudAccessResource returns a new anyscale_cloud_access resource.
func NewCloudAccessResource() resource.Resource {
	return &CloudAccessResource{}
}

// CloudAccessResource manages the complete member list of one cloud.
type CloudAccessResource struct {
	client *Client
}

// CloudAccessResourceModel maps the resource schema.
type CloudAccessResourceModel struct {
	ID                  types.String   `tfsdk:"id"`
	CloudID             types.String   `tfsdk:"cloud_id"`
	AllowEmptyMemberSet types.Bool     `tfsdk:"allow_empty_member_set"`
	Member              types.Map      `tfsdk:"member"`
	UnmanagedGrants     types.List     `tfsdk:"unmanaged_grants"`
	UngrantedMembers    types.List     `tfsdk:"ungranted_members"`
	Timeouts            timeouts.Value `tfsdk:"timeouts"`
}

// CloudAccessMemberModel is one entry of the member map, keyed by email.
type CloudAccessMemberModel struct {
	BaseRole  types.String `tfsdk:"base_role"`
	DenyRoles types.List   `tfsdk:"deny_roles"`
	Projects  types.Map    `tfsdk:"projects"`
}

// CloudAccessUnmanagedGrantModel is one entry of the unmanaged_grants
// exception channel.
type CloudAccessUnmanagedGrantModel struct {
	Email     types.String `tfsdk:"email"`
	ProjectID types.String `tfsdk:"project_id"`
	Reason    types.String `tfsdk:"reason"`
}

func (r *CloudAccessResource) Metadata(ctx context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_cloud_access"
}

func (r *CloudAccessResource) Schema(ctx context.Context, req resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		DeprecationMessage: legacyRBACResourceDeprecation,
		MarkdownDescription: legacyRBACResourceCallout() + "\n\n" +
			"Authoritative for a cloud's member list. Replaces the cloud's whole member list with `member`: cloud roles, deny roles, and each member's project roles on the projects your configuration names. `anyscale_iam_organization_user` handles organization membership. A [converted organization](../guides/rbac-migration.md#organization-access-mode) refuses these writes: a plan warns and keeps the last recorded members, and destroying the resource warns and leaves access in place. Retire it with a `removed` block (`destroy = false`) before converting; see [What to do before and after converting](../guides/rbac-migration.md#what-to-do-before-and-after-converting). See [Which resource manages what](../guides/rbac.md#which-resource-manages-what).\n\n" +
			"!> **An apply revokes every member you do not declare**, including people granted access in the Anyscale console and including on the **first** apply; those members appear nowhere in plan output. Before the first apply on a cloud that already has members, import it and declare every current member.\n\n" +
			"~> Declare one `anyscale_cloud_access` per cloud, from one Terraform state: a second one for the same cloud revokes the first one's members.\n\n" +
			"A clean plan does not prove nobody has unintended access: organization admins, your own identity and projects you do not name are invisible to this resource, and a console change of a member between `writer` and `owner` is not detected. Put `lifecycle { prevent_destroy = true }` on production clouds. Create and update are refused while the cloud has `auto_add_user` enabled; turning it off keeps the collaborators it added, so the next apply **revokes everyone you do not declare**. Organizations without the cloud roles API get a `501`; ask Anyscale support to enable it. See [refusals and blind spots](../guides/rbac-migration.md#anyscale_cloud_access-refusals-and-blind-spots).",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "The ID of the cloud whose access this resource manages. Same value as `cloud_id`.",
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
				},
			},
			"cloud_id": schema.StringAttribute{
				Required: true,
				MarkdownDescription: "ID of the cloud whose member list this resource owns. Changing it replaces the " +
					"resource, which revokes the members of the *old* cloud - review such a plan carefully.",
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.RequiresReplace(),
				},
			},
			"allow_empty_member_set": schema.BoolAttribute{
				Optional: true,
				Computed: true,
				Default:  booldefault.StaticBool(false),
				// A deliberate boolean rather than the more elegant-looking
				// "distinguish member = {} from member omitted". Terraform CAN tell
				// those apart, but the threat this guards against - a typo'd or missing
				// upstream group name arriving through a for_each over an empty
				// collection - renders as EXACTLY member = {}. The accidental case and
				// the deliberate case would be byte-identical, so the opt-in signal has
				// to live outside the data path it is protecting. Same species as
				// aws_s3_bucket's force_destroy.
				MarkdownDescription: "Permit applying an empty `member` map to a cloud that has members, revoking all of them. Defaults to `false`, which refuses that apply: an empty map is usually an accident, such as a `for_each` over a missing group. Never read back: after `terraform import` it is `false`, so a config setting `true` plans `false` -> `true`, which is expected.",
			},
			"member": schema.MapNestedAttribute{
				Required:            true,
				MarkdownDescription: "The complete set of members for this cloud, keyed by email address. **Anyone not listed is revoked**, including people granted access in the console and on the first apply. Keys that differ only in case are rejected at plan time. Declaring an organization admin is a plan-time error where the check can run (best-effort; otherwise it fails safely at apply).",
				NestedObject: schema.NestedAttributeObject{
					Attributes: map[string]schema.Attribute{
						"base_role": schema.StringAttribute{
							Required: true,
							// No OneOf: the roles API is being actively extended, and a
							// hard-coded enum would reject a new backend role until a
							// provider release. Known values documented instead.
							MarkdownDescription: "The member's role on this cloud. Known values are `owner`, `writer`, " +
								"`collaborator`, `project_viewer`, `compute_config_viewer` and `workload_operator`. " +
								"Not validated against a fixed list, as the API is being extended.",
						},
						"deny_roles": schema.ListAttribute{
							ElementType:         types.StringType,
							Optional:            true,
							MarkdownDescription: "Restrictions layered on top of `base_role`, never extra capability. The only accepted value is `cloud_read_only`, which a cloud `owner` cannot have; either mistake is rejected at plan time. Unlike the organization-scope equivalent, it does not restrict organization or project owners. A member with `cloud_read_only` may only hold `readonly` on this cloud's projects, and anything else is rejected at plan time.",
						},
						"projects": schema.MapAttribute{
							ElementType:         types.StringType,
							Optional:            true,
							MarkdownDescription: "This member's roles on projects under this cloud, keyed by project ID: `owner`, `write` or `readonly` (not `writer`); other values are rejected at plan time. Only the projects named here are managed: a role dropped from this map is revoked, and other projects are left alone. `null` after import; declaring projects brings them into scope on the next apply.",
						},
					},
				},
			},
			"unmanaged_grants": schema.ListNestedAttribute{
				Computed: true,
				// A real attribute rather than a warning, so `length(...) > 0` is
				// expressible in config and alertable in CI. A warning recurs on every
				// plan and gets scrolled past.
				//
				// Every branch that populates this must set it explicitly before the
				// first State.Set - a Computed list-of-objects left unknown has crashed
				// this provider before. No UseStateForUnknown: this tracks whether a
				// revoke failed or a demotion was held, which genuinely changes
				// between applies.
				MarkdownDescription: "Access this resource could not remove, or left in place because another grant failed or the cloud could have lost its last owner, with a reason for each. Non-empty means someone has access Terraform intends them not to have, so alert on `length(...) > 0`. Empty does not prove no access outside the projects you name. See [anyscale_cloud_access refused writes](../guides/rbac-migration.md#anyscale_cloud_access-refused-writes).",
				NestedObject: schema.NestedAttributeObject{
					Attributes: map[string]schema.Attribute{
						"email": schema.StringAttribute{
							Computed:            true,
							MarkdownDescription: "Email of the member whose grant could not be revoked.",
						},
						"project_id": schema.StringAttribute{
							Computed:            true,
							MarkdownDescription: "Project the grant applies to, or null when it is the cloud-level grant.",
						},
						"reason": schema.StringAttribute{
							Computed:            true,
							MarkdownDescription: "Why the access is still in place: what the API reported, or why the change was skipped.",
						},
					},
				},
			},
			"ungranted_members": schema.ListNestedAttribute{
				Computed: true,
				// The grant-side twin of unmanaged_grants, and deliberately a SEPARATE
				// attribute rather than folded into it: unmanaged_grants means "someone
				// still has access this configuration says they should not have" (an
				// unfinished revoke), while this means "someone may lack access this
				// configuration says they should have" (an unfinished grant) - opposite
				// problems needing opposite responses, which `length(unmanaged_grants) >
				// 0` alone could not distinguish if they shared one attribute.
				//
				// Populated when a grant fails partway through an apply, and for a
				// declared member Anyscale reports is no longer in the organization.
				// A failed grant makes this resource skip every revoke it would
				// otherwise have attempted in the same apply - see unmanaged_grants
				// for who that affects, recorded there with a reason naming the skip.
				// A departure does not skip revokes, once a user ID was recorded for
				// that email. The apply still converges rather than failing: erroring
				// after another member's grant already succeeded would leave state
				// tainted, scheduling a destroy-then-recreate on the next apply that
				// would revoke everyone this one DID manage to grant. Same discipline
				// as unmanaged_grants, same reason it exists.
				//
				// Every branch that populates this must set it explicitly before the
				// first State.Set - a Computed list-of-objects left unknown has crashed
				// this provider before. No UseStateForUnknown: this tracks whether a
				// grant failed, which genuinely changes between applies.
				MarkdownDescription: "Members this apply could not grant the declared role, including people reported as no longer in the organization, with a reason for each. Non-empty means someone may lack access the configuration declares or may still hold an earlier role, so alert on `length(...) > 0`. A failed grant skips all revokes in the same apply; a person reported as no longer in the organization does not, unless no declared owner could be granted and a pending revoke targets an owner or a member whose role could not be read. See [anyscale_cloud_access refused writes](../guides/rbac-migration.md#anyscale_cloud_access-refused-writes).",
				NestedObject: schema.NestedAttributeObject{
					Attributes: map[string]schema.Attribute{
						"email": schema.StringAttribute{
							Computed:            true,
							MarkdownDescription: "Email of the member whose grant could not be established.",
						},
						"project_id": schema.StringAttribute{
							Computed:            true,
							MarkdownDescription: "Project the grant applies to, or null when it is the cloud-level grant.",
						},
						"reason": schema.StringAttribute{
							Computed:            true,
							MarkdownDescription: "What the API reported when the grant was attempted.",
						},
					},
				},
			},
		},
		Blocks: map[string]schema.Block{
			"timeouts": timeouts.Block(ctx, timeouts.Opts{
				Create: true,
				Update: true,
				Delete: true,
				CreateDescription: "Maximum time to wait for a create's reconcile to finish, including every per-write " +
					"retry (e.g. `2m`, `10m`). Defaults to `5m`. Local to this provider - never sent to or read from the " +
					"Anyscale API.",
				UpdateDescription: "Maximum time to wait for an update's reconcile to finish. Defaults to `5m`, like `create`.",
				DeleteDescription: "Maximum time to wait for destroy's revoke pass to finish. Defaults to `5m`, like `create`.",
			}),
		},
	}
}

func (r *CloudAccessResource) Configure(ctx context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	if client, ok := clientFromProviderData(req.ProviderData, "Unexpected Resource Configure Type", &resp.Diagnostics); ok {
		r.client = client
	}
}

// Create reconciles the cloud to the configuration, revoking undeclared
// members exactly as Update does - Terraform is authoritative from the first
// apply, not the second. The revoke never appears in a plan: a member in
// neither config nor prior state is one Terraform has never read, so there
// is nothing to diff against. discloseFirstApplyRevoke (ModifyPlan) is the
// mitigation for that - see its own comment - and the resource page states
// the same limit for anyone reading state rather than a plan.
func (r *CloudAccessResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan CloudAccessResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}

	timeout, diags := plan.Timeouts.Create(ctx, defaultCloudAccessTimeout)
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	// State is written before any API call, with every Computed attribute
	// populated. The framework returns whatever Create put in resp.State
	// alongside an error, so a resource that errors partway through a reconcile
	// still lands in state with its id - which is what lets the next plan see it
	// rather than trying to create it a second time.
	plan.ID = types.StringValue(plan.CloudID.ValueString())
	plan.UnmanagedGrants = types.ListValueMust(cloudAccessUnmanagedGrantType(), []attr.Value{})
	plan.UngrantedMembers = types.ListValueMust(cloudAccessUnmanagedGrantType(), []attr.Value{})
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}

	// No prior state on a create, so no prior project declarations and therefore no
	// project revokes. Undeclared roles on an in-scope project are not this
	// resource's to remove - that is the authority boundary, not a create-only
	// exception. Create also has no readable private state, so it never has a
	// recorded user ID and a create always fails closed on a missing member.
	if converted := r.applyCloudAccess(ctx, &plan, types.MapNull(cloudAccessMemberType()), true, map[string]string{}, resp.Private, &resp.State, &resp.Diagnostics); converted {
		// Nothing was written, so leave nothing in state: an object kept beside
		// the error would be tainted and planned for replacement.
		resp.State.RemoveResource(ctx)
	}
}

// Read refreshes the whole member list from the API.
//
// It is the read half of a resource whose write half can revoke real people, so
// two rules govern it. First, only a genuine not-found removes the resource from
// state - a 500 or a timeout surfaces as a diagnostic, because treating any
// error as "gone" would let a transient failure evict the resource and let the
// next apply re-assert Terraform's view over whatever changed out of band.
// Second, a member the API reports is always represented, even when its roles
// cannot be: an existing member missing from state is invisible to an
// authoritative resource, which is the one failure here that loses someone's
// access rather than reporting it.
func (r *CloudAccessResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state CloudAccessResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	cloudID := state.CloudID.ValueString()
	if cloudID == "" {
		cloudID = state.ID.ValueString()
	}
	if cloudID == "" {
		resp.Diagnostics.AddError(
			"Cloud Access State Has No Cloud ID",
			"This resource's state carries neither cloud_id nor id, so there is nothing to refresh. Remove it from "+
				"state with 'terraform state rm' and import it again.",
		)
		return
	}

	// The calling identity is INVISIBLE to this resource, and Read is one of the
	// three places that has to agree on it. Reporting the caller while the
	// reconcile refuses to revoke them has no working outcome: the post-apply
	// state either contradicts the plan, which Core rejects as "provider produced
	// inconsistent result after apply", or omits them and the next Read puts them
	// back and proposes the same removal forever. Read cannot arbitrate by looking
	// at the configuration either - ReadRequest carries State, Private,
	// ProviderMeta and ClientCapabilities, and no Config. So the caller is absent
	// from read, plan and write alike, and declaring them is a plan-time error.
	caller, err := fetchCloudAccessCallerIdentity(ctx, r.client)
	if err != nil {
		// Deliberately an error rather than "report everyone and hope". An
		// unidentified caller means this refresh cannot tell whether it is about to
		// write the one member that must not appear in state, and a refresh that
		// fails is recoverable while a state that disagrees with the plan is not.
		resp.Diagnostics.AddError(
			"Could Not Identify The Calling Identity",
			fmt.Sprintf("This resource excludes the identity Terraform is authenticated as from the member list it "+
				"manages, so it must resolve that identity before it can refresh. Reading /api/v2/userinfo failed: %s\n\n"+
				"State is left unchanged. Retry the refresh.", extractAPIErrorDetail(err)),
		)
		return
	}

	remote, err := listCloudAccessMembers(ctx, r.client, cloudID)
	if err != nil {
		if cloudRolesFeatureDisabled(err) {
			resp.Diagnostics.AddError(cloudRolesDisabledSummary, cloudRolesDisabledDetail)
			return
		}
		if isOrgConvertedConflict(err) {
			// An organization that has converted cannot write through this
			// resource. Warning and keeping the last recorded list keeps every
			// plan and destroy working, with the warning saying the list is not
			// current access; the next apply's write still fails.
			addOrgConvertedReadKept(&resp.Diagnostics, state.Member, err)
			return
		}
		if errors.Is(err, ErrNotFound) {
			// The cloud itself is gone, which takes its member list with it. This is
			// the only branch that drops the resource from state.
			resp.State.RemoveResource(ctx)
			return
		}
		resp.Diagnostics.AddError(
			"Could Not Read Cloud Access",
			fmt.Sprintf("Reading the members of cloud %s failed: %s\n\nThe resource is left in state unchanged. Only a "+
				"genuine not-found removes it, so that a transient failure cannot cause the next apply to re-assert "+
				"Terraform's view over an out-of-band change.", cloudID, extractAPIErrorDetail(err)),
		)
		return
	}

	visible := make([]cloudAccessRemoteMember, 0, len(remote))
	for _, m := range remote {
		if caller.matches(m) {
			continue
		}
		visible = append(visible, m)
	}

	projectRoles, projectDiags, convertedErr := r.readScopedProjectRoles(ctx, state.Member)
	if convertedErr != nil {
		// The organization converted between the member-list read and this one:
		// the same warning with the whole prior state kept.
		addOrgConvertedReadKept(&resp.Diagnostics, state.Member, convertedErr)
		return
	}
	resp.Diagnostics.Append(projectDiags...)
	if resp.Diagnostics.HasError() {
		return
	}

	// The recorded IDs are read before this refresh adds its own: when an email has
	// passed to someone else, the new record would replace the one that says whose
	// entry it was. State and record then change together, so the next run finds
	// neither the old entry nor the old ID under that email.
	known := readCloudAccessKnownUserIDs(ctx, req.Private)
	memberMap, diags := cloudAccessMembersToState(ctx, visible, state.Member, projectRoles, known)
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}

	// Record every visible member's user ID and never remove one. The record has
	// to outlive the person: it is what later proves a declared member left.
	for _, m := range visible {
		if m.UserID != "" {
			known[cloudAccessFoldEmail(m.Email)] = m.UserID
		}
	}
	resp.Diagnostics.Append(writeCloudAccessKnownUserIDs(ctx, resp.Private, known)...)
	if resp.Diagnostics.HasError() {
		return
	}

	state.ID = types.StringValue(cloudID)
	state.CloudID = types.StringValue(cloudID)
	state.Member = memberMap

	// allow_empty_member_set is provider-side only, with no representation in
	// Anyscale, so a refresh has nothing to read it from and must leave whatever
	// is in state alone. The one exception is a state that has no value at all -
	// the shape a fresh import lands in - where the schema's own documented
	// contract is that it comes back as false.
	if state.AllowEmptyMemberSet.IsNull() || state.AllowEmptyMemberSet.IsUnknown() {
		state.AllowEmptyMemberSet = types.BoolValue(false)
	}

	// unmanaged_grants records what the LAST APPLY could not revoke, and
	// ungranted_members what it could not grant - neither is something any read
	// can recompute, so a refresh preserves both rather than clearing them.
	// Clearing either on refresh would silence an alert about a shortfall
	// Terraform already knows about, which is precisely what these attributes
	// exist to keep visible. Null (again, the fresh-import shape) becomes an
	// empty list, never left unknown: a Computed list-of-objects left unknown
	// has crashed this provider before.
	if state.UnmanagedGrants.IsNull() || state.UnmanagedGrants.IsUnknown() {
		state.UnmanagedGrants = types.ListValueMust(cloudAccessUnmanagedGrantType(), []attr.Value{})
	}
	if state.UngrantedMembers.IsNull() || state.UngrantedMembers.IsUnknown() {
		state.UngrantedMembers = types.ListValueMust(cloudAccessUnmanagedGrantType(), []attr.Value{})
	}

	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

// ImportState takes the cloud ID and lets Read populate the member list.
//
// The provider-side attributes are set here rather than left null, because
// Read deliberately preserves whatever it finds in them and a null would
// survive the refresh. All land on the value the schema documents for an
// import: allow_empty_member_set false (so an imported resource cannot empty a
// cloud until someone opts in, which is why a config that sets true shows a
// false -> true diff on its first plan), and unmanaged_grants / ungranted_members
// both empty (nothing has been attempted yet, so nothing has failed).
func (r *CloudAccessResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	if refuseRBACOnAzure(r.client, "anyscale_cloud_access", &resp.Diagnostics) {
		return
	}
	cloudID := strings.TrimSpace(req.ID)
	if cloudID == "" {
		resp.Diagnostics.AddError(
			"Invalid Import ID",
			"Import anyscale_cloud_access using the cloud's ID, for example 'terraform import "+
				"anyscale_cloud_access.example cld_abc123'.",
		)
		return
	}

	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), types.StringValue(cloudID))...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("cloud_id"), types.StringValue(cloudID))...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("allow_empty_member_set"), types.BoolValue(false))...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("unmanaged_grants"),
		types.ListValueMust(cloudAccessUnmanagedGrantType(), []attr.Value{}))...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("ungranted_members"),
		types.ListValueMust(cloudAccessUnmanagedGrantType(), []attr.Value{}))...)
}

// Update is the same reconcile as Create. There is no difference in behavior
// between the two, only in when Terraform calls them.
func (r *CloudAccessResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan CloudAccessResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}

	timeout, diags := plan.Timeouts.Update(ctx, defaultCloudAccessTimeout)
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	plan.ID = types.StringValue(plan.CloudID.ValueString())
	plan.UnmanagedGrants = types.ListValueMust(cloudAccessUnmanagedGrantType(), []attr.Value{})
	plan.UngrantedMembers = types.ListValueMust(cloudAccessUnmanagedGrantType(), []attr.Value{})
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}

	var priorState CloudAccessResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &priorState)...)
	if resp.Diagnostics.HasError() {
		return
	}

	known := readCloudAccessKnownUserIDs(ctx, req.Private)
	if converted := r.applyCloudAccess(ctx, &plan, priorState.Member, false, known, resp.Private, &resp.State, &resp.Diagnostics); converted {
		// Nothing was written, so state keeps the prior members rather than the
		// plan written above.
		resp.State.Raw = req.State.Raw
	}
}

// applyCloudAccess is the shared body of Create and Update. It reports whether
// the organization has converted to role bindings, in which case nothing was
// written, an error was added, and the caller must undo the state it wrote
// before the reconcile.
//
// Never re-reads or writes back `member` or `projects` after applying, on any
// path. Both are non-Computed, so Core requires the returned state to equal
// the plan exactly - a post-apply write can only match the plan (a no-op) or
// diverge from it ("provider produced inconsistent result after apply"). A
// post-apply write may only touch Computed attributes (unmanaged_grants,
// ungranted_members here), since only their planned value is Unknown. Drift
// in `member`/`projects` surfaces on the next Read/refresh instead.
func (r *CloudAccessResource) applyCloudAccess(
	ctx context.Context,
	plan *CloudAccessResourceModel,
	priorMember types.Map,
	create bool,
	known map[string]string,
	private privateStateSetter,
	state *tfsdk.State,
	diags *diag.Diagnostics,
) (orgConverted bool) {
	cloudID := plan.CloudID.ValueString()

	desired, desiredDiags := cloudAccessDesiredMembers(ctx, plan.Member)
	diags.Append(desiredDiags...)
	if diags.HasError() {
		return false
	}

	priorProjects, priorDiags := cloudAccessPriorProjectDeclarations(ctx, priorMember)
	diags.Append(priorDiags...)
	if diags.HasError() {
		return false
	}

	result, reconcileDiags := reconcileCloudAccess(ctx, r.client, cloudID, desired, cloudAccessReconcileOptions{
		RevokeUndeclared:             true,
		RefuseWhenAutoAddUserEnabled: true,
		RefuseWhenGroupPolicyBound:   true,
		PriorProjects:                priorProjects,
		Known:                        known,
	})
	diags.Append(reconcileDiags...)
	if result.OrgConvertedRead != nil {
		if create {
			addOrgConvertedCreateReadError(diags, result.OrgConvertedRead, "No changes were made.")
		} else {
			addOrgConvertedReadError(diags, result.OrgConvertedRead, "No changes were made.")
		}
		return true
	}
	if result.OrgConverted != nil {
		if isOrgConvertingConflict(result.OrgConverted) {
			logOrgConvertingRefusal(ctx, result.OrgConverted)
			addOrgConvertingError(diags, result.OrgConverted, "No changes were made.")
		} else {
			addOrgConvertedError(diags, result.OrgConverted, "No changes were made.")
		}
		return true
	}

	// Keep only declared emails, adding everyone this reconcile resolved. A
	// declared email whose lookup failed keeps its previously recorded ID so a
	// departure can still be proven on the next apply.
	nextKnown := make(map[string]string, len(desired))
	for folded := range desired {
		if id, ok := result.Resolved[folded]; ok && id != "" {
			nextKnown[folded] = id
			continue
		}
		if id, ok := known[folded]; ok && id != "" {
			nextKnown[folded] = id
		}
	}
	diags.Append(writeCloudAccessKnownUserIDs(ctx, private, nextKnown)...)

	// unmanaged_grants and ungranted_members are written even when the
	// reconcile errored: a revoke or grant that failed before the error is
	// still worth recording, and dropping it because a later step failed would
	// hide it.
	unmanaged, listDiags := grantModelsList(result.Unmanaged)
	diags.Append(listDiags...)
	if !listDiags.HasError() {
		plan.UnmanagedGrants = unmanaged
	}
	ungranted, ungrantedListDiags := grantModelsList(result.Ungranted)
	diags.Append(ungrantedListDiags...)
	if !ungrantedListDiags.HasError() {
		plan.UngrantedMembers = ungranted
	}
	diags.Append(state.Set(ctx, plan)...)
	return false
}

// cloudAccessMemberUserIDsKey is the provider private state key holding the map
// of lower-cased email to user ID recorded for members this resource has seen
// or granted. It holds no secret: emails and user IDs are ordinary state for
// other resources.
const cloudAccessMemberUserIDsKey = "member_user_ids"

// cloudAccessPrivateStateNil reports whether a private-state value is nil,
// including a typed nil pointer passed through the interface. The framework
// always supplies a real value at runtime; unit tests and hand-built requests
// can omit it, and a nil must never panic.
func cloudAccessPrivateStateNil(p any) bool {
	if p == nil {
		return true
	}
	v := reflect.ValueOf(p)
	return v.Kind() == reflect.Pointer && v.IsNil()
}

// readCloudAccessKnownUserIDs reads the recorded email-to-user-ID map from
// provider private state. An absent, unparseable or non-object value counts as
// no record: no recorded ID means no revoke is proven, which fails closed.
func readCloudAccessKnownUserIDs(ctx context.Context, private privateStateGetter) map[string]string {
	out := make(map[string]string)
	if cloudAccessPrivateStateNil(private) {
		return out
	}
	raw, diags := private.GetKey(ctx, cloudAccessMemberUserIDsKey)
	if diags.HasError() || len(raw) == 0 {
		return out
	}
	var parsed map[string]string
	if err := json.Unmarshal(raw, &parsed); err != nil || parsed == nil {
		return out
	}
	for email, id := range parsed {
		if id == "" {
			continue
		}
		out[cloudAccessFoldEmail(email)] = id
	}
	return out
}

// writeCloudAccessKnownUserIDs persists the recorded email-to-user-ID map.
func writeCloudAccessKnownUserIDs(ctx context.Context, private privateStateSetter, known map[string]string) diag.Diagnostics {
	var diags diag.Diagnostics
	if cloudAccessPrivateStateNil(private) {
		return diags
	}
	clean := make(map[string]string, len(known))
	for email, id := range known {
		if id == "" {
			continue
		}
		clean[cloudAccessFoldEmail(email)] = id
	}
	payload, err := json.Marshal(clean)
	if err != nil {
		diags.AddError(
			"Could Not Record Cloud Access Private State",
			fmt.Sprintf("Failed to serialize the recorded member user IDs: %s", err.Error()),
		)
		return diags
	}
	return private.SetKey(ctx, cloudAccessMemberUserIDsKey, payload)
}

// Delete revokes the members this resource manages.
//
// This is the destroy in this provider with the largest blast radius, and it is
// correct: the resource's authority IS the cloud's member list, so an absent
// state for it means nobody has access through it. The sharp edge is that
// Terraform cannot distinguish a deliberate removal from a for_each key typo -
// mitigation for that lives outside the provider, in prevent_destroy on
// production clouds, and is stated on the resource page.
//
// It revokes what STATE holds, not what the API currently reports. Someone
// granted access out of band after the last apply is not this resource's to
// remove on the way out: destroy removes what the resource had authority over,
// and it never had authority over a member it never saw.
func (r *CloudAccessResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state CloudAccessResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	timeout, timeoutDiags := state.Timeouts.Delete(ctx, defaultCloudAccessTimeout)
	resp.Diagnostics.Append(timeoutDiags...)
	if resp.Diagnostics.HasError() {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	cloudID := state.CloudID.ValueString()
	if cloudID == "" {
		cloudID = state.ID.ValueString()
	}

	managed, diags := cloudAccessDesiredMembers(ctx, state.Member)
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}
	if len(managed) == 0 {
		return
	}

	// An empty desired set with revokes enabled means "revoke everyone this
	// resource knows about", which is exactly destroy's meaning here.
	result, reconcileDiags := reconcileCloudAccess(ctx, r.client, cloudID, map[string]cloudAccessDesiredMember{},
		cloudAccessReconcileOptions{
			RevokeUndeclared: true,
			// Destroy does NOT refuse on an auto_add_user cloud, or on a group policy
			// binding. Both attempt every revoke, record each failure and name the
			// remedy, because refusing would strand the resource in state with no exit
			// but 'terraform state rm'.
			RefuseWhenAutoAddUserEnabled: false,
			RefuseWhenGroupPolicyBound:   false,
			// No PriorProjects on a destroy: removing each cloud collaborator cascades
			// to their permissions on that cloud's projects, so per-project revokes
			// would only produce 404s to misreport as failures.
		})
	resp.Diagnostics.Append(reconcileDiags...)
	if reconcileDiags.HasError() {
		return
	}

	if result.OrgConvertedRead != nil {
		// The member-list read is refused; no revoke was even attempted. The
		// same exit as the refused-write branch below: warn and leave state,
		// because erroring would strand the resource with no exit but
		// 'terraform state rm', which does the same thing less visibly.
		resp.Diagnostics.AddWarning(orgConvertedSummary, orgConvertedDeleteReadDetail(result.OrgConvertedRead)+fmt.Sprintf(
			"\n\nOn cloud %s, the member list could not be read and nothing was revoked; access is governed by role "+
				"bindings. The resource was removed from Terraform state.", cloudID))
		return
	}
	if result.OrgConverted != nil {
		if isOrgConvertingConflict(result.OrgConverted) {
			// An error with state KEPT - the opposite of the converted branch
			// below, on purpose. A conversion is temporary: the grants this
			// destroy would revoke are about to be migrated, and dropping the
			// resource now would silently surrender management of them. The
			// retry after the conversion completes lands in the converted
			// branch, which warns and drops as designed.
			logOrgConvertingRefusal(ctx, result.OrgConverted)
			addOrgConvertingError(&resp.Diagnostics, result.OrgConverted,
				fmt.Sprintf("On cloud %s, nothing was revoked and the resource stays in state. Retry the destroy after the conversion finishes.", cloudID))
			return
		}
		// Erroring would leave the resource undestroyable short of
		// 'terraform state rm', which does the same thing less visibly.
		resp.Diagnostics.AddWarning(orgConvertedSummary, orgConvertedDetail(result.OrgConverted)+fmt.Sprintf(
			"\n\nOn cloud %s, collaborator grants could not be revoked and were left in place; access is governed by role "+
				"bindings. The resource was removed from Terraform state.", cloudID))
		return
	}

	if len(result.Unmanaged) > 0 {
		// Destroy cannot record this in unmanaged_grants - the resource is leaving
		// state, so there is nowhere for the attribute to survive. A warning is the
		// only channel left, and it must name the people involved: after this
		// destroy completes there is no Terraform resource left to alert on.
		var names []string
		for _, g := range result.Unmanaged {
			names = append(names, fmt.Sprintf("%s (%s)", g.Email.ValueString(), g.Reason.ValueString()))
		}
		resp.Diagnostics.AddWarning(
			"Some Members Still Have Access After Destroy",
			fmt.Sprintf("Destroying this resource could not revoke %d member(s) of cloud %s, and they still have "+
				"access:\n\n%s\n\nUnlike an apply, a destroy cannot record this in unmanaged_grants - the resource is "+
				"leaving state, so there will be no Terraform resource left to alert on. Remove them manually.",
				len(result.Unmanaged), cloudID, strings.Join(names, "\n")),
		)
	}
}

// ValidateConfig enforces the invariants that can be checked from configuration
// alone. The empty-member-set guard is NOT here and cannot be: it has to compare
// config against prior state ("is the cloud currently non-empty?"), and
// ValidateConfigRequest carries only Config. That guard lives in ModifyPlan,
// whose request carries Config, State and Plan.
func (r *CloudAccessResource) ValidateConfig(ctx context.Context, req resource.ValidateConfigRequest, resp *resource.ValidateConfigResponse) {
	var config CloudAccessResourceModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &config)...)
	if resp.Diagnostics.HasError() {
		return
	}

	// Unknown at validate time means a value computed from another resource; there
	// is nothing to check yet and Terraform will validate again once it is known.
	if config.Member.IsNull() || config.Member.IsUnknown() {
		return
	}

	members := make(map[string]CloudAccessMemberModel, len(config.Member.Elements()))
	resp.Diagnostics.Append(config.Member.ElementsAs(ctx, &members, false)...)
	if resp.Diagnostics.HasError() {
		return
	}

	// Terraform already rejects duplicate map keys, but its comparison is a
	// case-SENSITIVE string match, so "Alice@x.com" and "alice@x.com" are two
	// valid keys to it and one identity to Anyscale. Left alone, the second grant
	// silently overwrites the first and the config looks like it declared two
	// different people. Catch it here, naming BOTH spellings so the user can see
	// which line to fix.
	seen := make(map[string]string, len(members))
	for email := range members {
		folded := strings.ToLower(strings.TrimSpace(email))
		if first, dup := seen[folded]; dup {
			resp.Diagnostics.AddAttributeError(
				path.Root("member"),
				"Duplicate Member Email",
				fmt.Sprintf("%q and %q differ only in capitalization or surrounding whitespace, but Anyscale treats "+
					"them as the same person. Terraform's own duplicate-key check is case-sensitive and will not "+
					"catch this. Remove one of them.", first, email),
			)
			continue
		}
		seen[folded] = email
	}

	for email, m := range members {
		memberPath := path.Root("member").AtMapKey(email)

		// base_role is Required, so it cannot be null - but Required does not stop an
		// empty string, which would reach the API as a role that does not exist.
		if !m.BaseRole.IsUnknown() && strings.TrimSpace(m.BaseRole.ValueString()) == "" {
			resp.Diagnostics.AddAttributeError(
				memberPath.AtName("base_role"),
				"Empty Cloud Role",
				fmt.Sprintf("Member %q has an empty base_role. Every member of a cloud must have a role; if they "+
					"should not have access, remove them from the member map instead.", email),
			)
		}

		// Both remaining checks read project roles through resolvedStringMapValues
		// rather than ElementsAs, and deny roles through resolvedStringListValues,
		// because a value interpolated from something Terraform has not resolved yet
		// is unknown at validate time and converting it to a Go string is an error.
		// Reporting that as a config error would fail a legitimate config; Terraform
		// validates again once the value is known.
		projects := resolvedStringMapValues(m.Projects)
		denyRoles := resolvedStringListValues(m.DenyRoles)

		// The project-vocabulary check runs BEFORE the deny-role check below,
		// deliberately: a "writer" project role is wrong whether or not the member
		// has any deny roles, and the deny-role check does nothing for a member with
		// none - which is the common case. Ordering these the other way, with the
		// early-continue the deny-role check needs, would leave this validator silent
		// for most configs that hit the typo.
		for projectID, level := range projects {
			// Folded and trimmed, matching how base_role is checked two blocks above
			// and how email identity is compared throughout this resource. Without it
			// " writer" and "Writer" slip past a validator whose whole purpose is
			// catching a typo, and 422 at apply time instead.
			if !strings.EqualFold(strings.TrimSpace(level), cloudAccessCloudWriteRole) {
				continue
			}
			resp.Diagnostics.AddAttributeError(
				memberPath.AtName("projects").AtMapKey(projectID),
				"Cloud Role Spelling Used For A Project Role",
				fmt.Sprintf("Member %q is granted %q on project %s, but a project only accepts `owner`, `write` or `readonly`, "+
					"and Anyscale rejects %q on one. Did you mean %q?\n\nThe cloud role vocabulary this resource's "+
					"base_role speaks uses %q; a project collaborator is a %q. They are near-homographs for unrelated "+
					"grants, not two spellings of one role.",
					email, cloudAccessCloudWriteRole, projectID, cloudAccessCloudWriteRole, cloudAccessProjectWriteRole,
					cloudAccessCloudWriteRole, cloudAccessProjectWriteRole),
			)
		}

		// Any project role outside the three the backend accepts is a 422 at apply.
		// "writer" is the near-miss with its own did-you-mean above.
		for projectID, level := range projects {
			if strings.EqualFold(strings.TrimSpace(level), cloudAccessCloudWriteRole) {
				continue // reported above, with its did-you-mean
			}
			switch level {
			case cloudAccessProjectOwnerRole, cloudAccessProjectWriteRole, cloudAccessReadOnlyProjectRole:
			default:
				resp.Diagnostics.AddAttributeError(
					memberPath.AtName("projects").AtMapKey(projectID),
					"Unknown Project Role",
					fmt.Sprintf("Member %q is granted %q on project %s, but a project only accepts `owner`, `write` or `readonly`.",
						email, level, projectID),
				)
			}
		}

		// Cloud deny roles: the backend accepts only cloud_read_only, and refuses it
		// for an owner ("Cloud owners cannot be read-only").
		for _, role := range denyRoles {
			if role != cloudAccessReadOnlyDenyRole {
				resp.Diagnostics.AddAttributeError(
					memberPath.AtName("deny_roles"),
					"Unknown Cloud Deny Role",
					fmt.Sprintf("Member %q has deny role %q, but the only cloud deny role is %q.",
						email, role, cloudAccessReadOnlyDenyRole),
				)
			}
		}
		if !m.BaseRole.IsUnknown() && strings.TrimSpace(m.BaseRole.ValueString()) == cloudAccessCloudOwnerRole &&
			slices.Contains(denyRoles, cloudAccessReadOnlyDenyRole) {
			resp.Diagnostics.AddAttributeError(
				memberPath.AtName("deny_roles"),
				"Cloud Owner Cannot Be Read-Only",
				fmt.Sprintf("Member %q is a cloud `owner` and also has the %q deny role. Anyscale rejects this "+
					"combination. Remove the deny role, or give the member a different base_role.",
					email, cloudAccessReadOnlyDenyRole),
			)
		}

		// A member carrying cloud_read_only can only hold readonly on this cloud's
		// projects - the backend 422s anything else. This is genuinely a cross-field
		// constraint spanning a member's cloud deny roles and their project roles,
		// which is exactly why the two live in one resource: split apart, this could
		// only ever surface as a confusing failure partway through an apply.
		//
		// Gated on cloud_read_only being definitely PRESENT, which is why an
		// unresolved deny_roles element does not need to suppress this check: an
		// unknown element cannot hide a value that is already visible, and if
		// cloud_read_only turns out to be the unknown one, the check simply does not
		// fire this pass and Terraform validates again once it resolves.
		if !slices.Contains(denyRoles, cloudAccessReadOnlyDenyRole) {
			continue
		}
		for projectID, level := range projects {
			if level == cloudAccessReadOnlyProjectRole {
				continue
			}
			resp.Diagnostics.AddAttributeError(
				memberPath.AtName("projects").AtMapKey(projectID),
				"Project Role Conflicts With cloud_read_only",
				fmt.Sprintf("Member %q has the %q deny role on this cloud, so they can only be granted %q on its "+
					"projects, but project %s grants %q. Anyscale rejects this combination. Either remove %q from "+
					"their deny_roles or lower this project role to %q.",
					email, cloudAccessReadOnlyDenyRole, cloudAccessReadOnlyProjectRole, projectID, level,
					cloudAccessReadOnlyDenyRole, cloudAccessReadOnlyProjectRole),
			)
		}
	}
}

// cloudAccessUnmanagedGrantType is the element type of unmanaged_grants. It
// must stay in step with the schema's NestedObject; the framework hard-errors
// on a mismatch in either direction.
func cloudAccessUnmanagedGrantType() attr.Type {
	return types.ObjectType{AttrTypes: map[string]attr.Type{
		"email":      types.StringType,
		"project_id": types.StringType,
		"reason":     types.StringType,
	}}
}

// cloudAccessMemberType is the element type of the member map.
func cloudAccessMemberType() attr.Type {
	return types.ObjectType{AttrTypes: map[string]attr.Type{
		"base_role":  types.StringType,
		"deny_roles": types.ListType{ElemType: types.StringType},
		"projects":   types.MapType{ElemType: types.StringType},
	}}
}

// cloudAccessMembersToState converts the API's view of a cloud's members into
// the member map, using priorMember (the map already in state, which is null on
// import) to preserve shapes the wire cannot express.
//
// THE ROLE COUNT IS THE SUBTLE PART. The roles endpoint reports base_roles as a
// list, and this provider only ever writes exactly one, but two other counts are
// reachable and they are NOT the same kind of event:
//
//   - ZERO is ordinary, not an anomaly. A member added through the legacy
//     collaborator path - the Anyscale console, or the API's permission_level
//     endpoint - has a membership row and no role row. Erroring on that would
//     make this resource unusable against most real clouds, and warning on it
//     would emit noise on every refresh for a completely normal cloud.
//   - MORE THAN ONE is a genuine anomaly, only reachable through a directory-sync
//     interaction outside this resource's writes. It gets a warning naming what
//     was found.
//
// Both land base_role as NULL rather than guessing an element or dropping the
// member, and that choice does real work in both directions. A member the
// configuration declares shows a diff and the next apply writes the declared
// role - which, for the multi-role case, is also what repairs it, since the roles
// write is a SET. A member the configuration does not declare stays visible as
// an undeclared member, so authoritative mode can act on it. Dropping the member
// instead - the intuitive reading of "we cannot represent this" - would hide an
// existing member from the one resource whose job is to know the whole set.
func cloudAccessMembersToState(
	ctx context.Context,
	remote []cloudAccessRemoteMember,
	priorMember types.Map,
	projectRoles map[string]map[string]string,
	known map[string]string,
) (types.Map, diag.Diagnostics) {
	var diags diag.Diagnostics

	// Prior entries are looked up case-INSENSITIVELY. Email identity is not
	// case-sensitive to Anyscale, so a config key of "Alice@x.com" and an API
	// response of "alice@x.com" are one person; matching them exactly would treat
	// the API's spelling as a new member and the config's as a departed one.
	prior := make(map[string]CloudAccessMemberModel)
	priorSpelling := make(map[string]string)
	if !priorMember.IsNull() && !priorMember.IsUnknown() {
		raw := make(map[string]CloudAccessMemberModel, len(priorMember.Elements()))
		diags.Append(priorMember.ElementsAs(ctx, &raw, false)...)
		if diags.HasError() {
			return types.MapNull(cloudAccessMemberType()), diags
		}
		for email, m := range raw {
			prior[strings.ToLower(strings.TrimSpace(email))] = m
			priorSpelling[strings.ToLower(strings.TrimSpace(email))] = email
		}
	}

	// A prior entry follows the person, by recorded user ID, to the email they have
	// now. Their entry is then keyed by the new email, so the plan shows the change.
	// Whoever holds the old email now starts with no prior entry.
	priorAddresses := cloudAccessPriorAddresses(slices.Collect(maps.Keys(prior)), known, remote, nil)

	elements := make(map[string]attr.Value, len(remote))
	for _, m := range remote {
		priorEntry, hadPrior := cloudAccessJoinPrior(prior, priorAddresses[cloudAccessFoldEmail(m.Email)])

		baseRole := types.StringNull()
		switch {
		case len(m.BaseRoles) == 1:
			baseRole = types.StringValue(m.BaseRoles[0])
		case len(m.BaseRoles) > 1:
			diags.AddWarning(
				"Cloud Member Has More Than One Base Role",
				fmt.Sprintf("Member %s holds %d base roles on this cloud (%v), but a member is expected to hold exactly "+
					"one. This is only reachable through a change made outside this resource, which always writes a "+
					"single role.\n\nbase_role is reported as null for this member rather than guessing which of the %d "+
					"applies. If your configuration declares a role for them, the next apply writes it and replaces the "+
					"whole set, which resolves this.", m.Email, len(m.BaseRoles), m.BaseRoles, len(m.BaseRoles)),
			)
		}

		// The wire cannot distinguish "deny_roles was never declared" from
		// "deny_roles was declared as []", because both are sent as an empty list
		// and both come back as one. Reproducing a single shape unconditionally
		// would put a permanent diff against whichever the practitioner wrote, so an
		// empty result keeps prior state's shape. A non-empty result always wins:
		// that is real current server state.
		denyRoles := types.ListNull(types.StringType)
		switch {
		case len(m.DenyRoles) > 0:
			list, listDiags := types.ListValueFrom(ctx, types.StringType, m.DenyRoles)
			diags.Append(listDiags...)
			denyRoles = list
		case hadPrior && !priorEntry.DenyRoles.IsNull() && !priorEntry.DenyRoles.IsUnknown():
			list, listDiags := types.ListValueFrom(ctx, types.StringType, []string{})
			diags.Append(listDiags...)
			denyRoles = list
		}

		// PROJECT ROLES ARE REFRESHED, BUT ONLY WITHIN SCOPE. This resource is
		// authoritative over the projects the configuration NAMES, not over every
		// project under the cloud - so the read covers exactly the projects already
		// present in state for this member, and nothing else.
		//
		// The alternative, enumerating every project under the cloud, was rejected on
		// authority rather than cost: adopting this resource would then silently take
		// ownership of projects the practitioner never mentioned, and strip roles on
		// them. A disclosed blind spot beats an ownership escalation discovered
		// during an apply.
		//
		// What the scope costs, stated so it is not mistaken for a bug: a role granted
		// out of band on a project no configuration names is invisible here. What it
		// does NOT cost is drift detection on declared projects - a role dropped from
		// one of those is read as absent and revoked, which is the whole point.
		//
		// A cold import has no prior state, so nothing is in scope and projects lands
		// null. The first apply against a configuration that declares project roles
		// then writes them and brings them into scope.
		projects := types.MapNull(types.StringType)
		if hadPrior && !priorEntry.Projects.IsNull() && !priorEntry.Projects.IsUnknown() {
			inScope := priorEntry.Projects.Elements()
			current := make(map[string]attr.Value, len(inScope))
			for projectID := range inScope {
				roles, read := projectRoles[projectID]
				if !read {
					// Not read this pass. Carrying the prior value is the only safe
					// choice: reporting the role as absent would have an authoritative
					// apply revoke access on the strength of a project it never looked at.
					current[projectID] = inScope[projectID]
					continue
				}
				level, held := roles[m.UserID]
				if !held {
					// Genuinely gone. Omitted rather than carried, so the drift shows.
					continue
				}
				current[projectID] = types.StringValue(level)
			}
			projectMap, projectDiags := types.MapValue(types.StringType, current)
			diags.Append(projectDiags...)
			if diags.HasError() {
				return types.MapNull(cloudAccessMemberType()), diags
			}
			projects = projectMap
		}

		obj, objDiags := types.ObjectValue(
			map[string]attr.Type{
				"base_role":  types.StringType,
				"deny_roles": types.ListType{ElemType: types.StringType},
				"projects":   types.MapType{ElemType: types.StringType},
			},
			map[string]attr.Value{
				"base_role":  baseRole,
				"deny_roles": denyRoles,
				"projects":   projects,
			},
		)
		diags.Append(objDiags...)
		if diags.HasError() {
			return types.MapNull(cloudAccessMemberType()), diags
		}

		// Keyed by prior state's spelling of the email when there is one. The API
		// lowercases emails, and the map key is not Computed, so re-keying a
		// configured "Alice@x.com" to "alice@x.com" would plan a remove-and-add on
		// every run. Only a member with no prior entry under this email (an import, or
		// an email that changed) takes the API's spelling.
		key := m.Email
		if spelled, ok := priorSpelling[strings.ToLower(strings.TrimSpace(m.Email))]; ok {
			key = spelled
		}
		elements[key] = obj
	}

	result, resultDiags := types.MapValue(cloudAccessMemberType(), elements)
	diags.Append(resultDiags...)
	return result, diags
}

// cloudAccessJoinPrior joins the prior entries of one person. The last address
// supplies everything but projects, which are the union of all of them, with a
// later address winning a conflict.
func cloudAccessJoinPrior(prior map[string]CloudAccessMemberModel, addresses []string) (CloudAccessMemberModel, bool) {
	if len(addresses) == 0 {
		return CloudAccessMemberModel{}, false
	}
	joined := prior[addresses[len(addresses)-1]]
	if len(addresses) == 1 {
		return joined, true
	}
	projects := map[string]attr.Value{}
	declared := false
	for _, address := range addresses {
		p := prior[address].Projects
		if p.IsNull() || p.IsUnknown() {
			continue
		}
		declared = true
		maps.Copy(projects, p.Elements())
	}
	if declared {
		joined.Projects = types.MapValueMust(types.StringType, projects)
	}
	return joined, true
}

// resolvedStringMapValues returns the entries of a string map whose values
// Terraform has actually resolved, skipping null and unknown ones. A null or
// unknown map yields an empty result.
//
// This exists instead of ElementsAs because ElementsAs into a
// map[string]string errors on an unknown element, and at validate time an
// unknown element is the ordinary shape of a value interpolated from another
// resource - not a config mistake. Surfacing it as an error would fail a
// legitimate config; skipping it lets every value the practitioner did type get
// checked, and Terraform re-validates once the rest resolve.
func resolvedStringMapValues(m types.Map) map[string]string {
	if m.IsNull() || m.IsUnknown() {
		return nil
	}
	out := make(map[string]string, len(m.Elements()))
	for k, v := range m.Elements() {
		s, ok := v.(types.String)
		if !ok || s.IsNull() || s.IsUnknown() {
			continue
		}
		out[k] = s.ValueString()
	}
	return out
}

// resolvedStringListValues is resolvedStringMapValues for a list. Callers must
// treat the result as possibly incomplete: it can prove a value is PRESENT but
// never that one is absent, since a skipped unknown element could be it.
func resolvedStringListValues(l types.List) []string {
	if l.IsNull() || l.IsUnknown() {
		return nil
	}
	out := make([]string, 0, len(l.Elements()))
	for _, v := range l.Elements() {
		s, ok := v.(types.String)
		if !ok || s.IsNull() || s.IsUnknown() {
			continue
		}
		out = append(out, s.ValueString())
	}
	return out
}

// ModifyPlan implements the empty-member-set guard.
//
// This CANNOT live in ValidateConfig. The question is "would this apply empty a
// cloud that currently has members?", which is inherently a comparison against
// prior state, and ValidateConfigRequest carries only Config. ModifyPlan
// receives Config, State and Plan, so it is the only hook that can ask it.
//
// The guard exists because an empty member map is usually an accident: a
// for_each over a mistyped or missing upstream group renders byte-identically
// to a deliberate purge. It is deliberately NOT satisfied by distinguishing an
// omitted map from an empty one, since the accident produces exactly the empty
// one - the opt-in has to live outside the data path it protects.
func (r *CloudAccessResource) ModifyPlan(ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse) {
	// Before the guards below, which call the API.
	if refuseRBACPlanOnAzure(r.client, "anyscale_cloud_access", req, resp) {
		return
	}

	// Resolved once and threaded through both guards below that use it, rather
	// than each independently calling GET /api/v2/userinfo - the caller check
	// and the disclosure warning both run on the same create plan, and this is
	// the only thing they'd otherwise both fetch.
	var caller cloudAccessCallerIdentity
	var callerErr error
	if r.client != nil && !req.Plan.Raw.IsNull() {
		caller, callerErr = fetchCloudAccessCallerIdentity(ctx, r.client)
	}

	// The caller check runs before the create/destroy short-circuit below, because
	// declaring the caller is wrong on a create too - the empty-member-set guard is
	// the thing that only makes sense with prior state, not this.
	if !req.Plan.Raw.IsNull() {
		r.refuseDeclaringTheCaller(ctx, req.Plan, caller, callerErr, &resp.Diagnostics)
		// Null state member (a create, or a read that failed) leaves nothing
		// to skip against, and the check runs.
		var stateMember types.Map
		_ = req.State.GetAttribute(ctx, path.Root("member"), &stateMember)
		r.refuseDeclaringOrgAdmins(ctx, req.Plan, stateMember, &resp.Diagnostics)
	}

	// State null + Plan non-null is specifically a create: the one case where
	// Read has never run against this cloud, so nothing has ever shown the
	// practitioner who is about to be revoked. An update's revoke is already
	// visible as an ordinary plan diff against prior state; this warning would
	// be redundant there and is deliberately scoped out.
	if req.State.Raw.IsNull() && !req.Plan.Raw.IsNull() {
		r.discloseFirstApplyRevoke(ctx, req.Plan, caller, &resp.Diagnostics)
	}

	// No prior state means a create: there are no members to revoke, so an empty
	// map is harmless. No plan means a destroy, which is governed by the
	// prevent_destroy guidance on the resource page rather than by this attribute.
	if req.State.Raw.IsNull() || req.Plan.Raw.IsNull() {
		return
	}

	var plan CloudAccessResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}

	// An unknown member map is computed from something not yet resolved; there is
	// nothing to judge and Terraform will re-plan once it is known.
	if plan.Member.IsUnknown() {
		return
	}
	if len(plan.Member.Elements()) > 0 {
		return
	}

	var state CloudAccessResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	currentCount := len(state.Member.Elements())
	if currentCount == 0 {
		// Already empty - emptying it again revokes nobody.
		return
	}

	// Unknown means the value is computed and Terraform cannot confirm the opt-in
	// at plan time. Treat that as NOT opted in: the whole point is that this
	// decision is reviewable in the plan, and a guard that passes because its own
	// signal is unresolved is not a guard.
	if plan.AllowEmptyMemberSet.ValueBool() && !plan.AllowEmptyMemberSet.IsUnknown() {
		return
	}

	cloudID := plan.CloudID.ValueString()
	if cloudID == "" {
		cloudID = state.CloudID.ValueString()
	}

	resp.Diagnostics.AddAttributeError(
		path.Root("member"),
		"Refusing To Revoke Every Member Of This Cloud",
		fmt.Sprintf("This apply would remove all %d member(s) from cloud %s, because the member map is empty and "+
			"this resource is authoritative over that cloud's members.\n\n"+
			"This is usually an accident - a for_each over a mistyped or missing group produces an empty map that "+
			"looks identical to a deliberate purge. Check the expression feeding `member` first.\n\n"+
			"If revoking all %d member(s) is genuinely what you want, set `allow_empty_member_set = true` on this "+
			"resource.", currentCount, cloudID, currentCount),
	)
}

// refuseDeclaringTheCaller reports an error if the plan declares the identity
// Terraform is authenticated as.
//
// This resource manages OTHER people's access to a cloud; the operator's own
// access is out of scope by construction, which is what makes the caller
// consistently absent from read, plan and write. Declaring them would otherwise
// propose an addition on every plan forever, since Read never reports them.
//
// Two deliberate weaknesses, both preferable to their alternatives:
//
//   - It lives in ModifyPlan rather than ValidateConfig because it needs an API
//     call, and ValidateConfig can run before the provider is configured, so the
//     client may be nil there. Same reason the empty-member-set guard is here.
//   - If the caller cannot be resolved, the check is SKIPPED rather than failed.
//     What actually prevents an operator locking themselves out is the reconcile's
//     own exclusion, which fails closed; all that is lost here is a friendly
//     plan-time message. A hard failure would turn a transient userinfo blip into
//     an unplannable configuration.
//
// The excluded identity is TOKEN-dependent, and that is worth being clear about
// because it is easy to misread as a protected-persons list. Whoever runs the
// apply is safe during that apply. A colleague who ran it last week and is not
// declared in the configuration is still revoked, correctly - that is the
// resource's contract.
func (r *CloudAccessResource) refuseDeclaringTheCaller(
	ctx context.Context, plan tfsdk.Plan, caller cloudAccessCallerIdentity, callerErr error, diags *diag.Diagnostics,
) {
	if r.client == nil {
		return
	}

	var member types.Map
	if getDiags := plan.GetAttribute(ctx, path.Root("member"), &member); getDiags.HasError() {
		return
	}
	if member.IsNull() || member.IsUnknown() || len(member.Elements()) == 0 {
		return
	}

	if callerErr != nil || caller.Email == "" {
		return
	}
	callerEmail := cloudAccessFoldEmail(caller.Email)

	for email := range member.Elements() {
		if cloudAccessFoldEmail(email) != callerEmail {
			continue
		}
		diags.AddAttributeError(
			path.Root("member").AtMapKey(email),
			"Cannot Manage Your Own Cloud Access Here",
			fmt.Sprintf("%q is the identity Terraform is authenticated as, and this resource cannot manage it. Remove "+
				"that entry from member.\n\nThe resource deliberately excludes the calling identity from the member list "+
				"it owns, so that an authoritative apply can never revoke your own access to the cloud you are managing. "+
				"That exclusion applies to reading as well as writing, so a declared entry for yourself would be proposed "+
				"as an addition on every plan and never converge.\n\nNote this is scoped to whoever runs the apply, not "+
				"to a list of protected people: another operator who is not declared here is still revoked.", email),
		)
		return
	}
}

// refuseDeclaringOrgAdmins reports an error if the plan declares an
// organization admin as a member - the cloud roles write refuses
// outright to change an org admin's role, and catching that mid-reconcile
// (after some other member's grant already succeeded) leaves no acceptable
// outcome: erroring taints Create, and unmanaged_grants isn't the right place
// to record a grant that was never made.
//
// Best-effort, not a guarantee: the backend's real check is a live SpiceDB
// ORG_OWNER lookup with no provider-facing equivalent, so nothing read here
// can predict it with certainty. The reconcile's own write-side handling is
// what actually protects a practitioner if this warning misses.
//
// Proxy is base_role from the singular organization-collaborator GET, one
// call per declared member - deliberately not permission_level from the list
// endpoint, which is relationally-served and can diverge from ORG_OWNER after
// a legacy-path change; the singular GET reads from the same store ORG_OWNER
// does, so the two go stale together.
//
// Same placement and skip-if-unresolvable discipline as
// refuseDeclaringTheCaller (needs an API call, so can't live in
// ValidateConfig; an unresolvable member's check is skipped, not failed) but
// unlike the caller, every offending member is reported, not just the first.
// No mirror guard needed on Read: org admins are filtered out of
// member-search entirely, so they're already invisible and never revoked.
func (r *CloudAccessResource) refuseDeclaringOrgAdmins(ctx context.Context, plan tfsdk.Plan, stateMember types.Map, diags *diag.Diagnostics) {
	if r.client == nil {
		return
	}

	var member types.Map
	if getDiags := plan.GetAttribute(ctx, path.Root("member"), &member); getDiags.HasError() {
		return
	}
	if member.IsNull() || member.IsUnknown() || len(member.Elements()) == 0 {
		return
	}

	for email := range member.Elements() {
		// Run the check only when this declaration would change: an entry
		// identical to the refreshed state's is re-applying what the backend
		// already answered, so plan-time makes no API call for it. This is
		// what keeps 'terraform destroy' - which plans the configuration
		// first - off this read for an unchanged resource entirely.
		if !stateMember.IsNull() && !stateMember.IsUnknown() {
			if prior, ok := stateMember.Elements()[email]; ok && prior.Equal(member.Elements()[email]) {
				continue
			}
		}
		isAdmin, err := cloudAccessLikelyOrgAdmin(ctx, r.client, email)
		if err != nil {
			// Unresolvable for THIS member only - every other declared member is
			// still checked. Most commonly this is simply "not an org member yet",
			// which is not this check's business to report; the grant call surfaces
			// that error on its own terms.
			continue
		}
		if !isAdmin {
			continue
		}
		// This check stays an ERROR, unlike the plan-time API checks
		// the destroy-gate contract downgrades to warnings: an error here
		// also blocked 'terraform destroy', but the fix is the unchanged-
		// member skip above, not a warning. The reconcile deliberately
		// treats a refused grant as non-fatal (ungranted_members plus a
		// warning, to avoid tainting), so a downgraded check would mean an
		// apply that appears to succeed while never granting the admin -
		// and every later plan retrying it. Apply cannot refuse here, so
		// the plan must.
		diags.AddAttributeError(
			path.Root("member").AtMapKey(email),
			"This Member Appears To Be An Organization Admin",
			fmt.Sprintf("%q appears to be an organization admin, based on the best available signal this resource can "+
				"read - not a guarantee. If they are, the cloud roles API refuses to change an organization admin's role, "+
				"and this resource has no way to recover from that failure mid-apply. Remove that entry from member.\n\n"+
				"Organization admins are outside this resource's scope in both directions: the member-search endpoint "+
				"this resource reads never reports them, so a real admin is already invisible on refresh and never "+
				"revoked. Declaring one here would only ever fail the write - and discovering that after another "+
				"member's grant already succeeded is exactly the situation this early check exists to catch, even "+
				"though it cannot catch every case.", email),
		)
	}
}

// discloseFirstApplyRevoke names, at plan time, every remote member of this
// cloud who is not declared in the plan's member map - the set Create's
// authoritative reconcile is about to revoke, on THIS apply, before Read has
// ever shown them to the practitioner any other way.
//
// Always a Warning, never an Error: a legitimate first apply over a cloud
// nobody has managed with Terraform before must still be able to proceed.
// This exists to make that apply's consequences visible, not to block it.
//
// Skips (rather than warns) when cloud_id or member is unresolved - both are
// Required attributes that can still be Unknown when computed from another
// resource, and there is nothing to read yet; Terraform re-plans once they
// are known and this runs again then.
//
// caller is resolved once by ModifyPlan and passed in rather than fetched
// here, since refuseDeclaringTheCaller needs the same identity on the same
// plan; a caller that could not be resolved arrives as the zero value, which
// cloudAccessFirstApplyRevokeSet's use of it below already treats as "matches
// nobody" - the same safer-failure-direction behavior as before, without a
// second GET /api/v2/userinfo to get it.
func (r *CloudAccessResource) discloseFirstApplyRevoke(
	ctx context.Context, plan tfsdk.Plan, caller cloudAccessCallerIdentity, diags *diag.Diagnostics,
) {
	if r.client == nil {
		return
	}

	var cloudID types.String
	if getDiags := plan.GetAttribute(ctx, path.Root("cloud_id"), &cloudID); getDiags.HasError() {
		return
	}
	if cloudID.IsUnknown() || cloudID.ValueString() == "" {
		return
	}

	var member types.Map
	if getDiags := plan.GetAttribute(ctx, path.Root("member"), &member); getDiags.HasError() {
		return
	}
	if member.IsUnknown() {
		return
	}

	// A null or empty member map is not skipped here the way the other guards
	// skip it - declaring nobody is exactly the case where every remote member
	// would be revoked, so it is the case this warning most needs to fire for.
	declared := make(map[string]bool, len(member.Elements()))
	for email := range member.Elements() {
		declared[cloudAccessFoldEmail(email)] = true
	}

	revoked, determined, err := cloudAccessFirstApplyRevokeSet(ctx, r.client, cloudID.ValueString(), declared, caller)
	if !determined {
		if isOrgConvertedConflict(err) {
			// Fail-closed with the same classification as Read: in a converted
			// organization this resource can neither read who has access nor
			// manage it, and this warning should not read like a transient miss.
			diags.AddWarning(orgConvertedSummary, orgConvertedCreateReadDetail(err)+
				"\n\nThe disclosure could not name who a first apply would revoke, and the create itself will be refused "+
				"for the same reason. Nothing here blocks the plan; the apply fails with this same refusal.")
			return
		}
		// FAILS LOUDLY rather than skipping silently - a silent skip here would
		// recreate the exact undisclosed-revoke hazard this warning exists to
		// remove, while looking identical in plan output to "nobody else has
		// access". Same determined-flag shape as organizationRequiresSSO, for the
		// same reason: false-because-checked and false-because-could-not-check
		// must never collapse into the same value.
		diags.AddWarning(
			"Cloud Access Disclosure Did Not Run",
			fmt.Sprintf("This create is authoritative and will revoke any existing member of cloud %s not declared "+
				"in `member`, including on this first apply - but the current member list could not be read, so this "+
				"plan CANNOT NAME who that would be. Reading it failed: %s\n\n"+
				"Nothing here blocks the apply. If you proceed, it does so without the protection this warning "+
				"exists to provide. Re-run `terraform plan` once the read succeeds, and review who it names, before "+
				"applying against a cloud you have not already reviewed some other way.",
				cloudID.ValueString(), extractAPIErrorDetail(err)),
		)
		return
	}
	if len(revoked) == 0 {
		return
	}

	diags.AddWarning(
		"This Apply Will Revoke Existing Cloud Members",
		fmt.Sprintf("Cloud %s currently has %d member(s) with access who are NOT declared in `member`: %s\n\n"+
			"Because this resource is authoritative over the cloud's whole member list, creating it revokes all of "+
			"them - on this first apply, before any earlier plan has ever shown them to you. Add any who should "+
			"keep access to `member` before applying.\n\n"+
			"This list cannot include organization admins: the endpoint it is read from never reports them, so a "+
			"real admin is invisible here in exactly the same way they are invisible to Create's own reconcile - "+
			"neither can see or revoke one. This warning's coverage therefore matches what this apply can actually "+
			"affect.", cloudID.ValueString(), len(revoked), strings.Join(revoked, ", ")),
	)
}

// cloudAccessFirstApplyRevokeSet returns the remote members of cloudID who are
// not in declared (folded emails) and are not caller - the set Create's
// reconcile would revoke. Same exclusion logic as reconcileCloudAccess's own
// toRevoke computation (cloud_access_reconcile.go), including caller.matches,
// but over an email-only declared set rather than the reconcile's full
// per-member role data, since this only ever names who, never writes a role.
//
// A caller that could not be resolved arrives as the zero value; matches
// returns false for it against any member, so the caller (if present in
// remote) is reported here rather than silently dropped - the safer failure
// direction, since the caller already knows they are running this apply.
//
// determined=false means the member-list read itself failed and revoked must
// not be trusted or treated as "read and found nobody"; callers must branch on
// determined before looking at revoked, not on len(revoked) or err alone.
func cloudAccessFirstApplyRevokeSet(
	ctx context.Context, client *Client, cloudID string, declared map[string]bool, caller cloudAccessCallerIdentity,
) (revoked []string, determined bool, err error) {
	remote, err := listCloudAccessMembers(ctx, client, cloudID)
	if err != nil {
		return nil, false, err
	}

	for _, m := range remote {
		if caller.matches(m) || declared[cloudAccessFoldEmail(m.Email)] {
			continue
		}
		revoked = append(revoked, m.Email)
	}
	sort.Strings(revoked)
	return revoked, true, nil
}

// readScopedProjectRoles reads the collaborators of every project already named
// in state, across all members, and returns them keyed by project then user_id.
//
// The union across members rather than per-member, because the same project
// commonly appears under several of them and it is one request either way.
//
// Returns a nil map when nothing is in scope, which is the ordinary case for a
// freshly imported resource and for any configuration that declares no project
// roles. A nil map is not an error and is not the same as "read and found
// nothing": cloudAccessMembersToState distinguishes the two, because a project
// that was never read must keep its prior value rather than be reported absent.
//
// The returned error is non-nil only for a converted-organization refusal, so
// Read can warn and keep the whole prior state like the member-list read; every
// other read failure is a diagnostic, not a kept-state warning.
func (r *CloudAccessResource) readScopedProjectRoles(ctx context.Context, member types.Map) (map[string]map[string]string, diag.Diagnostics, error) {
	var diags diag.Diagnostics
	if member.IsNull() || member.IsUnknown() {
		return nil, diags, nil
	}

	entries := make(map[string]CloudAccessMemberModel, len(member.Elements()))
	diags.Append(member.ElementsAs(ctx, &entries, false)...)
	if diags.HasError() {
		return nil, diags, nil
	}

	seen := make(map[string]bool)
	var projectIDs []string
	for _, m := range entries {
		if m.Projects.IsNull() || m.Projects.IsUnknown() {
			continue
		}
		for projectID := range m.Projects.Elements() {
			if seen[projectID] {
				continue
			}
			seen[projectID] = true
			projectIDs = append(projectIDs, projectID)
		}
	}
	if len(projectIDs) == 0 {
		return nil, diags, nil
	}
	sort.Strings(projectIDs)

	roles, err := cloudAccessProjectRoles(ctx, r.client, projectIDs)
	if err != nil {
		if isOrgConvertedConflict(err) {
			// Same classification as the member-list read above: the project
			// collaborator read is refused in a converted organization, and
			// this resource cannot govern what it cannot read. The error is
			// returned so Read can warn and keep state, like the member read.
			return nil, diags, err
		}
		// An unreadable project is an ERROR, not a skipped entry. Silently omitting
		// it would report its roles as absent, and for an authoritative resource
		// "absent" is an instruction to revoke - so a transient read failure would
		// become a real revoke on the next apply.
		diags.AddError(
			"Could Not Read Project Roles",
			fmt.Sprintf("This resource refreshes the project roles it manages, and one of those projects could not be "+
				"read: %s\n\nState is left unchanged. Reporting the roles as absent instead would make the next apply "+
				"revoke them.", extractAPIErrorDetail(err)),
		)
		return nil, diags, nil
	}
	return roles, diags, nil
}
