package acctest

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/anyscale/terraform-provider-anyscale/internal/provider"
)

// TestSearchComputeConfigsByContains_MultiPage is the mutation-proof for the
// sweeper's search call site, mirroring
// TestSearchComputeTemplatesPaged_SendsPagingAsQueryParamsNotBody and
// TestFetchComputeConfigVersions_FollowsPagingToken (data_source_compute_config_test.go),
// the data source's already-proven tests for the identical api/v2 transport
// this sweeper shares. Nesting paging/paging_token/count inside the JSON body
// (the ext/v0 shape) would compile, hit /api/v2/compute_templates/search, get HTTP 200 back, and
// silently paginate wrong (always page 1's worth of data, no error). This
// test's mock is deliberately strict about where it reads pagination from,
// and also asserts the body filters: version must be -2, or api/v2's
// latest-version-only default would let a recently-churned leak evade the
// sweeper, and archive_status must be NOT_ARCHIVED so already-archived
// configs are never re-archived and counted as swept.
func TestSearchComputeConfigsByContains_MultiPage(t *testing.T) {
	var requestCount atomic.Int32
	var mu sync.Mutex // guards pagingTokensSeen and countsSeen
	var pagingTokensSeen []string
	var countsSeen []string

	const token = "sweep-compute-config-page-2-token"

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/api/v2/compute_templates/search" {
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.String())
			w.WriteHeader(http.StatusNotFound)
			return
		}

		call := requestCount.Add(1)
		mu.Lock()
		pagingTokensSeen = append(pagingTokensSeen, r.URL.Query().Get("paging_token"))
		countsSeen = append(countsSeen, r.URL.Query().Get("count"))
		mu.Unlock()

		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Fatalf("failed to read request body: %v", err)
		}
		var payload map[string]any
		if err := json.Unmarshal(body, &payload); err != nil {
			t.Fatalf("failed to parse request body: %v", err)
		}

		if _, hasPaging := payload["paging"]; hasPaging {
			t.Error(`request body contains a "paging" key - pagination must be sent as URL query params on api/v2, not nested in the body`)
		}
		if nameFilter, ok := payload["name"].(map[string]any); !ok || nameFilter["contains"] == nil {
			t.Errorf(`request body missing expected name.contains filter, got name=%v`, payload["name"])
		}
		if archiveStatus, ok := payload["archive_status"].(string); !ok || archiveStatus != "NOT_ARCHIVED" {
			t.Errorf(`request body archive_status = %v, want "NOT_ARCHIVED" (ALL re-archives every already-archived config each run, drowning real archives in no-ops)`, payload["archive_status"])
		}
		if version, ok := payload["version"].(float64); !ok || version != -2 {
			t.Errorf(`request body version = %v, want -2 (omitting it would silently narrow to api/v2's latest-version-only default, letting a recently-churned leak evade the sweeper)`, payload["version"])
		}

		w.Header().Set("Content-Type", "application/json")

		if call == 1 {
			_, _ = w.Write([]byte(`{
				"results": [
					{"id": "cpt_page1_a", "name": "tfacc-multipage", "created_at": "2024-01-01T00:00:00Z", "anonymous": false},
					{"id": "cpt_page1_b", "name": "tfacc-multipage", "created_at": "2024-01-01T00:00:00Z", "anonymous": false}
				],
				"metadata": {"next_paging_token": "` + token + `"}
			}`))
			return
		}

		// Second (and, if the loop is correct, final) call.
		_, _ = w.Write([]byte(`{
			"results": [
				{"id": "cpt_page2_c", "name": "tfacc-multipage", "created_at": "2024-01-01T00:00:00Z", "anonymous": false}
			],
			"metadata": {"next_paging_token": null}
		}`))
	}))
	defer server.Close()

	client := provider.NewClientWithToken(server.URL, "fake-token-multipage")
	results, err := searchComputeConfigsByContains(context.Background(), client, "tfacc-multipage")
	if err != nil {
		t.Fatalf("searchComputeConfigsByContains returned error: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()

	if requestCount.Load() != 2 {
		t.Fatalf("expected exactly 2 HTTP requests (one per page), got %d", requestCount.Load())
	}
	if pagingTokensSeen[0] != "" {
		t.Errorf("first request should not carry a paging_token query param, got %q", pagingTokensSeen[0])
	}
	if pagingTokensSeen[1] != token {
		t.Errorf("second request paging_token query param = %q, want %q - loop is not following the token", pagingTokensSeen[1], token)
	}
	for i, c := range countsSeen {
		if c != "100" {
			t.Errorf("request %d count query param = %q, want \"100\"", i+1, c)
		}
	}

	wantIDs := map[string]bool{"cpt_page1_a": false, "cpt_page1_b": false, "cpt_page2_c": false}
	for _, r := range results {
		if _, known := wantIDs[r.ID]; !known {
			t.Errorf("unexpected result ID %q", r.ID)
			continue
		}
		wantIDs[r.ID] = true
	}
	for id, found := range wantIDs {
		if !found {
			t.Errorf("result %q from page 2 was NOT collected - silent truncation past page 1", id)
		}
	}
	if len(results) != 3 {
		t.Errorf("got %d total results, want 3 (2 from page 1 + 1 from page 2)", len(results))
	}
}

// TestSearchComputeConfigsByContains_SinglePageStopsAfterOnePage guards the
// other direction of the same bug class: a response with no
// next_paging_token must NOT trigger a second request. Without this, a loop
// that always re-requests (or infinite-loops on a nil/empty token) would only
// show up as a hang or duplicate-results bug, not a clean failure.
func TestSearchComputeConfigsByContains_SinglePageStopsAfterOnePage(t *testing.T) {
	var requestCount atomic.Int32

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/api/v2/compute_templates/search" {
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.String())
			w.WriteHeader(http.StatusNotFound)
			return
		}

		requestCount.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"results": [
				{"id": "cpt_only", "name": "tfacc-singlepage", "created_at": "2024-01-01T00:00:00Z", "anonymous": false}
			],
			"metadata": {"next_paging_token": null}
		}`))
	}))
	defer server.Close()

	client := provider.NewClientWithToken(server.URL, "fake-token-singlepage")
	results, err := searchComputeConfigsByContains(context.Background(), client, "tfacc-singlepage")
	if err != nil {
		t.Fatalf("searchComputeConfigsByContains returned error: %v", err)
	}

	if requestCount.Load() != 1 {
		t.Errorf("expected exactly 1 HTTP request for a single-page response, got %d", requestCount.Load())
	}
	if len(results) != 1 || results[0].ID != "cpt_only" {
		t.Errorf("got %+v, want exactly one result with ID cpt_only", results)
	}
}

// TestSweepComputeConfigs_CountsOnlyRealArchives drives the whole sweeper
// against a mock whose search ignores the archive_status filter and returns an
// already-archived row beside an unarchived one. Only the unarchived row may
// be archived, and swept must count only it: the nightly sweep once reported
// swept=11728 while almost every row was a re-archive no-op, which hid
// whether any real leak had been cleaned up.
func TestSweepComputeConfigs_CountsOnlyRealArchives(t *testing.T) {
	var mu sync.Mutex // guards archived
	var archived []string

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/v2/compute_templates/search":
			var payload struct {
				Name struct {
					Contains string `json:"contains"`
				} `json:"name"`
			}
			body, _ := io.ReadAll(r.Body)
			if err := json.Unmarshal(body, &payload); err != nil {
				t.Errorf("failed to parse search body: %v", err)
			}
			w.Header().Set("Content-Type", "application/json")
			if payload.Name.Contains != "tfacc-" {
				_, _ = w.Write([]byte(`{"results": [], "metadata": {"next_paging_token": null}}`))
				return
			}
			_, _ = w.Write([]byte(`{
				"results": [
					{"id": "cpt_live", "name": "tfacc-leak", "created_at": "2024-01-01T00:00:00Z", "anonymous": false, "archived_at": null},
					{"id": "cpt_done", "name": "tfacc-old", "created_at": "2024-01-01T00:00:00Z", "anonymous": false, "archived_at": "2024-01-02T00:00:00Z"}
				],
				"metadata": {"next_paging_token": null}
			}`))
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/archive"):
			mu.Lock()
			archived = append(archived, strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/api/v2/compute_templates/"), "/archive"))
			mu.Unlock()
			w.WriteHeader(http.StatusNoContent)
		default:
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.String())
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()

	t.Setenv("ANYSCALE_API_URL", server.URL)
	t.Setenv("ANYSCALE_CLI_TOKEN", "fake-token-counts")
	t.Setenv("ANYSCALE_SWEEP_DRY_RUN", "")
	t.Setenv("ANYSCALE_SWEEP_MIN_AGE", "")

	var logs bytes.Buffer
	log.SetOutput(&logs)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })

	if err := sweepComputeConfigs(""); err != nil {
		t.Fatalf("sweepComputeConfigs returned error: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()

	if len(archived) != 1 || archived[0] != "cpt_live" {
		t.Errorf("archived %v, want only [cpt_live]; an already-archived config must not be re-archived", archived)
	}
	if !strings.Contains(logs.String(), "swept=1 already_archived=1 failed=0") {
		t.Errorf("summary line missing or wrong; want swept=1 already_archived=1 failed=0, got logs:\n%s", logs.String())
	}
}

// The backend counts a compute config it can no longer load in metadata.total
// but omits it from results, so the sweep never sees it. The sweeper must log
// the gap instead of reporting a clean pass.
//
// Mutation check: removing the logComputeSearchGap call in
// searchComputeConfigsByContains makes the gap case fail.
func TestSearchComputeConfigsByContains_LogsTotalGap(t *testing.T) {
	for _, tc := range []struct {
		name    string
		total   string
		wantLog bool
	}{
		{"total exceeds rows", `"total": 3`, true},
		{"total matches rows", `"total": 1`, false},
		{"total absent", `"next_paging_token": null`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"results": [{"id": "cpt_one", "name": "tfacc-gap", "created_at": "2024-01-01T00:00:00Z", "anonymous": false}], "metadata": {` + tc.total + `, "next_paging_token": null}}`))
			}))
			defer server.Close()

			var buf bytes.Buffer
			log.SetOutput(&buf)
			defer log.SetOutput(os.Stderr)

			client := provider.NewClientWithToken(server.URL, "fake-token-gap")
			results, err := searchComputeConfigsByContains(context.Background(), client, "tfacc-gap")
			if err != nil {
				t.Fatalf("searchComputeConfigsByContains returned error: %v", err)
			}
			if len(results) != 1 {
				t.Fatalf("got %d results, want 1", len(results))
			}
			got := strings.Contains(buf.String(), "search counted 3 compute config(s) but returned 1")
			if got != tc.wantLog {
				t.Fatalf("gap logged = %v, want %v; log: %q", got, tc.wantLog, buf.String())
			}
		})
	}
}
