package acctest

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
)

// This file closes the same framework-level gap for Project that
// resource_cloud_c3_lifecycle_acc_test.go and
// resource_compute_config_lifecycle_acc_test.go close for their resources
// (see those files' header comments): plan-emptiness, import round-tripping,
// and inconsistent-result-after-apply are terraform FRAMEWORK properties.
// This mock is gated only by the ordinary SkipIfNotAcceptanceTest, so it runs
// in CI. It covers create, refresh to an empty plan, and import with full
// ImportStateVerify. anyscale_project has no collaborator block, so the mock
// serves no collaborator endpoints.

type mockProjectServer struct {
	mu       sync.Mutex
	nextSeq  int
	projects map[string]map[string]any

	// Request counters so tests can assert call counts (exactly one PATCH,
	// no POST during an update step, never a DELETE). All reads go through
	// RequestCounts so they take the same lock the handler does.
	postCount   int
	patchCount  int
	deleteCount int
}

// RequestCounts returns the number of POST/PATCH/DELETE requests the mock
// has served.
func (s *mockProjectServer) RequestCounts() (posts, patches, deletes int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.postCount, s.patchCount, s.deleteCount
}

func newMockProjectServer(t *testing.T) *httptest.Server {
	t.Helper()
	server, _ := newMockProjectServerWithCounts(t)
	return server
}

// newMockProjectServerWithCounts also returns the underlying
// mockProjectServer so tests can call RequestCounts() on the same instance
// the server dispatches to.
func newMockProjectServerWithCounts(t *testing.T) (*httptest.Server, *mockProjectServer) {
	t.Helper()
	s := &mockProjectServer{
		projects: make(map[string]map[string]any),
	}
	server := httptest.NewServer(http.HandlerFunc(s.handle))
	t.Cleanup(server.Close)
	return server, s
}

func (s *mockProjectServer) handle(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")

	path := r.URL.Path
	switch {
	// Both forms: the upgrade tests run a released provider binary, which still
	// sends the collection path without the trailing slash.
	case r.Method == http.MethodPost && (path == "/api/v2/projects" || path == "/api/v2/projects/"):
		s.postCount++
		s.handleCreate(w, r)
	case r.Method == http.MethodPatch && strings.HasPrefix(path, "/api/v2/projects/"):
		s.patchCount++
		s.handlePatch(w, r)
	case r.Method == http.MethodGet && strings.HasPrefix(path, "/api/v2/projects/"):
		s.handleGet(w, path)
	case r.Method == http.MethodDelete && strings.HasPrefix(path, "/api/v2/projects/"):
		s.deleteCount++
		s.handleDelete(w, path)
	default:
		// Deliberately a hard 404 rather than a permissive echo: the removed
		// collaborator endpoints used to be handled here, so an unexpected
		// /collaborators/... call from the resource would now fail loudly
		// instead of being quietly absorbed.
		http.Error(w, `{"detail":"not found"}`, http.StatusNotFound)
	}
}

// projectIDFromPath extracts {id} from /api/v2/projects/{id}[/...].
func projectIDFromPath(path string) string {
	const prefix = "/api/v2/projects/"
	rest := strings.TrimPrefix(path, prefix)
	parts := strings.SplitN(rest, "/", 2)
	return parts[0]
}

func (s *mockProjectServer) handleCreate(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name          string  `json:"name"`
		ParentCloudID string  `json:"parent_cloud_id"`
		Description   *string `json:"description"`
	}
	body, _ := io.ReadAll(r.Body)
	_ = json.Unmarshal(body, &req)

	s.nextSeq++
	id := fmt.Sprintf("prj_mock_%d", s.nextSeq)
	name := mockSlugifyProjectName(req.Name)
	// Like the API, an empty or missing description is replaced with a
	// generated one.
	desc := ""
	if req.Description != nil {
		desc = *req.Description
	}
	if desc == "" {
		desc = name + " created by user_mock_creator on 2026-01-01"
	}
	result := map[string]any{
		"id":                 id,
		"name":               name,
		"description":        desc,
		"parent_cloud_id":    req.ParentCloudID,
		"creator_id":         "user_mock_creator",
		"created_at":         "2026-01-01T00:00:00Z",
		"last_used_cloud_id": req.ParentCloudID,
		"is_default":         false,
		"directory_name":     name + "-dir",
	}
	s.projects[id] = result

	w.WriteHeader(http.StatusCreated)
	_ = json.NewEncoder(w).Encode(map[string]any{"result": result})
}

var (
	mockSlugDropped  = regexp.MustCompile(`[^A-Za-z0-9_\t\n\v\f\r\x1c-\x1f -]`)
	mockSlugCollapse = regexp.MustCompile(`[-\t\n\v\f\r\x1c-\x1f ]+`)
)

// mockSlugifyProjectName applies the API's create-time name rewrite: drop
// every character other than letters, digits, underscores, whitespace and
// hyphens, trim, then collapse each run of hyphens and whitespace into one
// hyphen. The API first transliterates to ASCII (so "é" becomes "e"); this
// mock simply drops non-ASCII characters, which is enough to change any name
// the provider must reject.
func mockSlugifyProjectName(name string) string {
	name = strings.Trim(mockSlugDropped.ReplaceAllString(name, ""), "\t\n\v\f\r\x1c\x1d\x1e\x1f ")
	return mockSlugCollapse.ReplaceAllString(name, "-")
}

func (s *mockProjectServer) handleGet(w http.ResponseWriter, path string) {
	id := projectIDFromPath(path)
	result, ok := s.projects[id]
	if !ok {
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"detail":"Project not found"}`))
		return
	}
	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(map[string]any{"result": result})
}

func (s *mockProjectServer) handleDelete(w http.ResponseWriter, path string) {
	id := projectIDFromPath(path)
	delete(s.projects, id)
	w.WriteHeader(http.StatusNoContent)
}

// handlePatch implements PATCH /api/v2/projects/{id} with the wire shape the
// real control plane confirmed (2026-11-09, production): exactly a
// {"description": <string>} body - any extra key is 422 extra_forbidden, a
// missing description is 422, null is 422 string_type; {"description": ""}
// is accepted and stored as "" (the provider's own LengthAtLeast(1) keeps
// that shape out of plans); a same-value PATCH is 200; an unknown id is 404.
// The success response wraps the updated project in "result", like GET.
func (s *mockProjectServer) handlePatch(w http.ResponseWriter, r *http.Request) {
	id := projectIDFromPath(r.URL.Path)
	result, ok := s.projects[id]
	if !ok {
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"detail":"Project with ID ` + id + ` not found."}`))
		return
	}

	var body map[string]json.RawMessage
	raw, _ := io.ReadAll(r.Body)
	if err := json.Unmarshal(raw, &body); err != nil {
		w.WriteHeader(http.StatusUnprocessableEntity)
		_, _ = w.Write([]byte(`{"detail":"invalid JSON"}`))
		return
	}
	if len(body) != 1 {
		w.WriteHeader(http.StatusUnprocessableEntity)
		_, _ = w.Write([]byte(`{"detail":[{"type":"extra_forbidden"}]}`))
		return
	}
	descRaw, ok := body["description"]
	if !ok {
		w.WriteHeader(http.StatusUnprocessableEntity)
		_, _ = w.Write([]byte(`{"detail":[{"type":"missing"}]}`))
		return
	}
	var desc *string
	if err := json.Unmarshal(descRaw, &desc); err != nil || desc == nil {
		w.WriteHeader(http.StatusUnprocessableEntity)
		_, _ = w.Write([]byte(`{"detail":[{"type":"string_type"}]}`))
		return
	}

	result["description"] = *desc
	s.projects[id] = result

	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(map[string]any{"result": result})
}

// TestAccProjectResource_Lifecycle_MockServer drives create -> refresh ->
// import against a mock backend, with no real credentials required, and
// asserts the two framework properties a project apply must hold: the
// post-apply-post-refresh plan is empty (no perpetual diff, no inconsistent
// result after apply), and a fresh import reproduces the applied state
// attribute-for-attribute (ImportStateVerify with nothing ignored).
//
// The full-verify import step is what would catch a regression where Read or
// ImportState populates an attribute the other one leaves null.
func TestAccProjectResource_Lifecycle_MockServer(t *testing.T) {
	t.Parallel()
	SkipIfNotAcceptanceTest(t)

	server := newMockProjectServer(t)
	const name = "project-lifecycle-mock"

	config := testAccProviderBlock(server.URL) + fmt.Sprintf(`
resource "anyscale_project" "test" {
  name        = %[1]q
  cloud_id    = "cld_mock"
  description = "mock lifecycle test project"
}
`, name)

	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: ProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				Config: config,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("anyscale_project.test", "name", name),
					resource.TestCheckResourceAttr("anyscale_project.test", "cloud_id", "cld_mock"),
					resource.TestCheckResourceAttr("anyscale_project.test", "description", "mock lifecycle test project"),
					resource.TestCheckResourceAttrSet("anyscale_project.test", "id"),
					resource.TestCheckResourceAttrSet("anyscale_project.test", "created_at"),
					resource.TestCheckResourceAttrSet("anyscale_project.test", "directory_name"),
				),
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PostApplyPostRefresh: []plancheck.PlanCheck{
						plancheck.ExpectEmptyPlan(),
					},
				},
			},
			{
				ResourceName:      "anyscale_project.test",
				ImportState:       true,
				ImportStateVerify: true,
			},
			{
				// This does NOT prove import-recovery correctness.
				// ImportState above runs without ImportStatePersist, so it
				// executes in a throwaway working directory that is discarded
				// at the end of that step (terraform-plugin-testing's
				// documented behavior) - this step's plan is computed against
				// whatever the CREATE step above left, never against what
				// import recovered. What this genuinely proves: Create's own
				// state stays stable under a same-config re-apply - a real
				// property, just not the import round-trip one. See
				// resource_cloud_import_object_storage_region_acc_test.go for
				// the two-test shape that actually proves import recovery.
				Config: config,
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{
						plancheck.ExpectResourceAction("anyscale_project.test", plancheck.ResourceActionNoop),
					},
				},
			},
		},
	})
}
