package acctest

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
)

// This file closes the same framework-level gap for Compute Config that
// resource_cloud_c3_lifecycle_acc_test.go closes for Cloud (see that file's
// header comment): plan-emptiness and inconsistent-result-after-apply are
// terraform FRAMEWORK properties, not just properties of a mapping function.
// resource_compute_config_test.go's unit tests (nodeConfigToAPI etc.) are
// correct in isolation but cannot catch a regression in how the framework's
// plan modifiers, masking, and key-casing restoration interact through a real
// Create -> plan(empty) -> Update(new version) -> Import cycle. This runs
// that cycle through resource.Test backed by an httptest mock server (the
// provider's api_url points at it via testAccProviderBlock, shared with the
// Cloud lifecycle tests in this package) - no real cloud, no TF_ACC real-infra
// gate beyond the standard SkipIfNotAcceptanceTest, so it runs in ordinary CI.
//
// The mock deliberately reproduces two REAL, previously-hit hazards instead of
// echoing the request back idealized (see TestAccComputeConfigResource_
// InconsistentResultRegressions and restoreMapKeyCasing's doc comment for the
// real-API behavior this mirrors):
//   - resource-map keys come back lowercased ("CPU" configured -> "cpu"
//     returned), which restoreMapKeyCasing must repair or every refresh diffs.
//   - a worker group's name, left unset in config, comes back assigned by the
//     API (defaulted to instance_type), which must resolve the Unknown plan
//     value cleanly instead of tripping "provider produced inconsistent
//     result after apply".
// An echo-mock that just replayed the config would not exercise either path.

// mockComputeConfigServer serves a stateful, versioned compute-config
// backend: each POST bumps that name's version and mints a new config_id,
// mirroring the real API's immutable-per-version lifecycle (Update always
// creates a new version rather than patching in place).
type mockComputeConfigServer struct {
	mu       sync.Mutex
	versions map[string]int64          // name -> latest version minted
	records  map[string]map[string]any // config_id -> stored "result" body

	// createRequests captures the raw config object (pre-normalization) sent
	// on every Create/Update POST, in call order. Used by the single-resource
	// snapshot-diff regression test to assert the wire request shape never
	// changes for a plain single-resource config, independent of anything
	// this mock server does to the response.
	createRequests []map[string]any
}

func newMockComputeConfigServer(t *testing.T) *httptest.Server {
	t.Helper()
	server, _ := newMockComputeConfigServerWithState(t)
	return server
}

// newMockComputeConfigServerWithState is newMockComputeConfigServer but also
// returns the underlying state, for tests (e.g. the snapshot-diff regression)
// that need to inspect what the provider actually sent, not just drive a
// plan/apply cycle through the response side.
func newMockComputeConfigServerWithState(t *testing.T) (*httptest.Server, *mockComputeConfigServer) {
	t.Helper()
	state := &mockComputeConfigServer{
		versions: make(map[string]int64),
		records:  make(map[string]map[string]any),
	}
	mux := http.NewServeMux()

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
			state.handleCreate(t, w, r)
		case r.Method == http.MethodGet:
			state.handleGet(t, w, r)
		case r.Method == http.MethodPost:
			// /api/v2/compute_templates/{id}/archive
			state.handleArchive(w, r)
		default:
			t.Errorf("unexpected method %s on %s", r.Method, r.URL.Path)
		}
	}
	mux.HandleFunc("/api/v2/compute_templates/", computeTemplatesHandler)
	mux.HandleFunc("/api/v2/compute_templates", computeTemplatesHandler)

	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	return server, state
}

func (s *mockComputeConfigServer) handleCreate(t *testing.T, w http.ResponseWriter, r *http.Request) {
	t.Helper()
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

	s.mu.Lock()
	s.versions[req.Name]++
	version := s.versions[req.Name]
	s.createRequests = append(s.createRequests, req.Config)
	s.mu.Unlock()

	configID := fmt.Sprintf("cpt_mock_%s_v%d", req.Name, version)

	// Apply the two realistic hazards to whatever the request sent, rather
	// than echoing it back idealized.
	respConfig := applyServerNormalization(req.Config)

	record := map[string]any{
		"id":               configID,
		"name":             req.Name,
		"version":          version,
		"created_at":       "2026-01-01T00:00:00Z",
		"last_modified_at": "2026-01-01T00:00:00Z",
		"archived_at":      nil,
		"config":           respConfig,
	}

	s.mu.Lock()
	s.records[configID] = record
	s.mu.Unlock()

	w.WriteHeader(http.StatusCreated)
	_ = json.NewEncoder(w).Encode(map[string]any{"result": record})
}

func (s *mockComputeConfigServer) handleGet(t *testing.T, w http.ResponseWriter, r *http.Request) {
	t.Helper()
	configID := lastPathSegment(r.URL.Path)
	s.mu.Lock()
	record, ok := s.records[configID]
	s.mu.Unlock()
	if !ok {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(map[string]any{"result": record})
}

func (s *mockComputeConfigServer) handleArchive(w http.ResponseWriter, r *http.Request) {
	// path is /api/v2/compute_templates/{id}/archive
	path := r.URL.Path
	const suffix = "/archive"
	configID := lastPathSegment(path[:len(path)-len(suffix)])
	s.mu.Lock()
	if record, ok := s.records[configID]; ok {
		record["archived_at"] = "2026-01-01T01:00:00Z"
	}
	s.mu.Unlock()
	w.WriteHeader(http.StatusNoContent)
}

func lastPathSegment(path string) string {
	for i := len(path) - 1; i >= 0; i-- {
		if path[i] == '/' {
			return path[i+1:]
		}
	}
	return path
}

// applyServerNormalization mimics two documented real-API behaviors so the
// mock has teeth (see file header): lowercasing well-known resource-map keys,
// and defaulting an unset worker name to its instance_type.
func applyServerNormalization(config map[string]any) map[string]any {
	out := make(map[string]any, len(config))
	for k, v := range config {
		out[k] = v
	}

	deploymentConfigs, _ := out["deployment_configs"].([]any)
	for _, dcRaw := range deploymentConfigs {
		dc, ok := dcRaw.(map[string]any)
		if !ok {
			continue
		}
		if headNode, ok := dc["head_node_type"].(map[string]any); ok {
			lowercaseResourceKeys(headNode)
		}
		if workers, ok := dc["worker_node_types"].([]any); ok {
			for _, wRaw := range workers {
				worker, ok := wRaw.(map[string]any)
				if !ok {
					continue
				}
				lowercaseResourceKeys(worker)
				if name, _ := worker["name"].(string); name == "" {
					if it, _ := worker["instance_type"].(string); it != "" {
						worker["name"] = it
					}
				}
			}
		}
	}
	return out
}

func lowercaseResourceKeys(node map[string]any) {
	resources, ok := node["resources"].(map[string]any)
	if !ok {
		return
	}
	lowered := make(map[string]any, len(resources))
	for k, v := range resources {
		lc := k
		switch k {
		case "CPU", "GPU", "Memory", "Object_Store_Memory":
			lc = strings.ToLower(k)
		}
		lowered[lc] = v
	}
	node["resources"] = lowered
}

// TestAccComputeConfigResource_Lifecycle_MockServer proves the framework-level create
// -> apply -> plan(empty) -> update(new version) -> import lifecycle against
// a mock backend carrying the two hazards described in this file's header.
func TestAccComputeConfigResource_Lifecycle_MockServer(t *testing.T) {
	t.Parallel()
	SkipIfNotAcceptanceTest(t)

	server := newMockComputeConfigServer(t)
	const name = "cc-lifecycle-mock"

	configV1 := testAccProviderBlock(server.URL) + fmt.Sprintf(`
resource "anyscale_compute_config" "test" {
  name     = %[1]q
  cloud_id = "cld_mock_cc"

  head_node = {
    instance_type = "m5.large"
  }

  worker_nodes = [
    {
      # name intentionally omitted: the mock (like the real API) assigns one
      # from instance_type.
      instance_type = "m5.xlarge"
      min_nodes     = 0
      max_nodes     = 1
      market_type   = "ON_DEMAND"
      resources = {
        CPU = 2
      }
    }
  ]
}
`, name)

	configV2 := testAccProviderBlock(server.URL) + fmt.Sprintf(`
resource "anyscale_compute_config" "test" {
  name     = %[1]q
  cloud_id = "cld_mock_cc"

  head_node = {
    instance_type = "m5.2xlarge"
  }

  worker_nodes = [
    {
      instance_type = "m5.xlarge"
      min_nodes     = 0
      max_nodes     = 1
      market_type   = "ON_DEMAND"
      resources = {
        CPU = 2
      }
    }
  ]
}
`, name)

	var firstConfigID string

	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: ProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				Config: configV1,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("anyscale_compute_config.test", "name", name),
					resource.TestCheckResourceAttr("anyscale_compute_config.test", "version", "1"),
					resource.TestCheckResourceAttr("anyscale_compute_config.test", "head_node.instance_type", "m5.large"),
					resource.TestCheckResourceAttr("anyscale_compute_config.test", "worker_nodes.0.instance_type", "m5.xlarge"),
					// Server-assigned name (defaulted from instance_type) must
					// resolve the Unknown plan value cleanly.
					resource.TestCheckResourceAttr("anyscale_compute_config.test", "worker_nodes.0.name", "m5.xlarge"),
					// restoreMapKeyCasing must repair the server's lowercased
					// key back to the user's configured casing.
					resource.TestCheckResourceAttr("anyscale_compute_config.test", "worker_nodes.0.resources.CPU", "2"),
					CaptureResourceAttr("anyscale_compute_config.test", "config_id", &firstConfigID),
				),
				// Headline gate: a config populated at create from a
				// realistically-normalized (not echoed) API response must not
				// diff on the very next plan.
				ExpectNonEmptyPlan: false,
			},
			{
				// Changing head_node forces a new version - name stays the
				// stable Terraform id, config_id changes underneath it.
				Config: configV2,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("anyscale_compute_config.test", "name", name),
					resource.TestCheckResourceAttr("anyscale_compute_config.test", "version", "2"),
					resource.TestCheckResourceAttr("anyscale_compute_config.test", "head_node.instance_type", "m5.2xlarge"),
					testAccCheckComputeConfigIDChanged("anyscale_compute_config.test", &firstConfigID),
				),
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{
						plancheck.ExpectResourceAction("anyscale_compute_config.test", plancheck.ResourceActionUpdate),
					},
				},
				ExpectNonEmptyPlan: false,
			},
			{
				ResourceName:      "anyscale_compute_config.test",
				ImportState:       true,
				ImportStateVerify: true,
				ImportStateIdFunc: testAccComputeConfigImportStateIdFunc("anyscale_compute_config.test"),
				ImportStateVerifyIgnore: []string{
					// Import has no prior state to mask Computed sub-attributes
					// against, same as the real-API equivalent in
					// resource_compute_config_acc_test.go. enable_cross_zone_scaling,
					// advanced_instance_config, and flags need no entry: this config
					// sets none of the three, so what import resolves/recovers matches
					// the created state - see TestAccComputeConfigResource_ImportRecoversWriteOnlyFields
					// for recovery of explicitly set values.
					"head_node", "worker_nodes",
					"min_resources", "max_resources", "zones",
				},
			},
			// This does NOT prove import-recovery correctness.
			// ImportState above runs without ImportStatePersist, so it
			// executes in a throwaway working directory that is discarded
			// at the end of that step (terraform-plugin-testing's
			// documented behavior) - this step's plan is computed against
			// whatever the last real apply (configV2) left, never against
			// what import recovered. Attempting ImportStatePersist: true to
			// fix this reproducibly fails with "Error: Resource already
			// managed by Terraform" (terraform import refuses an address
			// already present in the same working directory's state, which
			// it is here after the preceding create/update steps) - a
			// Terraform CLI-level constraint, not fixable from within this
			// test shape. What this genuinely proves: state stays stable
			// under a same-config re-apply - a real property, just not the
			// import round-trip one, and in particular it says nothing
			// about whether head_node/worker_nodes/min_resources/
			// max_resources/zones (ignored above) survive a real import.
			// See resource_cloud_import_object_storage_region_acc_test.go
			// for the two-test shape that actually proves import recovery.
			{
				Config: configV2,
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{
						plancheck.ExpectResourceAction("anyscale_compute_config.test", plancheck.ResourceActionNoop),
					},
				},
			},
		},
	})
}

// newImportRecoveryMockComputeConfigServer serves a single, fixed compute
// config that already has real top-level flags and advanced_instance_config
// set - the realistic "pre-existing config imported into a config that omits
// them" scenario. The mock never validates these values (unlike the real
// Anyscale API, which rejects arbitrary flag keys and validates
// advanced_instance_config against a provider-specific instance-launch
// shape), which is why this has to be a mock-server test rather than a
// real-API one: a synthetic marker payload that proves the mechanism would
// 400 against the real backend.
func newImportRecoveryMockComputeConfigServer(t *testing.T, configID, configName, cloudID string) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()

	computeTemplateJSON := fmt.Sprintf(`{
		"id": %[1]q, "name": %[2]q, "version": 1,
		"created_at": "2026-01-01T00:00:00Z", "last_modified_at": "2026-01-01T00:00:00Z",
		"archived_at": "",
		"config": {
			"cloud_id": %[3]q,
			"head_node_type": {"name": "head", "instance_type": "m5.2xlarge"},
			"flags": {"import-marker-flag": true, "import-marker-count": 3},
			"advanced_configurations_json": {"disk_size": 100, "enable_monitoring": true}
		}
	}`, configID, configName, cloudID)

	mux.HandleFunc("/api/v2/compute_templates/"+configID, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = fmt.Fprint(w, `{"result": `+computeTemplateJSON+`}`)
	})

	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	return server
}

// TestAccComputeConfigResource_ImportRecoversWriteOnlyFields proves ImportState
// recovers top-level flags/advanced_instance_config. Read intentionally
// never reads flags/advanced_instance_config back from the API on ordinary
// refresh (to avoid perpetual drift against what the user configured) -
// ImportState is the one place recovering them is unambiguous, since there
// is no prior state yet to confuse "recovered at import" with "genuinely
// never configured". Three properties, all exercised here:
//  1. A config that already matches the recovered values reaches an empty
//     plan (the recovered values are not phantom/unknown).
//  2. A config that omits them shows a TRUTHFUL, non-empty diff - not a
//     silent one - proving the recovered values are real tracked state, not
//     re-masked back to invisible.
//  3. The recovered values survive the immediate post-import refresh Read
//     (Read must leave them alone, not wipe them back out).
func TestAccComputeConfigResource_ImportRecoversWriteOnlyFields(t *testing.T) {
	t.Parallel()
	SkipIfNotAcceptanceTest(t)

	const configID = "cpt_import_mock"
	const configName = "import-recover-mock"
	const cloudID = "cld_import_mock"

	server := newImportRecoveryMockComputeConfigServer(t, configID, configName, cloudID)
	providerBlock := testAccProviderBlock(server.URL)

	// What a user would naturally write without knowing the backend already
	// has flags/advanced_instance_config set - the realistic import case.
	configOmittingWriteOnlyFields := providerBlock + fmt.Sprintf(`
resource "anyscale_compute_config" "test" {
  name     = %[1]q
  cloud_id = %[2]q

  head_node = {
    instance_type = "m5.2xlarge"
  }
}
`, configName, cloudID)

	// The same config, now stating the values ImportState should have
	// recovered. jsonencode() sorts object keys alphabetically, the same way
	// Go's json.Marshal does on the provider side (both apiNodeTypeToTerraform
	// and the top-level recovery path re-marshal a decoded map), so a
	// matching plan requires getting this byte-shape right, not just the
	// logical content.
	configMatchingRecoveredValues := providerBlock + fmt.Sprintf(`
resource "anyscale_compute_config" "test" {
  name     = %[1]q
  cloud_id = %[2]q

  head_node = {
    instance_type = "m5.2xlarge"
  }

  flags = {
    import-marker-flag  = true
    import-marker-count = 3
  }

  advanced_instance_config = {
    disk_size         = 100
    enable_monitoring = true
  }
}
`, configName, cloudID)

	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: ProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				// Fresh import: Config omits flags/advanced_instance_config,
				// matching what Read alone would have left in state (never
				// populated). ImportStateVerify is deliberately NOT used here
				// - it would fail on a config/state mismatch by design, since
				// proving the mismatch IS gate 2 below. ImportStatePersist is
				// required because this test has no prior apply step to
				// establish state from (the whole point is exercising a
				// fresh import as the very first action) - without it, the
				// framework discards the imported state after this step's
				// check and the next step would plan a fresh create instead
				// of diffing against what was actually imported.
				ResourceName:       "anyscale_compute_config.test",
				ImportState:        true,
				ImportStateId:      configID,
				ImportStatePersist: true,
				Config:             configOmittingWriteOnlyFields,
				ImportStateCheck: func(states []*terraform.InstanceState) error {
					if len(states) != 1 {
						return fmt.Errorf("expected 1 imported instance state, got %d", len(states))
					}
					attrs := states[0].Attributes
					for attr, want := range map[string]string{
						"config_id":                                  configID,
						"flags.import-marker-flag":                   "true",
						"flags.import-marker-count":                  "3",
						"advanced_instance_config.disk_size":         "100",
						"advanced_instance_config.enable_monitoring": "true",
					} {
						if got, ok := attrs[attr]; !ok || got != want {
							return fmt.Errorf("imported %s = %q (present=%t), want %q", attr, got, ok, want)
						}
					}
					return nil
				},
			},
			{
				// Gate 1 + gate 3 together: a config that now states the
				// recovered values reaches an empty plan - proving they are
				// real, stable, known values (gate 1) that survived the
				// post-import refresh Read untouched (gate 3), not
				// re-masked or left Unknown.
				Config:             configMatchingRecoveredValues,
				PlanOnly:           true,
				ExpectNonEmptyPlan: false,
			},
			{
				// Gate 2: going back to the omitting config must show a
				// truthful, non-empty removal diff - proving state actually
				// tracks these as real values now, not a silent pass-through
				// that would let an unrelated apply wipe them with no
				// warning.
				Config:             configOmittingWriteOnlyFields,
				PlanOnly:           true,
				ExpectNonEmptyPlan: true,
			},
		},
	})
}

// newPerNodeImportRecoveryMockComputeConfigServer serves a compute config
// with TWO worker node groups, each carrying a realistic per-node
// advanced_instance_config - an IAM instance profile assignment, the exact
// shape already shipping in examples/aws-vm-basic/compute_config.tf
// (worker_nodes[].advanced_instance_config = jsonencode({IamInstanceProfile
// = {Arn = ...}})). Two groups, so recovery is proven per worker entry, not
// just for the first.
func newPerNodeImportRecoveryMockComputeConfigServer(t *testing.T, configID, configName, cloudID string) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()

	computeTemplateJSON := fmt.Sprintf(`{
		"id": %[1]q, "name": %[2]q, "version": 1,
		"created_at": "2026-01-01T00:00:00Z", "last_modified_at": "2026-01-01T00:00:00Z",
		"archived_at": "",
		"config": {
			"cloud_id": %[3]q,
			"head_node_type": {"name": "head", "instance_type": "m5.2xlarge", "advanced_configurations_json": {"IamInstanceProfile": {"Arn": "arn:aws:iam::123456789012:instance-profile/head-role"}}},
			"worker_node_types": [
				{
					"name": "general-compute", "instance_type": "m5.4xlarge",
					"min_workers": 2, "max_workers": 10,
					"use_spot": false, "fallback_to_ondemand": false,
					"advanced_configurations_json": {"IamInstanceProfile": {"Arn": "arn:aws:iam::123456789012:instance-profile/general-compute-role"}}
				},
				{
					"name": "gpu-workers", "instance_type": "g5.2xlarge",
					"min_workers": 0, "max_workers": 5,
					"use_spot": true, "fallback_to_ondemand": true,
					"advanced_configurations_json": {"IamInstanceProfile": {"Arn": "arn:aws:iam::123456789012:instance-profile/gpu-workers-role"}}
				}
			]
		}
	}`, configID, configName, cloudID)

	mux.HandleFunc("/api/v2/compute_templates/"+configID, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = fmt.Fprint(w, `{"result": `+computeTemplateJSON+`}`)
	})

	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	return server
}

// TestAccComputeConfigResource_ImportRecoversPerNodeAdvancedInstanceConfig is the
// per-node companion to TestAccComputeConfigResource_ImportRecoversWriteOnlyFields,
// which covers only the top-level fields. Unlike the top-level Dynamic fields
// (where the concern is structural List-vs-Tuple typing), per-node
// advanced_instance_config/flags are plain JSON
// STRINGS (schema.StringAttribute) - apiNodeTypeToTerraform/
// apiWorkerNodeTypeToTerraform build them via a straight json.Marshal of the
// decoded API response. The question is a byte-compare one: does Go's
// compact, sorted-key json.Marshal output match what Terraform's own
// jsonencode() produces for the same logical content. Per-node IAM instance
// profiles are a common customer pattern, so a non-empty plan here calls for
// a per-node JSON canonicalization fix, not a documented limitation.
func TestAccComputeConfigResource_ImportRecoversPerNodeAdvancedInstanceConfig(t *testing.T) {
	t.Parallel()
	SkipIfNotAcceptanceTest(t)

	const configID = "cpt_pernode_import_mock"
	const configName = "pernode-import-mock"
	const cloudID = "cld_pernode_import_mock"

	server := newPerNodeImportRecoveryMockComputeConfigServer(t, configID, configName, cloudID)
	providerBlock := testAccProviderBlock(server.URL)

	configOmittingPerNodeFields := providerBlock + fmt.Sprintf(`
resource "anyscale_compute_config" "test" {
  name     = %[1]q
  cloud_id = %[2]q

  head_node = {
    instance_type = "m5.2xlarge"
  }

  worker_nodes = [
    {
      name          = "general-compute"
      instance_type = "m5.4xlarge"
      min_nodes     = 2
      max_nodes     = 10
      market_type   = "ON_DEMAND"
    },
    {
      name          = "gpu-workers"
      instance_type = "g5.2xlarge"
      min_nodes     = 0
      max_nodes     = 5
      market_type   = "PREFER_SPOT"
    }
  ]
}
`, configName, cloudID)

	// jsonencode() sorts object keys alphabetically the same way Go's
	// json.Marshal does on the provider side - the real question this test
	// answers is whether the two independently-produced compact JSON strings
	// are byte-identical, not just semantically equivalent.
	configMatchingRecoveredValues := providerBlock + fmt.Sprintf(`
resource "anyscale_compute_config" "test" {
  name     = %[1]q
  cloud_id = %[2]q

  head_node = {
    instance_type = "m5.2xlarge"
    advanced_instance_config = jsonencode({
      IamInstanceProfile = {
        Arn = "arn:aws:iam::123456789012:instance-profile/head-role"
      }
    })
  }

  worker_nodes = [
    {
      name          = "general-compute"
      instance_type = "m5.4xlarge"
      min_nodes     = 2
      max_nodes     = 10
      market_type   = "ON_DEMAND"
      advanced_instance_config = jsonencode({
        IamInstanceProfile = {
          Arn = "arn:aws:iam::123456789012:instance-profile/general-compute-role"
        }
      })
    },
    {
      name          = "gpu-workers"
      instance_type = "g5.2xlarge"
      min_nodes     = 0
      max_nodes     = 5
      market_type   = "PREFER_SPOT"
      advanced_instance_config = jsonencode({
        IamInstanceProfile = {
          Arn = "arn:aws:iam::123456789012:instance-profile/gpu-workers-role"
        }
      })
    }
  ]
}
`, configName, cloudID)

	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: ProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				ResourceName:       "anyscale_compute_config.test",
				ImportState:        true,
				ImportStateId:      configID,
				ImportStatePersist: true,
				Config:             configOmittingPerNodeFields,
				ImportStateCheck: func(states []*terraform.InstanceState) error {
					if len(states) != 1 {
						return fmt.Errorf("expected 1 imported instance state, got %d", len(states))
					}
					attrs := states[0].Attributes
					if got := attrs["config_id"]; got != configID {
						return fmt.Errorf("imported config_id = %q, want %q", got, configID)
					}
					if got := attrs["worker_nodes.#"]; got != "2" {
						return fmt.Errorf("imported worker_nodes.# = %q, want 2", got)
					}
					for _, attr := range []string{
						"head_node.advanced_instance_config",
						"worker_nodes.0.advanced_instance_config",
						"worker_nodes.1.advanced_instance_config",
					} {
						if attrs[attr] == "" {
							return fmt.Errorf("imported %s is empty; per-node advanced_instance_config was not recovered", attr)
						}
					}
					return nil
				},
			},
			{
				// The actual gate: does the recovered per-node JSON string
				// byte-match what jsonencode() produces for the same content.
				Config:             configMatchingRecoveredValues,
				PlanOnly:           true,
				ExpectNonEmptyPlan: false,
			},
			{
				// Gate 2's per-node analogue: omitting must show a truthful
				// diff, not a silent one.
				Config:             configOmittingPerNodeFields,
				PlanOnly:           true,
				ExpectNonEmptyPlan: true,
			},
		},
	})
}
