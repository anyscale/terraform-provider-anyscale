package acctest

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sync/atomic"
	"testing"

	"github.com/anyscale/terraform-provider-anyscale/internal/provider"
)

// sweepPage is the response envelope every paginated list endpoint the
// sweepers page through returns: results plus metadata carrying the next
// page token. Total is set only where the backend reports it (compute config
// search).
type sweepPage[T any] struct {
	Results  []T               `json:"results"`
	Metadata sweepPageMetadata `json:"metadata"`
}

type sweepPageMetadata struct {
	NextPagingToken *string `json:"next_paging_token"`
	Total           *int64  `json:"total"`
}

// parseSweepPage decodes one page of a list response into its results and the
// next paging token. response names the endpoint in a decode error.
func parseSweepPage[T any](body []byte, response string) ([]T, *string, error) {
	page, err := decodeSweepPage[T](body, response)
	if err != nil {
		return nil, nil, err
	}
	return page.Results, page.Metadata.NextPagingToken, nil
}

// decodeSweepPage decodes one page of a list response, keeping its metadata
// for callers that need more than the next paging token.
func decodeSweepPage[T any](body []byte, response string) (sweepPage[T], error) {
	var page sweepPage[T]
	if err := json.Unmarshal(body, &page); err != nil {
		return sweepPage[T]{}, fmt.Errorf("parse %s response: %w", response, err)
	}
	return page, nil
}

// assertTwoPageSweepList runs list against a two-page mock server and asserts
// it sends GET to wantPath, follows next_paging_token from page one to page
// two as the paging_token query param, and returns both pages' results in
// order. Silent truncation to page one shows up as a short result.
func assertTwoPageSweepList[T any](
	t *testing.T,
	wantPath string,
	firstPage, secondPage []T,
	list func(context.Context, *provider.Client) ([]T, error),
) {
	t.Helper()
	pageJSON := func(results []T, nextToken *string) string {
		t.Helper()
		body, err := json.Marshal(map[string]any{
			"results":  results,
			"metadata": map[string]any{"next_paging_token": nextToken},
		})
		if err != nil {
			t.Fatalf("marshal mock page: %v", err)
		}
		return string(body)
	}
	page2 := "page2"
	firstBody := pageJSON(firstPage, &page2)
	secondBody := pageJSON(secondPage, nil)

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
			_, _ = fmt.Fprint(w, firstBody)
			return
		}
		if got := r.URL.Query().Get("paging_token"); got != "page2" {
			t.Errorf("second request should carry paging_token=page2 as a query param, got %q", got)
		}
		w.WriteHeader(http.StatusOK)
		_, _ = fmt.Fprint(w, secondBody)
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
	want := append(append([]T(nil), firstPage...), secondPage...)
	if len(items) != len(want) {
		t.Fatalf("expected %d results across both pages, got %d (silent truncation would show up as a short result here): %+v", len(want), len(items), items)
	}
	if !reflect.DeepEqual(items, want) {
		t.Fatalf("expected results in page order %+v, got %+v", want, items)
	}
}
