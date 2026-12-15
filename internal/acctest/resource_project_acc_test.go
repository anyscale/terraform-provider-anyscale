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
	"github.com/hashicorp/terraform-plugin-testing/compare"
	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/statecheck"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
	"github.com/hashicorp/terraform-plugin-testing/tfjsonpath"
)

func TestAccProjectResource_Basic(t *testing.T) {
	t.Parallel()
	SkipIfNotAcceptanceTest(t)

	cloudID := GetTestCloudID(t)

	projectName := UniqueName(t, "project-basic")

	resource.Test(t, resource.TestCase{
		PreCheck:                 func() { PreCheck(t) },
		ProtoV6ProviderFactories: ProtoV6ProviderFactories,
		CheckDestroy:             NewAPIDestroyCheck("anyscale_project", "/api/v2/projects/%s"),
		Steps: []resource.TestStep{
			// Create and Read testing
			{
				Config: testAccProjectResourceBasicConfig(cloudID, projectName),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttrSet("anyscale_project.test", "id"),
					resource.TestCheckResourceAttr("anyscale_project.test", "name", projectName),
					resource.TestCheckResourceAttr("anyscale_project.test", "cloud_id", cloudID),
					resource.TestCheckResourceAttrSet("anyscale_project.test", "created_at"),
					resource.TestCheckResourceAttrSet("anyscale_project.test", "creator_id"),
					resource.TestCheckResourceAttrSet("anyscale_project.test", "directory_name"),
					resource.TestCheckResourceAttr("anyscale_project.test", "is_default", "false"),
					testAccCheckProjectExistsInAPI("anyscale_project.test"),
				),
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PostApplyPostRefresh: []plancheck.PlanCheck{
						plancheck.ExpectEmptyPlan(),
					},
				},
			},
			// ImportState testing. Nothing is ignored: the collaborator block
			// (removed in v0.25.0) was the one attribute import used to
			// recover beyond what this config declares, because the API
			// auto-adds a creator-owner collaborator to every project. With
			// that block gone, import must reproduce the applied state exactly.
			{
				ResourceName:      "anyscale_project.test",
				ImportState:       true,
				ImportStateVerify: true,
			},
		},
	})
}

func TestAccProjectResource_WithDescription(t *testing.T) {
	t.Parallel()
	SkipIfNotAcceptanceTest(t)

	cloudID := GetTestCloudID(t)

	projectName := UniqueName(t, "project-desc")
	description := "Test project with description"

	// The same id is collected at every step below and required equal, so a
	// replacement anywhere in the sequence fails the test.
	idSame := statecheck.CompareValue(compare.ValuesSame())

	resource.Test(t, resource.TestCase{
		PreCheck:                 func() { PreCheck(t) },
		ProtoV6ProviderFactories: ProtoV6ProviderFactories,
		CheckDestroy:             NewAPIDestroyCheck("anyscale_project", "/api/v2/projects/%s"),
		Steps: []resource.TestStep{
			{
				Config: testAccProjectResourceWithDescriptionConfig(cloudID, projectName, description),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("anyscale_project.test", "name", projectName),
					resource.TestCheckResourceAttr("anyscale_project.test", "description", description),
					testAccCheckProjectExistsInAPI("anyscale_project.test"),
				),
				ConfigStateChecks: []statecheck.StateCheck{idSame.AddStateValue("anyscale_project.test", tfjsonpath.New("id"))},
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PostApplyPostRefresh: []plancheck.PlanCheck{
						plancheck.ExpectEmptyPlan(),
					},
				},
			},
			// regression test, continued from task 452e7154: that task made an
			// intentional description change plan a replace because the API
			// had no in-place route. It does now (PATCH /api/v2/projects/{id},
			// confirmed in production 2026-11-09), so the same explicit change
			// must plan an in-place update - not a replace, not a perpetual
			// diff, not a silent no-op.
			{
				Config: testAccProjectResourceWithDescriptionConfig(cloudID, projectName, description+" (changed)"),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("anyscale_project.test", "description", description+" (changed)"),
					testAccCheckProjectExistsInAPI("anyscale_project.test"),
				),
				ConfigStateChecks: []statecheck.StateCheck{idSame.AddStateValue("anyscale_project.test", tfjsonpath.New("id"))},
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{
						plancheck.ExpectResourceAction("anyscale_project.test", plancheck.ResourceActionUpdate),
					},
					PostApplyPostRefresh: []plancheck.PlanCheck{
						plancheck.ExpectEmptyPlan(),
					},
				},
			},
			// Removing description from the config must keep the stored
			// value: the attribute is Optional+Computed, so the omitted
			// value plans from state, and no PATCH goes out.
			{
				Config: testAccProjectResourceNameOnlyConfig(cloudID, projectName),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("anyscale_project.test", "description", description+" (changed)"),
					testAccCheckProjectExistsInAPI("anyscale_project.test"),
				),
				ConfigStateChecks: []statecheck.StateCheck{idSame.AddStateValue("anyscale_project.test", tfjsonpath.New("id"))},
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{
						plancheck.ExpectEmptyPlan(),
					},
					PostApplyPostRefresh: []plancheck.PlanCheck{
						plancheck.ExpectEmptyPlan(),
					},
				},
			},
		},
	})
}

// Helper functions

// projectExistsCheck is how testAccCheckProjectExistsInAPI finds the resource.
var projectExistsCheck = apiExistsCheck{
	noun: "project", id: attrID("id"), getPathFmt: "/api/v2/projects/%s", accepted: []int{http.StatusOK},
}

func testAccCheckProjectExistsInAPI(resourceName string) resource.TestCheckFunc {
	return NewAPIExistsCheck(resourceName, projectExistsCheck)
}

// Configuration templates

func testAccProjectResourceBasicConfig(cloudID, projectName string) string {
	return fmt.Sprintf(`
resource "anyscale_project" "test" {
  name        = "%s"
  cloud_id    = "%s"
  description = "Test project created by acceptance tests"
}
`, projectName, cloudID)
}

func testAccProjectResourceNameOnlyConfig(cloudID, projectName string) string {
	return fmt.Sprintf(`
resource "anyscale_project" "test" {
  name     = "%s"
  cloud_id = "%s"
}
`, projectName, cloudID)
}

func testAccProjectResourceWithDescriptionConfig(cloudID, projectName, description string) string {
	return fmt.Sprintf(`
resource "anyscale_project" "test" {
  name        = "%s"
  cloud_id    = "%s"
  description = "%s"
}
`, projectName, cloudID, description)
}

// TestAccProjectResource_Disappears verifies that an out-of-band project
// deletion is detected by the next plan as drift.
//
// The second step persists the refresh, so Read's removal of the deleted project reaches state.
// Without it, the post-test destroy (which plugin-testing runs with -refresh=false) calls Delete
// on the already-deleted project. The backend usually answers that DELETE with a 404, which
// Delete accepts, but sometimes with a 403, which Delete retries for ~90s and then fails on.
func TestAccProjectResource_Disappears(t *testing.T) {
	t.Parallel()
	SkipIfNotAcceptanceTest(t)

	cloudID := GetTestCloudID(t)
	projectName := UniqueName(t, "project-disappears")

	resource.Test(t, resource.TestCase{
		PreCheck:                 func() { PreCheck(t) },
		ProtoV6ProviderFactories: ProtoV6ProviderFactories,
		CheckDestroy:             NewAPIDestroyCheck("anyscale_project", "/api/v2/projects/%s"),
		Steps: []resource.TestStep{
			{
				Config: testAccProjectResourceBasicConfig(cloudID, projectName),
				Check: resource.ComposeAggregateTestCheckFunc(
					testAccCheckProjectExistsInAPI("anyscale_project.test"),
					testAccDeleteProjectViaAPI(t, "anyscale_project.test"),
				),
				ExpectNonEmptyPlan: true,
			},
			{
				RefreshState:       true,
				Check:              testAccCheckProjectRemovedFromState("anyscale_project.test"),
				ExpectNonEmptyPlan: true,
			},
		},
	})
}

// testAccCheckProjectRemovedFromState fails if resourceName is still in state after a refresh,
// i.e. Read did not treat the deleted project as gone.
func testAccCheckProjectRemovedFromState(resourceName string) resource.TestCheckFunc {
	return func(s *terraform.State) error {
		if _, ok := s.RootModule().Resources[resourceName]; ok {
			return fmt.Errorf("%s is still in state after refresh; Read should remove a deleted project", resourceName)
		}
		return nil
	}
}

// testAccDeleteProjectViaAPI deletes the project directly via the API so the next plan observes
// drift. Retries via provider.DeleteProjectWithRetry (same schedule as the resource's own Delete,
// since this provokes the same delete-time SpiceDB propagation race from outside the provider);
// time.Now() as createdAt trivially satisfies its age gate since the project was just created.
// If that ~90s schedule still exhausts, extendProjectDeleteRetry adds a small bounded second
// layer - see its doc comment.
func testAccDeleteProjectViaAPI(t *testing.T, resourceName string) resource.TestCheckFunc {
	return func(s *terraform.State) error {
		rs, ok := s.RootModule().Resources[resourceName]
		if !ok {
			return fmt.Errorf("not found: %s", resourceName)
		}

		projectID := rs.Primary.ID
		if projectID == "" {
			return fmt.Errorf("no Project ID is set for %s", resourceName)
		}

		client, err := GetTestClient()
		if err != nil {
			return fmt.Errorf("failed to get test client: %w", err)
		}

		err = provider.DeleteProjectWithRetry(context.Background(), client, projectID, time.Now().Format(time.RFC3339))
		if err == nil {
			return nil
		}
		if !isProjectDisappears403Extendable(err) {
			return fmt.Errorf("failed to delete project %s via API: %w", projectID, err)
		}
		return extendProjectDeleteRetry(t, client, projectID, err)
	}
}

// projectDisappearsExtendedRetryInterval and projectDisappearsExtendedRetryMaxWait bound a
// second, test-only retry layer that testAccDeleteProjectViaAPI falls back to once
// provider.DeleteProjectWithRetry's own ~90s schedule exhausts on an eligible 403. vars (not
// consts) so a unit test can shrink them, mirroring resource_project.go's
// deleteProjectRetryInitialInterval pattern. Unlike production Delete, this cleanup has no
// real-user latency cost, so it can afford to wait longer for the same SpiceDB propagation race.
//
// Deliberately small (was 96s against a 60s production ceiling; now 2 attempts, ~16s, against
// 90s): production's own real worst case at a 90s ceiling is already ~95s (its capped-exponential
// schedule overshoots the nominal ceiling by one more 8s step before giving up), which already
// exceeds the historically observed 87-94s recurrence range on its own. This extension is now
// pure margin for a slower-than-anything-yet-observed case, not something needed to reach the
// known tail. MaxWait is 2x the interval rather than an exact 1x match: a same-interval bound is
// latency-fragile in practice (confirmed empirically) - real request latency alone is enough to
// trip the elapsed-since-deadline check one attempt earlier than idealized arithmetic predicts,
// so an exact-multiple-of-one bound can silently give zero margin instead of one retry's worth.
//
// Handles two cases without distinguishing them: transient lag resolves within the longer bound;
// a permanently un-deletable project (Postgres write succeeded but its SpiceDB tuple never got
// written - see knownPermanentlyStuck403ProjectIDs in sweeper_project_test.go) still exhausts it
// and fails honestly rather than being silently tolerated. If this leaks a project anyway:
// lag-leaked ones sweep cleanly via the normal 2h age gate; missing-tuple ones don't and need
// manual triage, same as existing stuck specimens.
var (
	projectDisappearsExtendedRetryInterval = 8 * time.Second
	projectDisappearsExtendedRetryMaxWait  = 16 * time.Second
)

// projectDisappearsKnownNonTransient403Messages mirrors resource_project.go's
// deleteProjectNonTransient403Messages (duplicated rather than exported, to keep this a
// zero-provider-diff change) - keep the two lists in sync. A match here is a genuine rejection
// (active jobs/services), never the propagation race, so it must not be extended further.
var projectDisappearsKnownNonTransient403Messages = []string{
	"You cannot delete a project unless it has no jobs or services",
}

// isProjectDisappears403Extendable reports whether err is a 403 the extended retry should keep
// chasing - not a known non-transient rejection, and not an unrelated error (network, 409, etc).
func isProjectDisappears403Extendable(err error) bool {
	if err == nil || !strings.Contains(err.Error(), "status 403") {
		return false
	}
	for _, msg := range projectDisappearsKnownNonTransient403Messages {
		if strings.Contains(err.Error(), msg) {
			return false
		}
	}
	return true
}

// extendProjectDeleteRetry runs once provider.DeleteProjectWithRetry has already exhausted on an
// eligible 403 (initialErr; callers must confirm via isProjectDisappears403Extendable first). It
// retries the same DELETE at projectDisappearsExtendedRetryInterval until
// projectDisappearsExtendedRetryMaxWait elapses, logging every attempt via t.Logf (not tflog,
// which CI never captures since TF_LOG is unset in ci.yml) so a recurrence is diagnosable from
// the test output.
//
// Returns nil on success (200/204/404), or a wrapped error on exhaustion - never silently
// swallowed, so a permanent denial still fails the test honestly.
func extendProjectDeleteRetry(t *testing.T, client *provider.Client, projectID string, initialErr error) error {
	t.Helper()
	t.Logf("testAccDeleteProjectViaAPI: initial retry schedule exhausted for project %s (%v); extending with a slower test-only round (interval=%s, max_wait=%s)",
		projectID, initialErr, projectDisappearsExtendedRetryInterval, projectDisappearsExtendedRetryMaxWait)

	deadline := time.Now().Add(projectDisappearsExtendedRetryMaxWait)
	attempt := 0
	lastErr := initialErr
	for {
		attempt++
		time.Sleep(projectDisappearsExtendedRetryInterval)

		_, err := provider.DoRequestRaw(
			context.Background(), client, "DELETE", fmt.Sprintf("/api/v2/projects/%s", projectID), nil,
			http.StatusOK, http.StatusNoContent, http.StatusNotFound,
		)
		if err == nil {
			t.Logf("testAccDeleteProjectViaAPI: extended attempt %d succeeded for project %s", attempt, projectID)
			return nil
		}
		lastErr = err
		t.Logf("testAccDeleteProjectViaAPI: extended attempt %d failed for project %s: %v", attempt, projectID, err)

		if !isProjectDisappears403Extendable(err) || time.Now().After(deadline) {
			break
		}
	}
	return fmt.Errorf("project %s still not deleted after the extended retry window (%d extra attempt(s) over %s): %w",
		projectID, attempt, projectDisappearsExtendedRetryMaxWait, lastErr)
}

// withFastProjectDisappearsExtendedRetryTiming shrinks the extended-retry vars to millisecond
// scale for the test, restoring them via t.Cleanup - mirrors resource_project.go's
// withFastRetryTiming pattern so this proves the logic instantly instead of waiting real-time.
func withFastProjectDisappearsExtendedRetryTiming(t *testing.T) {
	t.Helper()
	origInterval, origMaxWait := projectDisappearsExtendedRetryInterval, projectDisappearsExtendedRetryMaxWait
	projectDisappearsExtendedRetryInterval = 1 * time.Millisecond
	projectDisappearsExtendedRetryMaxWait = 10 * time.Millisecond
	t.Cleanup(func() {
		projectDisappearsExtendedRetryInterval, projectDisappearsExtendedRetryMaxWait = origInterval, origMaxWait
	})
}

// TestIsProjectDisappears403Extendable proves the gate for extendProjectDeleteRetry: a bare
// "Permission denied" 403 is extendable; the known non-transient message, a 409, and nil are not.
func TestIsProjectDisappears403Extendable(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{"nil error", nil, false},
		{"bare permission denied 403", fmt.Errorf(`unexpected status 403: {"error":{"detail":"Permission denied"}}`), true},
		{"known non-transient active jobs/services 403", fmt.Errorf("unexpected status 403: You cannot delete a project unless it has no jobs or services"), false},
		{"409 conflict", fmt.Errorf("unexpected status 409: conflict"), false},
		{"network error", fmt.Errorf("dial tcp: connection refused"), false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := isProjectDisappears403Extendable(tc.err); got != tc.want {
				t.Errorf("isProjectDisappears403Extendable(%v) = %v, want %v", tc.err, got, tc.want)
			}
		})
	}
}

// TestExtendProjectDeleteRetry covers the extended retry layer (see extendProjectDeleteRetry's
// doc comment). Forcing the loop to stop after 1 attempt fails the "succeeds on a later extended
// attempt" subtest.
func TestExtendProjectDeleteRetry(t *testing.T) {
	withFastProjectDisappearsExtendedRetryTiming(t)
	initialErr := fmt.Errorf(`unexpected status 403: {"error":{"detail":"Permission denied"}}`)

	t.Run("succeeds on a later extended attempt", func(t *testing.T) {
		// This subtest checks that the loop keeps retrying, not when it gives
		// up, so it gets a window it cannot exhaust. Under the shared 10ms
		// window, a loaded machine ran out of time after two attempts.
		prevMaxWait := projectDisappearsExtendedRetryMaxWait
		projectDisappearsExtendedRetryMaxWait = time.Minute
		t.Cleanup(func() { projectDisappearsExtendedRetryMaxWait = prevMaxWait })

		const projectID = "prj_extend_succeeds"
		var requestCount atomic.Int32
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if requestCount.Add(1) < 3 {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusForbidden)
				_, _ = w.Write([]byte(`{"error":{"detail":"Permission denied"}}`))
				return
			}
			w.WriteHeader(http.StatusNoContent)
		}))
		defer server.Close()

		client := provider.NewClientWithToken(server.URL, "test-token")
		if err := extendProjectDeleteRetry(t, client, projectID, initialErr); err != nil {
			t.Fatalf("expected the extended retry to eventually succeed, got: %v", err)
		}
		if got := requestCount.Load(); got != 3 {
			t.Fatalf("expected exactly 3 requests (2 failed + 1 success), got %d", got)
		}
	})

	t.Run("exhausts the extended window and returns a non-swallowed error", func(t *testing.T) {
		const projectID = "prj_extend_exhausts"
		var requestCount atomic.Int32
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			requestCount.Add(1)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"error":{"detail":"Permission denied"}}`))
		}))
		defer server.Close()

		client := provider.NewClientWithToken(server.URL, "test-token")
		err := extendProjectDeleteRetry(t, client, projectID, initialErr)
		if err == nil {
			t.Fatal("expected the extended retry to exhaust and surface an error, got nil - a genuine permanent denial must never be silently tolerated")
		}
		if requestCount.Load() == 0 {
			t.Fatal("expected at least one extended attempt to have been made")
		}
	})

	t.Run("a clean success needs only one extended attempt", func(t *testing.T) {
		const projectID = "prj_extend_clean"
		var requestCount atomic.Int32
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			requestCount.Add(1)
			w.WriteHeader(http.StatusNoContent)
		}))
		defer server.Close()

		client := provider.NewClientWithToken(server.URL, "test-token")
		if err := extendProjectDeleteRetry(t, client, projectID, initialErr); err != nil {
			t.Fatalf("expected a clean delete, got: %v", err)
		}
		if got := requestCount.Load(); got != 1 {
			t.Fatalf("expected exactly 1 request, got %d", got)
		}
	})
}

// projectDisappearsState hand-builds the terraform.State shape testAccDeleteProjectViaAPI reads,
// mirroring helpers_checkdestroy_test.go's buildlessRegistryState. Only Primary.ID is read, so
// Attributes is empty.
func projectDisappearsState(projectID string) *terraform.State {
	return &terraform.State{
		Modules: []*terraform.ModuleState{
			{
				Path: []string{"root"},
				Resources: map[string]*terraform.ResourceState{
					"anyscale_project.test": {
						Type: "anyscale_project",
						Primary: &terraform.InstanceState{
							ID:         projectID,
							Attributes: map[string]string{},
						},
					},
				},
			},
		},
	}
}

// TestAccProjectResourceDisappearsRetryExtension is the engagement proof for
// testAccDeleteProjectViaAPI/extendProjectDeleteRetry: it drives provider.DeleteProjectWithRetry
// through its real call site to genuine exhaustion against a mock server, then confirms the
// extension picks up and succeeds - the one thing TestExtendProjectDeleteRetry's unit test can't
// prove, since it manipulates its own inputs rather than exercising the real call site (the same
// engagement-vs-logic gap the collaborator-retry bug slipped through).
//
// Runs in milliseconds: the production schedule is shortened to 1ms/4ms-cap/15ms ceiling, which
// is exactly 6 requests (sleeps of 1, 2, 4, 4, 4ms), and the mock fails all 6, so production
// provably exhausts (not just comes close), then succeeds on the 7th - the extension's first
// attempt, told apart from one more production retry by its 200ms extension-interval sleep. The
// mock must keep failing at least as many times as the shortened schedule allows, or the
// extension path is never reached. The extension is limited to a single attempt, so the 7th
// request must be it and production must have made all 6.
//
// Gated on TF_ACC only (never the real-infra flag, which is unset in CI and would silently skip
// this), named to match the acctest-resource shard's ^TestAcc[A-Za-z]+Resource selector.
func TestAccProjectResourceDisappearsRetryExtension(t *testing.T) {
	SkipIfNotAcceptanceTest(t)

	const projectID = "prj_disappears_engagement"
	// Requests the shortened schedule below makes before exhausting (elapsed 0,1,3,7,11,15ms).
	const failCount = 6
	var requestCount atomic.Int32
	var mu sync.Mutex
	var arrivals []time.Time

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		arrivals = append(arrivals, time.Now())
		mu.Unlock()
		if requestCount.Add(1) <= failCount {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"error":{"detail":"Permission denied"}}`))
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()

	t.Setenv("ANYSCALE_API_URL", server.URL)
	t.Setenv("ANYSCALE_CLI_TOKEN", "fake-token-disappears-retry-extension")

	// Serial: the setter mutates package-level vars.
	t.Cleanup(provider.SetProjectDeleteRetryScheduleForTest(time.Millisecond, 4*time.Millisecond, 15*time.Millisecond))
	withFastProjectDisappearsExtendedRetryTiming(t)
	// One extension attempt only (restored by the helper's cleanup): request 7 must be that
	// attempt, so production must itself have made all 6 requests.
	projectDisappearsExtendedRetryMaxWait = 0
	// The extension sleeps this long before its attempt; production's own gaps are 1-4ms. A
	// sleep is never shorter than asked, so the gap before request 7 is a flake-free lower bound
	// that tells the extension's attempt apart from one more production retry.
	const extensionInterval = 200 * time.Millisecond
	projectDisappearsExtendedRetryInterval = extensionInterval

	checkFn := testAccDeleteProjectViaAPI(t, "anyscale_project.test")
	if err := checkFn(projectDisappearsState(projectID)); err != nil {
		t.Fatalf("expected the real schedule to exhaust and the extension to then succeed, got: %v", err)
	}
	got := requestCount.Load()
	if got != failCount+1 {
		t.Fatalf("expected exactly %d requests (%d failed across the real schedule + extension attempts, then 1 success), got %d",
			failCount+1, failCount, got)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(arrivals) != failCount+1 {
		t.Fatalf("recorded %d arrivals, want %d", len(arrivals), failCount+1)
	}
	for i := 1; i < len(arrivals); i++ {
		gap := arrivals[i].Sub(arrivals[i-1])
		if i < failCount && gap >= extensionInterval/2 {
			t.Fatalf("gap before request %d was %s, want production-scale (far below %s)", i+1, gap, extensionInterval)
		}
		if i == failCount && gap < extensionInterval {
			t.Fatalf("request %d arrived %s after request %d, want >= %s: it was not the extension's attempt",
				i+1, gap, i, extensionInterval)
		}
	}
	if got <= failCount {
		t.Fatalf("expected more requests than the shortened production schedule makes alone (got %d) - "+
			"this would mean the extension never actually engaged", got)
	}
}
