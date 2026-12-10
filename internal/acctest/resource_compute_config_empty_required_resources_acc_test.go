package acctest

// `required_resources = {}` sets no requirement, so the provider sends none and the API returns
// the attribute unset (the backend also returns an all-null required_resources as unset). The
// empty object in configuration must stay in state, or apply fails with "inconsistent result".

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
)

func newEmptyRequiredResourcesMock(t *testing.T) *httptest.Server {
	t.Helper()
	var (
		mu     sync.Mutex
		record map[string]any
	)
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v2/compute_templates/search", func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"results": []any{}, "metadata": map[string]any{"total": 0, "next_paging_token": nil},
		})
	})
	handler := func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/v2/compute_templates/":
			raw, _ := io.ReadAll(r.Body)
			var req struct {
				Name   string         `json:"name"`
				Config map[string]any `json:"config"`
			}
			_ = json.Unmarshal(raw, &req)
			// The wire shape of a node with no requirement: the key is absent or null.
			if head, ok := req.Config["head_node_type"].(map[string]any); ok {
				if rr, present := head["required_resources"]; present && rr != nil {
					t.Errorf("provider sent required_resources %v for an empty object", rr)
				}
				head["required_resources"] = nil
			}
			record = map[string]any{
				"id": "cpt_emptyrr", "name": req.Name, "version": 1,
				"created_at": "2026-12-10T00:00:00Z", "last_modified_at": "2026-12-10T00:00:00Z",
				"archived_at": nil, "config": req.Config,
			}
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{"result": record})
		case r.Method == http.MethodGet && record != nil:
			_ = json.NewEncoder(w).Encode(map[string]any{"result": record})
		case r.Method == http.MethodPost: // archive
			w.WriteHeader(http.StatusNoContent)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}
	mux.HandleFunc("/api/v2/compute_templates/", handler)
	mux.HandleFunc("/api/v2/compute_templates", handler)
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	return server
}

func TestAccComputeConfigResource_EmptyRequiredResources_MockServer(t *testing.T) {
	SkipIfNotAcceptanceTest(t)
	server := newEmptyRequiredResourcesMock(t)

	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: ProtoV6ProviderFactories,
		Steps: []resource.TestStep{{
			// resource.Test's post-apply re-plan must also be empty.
			Config: testAccProviderBlock(server.URL) + (`
resource "anyscale_compute_config" "test" {
  name     = "tfacc-emptyrr"
  cloud_id = "cld_mock_emptyrr"

  head_node = {
    instance_type      = "m5.large"
    required_resources = {}
  }
}
`),
			Check: resource.TestCheckResourceAttr("anyscale_compute_config.test", "head_node.required_resources.%", "7"),
		}},
	})
}
