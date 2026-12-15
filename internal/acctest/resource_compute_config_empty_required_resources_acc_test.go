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
	"sync/atomic"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
)

// newEmptyRequiredResourcesMock serves a compute config that echoes what was sent. While the
// returned flag is set, the next GET drops required_resources from the head node, like an
// out-of-band change on the backend.
func newEmptyRequiredResourcesMock(t *testing.T) (*httptest.Server, *atomic.Bool) {
	t.Helper()
	var (
		mu     sync.Mutex
		record map[string]any
		drop   atomic.Bool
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
			record = map[string]any{
				"id": "cpt_emptyrr", "name": req.Name, "version": 1,
				"created_at": "2026-12-10T00:00:00Z", "last_modified_at": "2026-12-10T00:00:00Z",
				"archived_at": nil, "config": req.Config,
			}
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{"result": record})
		case r.Method == http.MethodGet && record != nil:
			out := record
			if drop.CompareAndSwap(true, false) {
				out = withoutRequiredResources(record)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"result": out})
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
	return server, &drop
}

func TestAccComputeConfigResource_EmptyRequiredResources_MockServer(t *testing.T) {
	t.Parallel()
	SkipIfNotAcceptanceTest(t)
	server, _ := newEmptyRequiredResourcesMock(t)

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

// A populated required_resources that the backend later returns unset is drift, not an empty
// object: the plan must show the update. This pins the precision of the empty-object rule, which
// must not keep prior state for any non-null object.
func TestAccComputeConfigResource_PopulatedRequiredResourcesDriftPlansUpdate_MockServer(t *testing.T) {
	t.Parallel()
	SkipIfNotAcceptanceTest(t)
	server, drop := newEmptyRequiredResourcesMock(t)
	cfg := testAccProviderBlock(server.URL) + `
resource "anyscale_compute_config" "test" {
  name     = "tfacc-emptyrr"
  cloud_id = "cld_mock_emptyrr"

  head_node = {
    instance_type = "m5.large"
    required_resources = {
      cpu = 2
    }
  }
}
`
	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: ProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{Config: cfg},
			{
				PreConfig: func() { drop.Store(true) },
				Config:    cfg,
				ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectResourceAction("anyscale_compute_config.test", plancheck.ResourceActionUpdate),
				}},
			},
		},
	})
}

// withoutRequiredResources returns a copy of the record with required_resources removed from
// every head node, both in config.head_node_type and in each deployment_configs entry.
func withoutRequiredResources(record map[string]any) map[string]any {
	strip := func(node any) any {
		n, ok := node.(map[string]any)
		if !ok {
			return node
		}
		out := map[string]any{}
		for k, v := range n {
			if k != "required_resources" {
				out[k] = v
			}
		}
		return out
	}
	cfg, _ := record["config"].(map[string]any)
	cfgCopy := map[string]any{}
	for k, v := range cfg {
		cfgCopy[k] = v
	}
	cfgCopy["head_node_type"] = strip(cfg["head_node_type"])
	if dcs, ok := cfg["deployment_configs"].([]any); ok {
		out := make([]any, 0, len(dcs))
		for _, d := range dcs {
			dc, _ := d.(map[string]any)
			dcCopy := map[string]any{}
			for k, v := range dc {
				dcCopy[k] = v
			}
			dcCopy["head_node_type"] = strip(dc["head_node_type"])
			out = append(out, dcCopy)
		}
		cfgCopy["deployment_configs"] = out
	}
	rec := map[string]any{}
	for k, v := range record {
		rec[k] = v
	}
	rec["config"] = cfgCopy
	return rec
}
