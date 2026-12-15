package acctest

// The backend's check_gpu_accelerator_consistency now accepts an accelerator set in
// required_labels (`in(L4, A10G)`), stores it as `in(A10G,L4)`, and accepts a GPU count beside
// required_resources.accelerator alone. Older backends do none of that. The mock backend below
// models both: "new" normalizes sets, refuses a label that disagrees with the accelerator alias,
// accepts the alias as a model source and returns an all-null required_resources as unset;
// "old" does none of those and refuses a GPU count whose only model is the alias.

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
)

const acceleratorLabelKey = "ray.io/accelerator-type"

// canonicalSet is the backend's stored form of an accelerator set value.
func canonicalSet(v string) string {
	if !strings.HasPrefix(v, "in(") || !strings.HasSuffix(v, ")") {
		return v
	}
	names := strings.Split(strings.TrimSuffix(strings.TrimPrefix(v, "in("), ")"), ",")
	for i := range names {
		names[i] = strings.TrimSpace(names[i])
	}
	if len(names) == 1 {
		return names[0]
	}
	sort.Strings(names)
	return "in(" + strings.Join(names, ",") + ")"
}

type acceleratorMock struct {
	mu     sync.Mutex
	record map[string]any
}

// storeNode applies the backend's node rules to one head/worker node and returns an error message
// when it refuses the node.
func storeNode(node map[string]any, newBackend bool) string {
	if node == nil {
		return ""
	}
	reqLabels, _ := node["required_labels"].(map[string]any)
	labels, _ := node["labels"].(map[string]any)
	rr, _ := node["required_resources"].(map[string]any)
	label, _ := reqLabels[acceleratorLabelKey].(string)
	if label == "" {
		label, _ = labels[acceleratorLabelKey].(string)
	}
	accel, _ := rr["accelerator"].(string)
	gpu, _ := rr["gpu"].(float64)

	if newBackend {
		if rr != nil {
			allNull := true
			for _, v := range rr {
				if v != nil {
					allNull = false
				}
			}
			if allNull {
				node["required_resources"] = nil
			}
		}
		if set, _ := reqLabels[acceleratorLabelKey].(string); strings.HasPrefix(set, "in(") {
			reqLabels[acceleratorLabelKey] = canonicalSet(set)
			set = canonicalSet(set)
			if strings.HasPrefix(set, "in(") && accel != "" {
				return "required_resources.accelerator may not be set beside the set in required_labels"
			}
			label = set
		}
		if accel != "" && label != "" && !strings.HasPrefix(label, "in(") && accel != label {
			return "required_resources.accelerator disagrees with " + acceleratorLabelKey
		}
		if label == "" {
			label = accel
		}
	}
	if label != "" && gpu <= 0 {
		return "you must also specify 'GPU' count in 'required_resources'"
	}
	if gpu > 0 && label == "" {
		return "you must also specify an accelerator type in 'required_labels'"
	}
	return ""
}

func newAcceleratorMock(t *testing.T, newBackend bool, seed map[string]any) (*httptest.Server, *acceleratorMock) {
	t.Helper()
	m := &acceleratorMock{record: seed}
	mux := http.NewServeMux()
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
			raw, _ := io.ReadAll(r.Body)
			var req struct {
				Name   string         `json:"name"`
				Config map[string]any `json:"config"`
			}
			_ = json.Unmarshal(raw, &req)
			nodes := []map[string]any{}
			if head, ok := req.Config["head_node_type"].(map[string]any); ok {
				nodes = append(nodes, head)
			}
			if workers, ok := req.Config["worker_node_types"].([]any); ok {
				for _, w := range workers {
					if wn, ok := w.(map[string]any); ok {
						nodes = append(nodes, wn)
					}
				}
			}
			for _, n := range nodes {
				if msg := storeNode(n, newBackend); msg != "" {
					w.WriteHeader(http.StatusUnprocessableEntity)
					_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]any{"detail": msg}})
					return
				}
			}
			m.record = map[string]any{
				"id": "cpt_accel", "name": req.Name, "version": 1,
				"created_at": "2026-12-10T00:00:00Z", "last_modified_at": "2026-12-10T00:00:00Z",
				"archived_at": nil, "config": req.Config,
			}
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{"result": m.record})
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

// acceleratorConfig renders a head node with the given extra head_node attributes.
func acceleratorConfig(serverURL, headExtra string) string {
	return testAccProviderBlock(serverURL) + fmt.Sprintf(`
resource "anyscale_compute_config" "test" {
  name     = "tfacc-accel"
  cloud_id = "cld_mock_accel"

  head_node = {
    instance_type = "g5.xlarge"
%s
  }
}
`, headExtra)
}

func setLabelHead(set string) string {
	return fmt.Sprintf(`
    required_labels = { "ray.io/accelerator-type" = %q }
    required_resources = {
      gpu = 1
    }
`, set)
}

const resName = "anyscale_compute_config.test"

// A set the backend stores as `in(A10G,L4)` reads back in that form. The configured spelling must
// stay in state with no diff, a reordered spelling of the same set plans no change, and a
// malformed spelling does plan a change.
func TestAccComputeConfigResource_AcceleratorSetReadBackNormalized_MockServer(t *testing.T) {
	t.Parallel()
	SkipIfNotAcceptanceTest(t)
	server, m := newAcceleratorMock(t, true, nil)

	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: ProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				Config: acceleratorConfig(server.URL, setLabelHead("in(L4, A10G)")),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr(resName, "head_node.required_labels.ray.io/accelerator-type", "in(L4, A10G)"),
					func(*terraform.State) error {
						m.mu.Lock()
						defer m.mu.Unlock()
						cfg := m.record["config"].(map[string]any)
						got := cfg["head_node_type"].(map[string]any)["required_labels"].(map[string]any)[acceleratorLabelKey]
						if got != "in(A10G,L4)" {
							return fmt.Errorf("mock stored %v, want in(A10G,L4): the mock must carry the normalized form", got)
						}
						return nil
					},
				),
			},
			{
				// Reordered spelling of the same set.
				Config:   acceleratorConfig(server.URL, setLabelHead("in(A10G, L4)")),
				PlanOnly: true,
			},
			{
				// A two-space spelling is malformed: the backend splitter allows one space
				// after a comma. It must plan a change so the API answers it.
				Config:             acceleratorConfig(server.URL, setLabelHead("in(A10G,  L4)")),
				PlanOnly:           true,
				ExpectNonEmptyPlan: true,
			},
		},
	})
}

// A set stored in canonical form and imported into a config that spells it differently plans no
// change. The Config step reads the persisted import state.
func TestAccComputeConfigResource_AcceleratorSetImportNoDiff_MockServer(t *testing.T) {
	t.Parallel()
	SkipIfNotAcceptanceTest(t)
	seed := map[string]any{
		"id": "cpt_accel", "name": "tfacc-accel", "version": 1,
		"created_at": "2026-12-10T00:00:00Z", "last_modified_at": "2026-12-10T00:00:00Z",
		"archived_at": nil,
		"config": map[string]any{
			"cloud_id": "cld_mock_accel",
			"head_node_type": map[string]any{
				"name": "head", "instance_type": "g5.xlarge",
				"required_labels":    map[string]any{acceleratorLabelKey: "in(A10G,L4)"},
				"required_resources": map[string]any{"gpu": 1},
			},
		},
	}
	server, _ := newAcceleratorMock(t, true, seed)
	cfg := acceleratorConfig(server.URL, setLabelHead("in(L4, A10G)"))

	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: ProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				ResourceName: resName, ImportState: true, ImportStateId: "cpt_accel",
				ImportStatePersist: true, Config: cfg,
			},
			{Config: cfg, PlanOnly: true},
		},
	})
}

// GPU count beside required_resources.accelerator alone is not rejected at plan time. A newer
// backend accepts it.
func TestAccComputeConfigResource_AcceleratorAliasAloneNewBackend_MockServer(t *testing.T) {
	t.Parallel()
	SkipIfNotAcceptanceTest(t)
	server, _ := newAcceleratorMock(t, true, nil)
	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: ProtoV6ProviderFactories,
		Steps: []resource.TestStep{{
			Config: acceleratorConfig(server.URL, `
    required_resources = {
      gpu         = 1
      accelerator = "L4"
    }
`),
			Check: resource.TestCheckResourceAttr(resName, "head_node.required_resources.accelerator", "L4"),
		}},
	})
}

// An older backend refuses the same config; the answer comes from the API at apply, not from a
// plan-time rejection.
func TestAccComputeConfigResource_AcceleratorAliasAloneOldBackend_MockServer(t *testing.T) {
	t.Parallel()
	SkipIfNotAcceptanceTest(t)
	server, _ := newAcceleratorMock(t, false, nil)
	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: ProtoV6ProviderFactories,
		Steps: []resource.TestStep{{
			Config: acceleratorConfig(server.URL, `
    required_resources = {
      gpu         = 1
      accelerator = "L4"
    }
`),
			ExpectError: regexp.MustCompile(`must also specify an\s+accelerator type`),
		}},
	})
}

// A set with no GPU count still fails at plan time: every backend refuses it.
func TestAccComputeConfigResource_AcceleratorSetWithoutGPUFailsPlan_MockServer(t *testing.T) {
	t.Parallel()
	SkipIfNotAcceptanceTest(t)
	server, _ := newAcceleratorMock(t, true, nil)
	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: ProtoV6ProviderFactories,
		Steps: []resource.TestStep{{
			Config: acceleratorConfig(server.URL, `
    required_labels = { "ray.io/accelerator-type" = "in(A10G, L4)" }
`),
			PlanOnly:    true,
			ExpectError: regexp.MustCompile(`Missing GPU Count for Accelerator Type`),
		}},
	})
}

// A respelled set beside a real change still plans the update: the plan is collapsed to state
// only when the respelling is the whole difference.
func TestAccComputeConfigResource_AcceleratorSetRespelledWithRealChange_MockServer(t *testing.T) {
	t.Parallel()
	SkipIfNotAcceptanceTest(t)
	server, _ := newAcceleratorMock(t, true, nil)
	cfg := func(set string, maxNodes int) string {
		return testAccProviderBlock(server.URL) + fmt.Sprintf(`
resource "anyscale_compute_config" "test" {
  name     = "tfacc-accel"
  cloud_id = "cld_mock_accel"

  head_node = {
    instance_type = "m5.large"
  }

  worker_nodes = [{
    instance_type   = "g5.xlarge"
    min_nodes       = 0
    max_nodes       = %d
    required_labels = { "ray.io/accelerator-type" = %q }
    required_resources = {
      gpu = 1
    }
  }]
}
`, maxNodes, set)
	}
	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: ProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{Config: cfg("in(L4, A10G)", 2)},
			{
				Config: cfg("in(A10G, L4)", 3),
				ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectResourceAction(resName, plancheck.ResourceActionUpdate),
				}},
			},
		},
	})
}

// The backend stores a one-name set `in(L4)` as the bare name L4, so the two spellings are the
// same selector: applying either and planning the other changes nothing.
func TestAccComputeConfigResource_AcceleratorSingleNameSet_MockServer(t *testing.T) {
	t.Parallel()
	SkipIfNotAcceptanceTest(t)
	server, _ := newAcceleratorMock(t, true, nil)

	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: ProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{Config: acceleratorConfig(server.URL, setLabelHead("L4"))},
			{Config: acceleratorConfig(server.URL, setLabelHead("in(L4)")), PlanOnly: true},
		},
	})
	server2, _ := newAcceleratorMock(t, true, nil)
	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: ProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			// The read-back is L4, not the configured in(L4): no inconsistent result.
			{Config: acceleratorConfig(server2.URL, setLabelHead("in(L4)"))},
			{Config: acceleratorConfig(server2.URL, setLabelHead("L4")), PlanOnly: true},
		},
	})
}
