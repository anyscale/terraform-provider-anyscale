package provider

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hashicorp/terraform-plugin-framework-timeouts/resource/timeouts"
	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

// mockPutResponse is one response to a repeated PUT state=DELETING.
type mockPutResponse struct {
	status int // 0 = 204
	body   string
	hang   bool // never answers before the client gives up
}

// cloudDeleteMock serves the requests anyscale_cloud's Delete makes and
// records them in order as "METHOD path".
type cloudDeleteMock struct {
	mu              sync.Mutex
	calls           []string
	resources       string // JSON array for GET .../resources
	resStatus       int    // GET .../resources status; 0 = 200
	lbPending       int    // get_lb_resource answers is_terminated=false this many times
	lbNever         bool   // get_lb_resource never answers true
	lbNeedsPuts     int    // get_lb_resource answers is_terminated=false until this many PUTs have arrived
	delStatus       int    // DELETE status; 0 = 204
	delBody         string
	delHang         bool              // DELETE never answers before the client gives up
	getStatus       int               // GET of the cloud itself; 0 = 404
	putStatus       int               // first PUT state status; 0 = 204
	putBody         string            // first PUT state body when putStatus is set
	putAfterFirst   []mockPutResponse // responses to the second, third, ... PUT in order; the last repeats
	putCount        int               // PUT state requests received, including failed and hung ones
	lbStatus        int               // get_lb_resource status; 0 = 200
	lbFailOnce      int               // the first get_lb_resource call answers this status
	lbDropOnce      bool              // the first get_lb_resource call drops the connection
	lbHangOnce      bool              // the first get_lb_resource call never answers before the client gives up
	lbStallBodyOnce bool              // the first get_lb_resource call sends headers, then stalls before the body ends

	removeStatus int    // DELETE .../remove_resource status; 0 = 204
	removeBody   string // DELETE .../remove_resource body when removeStatus is set
}

func (m *cloudDeleteMock) server(t *testing.T) *httptest.Server {
	t.Helper()
	const cloud = "/api/v2/clouds/cld_del"
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		m.mu.Lock()
		m.calls = append(m.calls, r.Method+" "+r.URL.Path)
		m.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v2/machine_pools/":
			_, _ = fmt.Fprint(w, `{"result": {"machine_pools": []}}`)
		case r.Method == http.MethodGet && r.URL.Path == cloud+"/resources":
			if m.resStatus != 0 {
				w.WriteHeader(m.resStatus)
				_, _ = fmt.Fprint(w, `{"error": {"detail": "Cloud resources for Anyscale-hosted clouds can not be fetched."}}`)
				return
			}
			_, _ = fmt.Fprintf(w, `{"results": %s, "metadata": {"next_paging_token": null}}`, m.resources)
		case r.Method == http.MethodPut && r.URL.Path == cloud+"/state":
			if got := r.URL.Query().Get("state"); got != "DELETING" {
				t.Errorf("PUT state = %q, want DELETING", got)
			}
			m.mu.Lock()
			m.putCount++
			n := m.putCount
			m.mu.Unlock()
			if n > 1 && len(m.putAfterFirst) > 0 {
				idx := n - 2
				if idx >= len(m.putAfterFirst) {
					idx = len(m.putAfterFirst) - 1
				}
				p := m.putAfterFirst[idx]
				if p.hang {
					<-r.Context().Done()
					return
				}
				if p.status != 0 {
					w.WriteHeader(p.status)
					_, _ = fmt.Fprint(w, p.body)
					return
				}
			} else if n == 1 && m.putStatus != 0 {
				w.WriteHeader(m.putStatus)
				_, _ = fmt.Fprint(w, m.putBody)
				return
			}
			w.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodPost && r.URL.Path == cloud+"/get_lb_resource":
			if m.lbStallBodyOnce {
				m.mu.Lock()
				stall := m.lbStallBodyOnce
				m.lbStallBodyOnce = false
				m.mu.Unlock()
				if stall {
					w.WriteHeader(http.StatusOK)
					if f, ok := w.(http.Flusher); ok {
						f.Flush()
					}
					<-r.Context().Done()
					return
				}
			}
			if m.lbHangOnce {
				m.mu.Lock()
				hang := m.lbHangOnce
				m.lbHangOnce = false
				m.mu.Unlock()
				if hang {
					<-r.Context().Done()
					return
				}
			}
			if m.lbDropOnce {
				m.mu.Lock()
				m.lbDropOnce = false
				m.mu.Unlock()
				conn, _, err := w.(http.Hijacker).Hijack()
				if err == nil {
					_ = conn.Close()
				}
				return
			}
			if m.lbFailOnce != 0 {
				m.mu.Lock()
				status := m.lbFailOnce
				m.lbFailOnce = 0
				m.mu.Unlock()
				w.WriteHeader(status)
				return
			}
			if m.lbStatus != 0 {
				w.WriteHeader(m.lbStatus)
				_, _ = fmt.Fprint(w, `{"error": {"detail": "lb lookup failed"}}`)
				return
			}
			m.mu.Lock()
			var done bool
			if m.lbNeedsPuts > 0 {
				done = m.putCount >= m.lbNeedsPuts
			} else {
				done = !m.lbNever && m.lbPending <= 0
				m.lbPending--
			}
			m.mu.Unlock()
			_, _ = fmt.Fprintf(w, `{"result": {"is_terminated": %t}}`, done)
		case r.Method == http.MethodDelete && r.URL.Path == cloud+"/remove_resource":
			if m.removeStatus != 0 {
				w.WriteHeader(m.removeStatus)
				_, _ = fmt.Fprint(w, m.removeBody)
				return
			}
			w.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodGet && r.URL.Path == cloud:
			status := m.getStatus
			if status == 0 {
				status = http.StatusNotFound
			}
			w.WriteHeader(status)
			_, _ = fmt.Fprint(w, `{"result": {"id": "cld_del"}}`)
		case r.Method == http.MethodDelete && r.URL.Path == cloud:
			if m.delHang {
				<-r.Context().Done()
				return
			}
			if m.delStatus != 0 {
				w.WriteHeader(m.delStatus)
				_, _ = fmt.Fprint(w, m.delBody)
				return
			}
			w.WriteHeader(http.StatusNoContent)
		default:
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(s.Close)
	return s
}

// teardownCalls returns the recorded calls other than the machine pool listing.
func (m *cloudDeleteMock) teardownCalls() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []string
	for _, c := range m.calls {
		if !strings.Contains(c, "machine_pools") {
			out = append(out, c)
		}
	}
	return out
}

func runCloudDelete(t *testing.T, m *cloudDeleteMock, deleteTimeout string) diag.Diagnostics {
	t.Helper()
	return runCloudDeleteWithPollInterval(t, m, deleteTimeout, 10*time.Millisecond)
}

func runCloudDeleteWithPollInterval(t *testing.T, m *cloudDeleteMock, deleteTimeout string, pollInterval time.Duration) diag.Diagnostics {
	t.Helper()
	old := cloudLBPollInterval
	cloudLBPollInterval = pollInterval
	t.Cleanup(func() { cloudLBPollInterval = old })

	attrs := map[string]any{"id": "cld_del"}
	if deleteTimeout != "" {
		attrs["timeouts"] = timeouts.Value{Object: types.ObjectValueMust(cloudTimeoutsAttrTypes(), map[string]attr.Value{
			"create": types.StringNull(),
			"delete": types.StringValue(deleteTimeout),
		})}
	}
	r := &CloudResource{client: NewClientWithToken(m.server(t).URL, "test-token")}
	return runForbiddenDelete(t, r, attrs)
}

// shortenCloudLBResend shortens how often a repeat teardown request is sent
// and how long one repeat request or one get_lb_resource check may take.
func shortenCloudLBResend(t *testing.T, resend, requestTimeout time.Duration) {
	t.Helper()
	oldResend, oldRequest := cloudLBResendInterval, cloudLBRequestTimeout
	cloudLBResendInterval, cloudLBRequestTimeout = resend, requestTimeout
	t.Cleanup(func() {
		cloudLBResendInterval, cloudLBRequestTimeout = oldResend, oldRequest
	})
}

const (
	awsVMResource  = `[{"cloud_resource_id": "cldrsrc_1", "name": "r", "provider": "AWS", "compute_stack": "VM", "is_default": true}]`
	gcpVMResource  = `[{"cloud_resource_id": "cldrsrc_1", "name": "r", "provider": "GCP", "compute_stack": "VM", "is_default": true}]`
	awsK8SResource = `[{"cloud_resource_id": "cldrsrc_1", "name": "r", "provider": "AWS", "compute_stack": "K8S", "is_default": true}]`
)

// TestCloudResourceDelete_TearsDownLoadBalancersFirst pins the order the CLI's
// delete_cloud uses: tear down the service load balancers (PUT state DELETING),
// wait until get_lb_resource reports them gone, then DELETE. Deleting first
// leaves the load balancer, target groups and certificate in the account.
func TestCloudResourceDelete_TearsDownLoadBalancersFirst(t *testing.T) {
	for name, res := range map[string]string{"AWS VM": awsVMResource, "GCP VM": gcpVMResource} {
		t.Run(name, func(t *testing.T) {
			m := &cloudDeleteMock{resources: res, lbPending: 2}
			if diags := runCloudDelete(t, m, ""); diags.HasError() {
				t.Fatalf("unexpected error: %v", diags)
			}
			want := []string{
				"GET /api/v2/clouds/cld_del/resources",
				"PUT /api/v2/clouds/cld_del/state",
				"POST /api/v2/clouds/cld_del/get_lb_resource",
				"POST /api/v2/clouds/cld_del/get_lb_resource",
				"POST /api/v2/clouds/cld_del/get_lb_resource",
				"DELETE /api/v2/clouds/cld_del",
			}
			if got := m.teardownCalls(); strings.Join(got, "\n") != strings.Join(want, "\n") {
				t.Errorf("calls:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
			}
		})
	}
}

// A cloud with no resource, or a Kubernetes cloud, has no Anyscale-managed load
// balancer: the teardown endpoint fails for the first and does nothing for the
// second, so neither gets a PUT.
func TestCloudResourceDelete_SkipsTeardownWithoutManagedLoadBalancers(t *testing.T) {
	for name, res := range map[string]string{"empty cloud": `[]`, "K8S cloud": awsK8SResource} {
		t.Run(name, func(t *testing.T) {
			m := &cloudDeleteMock{resources: res}
			if diags := runCloudDelete(t, m, ""); diags.HasError() {
				t.Fatalf("unexpected error: %v", diags)
			}
			want := []string{"GET /api/v2/clouds/cld_del/resources", "DELETE /api/v2/clouds/cld_del"}
			if got := m.teardownCalls(); strings.Join(got, "\n") != strings.Join(want, "\n") {
				t.Errorf("calls = %v, want %v", got, want)
			}
		})
	}
}

// If the load balancers are not gone by the delete deadline, the cloud is not
// deleted, and the error says to raise timeouts.delete.
func TestCloudResourceDelete_LoadBalancerTeardownTimeoutSkipsDelete(t *testing.T) {
	m := &cloudDeleteMock{resources: awsVMResource, lbNever: true}
	diags := runCloudDelete(t, m, "300ms")
	if !diagsContainSummary(diags, "Cloud Load Balancer Teardown Failed") {
		t.Fatalf("want a teardown error, got: %v", diags)
	}
	d := diags[0].Detail()
	if !strings.Contains(d, "timeouts.delete = 300ms") || !strings.Contains(d, "marked DELETING") {
		t.Errorf("detail %q should name the timeout and the DELETING state", d)
	}
	// A longer timeout cannot help once the cloud's IAM role is gone, so the error must also
	// give the recovery that works then, not only "raise timeouts.delete".
	for _, want := range []string{
		"Run terraform destroy again",
		"If services are still running in the cloud, terminate them first",
		"None of this helps if the cloud's control-plane IAM role or service account or its permissions were already removed",
		"terraform state rm",
		"anyscale cloud delete --cloud-id cld_del",
		"raise timeouts.delete",
	} {
		if !strings.Contains(d, want) {
			t.Errorf("detail %q does not contain %q", d, want)
		}
	}
	for _, c := range m.teardownCalls() {
		if strings.HasPrefix(c, "DELETE ") {
			t.Fatalf("the cloud was deleted although its load balancers were not torn down: %v", m.teardownCalls())
		}
	}
}

// A 409 from DELETE after the teardown leaves the cloud DELETING. The
// diagnostics carry the API's detail (which names the active clusters) and say
// how to finish.
func TestCloudResourceDelete_ConflictAfterTeardownExplainsDeletingState(t *testing.T) {
	m := &cloudDeleteMock{
		resources: awsVMResource,
		delStatus: http.StatusConflict,
		delBody:   `{"error": {"detail": "Cloud has active clusters: ses_abc"}}`,
	}
	diags := runCloudDelete(t, m, "")
	if !diagsContainSummary(diags, "Cloud Left In DELETING State") {
		t.Fatalf("want the DELETING-state error, got: %v", diags)
	}
	all := ""
	for _, d := range diags {
		all += d.Detail() + "\n"
	}
	for _, want := range []string{"(HTTP 409): Cloud has active clusters: ses_abc", "Terminate any clusters named above or still running in the cloud"} {
		if !strings.Contains(all, want) {
			t.Errorf("diagnostics %q missing %q", all, want)
		}
	}
}

// A prior version's timeouts block (create only) carries into the current
// shape with delete unset.
func TestUpgradeCloudTimeouts(t *testing.T) {
	prior := timeouts.Value{Object: types.ObjectValueMust(map[string]attr.Type{"create": types.StringType},
		map[string]attr.Value{"create": types.StringValue("20m")})}
	got := upgradeCloudTimeouts(prior)
	attrs := got.Attributes()
	if attrs["create"].(types.String).ValueString() != "20m" || !attrs["delete"].IsNull() {
		t.Errorf("upgraded timeouts = %v, want create=20m, delete=null", got)
	}
	if !upgradeCloudTimeouts(timeouts.Value{Object: types.ObjectNull(map[string]attr.Type{"create": types.StringType})}).IsNull() {
		t.Error("a null prior block must stay null")
	}
}

// A DELETE that outlives timeouts.delete is re-checked with a GET: a cloud that
// is gone counts as deleted, one that still exists is an error.
func TestCloudResourceDelete_TimedOutDeleteIsReadBack(t *testing.T) {
	t.Run("gone after the timeout", func(t *testing.T) {
		m := &cloudDeleteMock{resources: `[]`, delHang: true, getStatus: http.StatusNotFound}
		if diags := runCloudDelete(t, m, "300ms"); diags.HasError() {
			t.Fatalf("want success for a cloud gone after the timeout, got: %v", diags)
		}
	})
	t.Run("still present after the timeout", func(t *testing.T) {
		m := &cloudDeleteMock{resources: `[]`, delHang: true, getStatus: http.StatusOK}
		diags := runCloudDelete(t, m, "300ms")
		if !diagsContainSummary(diags, "Cloud Delete Timed Out") {
			t.Fatalf("want a timeout error, got: %v", diags)
		}
		if d := diags[0].Detail(); !strings.Contains(d, "can still be read") {
			t.Errorf("detail %q should say the cloud still exists", d)
		}
	})
}

// A cloud that is gone by the time of the PUT (404) goes straight to DELETE,
// which treats a 404 as already deleted.
func TestCloudResourceDelete_GoneAtTeardownProceedsToDelete(t *testing.T) {
	m := &cloudDeleteMock{resources: awsVMResource, putStatus: http.StatusNotFound}
	if diags := runCloudDelete(t, m, ""); diags.HasError() {
		t.Fatalf("unexpected error: %v", diags)
	}
	want := []string{"GET /api/v2/clouds/cld_del/resources", "PUT /api/v2/clouds/cld_del/state", "DELETE /api/v2/clouds/cld_del"}
	if got := m.teardownCalls(); strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("calls = %v, want %v", got, want)
	}
}

// A get_lb_resource check that fails with a 4xx is not "torn down": the cloud
// is not deleted, since deleting it with its load balancer still up is the
// leak this prevents.
func TestCloudResourceDelete_FailedLoadBalancerCheckSkipsDelete(t *testing.T) {
	for name, tc := range map[string]struct {
		status  int
		timeout string
		want    string
	}{
		"4xx fails at once":            {http.StatusBadRequest, "2s", "failed to check the load balancer teardown"},
		"403 fails at once":            {http.StatusForbidden, "2s", "failed to check the load balancer teardown"},
		"persistent 5xx until timeout": {http.StatusInternalServerError, "300ms", "the last check failed: lb lookup failed"},
	} {
		t.Run(name, func(t *testing.T) {
			m := &cloudDeleteMock{resources: awsVMResource, lbStatus: tc.status}
			diags := runCloudDelete(t, m, tc.timeout)
			if !diagsContainSummary(diags, "Cloud Load Balancer Teardown Failed") {
				t.Fatalf("want a teardown error, got: %v", diags)
			}
			if d := diags[0].Detail(); !strings.Contains(d, tc.want) {
				t.Errorf("detail %q should contain %q", d, tc.want)
			}
			for _, c := range m.teardownCalls() {
				if strings.HasPrefix(c, "DELETE ") {
					t.Fatalf("the cloud was deleted although the teardown check failed: %v", m.teardownCalls())
				}
			}
		})
	}
}

// One transient failure mid-poll does not fail the destroy: the cloud is
// already DELETING, and the next check succeeds.
func TestCloudResourceDelete_TransientLoadBalancerCheckErrorIsRetried(t *testing.T) {
	for _, status := range []int{http.StatusServiceUnavailable, http.StatusTooManyRequests} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			m := &cloudDeleteMock{resources: awsVMResource, lbPending: 1, lbFailOnce: status}
			if diags := runCloudDelete(t, m, ""); diags.HasError() {
				t.Fatalf("a single %d must not fail the destroy, got: %v", status, diags)
			}
			calls := m.teardownCalls()
			if last := calls[len(calls)-1]; last != "DELETE /api/v2/clouds/cld_del" {
				t.Errorf("last call = %q, want the DELETE; calls: %v", last, calls)
			}
		})
	}
}

// A dropped connection mid-poll is transient too.
func TestCloudResourceDelete_DroppedConnectionDuringCheckIsRetried(t *testing.T) {
	m := &cloudDeleteMock{resources: awsVMResource, lbPending: 1, lbDropOnce: true}
	if diags := runCloudDelete(t, m, ""); diags.HasError() {
		t.Fatalf("a dropped connection must not fail the destroy, got: %v", diags)
	}
}

// An Anyscale-hosted cloud's resource listing answers 400: it has no load
// balancer in the customer's account, so destroy goes straight to the DELETE.
// Any other listing failure still stops the destroy.
func TestCloudResourceDelete_HostedCloudSkipsTeardown(t *testing.T) {
	m := &cloudDeleteMock{resStatus: http.StatusBadRequest}
	if diags := runCloudDelete(t, m, ""); diags.HasError() {
		t.Fatalf("a hosted cloud must delete without a teardown, got: %v", diags)
	}
	want := []string{"GET /api/v2/clouds/cld_del/resources", "DELETE /api/v2/clouds/cld_del"}
	if got := m.teardownCalls(); strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("calls = %v, want %v", got, want)
	}

	t.Run("control: another listing failure stops the destroy", func(t *testing.T) {
		m := &cloudDeleteMock{resStatus: http.StatusInternalServerError}
		diags := runCloudDelete(t, m, "")
		if !diagsContainSummary(diags, "Cloud Load Balancer Teardown Failed") {
			t.Fatalf("want a teardown error, got: %v", diags)
		}
		for _, c := range m.teardownCalls() {
			if strings.HasPrefix(c, "DELETE ") {
				t.Fatalf("deleted although the listing failed: %v", m.teardownCalls())
			}
		}
	})
}

// A deletion-protected cloud refuses the delete with a 409 whose detail says
// to contact support (`verify_not_deletion_protected`). Whichever request the
// destroy reaches first - DELETE for a hosted cloud, which has no load
// balancers to tear down, or the PUT state=DELETING for a cloud that does -
// the backend's sentence must reach the practitioner as the error.
func TestCloudResourceDelete_DeletionProtectedSurfacesBackendDetail(t *testing.T) {
	const detail = "Cloud cld_del has deletion protection on, so it can't be deleted and its resources can't be removed. Contact Anyscale support."
	body := `{"error": {"detail": "` + detail + `"}}`
	all := func(diags diag.Diagnostics) string {
		s := ""
		for _, d := range diags {
			s += d.Summary() + ": " + d.Detail() + "\n"
		}
		return s
	}

	t.Run("hosted cloud: DELETE is refused", func(t *testing.T) {
		m := &cloudDeleteMock{resStatus: http.StatusBadRequest, delStatus: http.StatusConflict, delBody: body}
		diags := runCloudDelete(t, m, "")
		if !diags.HasError() || !strings.Contains(all(diags), "Failed to delete cloud cld_del (HTTP 409): "+detail) {
			t.Fatalf("want the backend detail verbatim, got: %v", all(diags))
		}
		if diagsContainSummary(diags, "Cloud Left In DELETING State") {
			t.Errorf("nothing was marked DELETING: %v", all(diags))
		}
	})

	t.Run("cloud with load balancers: PUT state is refused", func(t *testing.T) {
		m := &cloudDeleteMock{resources: awsVMResource, putStatus: http.StatusConflict, putBody: body}
		diags := runCloudDelete(t, m, "")
		if !diagsContainSummary(diags, "Cloud Load Balancer Teardown Failed") || !strings.Contains(all(diags), detail) {
			t.Fatalf("want the teardown error carrying the backend detail, got: %v", all(diags))
		}
		if strings.Contains(all(diags), `{"error"`) {
			t.Errorf("the raw JSON body leaked into the message: %v", all(diags))
		}
		for _, c := range m.teardownCalls() {
			if strings.HasPrefix(c, "DELETE ") {
				t.Errorf("deleted although the teardown was refused: %v", m.teardownCalls())
			}
		}
	})

	t.Run("secondary cloud resource: remove_resource is refused", func(t *testing.T) {
		m := &cloudDeleteMock{removeStatus: http.StatusConflict, removeBody: body}
		diags := runCloudResourceDelete(t, m.server(t).URL, "cld_del:secondary")
		if !strings.Contains(all(diags), "(HTTP 409): "+detail) {
			t.Fatalf("want the backend detail verbatim, got: %v", all(diags))
		}
	})
}

// A backend reconcile pass that read the cloud before it was marked DELETING
// can set its load balancers back to running after the first teardown request.
// Delete must repeat the request while it waits, then delete the cloud.
func TestCloudResourceDelete_RepeatsTeardownWhenSetBackToRunning(t *testing.T) {
	for name, res := range map[string]string{"AWS VM": awsVMResource, "GCP VM": gcpVMResource} {
		t.Run(name, func(t *testing.T) {
			shortenCloudLBResend(t, 30*time.Millisecond, 200*time.Millisecond)
			m := &cloudDeleteMock{resources: res, lbNeedsPuts: 2}
			if diags := runCloudDelete(t, m, "2s"); diags.HasError() {
				t.Fatalf("unexpected error: %v", diags)
			}
			calls := m.teardownCalls()
			if got := callsMatching(calls, "PUT /api/v2/clouds/cld_del/state"); got < 2 {
				t.Errorf("PUT state calls = %d, want at least 2; calls: %v", got, calls)
			}
			if last := calls[len(calls)-1]; last != "DELETE /api/v2/clouds/cld_del" {
				t.Errorf("last call = %q, want the DELETE; calls: %v", last, calls)
			}
		})
	}
}

// A repeat that fails never ends the wait: the first request may still be
// working, and the next repeat can succeed. The cloud is still deleted.
func TestCloudResourceDelete_FailedRepeatDoesNotFailDestroy(t *testing.T) {
	cases := map[string]struct {
		status int
		body   string
	}{
		"500": {http.StatusInternalServerError, `{"error": {"detail": "Internal Server Error"}}`},
		"599": {599, `{"error": {"detail": "Cloud cld_del isn't ready to be deleted yet because it has been idle for a long time. Retry the deletion in 5-10 minutes - no other action is needed."}}`},
		"409": {http.StatusConflict, `{"error": {"detail": "Cloud cld_del changed while it was being deleted; try again."}}`},
		"403": {http.StatusForbidden, `{"error": {"detail": "You do not have permission to update this cloud."}}`},
		"404": {http.StatusNotFound, `{"error": {"detail": "Cloud cld_del not found."}}`},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			shortenCloudLBResend(t, 30*time.Millisecond, 200*time.Millisecond)
			m := &cloudDeleteMock{
				resources:     awsVMResource,
				lbNeedsPuts:   3,
				putAfterFirst: []mockPutResponse{{status: tc.status, body: tc.body}, {}},
			}
			if diags := runCloudDelete(t, m, "2s"); diags.HasError() {
				t.Fatalf("a failed repeat must not fail the destroy, got: %v", diags)
			}
			calls := m.teardownCalls()
			if got := callsMatching(calls, "PUT /api/v2/clouds/cld_del/state"); got < 3 {
				t.Errorf("PUT state calls = %d, want at least 3; calls: %v", got, calls)
			}
			if last := calls[len(calls)-1]; last != "DELETE /api/v2/clouds/cld_del" {
				t.Errorf("last call = %q, want the DELETE; calls: %v", last, calls)
			}
		})
	}
}

// A repeat that hangs is bounded by its own request timeout, not the whole
// destroy timeout: polling continues and the next repeat succeeds.
func TestCloudResourceDelete_HungRepeatDoesNotStopTheWait(t *testing.T) {
	shortenCloudLBResend(t, 50*time.Millisecond, 200*time.Millisecond)
	m := &cloudDeleteMock{
		resources:     awsVMResource,
		lbNeedsPuts:   3,
		putAfterFirst: []mockPutResponse{{hang: true}, {}},
	}
	if diags := runCloudDelete(t, m, "5s"); diags.HasError() {
		t.Fatalf("a hung repeat must not stop the wait, got: %v", diags)
	}
	calls := m.teardownCalls()
	if got := callsMatching(calls, "PUT /api/v2/clouds/cld_del/state"); got < 3 {
		t.Errorf("PUT state calls = %d, want at least 3; calls: %v", got, calls)
	}
	if got := callsMatching(calls, "POST /api/v2/clouds/cld_del/get_lb_resource"); got < 3 {
		t.Errorf("get_lb_resource calls = %d, want polls before, between and after the PUTs; calls: %v", got, calls)
	}
	if last := calls[len(calls)-1]; last != "DELETE /api/v2/clouds/cld_del" {
		t.Errorf("last call = %q, want the DELETE; calls: %v", last, calls)
	}
}

// A repeat that hangs with less than one request timeout left is capped at
// half the remaining time, so a final check still runs and the delete succeeds
// once the stack has finished meanwhile.
func TestCloudResourceDelete_LateHungRepeatLeavesTimeToCheck(t *testing.T) {
	shortenCloudLBResend(t, time.Second, 60*time.Second)
	m := &cloudDeleteMock{
		resources:     awsVMResource,
		lbNeedsPuts:   2,
		putAfterFirst: []mockPutResponse{{hang: true}},
	}
	if diags := runCloudDelete(t, m, "3s"); diags.HasError() {
		t.Fatalf("a late hung repeat must leave time for the final check, got: %v", diags)
	}
	calls := m.teardownCalls()
	if got := callsMatching(calls, "PUT /api/v2/clouds/cld_del/state"); got < 2 {
		t.Errorf("PUT state calls = %d, want at least 2; calls: %v", got, calls)
	}
	if last := calls[len(calls)-1]; last != "DELETE /api/v2/clouds/cld_del" {
		t.Errorf("last call = %q, want the DELETE; calls: %v", last, calls)
	}
}

// A get_lb_resource check that hangs is bounded by the same per-request
// timeout, so later polls still run and the teardown still finishes.
func TestCloudResourceDelete_HungCheckTimesOutAndKeepsPolling(t *testing.T) {
	shortenCloudLBResend(t, time.Minute, 200*time.Millisecond)
	m := &cloudDeleteMock{resources: awsVMResource, lbHangOnce: true}
	start := time.Now()
	if diags := runCloudDelete(t, m, "5s"); diags.HasError() {
		t.Fatalf("a hung check must not stop the wait, got: %v", diags)
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Errorf("destroy took %s; the hung check should be bounded by the per-request timeout", elapsed)
	}
	calls := m.teardownCalls()
	if got := callsMatching(calls, "POST /api/v2/clouds/cld_del/get_lb_resource"); got < 2 {
		t.Errorf("get_lb_resource calls = %d, want a later poll; calls: %v", got, calls)
	}
	if got := callsMatching(calls, "PUT /api/v2/clouds/cld_del/state"); got != 1 {
		t.Errorf("PUT state calls = %d, want 1; calls: %v", got, calls)
	}
	if last := calls[len(calls)-1]; last != "DELETE /api/v2/clouds/cld_del" {
		t.Errorf("last call = %q, want the DELETE; calls: %v", last, calls)
	}
}

// A check whose headers arrive and whose body then stalls is bounded by the
// same per-request timeout and treated as transient, so later polls still run
// and the teardown still finishes.
func TestCloudResourceDelete_StalledCheckBodyTimesOutAndKeepsPolling(t *testing.T) {
	shortenCloudLBResend(t, time.Minute, 200*time.Millisecond)
	m := &cloudDeleteMock{resources: awsVMResource, lbStallBodyOnce: true}
	start := time.Now()
	if diags := runCloudDelete(t, m, "5s"); diags.HasError() {
		t.Fatalf("a stalled check body must not fail the destroy, got: %v", diags)
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Errorf("destroy took %s; the stalled body should be bounded by the per-request timeout", elapsed)
	}
	calls := m.teardownCalls()
	if got := callsMatching(calls, "POST /api/v2/clouds/cld_del/get_lb_resource"); got < 2 {
		t.Errorf("get_lb_resource calls = %d, want a later poll; calls: %v", got, calls)
	}
	if got := callsMatching(calls, "PUT /api/v2/clouds/cld_del/state"); got != 1 {
		t.Errorf("PUT state calls = %d, want 1; calls: %v", got, calls)
	}
	if last := calls[len(calls)-1]; last != "DELETE /api/v2/clouds/cld_del" {
		t.Errorf("last call = %q, want the DELETE; calls: %v", last, calls)
	}
}

// The repeat interval is measured from the last send, not from the first one:
// after the first interval a repeat must not go out on every poll.
func TestCloudResourceDelete_RepeatsAreSpacedByTheInterval(t *testing.T) {
	const resend = 100 * time.Millisecond
	shortenCloudLBResend(t, resend, 200*time.Millisecond)
	m := &cloudDeleteMock{resources: awsVMResource, lbNever: true}
	start := time.Now()
	diags := runCloudDelete(t, m, "500ms")
	elapsed := time.Since(start)
	if !diagsContainSummary(diags, "Cloud Load Balancer Teardown Failed") {
		t.Fatalf("want a teardown timeout, got: %v", diags)
	}
	puts := callsMatching(m.teardownCalls(), "PUT /api/v2/clouds/cld_del/state")
	// One PUT goes out about every resend interval; the slack covers the
	// timeout and timer jitter, and a slow runner only lowers the count.
	maxPuts := 1 + int(elapsed/resend) + 2
	if puts > maxPuts {
		t.Errorf("PUT state calls = %d in %s, want at most %d (one per %s interval); calls: %v", puts, elapsed, maxPuts, resend, m.teardownCalls())
	}
	if puts < 2 {
		t.Errorf("PUT state calls = %d, want at least one repeat; calls: %v", puts, m.teardownCalls())
	}
}

// A successful repeat clears an earlier repeat failure, so the timeout message
// does not report it as the last failed teardown request.
func TestCloudResourceDelete_SuccessfulRepeatClearsOldFailure(t *testing.T) {
	const detail = "Cloud cld_del isn't ready to be deleted yet because it has been idle for a long time. Retry the deletion in 5-10 minutes - no other action is needed."
	shortenCloudLBResend(t, 100*time.Millisecond, 200*time.Millisecond)
	m := &cloudDeleteMock{
		resources:     awsVMResource,
		lbNever:       true,
		putAfterFirst: []mockPutResponse{{status: 599, body: `{"error": {"detail": "` + detail + `"}}`}, {}},
	}
	diags := runCloudDelete(t, m, "1s")
	if !diagsContainSummary(diags, "Cloud Load Balancer Teardown Failed") {
		t.Fatalf("want a teardown timeout, got: %v", diags)
	}
	calls := m.teardownCalls()
	if got := callsMatching(calls, "PUT /api/v2/clouds/cld_del/state"); got < 3 {
		t.Errorf("PUT state calls = %d, want the failed repeat and a later successful one; calls: %v", got, calls)
	}
	d := diags[0].Detail()
	for _, old := range []string{"the last teardown request failed", detail} {
		if strings.Contains(d, old) {
			t.Errorf("detail %q should not report the cleared repeat failure %q", d, old)
		}
	}
}

func TestIsSqueezedRepeatTimeout(t *testing.T) {
	cases := []struct {
		name    string
		err     error
		timeout time.Duration
		want    bool
	}{
		{
			"wrapped deadline error with a short cap",
			fmt.Errorf("API request failed: %w", fmt.Errorf("failed to execute request: %w", context.DeadlineExceeded)),
			cloudLBRequestTimeout / 2,
			true,
		},
		{
			"deadline error with the full timeout",
			fmt.Errorf("failed to execute request: %w", context.DeadlineExceeded),
			cloudLBRequestTimeout,
			false,
		},
		{
			"HTTP status error with a short cap",
			&UnexpectedStatusError{StatusCode: 599, Body: `{"error": {"detail": "hibernated"}}`},
			cloudLBRequestTimeout / 2,
			false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := isSqueezedRepeatTimeout(tc.err, tc.timeout); got != tc.want {
				t.Errorf("isSqueezedRepeatTimeout(%v, %v) = %v, want %v", tc.err, tc.timeout, got, tc.want)
			}
		})
	}
}

// A repeat cut short by the half-time cap that then times out says nothing
// about the backend, so the timeout message keeps the earlier repeat failure.
func TestCloudResourceDelete_SqueezedRepeatTimeoutKeepsBackendFailure(t *testing.T) {
	const detail = "Cloud cld_del isn't ready to be deleted yet because it has been idle for a long time. Retry the deletion in 5-10 minutes - no other action is needed."
	shortenCloudLBResend(t, 100*time.Millisecond, 60*time.Second)
	m := &cloudDeleteMock{
		resources:     awsVMResource,
		lbNever:       true,
		putAfterFirst: []mockPutResponse{{status: 599, body: `{"error": {"detail": "` + detail + `"}}`}, {hang: true}},
	}
	diags := runCloudDelete(t, m, "1s")
	if !diagsContainSummary(diags, "Cloud Load Balancer Teardown Failed") {
		t.Fatalf("want a teardown timeout, got: %v", diags)
	}
	if got := callsMatching(m.teardownCalls(), "PUT /api/v2/clouds/cld_del/state"); got < 3 {
		t.Errorf("PUT state calls = %d, want the failed repeat and a later capped repeat; calls: %v", got, m.teardownCalls())
	}
	d := diags[0].Detail()
	if !strings.Contains(d, detail) {
		t.Errorf("detail %q should keep the backend sentence from the earlier repeat failure", d)
	}
	if strings.Contains(d, "context deadline exceeded") {
		t.Errorf("detail %q should not replace it with the capped repeat's deadline error", d)
	}
}

// A repeat cut short by the half-time cap that gets an HTTP error from the
// backend is still recorded as the last failed teardown request.
func TestCloudResourceDelete_SqueezedRepeatHTTPErrorIsRecorded(t *testing.T) {
	const detail = "Internal Server Error"
	shortenCloudLBResend(t, 100*time.Millisecond, 60*time.Second)
	m := &cloudDeleteMock{
		resources:     awsVMResource,
		lbNever:       true,
		putAfterFirst: []mockPutResponse{{status: http.StatusInternalServerError, body: `{"error": {"detail": "` + detail + `"}}`}},
	}
	diags := runCloudDelete(t, m, "600ms")
	if !diagsContainSummary(diags, "Cloud Load Balancer Teardown Failed") {
		t.Fatalf("want a teardown timeout, got: %v", diags)
	}
	if got := callsMatching(m.teardownCalls(), "PUT /api/v2/clouds/cld_del/state"); got < 2 {
		t.Errorf("PUT state calls = %d, want at least one repeat; calls: %v", got, m.teardownCalls())
	}
	d := diags[0].Detail()
	if !strings.Contains(d, "the last teardown request failed: "+detail) {
		t.Errorf("detail %q should record the capped repeat's HTTP error", d)
	}
}

// After a repeat, the loop checks again right away instead of waiting a poll
// interval. The poll interval is longer than the whole delete timeout, so the
// destroy can only succeed by checking immediately after the repeat.
func TestCloudResourceDelete_ChecksAgainImmediatelyAfterRepeat(t *testing.T) {
	shortenCloudLBResend(t, 0, 200*time.Millisecond)
	m := &cloudDeleteMock{resources: awsVMResource, lbNeedsPuts: 2}
	diags := runCloudDeleteWithPollInterval(t, m, "300ms", 5*time.Second)
	if diags.HasError() {
		t.Fatalf("the check after a repeat must not wait for the poll interval, got: %v", diags)
	}
	calls := m.teardownCalls()
	if got := callsMatching(calls, "PUT /api/v2/clouds/cld_del/state"); got < 2 {
		t.Errorf("PUT state calls = %d, want at least 2; calls: %v", got, calls)
	}
	if last := calls[len(calls)-1]; last != "DELETE /api/v2/clouds/cld_del" {
		t.Errorf("last call = %q, want the DELETE; calls: %v", last, calls)
	}
}

// A successful check after a transient failure clears it, so the timeout
// message does not report the old failure as the last check.
func TestCloudResourceDelete_SuccessfulCheckClearsOldFailure(t *testing.T) {
	m := &cloudDeleteMock{resources: awsVMResource, lbNever: true, lbFailOnce: http.StatusServiceUnavailable}
	diags := runCloudDelete(t, m, "300ms")
	if !diagsContainSummary(diags, "Cloud Load Balancer Teardown Failed") {
		t.Fatalf("want a teardown timeout, got: %v", diags)
	}
	if got := callsMatching(m.teardownCalls(), "POST /api/v2/clouds/cld_del/get_lb_resource"); got < 2 {
		t.Errorf("get_lb_resource calls = %d, want a failed check and a later successful check; calls: %v", got, m.teardownCalls())
	}
	if d := diags[0].Detail(); strings.Contains(d, "the last check failed") {
		t.Errorf("detail %q should not report an old check failure", d)
	}
}

// A repeat that hits its own timeout is kept as the last failed repeat, so a
// destroy that still times out names it.
func TestCloudResourceDelete_TimeoutMessageCarriesTimedOutRepeat(t *testing.T) {
	shortenCloudLBResend(t, 100*time.Millisecond, 200*time.Millisecond)
	m := &cloudDeleteMock{
		resources:     awsVMResource,
		lbNever:       true,
		putAfterFirst: []mockPutResponse{{hang: true}},
	}
	diags := runCloudDelete(t, m, "1s")
	if !diagsContainSummary(diags, "Cloud Load Balancer Teardown Failed") {
		t.Fatalf("want a teardown timeout, got: %v", diags)
	}
	if got := callsMatching(m.teardownCalls(), "PUT /api/v2/clouds/cld_del/state"); got < 2 {
		t.Errorf("PUT state calls = %d, want at least one repeat; calls: %v", got, m.teardownCalls())
	}
	if d := diags[0].Detail(); !strings.Contains(d, "the last teardown request failed") {
		t.Errorf("detail %q should carry the timed-out repeat", d)
	}
}

// When the teardown times out and a repeat failed, the timeout message carries
// the backend's sentence for that failure.
func TestCloudResourceDelete_TimeoutMessageCarriesFailedRepeat(t *testing.T) {
	const detail = "Cloud cld_del isn't ready to be deleted yet because it has been idle for a long time. Retry the deletion in 5-10 minutes - no other action is needed."
	shortenCloudLBResend(t, 100*time.Millisecond, 200*time.Millisecond)
	m := &cloudDeleteMock{
		resources:     awsVMResource,
		lbNever:       true,
		putAfterFirst: []mockPutResponse{{status: 599, body: `{"error": {"detail": "` + detail + `"}}`}},
	}
	diags := runCloudDelete(t, m, "600ms")
	if !diagsContainSummary(diags, "Cloud Load Balancer Teardown Failed") {
		t.Fatalf("want a teardown timeout, got: %v", diags)
	}
	if got := callsMatching(m.teardownCalls(), "PUT /api/v2/clouds/cld_del/state"); got < 2 {
		t.Errorf("PUT state calls = %d, want at least one repeat; calls: %v", got, m.teardownCalls())
	}
	if d := diags[0].Detail(); !strings.Contains(d, detail) {
		t.Errorf("detail %q should carry the failed repeat's backend sentence %q", d, detail)
	}
}

// The timeout message puts the steps in order: destroy again, running
// services, a longer timeout, the manual cleanup, then support.
func TestCloudResourceDelete_TimeoutMessageOrder(t *testing.T) {
	m := &cloudDeleteMock{resources: awsVMResource, lbNever: true}
	diags := runCloudDelete(t, m, "300ms")
	if !diagsContainSummary(diags, "Cloud Load Balancer Teardown Failed") {
		t.Fatalf("want a teardown timeout, got: %v", diags)
	}
	d := diags[0].Detail()
	prev := -1
	for _, s := range []string{
		"Run terraform destroy again",
		"terminate them first",
		"raise timeouts.delete",
		"terraform state rm",
		"anyscale cloud delete --cloud-id cld_del",
		"contact Anyscale support with the cloud ID",
	} {
		i := strings.Index(d, s)
		if i < 0 {
			t.Fatalf("detail %q does not contain %q", d, s)
		}
		if i <= prev {
			t.Errorf("detail %q puts %q out of order", d, s)
		}
		prev = i
	}
	if got := callsMatching(m.teardownCalls(), "PUT /api/v2/clouds/cld_del/state"); got != 1 {
		t.Errorf("PUT state calls = %d, want 1 (no repeat before the interval); calls: %v", got, m.teardownCalls())
	}
}

// Control: a refused first PUT still fails at once, with one PUT, no poll and
// no repeat.
func TestCloudResourceDelete_RefusedFirstPUTDoesNotPoll(t *testing.T) {
	shortenCloudLBResend(t, 30*time.Millisecond, 20*time.Millisecond)
	m := &cloudDeleteMock{
		resources: awsVMResource,
		putStatus: http.StatusConflict,
		putBody:   `{"error": {"detail": "Cloud cld_del has deletion protection on, so it can't be deleted and its resources can't be removed. Contact Anyscale support."}}`,
	}
	diags := runCloudDelete(t, m, "2s")
	if !diagsContainSummary(diags, "Cloud Load Balancer Teardown Failed") {
		t.Fatalf("want a teardown error, got: %v", diags)
	}
	calls := m.teardownCalls()
	if got := callsMatching(calls, "PUT /api/v2/clouds/cld_del/state"); got != 1 {
		t.Errorf("PUT state calls = %d, want 1; calls: %v", got, calls)
	}
	if got := callsMatching(calls, "get_lb_resource"); got != 0 {
		t.Errorf("get_lb_resource calls = %d, want 0; calls: %v", got, calls)
	}
	if got := callsMatching(calls, "DELETE /api/v2/clouds/cld_del"); got != 0 {
		t.Errorf("DELETE calls = %d, want 0; calls: %v", got, calls)
	}
}
