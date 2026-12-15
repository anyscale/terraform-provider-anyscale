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
	"strings"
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
	// lastSentPrimary is the cloud_deployment name on the primary entry of the
	// last POST (Create or Update), "" when the provider sent it unnamed.
	lastSentPrimary string
	// lastSentEntries is how many deployment_configs entries the last POST sent.
	lastSentEntries int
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

// newIDOnlyMock serves the default resource as res-c: is_default is on exactly
// one resource, and it is never the primary in the import tests, so a resolved
// primary is provably not the default.
func newIDOnlyMock(t *testing.T, seed map[string]any) (*httptest.Server, *idOnlyMock) {
	t.Helper()
	return newIDOnlyMockWithDefault(t, seed, "cldrsrc_ccc")
}

// newIDOnlyMockWithDefault serves is_default on defaultResourceID only.
func newIDOnlyMockWithDefault(t *testing.T, seed map[string]any, defaultResourceID string) (*httptest.Server, *idOnlyMock) {
	t.Helper()
	return newIDOnlyMockFull(t, seed, defaultResourceID, http.StatusOK)
}

// newIDOnlyMockBrokenResources serves the compute config but fails the cloud
// resource list, like a transient 500 on /resources.
func newIDOnlyMockBrokenResources(t *testing.T, seed map[string]any) (*httptest.Server, *idOnlyMock) {
	t.Helper()
	return newIDOnlyMockFull(t, seed, "cldrsrc_ccc", http.StatusInternalServerError)
}

func newIDOnlyMockFull(t *testing.T, seed map[string]any, defaultResourceID string, resourcesStatus int) (*httptest.Server, *idOnlyMock) {
	t.Helper()
	m := &idOnlyMock{record: seed}
	mux := http.NewServeMux()

	mux.HandleFunc("/api/v2/clouds/"+idOnlyCloudID+"/resources", func(w http.ResponseWriter, r *http.Request) {
		if resourcesStatus != http.StatusOK {
			w.WriteHeader(resourcesStatus)
			_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]any{"detail": "resource list unavailable"}})
			return
		}
		results := make([]any, 0, len(idOnlyResources))
		for _, res := range idOnlyResources {
			results = append(results, map[string]any{
				"cloud_resource_id": res.id, "name": res.name, "is_default": res.id == defaultResourceID, "compute_stack": "VM",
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
			m.lastSentEntries = len(sent)
			m.lastSentPrimary = ""
			if len(sent) > 0 {
				if first, ok := sent[0].(map[string]any); ok {
					m.lastSentPrimary, _ = first["cloud_deployment"].(string)
				}
			}
			for i, e := range sent {
				entry, _ := e.(map[string]any)
				id := defaultResourceID // an unnamed primary is the cloud's default resource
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
// additional resource. The primary here is not the cloud's default, so its
// name is recorded as the top-level cloud_resource: an unnamed primary is what
// the provider writes when config omits cloud_resource, so leaving it unset
// would silently move the primary to the default on the first update.
func TestAccComputeConfigResource_ImportResolvesResourceIDOnlyEntries_MockServer(t *testing.T) {
	t.Parallel()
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
				if a["cloud_resource"] != "res-a" {
					return fmt.Errorf("cloud_resource = %q, want %q: a non-default primary must be recorded", a["cloud_resource"], "res-a")
				}
				if a["additional_resources.#"] != "1" || a["additional_resources.0.cloud_resource"] != "res-b" {
					return fmt.Errorf("additional_resources = %v, want one entry named res-b", a)
				}
				return nil
			},
		}},
	})
}

// A raw single-entry config whose resource is not the cloud's default records
// the resolved name: leaving it unset would make the next update send the
// primary unnamed, which the backend resolves to the default - a silent move.
func TestAccComputeConfigResource_ImportSingleResourceIDOnlyEntryRecordsNonDefault_MockServer(t *testing.T) {
	t.Parallel()
	SkipIfNotAcceptanceTest(t)

	server, _ := newIDOnlyMock(t, idOnlyRecord(idOnlyEntry("cldrsrc_bbb")))

	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: ProtoV6ProviderFactories,
		Steps: []resource.TestStep{{
			ResourceName:       "anyscale_compute_config.test",
			ImportState:        true,
			ImportStateId:      "cpt_idonly",
			ImportStatePersist: true,
			Config:             idOnlyConfig(server.URL, ""),
			ImportStateCheck: func(states []*terraform.InstanceState) error {
				if a := states[0].Attributes; a["cloud_resource"] != "res-b" {
					return fmt.Errorf("cloud_resource = %q, want %q for a single-entry non-default primary", a["cloud_resource"], "res-b")
				}
				return nil
			},
		}},
	})
}

// A single-entry config whose resource is the cloud's default keeps importing
// with no top-level cloud_resource: that is exactly what an unset value means,
// so the common config that omits it plans clean.
func TestAccComputeConfigResource_ImportSingleResourceIDOnlyEntryStaysUnset_MockServer(t *testing.T) {
	t.Parallel()
	SkipIfNotAcceptanceTest(t)

	server, _ := newIDOnlyMockWithDefault(t, idOnlyRecord(idOnlyEntry("cldrsrc_aaa")), "cldrsrc_aaa")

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
					return fmt.Errorf("cloud_resource = %q, want unset for a single-entry config on the default resource", v)
				}
				return nil
			},
		}},
	})
}

// Two entries whose primary is the cloud's default keep importing with no
// top-level cloud_resource; only the additional entry is placed.
func TestAccComputeConfigResource_ImportDefaultResourceIDOnlyEntriesStayUnset_MockServer(t *testing.T) {
	t.Parallel()
	SkipIfNotAcceptanceTest(t)

	server, _ := newIDOnlyMockWithDefault(t, idOnlyRecord(idOnlyEntry("cldrsrc_aaa"), idOnlyEntry("cldrsrc_bbb")), "cldrsrc_aaa")

	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: ProtoV6ProviderFactories,
		Steps: []resource.TestStep{{
			ResourceName:       "anyscale_compute_config.test",
			ImportState:        true,
			ImportStateId:      "cpt_idonly",
			ImportStatePersist: true,
			Config:             idOnlyConfig(server.URL, ""),
			ImportStateCheck: func(states []*terraform.InstanceState) error {
				a := states[0].Attributes
				if v, ok := a["cloud_resource"]; ok && v != "" {
					return fmt.Errorf("cloud_resource = %q, want unset when the primary is the default resource", v)
				}
				if a["additional_resources.#"] != "1" || a["additional_resources.0.cloud_resource"] != "res-b" {
					return fmt.Errorf("additional_resources = %v, want one entry named res-b", a)
				}
				return nil
			},
		}},
	})
}

// An id that is not a resource of the cloud is an error that names it.
func TestAccComputeConfigResource_ImportUnresolvableResourceIDNamesIt_MockServer(t *testing.T) {
	t.Parallel()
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

// A single-entry config whose id is not a resource of the cloud fails the
// import naming the id, the same as the multi-entry path: leaving it unset
// would mean "the default resource", the silent-move hazard.
func TestAccComputeConfigResource_ImportSingleUnresolvableResourceIDNamesIt_MockServer(t *testing.T) {
	t.Parallel()
	SkipIfNotAcceptanceTest(t)

	server, _ := newIDOnlyMock(t, idOnlyRecord(idOnlyEntry("cldrsrc_gone")))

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

// A failed cloud resource list fails the import rather than importing with a
// null cloud_resource, which would mean the default resource. Re-running is
// cheap; guessing is not.
func TestAccComputeConfigResource_ImportResourceLookupErrorFails_MockServer(t *testing.T) {
	t.Parallel()
	SkipIfNotAcceptanceTest(t)

	server, _ := newIDOnlyMockBrokenResources(t, idOnlyRecord(idOnlyEntry("cldrsrc_bbb")))

	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: ProtoV6ProviderFactories,
		Steps: []resource.TestStep{{
			ResourceName:  "anyscale_compute_config.test",
			ImportState:   true,
			ImportStateId: "cpt_idonly",
			Config:        idOnlyConfig(server.URL, ""),
			ExpectError:   regexp.MustCompile(`failed to list the resources of cloud`),
		}},
	})
}

// additionalResourcesBlock renders one additional_resources entry for name.
func additionalResourcesBlock(names ...string) string {
	var b strings.Builder
	b.WriteString("\n  additional_resources = [\n")
	for _, name := range names {
		b.WriteString("    {\n")
		b.WriteString("      cloud_resource = \"" + name + "\"\n")
		b.WriteString("      head_node = {\n")
		b.WriteString("        instance_type = \"m5.large\"\n")
		b.WriteString("      }\n")
		b.WriteString("    },\n")
	}
	b.WriteString("  ]")
	return b.String()
}

// Test B: planning against the shape such a config has in state. Two Config-only
// steps (state carries forward): the backend returns only ids, so Create and
// every Read must resolve names, and the second step must plan as expected.
func TestAccComputeConfigResource_ResourceIDOnlyEntriesPlanClean_MockServer(t *testing.T) {
	t.Parallel()
	SkipIfNotAcceptanceTest(t)

	// An explicit non-default primary round-trips: same config twice, no diff.
	t.Run("explicit_primary_is_clean", func(t *testing.T) {
		server, _ := newIDOnlyMock(t, nil)
		cfg := idOnlyConfig(server.URL, `  cloud_resource = "res-b"`+additionalResourcesBlock("res-c"))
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

	// A config that omits the top-level cloud_resource gets the default
	// resource, which unset already means, so it stays clean too.
	t.Run("omitted_default_primary_is_clean", func(t *testing.T) {
		server, _ := newIDOnlyMock(t, nil) // unnamed primary -> default res-c
		cfg := idOnlyConfig(server.URL, additionalResourcesBlock("res-b"))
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

	// Planning against an imported non-default primary: state holds res-b, and
	// a config that omits cloud_resource must show an in-place change rather
	// than silently dropping back to the default.
	t.Run("dropping_recorded_primary_plans_update", func(t *testing.T) {
		server, _ := newIDOnlyMock(t, nil)
		withPrimary := idOnlyConfig(server.URL, `  cloud_resource = "res-b"`+additionalResourcesBlock("res-a"))
		withoutPrimary := idOnlyConfig(server.URL, additionalResourcesBlock("res-a"))
		resource.Test(t, resource.TestCase{
			ProtoV6ProviderFactories: ProtoV6ProviderFactories,
			Steps: []resource.TestStep{
				{Config: withPrimary},
				// PlanOnly: Terraform cannot plan an empty plan here, and the
				// only difference from step 1 is the removed cloud_resource, so
				// the pending change is necessarily an in-place update of it.
				{
					Config:             withoutPrimary,
					PlanOnly:           true,
					ExpectNonEmptyPlan: true,
				},
			},
		})
	})
}

// An Update with cloud_resource set sends that name on the primary entry, so a
// recorded non-default primary survives a later version.
func TestAccComputeConfigResource_UpdateSendsPrimaryName_MockServer(t *testing.T) {
	t.Parallel()
	SkipIfNotAcceptanceTest(t)

	server, m := newIDOnlyMock(t, nil)
	step1 := idOnlyConfig(server.URL, `  cloud_resource = "res-b"`+additionalResourcesBlock("res-c"))
	step2 := idOnlyConfig(server.URL, `  cloud_resource = "res-b"`+additionalResourcesBlock("res-c", "res-a"))

	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: ProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{Config: step1},
			{
				Config: step2,
				Check: func(*terraform.State) error {
					m.mu.Lock()
					defer m.mu.Unlock()
					if m.lastSentPrimary != "res-b" {
						return fmt.Errorf("primary entry sent as cloud_deployment=%q, want %q", m.lastSentPrimary, "res-b")
					}
					if m.lastSentEntries != 3 {
						return fmt.Errorf("sent %d deployment_configs entries, want 3", m.lastSentEntries)
					}
					return nil
				},
			},
		},
	})
}

// The data source reads the same raw shape: with two id-only entries it used to
// fail as ambiguous, and now reports the resolved names.
func TestAccComputeConfigDataSource_ResolvesResourceIDOnlyEntries_MockServer(t *testing.T) {
	t.Parallel()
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

const idOnlyDataSourceConfig = `
data "anyscale_compute_config" "test" {
  id = "cpt_idonly"
}
`

// A single id-only entry on a non-default resource reports that resource's
// name: a null cloud_resource means "the cloud's primary resource", so leaving
// it null would misreport the config as targeting the default.
func TestAccComputeConfigDataSource_SingleResourceIDOnlyEntryNonDefault_MockServer(t *testing.T) {
	t.Parallel()
	SkipIfNotAcceptanceTest(t)

	server, _ := newIDOnlyMock(t, idOnlyRecord(idOnlyEntry("cldrsrc_bbb")))

	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: ProtoV6ProviderFactories,
		Steps: []resource.TestStep{{
			Config: testAccProviderBlock(server.URL) + idOnlyDataSourceConfig,
			Check:  resource.TestCheckResourceAttr("data.anyscale_compute_config.test", "cloud_resource", "res-b"),
		}},
	})
}

// A single id-only entry on the cloud's default resource stays null.
func TestAccComputeConfigDataSource_SingleResourceIDOnlyEntryDefault_MockServer(t *testing.T) {
	t.Parallel()
	SkipIfNotAcceptanceTest(t)

	server, _ := newIDOnlyMockWithDefault(t, idOnlyRecord(idOnlyEntry("cldrsrc_aaa")), "cldrsrc_aaa")

	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: ProtoV6ProviderFactories,
		Steps: []resource.TestStep{{
			Config: testAccProviderBlock(server.URL) + idOnlyDataSourceConfig,
			Check:  resource.TestCheckNoResourceAttr("data.anyscale_compute_config.test", "cloud_resource"),
		}},
	})
}

// A single id-only entry whose id is no longer a resource of the cloud (the
// config outlived it) does not fail the read: a data source refreshes on every
// plan, destroy included, so cloud_resource is null and a warning says why.
func TestAccComputeConfigDataSource_SingleResourceIDOnlyEntryDangling_MockServer(t *testing.T) {
	t.Parallel()
	SkipIfNotAcceptanceTest(t)

	server, _ := newIDOnlyMock(t, idOnlyRecord(idOnlyEntry("cldrsrc_gone")))

	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: ProtoV6ProviderFactories,
		Steps: []resource.TestStep{{
			Config: testAccProviderBlock(server.URL) + idOnlyDataSourceConfig,
			Check:  resource.TestCheckNoResourceAttr("data.anyscale_compute_config.test", "cloud_resource"),
		}},
	})
}

// A 403 on the cloud's resource list (a token without read access to the
// cloud) likewise leaves cloud_resource null rather than failing the read.
func TestAccComputeConfigDataSource_SingleResourceIDOnlyEntryForbiddenList_MockServer(t *testing.T) {
	t.Parallel()
	SkipIfNotAcceptanceTest(t)

	server, _ := newIDOnlyMockFull(t, idOnlyRecord(idOnlyEntry("cldrsrc_bbb")), "cldrsrc_ccc", http.StatusForbidden)

	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: ProtoV6ProviderFactories,
		Steps: []resource.TestStep{{
			Config: testAccProviderBlock(server.URL) + idOnlyDataSourceConfig,
			Check:  resource.TestCheckNoResourceAttr("data.anyscale_compute_config.test", "cloud_resource"),
		}},
	})
}
