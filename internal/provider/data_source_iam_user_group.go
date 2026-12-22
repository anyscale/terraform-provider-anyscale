package provider

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/hashicorp/terraform-plugin-framework-validators/datasourcevalidator"
	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/datasource/schema"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-log/tflog"
)

var (
	_ datasource.DataSource                     = &IAMUserGroupDataSource{}
	_ datasource.DataSourceWithConfigure        = &IAMUserGroupDataSource{}
	_ datasource.DataSourceWithConfigValidators = &IAMUserGroupDataSource{}
)

// NewIAMUserGroupDataSource creates a new user group data source.
func NewIAMUserGroupDataSource() datasource.DataSource {
	return &IAMUserGroupDataSource{}
}

// IAMUserGroupDataSource reads one user group, including directory-synced
// groups, which the resources refuse to manage.
type IAMUserGroupDataSource struct {
	client *Client
}

// IAMUserGroupDataSourceModel describes the data source data model.
type IAMUserGroupDataSourceModel struct {
	ID               types.String `tfsdk:"id"`
	Name             types.String `tfsdk:"name"`
	Source           types.String `tfsdk:"source"`
	Members          types.List   `tfsdk:"members"`
	OrganizationRole types.Object `tfsdk:"organization_role"`
}

var userGroupMemberAttrTypes = map[string]attr.Type{
	"user_id": types.StringType,
	"email":   types.StringType,
	"name":    types.StringType,
}

var userGroupOrganizationRoleAttrTypes = map[string]attr.Type{
	"base_role":        types.StringType,
	"additional_roles": types.ListType{ElemType: types.StringType},
}

// The role IDs the role bindings API returns for the roles this attribute
// reports. Match by ID, never by name: names are not stable (the owner role
// was renamed to "Admin"). Any other role is ignored, because this attribute
// speaks only the legacy role vocabulary.
const (
	organizationRoleIDOwner        = "rol_zdti5dxw7jy7bsekx179sfe13b"
	organizationRoleIDCollaborator = "rol_jvjurnh6uirmia57i65h915be5"
	organizationRoleIDImageReader  = "rol_watexuwhbi81t7wyjdxmt5ry9a"
	// organizationRoleIDBaseImageDeny is the base-image deny a converted
	// no-base image reader holds beside the image reader role.
	organizationRoleIDBaseImageDeny = "rol_kdbnruk5t6ol7zyg3g71mvcpii"
)

func (d *IAMUserGroupDataSource) Metadata(ctx context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_iam_user_group"
}

func (d *IAMUserGroupDataSource) Schema(ctx context.Context, req datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: userGroupsBetaBanner +
			"Reads one user group by ID or name, including groups synced from an identity provider (SCIM), which the user group resources cannot manage.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				Optional:            true,
				Computed:            true,
				MarkdownDescription: "The user group ID (`ug_...`). Specify exactly one of `id` or `name`.",
			},
			"name": schema.StringAttribute{
				Optional:            true,
				Computed:            true,
				MarkdownDescription: "The group name, matched exactly. Specify exactly one of `id` or `name`. Directory (SCIM) groups can share a name with another group; if more than one group has this name the read fails, listing each match's `id` and `source`, and you select by `id`.",
			},
			"source": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "Where the group came from: `user` (managed in Anyscale, including built-in groups such as All Users, and groups whose directory was deleted), `scim` (synced from an identity provider), or null (some built-in groups, such as All Service Accounts, and older groups with no recorded creator).",
			},
			"members": schema.ListNestedAttribute{
				Computed:            true,
				MarkdownDescription: "The group's members, sorted by email. Members who have left the organization are not listed.",
				NestedObject: schema.NestedAttributeObject{
					Attributes: map[string]schema.Attribute{
						"user_id": schema.StringAttribute{
							Computed:            true,
							MarkdownDescription: "The member's user ID (`usr_...`), the `user_id` of `anyscale_iam_organization_user`.",
						},
						"email": schema.StringAttribute{
							Computed:            true,
							MarkdownDescription: "The member's email address.",
						},
						"name": schema.StringAttribute{
							Computed:            true,
							MarkdownDescription: "The member's display name; the email when the user has no name.",
						},
					},
				},
			},
			"organization_role": schema.SingleNestedAttribute{
				Computed:            true,
				MarkdownDescription: "The group's organization role: `owner`, `collaborator` and image-reader roles only. In a converted organization it comes from the group's role bindings. In an unconverted organization, it comes from the group's organization permissions. If the bindings cannot be read or conversion status is unknown, it may be a pre-conversion snapshot, with a warning. Null when the group has none.",
				Attributes: map[string]schema.Attribute{
					"base_role": schema.StringAttribute{
						Computed:            true,
						MarkdownDescription: "`owner` or `collaborator`.",
					},
					"additional_roles": schema.ListAttribute{
						Computed:            true,
						ElementType:         types.StringType,
						MarkdownDescription: "Additional organization roles, such as `image_reader`.",
					},
				},
			},
		},
	}
}

func (d *IAMUserGroupDataSource) ConfigValidators(ctx context.Context) []datasource.ConfigValidator {
	return []datasource.ConfigValidator{
		datasourcevalidator.ExactlyOneOf(path.MatchRoot("id"), path.MatchRoot("name")),
	}
}

func (d *IAMUserGroupDataSource) Configure(ctx context.Context, req datasource.ConfigureRequest, resp *datasource.ConfigureResponse) {
	if client, ok := clientFromProviderData(req.ProviderData, "Unexpected Data Source Configure Type", &resp.Diagnostics); ok {
		d.client = client
	}
}

func (d *IAMUserGroupDataSource) Read(ctx context.Context, req datasource.ReadRequest, resp *datasource.ReadResponse) {
	if refuseRBACOnAzure(d.client, "anyscale_iam_user_group", &resp.Diagnostics) {
		return
	}
	var config IAMUserGroupDataSourceModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &config)...)
	if resp.Diagnostics.HasError() {
		return
	}

	groupID := config.ID.ValueString()
	if config.ID.IsNull() {
		name := config.Name.ValueString()
		found, err := findUserGroupByName(ctx, d.client, name)
		var ambiguous *ambiguousUserGroupNameError
		if errors.As(err, &ambiguous) {
			AddConfigError(&resp.Diagnostics, "Ambiguous User Group Name", ambiguous.Error())
			return
		}
		if err != nil {
			AddAPIError(&resp.Diagnostics, "list user groups", err)
			return
		}
		if found == nil {
			AddConfigError(&resp.Diagnostics, "User Group Not Found",
				fmt.Sprintf("No user group named %q exists in this organization.", name))
			return
		}
		groupID = found.ID
	}

	// GET /{id} is the only route that returns organization_permissions.
	group, err := getUserGroup(ctx, d.client, groupID)
	if err != nil {
		if isUserGroupNotFound(err) {
			AddConfigError(&resp.Diagnostics, "User Group Not Found",
				fmt.Sprintf("No user group exists with ID %q in this organization.", groupID))
			return
		}
		AddAPIError(&resp.Diagnostics, "read user group", err)
		return
	}

	// Which source is authoritative depends on the release state alone; a
	// readable bindings list does not prove conversion (role bindings are a
	// separate per-organization Beta).
	//
	//   - migrated: the group's bindings are its organization roles and
	//     organization_permissions is a frozen pre-conversion snapshot, used
	//     only when the bindings cannot be read.
	//   - legacy or migrating: organization_permissions, and the bindings
	//     route is not called. set_user_group_roles (user_groups_service.py)
	//     writes permissions_organizations and managed-group membership, not
	//     org-scope binding rows, so any binding a group holds here is a
	//     direct Beta grant outside the legacy vocabulary and must not
	//     override it. Nothing about permissions changes until the commit
	//     (OrganizationReleaseState in iam_migration.py).
	//   - unknown: organization_permissions with a warning; the bindings are
	//     not trusted without knowing the organization is converted.
	rolePerms := group.OrganizationPermissions
	state, stateErr := organizationReleaseState(ctx, d.client)
	// warnLegacy is set when the output falls back to the legacy permissions
	// without knowing the organization is unconverted.
	warnLegacy := state == releaseStateUnknown
	if state == releaseStateMigrated {
		bindings, bindingsErr := listRoleBindingsForPrincipal(ctx, d.client,
			roleBindingResourceOrganization, group.OrgID, roleBindingPrincipalUserGroup, groupID)
		switch {
		case bindingsErr == nil:
			// No recognised binding means no role, never the frozen legacy
			// value.
			fromBindings, _ := userGroupOrganizationRoleFromBindings(bindings)
			rolePerms = fromBindings
		case isHTTPStatus(bindingsErr, http.StatusForbidden),
			isRoleBindingsDisabled(bindingsErr),
			isHTTPStatus(bindingsErr, http.StatusNotImplemented):
			// Bindings unreadable: no permission, or the feature is off.
			tflog.Debug(ctx, "Organization role bindings not readable; using legacy organization_permissions",
				map[string]any{"user_group_id": groupID, "error": bindingsErr.Error()})
			warnLegacy = true
		default:
			AddAPIError(&resp.Diagnostics, "read user group organization role bindings", bindingsErr)
			return
		}
	}
	switch {
	case !warnLegacy:
	case state == releaseStateMigrated:
		resp.Diagnostics.AddWarning("Organization Role Is a Pre-Conversion Snapshot",
			fmt.Sprintf("The organization uses role bindings, but the bindings of user group %q could not be read, so organization_role is the pre-conversion snapshot and may be out of date. Reading role bindings needs manage-IAM permission on the organization.", groupID))
	default:
		resp.Diagnostics.AddWarning("Organization Conversion Status Could Not Be Read",
			fmt.Sprintf("Whether the organization uses role bindings could not be read (%s), so organization_role for user group %q may be the pre-conversion snapshot.", stateErr, groupID))
	}

	members, _, err := getUserGroupMembers(ctx, d.client, groupID)
	if err != nil {
		AddAPIError(&resp.Diagnostics, "read user group members", err)
		return
	}
	memberValues := make([]attr.Value, 0, len(members))
	for _, m := range members {
		obj, diags := types.ObjectValue(userGroupMemberAttrTypes, map[string]attr.Value{
			"user_id": types.StringValue(m.UserID),
			"email":   types.StringValue(m.UserEmail),
			"name":    types.StringValue(m.UserName),
		})
		resp.Diagnostics.Append(diags...)
		memberValues = append(memberValues, obj)
	}
	memberList, diags := types.ListValue(types.ObjectType{AttrTypes: userGroupMemberAttrTypes}, memberValues)
	resp.Diagnostics.Append(diags...)

	role, diags := userGroupOrganizationRoleValue(rolePerms)
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}

	resp.Diagnostics.Append(resp.State.Set(ctx, &IAMUserGroupDataSourceModel{
		ID:               types.StringValue(group.ID),
		Name:             types.StringValue(group.Name),
		Source:           types.StringPointerValue(group.Source),
		Members:          memberList,
		OrganizationRole: role,
	})...)
}

// userGroupOrganizationRoleValue maps organization_permissions to the
// organization_role object. A null object, or one with no base role, means
// the group holds no organization role.
func userGroupOrganizationRoleValue(perms *userGroupOrganizationPermsAPI) (types.Object, diag.Diagnostics) {
	if perms == nil || perms.BaseRole == nil {
		return types.ObjectNull(userGroupOrganizationRoleAttrTypes), nil
	}
	additional := make([]attr.Value, 0, len(perms.AdditionalRoles))
	for _, r := range perms.AdditionalRoles {
		additional = append(additional, types.StringValue(r))
	}
	list, diags := types.ListValue(types.StringType, additional)
	if diags.HasError() {
		return types.ObjectNull(userGroupOrganizationRoleAttrTypes), diags
	}
	return types.ObjectValue(userGroupOrganizationRoleAttrTypes, map[string]attr.Value{
		"base_role":        types.StringPointerValue(perms.BaseRole),
		"additional_roles": list,
	})
}

// userGroupOrganizationRoleFromBindings maps the group's organization-scope
// role bindings to the organization_role value, in the legacy vocabulary.
// owner wins over collaborator. The image reader role (MANAGED_ROLE_NAMES in
// managed_user_groups.py names it "Deny image operation") reads as
// image_reader; with the base-image deny beside it (BASE_IMAGE_DENY_ROLE_ID,
// "Deny base image operation"), it reads as image_reader_no_base_images. The
// base-image deny alone has no legacy name and is ignored. ok is false when
// no binding uses one of the reported roles.
func userGroupOrganizationRoleFromBindings(bindings []roleBindingSummary) (*userGroupOrganizationPermsAPI, bool) {
	var hasOwner, hasCollaborator, hasImageReader, hasBaseImageDeny bool
	for _, binding := range bindings {
		switch binding.RoleID {
		case organizationRoleIDOwner:
			hasOwner = true
		case organizationRoleIDCollaborator:
			hasCollaborator = true
		case organizationRoleIDImageReader:
			hasImageReader = true
		case organizationRoleIDBaseImageDeny:
			hasBaseImageDeny = true
		}
	}
	if !hasOwner && !hasCollaborator && !hasImageReader {
		return nil, false
	}
	perms := &userGroupOrganizationPermsAPI{}
	switch {
	case hasOwner:
		owner := "owner"
		perms.BaseRole = &owner
	case hasCollaborator:
		collaborator := "collaborator"
		perms.BaseRole = &collaborator
	}
	switch {
	case hasImageReader && hasBaseImageDeny:
		perms.AdditionalRoles = []string{"image_reader_no_base_images"}
	case hasImageReader:
		perms.AdditionalRoles = []string{"image_reader"}
	}
	return perms, true
}

type releaseStateKind int

const (
	releaseStateUnknown releaseStateKind = iota
	releaseStateLegacy
	releaseStateMigrated
)

// organizationReleaseState reads GET /api/v2/iam_migration/release_state,
// which any member can read. "migrated" is converted; "legacy" and
// "migrating" are not. A failed lookup or any other state is unknown, with an error.
func organizationReleaseState(ctx context.Context, client *Client) (releaseStateKind, error) {
	resp, err := DoRequestAndParse[iamReleaseStateResponse](ctx, client, "GET",
		"/api/v2/iam_migration/release_state", nil, http.StatusOK)
	if err != nil {
		tflog.Debug(ctx, "Could not read the organization release state",
			map[string]any{"error": err.Error()})
		return releaseStateUnknown, err
	}
	switch resp.Result.State {
	case "migrated":
		return releaseStateMigrated, nil
	case "legacy", "migrating":
		return releaseStateLegacy, nil
	}
	return releaseStateUnknown, fmt.Errorf("unexpected release state %q", resp.Result.State)
}

type iamReleaseStateResponse struct {
	Result struct {
		State string `json:"state"`
	} `json:"result"`
}
