package provider

// Same source-derived contract as resource_iam_role_grant_scope404_test.go,
// for the policy resource (anyscale_iam_role_binding): the backend's resource
// check, require_resource_manage_iam_permission, makes GET .../policy/generate
// and PUT .../policy answer 404 for a scope
// that never existed, was deleted or is another organization's, where the
// live control plane (as of 2026-11-30, Gate 1) still answers 403. The
// trigger is the status plus the scope read-back, never the detail text. These
// tests fail against the pre-fix provider, which routes the 404 to
// policyNotFound and the feature-disabled probe: Read keeps the resource in
// state as an error and destroy fails outright.

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
)

type policyScope404Server struct {
	mu             sync.Mutex
	generateStatus int
	generateDetail string
	applyStatus    int
	scopeStatus    int
}

func (s *policyScope404Server) handler(t *testing.T) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		defer s.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		p := strings.TrimSuffix(r.URL.Path, "/")
		switch {
		case r.Method == http.MethodGet && p == "/api/v2/roles":
			// The feature-enabled probe.
			_ = writeJSON(w, http.StatusOK, map[string]any{"results": []any{}, "metadata": map[string]any{"total": 0, "next_paging_token": nil}})
		case r.Method == http.MethodGet && p == "/api/v2/role_bindings/project/"+scope404Project+"/policy/generate":
			if s.generateStatus == http.StatusOK {
				_ = writeJSON(w, http.StatusOK, map[string]any{"result": map[string]any{"roles": []any{}}})
				return
			}
			_ = writeJSON(w, s.generateStatus, map[string]any{"error": map[string]any{"detail": s.generateDetail}})
		case r.Method == http.MethodPut && p == "/api/v2/role_bindings/project/"+scope404Project+"/policy":
			status := s.applyStatus
			if status == 0 {
				status = http.StatusNotFound
			}
			_ = writeJSON(w, status, map[string]any{"error": map[string]any{"detail": s.generateDetail}})
		case r.Method == http.MethodGet && p == "/api/v2/projects/"+scope404Project:
			if s.scopeStatus == http.StatusOK {
				_ = writeJSON(w, http.StatusOK, map[string]any{"result": map[string]any{"id": scope404Project, "name": "still-live"}})
				return
			}
			_ = writeJSON(w, s.scopeStatus, map[string]any{"error": map[string]any{"detail": "the scope's own read failed"}})
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}
}

func policyScope404Client(t *testing.T, s *policyScope404Server) (*IAMRoleBindingResource, resource.SchemaResponse) {
	t.Helper()
	server := httptest.NewServer(s.handler(t))
	t.Cleanup(server.Close)
	r := &IAMRoleBindingResource{client: NewClientWithToken(server.URL, "test-token")}
	var schemaResp resource.SchemaResponse
	r.Schema(context.Background(), resource.SchemaRequest{}, &schemaResp)
	if schemaResp.Diagnostics.HasError() {
		t.Fatalf("failed to build schema: %v", schemaResp.Diagnostics)
	}
	return r, schemaResp
}

// policyScope404State holds an empty policy on the deleted project, with the
// resource's own ID (project/<id>) set, the shape Read receives after apply.
func policyScope404State(t *testing.T, r *IAMRoleBindingResource, schemaResp resource.SchemaResponse) tfsdk.State {
	t.Helper()
	empty := types.MapValueMust(policyRoleObjectType, nil)
	return forbiddenStateFixture(t, r, map[string]any{
		"id":         types.StringValue("project/" + scope404Project),
		"project_id": types.StringValue(scope404Project),
		"roles":      empty,
	})
}

func TestRoleBindingPolicyRead_Scope404TreatedAsGone(t *testing.T) {
	for name, detail := range scopeNotFoundDetails {
		for _, scopeStatus := range []int{http.StatusNotFound, http.StatusForbidden} {
			wantWarnings := 0
			if scopeStatus == http.StatusForbidden {
				wantWarnings = 1
			}
			t.Run(name+"/"+http.StatusText(scopeStatus), func(t *testing.T) {
				s := &policyScope404Server{generateStatus: http.StatusNotFound, generateDetail: detail, scopeStatus: scopeStatus}
				r, schemaResp := policyScope404Client(t, s)
				state := policyScope404State(t, r, schemaResp)
				resp := &resource.ReadResponse{State: state}
				r.Read(context.Background(), resource.ReadRequest{State: state}, resp)
				if resp.Diagnostics.HasError() {
					t.Fatalf("a gone scope must read clean, got: %v", resp.Diagnostics)
				}
				summaries := diagsWarningSummaries(resp.Diagnostics)
				if len(summaries) != wantWarnings {
					t.Fatalf("warnings = %v, want %d (read-back %d)", summaries, wantWarnings, scopeStatus)
				}
				if !resp.State.Raw.IsNull() {
					t.Fatal("the policy must be removed from state when its scope is gone")
				}
			})
		}
	}
}

// TestRoleBindingPolicyRead_Scope404LiveScopeKeepsTodaysHandling: with the
// scope still live, the 404 keeps today's probe-and-error handling and the
// resource stays in state.
func TestRoleBindingPolicyRead_Scope404LiveScopeKeepsTodaysHandling(t *testing.T) {
	s := &policyScope404Server{generateStatus: http.StatusNotFound, generateDetail: scopeNotFoundDetails["service-336"], scopeStatus: http.StatusOK}
	r, schemaResp := policyScope404Client(t, s)
	state := policyScope404State(t, r, schemaResp)
	resp := &resource.ReadResponse{State: state}
	r.Read(context.Background(), resource.ReadRequest{State: state}, resp)
	if !resp.Diagnostics.HasError() {
		t.Fatal("a live scope's 404 keeps today's error handling")
	}
	if resp.State.Raw.IsNull() {
		t.Fatal("today's handling keeps the policy in state")
	}
	for _, d := range resp.Diagnostics.Warnings() {
		if d.Summary() == "Project Treated As Deleted" {
			t.Fatalf("a live scope must not be treated as deleted: %v", resp.Diagnostics)
		}
	}
}

// TestRoleBindingPolicyDelete_Scope404TreatedAsGone: destroying a policy on
// a gone scope succeeds with the destroy warning, instead of failing.
func TestRoleBindingPolicyDelete_Scope404TreatedAsGone(t *testing.T) {
	for name, detail := range scopeNotFoundDetails {
		for _, scopeStatus := range []int{http.StatusNotFound, http.StatusForbidden} {
			wantWarnings := 0
			if scopeStatus == http.StatusForbidden {
				wantWarnings = 1
			}
			t.Run(name+"/"+http.StatusText(scopeStatus), func(t *testing.T) {
				s := &policyScope404Server{generateStatus: http.StatusNotFound, generateDetail: detail, scopeStatus: scopeStatus}
				r, schemaResp := policyScope404Client(t, s)
				state := policyScope404State(t, r, schemaResp)
				resp := &resource.DeleteResponse{State: state}
				r.Delete(context.Background(), resource.DeleteRequest{State: state}, resp)
				if resp.Diagnostics.HasError() {
					t.Fatalf("a gone scope must destroy clean, got: %v", resp.Diagnostics)
				}
				summaries := diagsWarningSummaries(resp.Diagnostics)
				if len(summaries) != wantWarnings {
					t.Fatalf("warnings = %v, want %d (read-back %d)", summaries, wantWarnings, scopeStatus)
				}
			})
		}
	}
}

// TestRoleBindingPolicyCreate_Scope404NamesTheScope: applying a policy to a
// gone scope is a config error naming the scope id, not a feature report.
// Update shares writePolicy and is not exercised separately.
func TestRoleBindingPolicyCreate_Scope404NamesTheScope(t *testing.T) {
	for name, detail := range scopeNotFoundDetails {
		t.Run(name, func(t *testing.T) {
			s := &policyScope404Server{generateStatus: http.StatusNotFound, applyStatus: http.StatusNotFound, generateDetail: detail, scopeStatus: http.StatusNotFound}
			r, schemaResp := policyScope404Client(t, s)
			ctx := context.Background()
			rawType := schemaResp.Schema.Type().TerraformType(ctx)
			plan := tfsdk.Plan{Schema: schemaResp.Schema, Raw: tftypes.NewValue(rawType, nil)}
			for k, v := range map[string]any{
				"project_id": types.StringValue(scope404Project),
				"roles":      types.MapValueMust(policyRoleObjectType, nil),
			} {
				if diags := plan.SetAttribute(ctx, path.Root(k), v); diags.HasError() {
					t.Fatalf("failed to set %s: %v", k, diags)
				}
			}
			resp := &resource.CreateResponse{State: tfsdk.State{Schema: schemaResp.Schema, Raw: tftypes.NewValue(rawType, nil)}}
			r.Create(ctx, resource.CreateRequest{Plan: plan}, resp)
			if !resp.Diagnostics.HasError() {
				t.Fatal("applying a policy to a gone scope must fail")
			}
			joined := diagText(resp.Diagnostics)
			if !strings.Contains(joined, "Role Binding Scope Not Found") {
				t.Errorf("error = %q, want the Role Binding Scope Not Found diagnosis", joined)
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
