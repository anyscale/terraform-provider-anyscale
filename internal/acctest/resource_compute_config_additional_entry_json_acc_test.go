package acctest

// additional_resources[].flags and .advanced_instance_config are
// jsontypes.Normalized strings:
//   - the JSON is compared semantically, so a hand-formatted string equal in
//     meaning to what state holds plans no diff (ordinary Read carries the
//     prior value forward, import recovers the compact json.Marshal form);
//   - an existing plain-string state written by the previous release plans no
//     diff and no replace after upgrading, and a reformatted but equivalent
//     config likewise plans empty;
//   - malformed or non-object JSON is rejected at plan time.

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
)

func additionalEntryWithJSONConfig(serverURL, name, flagsJSON, advancedJSON string) string {
	return testAccProviderBlock(serverURL) + fmt.Sprintf(`
resource "anyscale_compute_config" "test" {
  name           = %q
  cloud_id       = "cld_mock_cc"
  cloud_resource = "resource-primary"

  head_node = {
    instance_type = "m5.large"
  }

  additional_resources = [
    {
      cloud_resource = "resource-secondary"
      head_node = {
        instance_type = "m5.large"
      }
      flags                    = %q
      advanced_instance_config = %q
    }
  ]
}
`, name, flagsJSON, advancedJSON)
}

// Gate 2: semantics-only equality for the upgrade from the latest release.
// Step 1 applies a compact plain-string config with the released provider;
// step 2 plans the same config with this build and must plan nothing (no diff,
// no replace); step 3 plans a semantically equal but differently formatted and
// key-ordered string, which must also plan nothing. On the previous code
// (plain string comparison) step 3 plans a diff.
func TestAccComputeConfigResource_AdditionalEntryJSONUpgradeFromLatestRelease(t *testing.T) {
	SkipIfNotAcceptanceTest(t)
	useReleasedProviderFromRegistry(t)
	server := newMockComputeConfigServer(t)
	name := UniqueName(t, "b1-upgrade-cc")

	compactFlags := `{"max-cpus":10,"max-gpus":2}`
	compactAdvanced := `{"DiskSize":100,"TagSpecifications":[{"ResourceType":"instance","Tags":[{"Key":"k","Value":"v"}]}]}`
	reformattedFlags := "{\n  \"max-gpus\": 2,\n  \"max-cpus\": 10\n}"
	reformattedAdvanced := `{ "TagSpecifications": [ { "Tags": [ { "Value": "v", "Key": "k" } ], "ResourceType": "instance" } ], "DiskSize": 100 }`

	compactCfg := additionalEntryWithJSONConfig(server.URL, name, compactFlags, compactAdvanced)
	reformattedCfg := additionalEntryWithJSONConfig(server.URL, name, reformattedFlags, reformattedAdvanced)

	resource.Test(t, resource.TestCase{
		Steps: []resource.TestStep{
			{
				ExternalProviders: releasedProvider(),
				Config:            compactCfg,
			},
			{
				ProtoV6ProviderFactories: ProtoV6ProviderFactories,
				Config:                   compactCfg,
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()},
				},
			},
			{
				ProtoV6ProviderFactories: ProtoV6ProviderFactories,
				Config:                   reformattedCfg,
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()},
				},
			},
		},
	})
}

// Positive control for the current build: jsonencode() output applies, and a
// second plan is empty.
func TestAccComputeConfigResource_AdditionalEntryJSONEncodedApplies_MockServer(t *testing.T) {
	t.Parallel()
	SkipIfNotAcceptanceTest(t)
	server := newMockComputeConfigServer(t)

	cfg := testAccProviderBlock(server.URL) + fmt.Sprintf(`
resource "anyscale_compute_config" "test" {
  name           = %q
  cloud_id       = "cld_mock_cc"
  cloud_resource = "resource-primary"

  head_node = {
    instance_type = "m5.large"
  }

  additional_resources = [
    {
      cloud_resource = "resource-secondary"
      head_node = {
        instance_type = "m5.large"
      }
      flags                    = jsonencode({ "max-gpus" = 2, "max-cpus" = 10 })
      advanced_instance_config = jsonencode({ DiskSize = 100 })
    }
  ]
}
`, UniqueName(t, "b1-jsonencode-cc"))

	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: ProtoV6ProviderFactories,
		Steps: []resource.TestStep{{
			Config: cfg,
			ConfigPlanChecks: resource.ConfigPlanChecks{
				PostApplyPostRefresh: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()},
			},
		}},
	})
}

// newAdditionalEntryImportRecoveryServer serves a pre-existing compute config
// with two deployment entries; the additional entry carries cluster flags and
// an advanced instance config as the API returns them (decoded objects).
func newAdditionalEntryImportRecoveryServer(t *testing.T, configID, configName, cloudID string) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	body := fmt.Sprintf(`{
		"id": %[1]q, "name": %[2]q, "version": 1,
		"created_at": "2026-01-01T00:00:00Z", "last_modified_at": "2026-01-01T00:00:00Z",
		"archived_at": null,
		"config": {
			"cloud_id": %[3]q,
			"deployment_configs": [
				{"cloud_deployment": "resource-primary", "head_node_type": {"name": "head", "instance_type": "m5.large"}},
				{
					"cloud_deployment": "resource-secondary",
					"head_node_type": {"name": "head", "instance_type": "m5.large"},
					"flags": {"max-gpus": 2, "max-cpus": 10},
					"advanced_configurations_json": {"DiskSize": 100, "TagSpecifications": [{"ResourceType": "instance", "Tags": [{"Key": "k", "Value": "v"}]}]}
				}
			]
		}
	}`, configID, configName, cloudID)
	mux.HandleFunc("/api/v2/compute_templates/"+configID, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = fmt.Fprint(w, `{"result": `+body+`}`)
	})
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	return server
}

// Import recovers additional_resources entries' flags and
// advanced_instance_config as compact json.Marshal output. A config that
// writes the same values hand-formatted must plan clean against that state.
// On the previous code (plain string comparison) the formatted config plans an
// update, which would publish a new compute config version.
func TestAccComputeConfigResource_AdditionalEntryJSONImportFormattedNoDiff_MockServer(t *testing.T) {
	t.Parallel()
	SkipIfNotAcceptanceTest(t)

	const configID = "cpt_b1_import"
	const configName = "b1-import-mock"
	const cloudID = "cld_mock_cc"

	server := newAdditionalEntryImportRecoveryServer(t, configID, configName, cloudID)
	// Hand-formatted and key-reordered relative to the recovered compact,
	// sorted JSON.
	flags := "{\n  \"max-gpus\": 2,\n  \"max-cpus\": 10\n}"
	advanced := `{ "TagSpecifications": [ { "ResourceType": "instance", "Tags": [ { "Key": "k", "Value": "v" } ] } ], "DiskSize": 100 }`
	cfg := additionalEntryWithJSONConfig(server.URL, configName, flags, advanced)

	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: ProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				ResourceName:       "anyscale_compute_config.test",
				ImportState:        true,
				ImportStateId:      configID,
				ImportStatePersist: true,
				Config:             cfg,
				ImportStateCheck: func(states []*terraform.InstanceState) error {
					if len(states) != 1 {
						return fmt.Errorf("expected 1 imported instance state, got %d", len(states))
					}
					attrs := states[0].Attributes
					if got := attrs["additional_resources.#"]; got != "1" {
						return fmt.Errorf("additional_resources.# = %q, want 1", got)
					}
					if got := attrs["additional_resources.0.flags"]; got != `{"max-cpus":10,"max-gpus":2}` {
						return fmt.Errorf("imported additional_resources.0.flags = %q, want the compact recovered JSON", got)
					}
					wantAdvanced := `{"DiskSize":100,"TagSpecifications":[{"ResourceType":"instance","Tags":[{"Key":"k","Value":"v"}]}]}`
					if got := attrs["additional_resources.0.advanced_instance_config"]; got != wantAdvanced {
						return fmt.Errorf("imported additional_resources.0.advanced_instance_config = %q, want %q", got, wantAdvanced)
					}
					return nil
				},
			},
			{
				Config:             cfg,
				PlanOnly:           true,
				ExpectNonEmptyPlan: false,
			},
		},
	})
}

// Semantically equal strings differing only in whitespace plan no diff on the
// current build even outside an upgrade.
func TestAccComputeConfigResource_AdditionalEntryJSONFormattingIgnored_MockServer(t *testing.T) {
	t.Parallel()
	SkipIfNotAcceptanceTest(t)
	server := newMockComputeConfigServer(t)
	name := UniqueName(t, "b1-format-cc")

	compact := additionalEntryWithJSONConfig(server.URL, name, `{"max-cpus":10,"max-gpus":2}`, `{"DiskSize":100}`)
	reformatted := additionalEntryWithJSONConfig(server.URL, name, "{ \"max-gpus\": 2, \"max-cpus\": 10 }", "{\n  \"DiskSize\": 100\n}")

	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: ProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{Config: compact},
			{
				Config: reformatted,
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()},
				},
			},
		},
	})
}
