package acctest

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
)

// mockSystemClusterServer is a stateful, states-advancing mock proving the real
// enable-then-start-then-poll Create flow, the two-call
// oracle+status Read, and the state-only Delete through the real
// provider machinery - not just a client-level unit test. The describe
// sequence deliberately mirrors the real backend's observed live behavior:
// the first describe(start_cluster=true) call
// returns Terminated immediately (StartingUp is genuinely async), then two
// more polls advance StartingUp -> Running, proving the resource actually
// loops rather than trusting a single call.
//
// is_enabled is always reported true (line ~140) - this mock's Create path
// never exercises the enable-propagation commit gap the real fix closes
// (that requires a genuine two-transaction backend race no mock can
// meaningfully simulate; see the real EKS-based verification instead). What
// this mock DOES need to reflect correctly is the fix's other visible
// change to the call shape: Create now issues one leading
// describe(start_cluster=false) (waitForSystemClusterEnabled's check)
// before the real describe(start_cluster=true). startRequested gates the
// state-progression counter so that leading check doesn't consume a
// Terminated->StartingUp->Running poll slot meant for the real progression
// after start - it's checking a different thing (is_enabled) than the
// progression polls are (status), and a real backend would not conflate
// the two either.
type mockSystemClusterServer struct {
	mu sync.Mutex

	cloudID string

	enableCalls        []bool
	describeStartCalls []bool // one entry per describe call, value = the start_cluster query param
	terminateCalled    bool

	// events is every call to the cloud-wide switch, terminate and describe, in order:
	// "enable:true", "enable:false", "terminate", "describe:start=true", "describe:start=false".
	events []string

	// terminateCode is the status terminate answers with: 202 (default), 404 (no cluster) or
	// 409 (already terminated). terminateStuck keeps an accepted termination at Terminating
	// forever, to exercise the delete timeout.
	terminateCode  int
	terminateStuck bool

	// enableCode, when set, is the status the cloud-wide switch answers with (404: the cloud
	// was deleted out of band).
	enableCode int

	terminated         bool  // terminate was accepted (or the cluster was already terminated)
	postTerminatePolls int32 // describe(start_cluster=false) polls since terminate
	enabledNow         bool  // the cloud-wide flag, as last set by update_system_cluster_config

	startRequested    bool  // true once the first describe(start_cluster=true) has been seen
	describePollCount int32 // advances the state machine on each POST-start describe(start_cluster=false) call
}

func newMockSystemClusterServer(t *testing.T) (*httptest.Server, *mockSystemClusterServer) {
	t.Helper()
	s := &mockSystemClusterServer{cloudID: "cld_syscluster_lifecycle", enabledNow: true}
	mux := http.NewServeMux()

	mux.HandleFunc("/api/v2/clouds/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v2/clouds/" {
			http.NotFound(w, r)
			return
		}
		w.WriteHeader(http.StatusOK)
		switch r.Method {
		case http.MethodPost:
			_, _ = fmt.Fprintf(w, `{"result": %s}`, s.cloudJSON())
		case http.MethodGet:
			_, _ = fmt.Fprint(w, `{"results": [], "metadata": {"total": 0, "next_paging_token": null}}`)
		default:
			t.Errorf("unexpected method %s on /api/v2/clouds", r.Method)
		}
	})

	mux.HandleFunc("/api/v2/clouds/"+s.cloudID, func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet:
			w.WriteHeader(http.StatusOK)
			_, _ = fmt.Fprintf(w, `{"result": %s}`, s.cloudJSON())
		case http.MethodDelete:
			w.WriteHeader(http.StatusNoContent)
		default:
			t.Errorf("unexpected method %s on /api/v2/clouds/%s", r.Method, s.cloudID)
		}
	})

	mux.HandleFunc("/api/v2/clouds/"+s.cloudID+"/resources", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = fmt.Fprint(w, `{
			"results": [{
				"name": "default", "is_default": true, "cloud_resource_id": "cldrsrc_syscluster_lifecycle",
				"compute_stack": "VM", "region": "us-east-2",
				"aws_config": {
					"vpc_id": "vpc-syscluster-lc", "subnet_ids": ["subnet-lc-1", "subnet-lc-2"],
					"zones": ["us-east-2a", "us-east-2b"], "security_group_ids": ["sg-lc-1"],
					"anyscale_iam_role_id": "arn:aws:iam::123456789012:role/syscluster-lc-crossaccount",
					"cluster_iam_role_id": "arn:aws:iam::123456789012:role/syscluster-lc-cluster-node",
					"external_id": "org_syscluster-lc-external-id"
				},
				"object_storage": {"bucket_name": "s3://syscluster-lc-bucket"}
			}],
			"metadata": {"total": 1, "next_paging_token": null}
		}`)
	})

	mux.HandleFunc("/api/v2/clouds/"+s.cloudID+"/add_resource", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = fmt.Fprint(w, `{"result": {"cloud_resource_id": "cldrsrc_syscluster_lifecycle"}}`)
	})

	mux.HandleFunc("/api/v2/clouds/"+s.cloudID+"/machine_pools", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = fmt.Fprint(w, `{"results": [], "metadata": {"total": 0, "next_paging_token": null}}`)
	})

	mux.HandleFunc("/api/v2/clouds/"+s.cloudID+"/update_system_cluster_config", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPut {
			t.Errorf("unexpected method %s on update_system_cluster_config", r.Method)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		enabled := r.URL.Query().Get("is_enabled") == "true"
		s.mu.Lock()
		s.enableCalls = append(s.enableCalls, enabled)
		s.events = append(s.events, fmt.Sprintf("enable:%t", enabled))
		code := s.enableCode
		if code == 0 {
			s.enabledNow = enabled
			code = http.StatusNoContent
		}
		s.mu.Unlock()
		w.WriteHeader(code)
	})

	mux.HandleFunc("/api/v2/system_workload/"+s.cloudID+"/describe", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			t.Errorf("unexpected method %s on describe", r.Method)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		startCluster := r.URL.Query().Get("start_cluster") == "true"

		s.mu.Lock()
		s.describeStartCalls = append(s.describeStartCalls, startCluster)
		s.events = append(s.events, fmt.Sprintf("describe:start=%t", startCluster))
		if startCluster {
			s.startRequested = true
		}
		postStartPoll := !startCluster && s.startRequested
		terminated, stuck, code := s.terminated, s.terminateStuck, s.terminateCode
		enabledNow := s.enabledNow
		var postTerminate int32
		if terminated && !startCluster {
			s.postTerminatePolls++
			postTerminate = s.postTerminatePolls
		}
		s.mu.Unlock()

		var status string
		switch {
		case terminated && startCluster:
			// A start after terminate revives the cluster; tests assert it never happens.
			status = "StartingUp"
		case terminated && (stuck || postTerminate == 1) && code != http.StatusConflict:
			status = "Terminating"
		case terminated:
			status = "Terminated"
		case startCluster:
			// Real observed backend behavior: the create-time
			// start call returns Terminated immediately; StartingUp is async.
			status = "Terminated"
		case postStartPoll:
			n := atomic.AddInt32(&s.describePollCount, 1)
			switch n {
			case 1:
				status = "StartingUp"
			default:
				status = "Running"
			}
		default:
			// A describe(start_cluster=false) call before start has ever been
			// requested - this is waitForSystemClusterEnabled's own
			// pre-start check, not a progression poll. Nothing has been
			// created yet, so there is no real status to report; Terminated
			// is a reasonable placeholder and this mock's is_enabled=true
			// (below) is the only field that call actually reads.
			status = "Terminated"
		}

		w.WriteHeader(http.StatusOK)
		_, _ = fmt.Fprintf(w, `{"result": {
			"cluster_id": "cluster_syscluster_lifecycle",
			"workload_service_url": "https://syscluster-lifecycle.example.com",
			"workload_service_url_auth": null,
			"status": %q,
			"is_enabled": %t
		}}`, status, enabledNow)
	})

	mux.HandleFunc("/api/v2/system_workload/"+s.cloudID+"/terminate", func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		s.terminateCalled = true
		s.events = append(s.events, "terminate")
		code := s.terminateCode
		if code == 0 {
			code = http.StatusAccepted
		}
		if code == http.StatusAccepted || code == http.StatusConflict {
			s.terminated = true
		}
		s.mu.Unlock()
		w.WriteHeader(code)
		_, _ = fmt.Fprint(w, `{"result": {}}`)
	})

	// Registered under both the subtree and bare-path forms (see
	// helpers_cloud_adoption_test.go: a subtree-only mock makes ServeMux
	// 301-redirect a bare-path request, and whether that redirect is followed
	// is not portable across Go versions/http.Client configs).
	decoratedSessionsHandler := func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		s.mu.Lock()
		exists := len(s.describeStartCalls) > 0
		s.mu.Unlock()
		if !exists {
			_, _ = fmt.Fprint(w, `{"results": [], "metadata": {"total": 0, "next_paging_token": null}}`)
			return
		}
		_, _ = fmt.Fprintf(w, `{
			"results": [{
				"id": "cluster_syscluster_lifecycle",
				"cloud_id": %q,
				"is_system_cluster": true
			}],
			"metadata": {"total": 1, "next_paging_token": null}
		}`, s.cloudID)
	}
	mux.HandleFunc("/api/v2/decorated_sessions/", decoratedSessionsHandler)
	mux.HandleFunc("/api/v2/decorated_sessions", decoratedSessionsHandler)

	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	return server, s
}

func (s *mockSystemClusterServer) cloudJSON() string {
	return fmt.Sprintf(`{
		"id": %[1]q, "name": "syscluster-lifecycle-mock", "provider": "AWS", "region": "us-east-2",
		"status": "ready", "state": "ACTIVE", "compute_stack": "VM",
		"auto_add_user": false, "lineage_tracking_enabled": false, "is_aggregated_logs_enabled": false
	}`, s.cloudID)
}

// eventLog returns every switch, terminate and describe call so far, in order.
func (s *mockSystemClusterServer) eventLog() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.events...)
}

func (s *mockSystemClusterServer) snapshot() (enableCalls, describeStartCalls []bool, terminateCalled bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]bool(nil), s.enableCalls...), append([]bool(nil), s.describeStartCalls...), s.terminateCalled
}

const syscClusterBaseConfig = `
resource "anyscale_cloud" "test" {
  name           = "syscluster-lifecycle-mock"
  cloud_provider = "AWS"
  compute_stack  = "VM"
  region         = "us-east-2"

  aws_config {
    vpc_id           = "vpc-syscluster-lc"
    subnet_ids_to_az = {
      "subnet-lc-1" = "us-east-2a"
      "subnet-lc-2" = "us-east-2b"
    }
    security_group_ids        = ["sg-lc-1"]
    controlplane_iam_role_arn = "arn:aws:iam::123456789012:role/syscluster-lc-crossaccount"
    dataplane_iam_role_arn    = "arn:aws:iam::123456789012:role/syscluster-lc-cluster-node"
    external_id               = "org_syscluster-lc-external-id"
  }

  object_storage {
    bucket_name = "syscluster-lc-bucket"
  }
}

resource "anyscale_system_cluster" "test" {
  cloud_id = anyscale_cloud.test.id
%s}
`

// syscClusterKeepConfig leaves the cluster running on destroy, so tests about create and import
// keep asserting that no terminate is ever sent.
var syscClusterKeepConfig = syscClusterConfig("  terminate_on_destroy = false\n")

// syscClusterConfig is the shared config with extra lines inside the system cluster resource.
func syscClusterConfig(extra string) string {
	return fmt.Sprintf(syscClusterBaseConfig, extra)
}

// TestAccSystemClusterResource_CreateEnablesStartsAndPollsToRunning: Create
// must enable-then-start (never skip the enable call - see the mutation-proof
// comment below), persist through the Terminated->StartingUp->Running
// progression, and a repeat apply must be a pure no-op with no additional
// enable/start calls.
func TestAccSystemClusterResource_CreateEnablesStartsAndPollsToRunning(t *testing.T) {
	t.Parallel()
	SkipIfNotAcceptanceTest(t)

	server, mockServer := newMockSystemClusterServer(t)
	const resourceAddr = "anyscale_system_cluster.test"

	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: ProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				Config: testAccProviderBlock(server.URL) + syscClusterKeepConfig,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr(resourceAddr, "state", "Running"),
					resource.TestCheckResourceAttr(resourceAddr, "is_enabled", "true"),
					resource.TestCheckResourceAttr(resourceAddr, "cluster_id", "cluster_syscluster_lifecycle"),
					resource.TestCheckResourceAttr(resourceAddr, "workload_service_url", "https://syscluster-lifecycle.example.com"),
					resource.TestCheckResourceAttrPair(resourceAddr, "id", "anyscale_cloud.test", "id"),
				),
			},
			{
				// Repeat apply is a pure no-op.
				Config: testAccProviderBlock(server.URL) + syscClusterKeepConfig,
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PostApplyPostRefresh: []plancheck.PlanCheck{
						plancheck.ExpectResourceAction(resourceAddr, plancheck.ResourceActionNoop),
					},
				},
			},
		},
	})

	enableCalls, describeStartCalls, terminateCalled := mockServer.snapshot()

	// MUTATION-PROOF: removing Create's enableSystemCluster call would
	// leave enableCalls empty here while describeStartCalls still populated -
	// this assertion fails loudly in that case, not just "cluster never
	// reaches Running" (which a broken enable-then-start ordering could still
	// technically stumble into if the mock were more permissive).
	if len(enableCalls) == 0 {
		t.Fatal("update_system_cluster_config was never called - Create must enable the cloud before starting it")
	}
	if !enableCalls[0] {
		t.Errorf("first enable call had is_enabled=%t, want true", enableCalls[0])
	}

	// The real start request (start_cluster=true) must happen, and only once
	// across the whole test (Create + the no-op re-apply) - a second apply
	// that changes nothing must never re-issue a start.
	startTrueCount := 0
	startCallIndex := -1
	for i, sc := range describeStartCalls {
		if sc {
			startTrueCount++
			startCallIndex = i
		}
	}
	if startTrueCount != 1 {
		t.Fatalf("describe was called with start_cluster=true %d times, want exactly 1 (Create only, never re-issued on the no-op re-apply)", startTrueCount)
	}

	// The fix's own ordering guarantee: Create must wait for enable to
	// propagate (a describe(start_cluster=false) checking is_enabled) BEFORE
	// issuing the real start. This mock's is_enabled is always true, so
	// waitForSystemClusterEnabled's poll loop returns after exactly one
	// call - the real start must be the SECOND describe call overall, not
	// the first, or Create has regressed to starting before confirming the
	// enable actually took effect (the exact race this fix closes).
	if len(describeStartCalls) < 2 || describeStartCalls[0] != false || startCallIndex != 1 {
		t.Errorf("expected describe call #0 = start_cluster=false (the enable-propagation check) followed by describe call #1 = start_cluster=true (the real start); got sequence %v with the true call at index %d - Create must wait for enable to propagate before starting", describeStartCalls, startCallIndex)
	}

	// Every OTHER describe call
	// (the enable-propagation check, plus the polls) must have passed
	// start_cluster=false.
	for i, sc := range describeStartCalls {
		if i == startCallIndex {
			continue // the one legitimate start_cluster=true call, asserted above
		}
		if sc {
			t.Errorf("describe call #%d had start_cluster=true, want false - only the initial Create request may request a start", i)
		}
	}

	if terminateCalled {
		t.Error("terminate was called during Create/re-apply - it must never be called outside an explicit terminate action, which this resource does not expose")
	}
}

// TestAccSystemClusterResource_TerminateOnDestroyFalseLeavesItRunning: with
// terminate_on_destroy = false, destroy only drops the resource from state. It sends no
// switch-off and no terminate, and never polls.
func TestAccSystemClusterResource_TerminateOnDestroyFalseLeavesItRunning(t *testing.T) {
	t.Parallel()
	SkipIfNotAcceptanceTest(t)

	server, mockServer := newMockSystemClusterServer(t)

	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: ProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				Config: testAccProviderBlock(server.URL) + syscClusterKeepConfig,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("anyscale_system_cluster.test", "state", "Running"),
					resource.TestCheckResourceAttr("anyscale_system_cluster.test", "terminate_on_destroy", "false"),
				),
			},
		},
		// The framework's own post-test destroy exercises Delete for us.
	})

	for _, e := range mockServer.eventLog() {
		if e == "terminate" || e == "enable:false" {
			t.Errorf("destroy with terminate_on_destroy = false sent %q; it must leave the cluster running (events: %v)", e, mockServer.eventLog())
		}
	}
}

// destroyEvents returns the calls the mock saw from the first switch-off on, which is where
// Delete starts: Create only ever enables and starts.
func destroyEvents(t *testing.T, m *mockSystemClusterServer) []string {
	t.Helper()
	events := m.eventLog()
	for i, e := range events {
		if e == "enable:false" {
			return events[i:]
		}
	}
	t.Fatalf("destroy never turned the System Cluster off (events: %v)", events)
	return nil
}

// TestAccSystemClusterResource_DestroyTurnsOffTerminatesAndWaits: the default destroy turns the
// cloud-wide switch off first (so nothing restarts the cluster), then terminates it, then polls
// with start_cluster=false until Terminated. The delete timeout in the config only bounds how
// long a broken Delete can run.
func TestAccSystemClusterResource_DestroyTurnsOffTerminatesAndWaits(t *testing.T) {
	t.Parallel()
	SkipIfNotAcceptanceTest(t)

	server, mockServer := newMockSystemClusterServer(t)

	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: ProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				Config: testAccProviderBlock(server.URL) + syscClusterConfig("  timeouts {\n    delete = \"30s\"\n  }\n"),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("anyscale_system_cluster.test", "state", "Running"),
					resource.TestCheckResourceAttr("anyscale_system_cluster.test", "terminate_on_destroy", "true"),
				),
			},
		},
	})

	got := destroyEvents(t, mockServer)
	if len(got) < 4 || got[0] != "enable:false" || got[1] != "terminate" {
		t.Fatalf("destroy must turn the cluster off, then terminate it, then poll; got %v", got)
	}
	polls := got[2:]
	for _, e := range polls {
		if e != "describe:start=false" {
			t.Errorf("destroy polled with %q; only start_cluster=false may be sent (a start would restart the cluster): %v", e, got)
		}
	}
	// The mock reports Terminating once, then Terminated: Delete must have kept polling past the
	// first answer instead of returning as soon as terminate was accepted.
	if len(polls) < 2 {
		t.Errorf("destroy polled %d time(s); it must wait until Terminated (two polls here): %v", len(polls), got)
	}
}

// TestAccSystemClusterResource_DestroyTreatsNoClusterOrTerminatedAsDone: a cluster that is gone
// (terminate answers 404) or already stopped (409) must not fail destroy.
func TestAccSystemClusterResource_DestroyTreatsNoClusterOrTerminatedAsDone(t *testing.T) {
	t.Parallel()
	SkipIfNotAcceptanceTest(t)

	for _, code := range []int{http.StatusNotFound, http.StatusConflict} {
		t.Run(fmt.Sprintf("terminate_%d", code), func(t *testing.T) {
			t.Parallel()
			server, mockServer := newMockSystemClusterServer(t)
			mockServer.terminateCode = code

			resource.Test(t, resource.TestCase{
				ProtoV6ProviderFactories: ProtoV6ProviderFactories,
				Steps: []resource.TestStep{
					{
						Config: testAccProviderBlock(server.URL) + syscClusterConfig("  timeouts {\n    delete = \"30s\"\n  }\n"),
						Check:  resource.TestCheckResourceAttr("anyscale_system_cluster.test", "state", "Running"),
					},
				},
			})

			got := destroyEvents(t, mockServer)
			if got[0] != "enable:false" || got[1] != "terminate" {
				t.Errorf("destroy must still turn the cluster off and ask to terminate it; got %v", got)
			}
		})
	}
}

// TestAccSystemClusterResource_DestroyClearsStateWhenCloudIsGone: if the cloud was deleted
// outside Terraform, the switch-off answers 404. Destroy must succeed so the stale resource can
// be cleared, and skip the terminate call.
func TestAccSystemClusterResource_DestroyClearsStateWhenCloudIsGone(t *testing.T) {
	t.Parallel()
	SkipIfNotAcceptanceTest(t)

	server, mockServer := newMockSystemClusterServer(t)
	cfg := testAccProviderBlock(server.URL) + syscClusterConfig("  timeouts {\n    delete = \"30s\"\n  }\n")

	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: ProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				Config: cfg,
				Check:  resource.TestCheckResourceAttr("anyscale_system_cluster.test", "state", "Running"),
			},
			{
				PreConfig: func() {
					mockServer.mu.Lock()
					mockServer.enableCode = http.StatusNotFound
					mockServer.mu.Unlock()
				},
				Config:  cfg,
				Destroy: true,
			},
		},
	})

	got := destroyEvents(t, mockServer)
	for _, e := range got {
		if e == "terminate" {
			t.Errorf("destroy sent terminate after the switch-off answered 404 (cloud gone): %v", got)
		}
	}
}

// TestAccSystemClusterResource_DestroyTimeoutFailsAndKeepsState: a termination that never
// finishes fails destroy at timeouts.delete and keeps the resource in state; once the
// termination completes, a second destroy succeeds.
func TestAccSystemClusterResource_DestroyTimeoutFailsAndKeepsState(t *testing.T) {
	t.Parallel()
	SkipIfNotAcceptanceTest(t)

	server, mockServer := newMockSystemClusterServer(t)
	cfg := testAccProviderBlock(server.URL) + syscClusterConfig("  timeouts {\n    delete = \"1s\"\n  }\n")

	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: ProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				Config: cfg,
				Check:  resource.TestCheckResourceAttr("anyscale_system_cluster.test", "state", "Running"),
			},
			{
				PreConfig: func() {
					mockServer.mu.Lock()
					mockServer.terminateStuck = true
					mockServer.mu.Unlock()
				},
				Config:      cfg,
				Destroy:     true,
				ExpectError: regexp.MustCompile(`timed out after 1s`),
			},
			{
				// The termination completes; the framework's own destroy after this step then
				// succeeds, which proves the failed one left the resource in state to retry.
				PreConfig: func() {
					mockServer.mu.Lock()
					mockServer.terminateStuck = false
					mockServer.mu.Unlock()
				},
				Config: cfg,
				Check:  resource.TestCheckResourceAttr("anyscale_system_cluster.test", "cluster_id", "cluster_syscluster_lifecycle"),
			},
		},
	})
}

// TestAccSystemClusterResource_ImportByCloudID covers a create-then-
// import (not cold-import-only, so ImportStateVerify at step 2 is a genuine
// check against Create's own state) using cloud_id as the sole import
// identifier.
//
// Step 3's no-op plan does NOT independently prove import recovery: step 2
// runs without ImportStatePersist, so it executes in a throwaway working
// directory (terraform-plugin-testing's documented behavior) and step 3
// plans against whatever Create left, never against what import recovered
// (same caveat as resource_project_lifecycle_acc_test.go). It is kept
// because it is still a real, lesser property - Create's own state is
// stable under a same-config re-apply - not because it adds independent
// import coverage.
func TestAccSystemClusterResource_ImportByCloudID(t *testing.T) {
	t.Parallel()
	SkipIfNotAcceptanceTest(t)

	server, _ := newMockSystemClusterServer(t)
	const resourceAddr = "anyscale_system_cluster.test"

	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: ProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				Config: testAccProviderBlock(server.URL) + syscClusterKeepConfig,
				Check:  resource.TestCheckResourceAttr(resourceAddr, "state", "Running"),
			},
			{
				// No ImportStateVerifyIgnore needed for the timeouts{} block:
				// terraform-plugin-
				// testing's own ImportStateVerify unconditionally excludes any
				// state key that is exactly "timeouts" or starts with
				// "timeouts." from its comparison (helper/resource/
				// testing_new_import_state.go, v1.16.0 - the version this repo
				// pins) - "timeouts are only _sometimes_ added to state ...
				// just don't compare timeouts at all" per its own comment.
				// Verified directly against that source, not assumed.
				Config:            testAccProviderBlock(server.URL) + syscClusterKeepConfig,
				ResourceName:      resourceAddr,
				ImportState:       true,
				ImportStateVerify: true,
				// Import has no earlier behavior to keep, so it starts at the default.
				ImportStateVerifyIgnore: []string{"terminate_on_destroy"},
				ImportStateCheck: func(states []*terraform.InstanceState) error {
					if len(states) != 1 {
						return fmt.Errorf("imported %d instances, want 1", len(states))
					}
					if v := states[0].Attributes["terminate_on_destroy"]; v != "true" {
						return fmt.Errorf("imported terminate_on_destroy = %q, want \"true\" (the default)", v)
					}
					return nil
				},
			},
			{
				Config: testAccProviderBlock(server.URL) + syscClusterKeepConfig,
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PostApplyPostRefresh: []plancheck.PlanCheck{
						plancheck.ExpectResourceAction(resourceAddr, plancheck.ResourceActionNoop),
					},
				},
			},
		},
	})
}
