package provider

import (
	"context"
	"fmt"
	"net/http"

	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-log/tflog"
)

var (
	_ resource.Resource                = &IAMUserGroupResource{}
	_ resource.ResourceWithConfigure   = &IAMUserGroupResource{}
	_ resource.ResourceWithModifyPlan  = &IAMUserGroupResource{}
	_ resource.ResourceWithImportState = &IAMUserGroupResource{}
)

// NewIAMUserGroupResource creates a new user group resource.
func NewIAMUserGroupResource() resource.Resource {
	return &IAMUserGroupResource{}
}

// IAMUserGroupResource manages an Anyscale-managed user group. Membership is a
// separate resource (anyscale_iam_user_group_members).
type IAMUserGroupResource struct {
	client *Client
}

// IAMUserGroupResourceModel describes the resource data model.
type IAMUserGroupResourceModel struct {
	ID   types.String `tfsdk:"id"`
	Name types.String `tfsdk:"name"`
}

func (r *IAMUserGroupResource) Metadata(ctx context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_iam_user_group"
}

func (r *IAMUserGroupResource) Schema(ctx context.Context, req resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: userGroupsBetaBanner +
			"Manages an Anyscale user group in the token's organization; manage its members with `anyscale_iam_user_group_members`. " +
			"Destroying the group first removes every member, including members added outside Terraform, and deletes every role grant the group holds, on any scope, including grants made outside Terraform. " +
			"Groups synced from an identity provider (SCIM) cannot be managed or imported; read them with the `anyscale_iam_user_group` data source.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "The user group ID (`ug_...`).",
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
				},
			},
			"name": schema.StringAttribute{
				Required:            true,
				MarkdownDescription: "The group name, 1-255 characters with no leading or trailing whitespace. Must be unique in the organization, ignoring case and spacing. Changing it renames the group in place.",
				Validators: []validator.String{
					stringvalidator.UTF8LengthBetween(1, 255),
					userGroupNameTrimmedValidator{},
				},
			},
		},
	}
}

func (r *IAMUserGroupResource) Configure(ctx context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	if client, ok := clientFromProviderData(req.ProviderData, "Unexpected Resource Configure Type", &resp.Diagnostics); ok {
		r.client = client
	}
}

func (r *IAMUserGroupResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan IAMUserGroupResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}

	name := plan.Name.ValueString()
	group, err := createUserGroup(ctx, r.client, name)
	if err != nil {
		if isHTTPStatus(err, http.StatusConflict) {
			r.addDuplicateNameError(ctx, &resp.Diagnostics, name, err)
			return
		}
		if isHTTPStatus(err, http.StatusForbidden) {
			// Creating a group manages IAM on the organization, and a 403
			// (measured: "Permission denied.") means this identity does not
			// manage IAM there.
			addIAMManageAccessError(&resp.Diagnostics, extractAPIErrorDetail(err), "creating a user group", "the organization", false)
			return
		}
		AddAPIError(&resp.Diagnostics, "create user group", err)
		return
	}

	tflog.Info(ctx, "User group created", map[string]any{"user_group_id": group.ID})
	plan.ID = types.StringValue(group.ID)
	plan.Name = types.StringValue(group.Name)
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

// addDuplicateNameError reports a 409 from create. Uniqueness ignores case
// and spacing, so the existing group is looked up under the same
// normalization the backend enforces. A listed group gets the import
// command with its ID; a group this identity cannot list - a platform group
// such as "Anyscale support", or one outside its reach - cannot be imported,
// so no import command is offered. The create is never retried.
func (r *IAMUserGroupResource) addDuplicateNameError(ctx context.Context, diags *diag.Diagnostics, name string, createErr error) {
	switch existing, err := findUserGroupByNormalizedName(ctx, r.client, name); {
	case err != nil:
		tflog.Warn(ctx, "Could not look up the existing user group for the import hint", map[string]any{"error": err.Error()})
		diags.AddError("User Group Name Already Exists",
			fmt.Sprintf("%s To manage the existing group with Terraform, import it (its ID could not be looked up):\n\n  terraform import <resource address> <group_id>",
				extractAPIErrorDetail(createErr)))
	case existing != nil && isUserGroupSCIM(existing):
		diags.AddError("User Group Name Already Exists",
			fmt.Sprintf("%s The existing group (%s) is synced from your identity provider and cannot be imported. Choose a different name.",
				extractAPIErrorDetail(createErr), existing.ID))
	case existing != nil:
		diags.AddError("User Group Name Already Exists",
			fmt.Sprintf("%s To manage the existing group with Terraform, import it:\n\n  terraform import <resource address> %s",
				extractAPIErrorDetail(createErr), existing.ID))
	default:
		diags.AddError("User Group Name Already Exists",
			fmt.Sprintf("%s Group names are unique in the organization, ignoring case and spacing. The name collides with a group this identity cannot list, such as a platform group, so it cannot be imported. Choose a different name.",
				extractAPIErrorDetail(createErr)))
	}
}

func (r *IAMUserGroupResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state IAMUserGroupResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	groupID := state.ID.ValueString()
	group, err := getUserGroup(ctx, r.client, groupID)
	if err != nil {
		if isUserGroupNotFound(err) {
			tflog.Warn(ctx, "User group not found, removing from state", map[string]any{"user_group_id": groupID})
			resp.State.RemoveResource(ctx)
			return
		}
		AddAPIError(&resp.Diagnostics, "read user group", err)
		return
	}
	if isUserGroupSCIM(group) {
		AddConfigError(&resp.Diagnostics, "User Group Is Directory-Synced", userGroupSCIMDetail(groupID))
		return
	}

	state.ID = types.StringValue(group.ID)
	state.Name = types.StringValue(group.Name)
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

func (r *IAMUserGroupResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan, state IAMUserGroupResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	groupID := state.ID.ValueString()
	// A 409 here names either a duplicate name or a directory-synced group;
	// the backend's detail says which, and AddAPIError surfaces it verbatim.
	group, err := renameUserGroup(ctx, r.client, groupID, plan.Name.ValueString())
	if err != nil {
		if isUserGroupNotFound(err) {
			// A not-found on the rename is either a deleted group or a
			// scoped-IAM refusal; only the read-back can tell them apart, and
			// only the real deletion keeps the not-found outcome.
			gone, readBackErr := classifyUserGroupWriteNotFound(ctx, r.client, groupID)
			switch {
			case readBackErr != nil:
				AddAPIError(&resp.Diagnostics, "read user group back after a refused rename", readBackErr)
			case !gone:
				addUserGroupUnmanageableError(&resp.Diagnostics, groupID, err)
			default:
				AddAPIError(&resp.Diagnostics, "rename user group", err)
			}
			return
		}
		AddAPIError(&resp.Diagnostics, "rename user group", err)
		return
	}

	plan.ID = types.StringValue(group.ID)
	plan.Name = types.StringValue(group.Name)
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

func (r *IAMUserGroupResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state IAMUserGroupResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	groupID := state.ID.ValueString()
	if err := removeAllUserGroupMembers(ctx, r.client, groupID); err != nil {
		if isUserGroupNotFound(err) {
			// The same 404 answers a scoped-IAM refusal, which must not read as
			// "already gone": dropping state here would strand a live group.
			gone, readBackErr := classifyUserGroupWriteNotFound(ctx, r.client, groupID)
			switch {
			case readBackErr != nil:
				AddAPIError(&resp.Diagnostics, "read user group back after a refused write", readBackErr)
			case !gone:
				// The group exists and this token cannot change it - an error,
				// never a silent state drop.
				addUserGroupUnmanageableError(&resp.Diagnostics, groupID, err)
			}
			return
		}
		AddAPIError(&resp.Diagnostics, "remove members before deleting user group", err)
		return
	}
	if err := deleteUserGroup(ctx, r.client, groupID); err != nil {
		if isUserGroupNotFound(err) {
			// Same read-back as above: the delete route refuses the same
			// scoped-IAM callers with the group-not-found detail.
			gone, readBackErr := classifyUserGroupWriteNotFound(ctx, r.client, groupID)
			switch {
			case readBackErr != nil:
				AddAPIError(&resp.Diagnostics, "read user group back after a refused delete", readBackErr)
			case !gone:
				addUserGroupUnmanageableError(&resp.Diagnostics, groupID, err)
			default:
				// Really gone: destroy succeeds.
			}
			return
		}
		AddAPIError(&resp.Diagnostics, "delete user group", err)
		return
	}
	tflog.Info(ctx, "User group deleted", map[string]any{"user_group_id": groupID})
}

// ModifyPlan refuses to create or change this resource on an Azure control plane.
func (r *IAMUserGroupResource) ModifyPlan(ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse) {
	refuseRBACPlanOnAzure(r.client, "anyscale_iam_user_group", req, resp)
}

func (r *IAMUserGroupResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	if refuseRBACOnAzure(r.client, "anyscale_iam_user_group", &resp.Diagnostics) {
		return
	}
	groupID := req.ID
	group, err := getUserGroup(ctx, r.client, groupID)
	if err != nil {
		if isUserGroupNotFound(err) {
			AddConfigError(&resp.Diagnostics, "User Group Not Found",
				fmt.Sprintf("No user group exists with ID %q in this organization.", groupID))
			return
		}
		AddAPIError(&resp.Diagnostics, "read user group for import", err)
		return
	}
	if isUserGroupSCIM(group) {
		AddConfigError(&resp.Diagnostics, "User Group Is Directory-Synced", userGroupSCIMDetail(groupID))
		return
	}

	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), group.ID)...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("name"), group.Name)...)
}

// userGroupNameTrimmedValidator rejects a name with leading or trailing
// whitespace. The backend strips it on create and rename, so such a name
// would be stored differently from the config and the apply would fail as an
// inconsistent result.
type userGroupNameTrimmedValidator struct{}

func (v userGroupNameTrimmedValidator) Description(_ context.Context) string {
	return "must not have leading or trailing whitespace"
}

func (v userGroupNameTrimmedValidator) MarkdownDescription(ctx context.Context) string {
	return v.Description(ctx)
}

func (v userGroupNameTrimmedValidator) ValidateString(_ context.Context, req validator.StringRequest, resp *validator.StringResponse) {
	if req.ConfigValue.IsNull() || req.ConfigValue.IsUnknown() {
		return
	}
	value := req.ConfigValue.ValueString()
	if trimUserGroupName(value) != value {
		resp.Diagnostics.AddAttributeError(req.Path, "Invalid User Group Name",
			fmt.Sprintf("The name %q has leading or trailing whitespace. The Anyscale API strips it, so remove it from the configuration.", value))
	}
}
