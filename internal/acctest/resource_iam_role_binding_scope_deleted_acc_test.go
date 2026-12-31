package acctest

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
)

// Real-API coverage for the deleted-scope contract of anyscale_iam_role_grant
// and anyscale_iam_role_binding. The backend's resource check,
// require_resource_manage_iam_permission in role_bindings_service.py, changes
// its answer from a 403 "You do not manage IAM" to a 404 "<Type> with ID
// <id> not found." for a scope that never existed, was deleted or is another
// organization's. The converted test org answered 404 for a deleted scope on
// 2026-12-03, so each test exercises the live 404 read-back; the 403 classifier
// stays supported for the rollout's original behavior.
//
// Each test stands on its own project because the policy resource is
// authoritative over a project's bindings: declaring a grant and a policy on
// ONE project makes each revoke what the other grants. The project is created
// and deleted out of band - the config references its ID directly - so the
// only resources Terraform manages are the ones under test, and the
// end-of-test destroy runs against the gone scope instead of a project the
// test just recreated. The helper's own cleanup tolerates the project being
// gone already; the sweeper is the backstop. The delete helper also waits for
// the deleted scope to settle in the role-binding API before returning, so the
// plan that follows does not race the delete's propagation.
//
// The end-of-test destroy refreshes first, so the gone-scope Read drops the
// resource from state and Delete is never called for it: a plan-only step 2
// does not carry a live apply between the out-of-band delete and the
// destroy. Delete-on-a-gone-scope is therefore covered by the unit tests
// only (resource_iam_role_grant/_binding_scope404_test.go).
//
//	TF_ACC=1 go test ./internal/acctest/ -run 'ScopeDeletedOutOfBand' -v

// The deleted scope settles before the role-binding API forgets it: for about
// six seconds after DELETE the project, GET .../policy/generate keeps flapping
// between 200 with an empty policy and 404, while the project's own GET is
// already 404. A plan that reads the 200 answer finds a live-looking, empty
// policy and plans an update instead of the create a deleted scope must
// produce, so the out-of-band delete is not finished until policy/generate has
// answered 404 or 403 on roleBindingScopeSettlePolls consecutive polls. Each
// poll gets its own short timeout inside the longer overall deadline, so a
// single stalled request costs one poll rather than the whole wait.
const (
	roleBindingScopeSettlePolls       = 10
	roleBindingScopeSettleInterval    = 500 * time.Millisecond
	roleBindingScopeSettlePollTimeout = 5 * time.Second
	roleBindingScopeSettleTimeout     = 90 * time.Second
)

// roleBindingScopeSettleResult is what settleRoleBindingScope observed.
// Polls counts the polls that answered with a status in time; TimedOut counts
// the polls that got no answer within the per-poll timeout. Slowest is the
// longest any single poll took, including client retries, answered or not.
type roleBindingScopeSettleResult struct {
	Settled  bool
	Last     int
	Polls    int
	TimedOut int
	Slowest  time.Duration
}

// waitForRoleBindingScopeGone blocks until GET
// /api/v2/role_bindings/{scopeType}/{scopeID}/policy/generate answers 404 or
// 403 on roleBindingScopeSettlePolls consecutive polls. Any other status, and
// any poll that times out after roleBindingScopeSettlePollTimeout, resets the
// count. If that does not happen within roleBindingScopeSettleTimeout it fails
// the test with the last status, the number of timed-out polls and the slowest
// poll, rather than let the test race the propagation and fail later on a
// confusing plan. An error other than a timeout fails the test at once.
func waitForRoleBindingScopeGone(t *testing.T, scopeType, scopeID string) {
	t.Helper()
	path := fmt.Sprintf("/api/v2/role_bindings/%s/%s/policy/generate", scopeType, scopeID)
	ctx, cancel := context.WithTimeout(context.Background(), roleBindingScopeSettleTimeout)
	defer cancel()
	poll := func(ctx context.Context) (int, error) {
		status, _, err := userGroupDo(ctx, t, "GET", path, nil)
		return status, err
	}
	logf := func(format string, args ...any) {
		t.Logf("role-binding scope %s/%s: "+format, append([]any{scopeType, scopeID}, args...)...)
	}
	result, err := settleRoleBindingScope(ctx, poll, roleBindingScopeSettleInterval, roleBindingScopeSettlePollTimeout, logf)
	if err != nil {
		t.Fatalf("GET %s: %v", path, err)
	}
	if !result.Settled {
		t.Fatalf("role-binding scope %s/%s did not settle within %s: policy/generate last answered %d after %d polls (%d timed out; slowest poll %s), and %d consecutive 404 or 403 are required; the scope is deleted, but the role-binding API's answer has not settled, so a plan now would race the propagation",
			scopeType, scopeID, roleBindingScopeSettleTimeout, result.Last, result.Polls, result.TimedOut, result.Slowest.Round(time.Millisecond), roleBindingScopeSettlePolls)
	}
	t.Logf("role-binding scope %s/%s settled after %d polls", scopeType, scopeID, result.Polls)
}

// settleRoleBindingScope runs poll until it has answered 404 or 403
// roleBindingScopeSettlePolls times in a row, or ctx ends. Every poll gets
// its own context bounded by pollTimeout and ctx, so one stalled request
// cannot spend the whole deadline: a poll that times out is no answer and is
// retried, resetting the consecutive count to zero. A status that arrives
// after the poll's own timeout is no answer either, even with a nil error:
// the client ignores a body read error. ctx is checked before a poll's result
// counts, so an answer or timeout that ends after the overall deadline does
// not settle anything or count as a poll. A non-404/403 answer after settled
// polls, and a timeout after settled polls, are logged through logf, the only
// trace of flapping when a run fails. A poll error that is not a timeout is
// returned at once. It returns what it observed.
func settleRoleBindingScope(ctx context.Context, poll func(context.Context) (int, error), interval, pollTimeout time.Duration, logf func(string, ...any)) (roleBindingScopeSettleResult, error) {
	var result roleBindingScopeSettleResult
	consecutive := 0
	for {
		pollCtx, cancel := context.WithTimeout(ctx, pollTimeout)
		start := time.Now()
		status, err := poll(pollCtx)
		elapsed := time.Since(start)
		pollExpired := pollCtx.Err() != nil // read before cancel sets it
		cancel()
		if elapsed > result.Slowest {
			result.Slowest = elapsed
		}
		if ctx.Err() != nil {
			return result, nil
		}
		if err == nil && pollExpired {
			err = context.DeadlineExceeded
		}
		switch {
		// A returned DeadlineExceeded is enough without polling for pollCtx
		// expiry: net sets the socket deadline from the context, so its timeout
		// can arrive just before the context's own timer. Retrying it cannot
		// settle the wait; the overall deadline still ends it.
		case err != nil && errors.Is(err, context.DeadlineExceeded):
			if consecutive > 0 {
				logf("poll timed out after %d settled poll(s); waiting again", consecutive)
			}
			consecutive = 0
			result.TimedOut++
		case err != nil:
			return result, err
		default:
			result.Polls++
			result.Last = status
			if status == http.StatusNotFound || status == http.StatusForbidden {
				consecutive++
			} else {
				if consecutive > 0 {
					logf("answered %d after %d settled poll(s); waiting again", status, consecutive)
				}
				consecutive = 0
			}
			if consecutive >= roleBindingScopeSettlePolls {
				result.Settled = true
				return result, nil
			}
		}
		select {
		case <-ctx.Done():
			return result, nil
		case <-time.After(interval):
		}
	}
}

// deleteProjectOutOfBand deletes the project by ID, retrying the age-gated
// 403 a just-created project can answer, then waits for the deleted scope to
// settle in the role-binding API before returning.
func deleteProjectOutOfBand(t *testing.T, projectID string) {
	t.Helper()
	for attempt := 1; ; attempt++ {
		status, body := userGroupAPI(t, "DELETE", "/api/v2/projects/"+projectID, nil)
		switch {
		case status == http.StatusNoContent, status == http.StatusOK:
			t.Logf("deleted project %s out of band after %d attempt(s)", projectID, attempt)
			waitForRoleBindingScopeGone(t, "project", projectID)
			return
		case status == http.StatusForbidden && attempt < 12:
			// Same cadence as DeleteProjectWithRetry: a delete issued
			// shortly after create can 403 until the owner grant
			// propagates. Wait and try again rather than failing.
			time.Sleep(10 * time.Second)
		default:
			t.Fatalf("delete project %s out of band: status %d: %s", projectID, status, truncateBody(string(body), 256))
		}
	}
}

// TestAccIAMRoleGrantResource_ScopeDeletedOutOfBand grants a role to a fresh
// group on an out-of-band project, deletes the project behind Terraform's
// back, and expects the next plan to show only a create (the refresh dropped
// the grant from state without an error). The case destroy then runs against
// the gone scope and must succeed.
func TestAccIAMRoleGrantResource_ScopeDeletedOutOfBand(t *testing.T) {
	SkipIfNotAcceptanceTest(t)
	skipUnlessTestOrgMode(t, testOrgModeConverted, "role binding writes answer 409 until the organization converts")
	PreCheck(t)
	skipIfRoleBindingsDisabled(t)

	projectID, _, err := CreateEphemeralTestProjectForCloud(t, GetTestCloudID(t))
	if err != nil {
		t.Fatalf("create project: %v", err)
	}
	groupID := createUserGroupOutOfBand(t, UniqueName(t, "rb"))
	roleName := firstBuiltInRoleName(t)

	cfg := fmt.Sprintf(`
data "anyscale_iam_role" "test" {
  name = %q
}

resource "anyscale_iam_role_grant" "test" {
  user_group_id = %q
  role_id       = data.anyscale_iam_role.test.id
  project_id    = %q
}
`, roleName, groupID, projectID)

	resource.Test(t, resource.TestCase{
		PreCheck:                 func() { PreCheck(t) },
		ProtoV6ProviderFactories: ProtoV6ProviderFactories,
		ErrorCheck:               orgModeErrorCheck(t),
		Steps: []resource.TestStep{
			{
				Config: cfg,
			},
			{
				// Delete the project behind Terraform's back, then PLAN
				// ONLY: the refresh must drop the grant from state with
				// no error, so the plan shows a create, nothing else.
				PreConfig:          func() { deleteProjectOutOfBand(t, projectID) },
				Config:             cfg,
				PlanOnly:           true,
				ExpectNonEmptyPlan: true,
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PostApplyPostRefresh: []plancheck.PlanCheck{
						plancheck.ExpectResourceAction("anyscale_iam_role_grant.test", plancheck.ResourceActionCreate),
					},
				},
			},
		},
	})
}

// TestAccIAMRoleBindingResource_ScopeDeletedOutOfBand declares a policy on an
// out-of-band project - naming the caller's own owner binding, which the
// policy otherwise revokes, plus a group binding on a different role -
// deletes the project behind Terraform's back, and expects the next plan to
// show only a create. The case destroy then runs against the gone scope and
// must succeed.
func TestAccIAMRoleBindingResource_ScopeDeletedOutOfBand(t *testing.T) {
	SkipIfNotAcceptanceTest(t)
	skipUnlessTestOrgMode(t, testOrgModeConverted, "role binding writes answer 409 until the organization converts")
	PreCheck(t)
	skipIfRoleBindingsDisabled(t)

	projectID, _, err := CreateEphemeralTestProjectForCloud(t, GetTestCloudID(t))
	if err != nil {
		t.Fatalf("create project: %v", err)
	}
	groupID := createUserGroupOutOfBand(t, UniqueName(t, "rbp"))
	callerID := realCallerUserID(t)

	// The project's creator holds a direct owner binding on it; the policy
	// must name it, so the test reads which role that is.
	ownerRole := ""
	for _, r := range realPolicy(t, "project", projectID).Roles {
		for _, p := range r.Principals {
			if p.PrincipalType == "user" && p.PrincipalID == callerID {
				ownerRole = r.RoleID
			}
		}
	}
	if ownerRole == "" {
		t.Fatalf("the caller %s holds no direct binding on the project it created, %s", callerID, projectID)
	}
	groupRole := realOtherBuiltInRole(t, ownerRole)

	cfg := fmt.Sprintf(`
resource "anyscale_iam_role_binding" "test" {
  project_id = %q
  roles = {
    %q = {
      user_ids = [%q]
    }
    %q = {
      user_group_ids = [%q]
    }
  }
}
`, projectID, ownerRole, callerID, groupRole, groupID)

	resource.Test(t, resource.TestCase{
		PreCheck:                 func() { PreCheck(t) },
		ProtoV6ProviderFactories: ProtoV6ProviderFactories,
		ErrorCheck:               orgModeErrorCheck(t),
		Steps: []resource.TestStep{
			{
				Config: cfg,
			},
			{
				// Delete the project behind Terraform's back, then PLAN
				// ONLY: the refresh must drop the policy from state with
				// no error, so the plan shows a create, nothing else.
				PreConfig:          func() { deleteProjectOutOfBand(t, projectID) },
				Config:             cfg,
				PlanOnly:           true,
				ExpectNonEmptyPlan: true,
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PostApplyPostRefresh: []plancheck.PlanCheck{
						plancheck.ExpectResourceAction("anyscale_iam_role_binding.test", plancheck.ResourceActionCreate),
					},
				},
			},
		},
	})
}

// A stalled poll is retried rather than spending the whole settle deadline,
// a poll that never answers must not outlast the deadline, and a success that
// arrives after it must not count. Each subtest runs on synctest's fake clock,
// so no assertion depends on machine speed.
func TestRoleBindingScopeSettleIsBoundedByDeadline(t *testing.T) {
	t.Run("one stalled poll is retried and does not count", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			n := 0
			result, err := settleRoleBindingScope(ctx, func(ctx context.Context) (int, error) {
				n++
				if n == 1 {
					<-ctx.Done() // a request that would run for 60s+
					return 0, ctx.Err()
				}
				return http.StatusNotFound, nil
			}, time.Millisecond, 10*time.Millisecond, t.Logf)
			if err != nil {
				t.Fatalf("settle: %v", err)
			}
			if !result.Settled || result.Polls != roleBindingScopeSettlePolls || result.TimedOut != 1 {
				t.Errorf("settled=%v polls=%d timedOut=%d, want true, %d, 1", result.Settled, result.Polls, result.TimedOut, roleBindingScopeSettlePolls)
			}
		})
	})
	t.Run("a stall in the middle of a settled streak restarts the count", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			n := 0
			var logged []string
			result, err := settleRoleBindingScope(ctx, func(ctx context.Context) (int, error) {
				n++
				if n == 6 {
					<-ctx.Done() // the sixth poll stalls after five settled answers
					return 0, ctx.Err()
				}
				return http.StatusNotFound, nil
			}, time.Millisecond, 10*time.Millisecond, func(format string, args ...any) {
				logged = append(logged, fmt.Sprintf(format, args...))
			})
			if err != nil {
				t.Fatalf("settle: %v", err)
			}
			if !result.Settled || result.Polls != 5+roleBindingScopeSettlePolls || result.TimedOut != 1 {
				t.Errorf("settled=%v polls=%d timedOut=%d, want true, %d, 1", result.Settled, result.Polls, result.TimedOut, 5+roleBindingScopeSettlePolls)
			}
			if len(logged) != 1 || !strings.Contains(logged[0], "poll timed out after 5 settled poll(s); waiting again") {
				t.Errorf("logged %q, want one timeout line", logged)
			}
		})
	})
	t.Run("a late status after its own timeout does not count", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			n := 0
			result, err := settleRoleBindingScope(ctx, func(ctx context.Context) (int, error) {
				n++
				if n == roleBindingScopeSettlePolls {
					<-ctx.Done() // the tenth 404 arrives only after its poll times out
				}
				return http.StatusNotFound, nil
			}, time.Millisecond, 10*time.Millisecond, t.Logf)
			if err != nil {
				t.Fatalf("settle: %v", err)
			}
			if !result.Settled || result.Polls != 9+roleBindingScopeSettlePolls || result.TimedOut != 1 {
				t.Errorf("settled=%v polls=%d timedOut=%d, want true, %d, 1: the late 404 settled the streak", result.Settled, result.Polls, result.TimedOut, 9+roleBindingScopeSettlePolls)
			}
		})
	})
	t.Run("every poll stalling ends at the overall deadline", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			const deadline = 200 * time.Millisecond
			ctx, cancel := context.WithTimeout(context.Background(), deadline)
			defer cancel()
			start := time.Now()
			result, err := settleRoleBindingScope(ctx, func(ctx context.Context) (int, error) {
				<-ctx.Done() // every request would run for 60s+
				return 0, ctx.Err()
			}, time.Millisecond, 20*time.Millisecond, t.Logf)
			if err != nil {
				t.Fatalf("settle: %v", err)
			}
			if result.Settled || result.Polls != 0 || result.TimedOut == 0 {
				t.Errorf("settled=%v polls=%d timedOut=%d, want false, 0, and at least one timeout", result.Settled, result.Polls, result.TimedOut)
			}
			if took := time.Since(start); took != deadline {
				t.Errorf("returned after %s, want exactly the %s deadline", took, deadline)
			}
		})
	})
	t.Run("final success after the deadline is rejected", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			n := 0
			result, err := settleRoleBindingScope(ctx, func(context.Context) (int, error) {
				n++
				if n == roleBindingScopeSettlePolls {
					cancel() // the deadline passes while the tenth poll is in flight
				}
				return http.StatusNotFound, nil
			}, time.Millisecond, time.Second, t.Logf)
			if err != nil {
				t.Fatalf("settle: %v", err)
			}
			if result.Settled {
				t.Error("the tenth success arrived after the deadline and was accepted")
			}
		})
	})
	t.Run("settles on consecutive 404s", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			result, err := settleRoleBindingScope(context.Background(), func(context.Context) (int, error) { return http.StatusNotFound, nil }, time.Millisecond, time.Second, t.Logf)
			if err != nil {
				t.Fatalf("settle: %v", err)
			}
			if !result.Settled || result.Polls != roleBindingScopeSettlePolls || result.TimedOut != 0 {
				t.Errorf("settled=%v polls=%d timedOut=%d", result.Settled, result.Polls, result.TimedOut)
			}
		})
	})
	t.Run("flapping is logged and resets the count", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			answers := []int{404, 404, 200}
			n := 0
			var logged []string
			result, err := settleRoleBindingScope(context.Background(), func(context.Context) (int, error) {
				n++
				if n <= len(answers) {
					return answers[n-1], nil
				}
				return http.StatusNotFound, nil
			}, time.Millisecond, time.Second, func(format string, args ...any) { logged = append(logged, fmt.Sprintf(format, args...)) })
			if err != nil {
				t.Fatalf("settle: %v", err)
			}
			if !result.Settled || result.Polls != len(answers)+roleBindingScopeSettlePolls {
				t.Errorf("settled=%v polls=%d, want a full run of %d after the flap", result.Settled, result.Polls, roleBindingScopeSettlePolls)
			}
			if len(logged) != 1 || !strings.Contains(logged[0], "answered 200 after 2 settled poll(s); waiting again") {
				t.Errorf("logged %q, want one flap line", logged)
			}
		})
	})
	t.Run("a non-timeout error is returned at once", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			boom := errors.New("connection reset")
			calls := 0
			result, err := settleRoleBindingScope(context.Background(), func(context.Context) (int, error) {
				calls++
				return 0, boom
			}, time.Millisecond, time.Second, t.Logf)
			if !errors.Is(err, boom) || result.Settled {
				t.Errorf("err=%v settled=%v, want %v and false", err, result.Settled, boom)
			}
			if calls != 1 {
				t.Errorf("poll called %d times, want 1", calls)
			}
		})
	})
}
