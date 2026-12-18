// This file is the mock-server regression suite for anyscale_service's create, delete, update,
// import, and tag-refresh edge cases. Each test pins one specific behavior of resource_service.go
// that would fail if it regressed - see each test's doc comment for what it guards.
package acctest

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"sync/atomic"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
)

// serviceFindingsJSON builds a realistic, minimally-complete service JSON body (the `result` of
// GET/apply) for the section-H regression tests below - current_state drives most of the
// interesting behavior these tests exercise, so it is the one field callers vary.
func serviceFindingsJSON(id, name, projectID, currentState string) string {
	return fmt.Sprintf(`{
		"id": %[1]q, "name": %[2]q, "project_id": %[3]q, "cloud_id": "cld_findings",
		"hostname": "findings.example.com", "base_url": "https://findings.example.com",
		"auth_token": "mock-service-token", "secondary_auth_token": null,
		"current_state": %[4]q, "goal_state": "RUNNING",
		"creator_id": "usr_findings", "created_at": "2026-01-01T00:00:00Z",
		"is_multi_version": false, "auto_rollout_enabled": true,
		"service_observability_urls": {},
		"primary_version": {
			"id": "svcver_findings", "created_at": "2026-01-01T00:00:00Z", "version": "v1",
			"current_state": %[4]q, "weight": 100, "build_id": "bld_findings",
			"compute_config_id": "cpt_findings", "production_job_ids": [], "connection_ids": [],
			"ray_serve_config": {}
		}
	}`, id, name, projectID, currentState)
}

// testAccServiceRayServeConfigHCL is a realistic, non-empty ray_serve_config - a list containing
// one application object with a nested runtime_env object - deliberately NOT an empty list.
// applications=[] types as an empty types.List and would never exercise this path: HCL infers a list of OBJECTS as types.Tuple, not
// types.List, and without a types.Tuple case in convertAttrValueToInterface a real
// ray_serve_config.applications silently becomes JSON null. The isolated unit tests in
// framework_helpers_test.go are the load-bearing regression guard for that (they exercise the
// conversion function directly, no HCL/mock server needed) - this shared HCL fragment is
// defense-in-depth so the acctest layer exercises the same Tuple path end-to-end too.
const testAccServiceRayServeConfigHCL = `
  ray_serve_config = {
    applications = [
      {
        import_path = "main:app"
        runtime_env = {
          working_dir = "https://github.com/anyscale/first-service/archive/refs/heads/main.zip"
        }
      }
    ]
  }
`

func testAccServiceFindingsConfig(serverURL, name, projectID string) string {
	return testAccProviderBlock(serverURL) + fmt.Sprintf(`
resource "anyscale_service" "test" {
  name              = %[1]q
  project_id        = %[2]q
  build_id          = "bld_findings"
  compute_config_id = "cpt_findings"
%[3]s
}
`, name, projectID, testAccServiceRayServeConfigHCL)
}

// emptyTagsBody / oneTagBody are the two GET /api/v2/tags/resource response shapes
// TestAccServiceResource_TagsFullRemovalDetected toggles between.
const emptyTagsBody = `{"result": {"tags": []}}`

func oneTagBody(key, value string) string {
	return fmt.Sprintf(`{"result": {"tags": [{"key": %q, "value": %q}]}}`, key, value)
}

// serviceFindingsCurrentState reports "TERMINATED" once terminated is set, else "RUNNING" - used
// by every test below's GET handler so the resource.Test-automatic end-of-test destroy's
// wait-for-TERMINATED loop resolves on its first or second poll instead of hanging for the real
// delete timeout default (30m) against a mock that never reflects termination.
func serviceFindingsCurrentState(terminated *int32) string {
	if atomic.LoadInt32(terminated) == 1 {
		return "TERMINATED"
	}
	return "RUNNING"
}

// serveServiceGetOrDelete handles the two methods every test's services-v2/{id} mux entry needs
// to answer beyond just GET: DELETE is the automatic end-of-test destroy's final call, once the
// termination wait resolves, and must succeed (204) - not fall through to whatever a bare
// "always 200" handler would do, which would fail the destroy on a real status-mismatch error.
func serveServiceGetOrDelete(t *testing.T, w http.ResponseWriter, r *http.Request, resultBody string) {
	t.Helper()
	switch r.Method {
	case http.MethodGet:
		w.WriteHeader(http.StatusOK)
		_, _ = fmt.Fprint(w, `{"result": `+resultBody+`}`)
	case http.MethodDelete:
		w.WriteHeader(http.StatusNoContent)
	default:
		t.Errorf("unexpected method %s on services-v2 id path", r.Method)
	}
}

// TestAccServiceResource_PlainCreateSucceeds: a bare, minimal apply of anyscale_service - no
// scenario-specific mocking, just the required attributes - must succeed with zero diagnostics.
// This is deliberately the simplest test in this file. It guards against every create failing
// with a framework-level "Value Conversion Error: Received unknown value, however the target
// type cannot handle unknown values" while decoding the plan's Computed-only nested-object
// fields (service_observability_urls / primary_version / canary_version /
// service_status_checklist).
func TestAccServiceResource_PlainCreateSucceeds(t *testing.T) {
	t.Parallel()
	SkipIfNotAcceptanceTest(t)

	const serviceID = "svc_p0_plain_create"
	var terminated int32

	mux := http.NewServeMux()
	mux.HandleFunc("/api/v2/services-v2/apply", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusAccepted)
		_, _ = fmt.Fprint(w, `{"result": `+serviceFindingsJSON(serviceID, "p0-plain-create", "prj_p0", "RUNNING")+`}`)
	})
	mux.HandleFunc("/api/v2/services-v2/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v2/services-v2/" {
			http.NotFound(w, r)
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = fmt.Fprint(w, `{"results": [], "metadata": {"total": 0, "next_paging_token": null}}`)
	})
	mux.HandleFunc("/api/v2/services-v2/"+serviceID, func(w http.ResponseWriter, r *http.Request) {
		serveServiceGetOrDelete(t, w, r, serviceFindingsJSON(serviceID, "p0-plain-create", "prj_p0", serviceFindingsCurrentState(&terminated)))
	})
	mux.HandleFunc("/api/v2/services-v2/"+serviceID+"/terminate", func(w http.ResponseWriter, r *http.Request) {
		// Every test's TestCase issues a REAL destroy automatically at the end, which waits for
		// current_state==TERMINATED before the DELETE call - so GET must reflect termination
		// once this fires, or that wait polls a state that can never arrive and hangs for the
		// real delete timeout default (60m), blowing well past this test's own timeout.
		atomic.StoreInt32(&terminated, 1)
		w.WriteHeader(http.StatusAccepted)
		_, _ = fmt.Fprint(w, `{"result": {}}`)
	})
	mux.HandleFunc("/api/v2/tags/resource", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = fmt.Fprint(w, emptyTagsBody)
	})

	server := httptest.NewServer(mux)
	defer server.Close()

	config := testAccServiceFindingsConfig(server.URL, "p0-plain-create", "prj_p0")

	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: ProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				Config: config,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("anyscale_service.test", "id", serviceID),
					resource.TestCheckResourceAttr("anyscale_service.test", "current_state", "RUNNING"),
					resource.TestCheckResourceAttr("anyscale_service.test", "hostname", "findings.example.com"),
				),
				ExpectNonEmptyPlan: false,
			},
		},
	})
}

// TestAccServiceResource_DeleteAlreadyGone: terminate returning 404 (the
// service was already terminated+deleted out-of-band) must make Delete succeed cleanly, not
// fall through to the termination wait.
//
// Two things must hold: the terminate call accepts only StatusAccepted (if it also accepted
// http.StatusNotFound, a real 404 would produce err=nil and make the already-gone guard right
// after it unreachable), and that guard tests errors.Is(err, ErrNotFound). If either breaks,
// control falls into waitForServiceState, which GETs the now-absent service, 404s (GET only
// accepts 200), and fails the destroy.
//
// Proven by tracking whether the service-by-id endpoint is hit AFTER terminate fires: correct
// behavior returns immediately without another GET; the buggy behavior falls through into
// exactly one such GET, which then errors and fails the whole resource.Test (a leaked destroy
// diagnostic fails the test's own automatic cleanup destroy).
func TestAccServiceResource_DeleteAlreadyGone(t *testing.T) {
	t.Parallel()
	SkipIfNotAcceptanceTest(t)

	const serviceID = "svc_h1_already_gone"
	var terminateCalled int32
	var getsAfterTerminate int32

	mux := http.NewServeMux()
	mux.HandleFunc("/api/v2/services-v2/apply", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusAccepted)
		_, _ = fmt.Fprint(w, `{"result": `+serviceFindingsJSON(serviceID, "h1-already-gone", "prj_h1", "RUNNING")+`}`)
	})
	mux.HandleFunc("/api/v2/services-v2/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v2/services-v2/" {
			http.NotFound(w, r)
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = fmt.Fprint(w, `{"results": [], "metadata": {"total": 0, "next_paging_token": null}}`)
	})
	mux.HandleFunc("/api/v2/services-v2/"+serviceID, func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet:
			if atomic.LoadInt32(&terminateCalled) == 1 {
				// Once terminate has fired, the mock treats the service as genuinely gone from
				// GET's point of view too - consistent with the already-gone scenario, and
				// critically, this makes a regression (falling through to the wait) fail FAST
				// (getServiceByID errors on the first poll, since GET only accepts 200) rather
				// than hang for the real delete timeout default (60m) waiting on a state that can
				// never arrive, which would blow well past this test's own timeout instead of
				// failing informatively.
				atomic.AddInt32(&getsAfterTerminate, 1)
				w.WriteHeader(http.StatusNotFound)
				_, _ = fmt.Fprint(w, `{"error": {"detail": "Service not found"}}`)
				return
			}
			w.WriteHeader(http.StatusOK)
			_, _ = fmt.Fprint(w, `{"result": `+serviceFindingsJSON(serviceID, "h1-already-gone", "prj_h1", "RUNNING")+`}`)
		default:
			t.Errorf("unexpected method %s on /api/v2/services-v2/%s", r.Method, serviceID)
		}
	})
	mux.HandleFunc("/api/v2/services-v2/"+serviceID+"/terminate", func(w http.ResponseWriter, r *http.Request) {
		atomic.StoreInt32(&terminateCalled, 1)
		// The already-gone scenario: someone else terminated and deleted this service
		// out-of-band, so the backend has no record left to terminate.
		w.WriteHeader(http.StatusNotFound)
		_, _ = fmt.Fprint(w, `{"error": {"detail": "Service not found"}}`)
	})
	mux.HandleFunc("/api/v2/tags/resource", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = fmt.Fprint(w, emptyTagsBody)
	})

	server := httptest.NewServer(mux)
	defer server.Close()

	config := testAccServiceFindingsConfig(server.URL, "h1-already-gone", "prj_h1")

	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: ProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				Config: config,
				Check:  resource.TestCheckResourceAttr("anyscale_service.test", "current_state", "RUNNING"),
			},
			// No explicit destroy step: resource.Test issues the real destroy automatically at
			// the end of the TestCase, and fails the overall test if that destroy's Delete()
			// returns a diagnostic error - exactly the signal this test needs.
		},
	})

	if got := atomic.LoadInt32(&getsAfterTerminate); got != 0 {
		t.Errorf("GET /services-v2/%s was called %d time(s) AFTER terminate - the fixed Delete "+
			"must return immediately on a terminate-404 without ever polling again; falling "+
			"through to the wait is exactly what this proves did NOT happen if this fails",
			serviceID, got)
	}
}

// TestAccServiceResource_UpdateSkipsApplyWhenOnlyTimeoutChanges: the timeouts{} block is a
// purely client-local wait knob (never sent to or read from the API - see its schema
// MarkdownDescription), so changing ONLY it must not trigger a new PUT /apply or rollout wait
// against an already-healthy service. serviceDeployFieldsChanged (resource_service.go) does not
// consider timeouts{}; this asserts it directly: the apply endpoint is hit exactly once (from
// Create) even after a second apply with a different timeouts.update value.
func TestAccServiceResource_UpdateSkipsApplyWhenOnlyTimeoutChanges(t *testing.T) {
	t.Parallel()
	SkipIfNotAcceptanceTest(t)

	const serviceID = "svc_h2_timeout_only"
	var applyCallCount int32
	var terminated int32

	mux := http.NewServeMux()
	mux.HandleFunc("/api/v2/services-v2/apply", func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&applyCallCount, 1)
		w.WriteHeader(http.StatusAccepted)
		_, _ = fmt.Fprint(w, `{"result": `+serviceFindingsJSON(serviceID, "h2-timeout-only", "prj_h2", "RUNNING")+`}`)
	})
	mux.HandleFunc("/api/v2/services-v2/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v2/services-v2/" {
			http.NotFound(w, r)
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = fmt.Fprint(w, `{"results": [], "metadata": {"total": 0, "next_paging_token": null}}`)
	})
	mux.HandleFunc("/api/v2/services-v2/"+serviceID, func(w http.ResponseWriter, r *http.Request) {
		serveServiceGetOrDelete(t, w, r, serviceFindingsJSON(serviceID, "h2-timeout-only", "prj_h2", serviceFindingsCurrentState(&terminated)))
	})
	mux.HandleFunc("/api/v2/services-v2/"+serviceID+"/terminate", func(w http.ResponseWriter, r *http.Request) {
		atomic.StoreInt32(&terminated, 1)
		w.WriteHeader(http.StatusAccepted)
		_, _ = fmt.Fprint(w, `{"result": {}}`)
	})
	mux.HandleFunc("/api/v2/tags/resource", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = fmt.Fprint(w, emptyTagsBody)
	})

	server := httptest.NewServer(mux)
	defer server.Close()

	baseConfig := testAccServiceFindingsConfig(server.URL, "h2-timeout-only", "prj_h2")
	timeoutOnlyConfig := testAccProviderBlock(server.URL) + fmt.Sprintf(`
resource "anyscale_service" "test" {
  name              = "h2-timeout-only"
  project_id        = "prj_h2"
  build_id          = "bld_findings"
  compute_config_id = "cpt_findings"
%[1]s
  timeouts {
    update = "45m"
  }
}
`, testAccServiceRayServeConfigHCL)

	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: ProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				Config: baseConfig,
				Check:  resource.TestCheckResourceAttr("anyscale_service.test", "current_state", "RUNNING"),
			},
			{
				Config: timeoutOnlyConfig,
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{
						plancheck.ExpectResourceAction("anyscale_service.test", plancheck.ResourceActionUpdate),
					},
				},
				// The step succeeding at all (no "provider produced inconsistent result after
				// apply" / unknown-value error) is itself part of what this proves - that is
				// the failure mode of a no-deploy Update branch that persists
				// state without populating the computed outputs leaves them Unknown post-apply.
				// The explicit checks below additionally pin down that current_state/hostname
				// specifically carry real, known values (not just "the step didn't error").
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("anyscale_service.test", "current_state", "RUNNING"),
					resource.TestCheckResourceAttr("anyscale_service.test", "hostname", "findings.example.com"),
					func(s *terraform.State) error {
						if got := atomic.LoadInt32(&applyCallCount); got != 1 {
							return fmt.Errorf("apply was called %d time(s) after a timeouts-only "+
								"change (want exactly 1, from Create only) - Update must not re-apply/"+
								"re-wait a running service just because a client-local wait knob changed", got)
						}
						return nil
					},
				),
			},
		},
	})
}

// TestAccServiceResource_ImportPopulatesProjectID: ImportState seeds only id + ray_serve_config,
// so project_id must come from the post-import Read. If it stayed null, a user who then writes the
// real project_id into config would see null -> value, which RequiresReplace
// (project_id is Optional+Computed+RequiresReplace) reads as "destroy and recreate" - potentially
// a production service. Proven by importing a service created with a known project_id and
// asserting the imported state's project_id is populated with that real value, not empty/null.
func TestAccServiceResource_ImportPopulatesProjectID(t *testing.T) {
	t.Parallel()
	SkipIfNotAcceptanceTest(t)

	const serviceID = "svc_h3_import"
	const wantProjectID = "prj_h3_real_project"
	var terminated int32

	mux := http.NewServeMux()
	mux.HandleFunc("/api/v2/services-v2/apply", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusAccepted)
		_, _ = fmt.Fprint(w, `{"result": `+serviceFindingsJSON(serviceID, "h3-import", wantProjectID, "RUNNING")+`}`)
	})
	mux.HandleFunc("/api/v2/services-v2/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v2/services-v2/" {
			http.NotFound(w, r)
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = fmt.Fprint(w, `{"results": [], "metadata": {"total": 0, "next_paging_token": null}}`)
	})
	mux.HandleFunc("/api/v2/services-v2/"+serviceID, func(w http.ResponseWriter, r *http.Request) {
		serveServiceGetOrDelete(t, w, r, serviceFindingsJSON(serviceID, "h3-import", wantProjectID, serviceFindingsCurrentState(&terminated)))
	})
	mux.HandleFunc("/api/v2/services-v2/"+serviceID+"/terminate", func(w http.ResponseWriter, r *http.Request) {
		atomic.StoreInt32(&terminated, 1)
		w.WriteHeader(http.StatusAccepted)
		_, _ = fmt.Fprint(w, `{"result": {}}`)
	})
	mux.HandleFunc("/api/v2/tags/resource", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = fmt.Fprint(w, emptyTagsBody)
	})

	server := httptest.NewServer(mux)
	defer server.Close()

	config := testAccServiceFindingsConfig(server.URL, "h3-import", wantProjectID)

	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: ProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				Config: config,
				Check:  resource.TestCheckResourceAttr("anyscale_service.test", "project_id", wantProjectID),
			},
			{
				Config:        config,
				ResourceName:  "anyscale_service.test",
				ImportState:   true,
				ImportStateId: serviceID,
				ImportStateCheck: func(states []*terraform.InstanceState) error {
					if len(states) != 1 {
						return fmt.Errorf("expected 1 imported resource, got %d", len(states))
					}
					if got := states[0].Attributes["project_id"]; got != wantProjectID {
						return fmt.Errorf("project_id after import = %q, want %q - Read must refresh "+
							"project_id, or a post-import config write of the real "+
							"project_id would spuriously RequiresReplace this service", got, wantProjectID)
					}
					return nil
				},
			},
		},
	})
}

// TestAccServiceResource_TagsFullRemovalDetected: refreshServiceTagsIntoModel
// leaves the tags model untouched whenever the fetch comes back empty, to preserve the
// null-vs-empty distinction (never-configured vs explicitly-{}) - but that also means a full,
// out-of-band removal of every tag is never detected on Read, since "was {a:1}, fetch now empty"
// looks identical to "always been empty" from that function's point of view. Proven with a
// PlanOnly refresh step: after tags go from {a:"1"} to an empty fetch, a fixed Read must write the
// model to a real (non-null) empty map, which config (still asking for tags={a:"1"}) now diffs
// against - a non-empty plan. Buggy code leaves the stale {a:"1"} in state, which matches config,
// so no diff is detected and the plan comes back empty.
func TestAccServiceResource_TagsFullRemovalDetected(t *testing.T) {
	t.Parallel()
	SkipIfNotAcceptanceTest(t)

	const serviceID = "svc_h4_tags_removed"
	var tagsBody atomic.Value
	tagsBody.Store(oneTagBody("a", "1"))
	var terminated int32

	mux := http.NewServeMux()
	mux.HandleFunc("/api/v2/services-v2/apply", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusAccepted)
		_, _ = fmt.Fprint(w, `{"result": `+serviceFindingsJSON(serviceID, "h4-tags-removed", "prj_h4", "RUNNING")+`}`)
	})
	mux.HandleFunc("/api/v2/services-v2/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v2/services-v2/" {
			http.NotFound(w, r)
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = fmt.Fprint(w, `{"results": [], "metadata": {"total": 0, "next_paging_token": null}}`)
	})
	mux.HandleFunc("/api/v2/services-v2/"+serviceID, func(w http.ResponseWriter, r *http.Request) {
		serveServiceGetOrDelete(t, w, r, serviceFindingsJSON(serviceID, "h4-tags-removed", "prj_h4", serviceFindingsCurrentState(&terminated)))
	})
	mux.HandleFunc("/api/v2/services-v2/"+serviceID+"/terminate", func(w http.ResponseWriter, r *http.Request) {
		atomic.StoreInt32(&terminated, 1)
		w.WriteHeader(http.StatusAccepted)
		_, _ = fmt.Fprint(w, `{"result": {}}`)
	})
	mux.HandleFunc("/api/v2/tags/resource", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = fmt.Fprint(w, tagsBody.Load().(string))
	})

	server := httptest.NewServer(mux)
	defer server.Close()

	config := testAccProviderBlock(server.URL) + fmt.Sprintf(`
resource "anyscale_service" "test" {
  name              = "h4-tags-removed"
  project_id        = "prj_h4"
  build_id          = "bld_findings"
  compute_config_id = "cpt_findings"
%[1]s
  tags = {
    a = "1"
  }
}
`, testAccServiceRayServeConfigHCL)

	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: ProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				Config: config,
				Check:  resource.TestCheckResourceAttr("anyscale_service.test", "tags.a", "1"),
			},
			{
				PreConfig: func() {
					// Simulate an out-of-band removal of every tag between the create above and
					// this refresh - the mock now reports zero tags for the same service.
					tagsBody.Store(emptyTagsBody)
				},
				Config:             config,
				PlanOnly:           true,
				ExpectNonEmptyPlan: true,
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PostApplyPostRefresh: []plancheck.PlanCheck{
						plancheck.ExpectResourceAction("anyscale_service.test", plancheck.ResourceActionUpdate),
					},
				},
			},
		},
	})
}

// TestAccServiceResource_CreateWaitTimeoutPreservesID covers orphan prevention. PUT /apply creates the service (its id is known) BEFORE the rollout wait begins -
// if Create only wrote state on a successful wait, a service that gets created remotely but then
// times out waiting for RUNNING would be orphaned: it exists in Anyscale, but Terraform has no
// record of it to destroy or reconcile on the next apply. The fix is to persist id (and the rest
// of the computed fields) via resp.State.Set BEFORE the wait, so a subsequent wait failure still
// leaves a recoverable record. Proven here with a service that never leaves STARTING and a short
// timeouts.create: the apply is expected to error (the wait times out). A Check on that step
// never runs, so a follow-up RefreshState step asserts the id is in state, and the terminate
// count after resource.Test proves the end-of-test destroy found a record to destroy.
func TestAccServiceResource_CreateWaitTimeoutPreservesID(t *testing.T) {
	t.Parallel()
	SkipIfNotAcceptanceTest(t)

	const serviceID = "svc_g2_orphan_prevention"
	var terminated, terminateCalls int32

	mux := http.NewServeMux()
	mux.HandleFunc("/api/v2/services-v2/apply", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusAccepted)
		_, _ = fmt.Fprint(w, `{"result": `+serviceFindingsJSON(serviceID, "g2-orphan-prevention", "prj_g2", "STARTING")+`}`)
	})
	mux.HandleFunc("/api/v2/services-v2/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v2/services-v2/" {
			http.NotFound(w, r)
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = fmt.Fprint(w, `{"results": [], "metadata": {"total": 0, "next_paging_token": null}}`)
	})
	mux.HandleFunc("/api/v2/services-v2/"+serviceID, func(w http.ResponseWriter, r *http.Request) {
		// Never reaches RUNNING on its own - forces Create's wait to time out. Once terminate
		// fires (the automatic end-of-test destroy, cleaning up the orphan-preventing record this
		// test proves got persisted), it does transition to TERMINATED so that destroy itself
		// completes quickly rather than timing out a second time.
		state := "STARTING"
		if atomic.LoadInt32(&terminated) == 1 {
			state = "TERMINATED"
		}
		serveServiceGetOrDelete(t, w, r, serviceFindingsJSON(serviceID, "g2-orphan-prevention", "prj_g2", state))
	})
	mux.HandleFunc("/api/v2/services-v2/"+serviceID+"/terminate", func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&terminateCalls, 1)
		atomic.StoreInt32(&terminated, 1)
		w.WriteHeader(http.StatusAccepted)
		_, _ = fmt.Fprint(w, `{"result": {}}`)
	})
	mux.HandleFunc("/api/v2/tags/resource", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = fmt.Fprint(w, emptyTagsBody)
	})

	server := httptest.NewServer(mux)
	defer server.Close()

	config := testAccProviderBlock(server.URL) + fmt.Sprintf(`
resource "anyscale_service" "test" {
  name              = "g2-orphan-prevention"
  project_id        = "prj_g2"
  build_id          = "bld_findings"
  compute_config_id = "cpt_findings"
%[1]s
  timeouts {
    create = "2s"
  }
}
`, testAccServiceRayServeConfigHCL)

	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: ProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				Config:      config,
				ExpectError: regexp.MustCompile(`(?s)wait for service rollout.*timed out`),
			},
			{
				// The failed create leaves the record tainted, so the
				// post-refresh plan is a replacement.
				RefreshState:       true,
				ExpectNonEmptyPlan: true,
				Check:              resource.TestCheckResourceAttr("anyscale_service.test", "id", serviceID),
			},
		},
	})

	// resource.Test's destroy only reaches what is in state; no terminate
	// call means the timed-out service was never recorded.
	if got := atomic.LoadInt32(&terminateCalls); got < 1 {
		t.Fatalf("terminate called %d times, want >= 1: the service created before the wait timed out was orphaned", got)
	}
}

// TestAccServiceResource_ArchivedSameNameRefusedAtCreate: the services listing hides archived
// services unless archive_status asks for them, and PUT /apply rejects a name held by an
// archived service. Create must refuse up front with a clear error and never call /apply.
func TestAccServiceResource_ArchivedSameNameRefusedAtCreate(t *testing.T) {
	t.Parallel()
	SkipIfNotAcceptanceTest(t)

	const name = "archived-same-name"
	var applyCalls int32

	mux := http.NewServeMux()
	mux.HandleFunc("/api/v2/services-v2/apply", func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&applyCalls, 1)
		w.WriteHeader(http.StatusBadRequest)
		_, _ = fmt.Fprint(w, `{"error": {"detail": "Archived services cannot be updated"}}`)
	})
	mux.HandleFunc("/api/v2/services-v2/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v2/services-v2/" {
			http.NotFound(w, r)
			return
		}
		w.WriteHeader(http.StatusOK)
		// Like the backend: archived services appear only for ARCHIVED or ALL.
		switch r.URL.Query().Get("archive_status") {
		case "ARCHIVED", "ALL":
			_, _ = fmt.Fprint(w, `{"results": [`+serviceFindingsJSON("svc_archived", name, "prj_arch", "TERMINATED")+`], "metadata": {"total": 1, "next_paging_token": null}}`)
		default:
			_, _ = fmt.Fprint(w, `{"results": [], "metadata": {"total": 0, "next_paging_token": null}}`)
		}
	})

	server := httptest.NewServer(mux)
	defer server.Close()

	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: ProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				Config:      testAccServiceFindingsConfig(server.URL, name, "prj_arch"),
				ExpectError: regexp.MustCompile(`(?s)Archived Service Has This Name.*svc_archived.*Use a different name`),
			},
		},
	})
	if got := atomic.LoadInt32(&applyCalls); got != 0 {
		t.Errorf("PUT /apply was called %d time(s); Create must refuse before applying", got)
	}
}

// TestAccServiceResource_ArchivedSameNameInAnotherProjectIgnored: with project_id omitted, the
// same-name search spans every project the token sees, and the backend applies to the resolved
// default project. An archived same-name service elsewhere must not block the create.
func TestAccServiceResource_ArchivedSameNameInAnotherProjectIgnored(t *testing.T) {
	t.Parallel()
	SkipIfNotAcceptanceTest(t)

	const (
		name      = "archived-elsewhere"
		serviceID = "svc_archived_elsewhere"
	)
	var applyCalls, terminated int32

	mux := http.NewServeMux()
	mux.HandleFunc("/api/v2/services-v2/apply", func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&applyCalls, 1)
		w.WriteHeader(http.StatusAccepted)
		_, _ = fmt.Fprint(w, `{"result": `+serviceFindingsJSON(serviceID, name, "prj_default", "RUNNING")+`}`)
	})
	mux.HandleFunc("/api/v2/services-v2/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v2/services-v2/" {
			http.NotFound(w, r)
			return
		}
		w.WriteHeader(http.StatusOK)
		switch r.URL.Query().Get("archive_status") {
		case "ARCHIVED", "ALL":
			_, _ = fmt.Fprint(w, `{"results": [`+serviceFindingsJSON("svc_old", name, "prj_other", "TERMINATED")+`], "metadata": {"total": 1, "next_paging_token": null}}`)
		default:
			_, _ = fmt.Fprint(w, `{"results": [], "metadata": {"total": 0, "next_paging_token": null}}`)
		}
	})
	mux.HandleFunc("/api/v2/services-v2/"+serviceID, func(w http.ResponseWriter, r *http.Request) {
		serveServiceGetOrDelete(t, w, r, serviceFindingsJSON(serviceID, name, "prj_default", serviceFindingsCurrentState(&terminated)))
	})
	mux.HandleFunc("/api/v2/services-v2/"+serviceID+"/terminate", func(w http.ResponseWriter, r *http.Request) {
		atomic.StoreInt32(&terminated, 1)
		w.WriteHeader(http.StatusAccepted)
		_, _ = fmt.Fprint(w, `{"result": {}}`)
	})
	mux.HandleFunc("/api/v2/tags/resource", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = fmt.Fprint(w, emptyTagsBody)
	})

	server := httptest.NewServer(mux)
	defer server.Close()

	config := testAccProviderBlock(server.URL) + fmt.Sprintf(`
resource "anyscale_service" "test" {
  name              = %[1]q
  build_id          = "bld_findings"
  compute_config_id = "cpt_findings"
%[2]s
}
`, name, testAccServiceRayServeConfigHCL)

	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: ProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				Config: config,
				Check:  resource.TestCheckResourceAttr("anyscale_service.test", "id", serviceID),
			},
		},
	})
	if got := atomic.LoadInt32(&applyCalls); got != 1 {
		t.Errorf("PUT /apply was called %d time(s), want 1: an archived name in another project must not block the create", got)
	}
}
