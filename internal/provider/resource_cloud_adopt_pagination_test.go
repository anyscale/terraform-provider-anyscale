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

	"github.com/hashicorp/terraform-plugin-framework-timeouts/resource/timeouts"
	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

// runCloudResourceCreate drives CloudResource's real Create() method end-to-end
// against a plan model, the same pattern as runProjectResourceCreate in
// resource_project_test.go.
func runCloudResourceCreate(t *testing.T, r *CloudResource, plan CloudResourceModel) (CloudResourceModel, diag.Diagnostics) {
	t.Helper()
	ctx := context.Background()

	var schemaResp resource.SchemaResponse
	r.Schema(ctx, resource.SchemaRequest{}, &schemaResp)
	if schemaResp.Diagnostics.HasError() {
		t.Fatalf("failed to build schema: %v", schemaResp.Diagnostics)
	}

	tfPlan := tfsdk.Plan{Schema: schemaResp.Schema}
	planDiags := tfPlan.Set(ctx, &plan)
	if planDiags.HasError() {
		t.Fatalf("failed to build plan fixture: %v", planDiags)
	}

	createResp := &resource.CreateResponse{
		State: tfsdk.State(tfPlan),
	}
	r.Create(ctx, resource.CreateRequest{Plan: tfPlan}, createResp)

	if createResp.Diagnostics.HasError() {
		return CloudResourceModel{}, createResp.Diagnostics
	}

	var result CloudResourceModel
	getDiags := createResp.State.Get(ctx, &result)
	if getDiags.HasError() {
		t.Fatalf("failed to decode result state: %v", getDiags)
	}
	return result, createResp.Diagnostics
}

// TestFindCloudByName_ExactMatchOnPageTwo is the regression proof for the
// page-1-only pagination bug: the old findCloudByName made a single
// unpaginated GET /api/v2/clouds call, so a name collision that only existed
// on page 2+ was invisible - Create() would report "not found" and create a
// genuine duplicate cloud. This engineers page 1 to contain only a decoy and
// puts the real exact match on page 2.
func TestFindCloudByName_ExactMatchOnPageTwo(t *testing.T) {
	const searchName = "tfacc-adopt-cloud"
	requestCount := 0

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requestCount++
		w.Header().Set("Content-Type", "application/json")

		if requestCount == 1 {
			resp := CloudsListResponse{Results: []CloudResult{
				{ID: "cld_decoy", Name: "tfacc-adopt-cloud-old", CreatedAt: "2024-01-01T00:00:00Z"},
			}}
			next := "page-2-token"
			resp.Metadata.NextPagingToken = &next
			_ = json.NewEncoder(w).Encode(resp)
			return
		}

		// Page 2: the real exact match. NextPagingToken stays nil -> loop terminates.
		resp := CloudsListResponse{Results: []CloudResult{
			{ID: "cld_exact", Name: searchName, CreatedAt: "2024-01-02T00:00:00Z"},
		}}
		_ = json.NewEncoder(w).Encode(resp)
	}))
	defer server.Close()

	r := &CloudResource{client: NewClientWithToken(server.URL, "test-token")}

	id, err := findCloudIDByName(context.Background(), r.client, searchName)
	if err != nil {
		t.Fatalf("findCloudByName returned error: %v - exact match on page 2 was not found", err)
	}
	if id != "cld_exact" {
		t.Errorf("got id %q, want %q", id, "cld_exact")
	}
	if requestCount != 2 {
		t.Fatalf("expected exactly 2 requests (one per page), got %d", requestCount)
	}
}

// TestFindCloudByName_NoMatchReturnsEmptyNilError confirms the 0-match
// baseline is unchanged: Create()'s adopt check must keep falling through to
// a fresh create when no cloud has this name.
func TestFindCloudByName_NoMatchReturnsEmptyNilError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprint(w, `{"results": [], "metadata": {"total": 0, "next_paging_token": null}}`)
	}))
	defer server.Close()

	r := &CloudResource{client: NewClientWithToken(server.URL, "test-token")}
	id, err := findCloudIDByName(context.Background(), r.client, "no-such-cloud")
	if err != nil {
		t.Fatalf("expected nil error on no match, got %v", err)
	}
	if id != "" {
		t.Errorf("expected empty id on no match, got %q", id)
	}
}

// TestFindCloudByName_ExactlyOneMatchReturnsID confirms the 1-match baseline
// is unchanged: Create()'s adopt path must keep attaching to the sole match.
func TestFindCloudByName_ExactlyOneMatchReturnsID(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		resp := CloudsListResponse{Results: []CloudResult{
			{ID: "cld_only", Name: "tfacc-single-cloud", CreatedAt: "2024-01-01T00:00:00Z"},
			{ID: "cld_other", Name: "some-other-cloud", CreatedAt: "2024-01-01T00:00:00Z"},
		}}
		_ = json.NewEncoder(w).Encode(resp)
	}))
	defer server.Close()

	r := &CloudResource{client: NewClientWithToken(server.URL, "test-token")}
	id, err := findCloudIDByName(context.Background(), r.client, "tfacc-single-cloud")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if id != "cld_only" {
		t.Errorf("got %q, want %q", id, "cld_only")
	}
}

// TestCloudResourceCreate_LoneDeletingCloudIsNotAdopted: a DELETING cloud still holds its name
// (only DELETED frees it), so a lone one is the shape a by-name lookup can really meet. Create must
// not adopt it, falls through to POST, and surfaces the backend's 409 for the taken name.
func TestCloudResourceCreate_LoneDeletingCloudIsNotAdopted(t *testing.T) {
	const name = "tfacc-deleting-holds-name"

	postCreateCalled := false
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v2/clouds/":
			w.Header().Set("Content-Type", "application/json")
			resp := CloudsListResponse{Results: []CloudResult{
				{ID: "cld_deleting", Name: name, State: "DELETING", CreatedAt: "2024-01-01T00:00:00Z"},
			}}
			_ = json.NewEncoder(w).Encode(resp)
		case r.Method == http.MethodPost && r.URL.Path == "/api/v2/clouds/":
			postCreateCalled = true
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusConflict)
			_, _ = fmt.Fprintf(w, `{"error": {"detail": "Cloud with name %s already exists"}}`, name)
		default:
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()

	client := NewClientWithToken(server.URL, "test-token")
	client.SetRetrySleep(func(context.Context, time.Duration) error { return nil })
	r := &CloudResource{client: client}
	plan := CloudResourceModel{
		Name:             types.StringValue(name),
		AWSConfig:        types.ObjectNull(awsConfigAttrTypes()),
		GCPConfig:        types.ObjectNull(gcpConfigAttrTypes()),
		AzureConfig:      types.ObjectNull(azureConfigAttrTypes()),
		KubernetesConfig: types.ObjectNull(kubernetesConfigAttrTypes()),
		ObjectStorage:    types.ObjectNull(objectStorageAttrTypes()),
		FileStorage:      types.ObjectNull(fileStorageAttrTypes()),
		Timeouts:         timeouts.Value{Object: types.ObjectNull(map[string]attr.Type{"create": types.StringType, "delete": types.StringType})},
	}

	state, diags := runCloudResourceCreate(t, r, plan)

	if !diags.HasError() {
		t.Fatal("expected the backend's 409 to surface, got no error")
	}
	if !postCreateCalled {
		t.Error("Create must POST: a DELETING cloud is not adopted")
	}
	if got := fmt.Sprint(diags); !strings.Contains(got, "already exists") {
		t.Errorf("diagnostic should carry the backend's 409 detail, got: %v", diags)
	}
	if state.ID.ValueString() == "cld_deleting" {
		t.Error("Create adopted the DELETING cloud")
	}
}

// TestCloudResourceCreate_AdoptLookupFailureFailsClosed: a failed by-name lookup stops Create
// with an error and no POST.
func TestCloudResourceCreate_AdoptLookupFailureFailsClosed(t *testing.T) {
	const name = "tfacc-adopt-list-fails"
	postCreateCalled := false

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v2/clouds/":
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = fmt.Fprint(w, `{"error": {"detail": "list clouds is down"}}`)
		case r.Method == http.MethodPost && r.URL.Path == "/api/v2/clouds/":
			postCreateCalled = true
			w.WriteHeader(http.StatusCreated)
			_, _ = fmt.Fprintf(w, `{"result": {"id": "cld_new", "name": %q}}`, name)
		default:
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()

	client := NewClientWithToken(server.URL, "test-token")
	client.SetRetrySleep(func(context.Context, time.Duration) error { return nil })
	r := &CloudResource{client: client}
	plan := CloudResourceModel{
		Name:             types.StringValue(name),
		AWSConfig:        types.ObjectNull(awsConfigAttrTypes()),
		GCPConfig:        types.ObjectNull(gcpConfigAttrTypes()),
		AzureConfig:      types.ObjectNull(azureConfigAttrTypes()),
		KubernetesConfig: types.ObjectNull(kubernetesConfigAttrTypes()),
		ObjectStorage:    types.ObjectNull(objectStorageAttrTypes()),
		FileStorage:      types.ObjectNull(fileStorageAttrTypes()),
		Timeouts:         timeouts.Value{Object: types.ObjectNull(map[string]attr.Type{"create": types.StringType, "delete": types.StringType})},
	}

	_, diags := runCloudResourceCreate(t, r, plan)

	if !diags.HasError() {
		t.Fatal("expected an error when the existing-cloud lookup fails, got none")
	}
	if got := fmt.Sprint(diags); !strings.Contains(got, "list clouds is down") || !strings.Contains(got, name) {
		t.Errorf("diagnostic should name the cloud and the list failure, got: %v", diags)
	}
	if postCreateCalled {
		t.Error("Create must not POST a new cloud when it could not check for an existing one")
	}
}
