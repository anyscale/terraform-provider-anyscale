package acctest

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/anyscale/terraform-provider-anyscale/internal/provider"
)

func TestWarmPoolSweepCandidates(t *testing.T) {
	cutoff := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	pools := []sweepWarmPoolResult{
		{ID: "wp_1", Name: "tfacc-wp-old", CreatedAt: "2026-12-10T08:00:00+00:00"},
		{ID: "wp_2", Name: "tfacc-wp-young", CreatedAt: "2026-12-10T13:00:00+00:00"},
		{ID: "wp_3", Name: "gpu-prod", CreatedAt: "2026-12-01T00:00:00+00:00"},
		{ID: "wp_4", Name: "tfacc-wp-badtime", CreatedAt: "yesterday"},
	}
	got := warmPoolSweepCandidates(pools, cutoff)
	if len(got) != 1 || got[0].ID != "wp_1" {
		t.Fatalf("candidates = %+v, want only wp_1 (sweepable prefix, old enough)", got)
	}
}

// A pool replaced under the same name between the list and the delete has a
// new ID, so the sweeper must leave it alone; a pool that is gone is skipped.
func TestSweepWarmPoolsSkipsReplacedAndGone(t *testing.T) {
	const old = "2026-12-10T08:00:00+00:00"
	var mu sync.Mutex
	var deletes []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == "GET" && r.URL.Path == "/api/v2/warm_pools":
			_, _ = fmt.Fprintf(w, `{"results":[`+
				`{"id":"wp_old","name":"tfacc-wp-replaced","cloud_id":"cld_1","created_at":%q},`+
				`{"id":"wp_gone","name":"tfacc-wp-gone","cloud_id":"cld_1","created_at":%q},`+
				`{"id":"wp_same","name":"tfacc-wp-same","cloud_id":"cld_1","created_at":%q}]}`, old, old, old)
		case r.Method == "GET" && r.URL.Path == "/api/v2/clouds/cld_1/warm_pools/tfacc-wp-replaced":
			_, _ = fmt.Fprintf(w, `{"result":{"id":"wp_new","name":"tfacc-wp-replaced","cloud_id":"cld_1","created_at":"2026-12-10T13:00:00+00:00"}}`)
		case r.Method == "GET" && r.URL.Path == "/api/v2/clouds/cld_1/warm_pools/tfacc-wp-gone":
			w.WriteHeader(http.StatusNotFound)
			_, _ = fmt.Fprint(w, `{"error":{"detail":"not found"}}`)
		case r.Method == "GET" && r.URL.Path == "/api/v2/clouds/cld_1/warm_pools/tfacc-wp-same":
			_, _ = fmt.Fprintf(w, `{"result":{"id":"wp_same","name":"tfacc-wp-same","cloud_id":"cld_1","created_at":%q}}`, old)
		case r.Method == "DELETE":
			mu.Lock()
			deletes = append(deletes, r.URL.Path)
			mu.Unlock()
			w.WriteHeader(http.StatusNoContent)
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
		}
	}))
	defer srv.Close()

	cutoff := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	if err := sweepWarmPoolsWithClient(context.Background(), provider.NewClientWithToken(srv.URL, "x"), cutoff); err != nil {
		t.Fatalf("sweep: %v", err)
	}
	want := "/api/v2/clouds/cld_1/warm_pools/tfacc-wp-same"
	if len(deletes) != 1 || deletes[0] != want {
		t.Fatalf("deletes = %v, want only %s (replaced and gone pools must not be deleted)", deletes, want)
	}
}
