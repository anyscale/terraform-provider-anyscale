package acctest

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/knownvalue"
	"github.com/hashicorp/terraform-plugin-testing/statecheck"
	"github.com/hashicorp/terraform-plugin-testing/tfjsonpath"
)

// Mock coverage for anyscale_iam_user_group.organization_role reading the
// group's organization-scope role bindings. The wire shapes follow the live
// probe recorded for a converted organization: a GET whose
// organization_permissions is stale or null beside a principal role-binding
// list that holds the real roles.
//
// The data source reads two APIs, so the mock serves both: user_groups from
// userGroupMockServer, role_bindings and roles from roleBindingMockServer.

// The platform role IDs, as the roles API returns them.
const (
	mockOrgRoleOwnerID             = "rol_zdti5dxw7jy7bsekx179sfe13b"
	mockOrgRoleCollaboratorID      = "rol_jvjurnh6uirmia57i65h915be5"
	mockOrgRoleImageReaderID       = "rol_watexuwhbi81t7wyjdxmt5ry9a"
	mockOrgRoleImageReaderNoBaseID = "rol_8jv54fbmikzb6yapuhs9usyjng"
)

// userGroupMockOrgID is the org_id the user group mock returns, which the
// data source passes to the role bindings listing.
const userGroupMockOrgID = "org_mockorg00000000000000000000"

type userGroupOrgRoleMock struct {
	*httptest.Server
	ug *userGroupMockServer
	rb *roleBindingMockServer
}

func newUserGroupOrgRoleMock(t *testing.T) *userGroupOrgRoleMock {
	t.Helper()
	ug := newUserGroupMockServer(t)
	rb := newRoleBindingMockServer(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasPrefix(r.URL.Path, "/api/v2/role_bindings"),
			strings.HasPrefix(r.URL.Path, "/api/v2/roles"):
			rb.serve(w, r)
		default:
			ug.serve(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return &userGroupOrgRoleMock{Server: srv, ug: ug, rb: rb}
}

func (m *userGroupOrgRoleMock) providerBlock() string {
	return fmt.Sprintf(`
provider "anyscale" {
  api_url = %q
  token   = "mock-token"
}
`, m.URL)
}

func (m *userGroupOrgRoleMock) dataSourceConfig(groupID string) string {
	return m.providerBlock() + fmt.Sprintf(`
data "anyscale_iam_user_group" "test" {
  id = %q
}
`, groupID)
}

// seedGroup inserts a user-managed group and returns its ID.
func (m *userGroupOrgRoleMock) seedGroup(name string) string {
	source := "user"
	return m.ug.seedGroup(name, &source)
}

// setLegacyPermissions sets the frozen legacy organization_permissions that
// GET /user_groups/{id} returns.
func (m *userGroupOrgRoleMock) setLegacyPermissions(groupID, baseRole string, additional []string) {
	m.ug.mu.Lock()
	defer m.ug.mu.Unlock()
	roles := make([]any, 0, len(additional))
	for _, role := range additional {
		roles = append(roles, role)
	}
	m.ug.groups[groupID].OrgPerms = map[string]any{
		"base_role":        baseRole,
		"additional_roles": roles,
	}
}

// grant inserts an organization-scope binding for the group.
func (m *userGroupOrgRoleMock) grant(groupID, roleID string) {
	m.rb.seedBinding("user_group", groupID, roleID, "organization", userGroupMockOrgID)
}

const orgRoleDataSourceAddr = "data.anyscale_iam_user_group.test"

func expectOrganizationRole(baseRole string, additional ...string) []statecheck.StateCheck {
	extra := make([]knownvalue.Check, 0, len(additional))
	for _, role := range additional {
		extra = append(extra, knownvalue.StringExact(role))
	}
	return []statecheck.StateCheck{
		statecheck.ExpectKnownValue(orgRoleDataSourceAddr,
			tfjsonpath.New("organization_role").AtMapKey("base_role"),
			knownvalue.StringExact(baseRole)),
		statecheck.ExpectKnownValue(orgRoleDataSourceAddr,
			tfjsonpath.New("organization_role").AtMapKey("additional_roles"),
			knownvalue.ListExact(extra)),
	}
}

// (a) A collaborator binding beneath a null legacy field gives collaborator.
func TestAccIAMUserGroupDataSource_MockOrganizationRoleFromBindings(t *testing.T) {
	SkipIfNotAcceptanceTest(t)
	m := newUserGroupOrgRoleMock(t)
	groupID := m.seedGroup("tfacc-ug-role-binding")
	m.grant(groupID, mockOrgRoleCollaboratorID)

	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: ProtoV6ProviderFactories,
		Steps: []resource.TestStep{{
			Config:            m.dataSourceConfig(groupID),
			ConfigStateChecks: expectOrganizationRole("collaborator"),
		}},
	})
}

// (b) An empty bindings list keeps the legacy organization_permissions.
func TestAccIAMUserGroupDataSource_MockOrganizationRoleLegacyWhenListEmpty(t *testing.T) {
	SkipIfNotAcceptanceTest(t)
	m := newUserGroupOrgRoleMock(t)
	groupID := m.seedGroup("tfacc-ug-role-legacy")
	m.setLegacyPermissions(groupID, "collaborator", []string{"image_reader"})

	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: ProtoV6ProviderFactories,
		Steps: []resource.TestStep{{
			Config:            m.dataSourceConfig(groupID),
			ConfigStateChecks: expectOrganizationRole("collaborator", "image_reader"),
		}},
	})
}

// (c) A 403 on the bindings list keeps the legacy organization_permissions.
func TestAccIAMUserGroupDataSource_MockOrganizationRoleLegacyOnForbidden(t *testing.T) {
	SkipIfNotAcceptanceTest(t)
	m := newUserGroupOrgRoleMock(t)
	groupID := m.seedGroup("tfacc-ug-role-forbidden")
	m.setLegacyPermissions(groupID, "collaborator", nil)
	m.rb.setListingStatus(http.StatusForbidden)

	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: ProtoV6ProviderFactories,
		Steps: []resource.TestStep{{
			Config:            m.dataSourceConfig(groupID),
			ConfigStateChecks: expectOrganizationRole("collaborator"),
		}},
	})
}

// (c2) A 404 on the bindings list keeps the legacy organization_permissions:
// the feature is off, or the route does not know the group.
func TestAccIAMUserGroupDataSource_MockOrganizationRoleLegacyOnNotFound(t *testing.T) {
	SkipIfNotAcceptanceTest(t)
	m := newUserGroupOrgRoleMock(t)
	groupID := m.seedGroup("tfacc-ug-role-not-found")
	m.setLegacyPermissions(groupID, "collaborator", nil)
	m.rb.setListingStatus(http.StatusNotFound)

	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: ProtoV6ProviderFactories,
		Steps: []resource.TestStep{{
			Config:            m.dataSourceConfig(groupID),
			ConfigStateChecks: expectOrganizationRole("collaborator"),
		}},
	})
}

// (c3) A 501 on the bindings list keeps the legacy organization_permissions:
// the role bindings feature is off on this deployment.
func TestAccIAMUserGroupDataSource_MockOrganizationRoleLegacyOnNotImplemented(t *testing.T) {
	SkipIfNotAcceptanceTest(t)
	m := newUserGroupOrgRoleMock(t)
	groupID := m.seedGroup("tfacc-ug-role-not-implemented")
	m.setLegacyPermissions(groupID, "collaborator", nil)
	m.rb.setListingStatus(http.StatusNotImplemented)

	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: ProtoV6ProviderFactories,
		Steps: []resource.TestStep{{
			Config:            m.dataSourceConfig(groupID),
			ConfigStateChecks: expectOrganizationRole("collaborator"),
		}},
	})
}

// (d) A 500 on the bindings list is an error, never a silent fallback.
func TestAccIAMUserGroupDataSource_MockOrganizationRoleErrorOnServerError(t *testing.T) {
	SkipIfNotAcceptanceTest(t)
	m := newUserGroupOrgRoleMock(t)
	groupID := m.seedGroup("tfacc-ug-role-server-error")
	m.setLegacyPermissions(groupID, "collaborator", nil)
	m.rb.setListingStatus(http.StatusInternalServerError)

	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: ProtoV6ProviderFactories,
		Steps: []resource.TestStep{{
			Config:      m.dataSourceConfig(groupID),
			ExpectError: regexp.MustCompile(`(?s)API Request Failed.*HTTP 500`),
		}},
	})
}

// (e) Owner wins over collaborator; the image reader is kept and an unmapped
// role is ignored. The contradictory legacy value proves the bindings win.
func TestAccIAMUserGroupDataSource_MockOrganizationRoleOwnerWins(t *testing.T) {
	SkipIfNotAcceptanceTest(t)
	m := newUserGroupOrgRoleMock(t)
	groupID := m.seedGroup("tfacc-ug-role-owner")
	m.setLegacyPermissions(groupID, "collaborator", []string{"image_reader_no_base_images"})
	m.grant(groupID, mockOrgRoleCollaboratorID)
	m.grant(groupID, mockOrgRoleOwnerID)
	m.grant(groupID, mockOrgRoleImageReaderID)
	m.grant(groupID, "rol_custom0000000000000000000a")

	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: ProtoV6ProviderFactories,
		Steps: []resource.TestStep{{
			Config:            m.dataSourceConfig(groupID),
			ConfigStateChecks: expectOrganizationRole("owner", "image_reader"),
		}},
	})
}
