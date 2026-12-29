// Upgrade tests: apply a configuration with the last released provider, then plan it with the
// build under test and expect no changes. They catch state-shape and schema regressions across
// releases (a renamed attribute, a changed default, a plan modifier that stops absorbing a
// value the released version stored) that a single-version test cannot see.
//
// The released provider takes api_url and token in its provider block, so it runs against the
// same httptest mocks as the current build; nothing here touches the real API. The released
// version comes from the Terraform Registry, so these tests need network access to
// registry.terraform.io.
//
// What they catch: plan-visible regressions, such as a changed default, a new RequiresReplace,
// or a plan modifier that stops absorbing a value the released version stored. What they do not
// catch: a computed-only attribute renamed or dropped, because Terraform discards state
// attributes the schema no longer has and plans no change. upgradeSteps closes that gap for the
// attributes each test names (the ID and the key computed attributes): statecheck.CompareValue
// with compare.ValuesSame requires each to read the same after the upgrade as before it.
// The lists are hand-picked: a new computed attribute that matters must be added to that
// resource's upgradeSteps list, or the comparison does not cover it.
//
// Step 1 uses ExternalProviders and step 2 ProtoV6ProviderFactories because a test step takes
// one or the other. The PreApply check on step 2 is the point of the test: it plans the old
// state against the new schema before anything is applied.
package acctest

import (
	"crypto/sha256"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/compare"
	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/statecheck"
	"github.com/hashicorp/terraform-plugin-testing/tfjsonpath"
)

// latestReleasedProviderVersion is the provider release the *_UpgradeFromLatestRelease tests start
// from. It is bumped by hand after each release, once the Registry's versions list serves the new
// version (see "Bump the upgrade tests' starting version" in RELEASING.md), so the tests always
// cover the upgrade users actually perform. The system cluster upgrade tests are pinned separately
// (systemClusterPreTerminateOnDestroyVersion).
const latestReleasedProviderVersion = "0.52.0"

// prewarmedMirrorEnv names a packed Terraform filesystem mirror the CI pre-warm step filled
// with the released providers and the registry's SHA256SUMS for each. When set, the tests
// install from that mirror without any network access; when unset they fetch from the
// Registry as before.
const prewarmedMirrorEnv = "ANYSCALE_TEST_RELEASED_PROVIDER_MIRROR"

// useReleasedProviderFromRegistry makes ExternalProviders install the released provider from the
// Registry for the calling test. A dev_overrides block in the developer's Terraform CLI config
// (~/.terraformrc) would otherwise substitute the local build for the released one, so step 1
// would run the build under test and the test would pass whatever version it names; implied
// filesystem mirrors could likewise supply a cached copy. An explicit CLI config with only
// direct installation rules both out. When prewarmedMirrorEnv names a mirror the workflow just
// filled from the Registry, the config is a filesystem mirror limited to that directory
// instead: init needs no network, so a GitHub download blip cannot fail the test, and a version
// missing from the mirror fails closed rather than silently falling back to a download. In that
// mode every zip is re-hashed against the SHA256SUMS prewarm recorded before the config is
// written, so the bytes the test installs are the bytes verified when the mirror was populated.
// Tests using it must not run in parallel (t.Setenv).
func useReleasedProviderFromRegistry(t *testing.T) {
	t.Helper()
	installation := "provider_installation {\n  direct {}\n}\n"
	if dir := os.Getenv(prewarmedMirrorEnv); dir != "" {
		verifyPrewarmedMirror(t, dir)
		installation = fmt.Sprintf(`provider_installation {
  filesystem_mirror {
    path    = %q
    include = ["registry.terraform.io/anyscale/anyscale"]
  }
}
`, dir)
		t.Logf("released provider installed from pre-warmed mirror %s (zips match SHA256SUMS)", dir)
	}
	cfg := filepath.Join(t.TempDir(), "terraform.rc")
	if err := os.WriteFile(cfg, []byte(installation), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TF_CLI_CONFIG_FILE", cfg)
	// An inherited plugin cache would be honored and populated by the test run.
	t.Setenv("TF_PLUGIN_CACHE_DIR", "")
}

// verifyPrewarmedMirror checks every entry in the mirror against the SHA256SUMS-<version> files
// stored beside them: every packed zip must be listed for its version and hash to that listed
// value, a zip with no sums file fails, and any other entry (an unpacked provider directory, a
// file that is not mirror metadata) fails too. The mirror lives in runner.temp for one job and
// is never cached or shared across runs; the check is what makes anything swapped into or added
// to the mirror after pre-warm fail the test instead of being installed.
func verifyPrewarmedMirror(t *testing.T, dir string) {
	t.Helper()
	providerDir := filepath.Join(dir, "registry.terraform.io", "anyscale", "anyscale")
	entries, err := os.ReadDir(providerDir)
	if err != nil {
		t.Fatalf("reading pre-warmed provider mirror %s: %v", providerDir, err)
	}
	if len(entries) == 0 {
		t.Fatalf("pre-warmed provider mirror %s is empty", providerDir)
	}
	for _, entry := range entries {
		name := entry.Name()
		switch {
		case name == "index.json" || strings.HasSuffix(name, ".json"):
			if entry.IsDir() {
				t.Fatalf("unexpected directory %s in pre-warmed mirror %s", name, providerDir)
			}
		case strings.HasPrefix(name, "terraform-provider-anyscale_") && strings.HasSuffix(name, ".zip"):
			if entry.IsDir() {
				t.Fatalf("unexpected directory %s in pre-warmed mirror %s", name, providerDir)
			}
			verifyPrewarmedZip(t, dir, name)
		default:
			t.Fatalf("unexpected entry %s in pre-warmed mirror %s; only packed zips verified by SHA256SUMS may be installed", name, providerDir)
		}
	}
}

// verifyPrewarmedZip checks one packed zip against the SHA256SUMS file for its version.
func verifyPrewarmedZip(t *testing.T, mirrorDir, zipName string) {
	t.Helper()
	parts := strings.Split(strings.TrimSuffix(strings.TrimPrefix(zipName, "terraform-provider-anyscale_"), ".zip"), "_")
	if len(parts) != 3 {
		t.Fatalf("unexpected zip name in pre-warmed mirror: %s", zipName)
	}
	version := parts[0]
	sumsPath := filepath.Join(mirrorDir, "SHA256SUMS-"+version)
	sums, err := os.ReadFile(sumsPath)
	if err != nil {
		t.Fatalf("pre-warmed %s has no readable %s: %v", zipName, sumsPath, err)
	}
	want := ""
	for _, line := range strings.Split(string(sums), "\n") {
		fields := strings.Fields(line)
		if len(fields) == 2 && fields[1] == zipName {
			want = fields[0]
			break
		}
	}
	if want == "" {
		t.Fatalf("%s does not list %s", sumsPath, zipName)
	}
	zipPath := filepath.Join(mirrorDir, "registry.terraform.io", "anyscale", "anyscale", zipName)
	f, err := os.Open(zipPath)
	if err != nil {
		t.Fatalf("opening pre-warmed %s: %v", zipPath, err)
	}
	h := sha256.New()
	_, copyErr := io.Copy(h, f)
	closeErr := f.Close()
	if copyErr != nil {
		t.Fatalf("hashing pre-warmed %s: %v", zipPath, copyErr)
	}
	if closeErr != nil {
		t.Fatalf("closing pre-warmed %s: %v", zipPath, closeErr)
	}
	if got := fmt.Sprintf("%x", h.Sum(nil)); got != want {
		t.Fatalf("pre-warmed %s sha256 %s does not match %s (%s)", zipName, got, sumsPath, want)
	}
}

// releasedProvider is the last released provider, installed from the Registry.
func releasedProvider() map[string]resource.ExternalProvider {
	return releasedProviderAt(latestReleasedProviderVersion)
}

// releasedProviderAt is a specific released provider, installed from the Registry. Use it for a
// test that must start from a release with a particular schema, rather than the newest one.
func releasedProviderAt(version string) map[string]resource.ExternalProvider {
	return map[string]resource.ExternalProvider{
		"anyscale": {
			Source:            "anyscale/anyscale",
			VersionConstraint: version,
		},
	}
}

// upgradeSteps returns the two steps every upgrade test shares: apply cfg with the released
// provider, then plan the same cfg with the current build and require an empty plan. Each of
// attrs, on the resource at addr, must also hold the same value after the upgrade as the
// released provider stored: a computed attribute the build renames, drops or recomputes
// differently changes no plan, so only the comparison sees it. A null attribute must stay null.
func upgradeSteps(cfg, addr string, attrs ...string) []resource.TestStep {
	var before, after []statecheck.StateCheck
	for _, attr := range attrs {
		comparer := statecheck.CompareValue(compare.ValuesSame())
		before = append(before, comparer.AddStateValue(addr, tfjsonpath.New(attr)))
		after = append(after, comparer.AddStateValue(addr, tfjsonpath.New(attr)))
	}
	return []resource.TestStep{
		{
			ExternalProviders: releasedProvider(),
			Config:            cfg,
			ConfigStateChecks: before,
		},
		{
			ProtoV6ProviderFactories: ProtoV6ProviderFactories,
			Config:                   cfg,
			ConfigPlanChecks: resource.ConfigPlanChecks{
				PreApply: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()},
			},
			ConfigStateChecks: after,
		},
	}
}

func TestAccProjectResource_UpgradeFromLatestRelease(t *testing.T) {
	SkipIfNotAcceptanceTest(t)
	useReleasedProviderFromRegistry(t)
	server := newMockProjectServer(t)
	cfg := testAccProviderBlock(server.URL) + fmt.Sprintf(`
resource "anyscale_project" "test" {
  name        = %q
  cloud_id    = "cld_mock_upgrade"
  description = "upgrade test"
}
`, UniqueName(t, "upgrade-project"))

	resource.Test(t, resource.TestCase{Steps: upgradeSteps(cfg, "anyscale_project.test", "id", "created_at", "creator_id", "directory_name", "is_default", "last_used_cloud_id")})
}

func TestAccComputeConfigResource_UpgradeFromLatestRelease(t *testing.T) {
	SkipIfNotAcceptanceTest(t)
	useReleasedProviderFromRegistry(t)
	server := newMockComputeConfigServer(t)
	cfg := testAccProviderBlock(server.URL) + fmt.Sprintf(`
resource "anyscale_compute_config" "test" {
  name     = %q
  cloud_id = "cld_mock_cc"

  head_node = {
    instance_type = "m5.large"
  }

  worker_nodes = [
    {
      instance_type = "m5.xlarge"
      min_nodes     = 0
      max_nodes     = 1
      market_type   = "ON_DEMAND"
      resources = {
        CPU = 2
      }
    }
  ]
}
`, UniqueName(t, "upgrade-cc"))

	resource.Test(t, resource.TestCase{Steps: upgradeSteps(cfg, "anyscale_compute_config.test", "id", "config_id", "created_at", "name_version", "version")})
}

func TestAccServiceResource_UpgradeFromLatestRelease(t *testing.T) {
	SkipIfNotAcceptanceTest(t)
	useReleasedProviderFromRegistry(t)
	m := newPkgMockBackend(t)
	m.services = &pkgMockService{}
	cfg := testAccProviderBlock(m.server.URL) + `
resource "anyscale_service" "test" {
  name              = "pkg-svc"
  project_id        = "prj_pkg"
  build_id          = "bld_pkg"
  compute_config_id = "cpt_pkg"
  rollout_strategy  = "IN_PLACE"
  ray_serve_config = {
    applications = [
      {
        import_path = "app:app"
      }
    ]
  }
}
`
	resource.Test(t, resource.TestCase{Steps: upgradeSteps(cfg, "anyscale_service.test", "id", "cloud_id", "created_at", "creator_id", "hostname", "base_url", "current_state", "goal_state")})
}

func TestAccCloudResource_UpgradeFromLatestRelease(t *testing.T) {
	SkipIfNotAcceptanceTest(t)
	useReleasedProviderFromRegistry(t)
	server, _ := newMockCloudCreateTimeServer(t)
	cfg := testAccProviderBlock(server.URL) + `
resource "anyscale_cloud" "test" {
  name                    = "createtime-mock"
  cloud_provider          = "AWS"
  compute_stack           = "VM"
  region                  = "us-east-2"
  aggregated_logs_enabled = true

  aws_config {
    vpc_id = "vpc-realct123"
    subnet_ids_to_az = {
      "subnet-realct1" = "us-east-2a"
      "subnet-realct2" = "us-east-2b"
    }
    security_group_ids        = ["sg-realct1"]
    controlplane_iam_role_arn = "arn:aws:iam::123456789012:role/real-crossaccount"
    dataplane_iam_role_arn    = "arn:aws:iam::123456789012:role/real-cluster-node"
    external_id               = "org_real-external-id-ct"
  }

  object_storage {
    bucket_name = "real-ct-bucket"
  }
}
`
	resource.Test(t, resource.TestCase{Steps: upgradeSteps(cfg, "anyscale_cloud.test", "id", "cloud_resource_id", "is_empty_cloud")})
}

// TestAccCloudResource_UpgradeFromLatestReleaseUnsetExternalID is the shape users
// are in: the released provider sends no aws_config.external_id when unset. The
// config leaves the MemoryDB name out so the mock accepts that create; after the
// upgrade the first in-place change must send the cloud ID.
func TestAccCloudResource_UpgradeFromLatestReleaseUnsetExternalID(t *testing.T) {
	SkipIfNotAcceptanceTest(t)
	useReleasedProviderFromRegistry(t)

	const cloudID = "cld_extid_upgrade"
	server, mock := newAWSExternalIDMock(t, cloudID, "extid-upgrade")
	config := func(securityGroup string) string {
		return testAccProviderBlock(server.URL) + fmt.Sprintf(`
resource "anyscale_cloud" "test" {
  name           = "extid-upgrade"
  cloud_provider = "AWS"
  compute_stack  = "VM"
  region         = "us-west-2"

  aws_config {
    vpc_id = "vpc-1"
    subnet_ids_to_az = {
      "subnet-a" = "us-west-2a"
      "subnet-b" = "us-west-2b"
    }
    security_group_ids        = [%q]
    controlplane_iam_role_arn = "arn:aws:iam::123456789012:role/cp"
    dataplane_iam_role_arn    = "arn:aws:iam::123456789012:role/dp"
  }

  object_storage {
    bucket_name = "b"
  }
}
`, securityGroup)
	}

	steps := upgradeSteps(config("sg-1"), "anyscale_cloud.test", "id", "cloud_resource_id", "is_empty_cloud")
	steps = append(steps, resource.TestStep{
		ProtoV6ProviderFactories: ProtoV6ProviderFactories,
		Config:                   config("sg-2"),
		Check: resource.ComposeAggregateTestCheckFunc(
			resource.TestCheckResourceAttr("anyscale_cloud.test", "aws_config.security_group_ids.0", "sg-2"),
			checkAWSExternalIDUnset("anyscale_cloud.test"),
		),
	})
	resource.Test(t, resource.TestCase{Steps: steps})

	updates := mock.updateBodiesSnapshot()
	if len(updates) != 1 {
		t.Fatalf("resources PUT calls = %d, want 1", len(updates))
	}
	if ext, present := awsConfigExternalID(updates[0]); !present || ext != cloudID {
		t.Errorf("resources PUT after upgrade aws_config.external_id = %q (present=%v), want %q", ext, present, cloudID)
	}
}

func TestAccIAMOrganizationInvitationResource_UpgradeFromLatestRelease(t *testing.T) {
	SkipIfNotAcceptanceTest(t)
	useReleasedProviderFromRegistry(t)
	server, _ := newMockInvitationServer(t, false)
	cfg := testAccProviderBlock(server.URL) + fmt.Sprintf(`
resource "anyscale_iam_organization_invitation" "test" {
  email = %q
}
`, UniqueName(t, "upgrade-invitation")+"@example.com")

	resource.Test(t, resource.TestCase{Steps: upgradeSteps(cfg, "anyscale_iam_organization_invitation.test",
		"id", "email", "organization_id", "created_at", "expires_at", "accepted_at", "status")})
}
