package acctest

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
)

// A converted organization reports a collaborator read with NO base role, an
// empty additional_roles list, and permission_level "collaborator" for every
// member, owners included (format_organization_members in
// organizations_formatter.py). These tests pin what the provider does with that
// shape: keep the roles it last recorded rather than planning invented ones, and
// report base_role as null rather than "".
//
// The fixtures return that exact shape (mockOrgUserRoleServer's converted mode),
// not a hand-waved approximation: base_role genuinely absent, additional_roles
// genuinely [], permission_level genuinely the constant.

// pmChangeLines is every plan line reporting a change or drift. An empty plan
// has none of either.
func pmChangeLines(lines []tfApplyJSONLine) []string {
	var out []string
	for _, l := range lines {
		if l.Type == "planned_change" || l.Type == "resource_drift" {
			out = append(out, l.Type)
		}
	}
	return out
}

// pmStateValues returns the state attributes `terraform show -json` reports for
// one resource address.
func pmStateValues(t *testing.T, run func(args ...string) ([]tfApplyJSONLine, string, error), addr string) map[string]any {
	t.Helper()
	_, raw, err := run("show", "-json")
	if err != nil {
		t.Fatalf("terraform show -json: %v\n%s", err, raw)
	}
	var shown struct {
		Values struct {
			RootModule struct {
				Resources []struct {
					Address string         `json:"address"`
					Values  map[string]any `json:"values"`
				} `json:"resources"`
			} `json:"root_module"`
		} `json:"values"`
	}
	if err := json.Unmarshal([]byte(raw), &shown); err != nil {
		t.Fatalf("parse terraform show -json: %v\n%s", err, raw)
	}
	for _, r := range shown.Values.RootModule.Resources {
		if r.Address == addr {
			return r.Values
		}
	}
	t.Fatalf("no state for %s in terraform show -json; raw:\n%s", addr, raw)
	return nil
}

// TestAccOrganizationUserRoleResource_ConvertedOrganizationKeepsRecordedRoles
// is the resource half of the fix. A member's role is applied against the legacy
// shape, then the organization converts under it: the next plan must be EMPTY
// (state kept), must warn naming the member and the kept role, and must not call
// any write. Removing the resource from state was the rejected alternative - the
// plan after it would create the resource again and hit the converted 409.
//
// Driven through the terraform CLI rather than resource.Test because
// resource.Test's reattach path drops warning diagnostics entirely, and the
// warning is half of what this proves.
func TestAccOrganizationUserRoleResource_ConvertedOrganizationKeepsRecordedRoles(t *testing.T) {
	t.Parallel()
	SkipIfNotAcceptanceTest(t)

	httpServer, mock := newMockOrgUserRoleServer(t)
	mock.setBackend("owner", []string{"image_reader"})
	const addr = "anyscale_organization_user_role.mock"

	config := testAccProviderBlock(httpServer.URL) + fmt.Sprintf(`
resource "anyscale_organization_user_role" "mock" {
  email      = %[1]q
  base_role  = "owner"
  deny_roles = ["image_reader"]
}
`, mock.email)

	run := cliDevWorkspace(t, config)
	pmRunOK(t, run, "apply", "-auto-approve", "-json")

	// The conversion. Every collaborator read now reports no base role.
	mock.setConverted(true)

	lines := pmRunOK(t, run, "plan", "-json")
	pmExpectWarning(t, lines, "Organization Uses Role Bindings",
		"reported no base_role for "+mock.email,
		`kept the base_role ("owner") and deny_roles`,
		"anyscale_iam_role_grant",
		"Organization access mode")
	if changes := pmChangeLines(lines); len(changes) != 0 {
		t.Errorf("plan against a converted organization reported %v, want an empty plan: state must keep the roles Terraform last recorded", changes)
	}

	// The refresh a plan performs is what writes the kept values back to state, so
	// assert state directly rather than inferring it from the empty plan.
	_, out, err := run("apply", "-refresh-only", "-auto-approve", "-json")
	if err != nil {
		t.Fatalf("terraform apply -refresh-only: %v\n%s", err, out)
	}
	values := pmStateValues(t, run, addr)
	if got := values["base_role"]; got != "owner" {
		t.Errorf("state base_role = %v, want \"owner\": the converted-org read must not overwrite it", got)
	}
	denyRoles, _ := values["deny_roles"].([]any)
	if len(denyRoles) != 1 || denyRoles[0] != "image_reader" {
		t.Errorf("state deny_roles = %v, want [image_reader]: the converted-org read reports a hardcoded empty additional_roles and must not treat it as real drift", denyRoles)
	}

	// Destroy in a converted organization changes nothing and must still succeed:
	// the role write is refused, so the resource leaves state with a warning. This
	// also pins WHAT it sends: the mock answers a 422 for an empty base_role, which
	// is what state held before this fix, so a regression fails here instead of
	// reaching the converted-organization warning.
	lines = pmRunOK(t, run, "destroy", "-auto-approve", "-json")
	pmExpectWarning(t, lines, "Organization Uses Role Bindings",
		"deny roles could not be cleared and were left in place",
		"The resource was removed from Terraform state")
	_, listed, err := run("state", "list")
	if err != nil {
		t.Fatalf("terraform state list after destroy: %v\n%s", err, listed)
	}
	if strings.Contains(listed, addr) {
		t.Errorf("%s still in state after destroy:\n%s", addr, listed)
	}
}

// TestAccIAMOrganizationUserDataSource_ConvertedOrganizationRoleShape covers
// the singular data source: the same member reads with a real base_role in an
// unconverted organization, and with base_role NULL (not "") once the
// organization converts. Legacy first, so the test proves the contrast rather
// than only the converted half.
func TestAccIAMOrganizationUserDataSource_ConvertedOrganizationRoleShape(t *testing.T) {
	t.Parallel()
	SkipIfNotAcceptanceTest(t)

	httpServer, mock := newMockOrgUserRoleServer(t)
	mock.setBackend("owner", []string{"image_reader"})
	const addr = "data.anyscale_iam_organization_user.mock"

	config := testAccProviderBlock(httpServer.URL) + fmt.Sprintf(`
data "anyscale_iam_organization_user" "mock" {
  email = %[1]q
}
`, mock.email)

	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: ProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				Config: config,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr(addr, "base_role", "owner"),
					resource.TestCheckResourceAttr(addr, "permission_level", "owner"),
					resource.TestCheckResourceAttr(addr, "additional_roles.#", "1"),
				),
			},
			{
				PreConfig: func() { mock.setConverted(true) },
				Config:    config,
				Check: resource.ComposeAggregateTestCheckFunc(
					// Null, not "": the attribute must be absent from state entirely.
					resource.TestCheckNoResourceAttr(addr, "base_role"),
					resource.TestCheckResourceAttr(addr, "permission_level", "collaborator"),
					resource.TestCheckResourceAttr(addr, "additional_roles.#", "0"),
				),
			},
		},
	})
}

// TestAccIAMOrganizationUsersDataSource_ConvertedOrganizationRoleShape is the
// plural data source's half of the same contract: base_role is null per user,
// permission_level is the constant "collaborator", additional_roles is empty.
func TestAccIAMOrganizationUsersDataSource_ConvertedOrganizationRoleShape(t *testing.T) {
	t.Parallel()
	SkipIfNotAcceptanceTest(t)

	httpServer, mock := newMockOrgUserRoleServer(t)
	mock.setBackend("owner", []string{"image_reader"})
	const addr = "data.anyscale_iam_organization_users.mock"

	config := testAccProviderBlock(httpServer.URL) + `
data "anyscale_iam_organization_users" "mock" {}
`

	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: ProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				Config: config,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr(addr, "users.#", "1"),
					resource.TestCheckResourceAttr(addr, "users.0.base_role", "owner"),
					resource.TestCheckResourceAttr(addr, "users.0.permission_level", "owner"),
				),
			},
			{
				PreConfig: func() { mock.setConverted(true) },
				Config:    config,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr(addr, "users.#", "1"),
					resource.TestCheckNoResourceAttr(addr, "users.0.base_role"),
					resource.TestCheckResourceAttr(addr, "users.0.permission_level", "collaborator"),
					resource.TestCheckResourceAttr(addr, "users.0.additional_roles.#", "0"),
				),
			},
		},
	})
}

// TestAccOrganizationUserRoleResource_ConversionDuringCreateLeavesKnownState
// pins the race a cross-review found: the write succeeds against the legacy
// store, and the read back that follows sees a converted organization.
//
// A create with deny_roles omitted has it UNKNOWN in the plan (Optional+Computed,
// no prior value), and the converted read reports neither field. Keeping prior
// state there leaves an unknown in the applied state, which Core rejects outright
// ("provider returned unknown value after apply"). The pair the write applied has
// to be used instead.
func TestAccOrganizationUserRoleResource_ConversionDuringCreateLeavesKnownState(t *testing.T) {
	t.Parallel()
	SkipIfNotAcceptanceTest(t)

	httpServer, mock := newMockOrgUserRoleServer(t)
	mock.setBackend("collaborator", []string{})
	mock.setConvertOnWrite(true)
	const addr = "anyscale_organization_user_role.mock"

	config := testAccProviderBlock(httpServer.URL) + fmt.Sprintf(`
resource "anyscale_organization_user_role" "mock" {
  email     = %[1]q
  base_role = "owner"
}
`, mock.email)

	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: ProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				Config: config,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr(addr, "base_role", "owner"),
					// The roles write sent the member's current deny roles back
					// unchanged (none), so that is what this apply leaves.
					resource.TestCheckResourceAttr(addr, "deny_roles.#", "0"),
				),
			},
		},
	})
}
