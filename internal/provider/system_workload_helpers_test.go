package provider

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"
)

// systemClusterMockServer is a stateful describe_system_workload mock: it serves states[n] on
// the nth request (clamped to the last entry once exhausted, matching serviceStatePollTestServer's
// shape in service_helpers_test.go) and records the start_cluster query value seen on every
// request, so a test can assert that every poll passes start_cluster=false directly against
// the wire, not just against what the Go code intends to send.
type systemClusterMockServer struct {
	mu                 sync.Mutex
	states             []string
	requestCount       int32
	startClusterValues []string
}

func newSystemClusterStatePollTestServer(t *testing.T, states []string) (*httptest.Server, *systemClusterMockServer) {
	t.Helper()
	s := &systemClusterMockServer{states: states}

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		idx := int(s.requestCount)
		if idx >= len(s.states) {
			idx = len(s.states) - 1
		}
		s.requestCount++
		s.startClusterValues = append(s.startClusterValues, r.URL.Query().Get("start_cluster"))
		status := s.states[idx]
		s.mu.Unlock()

		result := DescribeSystemWorkloadResult{Status: &status}
		w.WriteHeader(http.StatusOK)
		_ = json.NewEncoder(w).Encode(DescribeSystemWorkloadResponse{Result: result})
	}))
	t.Cleanup(server.Close)
	return server, s
}

func (s *systemClusterMockServer) snapshot() (requestCount int32, startClusterValues []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.requestCount, append([]string(nil), s.startClusterValues...)
}

func TestEvaluateSystemClusterState(t *testing.T) {
	running := "Running"
	startingUp := "StartingUp"
	startupErrored := "StartupErrored"
	updatingErrored := "UpdatingErrored"
	terminatingErrored := "TerminatingErrored"
	terminating := "Terminating"
	unknown := "Unknown"
	terminated := "Terminated"

	tests := []struct {
		name       string
		status     *string
		target     string
		wantDone   bool
		wantErr    bool
		wantErrSub string
	}{
		{name: "matches target", status: &running, target: systemClusterStateRunning, wantDone: true, wantErr: false},
		{name: "nil status does not match target", status: nil, target: systemClusterStateRunning, wantDone: false, wantErr: false},
		{name: "still starting up", status: &startingUp, target: systemClusterStateRunning, wantDone: false, wantErr: false},
		{name: "StartupErrored is terminal failure", status: &startupErrored, target: systemClusterStateRunning, wantDone: true, wantErr: true, wantErrSub: "StartupErrored"},
		{name: "UpdatingErrored is terminal failure", status: &updatingErrored, target: systemClusterStateRunning, wantDone: true, wantErr: true, wantErrSub: "UpdatingErrored"},
		{name: "TerminatingErrored is terminal failure", status: &terminatingErrored, target: systemClusterStateRunning, wantDone: true, wantErr: true, wantErrSub: "TerminatingErrored"},
		{name: "Terminating is not terminal - continues", status: &terminating, target: systemClusterStateRunning, wantDone: false, wantErr: false},
		{name: "Unknown is not terminal - continues", status: &unknown, target: systemClusterStateRunning, wantDone: false, wantErr: false},
		{name: "Terminated is not terminal - continues (confirmed live: the normal first-poll-after-Create response)", status: &terminated, target: systemClusterStateRunning, wantDone: false, wantErr: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			done, err := evaluateSystemClusterState(&DescribeSystemWorkloadResult{Status: tt.status}, tt.target, "cld_test")
			if done != tt.wantDone {
				t.Errorf("done = %v, want %v", done, tt.wantDone)
			}
			if tt.wantErr && err == nil {
				t.Fatal("err = nil, want an error")
			}
			if !tt.wantErr && err != nil {
				t.Fatalf("err = %v, want nil", err)
			}
			if tt.wantErrSub != "" && !strings.Contains(err.Error(), tt.wantErrSub) {
				t.Errorf("err = %q, want it to contain %q", err.Error(), tt.wantErrSub)
			}
		})
	}
}

// TestEvaluateSystemClusterState_ErrorNamesTheCloud proves the terminal-failure error identifies
// which cloud it's about - describe's response has no separate message field to enrich the
// error with (see systemClusterErrorStates' doc comment), so the cloud id is the one piece of
// context this provider can add.
func TestEvaluateSystemClusterState_ErrorNamesTheCloud(t *testing.T) {
	errored := "StartupErrored"
	_, err := evaluateSystemClusterState(&DescribeSystemWorkloadResult{Status: &errored}, systemClusterStateRunning, "cld_specific")
	if err == nil {
		t.Fatal("err = nil, want an error")
	}
	if !strings.Contains(err.Error(), "cld_specific") {
		t.Errorf("err = %q, want it to name the cloud id cld_specific", err.Error())
	}
}

// TestWaitForSystemClusterStateWithTiming_TerminatedThenRunningIsQuiet: describe(start_cluster=true)
// against a cloud with no prior cluster creates one and returns
// status=Terminated immediately, before the async StartingUp transition is even visible - so
// this is the expected first-poll response on every Create, not an edge case. This test proves
// it settles at Running without erroring, same as any other transitional sequence.
func TestWaitForSystemClusterStateWithTiming_TerminatedThenRunningIsQuiet(t *testing.T) {
	server, mock := newSystemClusterStatePollTestServer(t, []string{"Terminated", "StartingUp", "Running"})
	client := NewClientWithToken(server.URL, "test-token")

	result, err := waitForSystemClusterStateWithTiming(context.Background(), client, "cld_fresh", systemClusterStateRunning, 200*time.Millisecond, 5*time.Millisecond)

	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if result == nil || result.Status == nil || *result.Status != "Running" {
		t.Fatalf("result = %+v, want Status Running", result)
	}
	if count, _ := mock.snapshot(); count < 3 {
		t.Errorf("requestCount = %d, want at least 3 (Terminated + StartingUp polls before Running)", count)
	}
}

// TestWaitForSystemClusterStateWithTiming_SettlesAtRunning: a cluster that reports
// transitional states for a couple of polls before reaching Running must be waited out, not
// just checked once - the >=3-request assertion is what actually proves the loop polls
// repeatedly rather than trusting a single describe call.
func TestWaitForSystemClusterStateWithTiming_SettlesAtRunning(t *testing.T) {
	server, mock := newSystemClusterStatePollTestServer(t, []string{"StartingUp", "StartingUp", "Running"})
	client := NewClientWithToken(server.URL, "test-token")

	result, err := waitForSystemClusterStateWithTiming(context.Background(), client, "cld_abc", systemClusterStateRunning, 200*time.Millisecond, 5*time.Millisecond)

	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if result == nil || result.Status == nil || *result.Status != "Running" {
		t.Fatalf("result = %+v, want Status Running", result)
	}
	if count, _ := mock.snapshot(); count < 3 {
		t.Errorf("requestCount = %d, want at least 3 (2 StartingUp polls before Running)", count)
	}
}

// TestWaitForSystemClusterStateWithTiming_SurfacesTerminalErrors covers each of the
// three terminal-error buckets through the real polling loop (StartingUp first), not just
// evaluateSystemClusterState in isolation. Note: unlike Service's equivalent, describe's
// response carries no separate error-message field (traced directly against
// DescribeSystemWorkloadResponse in the real backend - cluster_id/workload_names/
// workload_service_url/workload_service_url_auth/status/is_enabled, nothing else), so there is
// no richer message to assert beyond the state name itself - a documented gap, not an omission
// in this test.
func TestWaitForSystemClusterStateWithTiming_SurfacesTerminalErrors(t *testing.T) {
	for _, state := range []string{"StartupErrored", "UpdatingErrored", "TerminatingErrored"} {
		t.Run(state, func(t *testing.T) {
			server, mock := newSystemClusterStatePollTestServer(t, []string{"StartingUp", state})
			client := NewClientWithToken(server.URL, "test-token")

			result, err := waitForSystemClusterStateWithTiming(context.Background(), client, "cld_x", systemClusterStateRunning, 200*time.Millisecond, 5*time.Millisecond)

			if err == nil {
				t.Fatalf("err = nil, want an error for %s", state)
			}
			if !strings.Contains(err.Error(), state) {
				t.Errorf("err = %q, want it to contain %q", err.Error(), state)
			}
			if result == nil || result.Status == nil || *result.Status != state {
				t.Fatalf("result = %+v, want the last-observed %s result returned alongside the error", result, state)
			}
			if count, _ := mock.snapshot(); count < 2 {
				t.Errorf("requestCount = %d, want at least 2 (1 StartingUp poll before the failure surfaces)", count)
			}
		})
	}
}

// TestWaitForSystemClusterStateWithTiming_ContinuesOnUnknownAndTerminating: Terminating
// and Unknown are deliberately excluded from systemClusterContinueStates (the backend's own
// no-op-retry-start bucket excludes them too), so this proves the fallback still treats them
// as "keep polling", not a hard error, by settling at Running
// right after seeing both.
func TestWaitForSystemClusterStateWithTiming_ContinuesOnUnknownAndTerminating(t *testing.T) {
	server, mock := newSystemClusterStatePollTestServer(t, []string{"Terminating", "Unknown", "Running"})
	client := NewClientWithToken(server.URL, "test-token")

	result, err := waitForSystemClusterStateWithTiming(context.Background(), client, "cld_edge", systemClusterStateRunning, 200*time.Millisecond, 5*time.Millisecond)

	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if result == nil || result.Status == nil || *result.Status != "Running" {
		t.Fatalf("result = %+v, want Status Running", result)
	}
	if count, _ := mock.snapshot(); count < 3 {
		t.Errorf("requestCount = %d, want at least 3 (Terminating + Unknown polls before Running)", count)
	}
}

// TestWaitForSystemClusterStateWithTiming_TimesOutOnUnrecognizedState
// (mirrors TestWaitForServiceStateWithTiming_TimesOutOnUnrecognizedState): continuing to poll
// through an edge/unrecognized state must not mean polling forever - the timeout backstop must
// still fire for a state that never resolves.
func TestWaitForSystemClusterStateWithTiming_TimesOutOnUnrecognizedState(t *testing.T) {
	server, mock := newSystemClusterStatePollTestServer(t, []string{"Terminating"})
	client := NewClientWithToken(server.URL, "test-token")

	result, err := waitForSystemClusterStateWithTiming(context.Background(), client, "cld_stuck", systemClusterStateRunning, 17*time.Millisecond, 5*time.Millisecond)

	if err == nil {
		t.Fatal("err = nil, want a timeout error")
	}
	if !strings.Contains(err.Error(), "timed out") {
		t.Errorf("err = %q, want it to mention timing out", err.Error())
	}
	if result == nil || result.Status == nil || *result.Status != "Terminating" {
		t.Fatalf("result = %+v, want the last-observed Terminating result returned alongside the timeout error", result)
	}
	if count, _ := mock.snapshot(); count == 0 {
		t.Error("requestCount = 0, want at least one poll before timing out")
	}
}

// TestWaitForSystemClusterStateWithTiming_TimesOut: a recognized transitional state that
// never settles must give up within roughly the caller's timeout, not hang forever. The
// wall-clock sanity bound catches a regression that ignores the timeout entirely.
func TestWaitForSystemClusterStateWithTiming_TimesOut(t *testing.T) {
	server, mock := newSystemClusterStatePollTestServer(t, []string{"StartingUp"})
	client := NewClientWithToken(server.URL, "test-token")

	start := time.Now()
	result, err := waitForSystemClusterStateWithTiming(context.Background(), client, "cld_stuck2", systemClusterStateRunning, 17*time.Millisecond, 5*time.Millisecond)
	elapsed := time.Since(start)

	if err == nil {
		t.Fatal("err = nil, want a timeout error")
	}
	if !strings.Contains(err.Error(), "timed out") {
		t.Errorf("err = %q, want it to mention timing out", err.Error())
	}
	if result == nil || result.Status == nil || *result.Status != "StartingUp" {
		t.Fatalf("result = %+v, want the last-observed StartingUp result returned alongside the timeout error", result)
	}
	if count, _ := mock.snapshot(); count == 0 {
		t.Error("requestCount = 0, want at least one poll before timing out")
	}
	if elapsed > 500*time.Millisecond {
		t.Errorf("elapsed = %s, want well under 500ms (timeout=17ms, interval=5ms) - looks like it did not honor the short timeout", elapsed)
	}
}

// TestWaitForSystemClusterStateWithTiming_ContextCancelled: an already-cancelled context
// (e.g. Terraform interrupting the apply) must stop the wait promptly instead of spending the
// full timeout polling.
func TestWaitForSystemClusterStateWithTiming_ContextCancelled(t *testing.T) {
	server, _ := newSystemClusterStatePollTestServer(t, []string{"StartingUp"})
	client := NewClientWithToken(server.URL, "test-token")

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	start := time.Now()
	_, err := waitForSystemClusterStateWithTiming(ctx, client, "cld_cancel", systemClusterStateRunning, 5*time.Second, 2*time.Second)
	elapsed := time.Since(start)

	if err == nil {
		t.Fatal("err = nil, want context.Canceled")
	}
	if elapsed > 500*time.Millisecond {
		t.Errorf("elapsed = %s, want well under 500ms - cancellation should stop the wait immediately, not wait out the 2s interval", elapsed)
	}
}

// TestWaitForSystemClusterStateWithTiming_AlwaysPassesStartClusterFalse asserts that
// every poll this loop issues while the cluster is transitioning
// normally must send start_cluster=false on the wire, never true or omitted (the router defaults
// a missing start_cluster to true - a loop that ever sends true or omits it would silently
// re-request a start on that tick).
//
// Scoped deliberately to a scenario that never sees Terminated twice in a row: the backstop
// added alongside waitForSystemClusterEnabled DOES intentionally send start_cluster=true again
// if Terminated persists past its expected one-off first-poll appearance (see
// TestWaitForSystemClusterStateWithTiming_BackstopReissuesStartOnPersistedTerminated) - that is
// a deliberate, separate exception to the invariant this test asserts, not a contradiction of it.
func TestWaitForSystemClusterStateWithTiming_AlwaysPassesStartClusterFalse(t *testing.T) {
	server, mock := newSystemClusterStatePollTestServer(t, []string{"StartingUp", "StartingUp", "Running"})
	client := NewClientWithToken(server.URL, "test-token")

	_, err := waitForSystemClusterStateWithTiming(context.Background(), client, "cld_safety", systemClusterStateRunning, 200*time.Millisecond, 5*time.Millisecond)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	count, values := mock.snapshot()
	if count < 3 {
		t.Fatalf("requestCount = %d, want at least 3 to make this assertion meaningful", count)
	}
	for i, v := range values {
		if v != "false" {
			t.Errorf("poll #%d sent start_cluster=%q, want \"false\" on every poll (a bare omission or \"true\" would re-request a start)", i+1, v)
		}
	}
}

func TestDescribeSystemWorkload_HitsExpectedEndpointAndQueryParams(t *testing.T) {
	var gotPath, gotMethod string
	var gotQuery url.Values

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotMethod = r.Method
		gotQuery = r.URL.Query()
		if r.Body != nil {
			var buf [1]byte
			if n, _ := r.Body.Read(buf[:]); n != 0 {
				t.Errorf("expected an empty request body (query-param-only call), read %d byte(s)", n)
			}
		}
		status := "Running"
		w.WriteHeader(http.StatusOK)
		_ = json.NewEncoder(w).Encode(DescribeSystemWorkloadResponse{Result: DescribeSystemWorkloadResult{Status: &status, IsEnabled: true}})
	}))
	t.Cleanup(server.Close)

	client := NewClientWithToken(server.URL, "test-token")
	result, err := describeSystemWorkload(context.Background(), client, "cld_123", true)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if result == nil || result.Status == nil || *result.Status != "Running" || !result.IsEnabled {
		t.Fatalf("result = %+v, unexpected", result)
	}

	if gotMethod != http.MethodPost {
		t.Errorf("method = %s, want POST", gotMethod)
	}
	if gotPath != "/api/v2/system_workload/cld_123/describe" {
		t.Errorf("path = %s, want /api/v2/system_workload/cld_123/describe", gotPath)
	}
	if got := gotQuery.Get("workload_name"); got != systemWorkloadNameRayObsEventsAPIService {
		t.Errorf("workload_name = %q, want %q", got, systemWorkloadNameRayObsEventsAPIService)
	}
	if got := gotQuery.Get("start_cluster"); got != "true" {
		t.Errorf("start_cluster = %q, want \"true\"", got)
	}
	if gotQuery.Has("cloud_resource_id") {
		t.Errorf("cloud_resource_id should never be sent (every real caller omits it), got %q", gotQuery.Get("cloud_resource_id"))
	}
}

func TestEnableSystemCluster_HitsExpectedEndpoint(t *testing.T) {
	var gotPath, gotMethod string

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path + "?" + r.URL.RawQuery
		gotMethod = r.Method
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(server.Close)

	client := NewClientWithToken(server.URL, "test-token")
	if err := enableSystemCluster(context.Background(), client, "cld_456", true); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if gotMethod != http.MethodPut {
		t.Errorf("method = %s, want PUT", gotMethod)
	}
	wantPath := "/api/v2/clouds/cld_456/update_system_cluster_config?is_enabled=true"
	if gotPath != wantPath {
		t.Errorf("path = %s, want %s", gotPath, wantPath)
	}
}

func TestTerminateSystemCluster_HitsExpectedEndpoint(t *testing.T) {
	var gotPath, gotMethod string

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotMethod = r.Method
		w.WriteHeader(http.StatusAccepted)
		_ = json.NewEncoder(w).Encode(map[string]any{"result": map[string]any{}})
	}))
	t.Cleanup(server.Close)

	client := NewClientWithToken(server.URL, "test-token")
	if err := terminateSystemCluster(context.Background(), client, "cld_789"); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if gotMethod != http.MethodPost {
		t.Errorf("method = %s, want POST", gotMethod)
	}
	if gotPath != "/api/v2/system_workload/cld_789/terminate" {
		t.Errorf("path = %s, want /api/v2/system_workload/cld_789/terminate", gotPath)
	}
}

// decoratedSessionsTestServer serves DecoratedSessionResult rows for every request to
// /api/v2/decorated_sessions/. Like the real endpoint, it hides archived sessions unless the
// request sends archive_status=ALL. It ignores cloud_id, so the rows can include other clouds'
// sessions and the client-side cloud check is still exercised.
func decoratedSessionsTestServer(t *testing.T, rows []DecoratedSessionResult) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		visible := rows
		if r.URL.Query().Get("archive_status") != "ALL" {
			visible = nil
			for _, row := range rows {
				if row.ArchivedAt == nil {
					visible = append(visible, row)
				}
			}
		}
		w.WriteHeader(http.StatusOK)
		_ = json.NewEncoder(w).Encode(DecoratedSessionsListResponse{Results: visible})
	}))
	t.Cleanup(server.Close)
	return server
}

func TestFindSystemWorkloadCluster_FindsMatchingCloudAmongMultiple(t *testing.T) {
	// The client-side cloud check is kept as a guard even though the request sends cloud_id: a
	// response containing other clouds' sessions must still yield this cloud's session.
	rows := []DecoratedSessionResult{
		{ID: "ses_other_cloud", CloudID: strPtr("cld_other"), IsSystemCluster: true},
		{ID: "ses_target_cloud", CloudID: strPtr("cld_target"), IsSystemCluster: true},
		{ID: "ses_unrelated_user_cluster", CloudID: strPtr("cld_target"), IsSystemCluster: false},
	}
	server := decoratedSessionsTestServer(t, rows)
	client := NewClientWithToken(server.URL, "test-token")

	got, err := findSystemWorkloadCluster(context.Background(), client, "cld_target")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got == nil || got.ClusterID != "ses_target_cloud" {
		t.Fatalf("got = %+v, want ClusterID ses_target_cloud", got)
	}
}

func TestFindSystemWorkloadCluster_MatchesViaExpandedCloudObject(t *testing.T) {
	// The wire field that actually carries the cloud identifier is a live_verify_item (source
	// shows both a plain cloud_id scalar and an expanded cloud object as possible carriers) - this
	// proves the fallback to the expanded object works when only that one is populated.
	rows := []DecoratedSessionResult{
		{ID: "ses_expanded", IsSystemCluster: true, Cloud: &struct {
			ID string `json:"id"`
		}{ID: "cld_target"}},
	}
	server := decoratedSessionsTestServer(t, rows)
	client := NewClientWithToken(server.URL, "test-token")

	got, err := findSystemWorkloadCluster(context.Background(), client, "cld_target")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got == nil || got.ClusterID != "ses_expanded" {
		t.Fatalf("got = %+v, want ClusterID ses_expanded", got)
	}
}

func TestFindSystemWorkloadCluster_IgnoresNonSystemClusterSessions(t *testing.T) {
	rows := []DecoratedSessionResult{
		{ID: "ses_user_cluster", CloudID: strPtr("cld_target"), IsSystemCluster: false},
	}
	server := decoratedSessionsTestServer(t, rows)
	client := NewClientWithToken(server.URL, "test-token")

	got, err := findSystemWorkloadCluster(context.Background(), client, "cld_target")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got != nil {
		t.Fatalf("got = %+v, want nil (a matching cloud_id with is_system_cluster=false must not match)", got)
	}
}

func TestFindSystemWorkloadCluster_NotFound(t *testing.T) {
	server := decoratedSessionsTestServer(t, nil)
	client := NewClientWithToken(server.URL, "test-token")

	got, err := findSystemWorkloadCluster(context.Background(), client, "cld_missing")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got != nil {
		t.Fatalf("got = %+v, want nil for a cloud with no system cluster session", got)
	}
}

func TestFindSystemWorkloadCluster_Paginates(t *testing.T) {
	var requests int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		w.WriteHeader(http.StatusOK)
		if r.URL.Query().Get("paging_token") == "" {
			_ = json.NewEncoder(w).Encode(DecoratedSessionsListResponse{
				Results: []DecoratedSessionResult{
					{ID: "ses_page1", CloudID: strPtr("cld_other"), IsSystemCluster: true},
				},
				Metadata: struct {
					Total           int     `json:"total"`
					NextPagingToken *string `json:"next_paging_token"`
				}{Total: 2, NextPagingToken: strPtr("page2")},
			})
			return
		}
		_ = json.NewEncoder(w).Encode(DecoratedSessionsListResponse{
			Results: []DecoratedSessionResult{
				{ID: "ses_page2_target", CloudID: strPtr("cld_target"), IsSystemCluster: true},
			},
		})
	}))
	t.Cleanup(server.Close)

	client := NewClientWithToken(server.URL, "test-token")
	got, err := findSystemWorkloadCluster(context.Background(), client, "cld_target")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got == nil || got.ClusterID != "ses_page2_target" {
		t.Fatalf("got = %+v, want the match from the second page (proves pagination is actually followed)", got)
	}
	if requests != 2 {
		t.Errorf("requests = %d, want 2 (one per page)", requests)
	}
}

// isEnabledPollTestServer is a stateful describe_system_workload mock returning is_enabled[n] on
// the nth request (clamped once exhausted), for waitForSystemClusterEnabled tests - distinct from
// systemClusterMockServer above since that one never sets is_enabled at all (always its bool
// zero-value, false), which would make it useless for asserting is_enabled transitions.
type isEnabledPollTestServer struct {
	mu           sync.Mutex
	isEnabled    []bool
	requestCount int32
}

func newIsEnabledPollTestServer(t *testing.T, isEnabled []bool) (*httptest.Server, *isEnabledPollTestServer) {
	t.Helper()
	s := &isEnabledPollTestServer{isEnabled: isEnabled}

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		idx := int(s.requestCount)
		if idx >= len(s.isEnabled) {
			idx = len(s.isEnabled) - 1
		}
		s.requestCount++
		enabled := s.isEnabled[idx]
		s.mu.Unlock()

		result := DescribeSystemWorkloadResult{IsEnabled: enabled}
		w.WriteHeader(http.StatusOK)
		_ = json.NewEncoder(w).Encode(DescribeSystemWorkloadResponse{Result: result})
	}))
	t.Cleanup(server.Close)
	return server, s
}

func (s *isEnabledPollTestServer) requests() int32 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.requestCount
}

// TestWaitForSystemClusterEnabledWithTiming_SettlesTrue proves the happy path: polls until
// is_enabled reads true, then returns nil - the commit-gap window closing within the timeout.
func TestWaitForSystemClusterEnabledWithTiming_SettlesTrue(t *testing.T) {
	server, mock := newIsEnabledPollTestServer(t, []bool{false, false, true})
	client := NewClientWithToken(server.URL, "test-token")

	err := waitForSystemClusterEnabledWithTiming(context.Background(), client, "cld_gap", 200*time.Millisecond, 5*time.Millisecond)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got := mock.requests(); got < 3 {
		t.Errorf("requests = %d, want at least 3 (2 false polls before true)", got)
	}
}

// TestWaitForSystemClusterEnabledWithTiming_TimesOut proves this has its own bounded timeout,
// independent of the create-timeout used for the Running wait - a commit gap that never closes
// must not hang Create() forever.
func TestWaitForSystemClusterEnabledWithTiming_TimesOut(t *testing.T) {
	server, mock := newIsEnabledPollTestServer(t, []bool{false})
	client := NewClientWithToken(server.URL, "test-token")

	start := time.Now()
	err := waitForSystemClusterEnabledWithTiming(context.Background(), client, "cld_stuck_gap", 17*time.Millisecond, 5*time.Millisecond)
	elapsed := time.Since(start)

	if err == nil {
		t.Fatal("err = nil, want a timeout error")
	}
	if !strings.Contains(err.Error(), "timed out") {
		t.Errorf("err = %q, want it to mention timing out", err.Error())
	}
	if mock.requests() == 0 {
		t.Error("requests = 0, want at least one poll before timing out")
	}
	if elapsed > 500*time.Millisecond {
		t.Errorf("elapsed = %s, want well under 500ms (timeout=17ms, interval=5ms)", elapsed)
	}
}

// TestWaitForSystemClusterEnabledWithTiming_ContextCancelled mirrors
// TestWaitForSystemClusterStateWithTiming_ContextCancelled - an already-cancelled context must
// stop the wait promptly, not spend the full interval polling.
func TestWaitForSystemClusterEnabledWithTiming_ContextCancelled(t *testing.T) {
	server, _ := newIsEnabledPollTestServer(t, []bool{false})
	client := NewClientWithToken(server.URL, "test-token")

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	start := time.Now()
	err := waitForSystemClusterEnabledWithTiming(ctx, client, "cld_cancel_gap", 5*time.Second, 2*time.Second)
	elapsed := time.Since(start)

	if err == nil {
		t.Fatal("err = nil, want context.Canceled")
	}
	if elapsed > 500*time.Millisecond {
		t.Errorf("elapsed = %s, want well under 500ms", elapsed)
	}
}

// TestWaitForSystemClusterStateWithTiming_BackstopReissuesStartOnPersistedTerminated: Terminated
// appearing ONCE (the normal
// create-on-read first-poll shape) must NOT trigger a re-issued start, but Terminated persisting
// on a SECOND consecutive poll must - the backstop exists to recover from a cluster stuck at
// Terminated indefinitely instead of waiting out the full timeout.
func TestWaitForSystemClusterStateWithTiming_BackstopReissuesStartOnPersistedTerminated(t *testing.T) {
	server, mock := newSystemClusterStatePollTestServer(t, []string{"Terminated", "Terminated", "StartingUp", "Running"})
	client := NewClientWithToken(server.URL, "test-token")

	result, err := waitForSystemClusterStateWithTiming(context.Background(), client, "cld_backstop", systemClusterStateRunning, 200*time.Millisecond, 5*time.Millisecond)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if result == nil || result.Status == nil || *result.Status != "Running" {
		t.Fatalf("result = %+v, want Status Running", result)
	}

	_, values := mock.snapshot()
	if len(values) < 4 {
		t.Fatalf("only %d call(s) recorded, want at least 4 (2 regular polls + 1 backstop re-issue + 1 more regular poll) to check the backstop fired", len(values))
	}
	// The backstop re-issues start as a SEPARATE, additional call once it detects persistence -
	// it does not change the CURRENT poll's own start_cluster value. So the two regular polls
	// that observe Terminated (indices 0 and 1) both stay false; the backstop's own extra call
	// (index 2, immediately following poll 2) is the one and only true.
	if values[0] != "false" {
		t.Errorf("call #1 (poll) start_cluster=%q, want \"false\" - the first Terminated observation is expected and must not trigger a re-issue", values[0])
	}
	if values[1] != "false" {
		t.Errorf("call #2 (poll) start_cluster=%q, want \"false\" - the poll call itself never carries start_cluster=true, only the backstop's own extra call does", values[1])
	}
	if values[2] != "true" {
		t.Errorf("call #3 (backstop re-issue) start_cluster=%q, want \"true\" - two consecutive Terminated observations must trigger exactly one re-issued start call", values[2])
	}
	// No further re-issues once the backstop has fired once (call 4 onward must be false) - the
	// backstop is one-shot per Create()/Update() call.
	for i := 3; i < len(values); i++ {
		if values[i] != "false" {
			t.Errorf("call #%d start_cluster=%q, want \"false\" - the backstop must not re-issue more than once", i+1, values[i])
		}
	}
}

// TestWaitForSystemClusterStateWithTiming_SingleTerminatedIsQuiet proves the flip side: a lone
// Terminated observation (the documented normal create-on-read shape) must NOT trigger the
// backstop - only PERSISTED Terminated (two or more consecutive) does. Complements
// TestWaitForSystemClusterStateWithTiming_TerminatedThenRunningIsQuiet (which already proves no
// warning log fires) by asserting the wire-level start_cluster value directly.
func TestWaitForSystemClusterStateWithTiming_SingleTerminatedIsQuiet(t *testing.T) {
	server, mock := newSystemClusterStatePollTestServer(t, []string{"Terminated", "StartingUp", "Running"})
	client := NewClientWithToken(server.URL, "test-token")

	_, err := waitForSystemClusterStateWithTiming(context.Background(), client, "cld_single_terminated", systemClusterStateRunning, 200*time.Millisecond, 5*time.Millisecond)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	_, values := mock.snapshot()
	for i, v := range values {
		if v != "false" {
			t.Errorf("poll #%d start_cluster=%q, want \"false\" - a single Terminated observation must not trigger the backstop", i+1, v)
		}
	}
}

// An archived system-cluster session is still the cloud's cluster. Missing it would drop the
// resource from state and make the next apply start the cluster again.
func TestFindSystemWorkloadCluster_FindsArchivedSession(t *testing.T) {
	archivedAt := "2026-11-01T00:00:00Z"
	rows := []DecoratedSessionResult{
		{ID: "ses_archived", CloudID: strPtr("cld_target"), IsSystemCluster: true, ArchivedAt: &archivedAt, CreatedAt: "2026-10-01T00:00:00Z"},
	}
	server := decoratedSessionsTestServer(t, rows)
	client := NewClientWithToken(server.URL, "test-token")

	got, err := findSystemWorkloadCluster(context.Background(), client, "cld_target")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got == nil || got.ClusterID != "ses_archived" {
		t.Fatalf("got = %+v, want ClusterID ses_archived", got)
	}
}

func TestFindSystemWorkloadCluster_PrefersLiveThenMostRecent(t *testing.T) {
	archivedAt := "2026-11-02T00:00:00Z"
	for _, tt := range []struct {
		name string
		rows []DecoratedSessionResult
		want string
	}{
		{"live beats a newer archived session", []DecoratedSessionResult{
			{ID: "ses_live_old", CloudID: strPtr("cld_target"), IsSystemCluster: true, CreatedAt: "2026-09-01T00:00:00Z"},
			{ID: "ses_archived_new", CloudID: strPtr("cld_target"), IsSystemCluster: true, ArchivedAt: &archivedAt, CreatedAt: "2026-10-01T00:00:00Z"},
		}, "ses_live_old"},
		{"most recent of two live sessions, in either order", []DecoratedSessionResult{
			{ID: "ses_new", CloudID: strPtr("cld_target"), IsSystemCluster: true, CreatedAt: "2026-10-01T00:00:00Z"},
			{ID: "ses_old", CloudID: strPtr("cld_target"), IsSystemCluster: true, CreatedAt: "2026-09-01T00:00:00Z"},
		}, "ses_new"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			server := decoratedSessionsTestServer(t, tt.rows)
			client := NewClientWithToken(server.URL, "test-token")

			got, err := findSystemWorkloadCluster(context.Background(), client, "cld_target")
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got == nil || got.ClusterID != tt.want {
				t.Fatalf("got = %+v, want ClusterID %s", got, tt.want)
			}
		})
	}
}

func TestFindSystemWorkloadCluster_SendsArchiveStatusAndCloudID(t *testing.T) {
	var query url.Values
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		query = r.URL.Query()
		_ = json.NewEncoder(w).Encode(DecoratedSessionsListResponse{})
	}))
	t.Cleanup(server.Close)

	if _, err := findSystemWorkloadCluster(context.Background(), NewClientWithToken(server.URL, "test-token"), "cld_target"); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if query.Get("archive_status") != "ALL" || query.Get("cloud_id") != "cld_target" || query.Get("name_match") == "" {
		t.Errorf("query = %v, want archive_status=ALL, cloud_id=cld_target and name_match", query)
	}
}

// Delete waits for Terminated. The wait must go through Terminating, return once the cluster
// reads Terminated, and never send start_cluster=true: a start would restart the cluster that
// destroy is stopping.
func TestWaitForSystemClusterStateWithTiming_TerminatedTargetWaitsOutTerminatingWithoutStarting(t *testing.T) {
	server, mock := newSystemClusterStatePollTestServer(t, []string{"Running", "Terminating", "Terminating", "Terminated"})
	client := NewClientWithToken(server.URL, "test-token")

	result, err := waitForSystemClusterStateWithTiming(context.Background(), client, "cld_terminating", systemClusterStateTerminated, 500*time.Millisecond, 5*time.Millisecond)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if result == nil || result.Status == nil || *result.Status != "Terminated" {
		t.Fatalf("result = %+v, want Status Terminated", result)
	}

	count, values := mock.snapshot()
	if count != 4 {
		t.Errorf("requestCount = %d, want 4: the wait must keep polling through Running and Terminating until Terminated", count)
	}
	for i, v := range values {
		if v != "false" {
			t.Errorf("poll #%d sent start_cluster=%q, want \"false\": waiting for Terminated must never request a start", i+1, v)
		}
	}
}

// A termination that never finishes times out, naming the state it is stuck in.
func TestWaitForSystemClusterStateWithTiming_TerminatedTargetTimesOutWhileTerminating(t *testing.T) {
	server, _ := newSystemClusterStatePollTestServer(t, []string{"Terminating"})
	client := NewClientWithToken(server.URL, "test-token")

	_, err := waitForSystemClusterStateWithTiming(context.Background(), client, "cld_stuck", systemClusterStateTerminated, 30*time.Millisecond, 5*time.Millisecond)
	if err == nil || !strings.Contains(err.Error(), "Terminated") || !strings.Contains(err.Error(), "currently Terminating") {
		t.Fatalf("err = %v, want a timeout naming the target Terminated and the current state Terminating", err)
	}
}
