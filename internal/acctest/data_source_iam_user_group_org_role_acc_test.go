package acctest

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/knownvalue"
	"github.com/hashicorp/terraform-plugin-testing/statecheck"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
	"github.com/hashicorp/terraform-plugin-testing/tfjsonpath"
)

// Real-API coverage for anyscale_iam_user_group.organization_role in an
// organization that uses role bindings. The group is created by the test and
// holds organization-scope grants; the data source must report them, not
// the frozen legacy organization_permissions that the API returns on the
// group GET.
//
//	TF_ACC=1 ANYSCALE_TEST_ORG_MODE=converted go test ./internal/acctest/ \
//	  -run '^TestAccIAMUserGroupDataSource_ConvertedOrgRoleBindings$' -v

// The built-in organization roles the data source maps by ID (the
// organizationRoleID* constants in the provider package, which are
// unexported). The provider matches by ID because role names drift, so the
// test grants by ID too and never resolves a role by name.
const (
	testOrgRoleIDOwner         = "rol_zdti5dxw7jy7bsekx179sfe13b"
	testOrgRoleIDCollaborator  = "rol_jvjurnh6uirmia57i65h915be5"
	testOrgRoleIDImageReader   = "rol_watexuwhbi81t7wyjdxmt5ry9a"
	testOrgRoleIDBaseImageDeny = "rol_kdbnruk5t6ol7zyg3g71mvcpii"
)

// testAccLogOrgRoleIDNames is the design-time evidence for the IDs above: one
// read-only listing of the organization's assignable roles, logging the name
// (and archived state, which the listing omits by design) each ID carries.
// Names are logged, never asserted: they drift, so the match is by ID.
// (MANAGED_ROLE_NAMES in managed_user_groups.py names the image reader role
// "Deny image operation" and BASE_IMAGE_DENY_ROLE_ID "Deny base image
// operation".) It fails the test naming any ID the test grants that the
// listing lacks; the others are logged as missing.
func testAccLogOrgRoleIDNames(t *testing.T) {
	t.Helper()
	want := map[string]string{
		testOrgRoleIDOwner:         "owner",
		testOrgRoleIDCollaborator:  "collaborator",
		testOrgRoleIDImageReader:   "image_reader",
		testOrgRoleIDBaseImageDeny: "base image deny",
	}
	granted := map[string]bool{
		testOrgRoleIDCollaborator:  true,
		testOrgRoleIDImageReader:   true,
		testOrgRoleIDBaseImageDeny: true,
	}
	type role struct {
		ID         string  `json:"id"`
		Name       string  `json:"name"`
		BuiltIn    bool    `json:"built_in"`
		ArchivedAt *string `json:"archived_at"`
	}
	found := map[string]role{}
	token := ""
	for page := 0; page < 20; page++ {
		path := "/api/v2/roles/?include_built_in=true&count=50"
		if token != "" {
			path += "&paging_token=" + url.QueryEscape(token)
		}
		status, body := userGroupAPI(t, "GET", path, nil)
		if status != http.StatusOK {
			t.Fatalf("GET %s: status %d: %s", path, status, truncateBody(string(body), 200))
		}
		var resp struct {
			Results  []role `json:"results"`
			Metadata struct {
				NextPagingToken *string `json:"next_paging_token"`
			} `json:"metadata"`
		}
		if err := json.Unmarshal(body, &resp); err != nil {
			t.Fatalf("parse roles listing: %v", err)
		}
		for _, r := range resp.Results {
			found[r.ID] = r
		}
		if resp.Metadata.NextPagingToken == nil || *resp.Metadata.NextPagingToken == "" {
			break
		}
		token = *resp.Metadata.NextPagingToken
	}
	for id, label := range want {
		r, ok := found[id]
		if !ok {
			if granted[id] {
				t.Fatalf("role ID %s (%s) is not in the organization's roles listing", id, label)
			}
			t.Logf("evidence: role ID %s (%s) missing from listing", id, label)
			continue
		}
		archived := "no"
		if r.ArchivedAt != nil {
			archived = *r.ArchivedAt
		}
		t.Logf("evidence: role %s (%s) is named %q built_in=%v archived_at=%s", id, label, r.Name, r.BuiltIn, archived)
	}
}

func testAccUserGroupOrgRoleBindingsConfig(name string, noBase bool) string {
	denyGrant := ""
	dependsOn := "anyscale_iam_role_grant.collaborator, anyscale_iam_role_grant.image_reader"
	if noBase {
		denyGrant = fmt.Sprintf(`
resource "anyscale_iam_role_grant" "base_image_deny" {
  user_group_id   = anyscale_iam_user_group.test.id
  role_id         = %q
  organization_id = data.anyscale_organization.test.id
}
`, testOrgRoleIDBaseImageDeny)
		dependsOn += ", anyscale_iam_role_grant.base_image_deny"
	}
	return fmt.Sprintf(`
resource "anyscale_iam_user_group" "test" {
  name = %q
}

data "anyscale_organization" "test" {}

resource "anyscale_iam_role_grant" "collaborator" {
  user_group_id   = anyscale_iam_user_group.test.id
  role_id         = %q
  organization_id = data.anyscale_organization.test.id
}

resource "anyscale_iam_role_grant" "image_reader" {
  user_group_id   = anyscale_iam_user_group.test.id
  role_id         = %q
  organization_id = data.anyscale_organization.test.id
}

%s
data "anyscale_iam_user_group" "test" {
  id         = anyscale_iam_user_group.test.id
  depends_on = [%s]
}
`, name, testOrgRoleIDCollaborator, testOrgRoleIDImageReader, denyGrant, dependsOn)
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

// testAccLogRevokedOrgRoleEvidence logs what the data source's inputs look like
// after the revoke, to tell a propagation lag from a release state that is not
// "migrated" from an empty listing that is not a 200: release_state (status and
// state), the organization-scope principal listing the provider reads (status,
// length, leading bytes), and the data source's organization_role in state.
// Read-only; it logs no credentials.
func testAccLogRevokedOrgRoleEvidence(t *testing.T) resource.TestCheckFunc {
	return func(s *terraform.State) error {
		g := s.RootModule().Resources["anyscale_iam_user_group.test"]
		org := s.RootModule().Resources["data.anyscale_organization.test"]
		ds := s.RootModule().Resources[orgRoleDataSourceAddr]
		if g == nil || org == nil || ds == nil {
			return fmt.Errorf("evidence: group, organization or data source missing from state")
		}
		t.Logf("evidence: data source organization_role attributes in state: base_role=%q additional_roles=%q",
			ds.Primary.Attributes["organization_role.base_role"], ds.Primary.Attributes["organization_role.additional_roles.#"])
		path := fmt.Sprintf("/api/v2/role_bindings/organization/%s/principals/user_group/%s?count=50", org.Primary.Attributes["id"], g.Primary.ID)
		rs, rsBody := userGroupAPI(t, "GET", "/api/v2/iam_migration/release_state", nil)
		var state struct {
			Result struct {
				State                 string `json:"state"`
				CreatedOnRoleBindings bool   `json:"created_on_role_bindings"`
			} `json:"result"`
		}
		_ = json.Unmarshal(rsBody, &state)
		ls, lsBody := userGroupAPI(t, "GET", path, nil)
		t.Logf("evidence: release_state status=%d state=%q created_on_role_bindings=%v (body %q); listing status=%d len=%d head=%q",
			rs, state.Result.State, state.Result.CreatedOnRoleBindings, truncateBody(string(rsBody), 120), ls, len(lsBody), truncateBody(string(lsBody), 300))
		return nil
	}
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
	testAccLogOrgRoleIDNames(t)

	name := UniqueName(t, "ug-role")
	resource.Test(t, resource.TestCase{
		PreCheck:                 func() { PreCheck(t) },
		ProtoV6ProviderFactories: ProtoV6ProviderFactories,
		CheckDestroy:             testAccCheckUserGroupRoleBindingsGone(t),
		Steps: []resource.TestStep{
			{
				Config: testAccUserGroupOrgRoleBindingsConfig(name, false),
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
				// Adding the base-image deny beside the image reader role is
				// how a converted organization holds a no-base image reader.
				Config: testAccUserGroupOrgRoleBindingsConfig(name, true),
				ConfigStateChecks: []statecheck.StateCheck{
					statecheck.ExpectKnownValue(orgRoleDataSourceAddr,
						tfjsonpath.New("organization_role").AtMapKey("base_role"),
						knownvalue.StringExact("collaborator")),
					statecheck.ExpectKnownValue(orgRoleDataSourceAddr,
						tfjsonpath.New("organization_role").AtMapKey("additional_roles"),
						knownvalue.ListExact([]knownvalue.Check{knownvalue.StringExact("image_reader_no_base_images")})),
				},
			},
			{
				// Revoke every grant. The data source no longer depends on the
				// grants, so Terraform reads it during this step's plan, before
				// they are destroyed: its state here is the pre-revoke value and
				// is not checked.
				Config: testAccUserGroupOrgRoleRevokedConfig(name),
			},
			{
				// The next step's plan re-reads the data source after the
				// revoke. No grants remain, so it must read null, not the
				// frozen legacy value.
				Config: testAccUserGroupOrgRoleRevokedConfig(name),
				Check:  testAccLogRevokedOrgRoleEvidence(t),
				ConfigStateChecks: []statecheck.StateCheck{
					statecheck.ExpectKnownValue(orgRoleDataSourceAddr,
						tfjsonpath.New("organization_role"), knownvalue.Null()),
				},
			},
		},
	})
}
