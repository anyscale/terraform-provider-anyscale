package acctest

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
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
	for _, broad := range []string{"", "-", "tfacc-", "r1", "-r1a1", "r1a1-", "-r1a1-x", "-r1-", "-ra1-", "-r1a-", "tfacc-gcs-tracing"} {
		if err := requireFilterForZeroAge(0, broad); err == nil {
			t.Errorf("a zero min age with filter %q must be refused", broad)
		}
	}
	if err := requireFilterForZeroAge(-time.Minute, "-r1a1-"); err == nil {
		t.Error("a negative min age must be refused even with a run tag")
	}
	if err := requireFilterForZeroAge(-time.Minute, ""); err == nil {
		t.Error("a negative min age must be refused")
	}
	for _, ok := range []string{"-r1a1-", "-r12345678901a2-"} {
		if err := requireFilterForZeroAge(0, ok); err != nil {
			t.Errorf("a zero min age with run tag %q must be allowed: %v", ok, err)
		}
	}
	if err := requireFilterForZeroAge(2*time.Hour, ""); err != nil {
		t.Errorf("the default min age with no filter must be allowed: %v", err)
	}
	if err := requireFilterForZeroAge(45*time.Minute, "anything"); err != nil {
		t.Errorf("a positive min age takes any filter: %v", err)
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
	if got, err := runTaggedSlug("gcs-tracing", ""); err != nil || got != "gcs-tracing" {
		t.Errorf("empty tag must keep today's slug, got %q, %v", got, err)
	}
	if got, err := runTaggedSlug("gcs-tracing", "r123a1"); err != nil || got != "gcs-tracing-r123a1" {
		t.Errorf("got %q, %v", got, err)
	}
	for _, bad := range []string{"R1", "a-b", "a b", strings.Repeat("a", 25)} {
		if _, err := runTaggedSlug("x", bad); err == nil {
			t.Errorf("tag %q must be rejected", bad)
		}
	}
}

// With a name filter and a zero min age the sweeper must send DELETE only for
// the services whose name contains the filter.
func TestSweepServices_NameFilterSelectsOnlyMatches(t *testing.T) {
	shortTerminateWait(t, time.Second, 5*time.Millisecond)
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
	shortTerminateWait(t, time.Second, 5*time.Millisecond)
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
		tagged, err := runTaggedSlug(slug, tag)
		if err != nil {
			t.Fatal(err)
		}
		name := "tfacc-" + tagged + "-" + strings.Repeat("z", 8)
		if len(name) > 63 {
			t.Errorf("%q is %d characters, over the 63-character DNS label limit", name, len(name))
		}
	}
}

// shortTerminateWait shrinks the sweeper's terminate wait for a test.
func shortTerminateWait(t *testing.T, wait, tick time.Duration) {
	t.Helper()
	origWait, origTick, origRelist := sweepServiceMaxTerminateWait, sweepServiceTerminatePollTick, sweepServiceRelistDelay
	sweepServiceMaxTerminateWait, sweepServiceTerminatePollTick, sweepServiceRelistDelay = wait, tick, time.Millisecond
	t.Cleanup(func() {
		sweepServiceMaxTerminateWait, sweepServiceTerminatePollTick, sweepServiceRelistDelay = origWait, origTick, origRelist
	})
}

// termMock serves three RUNNING services. stuck lists IDs whose state never
// leaves STOPPING; the rest report TERMINATED from their first poll.
type termMock struct {
	mu     sync.Mutex
	events []string // "POST id", "GET id", "DELETE id", in arrival order
	stuck  map[string]bool
}

func (m *termMock) handler(ids ...string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := strings.TrimPrefix(r.URL.Path, "/api/v2/services-v2/")
		id := strings.Trim(strings.TrimSuffix(path, "/terminate"), "/")
		m.mu.Lock()
		defer m.mu.Unlock()
		switch {
		case r.Method == http.MethodGet && id == "":
			now := time.Now().UTC().Format(time.RFC3339)
			var items []string
			for _, i := range ids {
				items = append(items, fmt.Sprintf(`{"id":%q,"name":"tfacc-x-r1a1-%s","current_state":"RUNNING","created_at":%q}`, i, i, now))
			}
			_, _ = fmt.Fprintf(w, `{"results":[%s],"metadata":{"next_paging_token":null}}`, strings.Join(items, ","))
		case r.Method == http.MethodPost:
			m.events = append(m.events, "POST "+id)
			w.WriteHeader(http.StatusAccepted)
		case r.Method == http.MethodGet:
			m.events = append(m.events, "GET "+id)
			state := "TERMINATED"
			if m.stuck[id] {
				state = "STOPPING"
			}
			_, _ = fmt.Fprintf(w, `{"result":{"current_state":%q}}`, state)
		case r.Method == http.MethodDelete:
			m.events = append(m.events, "DELETE "+id)
			w.WriteHeader(http.StatusNoContent)
		}
	})
}

// Every terminate is sent before any poll, so a slow service cannot delay the
// terminate of the ones listed after it.
func TestSweepServices_TerminatesAllBeforePolling(t *testing.T) {
	shortTerminateWait(t, 2*time.Second, 5*time.Millisecond)
	m := &termMock{}
	server := httptest.NewServer(m.handler("svc_a", "svc_b", "svc_c"))
	defer server.Close()

	client := provider.NewClientWithToken(server.URL, "test-token")
	if err := sweepServicesWithClient(context.Background(), client, time.Now().Add(time.Minute), 0, "-r1a1-"); err != nil {
		t.Fatalf("sweep failed: %v", err)
	}
	lastPost, firstPoll, deletes := -1, len(m.events), 0
	for i, e := range m.events {
		switch {
		case strings.HasPrefix(e, "POST"):
			lastPost = i
		case strings.HasPrefix(e, "GET") && i < firstPoll:
			firstPoll = i
		case strings.HasPrefix(e, "DELETE"):
			deletes++
		}
	}
	if lastPost < 0 || lastPost > firstPoll {
		t.Fatalf("all three terminates must precede the first poll; events: %v", m.events)
	}
	if deletes != 3 {
		t.Fatalf("expected 3 DELETEs, got %d; events: %v", deletes, m.events)
	}
}

// The terminate wait is one bound for the whole batch: services that never
// terminate cost one wait in total, not one each, and the ones that do
// terminate are still deleted.
func TestSweepServices_OneSharedTerminateDeadline(t *testing.T) {
	const wait = 300 * time.Millisecond
	shortTerminateWait(t, wait, 5*time.Millisecond)
	m := &termMock{stuck: map[string]bool{"svc_a": true, "svc_b": true, "svc_c": true}}
	server := httptest.NewServer(m.handler("svc_a", "svc_b", "svc_c", "svc_d"))
	defer server.Close()

	client := provider.NewClientWithToken(server.URL, "test-token")
	start := time.Now()
	err := sweepServicesWithClient(context.Background(), client, time.Now().Add(time.Minute), 0, "-r1a1-")
	elapsed := time.Since(start)
	if err == nil || !strings.Contains(err.Error(), "3 failure(s)") {
		t.Fatalf("three stuck services must fail the sweep with 3 failures, got: %v", err)
	}
	if elapsed > 2*wait {
		t.Fatalf("waited %s for three stuck services; one shared %s deadline should cap it near %s", elapsed, wait, wait)
	}
	var deletedD bool
	for _, e := range m.events {
		deletedD = deletedD || e == "DELETE svc_d"
	}
	if !deletedD {
		t.Fatalf("the service that did terminate must still be deleted; events: %v", m.events)
	}
}

// A create already sent when the run was cancelled can finish after the first
// list. The sweep lists again by the same filter and terminates what is new.
func TestSweepServices_RelistsForLateCreates(t *testing.T) {
	shortTerminateWait(t, 2*time.Second, 5*time.Millisecond)
	var mu sync.Mutex
	var events []string
	lists := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		path := strings.TrimPrefix(r.URL.Path, "/api/v2/services-v2/")
		id := strings.Trim(strings.TrimSuffix(path, "/terminate"), "/")
		now := time.Now().UTC().Format(time.RFC3339)
		item := func(i string) string {
			return fmt.Sprintf(`{"id":%q,"name":"tfacc-x-r1a1-%s","current_state":"RUNNING","created_at":%q}`, i, i, now)
		}
		switch {
		case r.Method == http.MethodGet && id == "":
			lists++
			items := item("svc_early")
			if lists > 1 {
				items += "," + item("svc_late") + "," + fmt.Sprintf(`{"id":"svc_other","name":"tfacc-x-r2a1-zzz","current_state":"RUNNING","created_at":%q}`, now)
			}
			_, _ = fmt.Fprintf(w, `{"results":[%s],"metadata":{"next_paging_token":null}}`, items)
		case r.Method == http.MethodPost:
			events = append(events, "POST "+id)
			w.WriteHeader(http.StatusAccepted)
		case r.Method == http.MethodGet:
			_, _ = fmt.Fprint(w, `{"result":{"current_state":"TERMINATED"}}`)
		case r.Method == http.MethodDelete:
			events = append(events, "DELETE "+id)
			w.WriteHeader(http.StatusNoContent)
		}
	}))
	defer server.Close()

	client := provider.NewClientWithToken(server.URL, "test-token")
	if err := sweepServicesWithClient(context.Background(), client, time.Now(), 0, "-r1a1-"); err != nil {
		t.Fatalf("sweep failed: %v", err)
	}
	got := strings.Join(events, ",")
	for _, want := range []string{"POST svc_early", "POST svc_late", "DELETE svc_early", "DELETE svc_late"} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in %s", want, got)
		}
	}
	if strings.Contains(got, "svc_other") {
		t.Errorf("another run's service was touched: %s", got)
	}
}

// In a run-scoped sweep the tag is the authority: a service with a missing or
// future created_at is still terminated, not skipped as "too young".
func TestSweepServices_RunScopedIgnoresCreatedAt(t *testing.T) {
	shortTerminateWait(t, 2*time.Second, 5*time.Millisecond)
	var mu sync.Mutex
	var deleted []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch r.Method {
		case http.MethodGet:
			_, _ = fmt.Fprint(w, `{"results":[
{"id":"svc_bad","name":"tfacc-x-r1a1-a","current_state":"TERMINATED","created_at":"not-a-date"},
{"id":"svc_future","name":"tfacc-x-r1a1-b","current_state":"TERMINATED","created_at":"2999-01-01T00:00:00Z"},
{"id":"svc_empty","name":"tfacc-x-r1a1-c","current_state":"TERMINATED","created_at":""}
],"metadata":{"next_paging_token":null}}`)
		case http.MethodDelete:
			deleted = append(deleted, r.URL.Path)
			w.WriteHeader(http.StatusNoContent)
		}
	}))
	defer server.Close()

	client := provider.NewClientWithToken(server.URL, "test-token")
	if err := sweepServicesWithClient(context.Background(), client, time.Now(), 0, "-r1a1-"); err != nil {
		t.Fatalf("sweep failed: %v", err)
	}
	if len(deleted) != 3 {
		t.Fatalf("all three tagged services must be deleted regardless of created_at, got %v", deleted)
	}
}

// A zero min age with a broad filter must be refused inside the sweep itself,
// before any request, not only where the cutoff is resolved.
func TestSweepServices_ZeroAgeBroadFilterRefusedWithoutRequests(t *testing.T) {
	shortTerminateWait(t, time.Second, 5*time.Millisecond)
	var requests int
	var mu sync.Mutex
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		requests++
		mu.Unlock()
		_, _ = fmt.Fprint(w, `{"results":[],"metadata":{"next_paging_token":null}}`)
	}))
	defer server.Close()

	client := provider.NewClientWithToken(server.URL, "test-token")
	for _, filter := range []string{"", "-", "tfacc-"} {
		if err := sweepServicesWithClient(context.Background(), client, time.Now(), 0, filter); err == nil {
			t.Errorf("zero age with filter %q must be refused", filter)
		}
	}
	if requests != 0 {
		t.Errorf("a refused sweep must send no requests, sent %d", requests)
	}
}

// A request that hangs is cut off at the shared deadline, so the sweep ends
// near it and sends no further poll once the deadline has passed.
func TestSweepServices_SlowPollBoundedByDeadline(t *testing.T) {
	const (
		wait = 300 * time.Millisecond
		// Each hanging poll lasts 10s. This wall-clock limit is only slack for a
		// busy machine; it cannot distinguish the shared deadline from a fresh
		// one per poll, so the poll count below enforces the shared deadline.
		limit = 5 * time.Second
	)
	shortTerminateWait(t, wait, 5*time.Millisecond)
	slow := make(chan struct{})
	var polls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := strings.TrimPrefix(r.URL.Path, "/api/v2/services-v2/")
		id := strings.Trim(strings.TrimSuffix(path, "/terminate"), "/")
		now := time.Now().UTC().Format(time.RFC3339)
		switch {
		case r.Method == http.MethodGet && id == "":
			var items []string
			for _, i := range []string{"svc_a", "svc_b", "svc_c"} {
				items = append(items, fmt.Sprintf(`{"id":%q,"name":"tfacc-x-r1a1-%s","current_state":"RUNNING","created_at":%q}`, i, i, now))
			}
			_, _ = fmt.Fprintf(w, `{"results":[%s],"metadata":{"next_paging_token":null}}`, strings.Join(items, ","))
		case r.Method == http.MethodPost:
			w.WriteHeader(http.StatusAccepted)
		case r.Method == http.MethodGet:
			polls.Add(1)
			select { // every poll hangs far longer than the deadline
			case <-slow:
			case <-r.Context().Done():
			case <-time.After(10 * time.Second):
			}
		}
	}))
	defer server.Close()
	defer close(slow)

	client := provider.NewClientWithToken(server.URL, "test-token")
	start := time.Now()
	err := sweepServicesWithClient(context.Background(), client, time.Now(), 0, "-r1a1-")
	elapsed := time.Since(start)
	if err == nil {
		t.Fatal("services that never answer a poll must fail the sweep")
	}
	if n := polls.Load(); n > 1 {
		t.Fatalf("%d polls reached the server; after the shared deadline no further poll may be sent", n)
	}
	if elapsed > limit {
		t.Fatalf("sweep took %s with three hanging polls; the %s shared deadline must cut them off within %s", elapsed, wait, limit)
	}
}

// With ANYSCALE_SWEEP_RELIST=false (a run that succeeded) the sweep lists once.
func TestSweepServices_RelistCanBeSkipped(t *testing.T) {
	shortTerminateWait(t, time.Second, 5*time.Millisecond)
	t.Setenv("ANYSCALE_SWEEP_RELIST", "false")
	var lists int
	var mu sync.Mutex
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && strings.Trim(strings.TrimPrefix(r.URL.Path, "/api/v2/services-v2/"), "/") == "" {
			mu.Lock()
			lists++
			mu.Unlock()
		}
		_, _ = fmt.Fprint(w, `{"results":[],"metadata":{"next_paging_token":null}}`)
	}))
	defer server.Close()

	client := provider.NewClientWithToken(server.URL, "test-token")
	if err := sweepServicesWithClient(context.Background(), client, time.Now(), 0, "-r1a1-"); err != nil {
		t.Fatal(err)
	}
	if lists != 1 {
		t.Fatalf("expected one list with the re-list skipped, got %d", lists)
	}
}

// A service that was still starting is removed by the backend when it is
// terminated, and the poll then answers 403 (404 on the older access model).
// Either means gone: the sweep succeeds instead of failing the cleanup step.
func TestSweepServices_PollForbiddenOrNotFoundMeansGone(t *testing.T) {
	for _, gone := range []int{http.StatusForbidden, http.StatusNotFound} {
		shortTerminateWait(t, time.Second, 5*time.Millisecond)
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			path := strings.TrimPrefix(r.URL.Path, "/api/v2/services-v2/")
			switch {
			case r.Method == http.MethodGet && strings.Trim(path, "/") == "":
				now := time.Now().UTC().Format(time.RFC3339)
				_, _ = fmt.Fprintf(w, `{"results":[{"id":"svc_a","name":"tfacc-x-r1a1-a","current_state":"STARTING","created_at":%q}],"metadata":{"next_paging_token":null}}`, now)
			case r.Method == http.MethodPost:
				w.WriteHeader(http.StatusAccepted)
			case r.Method == http.MethodGet:
				w.WriteHeader(gone)
			default:
				t.Errorf("a service that is gone must not be deleted again: %s %s", r.Method, r.URL.Path)
			}
		}))
		client := provider.NewClientWithToken(server.URL, "test-token")
		err := sweepServicesWithClient(context.Background(), client, time.Now(), 0, "-r1a1-")
		server.Close()
		if err != nil {
			t.Errorf("poll status %d means the service is gone; the sweep must succeed, got: %v", gone, err)
		}
	}
}
