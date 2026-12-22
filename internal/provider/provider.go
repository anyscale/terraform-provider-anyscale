package provider

import (
	"context"
	"errors"
	"os"

	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/ephemeral"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/provider"
	"github.com/hashicorp/terraform-plugin-framework/provider/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-log/tflog"
)

// Ensure AnyscaleProvider satisfies various provider interfaces.
var (
	_ provider.Provider                       = &AnyscaleProvider{}
	_ provider.ProviderWithEphemeralResources = &AnyscaleProvider{}
)

// AnyscaleProvider defines the provider implementation for the Framework.
type AnyscaleProvider struct {
	// version is set to the provider version on release, "dev" when the
	// provider is built and ran locally, and "test" when running acceptance testing.
	version string

	// azureOverride, when non-nil, replaces the Azure control-plane classification of
	// the API URL. Tests only: mock servers listen on 127.0.0.1.
	azureOverride *bool
}

// AnyscaleProviderModel describes the provider data model.
type AnyscaleProviderModel struct {
	ApiUrl  types.String `tfsdk:"api_url"`
	Token   types.String `tfsdk:"token"`
	Profile types.String `tfsdk:"profile"`
}

// NewFramework returns a new Framework provider instance.
func NewFramework(version string) func() provider.Provider {
	return func() provider.Provider {
		return &AnyscaleProvider{
			version: version,
		}
	}
}

// NewFrameworkWithAzureClassification returns a provider instance that treats its API URL
// as an Azure control plane (azure = true) or not, whatever the URL. For acceptance tests
// against mock servers; production code uses NewFramework.
func NewFrameworkWithAzureClassification(version string, azure bool) func() provider.Provider {
	return func() provider.Provider {
		return &AnyscaleProvider{version: version, azureOverride: &azure}
	}
}

// Metadata returns the provider type name.
func (p *AnyscaleProvider) Metadata(ctx context.Context, req provider.MetadataRequest, resp *provider.MetadataResponse) {
	resp.TypeName = "anyscale"
	resp.Version = p.version
}

// Schema defines the provider-level schema for configuration data.
func (p *AnyscaleProvider) Schema(ctx context.Context, req provider.SchemaRequest, resp *provider.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "The Anyscale provider is used to interact with Anyscale resources.",
		Attributes: map[string]schema.Attribute{
			"api_url": schema.StringAttribute{
				Optional:            true,
				MarkdownDescription: "The Anyscale API URL. The first non-empty of this argument, `ANYSCALE_API_URL`, `ANYSCALE_API_HOST` and `ANYSCALE_HOST` is used; it must agree with a selected profile's host, or the call errors (see [Authentication](#authentication)). With none of those set, a selected profile's host is used, and otherwise the default `https://console.anyscale.com`. An empty value counts as unset. Must be known at plan time.",
			},
			"token": schema.StringAttribute{
				Optional:            true,
				Sensitive:           true,
				MarkdownDescription: "The Anyscale API token. When unset, the provider resolves a token as described in [Authentication](#authentication); an empty value counts as unset. Must be known at plan time. See the [Anyscale API keys documentation](https://docs.anyscale.com/auth/api-keys) for how to generate one.",
			},
			"profile": schema.StringAttribute{
				Optional:            true,
				MarkdownDescription: "The name of an Anyscale CLI profile in ~/.anyscale/config.yaml. Set it to use the same profile whatever directory Terraform runs in. When unset, the provider uses `ANYSCALE_PROFILE`, then the other sources in [Authentication](#authentication). An empty value counts as unset. Must be known at plan time.",
			},
		},
	}
}

// addMissingCredentialsError reports why no token could be resolved. A
// credentials file that is absent means nothing was supplied, so the message
// lists every source tried; a file that exists but cannot be used is a
// different problem and gets its own summary.
func addMissingCredentialsError(diags *diag.Diagnostics, err error) {
	credentialsPath, _ := credentialsFilePath()
	profilePath, _ := profileConfigPath()
	if errors.Is(err, errLocalCredentialsRefused) {
		diags.AddAttributeError(path.Root("token"), "Local Credentials Refused in Test Binary", err.Error())
		return
	}
	if errors.Is(err, errCredentialsFileNotFound) {
		diags.AddAttributeError(
			path.Root("token"),
			"No Anyscale API Token Found",
			"The provider looked for an API token in these places, in order, and found none:\n"+
				"  1. the `token` argument of the provider block (unset or empty)\n"+
				"  2. the `profile` argument or the ANYSCALE_PROFILE environment variable (unset or empty)\n"+
				"  3. the ANYSCALE_CLI_TOKEN environment variable (unset or empty)\n"+
				"  4. a `.anyscale/profile` file or the default profile in "+profilePath+" (no such file, or nothing in it or in a pin selects a profile)\n"+
				"  5. the credentials file "+credentialsPath+" (does not exist)\n"+
				"Set one of them, or run `anyscale login` to create the credentials file. "+
				"See https://docs.anyscale.com/auth/api-keys to generate an API key.",
		)
		return
	}
	diags.AddAttributeError(
		path.Root("token"),
		"Invalid Anyscale Credentials File",
		"No token was given in the `token` argument or ANYSCALE_CLI_TOKEN, and the credentials file "+credentialsPath+
			" could not be used: "+err.Error()+". Fix or remove the file, set ANYSCALE_CLI_TOKEN, or run `anyscale login` again.",
	)
}

// explicitProfileSources names the sources, other than `token`, that selected a
// profile explicitly, for the conflict error. Values are never included: an
// invalid profile value is often a pasted token.
func explicitProfileSources(configured string) []string {
	var sources []string
	if configured != "" {
		sources = append(sources, "the `profile` argument")
	}
	if os.Getenv(profileEnvVar) != "" {
		sources = append(sources, profileEnvVar)
	}
	return sources
}

// profileErrorPath is where a profile resolution failure belongs: on `profile`
// when a profile was selected explicitly, else on `token`, where a reader looks
// when no token was given.
func profileErrorPath(explicit bool) path.Path {
	if explicit {
		return path.Root("profile")
	}
	return path.Root("token")
}

// addProfileError reports a profile that could not be used. The detail names
// the file and the fix; the profile package never puts a token or an invalid
// profile value into an error.
func addProfileError(diags *diag.Diagnostics, at path.Path, err error) {
	diags.AddAttributeError(at, "Invalid Anyscale Profile", err.Error())
}

// Configure prepares a Anyscale API client for data sources and resources.
func (p *AnyscaleProvider) Configure(ctx context.Context, req provider.ConfigureRequest, resp *provider.ConfigureResponse) {
	var config AnyscaleProviderModel

	resp.Diagnostics.Append(req.Config.Get(ctx, &config)...)

	if resp.Diagnostics.HasError() {
		return
	}

	// A value that is not known until apply must not fall through to the
	// environment or the default host: the provider would silently talk to a
	// different control plane (or fail with a misleading "missing token").
	if config.ApiUrl.IsUnknown() {
		resp.Diagnostics.AddAttributeError(
			path.Root("api_url"),
			"Unknown Anyscale API URL",
			"The provider cannot be configured because `api_url` is not known until apply. "+
				"Set it to a value known at plan time, or leave it out and set the ANYSCALE_API_URL environment variable instead.",
		)
	}
	if config.Token.IsUnknown() {
		resp.Diagnostics.AddAttributeError(
			path.Root("token"),
			"Unknown Anyscale API Token",
			"The provider cannot be configured because `token` is not known until apply. "+
				"Set it to a value known at plan time, or leave it out and set the ANYSCALE_CLI_TOKEN environment variable "+
				"(or run `anyscale login`) instead.",
		)
	}
	if config.Profile.IsUnknown() {
		resp.Diagnostics.AddAttributeError(
			path.Root("profile"),
			"Unknown Anyscale Profile",
			"The provider cannot be configured because `profile` is not known until apply. "+
				"Set it to a profile name known at plan time, or leave it out and set the ANYSCALE_PROFILE environment variable instead.",
		)
	}
	if resp.Diagnostics.HasError() {
		return
	}

	// One resolution supplies the token and the host: `token`, a profile, or the
	// legacy sources (ANYSCALE_CLI_TOKEN, then credentials.json). A profile
	// supplies the host too, so a host setting that disagrees with it is an
	// error, not a token sent to another control plane.
	resolution, err := resolveCredentials(ctx, config.Token.ValueString(), config.Profile.ValueString(), config.ApiUrl.ValueString())
	if err != nil {
		var conflict *tokenProfileConflictError
		var profileErr *profileResolutionError
		switch {
		case errors.As(err, &conflict):
			resp.Diagnostics.AddAttributeError(path.Root("token"), "Conflicting Anyscale Credentials", err.Error())
		case errors.As(err, &profileErr):
			// An explicit selection's failure belongs on `profile`; the implicit
			// profile's belongs on `token`, where a reader looks when no token was
			// given.
			addProfileError(&resp.Diagnostics, profileErrorPath(profileErr.explicit), err)
		default:
			addMissingCredentialsError(&resp.Diagnostics, err)
		}
		return
	}

	// Log which source won, never the token itself: a run that authenticates as
	// an unexpected identity is otherwise impossible to explain from TF_LOG=debug.
	// The host is logged only when it is a fixed string in this package — the
	// default. Anything else is a configured value, a URL can even carry a
	// password (`https://user:password@host`), and a debug log outlives its
	// source. api_url_source names the setting either way.
	apiURLLog := "<configured host>"
	if resolution.APIURLSource == "default" {
		apiURLLog = resolution.APIURL
	}
	tflog.Debug(ctx, "resolved Anyscale API credentials", map[string]any{
		"token_source":   resolution.TokenSource,
		"api_url":        apiURLLog,
		"api_url_source": resolution.APIURLSource,
	})

	// Delegate to NewClientWithToken rather than a third hand-rolled Client
	// literal, so its HTTPClient construction (no blanket Timeout - DoRequest
	// applies a default per-call deadline via context instead) has one
	// definition, not three.
	client := NewClientWithToken(resolution.APIURL, resolution.Token)
	// Core tells us its own version here; the constructor's default has none.
	client.userAgent = buildUserAgent(p.version, req.TerraformVersion)
	client.azureControlPlaneHost = azureControlPlaneHost(resolution.APIURL)
	if p.azureOverride != nil {
		client.azureControlPlaneHost = ""
		if *p.azureOverride {
			client.azureControlPlaneHost = "test-azure-override"
		}
	}

	// Make the client available to resources, data sources, and ephemeral resources
	resp.DataSourceData = client
	resp.ResourceData = client
	resp.EphemeralResourceData = client
}

// Resources defines the resources implemented in the provider.
func (p *AnyscaleProvider) Resources(ctx context.Context) []func() resource.Resource {
	return []func() resource.Resource{
		NewComputeConfigResource,
		NewCloudResourceResource,
		NewCloudResource,
		// anyscale_cloud_access is authoritative from the first apply: Create,
		// Update and Delete manage real cloud access, and any member not declared
		// is revoked. ModifyPlan discloses that revoke on create by naming who
		// would lose access, since Read has never shown them any other way. See
		// docs/decisions/rbac-surface-consolidation/README.md for the design.
		NewCloudAccessResource,
		NewCloudIAMMappingResource,
		NewProjectResource,
		NewOrganizationInvitationResource,
		NewOrganizationUserResource,
		NewOrganizationUserRoleResource,
		NewOrganizationDefaultCloudResource,
		NewContainerImageBuildResource,
		NewContainerImageRegistryResource,
		NewServiceResource,
		NewSchedulerConfigResource,
		NewSystemClusterResource,
		NewIAMUserGroupResource,
		NewWarmPoolResource,
		NewIAMUserGroupMembersResource,
		NewIAMRoleGrantResource,
		NewIAMRoleBindingResource,
		NewRuntimeEnvPackageResource,
	}
}

// EphemeralResources defines the ephemeral resources implemented in the provider. This is the
// provider's first use of the primitive - see ephemeral_service_credentials.go's doc comment for
// the pattern.
func (p *AnyscaleProvider) EphemeralResources(ctx context.Context) []func() ephemeral.EphemeralResource {
	return []func() ephemeral.EphemeralResource{
		NewServiceCredentialsEphemeralResource,
	}
}

// DataSources defines the data sources implemented in the provider.
func (p *AnyscaleProvider) DataSources(ctx context.Context) []func() datasource.DataSource {
	return []func() datasource.DataSource{
		NewCloudDataSource,
		NewCloudIAMMappingDataSource,
		NewCloudsDataSource,
		NewComputeConfigDataSource,
		NewContainerImageDataSource,
		NewContainerImagesDataSource,
		NewOrganizationDataSource,
		NewOrganizationUserDataSource,
		NewOrganizationUsersDataSource,
		NewProjectDataSource,
		NewProjectsDataSource,
		NewSchedulerConfigDataSource,
		NewServiceDataSource,
		NewServicesDataSource,
		NewSystemClusterDataSource,
		NewUserDataSource,
		NewIAMUserGroupDataSource,
		NewIAMUserGroupsDataSource,
		NewIAMRoleDataSource,
		NewIAMRoleBindingDataSource,
	}
}

// resolveAPIURL returns the API URL and where it came from: the provider's api_url
// argument, else the first non-empty of ANYSCALE_API_URL, ANYSCALE_API_HOST and
// ANYSCALE_HOST, else the default. ANYSCALE_HOST is the variable the Anyscale CLI reads;
// the other two are provider-specific aliases.
func resolveAPIURL(configured string) (apiURL, source string) {
	if configured != "" {
		return configured, "provider configuration"
	}
	for _, envVar := range []string{"ANYSCALE_API_URL", "ANYSCALE_API_HOST", "ANYSCALE_HOST"} {
		if envURL := os.Getenv(envVar); envURL != "" {
			return envURL, envVar
		}
	}
	return "https://console.anyscale.com", "default"
}
