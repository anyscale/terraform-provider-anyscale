package acctest

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/anyscale/terraform-provider-anyscale/internal/provider"
)

func TestServiceSweepSelects(t *testing.T) {
	for _, tc := range []struct {
		name, filter string
		want         bool
	}{
		{"tfacc-gcs-tracing-r1a1-abcd1234", "-r1a1-", true},
		{"tfacc-gcs-tracing-r1a10-abcd1234", "-r1a1-", false}, // another attempt's tag
		{"tfacc-gcs-tracing-r2a1-abcd1234", "-r1a1-", false},  // another run
		{"prod-service-r1a1-x", "-r1a1-", false},              // matches the filter, not a sweepable prefix
		{"customer-r1a1", "", false},                          // no filter, still needs the prefix
		{"tfacc-anything", "", true},                          // no filter: today's behavior
	} {
		if got := serviceSweepSelects(tc.name, tc.filter); got != tc.want {
			t.Errorf("serviceSweepSelects(%q, %q) = %v, want %v", tc.name, tc.filter, got, tc.want)
		}
	}
}

func TestRequireFilterForZeroAge(t *testing.T) {
	if err := requireFilterForZeroAge(0, ""); err == nil {
		t.Error("a zero min age with no name filter must be refused")
	}
	if err := requireFilterForZeroAge(-time.Minute, ""); err == nil {
		t.Error("a negative min age with no name filter must be refused")
	}
	if err := requireFilterForZeroAge(0, "-r1a1-"); err != nil {
		t.Errorf("a zero min age with a name filter must be allowed: %v", err)
	}
	if err := requireFilterForZeroAge(2*time.Hour, ""); err != nil {
		t.Errorf("the default min age with no filter must be allowed: %v", err)
	}
}

func TestCheckNameFilterScope(t *testing.T) {
	if err := checkNameFilterScope("-r1a1-", ""); err == nil {
		t.Error("a name filter on a full sweep must be refused")
	}
	if err := checkNameFilterScope("-r1a1-", "anyscale_project"); err == nil {
		t.Error("a name filter on another sweeper must be refused")
	}
	if err := checkNameFilterScope("-r1a1-", "anyscale_service"); err != nil {
		t.Errorf("a name filter on the services sweeper must be allowed: %v", err)
	}
	if err := checkNameFilterScope("", ""); err != nil {
		t.Errorf("no filter must not constrain the sweep: %v", err)
	}
}

func TestRunTaggedSlug(t *testing.T) {
	if got := runTaggedSlug("gcs-tracing", ""); got != "gcs-tracing" {
		t.Errorf("empty tag must keep today's slug, got %q", got)
	}
	if got := runTaggedSlug("gcs-tracing", "r123a1"); got != "gcs-tracing-r123a1" {
		t.Errorf("got %q", got)
	}
	for _, bad := range []string{"R1", "a-b", "a b", strings.Repeat("a", 25)} {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("tag %q must be rejected", bad)
				}
			}()
			runTaggedSlug("x", bad)
		}()
	}
}

// With a name filter and a zero min age the sweeper must send DELETE only for
// the services whose name contains the filter.
func TestSweepServices_NameFilterSelectsOnlyMatches(t *testing.T) {
	var mu sync.Mutex
	var deleted []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet:
			now := time.Now().UTC().Format(time.RFC3339)
			_, _ = fmt.Fprintf(w, `{"results":[
{"id":"svc_mine","name":"tfacc-gcs-tracing-r1a1-aaaa","current_state":"TERMINATED","created_at":%[1]q},
{"id":"svc_other_run","name":"tfacc-gcs-tracing-r2a1-bbbb","current_state":"TERMINATED","created_at":%[1]q},
{"id":"svc_other_attempt","name":"tfacc-gcs-tracing-r1a10-cccc","current_state":"TERMINATED","created_at":%[1]q},
{"id":"svc_unprefixed","name":"keep-r1a1-dddd","current_state":"TERMINATED","created_at":%[1]q}
],"metadata":{"next_paging_token":null}}`, now)
		case http.MethodDelete:
			mu.Lock()
			deleted = append(deleted, r.URL.Path)
			mu.Unlock()
			w.WriteHeader(http.StatusNoContent)
		}
	}))
	defer server.Close()

	client := provider.NewClientWithToken(server.URL, "test-token")
	cutoff := time.Now().Add(time.Minute) // min age 0: everything counts as old enough
	if err := sweepServicesWithClient(context.Background(), client, cutoff, 0, "-r1a1-"); err != nil {
		t.Fatalf("sweep failed: %v", err)
	}
	if len(deleted) != 1 || !strings.HasSuffix(deleted[0], "/svc_mine") {
		t.Fatalf("expected exactly one DELETE, for svc_mine; got %v", deleted)
	}
}

// A terminate that fails must fail the sweep, so the cleanup step goes red
// instead of leaving a live service behind unnoticed.
func TestSweepServices_TerminateFailureFailsSweep(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			now := time.Now().UTC().Format(time.RFC3339)
			_, _ = fmt.Fprintf(w, `{"results":[{"id":"svc_mine","name":"tfacc-x-r1a1-aaaa","current_state":"RUNNING","created_at":%q}],"metadata":{"next_paging_token":null}}`, now)
			return
		}
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer server.Close()

	client := provider.NewClientWithToken(server.URL, "test-token")
	if err := sweepServicesWithClient(context.Background(), client, time.Now().Add(time.Minute), 0, "-r1a1-"); err == nil {
		t.Fatal("a failed terminate must fail the sweep")
	}
}

// The process-wide cutoff is where a zero min age reaches every sweeper, so the
// refusal must hold there and not only in the helper.
func TestSharedSweepCutoff_ZeroAgeNeedsNameFilter(t *testing.T) {
	t.Cleanup(func() { sweepCutoffOnce = sync.Once{} })

	t.Setenv("ANYSCALE_SWEEP_MIN_AGE", "0")
	t.Setenv(sweepNameContainsEnv, "")
	sweepCutoffOnce = sync.Once{}
	if _, _, err := sharedSweepCutoff(); err == nil {
		t.Fatal("ANYSCALE_SWEEP_MIN_AGE=0 without a name filter must be refused")
	}

	t.Setenv(sweepNameContainsEnv, "-r1a1-")
	sweepCutoffOnce = sync.Once{}
	if _, _, err := sharedSweepCutoff(); err != nil {
		t.Fatalf("ANYSCALE_SWEEP_MIN_AGE=0 with a name filter must be allowed: %v", err)
	}
}

// The longest tagged name CI can produce must stay a valid DNS label (63): the
// backend turns a service name into Kubernetes object names on Kubernetes
// clouds, and cuts anything past its own limit there. The tag is
// "r<run id>a<attempt>"; 12 and 3 digits leave room to grow.
func TestRunTaggedSlug_WorstCaseNameFitsDNSLabel(t *testing.T) {
	tag := "r" + strings.Repeat("9", 12) + "a" + strings.Repeat("9", 3)
	for _, slug := range []string{"gcs-tracing", "inplace-carry"} {
		name := "tfacc-" + runTaggedSlug(slug, tag) + "-" + strings.Repeat("z", 8)
		if len(name) > 63 {
			t.Errorf("%q is %d characters, over the 63-character DNS label limit", name, len(name))
		}
	}
}
