package provider

// The role-bindings routes' resource check,
// require_resource_manage_iam_permission in the backend's
// role_bindings_service.py, changed: a
// scope that never existed, was deleted or belongs to another organization
// answers 404 "<Type> with ID <id> not found." where it used to answer 403
// "You do not manage IAM on <type> '<id>'." As of 2026-11-30 production still
// runs the old shape (Gate 1, real API, converted org: 403 observed live); the
// 404 shape here is SOURCE-DERIVED from the backend's
// role_bindings_service.py, not observed live. The backend emits at least two detail
// shapes ("Project with ID x not found." and "Project 'x' not found."); the
// contract under test triggers on the STATUS with the feature enabled and
// runs the same scope read-back the 403 branch uses, so the detail text must
// not matter. These tests fail against the pre-fix provider: isRoleBindingsDisabled
// claims every role-bindings 404, so a deleted scope errors or silently adopts
// the principal-gone outcome instead of the scope-gone one.

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
)

const (
	scope404Project = "prj_foundgonescope404000000000"
	scope404Group   = "ug_testgroupscope404000000000"
	scope404Role    = "rol_testrolescope40400000000000"
	scope404Binding = "rb_testbindingscope404000000000"
)

// All three known backend 404 detail shapes for a not-found scope, plus one
// arbitrary string: the trigger must be the status, never the text.
var scopeNotFoundDetails = map[string]string{
	"service-336":  fmt.Sprintf("Project with ID %s not found.", scope404Project),
	"service-1215": fmt.Sprintf("Project '%s' not found.", scope404Project),
	"arbitrary":    "Not Found",
}

// scope404Server answers the famous routes of one deleted project:
//   - the principal listing and create answer listStatus with listDetail,
//   - GET /projects/{id} answers scopeStatus (404/403 = gone, 200 = live),
//   - the roles probe answers 200 (feature enabled),
//   - DELETE /role_bindings/rb_... answers deleteStatus (default 403).
type scope404Server struct {
	mu           sync.Mutex
	listStatus   int
	listDetail   string
	createStatus int
	scopeStatus  int
	deleteStatus int
	scopeReads   int
	listingReads int
}

func (s *scope404Server) handler(t *testing.T) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		defer s.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		p := strings.TrimSuffix(r.URL.Path, "/")
		switch {
		case r.Method == http.MethodGet && p == "/api/v2/roles":
			// The feature-enabled probe.
			_ = writeJSON(w, http.StatusOK, map[string]any{
				"results":  []any{},
				"metadata": map[string]any{"total": 0, "next_paging_token": nil},
			})
		case r.Method == http.MethodGet && strings.HasPrefix(p, "/api/v2/role_bindings/project/"+scope404Project+"/principals/"):
			s.listingReads++
			_ = writeJSON(w, s.listStatus, map[string]any{
				"error": map[string]any{"detail": s.listDetail},
			})
		case r.Method == http.MethodPost && p == "/api/v2/role_bindings":
			status := s.createStatus
			if status == 0 {
				status = http.StatusNotFound
			}
			_ = writeJSON(w, status, map[string]any{
				"error": map[string]any{"detail": s.listDetail},
			})
		case r.Method == http.MethodDelete && strings.HasPrefix(p, "/api/v2/role_bindings/rb_"):
			status := s.deleteStatus
			if status == 0 {
				status = http.StatusForbidden
			}
			_ = writeJSON(w, status, map[string]any{
				"error": map[string]any{"detail": "A stale binding answers 403; use the listing."},
			})
		case r.Method == http.MethodGet && p == "/api/v2/projects/"+scope404Project:
			s.scopeReads++
			if s.scopeStatus == http.StatusOK {
				_ = writeJSON(w, http.StatusOK, map[string]any{
					"result": map[string]any{"id": scope404Project, "name": "still-live"},
				})
				return
			}
			_ = writeJSON(w, s.scopeStatus, map[string]any{
				"error": map[string]any{"detail": "the scope's own read failed"},
			})
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}
}

func writeJSON(w http.ResponseWriter, status int, body any) error {
	w.WriteHeader(status)
	return json.NewEncoder(w).Encode(body)
}

func grantScope404Client(t *testing.T, s *scope404Server) *IAMRoleGrantResource {
	t.Helper()
	server := httptest.NewServer(s.handler(t))
	t.Cleanup(server.Close)
	return &IAMRoleGrantResource{client: NewClientWithToken(server.URL, "test-token")}
}

func grantScope404State(t *testing.T, r *IAMRoleGrantResource) tfsdk.State {
	t.Helper()
	return forbiddenStateFixture(t, r, map[string]any{
		"id":            types.StringValue(scope404Binding),
		"user_group_id": types.StringValue(scope404Group),
		"role_id":       types.StringValue(scope404Role),
		"project_id":    types.StringValue(scope404Project),
		"origin":        types.StringValue("imperative"),
		"created_at":    types.StringValue("2026-11-30T00:00:00.000000+00:00"),
	})
}

// grantScope404Plan builds a create-time plan: the same attrs, but on a null
// id, so Create takes it as new.
func grantScope404Plan(t *testing.T, r *IAMRoleGrantResource) (tfsdk.Plan, resource.SchemaResponse) {
	t.Helper()
	ctx := context.Background()
	var schemaResp resource.SchemaResponse
	r.Schema(ctx, resource.SchemaRequest{}, &schemaResp)
	if schemaResp.Diagnostics.HasError() {
		t.Fatalf("failed to build schema: %v", schemaResp.Diagnostics)
	}
	rawType := schemaResp.Schema.Type().TerraformType(ctx)
	plan := tfsdk.Plan{Schema: schemaResp.Schema, Raw: tftypes.NewValue(rawType, nil)}
	for k, v := range map[string]any{
		"user_group_id": types.StringValue(scope404Group),
		"role_id":       types.StringValue(scope404Role),
		"project_id":    types.StringValue(scope404Project),
	} {
		if diags := plan.SetAttribute(ctx, path.Root(k), v); diags.HasError() {
			t.Fatalf("failed to set %s: %v", k, diags)
		}
	}
	return plan, schemaResp
}

// TestRoleGrantRead_Scope404TreatedAsGone asserts one test per backend detail
// shape and per scope-read answer: a read-back 404 is a confirmed deletion
// and stays silent (provider-wide isGoneOrForbidden design); a read-back 403,
// ambiguous with lost access, is exactly one "Project Treated As Deleted"
// warning. Either way the grant leaves state.
func TestRoleGrantRead_Scope404TreatedAsGone(t *testing.T) {
	for name, detail := range scopeNotFoundDetails {
		for _, scopeStatus := range []int{http.StatusNotFound, http.StatusForbidden} {
			wantWarnings := 0
			if scopeStatus == http.StatusForbidden {
				wantWarnings = 1
			}
			t.Run(name+"/"+http.StatusText(scopeStatus), func(t *testing.T) {
				s := &scope404Server{listStatus: http.StatusNotFound, listDetail: detail, scopeStatus: scopeStatus}
				r := grantScope404Client(t, s)
				state := grantScope404State(t, r)
				resp := &resource.ReadResponse{State: state}
				r.Read(context.Background(), resource.ReadRequest{State: state}, resp)
				if resp.Diagnostics.HasError() {
					t.Fatalf("a gone scope must read clean, got: %v", resp.Diagnostics)
				}
				summaries := diagsWarningSummaries(resp.Diagnostics)
				if len(summaries) != wantWarnings {
					t.Fatalf("warnings = %v, want %d", summaries, wantWarnings)
				}
				if wantWarnings == 1 && !strings.Contains(resp.Diagnostics.Warnings()[0].Detail(), scope404Project) {
					t.Errorf("warning detail = %q, want it to name the scope id %s", resp.Diagnostics.Warnings()[0].Detail(), scope404Project)
				}
				if !resp.State.Raw.IsNull() {
					t.Fatal("the grant must be removed from state when its scope is gone")
				}
				if s.scopeReads == 0 {
					t.Fatal("the 404 must trigger the scope read-back, not the feature probe alone")
				}
			})
		}
	}
}

// TestRoleGrantRead_Scope404LiveScopeKeepsTodaysHandling: a listing 404 whose
// scope still reads 200 falls through to today's 404 handling (principal
// gone), with no scope-gone warning.
func TestRoleGrantRead_Scope404LiveScopeKeepsTodaysHandling(t *testing.T) {
	s := &scope404Server{listStatus: http.StatusNotFound, listDetail: scopeNotFoundDetails["service-336"], scopeStatus: http.StatusOK}
	r := grantScope404Client(t, s)
	state := grantScope404State(t, r)
	resp := &resource.ReadResponse{State: state}
	r.Read(context.Background(), resource.ReadRequest{State: state}, resp)
	if resp.Diagnostics.HasError() {
		t.Fatalf("unexpected error: %v", resp.Diagnostics)
	}
	for _, d := range resp.Diagnostics.Warnings() {
		if d.Summary() == "Project Treated As Deleted" {
			t.Fatalf("a live scope must not be treated as deleted: %v", resp.Diagnostics)
		}
	}
	if !resp.State.Raw.IsNull() {
		t.Fatal("today's handling removes the grant from state; it must keep doing so")
	}
}

// TestRoleGrantDelete_Scope404TreatedAsGone: destroying a grant whose scope
// answers 404 succeeds; a read-back 403 warns once, a read-back 404 (confirmed
// deletion) is silent.
func TestRoleGrantDelete_Scope404TreatedAsGone(t *testing.T) {
	for name, detail := range scopeNotFoundDetails {
		for _, scopeStatus := range []int{http.StatusNotFound, http.StatusForbidden} {
			wantWarnings := 0
			if scopeStatus == http.StatusForbidden {
				wantWarnings = 1
			}
			t.Run(name+"/"+http.StatusText(scopeStatus), func(t *testing.T) {
				s := &scope404Server{listStatus: http.StatusNotFound, listDetail: detail, scopeStatus: scopeStatus}
				r := grantScope404Client(t, s)
				state := grantScope404State(t, r)
				resp := &resource.DeleteResponse{State: state}
				r.Delete(context.Background(), resource.DeleteRequest{State: state}, resp)
				diags := resp.Diagnostics
				if diags.HasError() {
					t.Fatalf("destroy of a gone-scope grant must succeed, got: %v", diags)
				}
				summaries := diagsWarningSummaries(diags)
				if len(summaries) != wantWarnings {
					t.Fatalf("warnings = %v, want %d (read-back %d)", summaries, wantWarnings, scopeStatus)
				}
				if wantWarnings == 1 {
					if detail := diags.Warnings()[0].Detail(); !strings.Contains(detail, scope404Project) || !strings.Contains(detail, "may still exist outside Terraform") {
						t.Errorf("warning detail = %q, want it to name the scope and the maybe-still-exists caveat", detail)
					}
				}
			})
		}
	}
}

// TestRoleGrantCreate_Scope404NamesTheScope: creating a grant on a gone scope
// is a config error that names the scope id, not a feature-disabled report.
func TestRoleGrantCreate_Scope404NamesTheScope(t *testing.T) {
	for name, detail := range scopeNotFoundDetails {
		t.Run(name, func(t *testing.T) {
			s := &scope404Server{createStatus: http.StatusNotFound, listDetail: detail, scopeStatus: http.StatusNotFound}
			r := grantScope404Client(t, s)
			plan, schemaResp := grantScope404Plan(t, r)
			resp := &resource.CreateResponse{State: tfsdk.State{Schema: schemaResp.Schema, Raw: tftypes.NewValue(schemaResp.Schema.Type().TerraformType(context.Background()), nil)}}
			r.Create(context.Background(), resource.CreateRequest{Plan: plan}, resp)
			if !resp.Diagnostics.HasError() {
				t.Fatal("creating a grant on a gone scope must fail")
			}
			joined := diagText(resp.Diagnostics)
			if !strings.Contains(joined, "Role Grant Scope Not Found") {
				t.Errorf("error = %q, want the Role Grant Scope Not Found diagnosis", joined)
			}
			if !strings.Contains(joined, scope404Project) {
				t.Errorf("error = %q, want it to name the scope id %s", joined, scope404Project)
			}
			if strings.Contains(joined, "not enabled") {
				t.Errorf("error = %q, must not claim role bindings are disabled", joined)
			}
		})
	}
}

// TestRoleGrantImportNaturalKey_Scope404: importing by natural key a binding
// on a gone scope reports the scope, not a generic not-found.
func TestRoleGrantImportNaturalKey_Scope404(t *testing.T) {
	s := &scope404Server{listStatus: http.StatusNotFound, listDetail: scopeNotFoundDetails["service-1215"], scopeStatus: http.StatusNotFound}
	r := grantScope404Client(t, s)
	resp := &resource.ImportStateResponse{}
	r.ImportState(context.Background(), resource.ImportStateRequest{
		ID: "project/" + scope404Project + "/user_group/" + scope404Group + "/" + scope404Role,
	}, resp)
	if !resp.Diagnostics.HasError() {
		t.Fatal("importing from a gone scope must fail")
	}
	text := diagText(resp.Diagnostics)
	if !strings.Contains(text, scope404Project) {
		t.Errorf("error = %q, want it to name the scope id %s", text, scope404Project)
	}
	// The contract titles this diagnosis: a gone scope, not a missing binding.
	if !strings.Contains(text, "Role Grant Scope Not Found") {
		t.Errorf("error = %q, want the Role Grant Scope Not Found diagnosis (project %s was deleted)", text, scope404Project)
	}
}

func diagText(d diag.Diagnostics) string {
	var b strings.Builder
	for _, x := range d {
		b.WriteString(x.Summary())
		b.WriteString(": ")
		b.WriteString(x.Detail())
		b.WriteString("\n")
	}
	return b.String()
}
