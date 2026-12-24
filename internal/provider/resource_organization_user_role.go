package provider

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"reflect"
	"sort"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework-validators/listvalidator"
	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/listplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-log/tflog"
)

// Wire layer for the organization role write paths.
//
// There are TWO independent org role write paths, and which one a call must use
// is decided by the wire format, not by convenience:
//
//	PUT /api/v2/organization_collaborators/{identity_id}        body: {"permission_level": "<one value>"}
//	PUT /api/v2/organization_collaborators/{user_id}/roles      body: {"base_role": "...", "additional_roles": [...]}
//
// Note the ID namespaces differ between them - the legacy path is keyed by
// identity_id, the roles path by user_id. They are different identifiers for the
// same person and are not interchangeable; passing one where the other is
// expected produces a 404 that looks like "no such member" rather than a type
// error. resolveIdentityForEmail (below) returns both, in that order, for
// exactly this reason.
//
// Why the split is mandatory rather than an optimization: permission_level is a
// SINGLE flattened enum
// (owner|collaborator|image_reader|image_reader_no_base_images|unspecified),
// so the legacy path structurally cannot express a base role and an additional
// role at the same time - it has one slot. Only the roles path can carry the
// pair. Verified 2026-07-28 against the live OpenAPI spec's request schemas
// (UpdateOrganizationCollaborator requires ['permission_level'];
// SetOrganizationRoles requires ['base_role', 'additional_roles']).
//
// NAMING: the Terraform attribute is deny_roles; the WIRE field is
// additional_roles. That mismatch is deliberate and is not a typo.
//
// The API's own name and description ("Additional RBAC organization roles") are
// misleading: Anyscale's published permission docs state that container image
// roles ARE deny roles, and the permissions table shows both legal values
// strictly SUBTRACTING from the default tier - image_reader cannot create custom
// images or register external ones, and image_reader_no_base_images
// additionally cannot deploy Anyscale base images. So the field restricts, and
// deny_roles matches both the real behavior and the cloud resource's field of
// the same name.
//
// Do not "fix" the schema name back to match the wire. The mapping is the point:
// the wire keeps the API's spelling, the schema tells the practitioner the
// truth. The OpenAPI spec is authoritative for paths, shapes and legal values -
// not for what a field means.
//
// One real asymmetry with cloud deny_roles, worth knowing and NOT flattening:
// org image deny roles override implicit permissions and therefore apply to
// organization owners too, whereas cloud deny roles do not restrict organization
// or project owners. Same mechanism, different blast radius.

// SetOrganizationRolesRequest is the body for
// PUT /api/v2/organization_collaborators/{user_id}/roles.
//
// Both fields are required by the API and both are always sent, even when
// AdditionalRoles is empty. This call is a full SET over the PAIR: it writes
// base_role and additional_roles together and will overwrite a base role that a
// legacy permission_level call just wrote. Never sequence the two write paths
// within one apply.
type SetOrganizationRolesRequest struct {
	BaseRole        string   `json:"base_role"`
	AdditionalRoles []string `json:"additional_roles"`
}

// setOrganizationRoles calls the roles PUT, the only path that can write a base
// role and additional roles together.
//
// Keyed by user_id, not identity_id (see the ID-namespace note above).
//
// additionalRoles must be non-nil; pass an empty slice to clear. A nil slice
// marshals to JSON null, which the API rejects for a required array field -
// callers converting from a Terraform list should use stringListToSlice, which
// already maps null/unknown to an empty slice rather than nil.
//
// Accepts 200 and 204: the live API returns 204 on a successful write.
// StatusNotFound is deliberately NOT accepted, so a missing member surfaces as
// ErrNotFound to the caller rather than as an indistinguishable success - see
// the accepted-status contract in api_helpers.go, where listing 404 as expected
// makes it unrecoverable from a real 200.
func setOrganizationRoles(ctx context.Context, client *Client, userID, baseRole string, additionalRoles []string) error {
	if additionalRoles == nil {
		additionalRoles = []string{}
	}
	reqBody, err := MarshalRequestBody(SetOrganizationRolesRequest{
		BaseRole:        baseRole,
		AdditionalRoles: additionalRoles,
	})
	if err != nil {
		return fmt.Errorf("failed to marshal set organization roles request: %w", err)
	}
	_, err = DoRequestRaw(
		ctx, client, "PUT", fmt.Sprintf("/api/v2/organization_collaborators/%s/roles", userID), reqBody,
		http.StatusOK, http.StatusNoContent,
	)
	return err
}

// setOrganizationPermissionLevel calls the legacy, ungated write path. It can
// carry exactly one value, so it is only usable when this resource is not
// managing deny roles.
func setOrganizationPermissionLevel(ctx context.Context, client *Client, identityID, permissionLevel string) error {
	reqBody, err := MarshalRequestBody(UpdateOrganizationCollaboratorRequest{PermissionLevel: permissionLevel})
	if err != nil {
		return fmt.Errorf("failed to marshal update organization collaborator request: %w", err)
	}
	_, err = DoRequestRaw(
		ctx, client, "PUT", fmt.Sprintf("/api/v2/organization_collaborators/%s", identityID), reqBody,
		http.StatusOK, http.StatusNoContent,
	)
	return err
}

// orgRolesFeatureDisabled reports whether an error is the org roles endpoint's
// feature gate rather than a real failure. The roles path is gated behind an
// organization feature flag; that gate surfaces as 501.
//
// An earlier version of this comment, and of the diagnostic below, claimed the
// endpoint is unconditionally unavailable on Azure regardless of the flag. That
// was unsourced: the backend's 501 sites gate on the feature flag alone and none
// of them reads the cloud provider. It may still be true in practice that the
// flag is never enabled for Azure deployments, but that is a different,
// unverified claim, and the version that shipped told Azure users the endpoint
// was unavailable regardless - which would talk a customer out of asking
// support about a feature they might be able to have. Corrected here; the same
// claim on cloud_access's equivalent function carries the fuller trace.
//
// DO NOT DELETE THIS PARAGRAPH even though it describes an absence. This is the
// claim's origin file - it was copied from here onto cloud_access - so removing
// this record is exactly what would let it spread a third time.
//
// Matched on UnexpectedStatusError's status code, never on text: a 403 whose body
// happens to mention a 501 is not the feature gate.
func orgRolesFeatureDisabled(err error) bool {
	return isHTTPStatus(err, http.StatusNotImplemented)
}

// orgSelfModification reports whether an error is the backend refusing to let a
// principal change its OWN role. The API enforces this at every scope, and it is
// invisible to mocks - no test fixture has a notion of "who am I" - so it can
// only ever be discovered against the real API. Naming it here means the first
// person to hit it gets an explanation rather than a bare 403.
//
// Matched on the backend's own detail text rather than the status, since a 403
// here has several unrelated causes (service-account modification, support
// users, directory-synced identities) that must not be relabelled as this one.
func orgSelfModification(err error) bool {
	if err == nil {
		return false
	}
	return strings.Contains(strings.ToLower(extractAPIErrorDetail(err)), "your own")
}

const orgSelfModificationDetail = "Anyscale does not allow a user to change their own organization role, so this " +
	"resource cannot manage the role of the identity whose token the provider is authenticated with. Have another " +
	"organization owner apply this change, or authenticate the provider as a different principal. Note this also " +
	"applies on destroy when deny_roles were declared, since clearing them is itself a write to your own role."

// orgRolesDisabledDetail explains a 501 in terms of what the practitioner
// actually wrote. A raw 501 tells them nothing actionable, and the trigger is
// never obvious from the plan: it is the presence of deny_roles, not
// base_role, that forces this resource onto the gated endpoint.
const orgRolesDisabledDetail = "The organization roles API is not enabled for this organization, so deny_roles cannot be managed here. " +
	"Setting deny_roles (even to an empty list) routes this resource to the gated " +
	"PUT /api/v2/organization_collaborators/{user_id}/roles endpoint; base_role on its own uses an " +
	"ungated endpoint and works everywhere. Remove deny_roles from your configuration to manage " +
	"base_role alone, or contact Anyscale support to enable the organization roles API."

var (
	_ resource.Resource                = &OrganizationUserRoleResource{}
	_ resource.ResourceWithConfigure   = &OrganizationUserRoleResource{}
	_ resource.ResourceWithModifyPlan  = &OrganizationUserRoleResource{}
	_ resource.ResourceWithImportState = &OrganizationUserRoleResource{}
)

// NewOrganizationUserRoleResource returns a new anyscale_organization_user_role resource.
func NewOrganizationUserRoleResource() resource.Resource {
	return &OrganizationUserRoleResource{}
}

// OrganizationUserRoleResource manages one organization member's org-scope role.
//
// Deliberately NOT authoritative over organization membership: it manages the
// role of a member who already exists, and destroying it never evicts anyone.
// Membership itself stays with anyscale_iam_organization_user.
type OrganizationUserRoleResource struct {
	client *Client
}

// OrganizationUserRoleResourceModel maps the resource schema.
type OrganizationUserRoleResourceModel struct {
	ID         types.String `tfsdk:"id"`
	Email      types.String `tfsdk:"email"`
	UserID     types.String `tfsdk:"user_id"`
	IdentityID types.String `tfsdk:"identity_id"`
	BaseRole   types.String `tfsdk:"base_role"`
	// DenyRoles is the schema name; it maps to the wire's additional_roles.
	// See the NAMING note at the top of this file - the API's spelling is
	// misleading and the schema deliberately does not copy it.
	DenyRoles types.List `tfsdk:"deny_roles"`
}

func (r *OrganizationUserRoleResource) Metadata(ctx context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_organization_user_role"
}

func (r *OrganizationUserRoleResource) Schema(ctx context.Context, req resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		DeprecationMessage: legacyRBACResourceDeprecation,
		MarkdownDescription: legacyRBACResourceCallout() + "\n\n" +
			"Authoritative for one member's organization role. Apply sets `base_role` back if it changes outside Terraform, and `deny_roles` too when you declare it, for a member who is **already** in the organization; `anyscale_iam_organization_user` invites and adopts members. A [converted organization](../guides/rbac-migration.md#organization-access-mode) refuses these writes, and reports no base role at all: a read there keeps the `base_role` and `deny_roles` Terraform last recorded and warns, so `plan` shows no change and the next apply is what fails. See [Which resource manages what](../guides/rbac.md#which-resource-manages-what).\n\n" +
			"~> Declare one per email: two for the same member fight over `base_role`.\n\n" +
			"**Destroy does not revert `base_role`**: the member keeps the role they have, and the destroy warns naming them. A declared `deny_roles` is cleared, which widens that member's access; a converted organization refuses that clear, so destroy only warns. See [authority and destroy](../guides/rbac-migration.md#the-anyscale_organization_user_role-resource-authority-and-destroy). Changing `email`, even to fix a typo, replaces the resource, so **the person at the old address keeps the role Terraform gave them**; review the plan.\n\n" +
			"Organization roles are not cloud roles, so this never conflicts with `anyscale_cloud_access`: `collaborator` means different things at each scope. `deny_roles` needs a feature that is not enabled in every organization, while `base_role` alone works everywhere.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "The email of the organization member whose role this resource manages. The same address as `email`, in the letter case first recorded.",
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
				},
			},
			"email": schema.StringAttribute{
				Required: true,
				MarkdownDescription: "Email of the organization member whose role this manages. The member must already " +
					"exist in the organization. Matched case-insensitively against the API. Changing it to a different " +
					"address replaces the resource - it identifies a different person; changing only its letter case " +
					"updates in place.",
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.RequiresReplaceIf(
						func(_ context.Context, req planmodifier.StringRequest, resp *stringplanmodifier.RequiresReplaceIfFuncResponse) {
							resp.RequiresReplace = !strings.EqualFold(req.PlanValue.ValueString(), req.StateValue.ValueString())
						},
						"Replaces the resource when the email is a different address; a letter-case change updates in place.",
						"Replaces the resource when the email is a different address; a letter-case change updates in place.",
					),
				},
			},
			"user_id": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "The user ID of the organization member, resolved from `email`.",
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
				},
			},
			"identity_id": schema.StringAttribute{
				Computed: true,
				MarkdownDescription: "The identity ID of the organization member, resolved from `email`. This is a " +
					"different identifier from `user_id`; the two organization role endpoints are keyed by different ones.",
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
				},
			},
			"base_role": schema.StringAttribute{
				Required: true,
				// Required with no Default, deliberately. A default here would be applied
				// during adoption of an existing member, so a real organization owner whose
				// config omitted the field would be silently demoted on the first apply. A
				// default is only safe where guessing wrong is harmless, and a privilege
				// change is not. Stating the role is this resource's entire job.
				//
				// Validated against the two roles the backend accepts. Any other value
				// either 422s at apply or, on the legacy endpoint, is silently collapsed to
				// collaborator (demoting an owner) and then fails as an inconsistent
				// result - and the only value Read can return is owner or collaborator, so
				// nothing else could ever round-trip.
				Validators: []validator.String{
					stringvalidator.OneOf("owner", "collaborator"),
				},
				MarkdownDescription: "The member's organization base role: `owner` or `collaborator`. Required, with no default.",
			},
			"deny_roles": schema.ListAttribute{
				ElementType: types.StringType,
				Optional:    true,
				Computed:    true,
				// Optional+Computed, and the two states mean different things:
				//   omitted  -> leave whatever the organization already has: the base role is
				//               written through the roles API with the current deny roles sent
				//               back unchanged, or through the legacy endpoint in an
				//               organization without the roles API (works everywhere).
				//   declared -> authoritative over the whole set, including an explicit []
				//               which genuinely clears, via the gated roles endpoint.
				//
				// This is deliberately ASYMMETRIC with a plain Optional "omitted means none"
				// contract (the simpler shape a deny-list attribute would default to).
				// Porting that contract here would make every apply need the gated endpoint,
				// so the resource would fail in any organization without the feature -
				// consistency would cost the resource. The cloud roles endpoint this contrasts
				// against is ungated; this one is not.
				//
				// UseStateForUnknown, CONFIRMED by a real plan run rather than reasoning:
				// an omitted deny_roles otherwise shows "known after apply" on every plan,
				// and omitting it is the common case since that is how a config stays off
				// the gated endpoint.
				//
				// The usual objection - that pinning a writable attribute hides drift -
				// does not apply to an Optional+Computed attribute whose config is null:
				// null config means the user expressed no opinion, so there is no declared
				// value for a refreshed one to disagree with. Nor does the
				// no-UseStateForUnknown-on-volatile-state rule bite: org deny roles change
				// only when an admin changes them.
				//
				// IMPORTANT consequence, and the source of a real bug: this makes the PLAN
				// carry the prior value when config omits the attribute. So the plan is not
				// a usable signal for "did the user declare this" - see
				// denyRolesDeclaredInConfig, which reads Config for exactly that reason.
				PlanModifiers: []planmodifier.List{
					listplanmodifier.UseStateForUnknown(),
				},
				Validators: []validator.List{
					listvalidator.UniqueValues(),
					listvalidator.ValueStringsAre(stringvalidator.OneOf("image_reader", "image_reader_no_base_images")),
				},
				MarkdownDescription: "Container image deny roles. They only subtract from `base_role`, and also restrict owners: `image_reader` (cannot create or register images) and `image_reader_no_base_images` (also cannot deploy base images). Omit to leave existing deny roles untouched; set it, with `[]` clearing all, to replace the set. Needs the organization roles API, which not every organization has.",
			},
		},
	}
}

func (r *OrganizationUserRoleResource) Configure(ctx context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	if client, ok := clientFromProviderData(req.ProviderData, "Unexpected Resource Configure Type", &resp.Diagnostics); ok {
		r.client = client
	}
}

// orgUserRoleDenyRolesDeclaredKey records, in provider private state, whether
// the configuration declared deny_roles. Delete needs that fact and cannot
// derive it: DeleteRequest carries no Config and no Plan, only State - and
// state is useless for this, because deny_roles is Optional+Computed, Read
// populates it from the backend on every refresh, and a destroy refreshes
// first. State is therefore essentially never null by the time Delete runs, so
// a state-based check reports "declared" for everyone and destroy clears deny
// roles it was never given authority over.
//
// Private state is the framework's mechanism for precisely this: provider
// -internal data that survives into Delete. Verified against the pinned
// framework version that Private is pre-populated on Create and Update, and on
// Delete is seeded from the stored data rather than left empty.
const orgUserRoleDenyRolesDeclaredKey = "deny_roles_declared"

// privateStateSetter is the subset of the framework's private-state type used
// here. An interface because the concrete type lives in an internal framework
// package a provider cannot name.
type privateStateSetter interface {
	SetKey(ctx context.Context, key string, value []byte) diag.Diagnostics
}

// denyRolesDeclaredInConfig reports whether the practitioner actually wrote
// deny_roles. This is what selects the write path.
//
// It reads CONFIG, never the plan. The plan is not a usable signal: with
// UseStateForUnknown on deny_roles, a config that OMITS the attribute has the
// prior state value carried into the plan, so a plan-based check reports
// "declared" for an ordinary base_role-only update - routing it onto the gated
// endpoint (which 501s in organizations without the feature enabled) and
// rewriting deny roles that were never Terraform's to touch. Config is null
// when omitted, regardless of any plan modifier.
//
// Unknown counts as DECLARED here: a deny_roles computed from another resource
// is genuinely declared, just not yet known. This differs from the earlier
// plan-based check, where Unknown meant "omitted on Create" - reading config
// removes that ambiguity entirely.
func denyRolesDeclaredInConfig(ctx context.Context, cfg tfsdk.Config) (bool, diag.Diagnostics) {
	var denyRoles types.List
	diags := cfg.GetAttribute(ctx, path.Root("deny_roles"), &denyRoles)
	if diags.HasError() {
		return false, diags
	}
	return !denyRoles.IsNull(), diags
}

// privateStateGetter is the read side of the same framework type.
type privateStateGetter interface {
	GetKey(ctx context.Context, key string) ([]byte, diag.Diagnostics)
}

// denyRolesWereDeclared reads back what Create/Update recorded.
//
// Defaults to FALSE when the key is absent or unreadable, and that default is
// the safe direction: false means destroy leaves deny roles alone. A resource
// created before this key existed, or any future case where private state does
// not survive, therefore under-acts rather than clearing restrictions it has no
// record of owning.
func denyRolesWereDeclared(ctx context.Context, private privateStateGetter) bool {
	if private == nil {
		return false
	}
	raw, diags := private.GetKey(ctx, orgUserRoleDenyRolesDeclaredKey)
	if diags.HasError() || len(raw) == 0 {
		return false
	}
	var payload struct {
		Declared bool `json:"declared"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return false
	}
	return payload.Declared
}

// recordDenyRolesDeclared persists the routing decision for Delete to read.
func recordDenyRolesDeclared(ctx context.Context, private privateStateSetter, declared bool) diag.Diagnostics {
	// The framework always populates Private on Create and Update (verified
	// against the pinned version), but a hand-built response in a unit test does
	// not. Tolerate nil rather than panicking so the routing can be tested
	// directly; a nil here in production would mean the framework changed.
	if private == nil || reflect.ValueOf(private).IsNil() {
		return nil
	}
	if declared {
		return private.SetKey(ctx, orgUserRoleDenyRolesDeclaredKey, []byte(`{"declared":true}`))
	}
	return private.SetKey(ctx, orgUserRoleDenyRolesDeclaredKey, []byte(`{"declared":false}`))
}

// appliedOrgRolePair is the role pair a Create or Update just wrote.
//
// It exists for one case: the write succeeded and the read back cannot confirm
// it, because the organization converted to role bindings in between. A read
// there reports no base role for anyone, so the only known truth is what this
// apply sent - and it must be used, because a value left unknown fails the apply
// outright ("provider returned unknown value after apply"). denyRoles is nil
// when the write could not establish the member's deny roles at all (the legacy
// path for a member with no user_id): nil means "not known", never "none".
type appliedOrgRolePair struct {
	baseRole  string
	denyRoles []string
}

// writeOrganizationRole applies base role and (when declared) additional roles,
// choosing the write path from what the configuration declared. It returns the
// pair the write leaves in place, for a read back that cannot confirm it.
//
// Never writes through both paths in one call: the roles endpoint is a SET over
// the pair and would clobber a base role the legacy call had just written.
func (r *OrganizationUserRoleResource) writeOrganizationRole(
	ctx context.Context, model *OrganizationUserRoleResourceModel, identityID, userID string, denyRolesDeclared bool,
) (*appliedOrgRolePair, diag.Diagnostics) {
	var diags diag.Diagnostics
	baseRole := model.BaseRole.ValueString()

	if !denyRolesDeclared {
		// deny_roles was not declared, so the member's deny roles are not ours to
		// change - but the base role still has to land where the console and
		// permission checks read it. The legacy endpoint writes Postgres only, so in
		// an organization with the roles API enabled SpiceDB would keep the old role
		// while state and every plan showed the new one. Where the roles API is
		// available, write through it, sending the member's CURRENT deny roles back
		// unchanged (the same read-modify-write the console does). Fall back to the
		// legacy endpoint only when the roles API is not enabled (501) or the
		// current roles cannot be determined (no user_id).
		if userID != "" {
			//
			// Known limitation: if the organization has the roles write enabled but its
			// roles READ disabled, the per-user GET reports no deny roles and this write
			// sends [], clearing real ones. Both are on by default; where both are off
			// (for example Azure) the write answers 501 and the legacy fallback below
			// applies.
			current, readErr := r.currentDenyRoles(ctx, userID)
			if readErr != nil {
				// Setting base_role without touching deny_roles needs the member's
				// current deny roles first; without them the write could clear them.
				AddAPIError(&diags, "read the member's current deny roles before setting base_role", readErr)
				return nil, diags
			}
			err := setOrganizationRoles(ctx, r.client, userID, baseRole, current)
			switch {
			case err == nil:
				// The roles endpoint is a SET over the pair, so these are exactly the
				// member's roles afterwards.
				return &appliedOrgRolePair{baseRole: baseRole, denyRoles: current}, diags
			case isOrgConvertedConflict(err):
				addOrgConvertedError(&diags, err, "")
				return nil, diags
			case isOrgConvertingConflict(err):
				logOrgConvertingRefusal(ctx, err)
				addOrgConvertingError(&diags, err, "")
				return nil, diags
			case orgRolesFeatureDisabled(err):
				// Roles API not enabled in this organization: the legacy endpoint is the
				// only write path, and in such an organization it is also what the
				// permission checks read.
			case orgSelfModification(err):
				diags.AddError("Cannot Modify Your Own Organization Role", orgSelfModificationDetail)
				return nil, diags
			default:
				diags.AddError("Could Not Set Organization Roles", collaboratorErrorDiagnosticDetail(err))
				return nil, diags
			}
		}
		if err := setOrganizationPermissionLevel(ctx, r.client, identityID, baseRole); err != nil {
			if isOrgConvertedConflict(err) {
				addOrgConvertedError(&diags, err, "")
				return nil, diags
			}
			if isOrgConvertingConflict(err) {
				logOrgConvertingRefusal(ctx, err)
				addOrgConvertingError(&diags, err, "")
				return nil, diags
			}
			if orgSelfModification(err) {
				diags.AddError("Cannot Modify Your Own Organization Role", orgSelfModificationDetail)
				return nil, diags
			}
			diags.AddError(
				"Could Not Set Organization Base Role",
				collaboratorErrorDiagnosticDetail(err),
			)
		}
		// The legacy endpoint writes Postgres only and cannot touch additional roles,
		// so what they are afterwards is not known here - not even the `current` read
		// above, which a roles-read-disabled organization answers with a clean empty
		// list. Nil says exactly that.
		return &appliedOrgRolePair{baseRole: baseRole}, diags
	}

	additionalRoles, listDiags := stringListToSlice(ctx, model.DenyRoles)
	diags.Append(listDiags...)
	if diags.HasError() {
		return nil, diags
	}

	if err := setOrganizationRoles(ctx, r.client, userID, baseRole, additionalRoles); err != nil {
		if isOrgConvertedConflict(err) {
			addOrgConvertedError(&diags, err, "")
			return nil, diags
		}
		if isOrgConvertingConflict(err) {
			logOrgConvertingRefusal(ctx, err)
			addOrgConvertingError(&diags, err, "")
			return nil, diags
		}
		if orgRolesFeatureDisabled(err) {
			diags.AddAttributeError(
				path.Root("deny_roles"),
				"Organization Roles API Not Enabled",
				orgRolesDisabledDetail,
			)
			return nil, diags
		}
		if orgSelfModification(err) {
			diags.AddError("Cannot Modify Your Own Organization Role", orgSelfModificationDetail)
			return nil, diags
		}
		diags.AddError(
			"Could Not Set Organization Roles",
			collaboratorErrorDiagnosticDetail(err),
		)
	}
	// Declared deny_roles are authoritative and were sent as the whole set.
	return &appliedOrgRolePair{baseRole: baseRole, denyRoles: additionalRoles}, diags
}

// currentDenyRoles reads a member's current additional roles from the singular
// per-user endpoint, the only source that reports them (the list hardcodes an
// empty set). Never nil on success, so a roles write sends [] rather than null.
func (r *OrganizationUserRoleResource) currentDenyRoles(ctx context.Context, userID string) ([]string, error) {
	singular, err := DoRequestAndParse[OrganizationCollaboratorSingularResponse](
		ctx, r.client, "GET", fmt.Sprintf("/api/v2/organization_collaborators/%s", userID), nil, http.StatusOK,
	)
	if err != nil {
		return nil, err
	}
	if singular.Result.AdditionalRoles == nil {
		return []string{}, nil
	}
	return singular.Result.AdditionalRoles, nil
}

// findOrgCollaboratorByEmail resolves an org member's full record from their
// email, with additional_roles hydrated from the singular per-user endpoint.
//
// The two-step is required, not incidental: the list endpoint hardcodes
// additional_roles to an empty slice regardless of the member's real roles, so
// reading roles off the list yields a FALSE empty rather than a missing one.
// hydrateCollaboratorRoles performs the second read and preserves the tri-state
// (nil = undetermined, [] = genuinely none).
func findOrgCollaboratorByEmail(ctx context.Context, client *Client, email string) (*OrganizationCollaboratorResult, error) {
	c, err := listOrgCollaboratorByEmail(ctx, client, email)
	if err != nil {
		return nil, err
	}
	if c == nil {
		return nil, fmt.Errorf("%w: no organization member found with email %s", ErrNotFound, email)
	}
	hydrated, err := hydrateCollaboratorRoles(ctx, client, *c)
	if err != nil {
		return nil, err
	}
	return &hydrated, nil
}

// listOrgCollaboratorByEmail returns the org member whose email matches, as the
// org-wide list reports it, or nil when there is none. The server-side email
// query is only a narrowing hint, not guaranteed to be an exact match, so the
// match is made client-side and case-insensitively (EqualFold); email identity
// is case-insensitive.
//
// The request asks for every account type, so a service account resolves too.
// One email can then match two records (a user and a service account); that is
// an error naming both rather than a guess at which one was meant.
func listOrgCollaboratorByEmail(ctx context.Context, client *Client, email string) (*OrganizationCollaboratorResult, error) {
	collaborators, err := listAllOrganizationCollaborators(ctx, client, url.Values{
		"email":                  []string{email},
		orgCollaboratorTypeParam: []string{orgCollaboratorTypeAllAccounts},
	})
	if err != nil {
		return nil, err
	}
	var matches []OrganizationCollaboratorResult
	seen := map[string]bool{}
	for _, c := range collaborators {
		if !strings.EqualFold(c.Email, email) || seen[c.ID] {
			continue
		}
		seen[c.ID] = true
		matches = append(matches, c)
	}
	switch len(matches) {
	case 0:
		// A returned row with a blank email cannot be compared with the
		// lookup address and may be the member being asked about, with fields
		// the response omitted. Report that as a malformed answer rather than
		// "nobody found". This belongs here, not in the shared list helper: an
		// unfiltered list may legitimately hold rows with no email.
		for _, c := range collaborators {
			if strings.TrimSpace(c.Email) == "" {
				return nil, fmt.Errorf("error parsing response: organization collaborator lookup for %s returned a row with no email", email)
			}
		}
		return nil, nil
	case 1:
		return &matches[0], nil
	default:
		return nil, ambiguousOrgCollaboratorEmailError(email, matches)
	}
}

// ambiguousOrgCollaboratorEmailError reports that email names more than one
// organization member, listing each record so the operator can tell which
// accounts collide.
func ambiguousOrgCollaboratorEmailError(email string, matches []OrganizationCollaboratorResult) error {
	described := make([]string, 0, len(matches))
	for _, m := range matches {
		userID := "none"
		if m.UserID != nil && *m.UserID != "" {
			userID = *m.UserID
		}
		described = append(described, fmt.Sprintf("%s (identity %s, user %s)", m.Email, m.ID, userID))
	}
	sort.Strings(described)
	return fmt.Errorf("email %s matches more than one organization member, for example a user and a service account "+
		"sharing the address: %s. It cannot be resolved to a single member", email, strings.Join(described, "; "))
}

// orgConvertedReadKeptDetail explains a collaborator read that reported no base
// role. It is worded around what the practitioner sees next - an unchanged plan,
// then a refused apply - because the read itself succeeds.
func orgConvertedReadKeptDetail(email, keptBaseRole string) string {
	return fmt.Sprintf("Anyscale reported no base_role for %s, which is what an organization converted to role "+
		"bindings returns for every member. Terraform kept the base_role (%q) and deny_roles it last recorded, so "+
		"this refresh shows no change; the next apply is refused with \"Organization Uses Role Bindings\". Manage "+
		"that access with anyscale_iam_role_grant, on a user group (user_group_id) or a user (user_id). ",
		email, keptBaseRole) + orgAccessModeGuide
}

// orgConvertedImportDetail explains why there is nothing to import when the
// organization reports no base role for the member. It states the fact first and
// the likely cause second, because the read itself cannot say which cause it is.
func orgConvertedImportDetail(email string) string {
	return fmt.Sprintf("Anyscale reported no base_role for %s, which is what an organization converted to role "+
		"bindings returns for every member. Either way there is no organization role for this resource to manage, "+
		"and base_role is required. In a converted organization, manage that access with anyscale_iam_role_grant, "+
		"on a user group (user_group_id) or a user (user_id). ", email) + orgAccessModeGuide
}

// orgConvertedReadbackDetail explains a write whose read back could not confirm
// it, because the organization converted in between. The apply itself succeeded,
// so it is worded around that: what it wrote is kept, and the next apply is what
// fails.
func orgConvertedReadbackDetail(email, appliedBaseRole string) string {
	return fmt.Sprintf("The role for %s was written, but Anyscale then reported no base_role for that member, which is "+
		"what an organization converted to role bindings returns for every member. Terraform kept what this apply "+
		"wrote (base_role %q), so this apply completed; the next apply is refused with \"Organization Uses Role "+
		"Bindings\". Manage that access with anyscale_iam_role_grant, on a user group (user_group_id) or a user (user_id). ",
		email, appliedBaseRole) + orgAccessModeGuide
}

// applyCollaboratorToModel copies a read API record onto the model.
//
// applied is what a Create or Update just wrote, or nil when the caller is
// reading (Read, ImportState). It matters only when the record reports no base
// role: a read then keeps what the model already holds, but an apply cannot,
// because anything still unknown after apply is rejected by Core. See
// appliedOrgRolePair.
//
// It returns the diagnostics the operation must show the practitioner, so every
// caller appends them rather than deciding for itself what an absent base role
// means.
func applyCollaboratorToModel(ctx context.Context, model *OrganizationUserRoleResourceModel, c *OrganizationCollaboratorResult, applied *appliedOrgRolePair) diag.Diagnostics {
	var diags diag.Diagnostics

	// The backend stores emails lowercased. Email is Required + RequiresReplace, so
	// replacing the configured spelling with the API's would make Core reject the
	// result as inconsistent (and plan a replacement forever after). Keep the
	// configured spelling when it names the same address, and derive the ID from it.
	if model.Email.IsNull() || model.Email.IsUnknown() || !strings.EqualFold(model.Email.ValueString(), c.Email) {
		model.Email = types.StringValue(c.Email)
	}
	// ID is the address as first recorded: a later case-only edit of email updates in
	// place and must not change it (the planned value is the prior one).
	if model.ID.IsNull() || model.ID.IsUnknown() {
		model.ID = model.Email
	}
	model.IdentityID = types.StringValue(c.ID)
	model.UserID = stringPtrOrNull(c.UserID)

	// No base role reported. In a converted organization every member reads that
	// way, and the additional_roles it reports alongside are a hardcoded empty
	// slice rather than the member's real roles - so neither field is evidence
	// about this member's access.
	//
	// A READ keeps what the model already holds. Writing them would either invent
	// values ("" and []) or mirror a shape that says nothing, and either one plans a
	// diff on every refresh: base_role would show "" and deny_roles would show []
	// forever. Keeping them means the plan stays clean and the failure lands where it
	// belongs, on the next write, which the API refuses with the
	// converted-organization 409. Removing the resource from state instead was
	// rejected: the next apply would create it again and hit that same 409.
	//
	// An APPLY cannot keep them, because there may be nothing to keep: on a create
	// there is no prior state, and deny_roles is unknown when the configuration
	// omitted it (Optional+Computed with no prior value). Unknown after apply is
	// rejected outright, so resolve from the pair the write actually applied.
	if c.BaseRole == nil {
		if applied != nil {
			model.BaseRole = types.StringValue(applied.baseRole)
			// nil denyRoles means the write could not establish them; keep a known
			// value, but never leave an unknown one behind.
			if applied.denyRoles != nil || model.DenyRoles.IsUnknown() {
				denyRoles, listDiags := additionalRolesToList(ctx, applied.denyRoles)
				diags.Append(listDiags...)
				model.DenyRoles = denyRoles
			}
			diags.AddWarning(orgConvertedSummary, orgConvertedReadbackDetail(model.Email.ValueString(), applied.baseRole))
			return diags
		}
		diags.AddWarning(orgConvertedSummary, orgConvertedReadKeptDetail(model.Email.ValueString(), model.BaseRole.ValueString()))
		return diags
	}

	model.BaseRole = types.StringValue(*c.BaseRole)

	// The backend stores deny roles as a set and returns them deduplicated in its own
	// fixed order, so a list declared in another order would come back "different".
	// When the returned roles are the same set as the model's, keep the model's
	// order; a genuinely different set is real drift and takes the API's value.
	if !sameStringSet(ctx, model.DenyRoles, c.AdditionalRoles) {
		denyRoles, listDiags := additionalRolesToList(ctx, c.AdditionalRoles)
		diags.Append(listDiags...)
		model.DenyRoles = denyRoles
	}

	return diags
}

func (r *OrganizationUserRoleResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan OrganizationUserRoleResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}

	email := plan.Email.ValueString()
	identityID, userID, err := resolveIdentityForEmail(ctx, r.client, email)
	if err != nil {
		resp.Diagnostics.AddError(
			"Could Not Find Organization Member",
			fmt.Sprintf("This resource manages the role of an existing organization member and does not add members. "+
				"Could not resolve %q: %s", email, err.Error()),
		)
		return
	}

	// Adoption: a member always already has some role, so this is a write over an
	// existing value rather than a creation. Applying the declared role against a
	// backend that already holds it is the migration path off the access-management
	// script, and must be an authoritative write rather than an assumption that the
	// pre-existing value is correct.
	declared, declaredDiags := denyRolesDeclaredInConfig(ctx, req.Config)
	resp.Diagnostics.Append(declaredDiags...)
	if resp.Diagnostics.HasError() {
		return
	}

	applied, writeDiags := r.writeOrganizationRole(ctx, &plan, identityID, userID, declared)
	resp.Diagnostics.Append(writeDiags...)
	if resp.Diagnostics.HasError() {
		return
	}

	// Record the routing decision where Delete can read it - Delete sees neither
	// Config nor Plan, and state cannot answer this question.
	resp.Diagnostics.Append(recordDenyRolesDeclared(ctx, resp.Private, declared)...)
	if resp.Diagnostics.HasError() {
		return
	}

	collaborator, err := findOrgCollaboratorByEmail(ctx, r.client, email)
	if err != nil {
		resp.Diagnostics.AddError(
			"Organization Role Set But Could Not Be Read Back",
			fmt.Sprintf("The role write succeeded but reading it back failed: %s", err.Error()),
		)
		return
	}
	resp.Diagnostics.Append(applyCollaboratorToModel(ctx, &plan, collaborator, applied)...)
	if resp.Diagnostics.HasError() {
		return
	}

	tflog.Trace(ctx, "created organization user role", map[string]any{"email": email})
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

func (r *OrganizationUserRoleResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state OrganizationUserRoleResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	collaborator, err := findOrgCollaboratorByEmail(ctx, r.client, state.Email.ValueString())
	if err != nil {
		// ONLY a genuine not-found removes the resource. Treating any error as
		// "gone" would let a transient failure - a timeout, a 500, a blip during
		// pagination - silently drop this from state, and the next apply would then
		// re-assert the role as a create, stomping any legitimate out-of-band change
		// with no diagnostic the user ever saw.
		if errors.Is(err, ErrNotFound) {
			// The member left the organization. The role has no independent existence,
			// so the resource is gone too - membership is out of this resource's control
			// by design.
			resp.State.RemoveResource(ctx)
			return
		}
		resp.Diagnostics.AddError(
			"Could Not Read Organization User Role",
			fmt.Sprintf("Failed to read the organization role for %s: %s", state.Email.ValueString(), err.Error()),
		)
		return
	}

	resp.Diagnostics.Append(applyCollaboratorToModel(ctx, &state, collaborator, nil)...)
	if resp.Diagnostics.HasError() {
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

func (r *OrganizationUserRoleResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan OrganizationUserRoleResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}

	var state OrganizationUserRoleResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	identityID := state.IdentityID.ValueString()
	userID := state.UserID.ValueString()
	if identityID == "" || userID == "" {
		var err error
		identityID, userID, err = resolveIdentityForEmail(ctx, r.client, plan.Email.ValueString())
		if err != nil {
			resp.Diagnostics.AddError(
				"Could Not Find Organization Member",
				fmt.Sprintf("Could not resolve %q: %s", plan.Email.ValueString(), err.Error()),
			)
			return
		}
	}

	declared, declaredDiags := denyRolesDeclaredInConfig(ctx, req.Config)
	resp.Diagnostics.Append(declaredDiags...)
	if resp.Diagnostics.HasError() {
		return
	}

	applied, writeDiags := r.writeOrganizationRole(ctx, &plan, identityID, userID, declared)
	resp.Diagnostics.Append(writeDiags...)
	if resp.Diagnostics.HasError() {
		return
	}

	resp.Diagnostics.Append(recordDenyRolesDeclared(ctx, resp.Private, declared)...)
	if resp.Diagnostics.HasError() {
		return
	}

	collaborator, err := findOrgCollaboratorByEmail(ctx, r.client, plan.Email.ValueString())
	if err != nil {
		resp.Diagnostics.AddError(
			"Organization Role Set But Could Not Be Read Back",
			fmt.Sprintf("The role write succeeded but reading it back failed: %s", err.Error()),
		)
		return
	}
	resp.Diagnostics.Append(applyCollaboratorToModel(ctx, &plan, collaborator, applied)...)
	if resp.Diagnostics.HasError() {
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

// Delete does NOT revert base_role, and that is deliberate. It clears deny_roles
// only if this resource ever asserted authority over them.
//
// The two fields have genuinely different object models, and destroy applies one
// rule to both: remove what this resource GRANTED, leave what it merely CHANGED.
//
//   - base_role has NO absent state. Every organization member always has one, so
//     there is nothing for destroy to remove - only something it could change to a
//     different value, which is not what destroy means. Reverting it to the
//     fresh-member default was considered and rejected: Anyscale's docs state that
//     demoting an organization owner strips their implicit permissions across every
//     cloud in the organization, and an organization must always have at least one
//     owner - so a destroy reading "destroy 1 resource" could silently remove a
//     person's org-wide cloud access, or lock the organization out of its own
//     administration on the last owner. Left as-is.
//   - deny_roles DOES have a real absent state - the empty set is reachable and
//     meaningful. If the configuration declared them, this resource took authority
//     over that set and destroy gives it back by clearing it. If the configuration
//     omitted them, authority was never taken and they are left untouched.
//
// Because base_role is left in place, destroy is NOT silent: it warns, naming the
// person and the role left behind. A documented no-op is fine; an undisclosed one
// is not, and a config that set base_role = owner would otherwise leave an
// elevated privilege behind with nothing said about it.
//
// Clearing deny_roles requires the gated roles endpoint (it is a SET over the
// pair, so the current base_role is sent back unchanged alongside the empty set).
// That means destroy CAN hit the feature gate - correct, since it is the same gate
// the create paid - and it gets the same actionable diagnostic rather than a raw 501.
func (r *OrganizationUserRoleResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state OrganizationUserRoleResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	// Whether this resource ever took authority over deny_roles is read from
	// private state, not from state.DenyRoles. See orgUserRoleDenyRolesDeclaredKey
	// for why state cannot answer it.
	resp.Diagnostics.Append(r.deleteOrganizationRole(ctx, state, denyRolesWereDeclared(ctx, req.Private))...)
}

// deleteOrganizationRole is Delete's body, with the authority decision passed in
// rather than read from a framework type a unit test cannot construct.
func (r *OrganizationUserRoleResource) deleteOrganizationRole(
	ctx context.Context, state OrganizationUserRoleResourceModel, denyRolesDeclared bool,
) diag.Diagnostics {
	var diags diag.Diagnostics
	email := state.Email.ValueString()

	if !denyRolesDeclared {
		diags.AddWarning(
			"Organization Role Left In Place",
			fmt.Sprintf("Left %s at base_role=%q. This resource does not revert base roles on destroy: an organization "+
				"member always has some base role, so there is no \"no role\" state to return them to, and demoting "+
				"them here could remove their access across every cloud in the organization. Change or remove this "+
				"person's role explicitly if that is what you intend.", email, state.BaseRole.ValueString()),
		)
		return diags
	}

	userID := state.UserID.ValueString()
	if userID == "" {
		collaborator, err := findOrgCollaboratorByEmail(ctx, r.client, email)
		switch {
		case errors.Is(err, ErrNotFound):
			// Genuinely gone from the organization; their deny roles went with them.
			// Disclosed in the apply output, not just the provider log - a warning
			// nobody sees without TF_LOG is not disclosure.
			diags.AddWarning(
				"Organization Member No Longer Exists",
				fmt.Sprintf("%s is no longer a member of the organization, so there were no deny roles to clear.", email),
			)
			return diags
		case err != nil:
			// Not the same thing as being gone. Failing loudly keeps the distinction
			// the not-found diagnostic depends on.
			diags.AddError(
				"Could Not Resolve Organization Member On Destroy",
				fmt.Sprintf("Failed to look up %s in order to clear their deny roles: %s", email, err.Error()),
			)
			return diags
		case collaborator.UserID == nil || *collaborator.UserID == "":
			// The roles endpoint is keyed by user_id, so without one there is no way
			// to clear anything. Say so rather than failing opaquely.
			diags.AddWarning(
				"Organization Deny Roles Could Not Be Cleared",
				fmt.Sprintf("%s has no user ID, so their deny roles could not be cleared through this API. "+
					"Clear them from the Anyscale console if they should not persist.", email),
			)
			return diags
		default:
			userID = *collaborator.UserID
		}
	}

	// SET over the pair: send the current base_role back unchanged so clearing the
	// deny roles does not also rewrite the base role.
	if err := setOrganizationRoles(ctx, r.client, userID, state.BaseRole.ValueString(), []string{}); err != nil {
		switch {
		case isOrgConvertedConflict(err):
			// Erroring would leave the resource undestroyable short of
			// 'terraform state rm', which does the same thing less visibly.
			diags.AddWarning(orgConvertedSummary, orgConvertedDetail(err)+fmt.Sprintf(
				"\n\nFor %s, deny roles could not be cleared and were left in place; access is governed by role "+
					"bindings. The resource was removed from Terraform state.", email))
		case isOrgConvertingConflict(err):
			// An error with state KEPT, the opposite of the converted branch:
			// the conversion is temporary and the conversion is about to
			// migrate the legacy role this resource would clear, so dropping
			// the resource now would surrender its management. The retry
			// after the conversion completes lands in the converted branch
			// above.
			logOrgConvertingRefusal(ctx, err)
			addOrgConvertingError(&diags, err,
				fmt.Sprintf("For %s, nothing was cleared and the resource stays in state. Retry the destroy after the conversion finishes.", email))
		case orgRolesFeatureDisabled(err):
			diags.AddError("Organization Roles API Not Enabled", orgRolesDisabledDetail)
		case orgSelfModification(err):
			diags.AddError("Cannot Modify Your Own Organization Role", orgSelfModificationDetail)
		default:
			diags.AddError("Could Not Clear Organization Deny Roles", collaboratorErrorDiagnosticDetail(err))
		}
		return diags
	}

	diags.AddWarning(
		"Organization Base Role Left In Place",
		fmt.Sprintf("Cleared deny_roles for %s, but left them at base_role=%q. This resource does not revert base "+
			"roles on destroy - see the resource documentation for why.", email, state.BaseRole.ValueString()),
	)

	return diags
}

// ModifyPlan refuses to create or change this resource on an Azure control plane.
func (r *OrganizationUserRoleResource) ModifyPlan(ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse) {
	refuseRBACPlanOnAzure(r.client, "anyscale_organization_user_role", req, resp)
}

// ImportState imports by email, matching the resource's key.
func (r *OrganizationUserRoleResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	if refuseRBACOnAzure(r.client, "anyscale_organization_user_role", &resp.Diagnostics) {
		return
	}
	email := strings.TrimSpace(req.ID)
	if email == "" {
		resp.Diagnostics.AddError(
			"Invalid Import ID",
			"Expected the email of an existing organization member, for example: terraform import anyscale_organization_user_role.example user@example.com",
		)
		return
	}

	collaborator, err := findOrgCollaboratorByEmail(ctx, r.client, email)
	if err != nil {
		resp.Diagnostics.AddError(
			"Error Importing Organization User Role",
			fmt.Sprintf("Could not find an organization member with email %q: %s\n\n"+
				"This resource manages the role of an existing member. Use the anyscale_iam_organization_users data "+
				"source to list members and their emails.", email, err.Error()),
		)
		return
	}

	// No base role means no role to import: base_role is Required, and a converted
	// organization reports none for every member. Importing anyway would leave a
	// null in a Required attribute and plan a write the API refuses, so say so here
	// where the operator can still act on it.
	if collaborator.BaseRole == nil {
		resp.Diagnostics.AddError(orgConvertedSummary, orgConvertedImportDetail(email))
		return
	}

	// Seed the email from the import ID so a mixed-case import keeps the spelling the
	// practitioner wrote: the API returns it lowercased, and email is Required, so a
	// config spelled the same way as the import ID would otherwise plan a replace.
	model := OrganizationUserRoleResourceModel{Email: types.StringValue(email)}
	resp.Diagnostics.Append(applyCollaboratorToModel(ctx, &model, collaborator, nil)...)
	if resp.Diagnostics.HasError() {
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &model)...)
}

// stringListToSlice converts a types.List of strings to a []string, treating a null or
// unknown list as empty. SetOrganizationRolesRequest.AdditionalRoles is a required field
// on the wire (see setOrganizationRoles above), so it is always sent. deny_roles is
// Optional+Computed, and it is only called when deny_roles was declared, so it sees the
// user's list (including an explicit []); an omitted deny_roles takes the read-modify-write
// path in writeOrganizationRole instead.
//
// APPLY-TIME ONLY. ElementsAs errors on an unknown element, which at APPLY time
// cannot happen - every value is resolved by then - but at VALIDATE or PLAN time
// is the ordinary shape of a value interpolated from another resource. Calling
// this from a ValidateConfig would report a legitimate configuration as invalid.
// resolvedStringListValues in resource_cloud_access.go is the plan-time-safe
// counterpart; note it can prove a value present but never absent.
func stringListToSlice(ctx context.Context, l types.List) ([]string, diag.Diagnostics) {
	if l.IsNull() || l.IsUnknown() {
		return []string{}, nil
	}
	var out []string
	diags := l.ElementsAs(ctx, &out, false)
	if out == nil {
		out = []string{}
	}
	return out, diags
}

// errNoOrgMember marks an email lookup that completed and matched no
// organization member. It is deliberately separate from ErrNotFound, which a
// 404 from any route also produces: a caller deciding whether someone has left
// must know the lookup itself succeeded and found nobody.
var errNoOrgMember = errors.New("no organization member found")

// resolveIdentityForEmail resolves an org member's identity_id and user_id from their
// email via the org-wide collaborator list (the same listAllOrganizationCollaborators
// already shared with anyscale_iam_organization_user/users), mirroring the email-lookup
// branch that data source already established: a server-side email query param as a
// narrowing hint, plus a case-insensitive exact match client-side, since the filter is
// not guaranteed to be a strict match. This resolution direction (email -> both ids) is
// reliable; the reverse (user_id -> email) is not, since user_id is an optional field on
// the org-wide response. Relocated from resource_cloud_user_role.go, which needed this
// resolution for the same reason (cloud roles are keyed by user_id, the org role wire
// layer above by user_id too - see the ID-namespace note on that layer) before that
// resource was removed; this is now its only caller.
func resolveIdentityForEmail(ctx context.Context, client *Client, email string) (identityID, userID string, err error) {
	c, err := listOrgCollaboratorByEmail(ctx, client, email)
	if err != nil {
		return "", "", err
	}
	if c == nil {
		return "", "", fmt.Errorf("%w with email %s", errNoOrgMember, email)
	}
	if c.UserID == nil || *c.UserID == "" {
		return "", "", fmt.Errorf("organization member %s has no user_id (some identity types do not have one) and cannot be granted a role through this resource", email)
	}
	return c.ID, *c.UserID, nil
}

// sameStringSet reports whether the known, non-null list holds exactly the
// elements of want, ignoring order. A null or unknown list, or an undetermined
// (nil) want, is never "the same": the caller then takes the API's value.
func sameStringSet(ctx context.Context, have types.List, want []string) bool {
	if have.IsNull() || have.IsUnknown() || want == nil {
		return false
	}
	var got []string
	if have.ElementsAs(ctx, &got, false).HasError() {
		return false
	}
	set := make(map[string]struct{}, len(got))
	for _, g := range got {
		set[g] = struct{}{}
	}
	if len(got) != len(want) || len(set) != len(want) {
		return false
	}
	for _, w := range want {
		if _, ok := set[w]; !ok {
			return false
		}
	}
	return true
}
