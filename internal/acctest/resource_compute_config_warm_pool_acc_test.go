package acctest

// A node names a warm pool by name in warm_pool. The API stores and echoes the name on the
// node, and omits the key when unset (the wire shape in the spec's ComputeNodeType and
// WorkerNodeType). The mock below echoes the submitted config the same way and records what the
// provider sent, so a test can assert the request as well as the state.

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
	"github.com/hashicorp/terraform-plugin-testing/terraform"
)

type ccWarmPoolMock struct {
	mu     sync.Mutex
	record map[string]any
	// lastSent is the config of the last POST.
	lastSent map[string]any
	// echoPool, when set, is added as warm_pool to every stored node, as if the API had applied a
	// pool the config did not name.
	echoPool string
}

// setWarmPool adds warm_pool to the head and worker nodes of cfg, both under the top level and
// under every deployment_configs entry.
func setWarmPool(cfg map[string]any, pool string) {
	nodes := func(c map[string]any) {
		if h, ok := c["head_node_type"].(map[string]any); ok {
			h["warm_pool"] = pool
		}
		if ws, ok := c["worker_node_types"].([]any); ok {
			for _, w := range ws {
				if wm, ok := w.(map[string]any); ok {
					wm["warm_pool"] = pool
				}
			}
		}
	}
	nodes(cfg)
	if dcs, ok := cfg["deployment_configs"].([]any); ok {
		for _, d := range dcs {
			if dc, ok := d.(map[string]any); ok {
				nodes(dc)
			}
		}
	}
}

func newCCWarmPoolMock(t *testing.T, seed map[string]any) (*httptest.Server, *ccWarmPoolMock) {
	t.Helper()
	m := &ccWarmPoolMock{record: seed}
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
			m.lastSent = req.Config
			if m.echoPool != "" {
				setWarmPool(req.Config, m.echoPool)
			}
			m.record = map[string]any{
				"id": "cpt_warmpool", "name": req.Name, "version": 1,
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

// sentNodeWarmPool returns the warm_pool key of the head node or of worker 0 in the last POST,
// and whether the key was present at all.
func (m *ccWarmPoolMock) sentNodeWarmPool(head bool) (string, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var node map[string]any
	if head {
		node, _ = m.lastSent["head_node_type"].(map[string]any)
	} else if ws, ok := m.lastSent["worker_node_types"].([]any); ok && len(ws) > 0 {
		node, _ = ws[0].(map[string]any)
	}
	v, present := node["warm_pool"]
	s, _ := v.(string)
	return s, present
}

func ccWarmPoolConfig(serverURL, headPool, workerPool string) string {
	attr := func(pool string) string {
		if pool == "" {
			return ""
		}
		return fmt.Sprintf("warm_pool = %q", pool)
	}
	return testAccProviderBlock(serverURL) + fmt.Sprintf(`
resource "anyscale_compute_config" "test" {
  name     = "tfacc-warmpool"
  cloud_id = "cld_mock_warmpool"

  head_node = {
    instance_type = "m5.large"
    %s
  }

  worker_nodes = [{
    instance_type = "m5.xlarge"
    min_nodes     = 0
    max_nodes     = 2
    %s
  }]
}
`, attr(headPool), attr(workerPool))
}

// warm_pool is sent on the head and the worker exactly when set, stays in state, plans clean, and
// a changed name is an in-place update that sends the new name.
func TestAccComputeConfigResource_WarmPool_MockServer(t *testing.T) {
	t.Parallel()
	SkipIfNotAcceptanceTest(t)
	server, m := newCCWarmPoolMock(t, nil)
	sent := func(head bool, want string, wantPresent bool) resource.TestCheckFunc {
		return func(*terraform.State) error {
			got, present := m.sentNodeWarmPool(head)
			if got != want || present != wantPresent {
				return fmt.Errorf("sent warm_pool (head=%v) = %q present=%v, want %q present=%v", head, got, present, want, wantPresent)
			}
			return nil
		}
	}
	const res = "anyscale_compute_config.test"
	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: ProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				Config: ccWarmPoolConfig(server.URL, "head-pool", "gpu-pool"),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr(res, "head_node.warm_pool", "head-pool"),
					resource.TestCheckResourceAttr(res, "worker_nodes.0.warm_pool", "gpu-pool"),
					sent(true, "head-pool", true),
					sent(false, "gpu-pool", true),
				),
			},
			{
				Config: ccWarmPoolConfig(server.URL, "head-pool", "other-pool"),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr(res, "worker_nodes.0.warm_pool", "other-pool"),
					sent(false, "other-pool", true),
				),
			},
			{
				// Removing the attribute omits the key rather than sending an empty name.
				Config: ccWarmPoolConfig(server.URL, "", ""),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckNoResourceAttr(res, "head_node.warm_pool"),
					resource.TestCheckNoResourceAttr(res, "worker_nodes.0.warm_pool"),
					sent(true, "", false),
					sent(false, "", false),
				),
			},
		},
	})
}

func ccWarmPoolSeed() map[string]any {
	return map[string]any{
		"id": "cpt_warmpool", "name": "tfacc-warmpool", "version": 1,
		"created_at": "2026-12-10T00:00:00Z", "last_modified_at": "2026-12-10T00:00:00Z",
		"archived_at": nil,
		"config": map[string]any{
			"cloud_id":       "cld_mock_warmpool",
			"head_node_type": map[string]any{"name": "head", "instance_type": "m5.large", "warm_pool": "head-pool"},
			"worker_node_types": []any{map[string]any{
				"name": "m5.xlarge", "instance_type": "m5.xlarge", "min_workers": 0, "max_workers": 2,
				"warm_pool": "gpu-pool",
			}},
		},
	}
}

// Import recovers warm_pool, a plain user input the API echoes, and the config that sets it then
// plans clean.
func TestAccComputeConfigResource_WarmPoolImport_MockServer(t *testing.T) {
	t.Parallel()
	SkipIfNotAcceptanceTest(t)
	server, _ := newCCWarmPoolMock(t, ccWarmPoolSeed())
	cfg := ccWarmPoolConfig(server.URL, "head-pool", "gpu-pool")

	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: ProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				ResourceName: "anyscale_compute_config.test", ImportState: true, ImportStateId: "cpt_warmpool",
				ImportStatePersist: true, Config: cfg,
				ImportStateCheck: func(states []*terraform.InstanceState) error {
					a := states[0].Attributes
					if a["head_node.warm_pool"] != "head-pool" || a["worker_nodes.0.warm_pool"] != "gpu-pool" {
						return fmt.Errorf("import recovered head=%q worker=%q, want head-pool and gpu-pool", a["head_node.warm_pool"], a["worker_nodes.0.warm_pool"])
					}
					return nil
				},
			},
			{Config: cfg, PlanOnly: true},
		},
	})
}

// The data source reports warm_pool on the head and the workers.
func TestAccComputeConfigDataSource_WarmPool_MockServer(t *testing.T) {
	t.Parallel()
	SkipIfNotAcceptanceTest(t)
	server, _ := newCCWarmPoolMock(t, ccWarmPoolSeed())

	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: ProtoV6ProviderFactories,
		Steps: []resource.TestStep{{
			Config: testAccProviderBlock(server.URL) + `
data "anyscale_compute_config" "test" {
  id = "cpt_warmpool"
}
`,
			Check: resource.ComposeAggregateTestCheckFunc(
				resource.TestCheckResourceAttr("data.anyscale_compute_config.test", "head_node.warm_pool", "head-pool"),
				resource.TestCheckResourceAttr("data.anyscale_compute_config.test", "worker_nodes.0.warm_pool", "gpu-pool"),
			),
		}},
	})
}

// sentAdditionalNodeWarmPool returns warm_pool on the head or worker 0 of the deployment_configs
// entry named entry in the last POST.
func (m *ccWarmPoolMock) sentAdditionalNodeWarmPool(entry string, head bool) (string, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	dcs, _ := m.lastSent["deployment_configs"].([]any)
	for _, d := range dcs {
		dc, _ := d.(map[string]any)
		if dc["cloud_deployment"] != entry {
			continue
		}
		var node map[string]any
		if head {
			node, _ = dc["head_node_type"].(map[string]any)
		} else if ws, ok := dc["worker_node_types"].([]any); ok && len(ws) > 0 {
			node, _ = ws[0].(map[string]any)
		}
		v, present := node["warm_pool"]
		s, _ := v.(string)
		return s, present
	}
	return "", false
}

func ccWarmPoolAdditionalConfig(serverURL, pool string) string {
	return testAccProviderBlock(serverURL) + fmt.Sprintf(`
resource "anyscale_compute_config" "test" {
  name           = "tfacc-warmpool"
  cloud_id       = "cld_mock_warmpool"
  cloud_resource = "res-a"

  head_node = {
    instance_type = "m5.large"
  }

  additional_resources = [{
    cloud_resource = "res-b"

    head_node = {
      instance_type = "m5.large"
      warm_pool     = %[1]q
    }

    worker_nodes = [{
      instance_type = "m5.xlarge"
      min_nodes     = 0
      max_nodes     = 2
      warm_pool     = %[1]q
    }]
  }]
}
`, pool)
}

// warm_pool on the nodes of an additional_resources entry is sent on that entry's head and
// worker and read back into state.
func TestAccComputeConfigResource_WarmPoolAdditionalResources_MockServer(t *testing.T) {
	t.Parallel()
	SkipIfNotAcceptanceTest(t)
	server, m := newCCWarmPoolMock(t, nil)
	sent := func(head bool, want string) resource.TestCheckFunc {
		return func(*terraform.State) error {
			if got, present := m.sentAdditionalNodeWarmPool("res-b", head); got != want || !present {
				return fmt.Errorf("sent warm_pool (additional head=%v) = %q present=%v, want %q", head, got, present, want)
			}
			return nil
		}
	}
	const res = "anyscale_compute_config.test"
	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: ProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				Config: ccWarmPoolAdditionalConfig(server.URL, "extra-pool"),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr(res, "additional_resources.0.head_node.warm_pool", "extra-pool"),
					resource.TestCheckResourceAttr(res, "additional_resources.0.worker_nodes.0.warm_pool", "extra-pool"),
					sent(true, "extra-pool"),
					sent(false, "extra-pool"),
				),
			},
		},
	})
}

// ValidateConfig reaches the nodes of additional_resources entries: a bad warm_pool name there
// fails at plan time with the nested path, not at apply.
func TestAccComputeConfigResource_WarmPoolAdditionalResourcesValidated_MockServer(t *testing.T) {
	t.Parallel()
	SkipIfNotAcceptanceTest(t)
	server, _ := newCCWarmPoolMock(t, nil)
	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: ProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				Config:      ccWarmPoolAdditionalConfig(server.URL, "Bad_Pool"),
				PlanOnly:    true,
				ExpectError: regexp.MustCompile(`(?s)Invalid warm_pool.*warm pool name`),
			},
			{
				Config:      ccWarmPoolAdditionalConfig(server.URL, ""),
				PlanOnly:    true,
				ExpectError: regexp.MustCompile(`Invalid warm_pool`),
			},
		},
	})
}

// A warm_pool the API returns on a node the config does not name it on is not drift: state keeps
// null, and the plan stays empty.
func TestAccComputeConfigResource_WarmPoolOmittedStaysNull_MockServer(t *testing.T) {
	t.Parallel()
	SkipIfNotAcceptanceTest(t)
	server, m := newCCWarmPoolMock(t, nil)
	m.echoPool = "api-applied-pool"
	const res = "anyscale_compute_config.test"
	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: ProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				Config: ccWarmPoolConfig(server.URL, "", ""),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckNoResourceAttr(res, "head_node.warm_pool"),
					resource.TestCheckNoResourceAttr(res, "worker_nodes.0.warm_pool"),
				),
			},
			{
				Config:   ccWarmPoolConfig(server.URL, "", ""),
				PlanOnly: true,
			},
		},
	})
}
