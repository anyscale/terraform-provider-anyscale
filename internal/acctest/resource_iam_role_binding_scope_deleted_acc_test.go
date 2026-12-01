package acctest

import (
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
)

// Real-API coverage for the deleted-scope contract of anyscale_iam_role_grant
// and anyscale_iam_role_binding. The backend's resource check,
// require_resource_manage_iam_permission in role_bindings_service.py, changes
// its answer from a 403 "You do not manage IAM" to a 404 "<Type> with ID
// <id> not found." for a scope that never existed, was deleted or is another
// organization's; as of 2026-11-30 production still answers the 403 (Gate 1
// probe, converted test org), so each test exercises the live 403 read-back
// today and the 404 classifier unchanged once production deploys - re-run
// after rollout.
//
// Each test stands on its own project because the policy resource is
// authoritative over a project's bindings: declaring a grant and a policy on
// ONE project makes each revoke what the other grants. The project is created
// and deleted out of band - the config references its ID directly - so the
// only resources Terraform manages are the ones under test, and the
// end-of-test destroy runs against the gone scope instead of a project the
// test just recreated. The helper's own cleanup tolerates the project being
// gone already; the sweeper is the backstop.
//
// The end-of-test destroy refreshes first, so the gone-scope Read drops the
// resource from state and Delete is never called for it: a plan-only step 2
// does not carry a live apply between the out-of-band delete and the
// destroy. Delete-on-a-gone-scope is therefore covered by the unit tests
// only (resource_iam_role_grant/_binding_scope404_test.go).
//
//	TF_ACC=1 go test ./internal/acctest/ -run 'ScopeDeletedOutOfBand' -v

// deleteProjectOutOfBand deletes the project by ID, retrying the age-gated
// 403 a just-created project can answer.
func deleteProjectOutOfBand(t *testing.T, projectID string) {
	t.Helper()
	for attempt := 1; ; attempt++ {
		status, body := userGroupAPI(t, "DELETE", "/api/v2/projects/"+projectID, nil)
		switch {
		case status == http.StatusNoContent, status == http.StatusOK:
			t.Logf("deleted project %s out of band after %d attempt(s)", projectID, attempt)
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
