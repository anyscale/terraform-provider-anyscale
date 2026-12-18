package acctest

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/knownvalue"
	"github.com/hashicorp/terraform-plugin-testing/statecheck"
	"github.com/hashicorp/terraform-plugin-testing/tfjsonpath"
)

// Gate 2 for named-profile authentication (the resolver in
// internal/provider/profile.go). These drive a real `resource.Test` rather than
// the resolver's unit tests, because the framework and Terraform Core decide
// when a provider configuration is validated and configured. The names carry
// the `DataSource` suffix the CI shard regex matches, so they run in the
// acctest-data shard.
//
// Every test here isolates HOME and the ANYSCALE_* environment: CI sets
// ANYSCALE_CLI_TOKEN for the real-API tests, and a developer's own
// ~/.anyscale/config.yaml must never decide these outcomes.

// isolateProfileTestEnv clears the environment profile resolution reads and
// points HOME at an empty temp directory.
func isolateProfileTestEnv(t *testing.T) string {
	t.Helper()
	for _, entry := range os.Environ() {
		name, _, _ := strings.Cut(entry, "=")
		if name == "ANYSCALE_CLI_TOKEN" || name == "ANYSCALE_PROFILE" || strings.HasPrefix(name, "ANYSCALE_TOKEN__") {
			t.Setenv(name, "")
		}
	}
	for _, name := range []string{
		"ANYSCALE_CLI_TOKEN", "ANYSCALE_PROFILE",
		"ANYSCALE_HOST", "ANYSCALE_API_URL", "ANYSCALE_API_HOST",
	} {
		t.Setenv(name, "")
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	// The tests write decoy credential/profile files into this temp HOME; opt
	// in to the test-binary guard so they can exercise file resolution.
	t.Setenv("ANYSCALE_TEST_REAL_CREDENTIALS", "1")
	return home
}

// writeProfileTestFile writes content at relPath under dir, the way the CLI
// writes a private file.
func writeProfileTestFile(t *testing.T, dir, relPath, content string) {
	t.Helper()
	path := filepath.Join(dir, relPath)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

// profileUserMockServer serves the two endpoints data.anyscale_user reads, and
// fails the test if any request carries a token other than wantToken.
func profileUserMockServer(t *testing.T, wantToken string) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Authorization"); got != "Bearer "+wantToken {
			t.Errorf("%s %s: Authorization = %q, want the profile's token", r.Method, r.URL.Path, got)
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v2/userinfo":
			fmt.Fprint(w, `{"result": {
				"id": "usr_profile000000000000001",
				"email": "profile@example.com",
				"name": "Profile User",
				"username": "profile-user",
				"organization_permission_level": "collaborator",
				"organization_ids": ["org_profile000000000000001"],
				"organizations": [{
					"id": "org_profile000000000000001",
					"name": "Profile Org",
					"public_identifier": "profile-org"
				}]
			}}`)
		case "/api/v2/clouds":
			fmt.Fprint(w, `{"results": [], "metadata": {}}`)
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(server.Close)
	return server
}

// A profile and `token` are two identities; the pair is refused at plan time
// rather than resolved silently.
func TestAccProviderProfileDataSource_TokenWithProfileConflict(t *testing.T) {
	isolateProfileTestEnv(t)

	config := `
provider "anyscale" {
  token   = "fake-token"
  profile = "prod"
}

data "anyscale_user" "test" {}
`
	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: ProtoV6ProviderFactories,
		Steps: []resource.TestStep{{
			Config:      config,
			ExpectError: regexp.MustCompile(`(?s)Conflicting Anyscale Credentials.*not both`),
		}},
	})
}

// Selecting a profile the profile file does not define is an error at plan
// time, never a fallback to another token source.
func TestAccProviderProfileDataSource_UndefinedProfile(t *testing.T) {
	home := isolateProfileTestEnv(t)
	writeProfileTestFile(t, home, ".anyscale/config.yaml", "profiles:\n  prod:\n    environment: aws-production\n")

	config := `
provider "anyscale" {
  profile = "staging"
}

data "anyscale_user" "test" {}
`
	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: ProtoV6ProviderFactories,
		Steps: []resource.TestStep{{
			Config:      config,
			ExpectError: regexp.MustCompile(`(?s)Invalid Anyscale Profile.*does not define it`),
		}},
	})
}

// A profile value that is not known until apply is an error, not a silent
// fallback to another token source. Terraform Core passes the unknown value
// through to the provider at plan time, so this proves the provider's own
// diagnostic, not Core's.
func TestAccProviderProfileDataSource_UnknownProfileAtPlanTime(t *testing.T) {
	home := isolateProfileTestEnv(t)
	// A profile that would resolve cleanly, so a fallback would be invisible
	// without the diagnostic. Its host is a mock, so nothing leaves this test.
	server := profileUserMockServer(t, "fake-profile-token")
	writeProfileTestFile(t, home, ".anyscale/config.yaml", "profiles:\n  mock:\n    environment: mock-local\n")
	writeProfileTestFile(t, home, ".anyscale/tokens/mock.json",
		fmt.Sprintf(`{"cli_token": %q, "host": %q}`, "fake-profile-token", server.URL))

	config := `
resource "terraform_data" "selected" {
  input = "mock"
}

provider "anyscale" {
  profile = terraform_data.selected.output
}

data "anyscale_user" "test" {}
`
	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: ProtoV6ProviderFactories,
		Steps: []resource.TestStep{{
			Config:      config,
			ExpectError: regexp.MustCompile(`(?s)Unknown Anyscale Profile.*not known until apply`),
		}},
	})
}

// With only ANYSCALE_PROFILE set, the provider takes both the token and the
// host from the profile and configures against that host.
func TestAccProviderProfileDataSource_EnvProfileConfiguresAndReadsUser(t *testing.T) {
	home := isolateProfileTestEnv(t)
	const profileToken = "fake-profile-token"
	server := profileUserMockServer(t, profileToken)

	writeProfileTestFile(t, home, ".anyscale/config.yaml", "profiles:\n  mock:\n    environment: mock-local\n")
	writeProfileTestFile(t, home, ".anyscale/tokens/mock.json",
		fmt.Sprintf(`{"cli_token": %q, "host": %q}`, profileToken, server.URL))
	t.Setenv("ANYSCALE_PROFILE", "mock")

	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: ProtoV6ProviderFactories,
		Steps: []resource.TestStep{{
			// No provider block: the profile alone supplies the credentials.
			Config: `data "anyscale_user" "test" {}`,
			ConfigStateChecks: []statecheck.StateCheck{
				statecheck.ExpectKnownValue("data.anyscale_user.test", tfjsonpath.New("id"),
					knownvalue.StringExact("usr_profile000000000000001")),
				statecheck.ExpectKnownValue("data.anyscale_user.test", tfjsonpath.New("email"),
					knownvalue.StringExact("profile@example.com")),
			},
		}},
	})
}
