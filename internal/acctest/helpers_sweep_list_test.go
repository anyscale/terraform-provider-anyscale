package acctest

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/anyscale/terraform-provider-anyscale/internal/provider"
)

// assertTwoPageSweepList runs list against a two-page mock server and asserts
// it sends GET to wantPath, follows next_paging_token from page one to page
// two as the paging_token query param, and returns both pages' results in
// order. firstPage and secondPage are literal wire JSON so decoder tag drift
// fails the test instead of moving with the mock.
func assertTwoPageSweepList[T any](
	t *testing.T,
	wantPath, firstPage, secondPage string,
	wantIDs [2]string,
	idOf func(T) string,
	list func(context.Context, *provider.Client) ([]T, error),
) {
	t.Helper()
	var requestCount atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			t.Errorf("method = %s, want GET", r.Method)
		}
		if r.URL.Path != wantPath {
			t.Errorf("path = %s, want %s", r.URL.Path, wantPath)
		}
		call := requestCount.Add(1)
		if call == 1 {
			if got := r.URL.Query().Get("paging_token"); got != "" {
				t.Errorf("first request should not carry a paging_token, got %q", got)
			}
			w.WriteHeader(http.StatusOK)
			_, _ = fmt.Fprint(w, firstPage)
			return
		}
		if got := r.URL.Query().Get("paging_token"); got != "page2" {
			t.Errorf("second request should carry paging_token=page2 as a query param, got %q", got)
		}
		w.WriteHeader(http.StatusOK)
		_, _ = fmt.Fprint(w, secondPage)
	}))
	defer server.Close()

	client := provider.NewClientWithToken(server.URL, "test-token")
	items, err := list(context.Background(), client)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got := requestCount.Load(); got != 2 {
		t.Fatalf("expected 2 requests (one per page), got %d", got)
	}
	if len(items) != 2 {
		t.Fatalf("expected 2 results across both pages, got %d (silent truncation would show up as a short result here)", len(items))
	}
	if idOf(items[0]) != wantIDs[0] || idOf(items[1]) != wantIDs[1] {
		t.Fatalf("expected [%s, %s] in page order, got %+v", wantIDs[0], wantIDs[1], items)
	}
}
