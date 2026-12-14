package acctest

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// newPagedCloudServer serves GET /api/v2/clouds in pages, the way the API does:
// the first request has no paging_token and the response carries
// metadata.next_paging_token; the next request passes it back in the QUERY
// STRING. A client that never follows the token sees only the first page.
func newPagedCloudServer(t *testing.T, pages ...[]string) *httptest.Server {
	t.Helper()
	handler := func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		idx := 0
		if tok := r.URL.Query().Get("paging_token"); tok != "" {
			if _, err := fmt.Sscanf(tok, "page-%d", &idx); err != nil {
				t.Errorf("unexpected paging_token %q", tok)
			}
		}
		next := "null"
		if idx+1 < len(pages) {
			next = fmt.Sprintf("%q", fmt.Sprintf("page-%d", idx+1))
		}
		rows := make([]string, 0, len(pages[idx]))
		for i, n := range pages[idx] {
			rows = append(rows, fmt.Sprintf(
				`{"id":"cld_p%d_%d","name":%q,"created_at":"2026-01-0%dT00:00:00Z"}`, idx, i, n, i+1))
		}
		_, _ = fmt.Fprintf(w, `{"results":[%s],"metadata":{"total":%d,"next_paging_token":%s}}`,
			strings.Join(rows, ","), len(pages[idx]), next)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v2/clouds", handler)
	mux.HandleFunc("/api/v2/clouds/", handler)
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	return server
}

// A better candidate on a later page must win: auto-discovery scores clouds
// (tfprovider > tfacc- > test > anything), so reading only page 1 picks the best
// of an arbitrary subset.
func TestAutoDiscoverScoresCloudsOnEveryPage(t *testing.T) {
	server := newPagedCloudServer(t,
		[]string{"somebody-elses-prod"},
		[]string{"tfprovider-fixture"},
	)
	pointResolverAt(t, server.URL)
	t.Setenv("ANYSCALE_TEST_ALLOW_CLOUD_ADOPTION", "1")

	_, name, err := autoDiscoverTestCloud(t)
	if err != nil {
		t.Fatalf("autoDiscoverTestCloud: %v", err)
	}
	if name != "tfprovider-fixture" {
		t.Errorf("selected cloud = %q, want %q from page 2 (highest priority)", name, "tfprovider-fixture")
	}
}

// The adoption refusal names the clouds it found; clouds past page 1 are part
// of what the operator needs to see.
func TestAutoDiscoverRefusalListsCloudsFromEveryPage(t *testing.T) {
	server := newPagedCloudServer(t,
		[]string{"somebody-elses-prod"},
		[]string{"somebody-elses-staging"},
	)
	pointResolverAt(t, server.URL)

	_, _, err := autoDiscoverTestCloud(t)
	if err == nil {
		t.Fatal("expected the adoption refusal")
	}
	if !strings.Contains(err.Error(), "somebody-elses-staging") || !strings.Contains(err.Error(), "Found 2 cloud(s)") {
		t.Errorf("refusal must list the cloud on page 2 and count both; got: %v", err)
	}
}
