package acctest

// Create must not take over a compute config lineage it did not create.
// A create sent with new_version=true gets version N+1 of an existing
// (name, cloud) lineage (201, no error) instead of an error, so before the
// check in Create an apply under a name made by the CLI or console silently
// adopted that config and a later destroy archived it. Behavior recorded in
// docs/decisions/compute-config-lineage/README.md:
//
//   - live lineage, same name+cloud: POST returns 201 with version 2.
//   - archived lineage: POST returns 409 {"error":{"detail":"Compute config with
//     name <name> already exists."}}; no new lineage, no 400.
//
// The mock server below returns those recorded wire shapes, including the
// search response (results + metadata) the provider's lookup reads.

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"sync"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
)

type existingLineageMock struct {
	mu sync.Mutex
	// liveRow, when non-nil, is returned by the NOT_ARCHIVED search: a live
	// lineage already holds the name.
	liveRow map[string]any
	// archivedHoldsName makes POST /compute_templates/ answer with the recorded
	// 409 while the search finds nothing live.
	archivedHoldsName bool
	// existsAtPost models another creator making the lineage after Create's
	// lookup: the search finds nothing, but the name exists when the POST
	// arrives. Like the real backend, the POST then adds version 2 for
	// new_version=true and answers 409 for new_version=false.
	existsAtPost bool
	// newVersionSeen records new_version from each create POST.
	newVersionSeen []bool
	// record is the config the mock "created" (served back by GET).
	record      map[string]any
	creates     int
	searchBodys []map[string]any
}

// serveEmptyComputeConfigSearch answers the lookup Create makes before it
// POSTs (POST /compute_templates/search) with the recorded wire shape for "no
// match" and reports whether it handled the request. Mocks that stand in for a
// cloud with no pre-existing configs call it first in their handler.
func serveEmptyComputeConfigSearch(w http.ResponseWriter, r *http.Request) bool {
	if r.Method != http.MethodPost || r.URL.Path != "/api/v2/compute_templates/search" {
		return false
	}
	_, _ = io.Copy(io.Discard, r.Body)
	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"results": []any{},
		"metadata": map[string]any{
			"total": 0, "total_is_lower_bound": false, "next_paging_token": nil,
		},
	})
	return true
}

const mockLineageCloudID = "cld_mock_lineage"

func newExistingLineageMock(t *testing.T, name string) (*httptest.Server, *existingLineageMock) {
	t.Helper()
	m := &existingLineageMock{}
	mux := http.NewServeMux()

	handler := func(w http.ResponseWriter, r *http.Request) {
		m.mu.Lock()
		defer m.mu.Unlock()
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/v2/compute_templates/search":
			raw, _ := io.ReadAll(r.Body)
			var body map[string]any
			_ = json.Unmarshal(raw, &body)
			m.searchBodys = append(m.searchBodys, body)
			results := []any{}
			if m.liveRow != nil {
				results = append(results, m.liveRow)
			}
			w.WriteHeader(http.StatusOK)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"results": results,
				"metadata": map[string]any{
					"total": len(results), "total_is_lower_bound": false, "next_paging_token": nil,
				},
			})
		case r.Method == http.MethodPost && r.URL.Path == "/api/v2/compute_templates/":
			m.creates++
			raw, _ := io.ReadAll(r.Body)
			var req struct {
				NewVersion bool `json:"new_version"`
				Config     struct {
					HeadNodeType struct {
						InstanceType string `json:"instance_type"`
					} `json:"head_node_type"`
				} `json:"config"`
			}
			_ = json.Unmarshal(raw, &req)
			m.newVersionSeen = append(m.newVersionSeen, req.NewVersion)
			if m.existsAtPost && req.NewVersion {
				m.record = lineageRow("cpt_mock_adopted", name, 2, nil)
				w.WriteHeader(http.StatusCreated)
				_ = json.NewEncoder(w).Encode(map[string]any{"result": m.record})
				return
			}
			if req.NewVersion && m.record != nil {
				// An update: the backend adds the next version to the existing lineage.
				next := lineageRow(fmt.Sprintf("cpt_mock_v%d", m.creates), name, m.creates, nil)
				head := next["config"].(map[string]any)["head_node_type"].(map[string]any)
				head["instance_type"] = req.Config.HeadNodeType.InstanceType
				m.record = next
				w.WriteHeader(http.StatusCreated)
				_ = json.NewEncoder(w).Encode(map[string]any{"result": m.record})
				return
			}
			if m.archivedHoldsName || m.existsAtPost {
				w.WriteHeader(http.StatusConflict)
				_ = json.NewEncoder(w).Encode(map[string]any{
					"error": map[string]any{"detail": fmt.Sprintf("Compute config with name %s already exists.", name)},
				})
				return
			}
			m.record = lineageRow("cpt_mock_created", name, 1, nil)
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{"result": m.record})
		case r.Method == http.MethodGet && m.record != nil:
			w.WriteHeader(http.StatusOK)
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

// lineageRow is a compute template as the API returns it (trimmed to the keys
// the provider reads).
func lineageRow(id, name string, version int, archivedAt any) map[string]any {
	return map[string]any{
		"id": id, "name": name, "version": version, "anonymous": false,
		"created_at": "2026-12-03T01:39:16.856393+00:00", "last_modified_at": "2026-12-03T01:39:16.856393+00:00",
		"archived_at": archivedAt,
		"config": map[string]any{
			"cloud_id": mockLineageCloudID,
			"head_node_type": map[string]any{
				"name": "head", "instance_type": "m5.large", "flags": map[string]any{},
			},
			"worker_node_types": []any{},
		},
	}
}

func lineageConfig(serverURL, name string) string {
	return testAccProviderBlock(serverURL) + fmt.Sprintf(`
resource "anyscale_compute_config" "test" {
  name     = %q
  cloud_id = %q

  head_node = {
    instance_type = "m5.large"
  }
}
`, name, mockLineageCloudID)
}

// A live lineage holds the name: Create must refuse and name the import
// command, without ever sending the create POST.
func TestAccComputeConfigResource_CreateRefusesLiveLineage_MockServer(t *testing.T) {
	t.Parallel()
	SkipIfNotAcceptanceTest(t)

	const name = "tfacc-lineage-live"
	server, m := newExistingLineageMock(t, name)
	m.liveRow = lineageRow("cpt_mock_existing", name, 2, nil)

	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: ProtoV6ProviderFactories,
		Steps: []resource.TestStep{{
			Config: lineageConfig(server.URL, name),
			// Terraform wraps diagnostics, so match across line breaks.
			ExpectError: regexp.MustCompile(`(?s)already\s+exists.*terraform\s+import\s+anyscale_compute_config\.<name>\s+cpt_mock_existing`),
		}},
	})

	m.mu.Lock()
	defer m.mu.Unlock()
	if m.creates != 0 {
		t.Errorf("create POST was sent %d time(s); Create must refuse before sending it", m.creates)
	}
}

// Nothing live holds the name: Create proceeds, and the lookup it made was
// scoped to this name, this cloud and live (non-archived) configs only.
func TestAccComputeConfigResource_CreateProceedsWhenNameFree_MockServer(t *testing.T) {
	t.Parallel()
	SkipIfNotAcceptanceTest(t)

	const name = "tfacc-lineage-free"
	server, m := newExistingLineageMock(t, name)

	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: ProtoV6ProviderFactories,
		Steps: []resource.TestStep{{
			Config: lineageConfig(server.URL, name),
			Check: resource.ComposeTestCheckFunc(
				resource.TestCheckResourceAttr("anyscale_compute_config.test", "config_id", "cpt_mock_created"),
				resource.TestCheckResourceAttr("anyscale_compute_config.test", "version", "1"),
			),
		}},
	})

	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.searchBodys) == 0 {
		t.Fatal("Create never looked the name up")
	}
	first := m.searchBodys[0]
	if got := first["cloud_id"]; got != mockLineageCloudID {
		t.Errorf("lookup cloud_id = %v, want %q", got, mockLineageCloudID)
	}
	if got := first["archive_status"]; got != "NOT_ARCHIVED" {
		t.Errorf("lookup archive_status = %v, want NOT_ARCHIVED", got)
	}
	if nm, _ := first["name"].(map[string]any); nm["equals"] != name {
		t.Errorf("lookup name = %v, want equals %q", first["name"], name)
	}
	if len(m.newVersionSeen) == 0 || m.newVersionSeen[0] {
		t.Errorf("create POST new_version = %v, want false (Create must never extend a lineage)", m.newVersionSeen)
	}
}

// Another creator makes the name between Create's lookup (empty) and its POST.
// With new_version=true the backend would add version 2 and Terraform would
// adopt that lineage; Create must send new_version=false so the backend refuses.
func TestAccComputeConfigResource_CreateRefusesNameTakenBetweenLookupAndPost_MockServer(t *testing.T) {
	t.Parallel()
	SkipIfNotAcceptanceTest(t)

	const name = "tfacc-lineage-race"
	server, m := newExistingLineageMock(t, name)
	m.existsAtPost = true

	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: ProtoV6ProviderFactories,
		Steps: []resource.TestStep{{
			Config:      lineageConfig(server.URL, name),
			ExpectError: regexp.MustCompile(`(?s)Name\s+Unavailable.*created\s+just\s+now`),
		}},
	})

	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.newVersionSeen) != 1 || m.newVersionSeen[0] {
		t.Errorf("create POST new_version = %v, want a single false", m.newVersionSeen)
	}
}

// Only an archived lineage holds the name: the backend answers 409 (recorded
// wire shape), and Create must say why instead of a bare API error.
func TestAccComputeConfigResource_CreateExplainsArchivedNameConflict_MockServer(t *testing.T) {
	t.Parallel()
	SkipIfNotAcceptanceTest(t)

	const name = "tfacc-lineage-archived"
	server, m := newExistingLineageMock(t, name)
	m.archivedHoldsName = true

	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: ProtoV6ProviderFactories,
		Steps: []resource.TestStep{{
			Config:      lineageConfig(server.URL, name),
			ExpectError: regexp.MustCompile(`(?s)Name\s+Unavailable.*archived`),
		}},
	})
}

// Real API: a lineage created out of band (the way the CLI or console would)
// must not be taken over by an apply under the same name.
func TestAccComputeConfigResource_CreateRefusesExistingLineage(t *testing.T) {
	SkipIfNotAcceptanceTest(t)
	PreCheck(t)
	cloudID := GetComputeConfigCloudID(t)

	const instanceType = "m5.large"
	fixture, err := CreateEphemeralComputeConfig(t, cloudID, instanceType)
	if err != nil {
		t.Fatalf("failed to create out-of-band compute config fixture: %v", err)
	}

	config := fmt.Sprintf(`
resource "anyscale_compute_config" "test" {
  name     = %[1]q
  cloud_id = %[2]q

  head_node = {
    instance_type = %[3]q
  }
}
`, fixture.Name, cloudID, instanceType)

	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: ProtoV6ProviderFactories,
		Steps: []resource.TestStep{{
			Config: config,
			ExpectError: regexp.MustCompile(
				`(?s)already\s+exists.*terraform\s+import\s+anyscale_compute_config\.<name>\s+` + regexp.QuoteMeta(fixture.ConfigID)),
		}},
	})

	// The refused apply must not have added a version to the fixture's lineage.
	if got := latestComputeConfigVersion(t, fixture.Name, cloudID); got != fixture.Version {
		t.Errorf("lineage %q is at version %d after the refused apply, want %d (unchanged)", fixture.Name, got, fixture.Version)
	}
}

// latestComputeConfigVersion returns the latest live version of the named
// compute config in the cloud, read straight from the API.
func latestComputeConfigVersion(t *testing.T, name, cloudID string) int64 {
	t.Helper()
	client, err := GetTestClient()
	if err != nil {
		t.Fatalf("failed to get test client: %v", err)
	}
	payload, _ := json.Marshal(map[string]any{
		"name":              map[string]string{"equals": name},
		"cloud_id":          cloudID,
		"include_anonymous": false,
		"archive_status":    "NOT_ARCHIVED",
	})
	resp, err := client.DoRequest(context.Background(), "POST",
		"/api/v2/compute_templates/search?count=100", bytes.NewReader(payload))
	if err != nil {
		t.Fatalf("search compute configs: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, _ := io.ReadAll(resp.Body)
	var out struct {
		Results []struct {
			Version int64 `json:"version"`
		} `json:"results"`
	}
	if err := json.Unmarshal(body, &out); err != nil || len(out.Results) != 1 {
		t.Fatalf("search compute configs: status %d, want exactly 1 live row, got body %s (err %v)", resp.StatusCode, body, err)
	}
	return out.Results[0].Version
}

// Update adds a version to the lineage, so it must send new_version=true (only Create sends
// false). The mock answers new_version=true on a live lineage with the next version.
func TestAccComputeConfigResource_UpdateSendsNewVersionTrue_MockServer(t *testing.T) {
	t.Parallel()
	SkipIfNotAcceptanceTest(t)

	const name = "tfacc-lineage-update"
	server, m := newExistingLineageMock(t, name)
	edited := testAccProviderBlock(server.URL) + fmt.Sprintf(`
resource "anyscale_compute_config" "test" {
  name     = %q
  cloud_id = %q

  head_node = {
    instance_type = "m5.xlarge"
  }
}
`, name, mockLineageCloudID)

	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: ProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{Config: lineageConfig(server.URL, name)},
			{
				Config: edited,
				Check: resource.ComposeTestCheckFunc(
					resource.TestCheckResourceAttr("anyscale_compute_config.test", "version", "2"),
					resource.TestCheckResourceAttr("anyscale_compute_config.test", "head_node.instance_type", "m5.xlarge"),
				),
			},
		},
	})

	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.newVersionSeen) != 2 || m.newVersionSeen[0] || !m.newVersionSeen[1] {
		t.Errorf("POST new_version = %v, want [false true]: Create sends false, Update sends true", m.newVersionSeen)
	}
}
