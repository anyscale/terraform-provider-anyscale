package acctest

import (
	"fmt"
	"regexp"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
)

// Real-API check of the accelerator-set grammar. A backend with the per-org flag
// enable-declarative-accelerator-sets on stores `in(L4, A10G)` as `in(A10G,L4)`; one with it off
// refuses the set. Either outcome is evidence: an accepted set must plan no change in any valid
// spelling, and a refusal skips the test with the raw error in the log.

// acceleratorSetsRefusal matches only the org-flag-off refusal: HTTP 422 saying accelerator sets
// are not enabled for the organization. Terraform wraps long error lines, so the phrase may span
// line breaks. Any other error, including one that merely mentions accelerators, must fail the
// test instead of skipping it.
var acceleratorSetsRefusal = regexp.MustCompile(`(?is)HTTP\s+422.*not\s+enabled\s+for\s+this\s+organization`)

func isAcceleratorSetsRefusal(err error) bool {
	return err != nil && acceleratorSetsRefusal.MatchString(err.Error())
}

func acceleratorSetsErrorCheck(t *testing.T) func(error) error {
	return func(err error) error {
		if isAcceleratorSetsRefusal(err) {
			t.Logf("backend refused the accelerator set; raw error: %v", err)
			t.Skip("enable-declarative-accelerator-sets is off for this org")
		}
		return err
	}
}

func realAcceleratorConfig(name, cloudID, label string) string {
	return fmt.Sprintf(`
resource "anyscale_compute_config" "test" {
  name     = %q
  cloud_id = %q

  head_node = {
    instance_type = "g5.xlarge"
    required_labels = {
      "ray.io/accelerator-type" = %q
    }
    required_resources = {
      gpu = 1
    }
  }
}
`, name, cloudID, label)
}

// logStoredAcceleratorLabel GETs the stored config and logs the head node's raw label value.
func logStoredAcceleratorLabel(t *testing.T) resource.TestCheckFunc {
	return func(s *terraform.State) error {
		rs, ok := s.RootModule().Resources[resName]
		if !ok {
			return fmt.Errorf("not found: %s", resName)
		}
		var out struct {
			Result struct {
				Config struct {
					HeadNodeType      map[string]any `json:"head_node_type"`
					DeploymentConfigs []struct {
						HeadNodeType map[string]any `json:"head_node_type"`
					} `json:"deployment_configs"`
				} `json:"config"`
			} `json:"result"`
		}
		if err := registryAPIGet("/api/v2/compute_templates/"+computeConfigLookupID(rs.Primary), &out); err != nil {
			return err
		}
		head := out.Result.Config.HeadNodeType
		if head == nil && len(out.Result.Config.DeploymentConfigs) > 0 {
			head = out.Result.Config.DeploymentConfigs[0].HeadNodeType
		}
		labels, _ := head["required_labels"].(map[string]any)
		t.Logf("stored %s = %v", acceleratorLabelKey, labels[acceleratorLabelKey])
		return nil
	}
}

func TestAccComputeConfigAcceleratorSetResource_RealAPI(t *testing.T) {
	SkipIfNotAcceptanceTest(t)
	cloudID := GetComputeConfigCloudID(t)
	name := UniqueName(t, "accel-set")
	emptyPlan := resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()}}

	resource.Test(t, resource.TestCase{
		PreCheck:                 func() { PreCheck(t) },
		ProtoV6ProviderFactories: ProtoV6ProviderFactories,
		ErrorCheck:               acceleratorSetsErrorCheck(t),
		CheckDestroy:             NewAPIArchivedDestroyCheckByAttr("anyscale_compute_config", "config_id", "/api/v2/compute_templates/%s", "result.archived_at"),
		Steps: []resource.TestStep{
			{
				Config: realAcceleratorConfig(name, cloudID, "in(L4, A10G)"),
				Check:  logStoredAcceleratorLabel(t),
			},
			{
				// The reordered spelling is the stored form; it must plan no change.
				Config:           realAcceleratorConfig(name, cloudID, "in(A10G,L4)"),
				ConfigPlanChecks: emptyPlan,
			},
		},
	})
}

// A one-name set is stored as the bare name: `in(L4)` must plan no change as `L4`.
func TestAccComputeConfigAcceleratorSingleNameResource_RealAPI(t *testing.T) {
	SkipIfNotAcceptanceTest(t)
	cloudID := GetComputeConfigCloudID(t)
	name := UniqueName(t, "accel-one")
	emptyPlan := resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()}}

	resource.Test(t, resource.TestCase{
		PreCheck:                 func() { PreCheck(t) },
		ProtoV6ProviderFactories: ProtoV6ProviderFactories,
		ErrorCheck:               acceleratorSetsErrorCheck(t),
		CheckDestroy:             NewAPIArchivedDestroyCheckByAttr("anyscale_compute_config", "config_id", "/api/v2/compute_templates/%s", "result.archived_at"),
		Steps: []resource.TestStep{
			{
				Config: realAcceleratorConfig(name, cloudID, "in(L4)"),
				Check:  logStoredAcceleratorLabel(t),
			},
			{
				Config:           realAcceleratorConfig(name, cloudID, "L4"),
				ConfigPlanChecks: emptyPlan,
			},
		},
	})
}
