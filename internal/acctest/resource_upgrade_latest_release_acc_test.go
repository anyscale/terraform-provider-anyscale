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
// attributes the schema no longer has and plans no change. Follow-up: statecheck.CompareValue
// between step 1 and step 2 on the computed attributes that matter.
//
// Step 1 uses ExternalProviders and step 2 ProtoV6ProviderFactories because a test step takes
// one or the other. The PreApply check on step 2 is the point of the test: it plans the old
// state against the new schema before anything is applied.
package acctest

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
)

// latestReleasedProviderVersion is the provider release the upgrade tests start from. It is
// bumped by hand, as a step of the release checklist, when a release ships, so the tests always
// cover the upgrade users actually perform.
const latestReleasedProviderVersion = "0.43.6"

// useReleasedProviderFromRegistry makes ExternalProviders install the released provider from the
// Registry for the calling test. A dev_overrides block in the developer's Terraform CLI config
// (~/.terraformrc) would otherwise substitute the local build for the released one, so step 1
// would run the build under test and the test would pass whatever version it names; implied
// filesystem mirrors could likewise supply a cached copy. An explicit CLI config with only
// direct installation rules both out. Tests using it must not run in parallel (t.Setenv).
func useReleasedProviderFromRegistry(t *testing.T) {
	t.Helper()
	cfg := filepath.Join(t.TempDir(), "terraform.rc")
	if err := os.WriteFile(cfg, []byte("provider_installation {\n  direct {}\n}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TF_CLI_CONFIG_FILE", cfg)
	// An inherited plugin cache would be honored and populated by the test run.
	t.Setenv("TF_PLUGIN_CACHE_DIR", "")
}

// releasedProvider is the last released provider, installed from the Registry.
func releasedProvider() map[string]resource.ExternalProvider {
	return map[string]resource.ExternalProvider{
		"anyscale": {
			Source:            "anyscale/anyscale",
			VersionConstraint: latestReleasedProviderVersion,
		},
	}
}

// upgradeSteps returns the two steps every upgrade test shares: apply cfg with the released
// provider, then plan the same cfg with the current build and require an empty plan.
func upgradeSteps(cfg string) []resource.TestStep {
	return []resource.TestStep{
		{
			ExternalProviders: releasedProvider(),
			Config:            cfg,
		},
		{
			ProtoV6ProviderFactories: ProtoV6ProviderFactories,
			Config:                   cfg,
			ConfigPlanChecks: resource.ConfigPlanChecks{
				PreApply: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()},
			},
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

	resource.Test(t, resource.TestCase{Steps: upgradeSteps(cfg)})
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

	resource.Test(t, resource.TestCase{Steps: upgradeSteps(cfg)})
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
	resource.Test(t, resource.TestCase{Steps: upgradeSteps(cfg)})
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
	resource.Test(t, resource.TestCase{Steps: upgradeSteps(cfg)})
}
