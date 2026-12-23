package acctest

import (
	"net/http"
	"net/http/httptest"
	"regexp"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/knownvalue"
	"github.com/hashicorp/terraform-plugin-testing/statecheck"
	"github.com/hashicorp/terraform-plugin-testing/tfjsonpath"
)

// Mock coverage for anyscale_organization.uses_role_bindings. The mock serves
// the two endpoints the data source reads: userinfo for the organization
// identity, and the release state.

const (
	mockOrgDSID             = "org_mock000000000000000000000"
	mockOrgDSName           = "Mock Org"
	mockOrgDSPublicID       = "mock-org"
	mockOrgDSDefaultCloudID = "cld_mock000000000000000000000"
	mockOrgDSWarningSummary = "Organization Conversion Status Could Not Be Read"
)

const organizationDataSourceAddr = "data.anyscale_organization.test"

type organizationDataSourceMock struct {
	*httptest.Server
}

// newOrganizationDataSourceMock serves userinfo and release_state. A zero
// releaseStatus answers 200 with releaseState; otherwise it answers with that
// status and the API error envelope.
func newOrganizationDataSourceMock(t *testing.T, releaseState string, releaseStatus int) *organizationDataSourceMock {
	t.Helper()
	m := &organizationDataSourceMock{}
	m.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v2/userinfo", "/api/v2/userinfo/":
			writeMockJSON(w, http.StatusOK, map[string]any{"result": map[string]any{
				"organizations": []map[string]any{{
					"id":                mockOrgDSID,
					"name":              mockOrgDSName,
					"public_identifier": mockOrgDSPublicID,
					"default_cloud_id":  mockOrgDSDefaultCloudID,
				}},
			}})
		case "/api/v2/iam_migration/release_state":
			if releaseStatus != 0 {
				writeMockFail(w, releaseStatus, "release state unavailable")
				return
			}
			writeMockJSON(w, http.StatusOK, map[string]any{"result": map[string]any{
				"state": releaseState, "created_on_role_bindings": false,
			}})
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			writeMockFail(w, http.StatusNotFound, "unexpected path")
		}
	}))
	t.Cleanup(m.Close)
	return m
}

func (m *organizationDataSourceMock) config(extra string) string {
	return testAccProviderBlock(m.URL) + `
data "anyscale_organization" "test" {}
` + extra
}

func expectOrgIdentity() []statecheck.StateCheck {
	return []statecheck.StateCheck{
		statecheck.ExpectKnownValue(organizationDataSourceAddr,
			tfjsonpath.New("id"), knownvalue.StringExact(mockOrgDSID)),
		statecheck.ExpectKnownValue(organizationDataSourceAddr,
			tfjsonpath.New("name"), knownvalue.StringExact(mockOrgDSName)),
		statecheck.ExpectKnownValue(organizationDataSourceAddr,
			tfjsonpath.New("public_identifier"), knownvalue.StringExact(mockOrgDSPublicID)),
		statecheck.ExpectKnownValue(organizationDataSourceAddr,
			tfjsonpath.New("default_cloud_id"), knownvalue.StringExact(mockOrgDSDefaultCloudID)),
	}
}

// Migrated reads true; legacy and migrating read false. A conversion in
// progress or stopped partway keeps reporting legacy or migrating until the
// final step, so it reads false too.
func TestAccOrganizationDataSource_MockUsesRoleBindings(t *testing.T) {
	t.Parallel()
	SkipIfNotAcceptanceTest(t)
	cases := []struct {
		name  string
		state string
		want  knownvalue.Check
	}{
		{name: "converted", state: "migrated", want: knownvalue.Bool(true)},
		{name: "not converted", state: "legacy", want: knownvalue.Bool(false)},
		{name: "migration offered", state: "migrating", want: knownvalue.Bool(false)},
		{name: "conversion in progress or stopped", state: "legacy", want: knownvalue.Bool(false)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m := newOrganizationDataSourceMock(t, tc.state, 0)
			checks := append(expectOrgIdentity(), statecheck.ExpectKnownValue(
				organizationDataSourceAddr, tfjsonpath.New("uses_role_bindings"), tc.want))
			resource.Test(t, resource.TestCase{
				ProtoV6ProviderFactories: ProtoV6ProviderFactories,
				Steps: []resource.TestStep{{
					Config:            m.config(""),
					ConfigStateChecks: checks,
				}},
			})
		})
	}
}

// An unrecognized release state reads null, keeps the organization identity,
// and warns. resource.Test does not surface warnings, so the warning is
// checked through the terraform CLI.
func TestAccOrganizationDataSource_MockUnrecognizedStateNullWarns(t *testing.T) {
	t.Parallel()
	SkipIfNotAcceptanceTest(t)
	m := newOrganizationDataSourceMock(t, "something_new", 0)
	checks := append(expectOrgIdentity(), statecheck.ExpectKnownValue(
		organizationDataSourceAddr, tfjsonpath.New("uses_role_bindings"), knownvalue.Null()))
	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: ProtoV6ProviderFactories,
		Steps: []resource.TestStep{{
			Config:            m.config(""),
			ConfigStateChecks: checks,
		}},
	})

	run := cliDevWorkspace(t, m.config(""))
	lines, out, err := run("plan", "-json")
	if err != nil {
		t.Fatalf("plan failed (the read must not fail): %v\n%s", err, out)
	}
	if !hasWarning(lines, regexp.MustCompile(`(?s)`+mockOrgDSWarningSummary+`.*something_new.*uses_role_bindings is null`)) {
		t.Errorf("want a warning naming the unrecognized state and null uses_role_bindings; got %v", cliDiagnostics(lines, "warning"))
	}
}

// A failed release-state read reads null, keeps id and name, warns, and does
// not fail the plan.
func TestAccOrganizationDataSource_MockFailedStateReadNullKeepsIdentity(t *testing.T) {
	t.Parallel()
	SkipIfNotAcceptanceTest(t)
	m := newOrganizationDataSourceMock(t, "", http.StatusInternalServerError)
	checks := append(expectOrgIdentity(), statecheck.ExpectKnownValue(
		organizationDataSourceAddr, tfjsonpath.New("uses_role_bindings"), knownvalue.Null()))
	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: ProtoV6ProviderFactories,
		Steps: []resource.TestStep{{
			Config:            m.config(""),
			ConfigStateChecks: checks,
		}},
	})

	run := cliDevWorkspace(t, m.config(""))
	lines, out, err := run("plan", "-json")
	if err != nil {
		t.Fatalf("plan failed (the read must not fail): %v\n%s", err, out)
	}
	if !hasWarning(lines, regexp.MustCompile(`(?s)`+mockOrgDSWarningSummary+`.*500.*uses_role_bindings is null`)) {
		t.Errorf("want a warning naming the failed read and null uses_role_bindings; got %v", cliDiagnostics(lines, "warning"))
	}
}

// A null uses_role_bindings fails a conditional in the plan, while a boolean
// one plans cleanly. Both configurations use the same built provider binary.
func TestAccOrganizationDataSource_MockNullFailsCondition(t *testing.T) {
	t.Parallel()
	SkipIfNotAcceptanceTest(t)
	binDir := buildProviderBinaryForCLICheck(t)
	conditionConfig := func(m *organizationDataSourceMock) string {
		return m.config(`
output "access_model" {
  value = data.anyscale_organization.test.uses_role_bindings ? (
    "role bindings"
  ) : "collaborator permissions"
}
`)
	}

	converted := newOrganizationDataSourceMock(t, "migrated", 0)
	workDir, cliConfig := writeCLIWorkspace(t, binDir, conditionConfig(converted))
	if out, err := runTerraformCLI(workDir, cliConfig, "plan", "-json"); err != nil {
		t.Fatalf("plan with a boolean uses_role_bindings failed: %v\n%s", err, out)
	}

	unknown := newOrganizationDataSourceMock(t, "something_new", 0)
	workDir, cliConfig = writeCLIWorkspace(t, binDir, conditionConfig(unknown))
	out, err := runTerraformCLI(workDir, cliConfig, "plan", "-json")
	if err == nil {
		t.Fatalf("plan with a null uses_role_bindings in a conditional succeeded; want failure:\n%s", out)
	}
	lines := parseTFJSONLines(out)
	if !hasWarning(lines, regexp.MustCompile(`(?s)`+mockOrgDSWarningSummary)) {
		t.Errorf("want the conversion-status warning alongside the failing plan; got %v", cliDiagnostics(lines, "warning"))
	}
	var errorsFound []string
	for _, l := range lines {
		if l.Type == "diagnostic" && l.Diagnostic.Severity == "error" {
			errorsFound = append(errorsFound, l.Diagnostic.Summary+": "+l.Diagnostic.Detail)
		}
	}
	conditionError := regexp.MustCompile(`(?s)condition.*null|null.*condition`)
	matched := false
	for _, e := range errorsFound {
		if conditionError.MatchString(e) {
			matched = true
		}
	}
	if !matched {
		t.Errorf("plan error does not name the null condition; got %v", errorsFound)
	}
}
