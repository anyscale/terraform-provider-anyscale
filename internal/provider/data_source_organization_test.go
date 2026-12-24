package provider

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

// TestFetchCurrentOrganization_HappyPath covers the zero-argument read: it
// maps all four attributes from organizations[0].
func TestFetchCurrentOrganization_HappyPath(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = fmt.Fprint(w, `{
			"result": {
				"organizations": [
					{"id": "org_abc", "name": "Acme Corp", "public_identifier": "acme-corp", "default_cloud_id": "cld_123"}
				]
			}
		}`)
	}))
	defer server.Close()

	org, err := fetchCurrentOrganization(context.Background(), NewClientWithToken(server.URL, "test-token"))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if org.ID.ValueString() != "org_abc" {
		t.Errorf("ID = %q, want %q", org.ID.ValueString(), "org_abc")
	}
	if org.Name.ValueString() != "Acme Corp" {
		t.Errorf("Name = %q, want %q", org.Name.ValueString(), "Acme Corp")
	}
	if org.PublicIdentifier.ValueString() != "acme-corp" {
		t.Errorf("PublicIdentifier = %q, want %q", org.PublicIdentifier.ValueString(), "acme-corp")
	}
	if org.DefaultCloudID.ValueString() != "cld_123" {
		t.Errorf("DefaultCloudID = %q, want %q", org.DefaultCloudID.ValueString(), "cld_123")
	}
}

// TestFetchCurrentOrganization_NullDefaultCloudID is the mutation-proof null
// test: when userinfo omits default_cloud_id, state must hold
// types.StringNull(), never types.StringValue(""). Asserting only
// ValueString() == "" would pass for either representation, so this asserts
// IsNull() and non-equality to StringValue("") explicitly - flipping the
// implementation to StringValue(*ptr) with a "" zero-value fallback must
// fail this test.
func TestFetchCurrentOrganization_NullDefaultCloudID(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = fmt.Fprint(w, `{
			"result": {
				"organizations": [
					{"id": "org_abc", "name": "Acme Corp", "public_identifier": "acme-corp"}
				]
			}
		}`)
	}))
	defer server.Close()

	org, err := fetchCurrentOrganization(context.Background(), NewClientWithToken(server.URL, "test-token"))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !org.DefaultCloudID.IsNull() {
		t.Errorf("DefaultCloudID.IsNull() = false, want true (ValueString() = %q) - omitted default_cloud_id must map to types.StringNull(), not types.StringValue(\"\")", org.DefaultCloudID.ValueString())
	}
	if org.DefaultCloudID.Equal(types.StringValue("")) {
		t.Error("DefaultCloudID must not equal types.StringValue(\"\") when the API omits the field")
	}
}

// TestFetchCurrentOrganization_EmptyOrganizations covers an empty
// organizations array: a defensive anomaly, not a panic.
func TestFetchCurrentOrganization_EmptyOrganizations(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = fmt.Fprint(w, `{"result": {"organizations": []}}`)
	}))
	defer server.Close()

	_, err := fetchCurrentOrganization(context.Background(), NewClientWithToken(server.URL, "test-token"))
	if err == nil {
		t.Fatal("expected an error for empty organizations, got nil")
	}
	if !strings.Contains(err.Error(), "userinfo returned no organization for the authenticated token") {
		t.Errorf("error = %q, want it to contain the contract's exact anomaly message", err.Error())
	}
}

// organizationReadMock serves the two endpoints the data source reads:
// userinfo for the organization identity, and the release state.
type organizationReadMock struct {
	*httptest.Server
	releaseState  string
	releaseStatus int
	releaseDelay  time.Duration
}

func newOrganizationReadMock(t *testing.T, releaseState string, releaseStatus int) *organizationReadMock {
	t.Helper()
	m := &organizationReadMock{releaseState: releaseState, releaseStatus: releaseStatus}
	m.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v2/userinfo", "/api/v2/userinfo/":
			w.WriteHeader(http.StatusOK)
			_, _ = fmt.Fprint(w, `{"result":{"organizations":[{"id":"org_mock000000000000000000000","name":"Mock Org","public_identifier":"mock-org","default_cloud_id":"cld_mock000000000000000000000"}]}}`)
		case "/api/v2/iam_migration/release_state":
			if m.releaseDelay > 0 {
				select {
				case <-r.Context().Done():
					return
				case <-time.After(m.releaseDelay):
				}
			}
			if m.releaseStatus != 0 {
				w.WriteHeader(m.releaseStatus)
				_, _ = fmt.Fprint(w, `{"error":{"detail":"release state unavailable"}}`)
				return
			}
			w.WriteHeader(http.StatusOK)
			_ = json.NewEncoder(w).Encode(map[string]any{"result": map[string]any{
				"state": m.releaseState, "created_on_role_bindings": false,
			}})
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(m.Close)
	return m
}

// runOrganizationDataSourceRead drives OrganizationDataSource's real Read()
// method end to end, same construction pattern as
// runUserDataSourceRead in data_source_user_test.go.
func runOrganizationDataSourceRead(t *testing.T, client *Client) (OrganizationDataSourceModel, diag.Diagnostics) {
	t.Helper()
	ctx := context.Background()
	d := &OrganizationDataSource{client: client}

	var schemaResp datasource.SchemaResponse
	d.Schema(ctx, datasource.SchemaRequest{}, &schemaResp)
	if schemaResp.Diagnostics.HasError() {
		t.Fatalf("failed to build schema: %v", schemaResp.Diagnostics)
	}

	model := OrganizationDataSourceModel{
		ID:               types.StringNull(),
		Name:             types.StringNull(),
		PublicIdentifier: types.StringNull(),
		DefaultCloudID:   types.StringNull(),
		UsesRoleBindings: types.BoolNull(),
	}
	state := tfsdk.State{Schema: schemaResp.Schema}
	if diags := state.Set(ctx, &model); diags.HasError() {
		t.Fatalf("failed to build config fixture: %v", diags)
	}
	config := tfsdk.Config(state)

	readResp := &datasource.ReadResponse{State: tfsdk.State(config)}
	d.Read(ctx, datasource.ReadRequest{Config: config}, readResp)
	if readResp.Diagnostics.HasError() {
		return OrganizationDataSourceModel{}, readResp.Diagnostics
	}

	var result OrganizationDataSourceModel
	if diags := readResp.State.Get(ctx, &result); diags.HasError() {
		t.Fatalf("failed to decode result state: %v", diags)
	}
	return result, readResp.Diagnostics
}

const (
	mockOrgID               = "org_mock000000000000000000000"
	mockOrgName             = "Mock Org"
	mockOrgPublicIdentifier = "mock-org"
	mockOrgDefaultCloudID   = "cld_mock000000000000000000000"
	mockOrgWarningSummary   = "Organization Conversion Status Could Not Be Read"
)

// A readable release state maps migrated to true and legacy or migrating to
// false. A conversion in progress or stopped partway keeps reporting legacy
// or migrating until the final step, so it reads false too. An Azure control
// plane never converts, so its release state is legacy and reads false.
func TestOrganizationDataSourceRead_UsesRoleBindings(t *testing.T) {
	cases := []struct {
		name  string
		state string
		azure bool
		want  bool
	}{
		{name: "converted reports true", state: "migrated", want: true},
		{name: "not converted reports false", state: "legacy", want: false},
		{name: "migration offered reports false", state: "migrating", want: false},
		{name: "conversion in progress or stopped reports false", state: "legacy", want: false},
		{name: "azure control plane reports false", state: "legacy", azure: true, want: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m := newOrganizationReadMock(t, tc.state, 0)
			client := NewClientWithToken(m.URL, "test-token")
			if tc.azure {
				client.azureControlPlaneHost = "console.azure.anyscale.com"
			}
			result, diags := runOrganizationDataSourceRead(t, client)
			if diags.HasError() {
				t.Fatalf("unexpected error: %v", diags)
			}
			if n := diags.WarningsCount(); n != 0 {
				t.Errorf("warnings = %d, want 0: %v", n, diags.Warnings())
			}
			if result.UsesRoleBindings.IsNull() || result.UsesRoleBindings.IsUnknown() {
				t.Fatalf("uses_role_bindings = %v, want %v", result.UsesRoleBindings, tc.want)
			}
			if got := result.UsesRoleBindings.ValueBool(); got != tc.want {
				t.Errorf("uses_role_bindings = %v, want %v", got, tc.want)
			}
		})
	}
}

// When the release state cannot be read or is not recognized, the attribute
// is null with one warning and the rest of the data source still works. The
// null assertions are the mutation proof against treating unknown as false.
func TestOrganizationDataSourceRead_NullWhenStateUnreadable(t *testing.T) {
	cases := []struct {
		name           string
		state          string
		status         int
		timeout        bool
		wantDetailText string
	}{
		{name: "unrecognized state", state: "something_new", wantDetailText: `unexpected release state "something_new"`},
		{name: "forbidden", status: http.StatusForbidden, wantDetailText: "403"},
		{name: "not found", status: http.StatusNotFound, wantDetailText: "404"},
		{name: "server error", status: http.StatusInternalServerError, wantDetailText: "500"},
		{name: "timeout", timeout: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m := newOrganizationReadMock(t, tc.state, tc.status)
			client := NewClientWithToken(m.URL, "test-token")
			if tc.timeout {
				m.releaseDelay = time.Second
				client.attemptTimeout = 20 * time.Millisecond
				client.sleep = func(context.Context, time.Duration) error { return nil }
			}
			result, diags := runOrganizationDataSourceRead(t, client)
			if diags.HasError() {
				t.Fatalf("unexpected error (the read must still succeed): %v", diags.Errors())
			}
			if !result.UsesRoleBindings.IsNull() {
				t.Fatalf("uses_role_bindings = %v, want null", result.UsesRoleBindings)
			}
			if result.UsesRoleBindings.Equal(types.BoolValue(false)) {
				t.Errorf("uses_role_bindings must not equal false: %v", result.UsesRoleBindings)
			}
			if result.ID.ValueString() != mockOrgID || result.Name.ValueString() != mockOrgName ||
				result.PublicIdentifier.ValueString() != mockOrgPublicIdentifier ||
				result.DefaultCloudID.ValueString() != mockOrgDefaultCloudID {
				t.Errorf("identity lost on failed state read: id=%q name=%q public_identifier=%q default_cloud_id=%q",
					result.ID.ValueString(), result.Name.ValueString(),
					result.PublicIdentifier.ValueString(), result.DefaultCloudID.ValueString())
			}
			warnings := diags.Warnings()
			if len(warnings) != 1 {
				t.Fatalf("warnings = %d, want 1: %v", len(warnings), warnings)
			}
			if warnings[0].Summary() != mockOrgWarningSummary {
				t.Errorf("warning summary = %q, want %q", warnings[0].Summary(), mockOrgWarningSummary)
			}
			if !strings.Contains(warnings[0].Detail(), "uses_role_bindings is null") {
				t.Errorf("warning detail = %q, want it to say uses_role_bindings is null", warnings[0].Detail())
			}
			if tc.wantDetailText != "" && !strings.Contains(warnings[0].Detail(), tc.wantDetailText) {
				t.Errorf("warning detail = %q, want it to contain %q", warnings[0].Detail(), tc.wantDetailText)
			}
		})
	}
}
