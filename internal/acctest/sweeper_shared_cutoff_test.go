package acctest

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/anyscale/terraform-provider-anyscale/internal/provider"
)

// TestSweepProject_DeferredWhenProjectHasChildren: a project DELETE that
// returns the "still has jobs or services" 409 is a deferred skip, not a
// failure.
func TestSweepProject_DeferredWhenProjectHasChildren(t *testing.T) {
	var deletes atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet:
			w.WriteHeader(http.StatusOK)
			_, _ = fmt.Fprint(w, `{"results":[{"id":"prj_1","name":"tfacc-project-aaaa","is_default":false,"created_at":"2020-01-01T00:00:00Z"}],"metadata":{"next_paging_token":null}}`)
		case http.MethodDelete:
			deletes.Add(1)
			w.WriteHeader(http.StatusConflict)
			_, _ = fmt.Fprint(w, `{"error":{"detail":"You cannot delete a project unless it has no jobs or services."}}`)
		}
	}))
	defer server.Close()

	client := provider.NewClientWithToken(server.URL, "test-token")
	err := sweepProjectsWithClient(context.Background(), client, time.Now().Add(-time.Hour), 2*time.Hour)
	if err != nil {
		t.Fatalf("a has-children 409 must not fail the sweep, got: %v", err)
	}
	if deletes.Load() != 1 {
		t.Fatalf("expected 1 DELETE attempt, got %d", deletes.Load())
	}
}

// TestSweepProject_OtherConflictStillFails: a 409 without the has-children
// message stays an unexpected failure.
func TestSweepProject_OtherConflictStillFails(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			_, _ = fmt.Fprint(w, `{"results":[{"id":"prj_1","name":"tfacc-project-aaaa","is_default":false,"created_at":"2020-01-01T00:00:00Z"}],"metadata":{"next_paging_token":null}}`)
			return
		}
		w.WriteHeader(http.StatusConflict)
		_, _ = fmt.Fprint(w, `{"error":{"detail":"some other conflict"}}`)
	}))
	defer server.Close()

	client := provider.NewClientWithToken(server.URL, "test-token")
	if err := sweepProjectsWithClient(context.Background(), client, time.Now().Add(-time.Hour), 2*time.Hour); err == nil {
		t.Fatal("an unrelated 409 must still fail the sweep")
	}
}

// TestSweepCutoff_SharedAcrossSweepers: every sweeper must see the same
// cutoff however much later it starts. A fake clock that advances on every
// read stands in for a long child sweep.
func TestSweepCutoff_SharedAcrossSweepers(t *testing.T) {
	origNow := sweepNow
	t.Cleanup(func() {
		sweepNow = origNow
		sweepCutoffOnce = sync.Once{}
	})
	base := time.Date(2026, 1, 1, 3, 0, 0, 0, time.UTC)
	calls := 0
	sweepNow = func() time.Time {
		calls++
		return base.Add(time.Duration(calls) * 5 * time.Minute)
	}
	sweepCutoffOnce = sync.Once{}

	first, minAge, err := sharedSweepCutoff()
	if err != nil {
		t.Fatal(err)
	}
	second, _, err := sharedSweepCutoff()
	if err != nil {
		t.Fatal(err)
	}
	if !first.Equal(second) {
		t.Fatalf("cutoff moved between sweepers: %s then %s", first, second)
	}
	if want := base.Add(5*time.Minute - minAge); !first.Equal(want) {
		t.Fatalf("cutoff = %s, want %s", first, want)
	}
}

// TestSweepers_UseSharedCutoff: no sweeper may resolve its own age cutoff.
func TestSweepers_UseSharedCutoff(t *testing.T) {
	files, err := filepath.Glob("sweeper_*.go")
	if err != nil || len(files) == 0 {
		t.Fatalf("glob: %v (%d files)", err, len(files))
	}
	for _, f := range files {
		if f == "sweeper_test.go" || f == "sweeper_shared_cutoff_test.go" {
			continue
		}
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(b), "resolveSweepMinAge(") {
			t.Errorf("%s resolves its own cutoff; use sharedSweepCutoff()", f)
		}
	}
}

// TestSweepProject_PrefixAndAgeGuardsStillApply: an old project outside the
// sweepable prefixes and a young prefixed one are never deleted.
func TestSweepProject_PrefixAndAgeGuardsStillApply(t *testing.T) {
	young := time.Now().Add(-time.Minute).UTC().Format(time.RFC3339)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodDelete {
			t.Errorf("unexpected DELETE %s", r.URL.Path)
			return
		}
		_, _ = fmt.Fprintf(w, `{"results":[{"id":"p1","name":"prod-project","is_default":false,"created_at":"2020-01-01T00:00:00Z"},{"id":"p2","name":"tfacc-young","is_default":false,"created_at":%q}],"metadata":{"next_paging_token":null}}`, young)
	}))
	defer server.Close()
	client := provider.NewClientWithToken(server.URL, "test-token")
	if err := sweepProjectsWithClient(context.Background(), client, time.Now().Add(-2*time.Hour), 2*time.Hour); err != nil {
		t.Fatal(err)
	}
}

// TestSweepClouds_AgeMeasuredFromSharedInstant: a cloud that crossed the age
// threshold only after the shared sweep instant (its children's sweeps ran
// against the earlier cutoff and skipped its young children) is kept.
func TestSweepClouds_AgeMeasuredFromSharedInstant(t *testing.T) {
	minAge := 2 * time.Hour
	instant := time.Now().Add(-30 * time.Minute) // shared sweep start
	cutoff := instant.Add(-minAge)
	// 10 min younger than minAge at the instant, so ~20 min older than it now.
	between := instant.Add(-minAge + 10*time.Minute).UTC().Format(time.RFC3339)
	old := instant.Add(-minAge - time.Hour).UTC().Format(time.RFC3339)

	var deleted []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodDelete {
			deleted = append(deleted, r.URL.Path)
			w.WriteHeader(http.StatusNoContent)
			return
		}
		_, _ = fmt.Fprintf(w, `{"results":[{"id":"cld_between","name":"tfacc-between","created_at":%q},{"id":"cld_old","name":"tfacc-old","created_at":%q}],"metadata":{"next_paging_token":null}}`, between, old)
	}))
	defer server.Close()

	client := provider.NewClientWithToken(server.URL, "test-token")
	if err := sweepCloudsWithClient(context.Background(), client, cutoff, minAge); err != nil {
		t.Fatal(err)
	}
	if len(deleted) != 1 || deleted[0] != "/api/v2/clouds/cld_old" {
		t.Fatalf("deleted = %v, want only cld_old (cld_between must be kept)", deleted)
	}
}
