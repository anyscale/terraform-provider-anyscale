package provider

import (
	"context"
	"fmt"
	"net/url"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework-validators/datasourcevalidator"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/datasource/schema"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-log/tflog"
)

// Ensure provider defined types fully satisfy framework interfaces.
var (
	_ datasource.DataSource                     = &OrganizationUserDataSource{}
	_ datasource.DataSourceWithConfigure        = &OrganizationUserDataSource{}
	_ datasource.DataSourceWithConfigValidators = &OrganizationUserDataSource{}
)

// NewOrganizationUserDataSource returns a new organization user data source.
func NewOrganizationUserDataSource() datasource.DataSource {
	return &OrganizationUserDataSource{}
}

// OrganizationUserDataSource defines the data source implementation.
type OrganizationUserDataSource struct {
	client *Client
}

// OrganizationUserDataSourceModel describes the data source data model.
type OrganizationUserDataSourceModel struct {
	ID              types.String `tfsdk:"id"`
	UserID          types.String `tfsdk:"user_id"`
	Email           types.String `tfsdk:"email"`
	Name            types.String `tfsdk:"name"`
	PermissionLevel types.String `tfsdk:"permission_level"`
	CreatedAt       types.String `tfsdk:"created_at"`

	// permission_level above is deprecated backend-side in favor of these two.
	BaseRole        types.String `tfsdk:"base_role"`
	AdditionalRoles types.List   `tfsdk:"additional_roles"`
}

// Metadata returns the data source type name.
func (d *OrganizationUserDataSource) Metadata(ctx context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_iam_organization_user"
}

// Schema defines the data source schema.
func (d *OrganizationUserDataSource) Schema(ctx context.Context, req datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	attributes := organizationUserSharedAttributes()
	attributes["id"] = schema.StringAttribute{
		Optional:            true,
		Computed:            true,
		MarkdownDescription: "The identity ID of the user. Specify exactly one of `id`, `user_id`, or `email`. Not the `id` of the `anyscale_iam_organization_user` resource, which is the email address; use `email` for a value that resource accepts.",
	}
	attributes["user_id"] = schema.StringAttribute{
		Optional:            true,
		Computed:            true,
		MarkdownDescription: "The user ID of the user. Specify exactly one of `id`, `user_id`, or `email`.",
	}
	attributes["email"] = schema.StringAttribute{
		Optional:            true,
		Computed:            true,
		MarkdownDescription: "The email address of the user. Specify exactly one of `id`, `user_id`, or `email`.",
	}

	resp.Schema = schema.Schema{
		MarkdownDescription: "Use this data source to retrieve information about a specific member of your organization, a user or a service account. You can look it up by identity ID, user ID, or email address.\n\n" +
			"The role attributes (`permission_level`, `base_role`, `additional_roles`) are deprecated, and in an organization converted to role bindings they say nothing about access: `base_role` is null, `permission_level` is `collaborator` for every member, and `additional_roles` is empty. See " + legacyRBACGuideLink + ".",
		Attributes: attributes,
	}
}

// ConfigValidators returns validators for the data source configuration.
func (d *OrganizationUserDataSource) ConfigValidators(ctx context.Context) []datasource.ConfigValidator {
	return []datasource.ConfigValidator{
		datasourcevalidator.ExactlyOneOf(
			path.MatchRoot("id"),
			path.MatchRoot("user_id"),
			path.MatchRoot("email"),
		),
	}
}

// Configure adds the provider configured client to the data source.
func (d *OrganizationUserDataSource) Configure(ctx context.Context, req datasource.ConfigureRequest, resp *datasource.ConfigureResponse) {
	if client, ok := clientFromProviderData(req.ProviderData, "Unexpected Data Source Configure Type", &resp.Diagnostics); ok {
		d.client = client
	}
}

// Read refreshes the Terraform state with the latest data.
func (d *OrganizationUserDataSource) Read(ctx context.Context, req datasource.ReadRequest, resp *datasource.ReadResponse) {
	var config OrganizationUserDataSourceModel

	resp.Diagnostics.Append(req.Config.Get(ctx, &config)...)
	if resp.Diagnostics.HasError() {
		return
	}

	// Determine which lookup method to use
	var user *OrganizationUserDataSourceModel
	var lookupDiags diag.Diagnostics
	var err error

	// Every lookup mode covers service accounts as well as users.
	allAccounts := url.Values{orgCollaboratorTypeParam: []string{orgCollaboratorTypeAllAccounts}}
	if !config.ID.IsNull() {
		// Look up by identity ID
		id := config.ID.ValueString()
		user, lookupDiags, err = d.findUser(ctx, allAccounts, func(u OrganizationCollaboratorResult) bool { return u.ID == id })
	} else if !config.UserID.IsNull() {
		// Look up by user ID
		userID := config.UserID.ValueString()
		user, lookupDiags, err = d.findUser(ctx, allAccounts, func(u OrganizationCollaboratorResult) bool {
			return u.UserID != nil && *u.UserID == userID
		})
	} else if !config.Email.IsNull() {
		// Look up by email through the same lookup the member resources use: it covers
		// service accounts as well as users, matches case-insensitively, and reports an
		// email shared by more than one member instead of picking one.
		user, lookupDiags, err = d.findUserByEmail(ctx, config.Email.ValueString())
	} else {
		AddConfigError(&resp.Diagnostics,
			"Missing Required Attribute",
			"One of id, user_id, or email must be specified",
		)
		return
	}

	if err != nil {
		AddAPIError(&resp.Diagnostics, "look up organization user", err)
		return
	}

	resp.Diagnostics.Append(lookupDiags...)
	if resp.Diagnostics.HasError() {
		return
	}

	if user == nil {
		AddConfigError(&resp.Diagnostics,
			"User Not Found",
			"No user found matching the specified criteria in Anyscale",
		)
		return
	}

	// The API lowercases emails. A by-email lookup matched case-insensitively, so echo
	// the configured spelling back: Core rejects a data source result that changes a
	// value the configuration set.
	if !config.Email.IsNull() && !config.Email.IsUnknown() && strings.EqualFold(user.Email.ValueString(), config.Email.ValueString()) {
		user.Email = config.Email
	}

	// Set state
	resp.Diagnostics.Append(resp.State.Set(ctx, user)...)
}

// organizationCollaboratorToUserModel converts a shared API result into this
// data source's model. name and base_role are genuinely nullable server-side
// (see models.go's OrganizationCollaboratorResult) and mapped via
// StringPointerValue, matching the adjacent UserID field's existing handling -
// a null must never collapse to "". base_role is null for every member of a
// converted organization, so that is the ordinary shape there, not an edge
// case. u is expected to already be role-hydrated (see hydrateCollaboratorRoles)
// by the caller.
func organizationCollaboratorToUserModel(ctx context.Context, u OrganizationCollaboratorResult) (*OrganizationUserDataSourceModel, diag.Diagnostics) {
	additionalRoles, diags := additionalRolesToList(ctx, u.AdditionalRoles)
	if diags.HasError() {
		return nil, diags
	}

	return &OrganizationUserDataSourceModel{
		ID:              types.StringValue(u.ID),
		UserID:          types.StringPointerValue(u.UserID),
		Name:            types.StringPointerValue(u.Name),
		Email:           types.StringValue(u.Email),
		PermissionLevel: types.StringValue(u.PermissionLevel),
		CreatedAt:       types.StringValue(u.CreatedAt),
		BaseRole:        types.StringPointerValue(u.BaseRole),
		AdditionalRoles: additionalRoles,
	}, diags
}

// findUserByEmail looks up an organization member of any account type by email.
func (d *OrganizationUserDataSource) findUserByEmail(ctx context.Context, email string) (*OrganizationUserDataSourceModel, diag.Diagnostics, error) {
	c, err := listOrgCollaboratorByEmail(ctx, d.client, email)
	if err != nil {
		return nil, nil, fmt.Errorf("failed to fetch organization users: %w", err)
	}
	if c == nil {
		return nil, nil, nil
	}
	hydrated, err := hydrateCollaboratorRoles(ctx, d.client, *c)
	if err != nil {
		return nil, nil, err
	}
	model, diags := organizationCollaboratorToUserModel(ctx, hydrated)
	return model, diags, nil
}

// findUser looks up a user among all organization collaborators satisfying match, paging
// through the full list (optionally narrowed server-side via queryParams) rather than only
// inspecting the first page. Used by Read's by-identity-ID and by-user-ID lookups, which differ
// only in how they match a candidate; the by-email lookup is findUserByEmail.
func (d *OrganizationUserDataSource) findUser(ctx context.Context, queryParams url.Values, match func(OrganizationCollaboratorResult) bool) (*OrganizationUserDataSourceModel, diag.Diagnostics, error) {
	users, err := listAllOrganizationCollaborators(ctx, d.client, queryParams)
	if err != nil {
		tflog.Error(ctx, "Failed to fetch organization users", map[string]any{"error": err.Error()})
		return nil, nil, fmt.Errorf("failed to fetch organization users: %w", err)
	}

	for _, u := range users {
		if match(u) {
			hydrated, err := hydrateCollaboratorRoles(ctx, d.client, u)
			if err != nil {
				return nil, nil, err
			}
			model, diags := organizationCollaboratorToUserModel(ctx, hydrated)
			return model, diags, nil
		}
	}

	return nil, nil, nil
}
