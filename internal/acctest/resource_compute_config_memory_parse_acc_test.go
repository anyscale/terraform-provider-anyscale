package acctest

// required_resources.memory accepts a unit-string like "4Gi", but the real
// backend only accepts a plain integer byte count and 422s on a unit-suffixed
// string, so the provider parses the unit string client-side before sending,
// matching what the Python SDK does. The mock server mirrors the real backend's
// strictness (rejects anything that isn't a bare integer for memory), so
// sending the raw string fails the same way a live create would.
//
// State must show the user's own "4Gi", not the API's raw byte-count echo:
// the API can never return anything but a number, and this field is a plain
// (non-Computed) string, so adopting the echo would fail apply with
// "provider produced inconsistent result after apply" (config "4Gi" vs.
// state "4294967296"). MemoryQuantityType/MemoryQuantityValue
// (StringSemanticEquals comparing parsed byte counts) keeps the planned "4Gi"
// in state instead of adopting the differently-formatted-but-equal value the
// wire returned - the check below asserts that directly, not the byte count.

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
)

func newMemoryParseMockServer(t *testing.T) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	// lastRecord is shared across handler invocations, which net/http may run
	// on different goroutines; guarded by mu as hardening.
	var (
		mu         sync.Mutex
		lastRecord map[string]any
	)

	// Registered under both the subtree and bare-path forms (see
	// helpers_cloud_adoption_test.go: a subtree-only mock makes ServeMux
	// 301-redirect a bare-path request, and whether that redirect is followed
	// is not portable across Go versions/http.Client configs).
	computeTemplatesHandler := func(w http.ResponseWriter, r *http.Request) {
		// Create looks the name up before it POSTs; no config holds it here.
		if serveEmptyComputeConfigSearch(w, r) {
			return
		}
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/v2/compute_templates/":
			body, err := io.ReadAll(r.Body)
			if err != nil {
				t.Errorf("read create body: %v", err)
				return
			}
			var req struct {
				Name   string         `json:"name"`
				Config map[string]any `json:"config"`
			}
			if err := json.Unmarshal(body, &req); err != nil {
				t.Errorf("unmarshal create body: %v", err)
				return
			}

			headNode, _ := req.Config["head_node_type"].(map[string]any)
			reqRes, _ := headNode["required_resources"].(map[string]any)
			memVal, present := reqRes["memory"]

			// Mirrors the real backend's strictness ("value is not a valid
			// integer" on a unit-suffixed string like "4Gi"). A JSON number
			// decodes to float64 here; a JSON string does not.
			if present {
				if _, isNumber := memVal.(float64); !isNumber {
					w.WriteHeader(http.StatusUnprocessableEntity)
					_ = json.NewEncoder(w).Encode(map[string]any{
						"error": map[string]any{
							"detail": []map[string]any{{
								"loc": []string{"body", "config", "head_node_type", "required_resources", "memory"},
								"msg": "value is not a valid integer (mock mirrors the real backend's strictness)",
							}},
						},
					})
					return
				}
			}

			record := map[string]any{
				"id":               "cpt_f2_mock",
				"name":             req.Name,
				"version":          int64(1),
				"created_at":       "2026-01-01T00:00:00Z",
				"last_modified_at": "2026-01-01T00:00:00Z",
				"archived_at":      nil,
				"config":           req.Config,
			}
			mu.Lock()
			lastRecord = record
			mu.Unlock()
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{"result": record})
		case r.Method == http.MethodGet:
			mu.Lock()
			record := lastRecord
			mu.Unlock()
			if record == nil {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			w.WriteHeader(http.StatusOK)
			_ = json.NewEncoder(w).Encode(map[string]any{"result": record})
		case r.Method == http.MethodPost:
			w.WriteHeader(http.StatusNoContent)
		default:
			t.Errorf("unexpected method %s on %s", r.Method, r.URL.Path)
		}
	}
	mux.HandleFunc("/api/v2/compute_templates/", computeTemplatesHandler)
	mux.HandleFunc("/api/v2/compute_templates", computeTemplatesHandler)

	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	return server
}

func TestAccComputeConfigResource_MemoryUnitStringParsesToBytes_MockServer(t *testing.T) {
	t.Parallel()
	SkipIfNotAcceptanceTest(t)

	server := newMemoryParseMockServer(t)
	name := "cc-f2-memory-parse"

	config := testAccProviderBlock(server.URL) + fmt.Sprintf(`
resource "anyscale_compute_config" "test" {
  name     = %[1]q
  cloud_id = "cld_mock_cc"

  head_node = {
    instance_type = "m5.large"
    required_resources = {
      memory = "4Gi"
    }
  }
}
`, name)

	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: ProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				// No ExpectNonEmptyPlan: resource.Test's default post-apply
				// re-plan must also come back empty, which is the actual
				// SemanticEquals proof - a plain mask-to-prior fix would pass
				// the attribute check below but still crash or perpetually
				// diff on this implicit second plan.
				Config: config,
				Check: resource.ComposeAggregateTestCheckFunc(
					// State must show the user's own "4Gi", not the mock's
					// byte-count echo - that's what MemoryQuantityType's
					// SemanticEquals buys: the framework keeps the planned
					// value in state instead of adopting the differently-
					// formatted-but-equal one the wire returned.
					resource.TestCheckResourceAttr("anyscale_compute_config.test", "head_node.required_resources.memory", "4Gi"),
				),
			},
		},
	})
}
