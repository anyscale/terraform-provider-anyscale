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
	mockOrgRoleOwnerID         = "rol_zdti5dxw7jy7bsekx179sfe13b"
	mockOrgRoleCollaboratorID  = "rol_jvjurnh6uirmia57i65h915be5"
	mockOrgRoleImageReaderID   = "rol_watexuwhbi81t7wyjdxmt5ry9a"
	mockOrgRoleBaseImageDenyID = "rol_kdbnruk5t6ol7zyg3g71mvcpii"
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
	t.Parallel()
	SkipIfNotAcceptanceTest(t)
	m := newUserGroupOrgRoleMock(t)
	groupID := m.migratedGroup("tfacc-ug-role-binding")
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
	t.Parallel()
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
	t.Parallel()
	SkipIfNotAcceptanceTest(t)
	m := newUserGroupOrgRoleMock(t)
	groupID := m.migratedGroup("tfacc-ug-role-forbidden")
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
	t.Parallel()
	SkipIfNotAcceptanceTest(t)
	m := newUserGroupOrgRoleMock(t)
	groupID := m.migratedGroup("tfacc-ug-role-not-found")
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
	t.Parallel()
	SkipIfNotAcceptanceTest(t)
	m := newUserGroupOrgRoleMock(t)
	groupID := m.migratedGroup("tfacc-ug-role-not-implemented")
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
	t.Parallel()
	SkipIfNotAcceptanceTest(t)
	m := newUserGroupOrgRoleMock(t)
	groupID := m.migratedGroup("tfacc-ug-role-server-error")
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
	t.Parallel()
	SkipIfNotAcceptanceTest(t)
	m := newUserGroupOrgRoleMock(t)
	groupID := m.migratedGroup("tfacc-ug-role-owner")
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

// A converted no-base image reader holds the image reader role and the
// base-image deny; the plain image reader holds the image reader role alone.
func TestAccIAMUserGroupDataSource_MockOrganizationRoleNoBaseImageReader(t *testing.T) {
	t.Parallel()
	SkipIfNotAcceptanceTest(t)
	m := newUserGroupOrgRoleMock(t)
	groupID := m.migratedGroup("tfacc-ug-role-no-base")
	m.setLegacyPermissions(groupID, "collaborator", []string{"image_reader"})
	m.grant(groupID, mockOrgRoleCollaboratorID)
	m.grant(groupID, mockOrgRoleImageReaderID)
	m.grant(groupID, mockOrgRoleBaseImageDenyID)

	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: ProtoV6ProviderFactories,
		Steps: []resource.TestStep{{
			Config:            m.dataSourceConfig(groupID),
			ConfigStateChecks: expectOrganizationRole("collaborator", "image_reader_no_base_images"),
		}},
	})
}

func TestAccIAMUserGroupDataSource_MockOrganizationRolePlainImageReader(t *testing.T) {
	t.Parallel()
	SkipIfNotAcceptanceTest(t)
	m := newUserGroupOrgRoleMock(t)
	groupID := m.migratedGroup("tfacc-ug-role-plain-reader")
	m.setLegacyPermissions(groupID, "collaborator", []string{"image_reader_no_base_images"})
	m.grant(groupID, mockOrgRoleCollaboratorID)
	m.grant(groupID, mockOrgRoleImageReaderID)

	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: ProtoV6ProviderFactories,
		Steps: []resource.TestStep{{
			Config:            m.dataSourceConfig(groupID),
			ConfigStateChecks: expectOrganizationRole("collaborator", "image_reader"),
		}},
	})
}

// The base-image deny alone has no legacy name: ignored, so a migrated group
// holding only it reads null.
func TestAccIAMUserGroupDataSource_MockMigratedBaseImageDenyAloneIsNull(t *testing.T) {
	t.Parallel()
	SkipIfNotAcceptanceTest(t)
	m := newUserGroupOrgRoleMock(t)
	groupID := m.migratedGroup("tfacc-ug-role-deny-alone")
	m.grant(groupID, mockOrgRoleBaseImageDenyID)

	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: ProtoV6ProviderFactories,
		Steps: []resource.TestStep{{
			Config:            m.dataSourceConfig(groupID),
			ConfigStateChecks: expectNoOrganizationRole(),
		}},
	})
}

// The base-image deny beside a base role, without the image reader, is
// ignored: the group reads as the plain base role. Unlike the deny alone
// (whose result is null either way), this reaches additional_roles, so it
// pins that the deny never maps to image_reader_no_base_images by itself.
func TestAccIAMUserGroupDataSource_MockMigratedBaseImageDenyBesideBaseRoleIgnored(t *testing.T) {
	t.Parallel()
	SkipIfNotAcceptanceTest(t)
	m := newUserGroupOrgRoleMock(t)
	groupID := m.migratedGroup("tfacc-ug-role-deny-beside-base")
	m.grant(groupID, mockOrgRoleCollaboratorID)
	m.grant(groupID, mockOrgRoleBaseImageDenyID)

	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: ProtoV6ProviderFactories,
		Steps: []resource.TestStep{{
			Config:            m.dataSourceConfig(groupID),
			ConfigStateChecks: expectOrganizationRole("collaborator"),
		}},
	})
}

// Converted organization (release_state "migrated"): the bindings list is
// authoritative, and the frozen legacy value must never come back.

// migratedGroup seeds a group in a migrated organization whose frozen legacy
// organization_permissions still reads collaborator.
func (m *userGroupOrgRoleMock) migratedGroup(name string) string {
	m.ug.setReleaseState("migrated")
	groupID := m.seedGroup(name)
	m.setLegacyPermissions(groupID, "collaborator", []string{"image_reader"})
	return groupID
}

func expectNoOrganizationRole() []statecheck.StateCheck {
	return []statecheck.StateCheck{statecheck.ExpectKnownValue(orgRoleDataSourceAddr,
		tfjsonpath.New("organization_role"), knownvalue.Null())}
}

// A revoked last binding reads null, not the frozen collaborator value.
func TestAccIAMUserGroupDataSource_MockMigratedEmptyBindingsIsNull(t *testing.T) {
	t.Parallel()
	SkipIfNotAcceptanceTest(t)
	m := newUserGroupOrgRoleMock(t)
	groupID := m.migratedGroup("tfacc-ug-role-migrated-empty")

	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: ProtoV6ProviderFactories,
		Steps: []resource.TestStep{{
			Config:            m.dataSourceConfig(groupID),
			ConfigStateChecks: expectNoOrganizationRole(),
		}},
	})
}

// Bindings that map to no reported role also read null.
func TestAccIAMUserGroupDataSource_MockMigratedUnrecognizedBindingsIsNull(t *testing.T) {
	t.Parallel()
	SkipIfNotAcceptanceTest(t)
	m := newUserGroupOrgRoleMock(t)
	groupID := m.migratedGroup("tfacc-ug-role-migrated-unmapped")
	m.grant(groupID, "rol_custom0000000000000000000a")

	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: ProtoV6ProviderFactories,
		Steps: []resource.TestStep{{
			Config:            m.dataSourceConfig(groupID),
			ConfigStateChecks: expectNoOrganizationRole(),
		}},
	})
}

// A migrated organization whose bindings the caller cannot read keeps the
// legacy value. The warning is asserted in
// TestAccIAMUserGroupDataSource_MockMigratedForbiddenWarns, since
// resource.Test does not surface warnings.
func TestAccIAMUserGroupDataSource_MockMigratedForbiddenKeepsLegacy(t *testing.T) {
	t.Parallel()
	SkipIfNotAcceptanceTest(t)
	m := newUserGroupOrgRoleMock(t)
	groupID := m.migratedGroup("tfacc-ug-role-migrated-forbidden")
	m.rb.setListingStatus(http.StatusForbidden)

	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: ProtoV6ProviderFactories,
		Steps: []resource.TestStep{{
			Config:            m.dataSourceConfig(groupID),
			ConfigStateChecks: expectOrganizationRole("collaborator", "image_reader"),
		}},
	})
}

// A legacy organization with an empty bindings list keeps the legacy value:
// an empty list there is not a revocation.
func TestAccIAMUserGroupDataSource_MockLegacyEmptyBindingsKeepsLegacy(t *testing.T) {
	t.Parallel()
	SkipIfNotAcceptanceTest(t)
	m := newUserGroupOrgRoleMock(t)
	groupID := m.seedGroup("tfacc-ug-role-legacy-empty")
	m.setLegacyPermissions(groupID, "collaborator", []string{"image_reader"})

	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: ProtoV6ProviderFactories,
		Steps: []resource.TestStep{{
			Config:            m.dataSourceConfig(groupID),
			ConfigStateChecks: expectOrganizationRole("collaborator", "image_reader"),
		}},
	})
}

// A migrating organization is not yet converted: an empty list keeps the
// legacy value.
func TestAccIAMUserGroupDataSource_MockMigratingEmptyBindingsKeepsLegacy(t *testing.T) {
	t.Parallel()
	SkipIfNotAcceptanceTest(t)
	m := newUserGroupOrgRoleMock(t)
	groupID := m.seedGroup("tfacc-ug-role-migrating-empty")
	m.ug.setReleaseState("migrating")
	m.setLegacyPermissions(groupID, "collaborator", nil)

	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: ProtoV6ProviderFactories,
		Steps: []resource.TestStep{{
			Config:            m.dataSourceConfig(groupID),
			ConfigStateChecks: expectOrganizationRole("collaborator"),
		}},
	})
}

// The 403-on-migrated fallback warns that the value is the pre-conversion
// snapshot and that reading bindings needs manage-IAM. Driven through the
// terraform CLI because resource.Test does not surface warnings.
func TestAccIAMUserGroupDataSource_MockMigratedForbiddenWarns(t *testing.T) {
	t.Parallel()
	SkipIfNotAcceptanceTest(t)
	m := newUserGroupOrgRoleMock(t)
	groupID := m.migratedGroup("tfacc-ug-role-migrated-warns")
	m.rb.setListingStatus(http.StatusForbidden)

	run := cliDevWorkspace(t, m.dataSourceConfig(groupID))
	lines, out, err := run("plan", "-json")
	if err != nil {
		t.Fatalf("plan failed: %v\n%s", err, out)
	}
	snapshot := regexp.MustCompile(`(?s)pre-conversion.*manage-IAM`)
	for _, l := range lines {
		if l.Type == "diagnostic" && l.Diagnostic.Severity == "warning" &&
			snapshot.MatchString(l.Diagnostic.Detail) {
			return
		}
	}
	t.Errorf("want a warning naming the pre-conversion snapshot and manage-IAM; got %v", cliDiagnostics(lines, "warning"))
}

func hasWarning(lines []tfApplyJSONLine, text *regexp.Regexp) bool {
	for _, l := range lines {
		if l.Type == "diagnostic" && l.Diagnostic.Severity == "warning" &&
			text.MatchString(l.Diagnostic.Summary+" "+l.Diagnostic.Detail) {
			return true
		}
	}
	return false
}

// release_state fails (503) and the bindings list is 2xx empty: the legacy
// value stays and the read succeeds, with one warning that conversion status
// could not be read. Driven through the CLI: resource.Test does not surface
// warnings.
func TestAccIAMUserGroupDataSource_MockUnknownStateEmptyBindingsWarns(t *testing.T) {
	t.Parallel()
	SkipIfNotAcceptanceTest(t)
	m := newUserGroupOrgRoleMock(t)
	groupID := m.seedGroup("tfacc-ug-role-unknown-empty")
	m.setLegacyPermissions(groupID, "owner", nil)
	m.ug.setReleaseStateStatus(http.StatusServiceUnavailable)

	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: ProtoV6ProviderFactories,
		Steps: []resource.TestStep{{
			Config: m.dataSourceConfig(groupID),
			ConfigStateChecks: []statecheck.StateCheck{statecheck.ExpectKnownValue(orgRoleDataSourceAddr,
				tfjsonpath.New("organization_role").AtMapKey("base_role"), knownvalue.StringExact("owner"))},
		}},
	})

	run := cliDevWorkspace(t, m.dataSourceConfig(groupID))
	lines, out, err := run("plan", "-json")
	if err != nil {
		t.Fatalf("plan failed (the read must not fail): %v\n%s", err, out)
	}
	if !hasWarning(lines, regexp.MustCompile(`(?s)Conversion Status Could Not Be Read.*503`)) {
		t.Errorf("want a conversion-status warning with the lookup error; got %v", cliDiagnostics(lines, "warning"))
	}
}

// release_state fails but a recognized binding exists: the bindings are not
// trusted without knowing the organization is converted, so the legacy value
// stays, with the conversion-status warning.
func TestAccIAMUserGroupDataSource_MockUnknownStateRecognizedBindingIgnored(t *testing.T) {
	t.Parallel()
	SkipIfNotAcceptanceTest(t)
	m := newUserGroupOrgRoleMock(t)
	groupID := m.seedGroup("tfacc-ug-role-unknown-bound")
	m.setLegacyPermissions(groupID, "owner", nil)
	m.grant(groupID, mockOrgRoleCollaboratorID)
	m.ug.setReleaseStateStatus(http.StatusServiceUnavailable)

	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: ProtoV6ProviderFactories,
		Steps: []resource.TestStep{{
			Config:            m.dataSourceConfig(groupID),
			ConfigStateChecks: expectOrganizationRole("owner"),
		}},
	})

	run := cliDevWorkspace(t, m.dataSourceConfig(groupID))
	lines, out, err := run("plan", "-json")
	if err != nil {
		t.Fatalf("plan failed: %v\n%s", err, out)
	}
	if !hasWarning(lines, regexp.MustCompile(`Conversion Status Could Not Be Read`)) {
		t.Errorf("want a conversion-status warning; got %v", cliDiagnostics(lines, "warning"))
	}
	if n := m.rb.listingCount(); n != 0 {
		t.Errorf("bindings route called %d times with unknown release state; want 0", n)
	}
}

// legacyWithRecognizedBindings seeds a group whose bindings route would
// return recognised owner and image reader bindings that contradict its
// legacy organization_permissions, in the given release state. In a legacy
// or migrating organization those are direct Beta grants and must not
// override organization_permissions.
func (m *userGroupOrgRoleMock) legacyWithRecognizedBindings(name, state string) string {
	groupID := m.seedGroup(name)
	m.ug.setReleaseState(state)
	m.setLegacyPermissions(groupID, "collaborator", nil)
	m.grant(groupID, mockOrgRoleOwnerID)
	m.grant(groupID, mockOrgRoleImageReaderID)
	return groupID
}

func testRecognizedBindingsIgnored(t *testing.T, state string) {
	t.Helper()
	SkipIfNotAcceptanceTest(t)
	m := newUserGroupOrgRoleMock(t)
	groupID := m.legacyWithRecognizedBindings("tfacc-ug-role-"+state+"-bound", state)

	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: ProtoV6ProviderFactories,
		Steps: []resource.TestStep{{
			Config:            m.dataSourceConfig(groupID),
			ConfigStateChecks: expectOrganizationRole("collaborator"),
		}},
	})

	run := cliDevWorkspace(t, m.dataSourceConfig(groupID))
	lines, out, err := run("plan", "-json")
	if err != nil {
		t.Fatalf("plan failed: %v\n%s", err, out)
	}
	if hasWarning(lines, regexp.MustCompile(`Pre-Conversion|Conversion Status`)) {
		t.Errorf("a %s organization must not warn; got %v", state, cliDiagnostics(lines, "warning"))
	}
	if n := m.rb.listingCount(); n != 0 {
		t.Errorf("bindings route called %d times in a %s organization; want 0", n, state)
	}
}

// A legacy organization reads organization_permissions even when the
// bindings route would return recognised owner and image reader bindings.
func TestAccIAMUserGroupDataSource_MockLegacyIgnoresRecognizedBindings(t *testing.T) {
	t.Parallel()
	testRecognizedBindingsIgnored(t, "legacy")
}

// The same while migrating: nothing about permissions changes until commit.
func TestAccIAMUserGroupDataSource_MockMigratingIgnoresRecognizedBindings(t *testing.T) {
	t.Parallel()
	testRecognizedBindingsIgnored(t, "migrating")
}

// A 200 whose state is not one the provider knows is unknown, not legacy:
// the legacy value stays, with the conversion-status warning naming the value.
func TestAccIAMUserGroupDataSource_MockUnrecognizedStateEmptyBindingsWarns(t *testing.T) {
	t.Parallel()
	SkipIfNotAcceptanceTest(t)
	m := newUserGroupOrgRoleMock(t)
	groupID := m.seedGroup("tfacc-ug-role-unrecognized-state")
	m.setLegacyPermissions(groupID, "owner", nil)
	m.ug.setReleaseState("something_new")

	run := cliDevWorkspace(t, m.dataSourceConfig(groupID))
	lines, out, err := run("plan", "-json")
	if err != nil {
		t.Fatalf("plan failed (the read must not fail): %v\n%s", err, out)
	}
	if !hasWarning(lines, regexp.MustCompile(`(?s)Conversion Status Could Not Be Read.*something_new`)) {
		t.Errorf("want a conversion-status warning naming the state; got %v", cliDiagnostics(lines, "warning"))
	}
}
