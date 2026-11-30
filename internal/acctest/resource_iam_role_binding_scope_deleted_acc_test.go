package acctest

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
)

// Real-API coverage for the deleted-scope contract of anyscale_iam_role_grant
// and anyscale_iam_role_binding: when the project they are scoped to is
// deleted out of band, the next plan removes both from state without an
// error, and destroy is clean. Product 85705850fc5 changes the role-bindings
// routes' resource check from a 403 "You do not manage IAM" to a 404
// "<Type> with ID <id> not found." As of 2026-11-30 production still answers
// the 403, so this test exercises the 403 read-back path today and the 404
// classifier unchanged once production deploys the new shape (Gate 1 log;
// re-run after rollout).
//
//	TF_ACC=1 go test ./internal/acctest/ -run '^TestAccIAMRoleBindingScopeResources_DeletedOutOfBand$' -v

func testAccRoleScopeResourcesConfig(projectName, groupName, roleName, cloudID string) string {
	return fmt.Sprintf(`
resource "anyscale_project" "test" {
  name        = %q
  cloud_id    = %q
  description = "Deleted out of band by the scope-deleted acceptance test"
}

resource "anyscale_iam_user_group" "test" {
  name = %q
}

data "anyscale_iam_role" "test" {
  name = %q
}

resource "anyscale_iam_role_grant" "test" {
  user_group_id = anyscale_iam_user_group.test.id
  role_id       = data.anyscale_iam_role.test.id
  project_id    = anyscale_project.test.id
}

resource "anyscale_iam_role_binding" "test" {
  project_id = anyscale_project.test.id

  roles = {
    (data.anyscale_iam_role.test.id) = {
      user_group_ids = [anyscale_iam_user_group.test.id]
    }
  }
}
`, projectName, cloudID, groupName, roleName)
}

// deleteTestProjectByName finds the project by name under the fixture cloud
// and deletes it out of band, retrying the age-gated 403 a newly created
// project can answer.
func deleteTestProjectByName(t *testing.T, cloudID, projectName string) {
	t.Helper()
	params := url.Values{"parent_cloud_id": {cloudID}, "count": {"50"}}
	path := "/api/v2/projects?" + params.Encode()
	status, body := userGroupAPI(t, "GET", path, nil)
	if status != http.StatusOK {
		t.Fatalf("list projects: status %d: %s", status, truncateBody(string(body), 256))
	}
	resp := struct {
		Results []struct {
			ID   string `json:"id"`
			Name string `json:"name"`
		} `json:"results"`
	}{}
	if err := json.Unmarshal(body, &resp); err != nil {
		t.Fatalf("parse projects: %v", err)
	}
	projectID := ""
	for _, p := range resp.Results {
		if p.Name == projectName {
			projectID = p.ID
			break
		}
	}
	if projectID == "" {
		t.Fatalf("project %q was not found under cloud %s", projectName, cloudID)
	}
	for attempt := 0; ; attempt++ {
		status, body := userGroupAPI(t, "DELETE", "/api/v2/projects/"+projectID, nil)
		switch {
		case status == http.StatusNoContent, status == http.StatusOK:
			t.Logf("deleted project %s out of band after %d attempt(s)", projectID, attempt+1)
			return
		case status == http.StatusForbidden && attempt < 12:
			// A just-created project can refuse for a short, age-gated
			// window. Try again rather than failing the run.
			time.Sleep(10 * time.Second)
		default:
			t.Fatalf("delete project %s out of band: status %d: %s", projectID, status, truncateBody(string(body), 256))
		}
	}
}

// TestAccIAMRoleBindingScopeResources_DeletedOutOfBand creates a project, a
// user group, an anyscale_iam_role_grant and an anyscale_iam_role_binding on
// it, deletes the project out of band, and asserts the next plan removes the
// grant and the policy from state without an error, then destroys cleanly.
func TestAccIAMRoleBindingScopeResources_DeletedOutOfBand(t *testing.T) {
	SkipIfNotAcceptanceTest(t)
	skipUnlessTestOrgMode(t, testOrgModeConverted, "role binding writes answer 409 until the organization converts")
	PreCheck(t)
	skipIfRoleBindingsDisabled(t)

	cloudID := GetTestCloudID(t)
	roleName := firstBuiltInRoleName(t)
	projectName := UniqueName(t, "scope")
	groupName := UniqueName(t, "rb")

	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: ProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				Config: testAccRoleScopeResourcesConfig(projectName, groupName, roleName, cloudID),
			},
			{
				// Delete the project behind Terraform's back. The next
				// plan refreshes, sees the gone scope, and removes the
				// grant and the policy from state - the project comes
				// back as a create, whatever remains of this step's
				// apply recreates, and the destroy at the end is clean.
				PreConfig: func() {
					deleteTestProjectByName(t, cloudID, projectName)
				},
				Config: testAccRoleScopeResourcesConfig(projectName, groupName, roleName, cloudID),
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{
						plancheck.ExpectResourceAction("anyscale_project.test", plancheck.ResourceActionCreate),
						plancheck.ExpectResourceAction("anyscale_iam_role_grant.test", plancheck.ResourceActionCreate),
						plancheck.ExpectResourceAction("anyscale_iam_role_binding.test", plancheck.ResourceActionCreate),
					},
				},
			},
		},
	})
}
