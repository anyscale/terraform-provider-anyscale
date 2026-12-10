package acctest

import (
	"encoding/json"
	"fmt"
	"net/http"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/knownvalue"
	"github.com/hashicorp/terraform-plugin-testing/statecheck"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
	"github.com/hashicorp/terraform-plugin-testing/tfjsonpath"
)

// Real-API coverage for anyscale_iam_user_group.organization_role in an
// organization that uses role bindings. The group is created by the test and
// holds two organization-scope grants; the data source must report them, not
// the frozen legacy organization_permissions that the API returns on the
// group GET.
//
//	TF_ACC=1 ANYSCALE_TEST_ORG_MODE=converted go test ./internal/acctest/ \
//	  -run '^TestAccIAMUserGroupDataSource_ConvertedOrgRoleBindings$' -v

func testAccUserGroupOrgRoleBindingsConfig(name string) string {
	return fmt.Sprintf(`
resource "anyscale_iam_user_group" "test" {
  name = %q
}

data "anyscale_organization" "test" {}

data "anyscale_iam_role" "collaborator" {
  name = "Organization collaborator"
}

data "anyscale_iam_role" "image_reader" {
  name = "Image reader"
}

resource "anyscale_iam_role_grant" "collaborator" {
  user_group_id   = anyscale_iam_user_group.test.id
  role_id         = data.anyscale_iam_role.collaborator.id
  organization_id = data.anyscale_organization.test.id
}

resource "anyscale_iam_role_grant" "image_reader" {
  user_group_id   = anyscale_iam_user_group.test.id
  role_id         = data.anyscale_iam_role.image_reader.id
  organization_id = data.anyscale_organization.test.id
}

data "anyscale_iam_user_group" "test" {
  id         = anyscale_iam_user_group.test.id
  depends_on = [anyscale_iam_role_grant.collaborator, anyscale_iam_role_grant.image_reader]
}
`, name)
}

// testAccUserGroupOrgRoleRevokedConfig is the same group after both grants are
// revoked: no role bindings remain, so the data source must report none
// rather than the frozen pre-conversion value.
func testAccUserGroupOrgRoleRevokedConfig(name string) string {
	return fmt.Sprintf(`
resource "anyscale_iam_user_group" "test" {
  name = %q
}

data "anyscale_organization" "test" {}

data "anyscale_iam_user_group" "test" {
  id = anyscale_iam_user_group.test.id
}
`, name)
}

// testAccCheckUserGroupRoleBindingsGone verifies the group is deleted and owns
// no organization role bindings: the group delete retires its bindings, so
// nothing may be left over.
func testAccCheckUserGroupRoleBindingsGone(t *testing.T) resource.TestCheckFunc {
	return func(s *terraform.State) error {
		g, ok := s.RootModule().Resources["anyscale_iam_user_group.test"]
		if !ok {
			return nil
		}
		groupID := g.Primary.ID
		org, ok := s.RootModule().Resources["data.anyscale_organization.test"]
		if !ok {
			return fmt.Errorf("data.anyscale_organization.test not in state")
		}
		orgID := org.Primary.Attributes["id"]

		if status, body := userGroupAPI(t, "GET", "/api/v2/user_groups/"+groupID, nil); status != http.StatusNotFound {
			return fmt.Errorf("user group %s still reads after destroy (status %d): %s", groupID, status, truncateBody(string(body), 200))
		}

		path := fmt.Sprintf("/api/v2/role_bindings/organization/%s/principals/user_group/%s?count=50", orgID, groupID)
		status, body := userGroupAPI(t, "GET", path, nil)
		if status != http.StatusOK {
			return fmt.Errorf("list organization bindings after destroy: status %d: %s", status, truncateBody(string(body), 200))
		}
		var resp struct {
			Results []struct {
				ID string `json:"id"`
			} `json:"results"`
		}
		if err := json.Unmarshal(body, &resp); err != nil {
			return fmt.Errorf("parse organization bindings: %w", err)
		}
		if len(resp.Results) != 0 {
			return fmt.Errorf("user group %s still holds %d organization role binding(s) after destroy", groupID, len(resp.Results))
		}
		return nil
	}
}

func TestAccIAMUserGroupDataSource_ConvertedOrgRoleBindings(t *testing.T) {
	SkipIfNotAcceptanceTest(t)
	skipUnlessTestOrgMode(t, testOrgModeConverted, "role binding writes answer 409 until the organization converts")
	PreCheck(t)
	skipIfRoleBindingsDisabled(t)

	name := UniqueName(t, "ug-role")
	resource.Test(t, resource.TestCase{
		PreCheck:                 func() { PreCheck(t) },
		ProtoV6ProviderFactories: ProtoV6ProviderFactories,
		CheckDestroy:             testAccCheckUserGroupRoleBindingsGone(t),
		Steps: []resource.TestStep{
			{
				Config: testAccUserGroupOrgRoleBindingsConfig(name),
				ConfigStateChecks: []statecheck.StateCheck{
					statecheck.ExpectKnownValue(orgRoleDataSourceAddr,
						tfjsonpath.New("organization_role").AtMapKey("base_role"),
						knownvalue.StringExact("collaborator")),
					statecheck.ExpectKnownValue(orgRoleDataSourceAddr,
						tfjsonpath.New("organization_role").AtMapKey("additional_roles"),
						knownvalue.ListExact([]knownvalue.Check{knownvalue.StringExact("image_reader")})),
				},
			},
			{
				// Revoking every grant must read null, not the frozen legacy value.
				Config: testAccUserGroupOrgRoleRevokedConfig(name),
				ConfigStateChecks: []statecheck.StateCheck{
					statecheck.ExpectKnownValue(orgRoleDataSourceAddr,
						tfjsonpath.New("organization_role"), knownvalue.Null()),
				},
			},
		},
	})
}
