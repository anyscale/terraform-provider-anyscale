package provider

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
)

// runCloudResourceDelete drives CloudResourceResource's real Delete() against
// a state holding only id and is_default=false - the stale-is_default case
// where Delete reaches the API instead of short-circuiting.
func runCloudResourceDelete(t *testing.T, serverURL, id string) diag.Diagnostics {
	t.Helper()
	ctx := context.Background()
	r := &CloudResourceResource{client: NewClientWithToken(serverURL, "test-token")}

	var schemaResp resource.SchemaResponse
	r.Schema(ctx, resource.SchemaRequest{}, &schemaResp)
	if schemaResp.Diagnostics.HasError() {
		t.Fatalf("failed to build schema: %v", schemaResp.Diagnostics)
	}

	tfState := tfsdk.State{
		Schema: schemaResp.Schema,
		Raw:    tftypes.NewValue(schemaResp.Schema.Type().TerraformType(ctx), nil),
	}
	diags := tfState.SetAttribute(ctx, path.Root("id"), id)
	diags.Append(tfState.SetAttribute(ctx, path.Root("is_default"), false)...)
	if diags.HasError() {
		t.Fatalf("failed to build state fixture: %v", diags)
	}

	deleteResp := &resource.DeleteResponse{State: tfState}
	r.Delete(ctx, resource.DeleteRequest{State: tfState}, deleteResp)
	return deleteResp.Diagnostics
}

// newRemoveResourceServer answers DELETE remove_resource with status/body and
// counts the calls, so a passing no-op case is proven to have reached the API.
func newRemoveResourceServer(t *testing.T, cloudID string, status int, body string, calls *atomic.Int32) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodDelete || r.URL.Path != "/api/v2/clouds/"+cloudID+"/remove_resource" {
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		calls.Add(1)
		w.WriteHeader(status)
		_, _ = fmt.Fprint(w, body)
	}))
	t.Cleanup(server.Close)
	return server
}

// The backend refuses to remove a cloud's primary resource with a 400
// (clouds_resource.py remove_resource). That is reached when is_default in
// state is stale (e.g. destroy -refresh=false), so Delete must take the same
// path as the is_default branch: tear down the cloud's load balancers, then
// leave the resource to be deleted with its cloud - not fail destroy.
func TestCloudResourceDelete_PrimaryResource400TakesPrimaryPath(t *testing.T) {
	const cloudID = "cld_primary400"
	var removeCalls, listCalls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodDelete && r.URL.Path == "/api/v2/clouds/"+cloudID+"/remove_resource":
			removeCalls.Add(1)
			w.WriteHeader(http.StatusBadRequest)
			_, _ = fmt.Fprint(w, `{"error": {"detail": "Cloud resource main is the primary resource and cannot be removed without deleting the cloud."}}`)
		case r.Method == http.MethodGet && r.URL.Path == "/api/v2/clouds/"+cloudID+"/resources":
			// No resources: the teardown has nothing to do and returns without a PUT.
			listCalls.Add(1)
			_, _ = fmt.Fprint(w, `{"results": [], "metadata": {"next_paging_token": null}}`)
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(server.Close)

	diags := runCloudResourceDelete(t, server.URL, cloudID+":main")
	if diags.HasError() {
		t.Fatalf("Delete returned errors for the primary-resource 400: %v", diags)
	}
	if got := removeCalls.Load(); got != 1 {
		t.Fatalf("remove_resource calls = %d, want 1 (the stale-is_default path must reach the API)", got)
	}
	if got := listCalls.Load(); got == 0 {
		t.Fatal("the primary-resource 400 did not reach the load balancer teardown")
	}
}

// Positive control for the case above: any other 400 is a real failure.
func TestCloudResourceDelete_Other400Errors(t *testing.T) {
	const cloudID = "cld_other400"
	var calls atomic.Int32
	server := newRemoveResourceServer(t, cloudID, http.StatusBadRequest,
		`{"error": {"detail": "Cloud resource main is still in use by 2 clusters."}}`, &calls)

	diags := runCloudResourceDelete(t, server.URL, cloudID+":main")
	if !diags.HasError() {
		t.Fatal("Delete returned no error for a non-primary 400, want an API error")
	}
	if got := diags.Errors()[0].Detail(); !strings.Contains(got, "(HTTP 400)") {
		t.Fatalf("error detail = %q, want it to carry the 400", got)
	}
}

// A 429 while polling must back off and retry, never be parsed as a cloud.
// The 429 body here is plain text, as rate limiters commonly send; before the
// fix 429 was an accepted status, so this body reached json.Unmarshal and the
// wait failed with "failed to parse cloud response". DoRequest retries a 429
// itself, so the mock returns 429 for all of DoRequest's attempts: only then
// does the 429 reach waitForCloudReady's own backoff. Takes one initial
// backoff interval (5s) to run; DoRequest's waits are skipped.
func TestWaitForCloudReady_RetriesOn429(t *testing.T) {
	const cloudID = "cld_ratelimited"
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) <= maxReadAttempts {
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = fmt.Fprint(w, "Too Many Requests")
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = fmt.Fprintf(w, `{"result": {"id": %q, "status": "ready", "state": "ACTIVE"}}`, cloudID)
	}))
	t.Cleanup(server.Close)

	client := NewClientWithToken(server.URL, "test-token")
	client.sleep = func(ctx context.Context, _ time.Duration) error { return ctx.Err() }
	if err := waitForCloudReady(context.Background(), client, cloudID, time.Minute); err != nil {
		t.Fatalf("waitForCloudReady returned %v, want nil after a rate-limited poll then ready", err)
	}
	if got, want := calls.Load(), int32(maxReadAttempts+1); got != want {
		t.Fatalf("GET calls = %d, want %d (%d attempts answered 429, then ready)", got, want, maxReadAttempts)
	}
}

// TestCloudResourceDelete_404ConfirmsAgainstList proves a 404 from remove_resource is confirmed
// against the cloud's resource list before Delete reports success. The endpoint also 404s with
// "Cloud X has no primary resource." after it has found the named resource (clouds_resource.py
// remove_resource), so a bare 404 can leave the resource in place.
func TestCloudResourceDelete_404ConfirmsAgainstList(t *testing.T) {
	const cloudID = "cld_delete404"
	const listed = `{"results": [{"name": "secondary", "cloud_resource_id": "cldrsrc_x"}], "metadata": {}}`
	const notListed = `{"results": [{"name": "main", "cloud_resource_id": "cldrsrc_main"}], "metadata": {}}`
	const noPrimary = `{"error": {"detail": "Cloud cld_delete404 has no primary resource."}}`

	tests := []struct {
		name        string
		deleteBody  string
		listStatus  int
		listBody    string
		wantSummary string // "" means Delete must succeed
		wantWarning string // a warning summary a successful Delete must carry
	}{
		{
			name:        "still listed after a 404 is an error",
			deleteBody:  noPrimary,
			listStatus:  http.StatusOK,
			listBody:    listed,
			wantSummary: "Cloud Resource Was Not Deleted",
		},
		{
			name:       "absent from the list after a 404 is deleted",
			deleteBody: `{"error": {"detail": "Cloud resource secondary does not exist in cloud cld_delete404."}}`,
			listStatus: http.StatusOK,
			listBody:   notListed,
		},
		{
			name:       "cloud gone after a 404 is deleted",
			deleteBody: `{"error": {"detail": "Cloud not found."}}`,
			listStatus: http.StatusNotFound,
			listBody:   `{"error": {"detail": "Cloud not found."}}`,
		},
		{
			// The API answers 403 for a deleted cloud, so the lookup's 403 means gone, with a warning.
			name:        "a 403 lookup after a 404 is deleted with a warning",
			deleteBody:  `{"error": {"detail": "Cloud not found."}}`,
			listStatus:  http.StatusForbidden,
			listBody:    `{"error": {"detail": "Permission denied"}}`,
			wantWarning: "Cloud Resource Treated As Deleted",
		},
		{
			name:        "a failed confirmation lookup is an error",
			deleteBody:  noPrimary,
			listStatus:  http.StatusBadRequest,
			listBody:    `{"error": {"detail": "Invalid cloud."}}`,
			wantSummary: "Could Not Confirm Cloud Resource Deletion",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var deletes, lists atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.Method == http.MethodDelete && r.URL.Path == "/api/v2/clouds/"+cloudID+"/remove_resource":
					deletes.Add(1)
					w.WriteHeader(http.StatusNotFound)
					_, _ = fmt.Fprint(w, tt.deleteBody)
				case r.Method == http.MethodGet && r.URL.Path == "/api/v2/clouds/"+cloudID+"/resources":
					lists.Add(1)
					w.WriteHeader(tt.listStatus)
					_, _ = fmt.Fprint(w, tt.listBody)
				default:
					t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
					w.WriteHeader(http.StatusTeapot)
				}
			}))
			t.Cleanup(server.Close)

			diags := runCloudResourceDelete(t, server.URL, cloudID+":secondary")

			if tt.wantSummary == "" {
				if diags.HasError() {
					t.Fatalf("Delete returned errors, want success: %v", diags)
				}
				if got := diagsWarningSummaries(diags); tt.wantWarning != "" && !slices.Contains(got, tt.wantWarning) {
					t.Fatalf("warnings = %v, want %q", got, tt.wantWarning)
				} else if tt.wantWarning == "" && len(got) != 0 {
					t.Fatalf("warnings = %v, want none (a 404 stays silent)", got)
				}
			} else {
				if !diags.HasError() || diags.Errors()[0].Summary() != tt.wantSummary {
					t.Fatalf("diagnostics = %v, want an error %q", diags, tt.wantSummary)
				}
				if tt.wantSummary == "Cloud Resource Was Not Deleted" && !strings.Contains(diags.Errors()[0].Detail(), "has no primary resource") {
					t.Errorf("detail = %q, want it to carry the backend's 404 detail", diags.Errors()[0].Detail())
				}
			}
			if deletes.Load() != 1 || lists.Load() != 1 {
				t.Errorf("deletes = %d, lists = %d, want exactly one of each", deletes.Load(), lists.Load())
			}
		})
	}
}

// VERIFICATION_FAILED is the backend's terminal failure state (CloudState); the
// payload carries it with status "ready". The wait used to look only for
// "failed"/"FAILED", so a cloud in this state was polled until the create
// timeout. The context deadline below stands in for that timeout: the wait must
// return the failure after the first poll, not the deadline error.
//
// Mutation check: dropping the VERIFICATION_FAILED comparison in
// waitForCloudReady makes this return context.DeadlineExceeded (or hang to the
// deadline) and fail.
func TestWaitForCloudReady_VerificationFailedIsTerminal(t *testing.T) {
	const cloudID = "cld_verifyfail"
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusOK)
		_, _ = fmt.Fprintf(w, `{"result": {"id": %q, "status": "ready", "state": "VERIFICATION_FAILED"}}`, cloudID)
	}))
	t.Cleanup(server.Close)

	client := NewClientWithToken(server.URL, "test-token")
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	err := waitForCloudReady(ctx, client, cloudID, time.Minute)
	if err == nil || !strings.Contains(err.Error(), "VERIFICATION_FAILED") {
		t.Fatalf("waitForCloudReady = %v, want a failure naming VERIFICATION_FAILED", err)
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("GET calls = %d, want 1 (terminal state must not be polled again)", got)
	}
}
