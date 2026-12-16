package provider

import (
	"context"

	"github.com/hashicorp/terraform-plugin-framework/ephemeral"
	"github.com/hashicorp/terraform-plugin-framework/ephemeral/schema"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

// Ensure provider defined types fully satisfy framework interfaces.
var (
	_ ephemeral.EphemeralResource              = &ServiceCredentialsEphemeralResource{}
	_ ephemeral.EphemeralResourceWithConfigure = &ServiceCredentialsEphemeralResource{}
)

// NewServiceCredentialsEphemeralResource creates a new Service credentials ephemeral resource.
// Open-only (no Renew/Close): fetches a live secret fresh on every read and never persists it
// to Terraform state or plan output.
func NewServiceCredentialsEphemeralResource() ephemeral.EphemeralResource {
	return &ServiceCredentialsEphemeralResource{}
}

// ServiceCredentialsEphemeralResource defines the ephemeral resource implementation.
type ServiceCredentialsEphemeralResource struct {
	client *Client
}

// ServiceCredentialsEphemeralResourceModel describes the ephemeral resource data model.
type ServiceCredentialsEphemeralResourceModel struct {
	ServiceID          types.String `tfsdk:"service_id"`
	AuthToken          types.String `tfsdk:"auth_token"`
	SecondaryAuthToken types.String `tfsdk:"secondary_auth_token"`
	BaseURL            types.String `tfsdk:"base_url"`
}

func (e *ServiceCredentialsEphemeralResource) Metadata(ctx context.Context, req ephemeral.MetadataRequest, resp *ephemeral.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_service_credentials"
}

func (e *ServiceCredentialsEphemeralResource) Schema(ctx context.Context, req ephemeral.SchemaRequest, resp *ephemeral.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "Fetches the authentication tokens of an `anyscale_service` without writing them to the state file or plan output. Terraform saves a `Sensitive` attribute to its state file in plaintext; an ephemeral resource never saves the value, so use it whenever the token must not be stored. Requires Terraform 1.10 or later.\n\n" +
			"Every read fetches fresh; nothing is cached or renewed between reads. `auth_token` and `secondary_auth_token` are `null` when the service's `query_auth_token_enabled` is `false`; changing that setting issues a new token or clears it during the apply.",
		Attributes: map[string]schema.Attribute{
			"service_id": schema.StringAttribute{
				Required:            true,
				MarkdownDescription: "The ID of the `anyscale_service` whose credentials to fetch.",
			},
			"auth_token": schema.StringAttribute{
				Computed:            true,
				Sensitive:           true,
				MarkdownDescription: "The primary bearer token for authenticating to this service - send it as an `Authorization: Bearer <token>` header. Never written to Terraform state or plan output - fetch it fresh via this ephemeral resource immediately before use rather than storing it anywhere yourself. `null` when the service's `query_auth_token_enabled` is `false`.",
			},
			"secondary_auth_token": schema.StringAttribute{
				Computed:            true,
				Sensitive:           true,
				MarkdownDescription: "A secondary bearer token, present alongside `auth_token` only while a token rotation is in progress - authenticate with it the same way, as an `Authorization: Bearer <token>` header. `null` outside of an active rotation.",
			},
			"base_url": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "The service's base URL, echoed here as a convenience so the endpoint and its credentials can be fetched together without a separate `anyscale_service` data source lookup. Matches the same-named attribute on that data source.",
			},
		},
	}
}

func (e *ServiceCredentialsEphemeralResource) Configure(ctx context.Context, req ephemeral.ConfigureRequest, resp *ephemeral.ConfigureResponse) {
	if client, ok := clientFromProviderData(req.ProviderData, "Unexpected Ephemeral Resource Configure Type", &resp.Diagnostics); ok {
		e.client = client
	}
}

// Open fetches the service via the existing getServiceByID helper (shared with
// resource_service.go's wait loop and Create/Read/Update/Delete - see service_helpers.go) and
// surfaces auth_token/secondary_auth_token directly from the wire response.
//
// An unknown service_id IS a real error here (a service GET 404 is keyed by the service's own
// id - a genuine not-found), and bearer-enabled is not a condition this resource tracks or gates
// on independently - a null token is whatever the API returns, passed through with no added
// diagnostic.
func (e *ServiceCredentialsEphemeralResource) Open(ctx context.Context, req ephemeral.OpenRequest, resp *ephemeral.OpenResponse) {
	var config ServiceCredentialsEphemeralResourceModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &config)...)
	if resp.Diagnostics.HasError() {
		return
	}

	service, err := getServiceByID(ctx, e.client, config.ServiceID.ValueString())
	if err != nil {
		AddAPIError(&resp.Diagnostics, "read service", err)
		return
	}

	config.AuthToken = types.StringPointerValue(service.AuthToken)
	config.SecondaryAuthToken = types.StringPointerValue(service.SecondaryAuthToken)
	config.BaseURL = types.StringValue(service.BaseURL)

	resp.Diagnostics.Append(resp.Result.Set(ctx, &config)...)
}
