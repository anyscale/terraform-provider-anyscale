package acctest

// A compute config built through the raw API names each deployment_configs
// entry only by cloud_resource_id: the backend fills cloud_resource_id and never
// derives the cloud_deployment name (see docs/decisions/
// r20-compute-config-resource-id-only-g1-log.md, where GET returns
// "cloud_deployment": null next to a real cloud_resource_id). The provider keys
// primary/additional placement on the name, so with two or more entries Read,
// import and the data source used to fail with "Ambiguous Multi-Resource Compute
// Config". They now resolve the ids to names through the cloud's resource list.
//
// The mock below returns exactly that wire shape: entries with a null
// cloud_deployment and a cloud_resource_id, plus the cloud's /resources list
// (cloud_resource_id + name).

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"sync"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
)

const idOnlyCloudID = "cld_mock_idonly"

// idOnlyResources are the cloud's resources: id -> name. "res-a" is the default.
var idOnlyResources = []struct{ id, name string }{
	{"cldrsrc_aaa", "res-a"},
	{"cldrsrc_bbb", "res-b"},
	{"cldrsrc_ccc", "res-c"},
}

type idOnlyMock struct {
	mu sync.Mutex
	// record is the compute template the mock serves; nil until seeded/created.
	record map[string]any
}

func idForName(name string) string {
	for _, r := range idOnlyResources {
		if r.name == name {
			return r.id
		}
	}
	return ""
}

// idOnlyEntry is a deployment_configs entry as the backend returns it for a raw
// config: cloud_deployment null, cloud_resource_id set.
func idOnlyEntry(resourceID string) map[string]any {
	return map[string]any{
		"cloud_deployment":  nil,
		"cloud_resource_id": resourceID,
		"head_node_type":    map[string]any{"name": "head", "instance_type": "m5.large"},
	}
}

func idOnlyRecord(entries ...map[string]any) map[string]any {
	dcs := make([]any, 0, len(entries))
	for _, e := range entries {
		dcs = append(dcs, e)
	}
	return map[string]any{
		"id": "cpt_idonly", "name": "tfacc-idonly", "version": 1,
		"created_at": "2026-12-03T00:00:00+00:00", "last_modified_at": "2026-12-03T00:00:00+00:00",
		"archived_at": nil,
		"config": map[string]any{
			"cloud_id":           idOnlyCloudID,
			"head_node_type":     map[string]any{"name": "head", "instance_type": "m5.large"},
			"deployment_configs": dcs,
		},
	}
}

func newIDOnlyMock(t *testing.T, seed map[string]any) (*httptest.Server, *idOnlyMock) {
	t.Helper()
	m := &idOnlyMock{record: seed}
	mux := http.NewServeMux()

	mux.HandleFunc("/api/v2/clouds/"+idOnlyCloudID+"/resources", func(w http.ResponseWriter, r *http.Request) {
		results := make([]any, 0, len(idOnlyResources))
		for i, res := range idOnlyResources {
			results = append(results, map[string]any{
				"cloud_resource_id": res.id, "name": res.name, "is_default": i == 0, "compute_stack": "VM",
			})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"results": results, "metadata": map[string]any{"total": len(results), "next_paging_token": nil},
		})
	})
	mux.HandleFunc("/api/v2/compute_templates/search", func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"results": []any{}, "metadata": map[string]any{"total": 0, "next_paging_token": nil},
		})
	})
	handler := func(w http.ResponseWriter, r *http.Request) {
		m.mu.Lock()
		defer m.mu.Unlock()
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/v2/compute_templates/":
			// A create through the provider names its entries; the backend stores them
			// and, like the real one, returns only the ids (never the name).
			raw, _ := io.ReadAll(r.Body)
			var req struct {
				Name   string         `json:"name"`
				Config map[string]any `json:"config"`
			}
			_ = json.Unmarshal(raw, &req)
			entries := []map[string]any{}
			sent, _ := req.Config["deployment_configs"].([]any)
			for i, e := range sent {
				entry, _ := e.(map[string]any)
				id := idOnlyResources[0].id // an unnamed primary is the default resource
				if name, _ := entry["cloud_deployment"].(string); name != "" {
					id = idForName(name)
				} else if i > 0 {
					t.Errorf("mock: unnamed non-primary entry %d", i)
				}
				entries = append(entries, idOnlyEntry(id))
			}
			rec := idOnlyRecord(entries...)
			rec["name"] = req.Name
			m.record = rec
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{"result": rec})
		case r.Method == http.MethodGet && m.record != nil:
			_ = json.NewEncoder(w).Encode(map[string]any{"result": m.record})
		case r.Method == http.MethodPost: // archive
			w.WriteHeader(http.StatusNoContent)
		default:
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]any{"detail": "not found"}})
		}
	}
	mux.HandleFunc("/api/v2/compute_templates/", handler)
	mux.HandleFunc("/api/v2/compute_templates", handler)

	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	return server, m
}

func idOnlyConfig(serverURL, extra string) string {
	return testAccProviderBlock(serverURL) + fmt.Sprintf(`
resource "anyscale_compute_config" "test" {
  name     = "tfacc-idonly"
  cloud_id = %q
%s
  head_node = {
    instance_type = "m5.large"
  }
}
`, idOnlyCloudID, extra)
}

// Test A: what import actually recovered. Cold import of a raw two-entry config
// must place the entries by resolved name: the first is primary, the second an
// additional resource. The resolved primary name is not written to the top-level
// cloud_resource: an unnamed primary is exactly what the provider writes when
// config omits cloud_resource, so recording it would make import plan an
// in-place change.
func TestAccComputeConfigResource_ImportResolvesResourceIDOnlyEntries_MockServer(t *testing.T) {
	SkipIfNotAcceptanceTest(t)

	server, _ := newIDOnlyMock(t, idOnlyRecord(idOnlyEntry("cldrsrc_aaa"), idOnlyEntry("cldrsrc_bbb")))
	cfg := idOnlyConfig(server.URL, "")

	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: ProtoV6ProviderFactories,
		Steps: []resource.TestStep{{
			ResourceName:       "anyscale_compute_config.test",
			ImportState:        true,
			ImportStateId:      "cpt_idonly",
			ImportStatePersist: true,
			Config:             cfg,
			ImportStateCheck: func(states []*terraform.InstanceState) error {
				if len(states) != 1 {
					return fmt.Errorf("expected 1 imported state, got %d", len(states))
				}
				a := states[0].Attributes
				if v, ok := a["cloud_resource"]; ok && v != "" {
					return fmt.Errorf("cloud_resource = %q, want unset: the resolved primary name is only used to place the entries", v)
				}
				if a["additional_resources.#"] != "1" || a["additional_resources.0.cloud_resource"] != "res-b" {
					return fmt.Errorf("additional_resources = %v, want one entry named res-b", a)
				}
				return nil
			},
		}},
	})
}

// A raw single-entry config keeps importing with no top-level cloud_resource:
// the default resource is implied, and recovering a name here would plan an
// in-place change for the common config that never sets it.
func TestAccComputeConfigResource_ImportSingleResourceIDOnlyEntryStaysUnset_MockServer(t *testing.T) {
	SkipIfNotAcceptanceTest(t)

	server, _ := newIDOnlyMock(t, idOnlyRecord(idOnlyEntry("cldrsrc_aaa")))

	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: ProtoV6ProviderFactories,
		Steps: []resource.TestStep{{
			ResourceName:       "anyscale_compute_config.test",
			ImportState:        true,
			ImportStateId:      "cpt_idonly",
			ImportStatePersist: true,
			Config:             idOnlyConfig(server.URL, ""),
			ImportStateCheck: func(states []*terraform.InstanceState) error {
				if v, ok := states[0].Attributes["cloud_resource"]; ok && v != "" {
					return fmt.Errorf("cloud_resource = %q, want unset for a single-entry config", v)
				}
				return nil
			},
		}},
	})
}

// An id that is not a resource of the cloud is an error that names it.
func TestAccComputeConfigResource_ImportUnresolvableResourceIDNamesIt_MockServer(t *testing.T) {
	SkipIfNotAcceptanceTest(t)

	server, _ := newIDOnlyMock(t, idOnlyRecord(idOnlyEntry("cldrsrc_aaa"), idOnlyEntry("cldrsrc_gone")))

	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: ProtoV6ProviderFactories,
		Steps: []resource.TestStep{{
			ResourceName:  "anyscale_compute_config.test",
			ImportState:   true,
			ImportStateId: "cpt_idonly",
			Config:        idOnlyConfig(server.URL, ""),
			ExpectError:   regexp.MustCompile(`cldrsrc_gone`),
		}},
	})
}

// Test B: planning against the shape such a config has in state. Two Config-only
// steps (state carries forward): the backend returns only ids, so Create and
// every Read must resolve names, and the second step must plan clean - with the
// top-level cloud_resource set, and with it omitted (resolved only to place the
// entries, so state must keep it null).
func TestAccComputeConfigResource_ResourceIDOnlyEntriesPlanClean_MockServer(t *testing.T) {
	SkipIfNotAcceptanceTest(t)

	for name, extra := range map[string]string{
		"top_level_set":     `  cloud_resource = "res-a"`,
		"top_level_omitted": ``,
	} {
		t.Run(name, func(t *testing.T) {
			server, _ := newIDOnlyMock(t, nil)
			cfg := idOnlyConfig(server.URL, extra+`
  additional_resources = [
    {
      cloud_resource = "res-b"
      head_node = {
        instance_type = "m5.large"
      }
    }
  ]`)
			resource.Test(t, resource.TestCase{
				ProtoV6ProviderFactories: ProtoV6ProviderFactories,
				Steps: []resource.TestStep{
					{Config: cfg},
					{
						Config: cfg,
						ConfigPlanChecks: resource.ConfigPlanChecks{
							PreApply: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()},
						},
					},
				},
			})
		})
	}
}

// The data source reads the same raw shape: with two id-only entries it used to
// fail as ambiguous, and now reports the resolved names.
func TestAccComputeConfigDataSource_ResolvesResourceIDOnlyEntries_MockServer(t *testing.T) {
	SkipIfNotAcceptanceTest(t)

	server, _ := newIDOnlyMock(t, idOnlyRecord(idOnlyEntry("cldrsrc_aaa"), idOnlyEntry("cldrsrc_bbb")))

	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: ProtoV6ProviderFactories,
		Steps: []resource.TestStep{{
			Config: testAccProviderBlock(server.URL) + `
data "anyscale_compute_config" "test" {
  id = "cpt_idonly"
}
`,
			Check: resource.ComposeTestCheckFunc(
				resource.TestCheckResourceAttr("data.anyscale_compute_config.test", "cloud_resource", "res-a"),
				resource.TestCheckResourceAttr("data.anyscale_compute_config.test", "additional_resources.#", "1"),
				resource.TestCheckResourceAttr("data.anyscale_compute_config.test", "additional_resources.0.cloud_resource", "res-b"),
			),
		}},
	})
}
