package acctest

// Real-API evidence for "import an existing config, edit it, apply": the apply publishes a new
// version of the same lineage. Both versions of the fixture are created out of band. The first
// test imports the latest version and asserts the edit publishes the next one. The second imports
// an older version while a newer one exists and only logs which version results; it asserts
// nothing about that outcome.

import (
	"fmt"
	"strconv"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
)

const importEditRes = "anyscale_compute_config.test"

func importEditConfig(name, cloudID, instanceType string, crossZone bool) string {
	return fmt.Sprintf(`
resource "anyscale_compute_config" "test" {
  name                      = %[1]q
  cloud_id                  = %[2]q
  enable_cross_zone_scaling = %[4]t

  head_node = {
    instance_type = %[3]q
  }
}
`, name, cloudID, instanceType, crossZone)
}

// logPublishedVersion logs the applied config's version, config_id and the stored head instance
// type (a direct GET), and fails when wantVersion is set and differs.
func logPublishedVersion(t *testing.T, label, wantName string, wantVersion int64) resource.TestCheckFunc {
	return func(s *terraform.State) error {
		rs, ok := s.RootModule().Resources[importEditRes]
		if !ok {
			return fmt.Errorf("not found: %s", importEditRes)
		}
		got, err := strconv.ParseInt(rs.Primary.Attributes["version"], 10, 64)
		if err != nil {
			return fmt.Errorf("version %q: %w", rs.Primary.Attributes["version"], err)
		}
		var out struct {
			Result struct {
				Name    string `json:"name"`
				Version int64  `json:"version"`
				Config  struct {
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
		t.Logf("%s: applied version = %d, stored name = %q, stored version = %d, stored head instance_type = %v",
			label, got, out.Result.Name, out.Result.Version, head["instance_type"])
		if rs.Primary.Attributes["name"] != wantName || out.Result.Name != wantName {
			return fmt.Errorf("name = %q (stored %q), want the same lineage %q", rs.Primary.Attributes["name"], out.Result.Name, wantName)
		}
		if wantVersion != 0 && got != wantVersion {
			return fmt.Errorf("version = %d, want %d", got, wantVersion)
		}
		return nil
	}
}

func mintTwoVersions(t *testing.T, cloudID string) (v1, v2 EphemeralComputeConfig) {
	t.Helper()
	v1, err := CreateEphemeralComputeConfig(t, cloudID, "m5.large")
	if err != nil {
		t.Fatalf("failed to create out-of-band v1: %v", err)
	}
	v2, err = UpdateEphemeralComputeConfig(t, cloudID, v1.Name, "m5.xlarge")
	if err != nil {
		t.Fatalf("failed to mint out-of-band v2: %v", err)
	}
	t.Logf("fixture: %s v%d (%s) then v%d (%s)", v1.Name, v1.Version, "m5.large", v2.Version, "m5.xlarge")
	return v1, v2
}

func TestAccComputeConfigImportLatestEditResource_RealAPI(t *testing.T) {
	SkipIfNotAcceptanceTest(t)
	PreCheck(t)
	cloudID := GetComputeConfigCloudID(t)
	_, v2 := mintTwoVersions(t, cloudID)

	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: ProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				ResourceName:       importEditRes,
				ImportState:        true,
				ImportStateId:      v2.ConfigID,
				ImportStatePersist: true,
				Config:             importEditConfig(v2.Name, cloudID, "m5.xlarge", false),
			},
			{
				// Edit the imported latest version and apply.
				Config: importEditConfig(v2.Name, cloudID, "m5.xlarge", true),
				Check:  logPublishedVersion(t, "import latest, edit, apply", v2.Name, v2.Version+1),
			},
		},
	})
}

func TestAccComputeConfigImportNonLatestEditResource_RealAPI(t *testing.T) {
	SkipIfNotAcceptanceTest(t)
	PreCheck(t)
	cloudID := GetComputeConfigCloudID(t)
	v1, v2 := mintTwoVersions(t, cloudID)

	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: ProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				ResourceName:       importEditRes,
				ImportState:        true,
				ImportStateId:      v1.ConfigID,
				ImportStatePersist: true,
				Config:             importEditConfig(v1.Name, cloudID, "m5.large", false),
			},
			{
				// Edit the imported OLDER version and apply. Evidence only: which version
				// results (latest+1 or imported+1) and which values it stores.
				Config: importEditConfig(v1.Name, cloudID, "m5.large", true),
				Check: logPublishedVersion(t,
					fmt.Sprintf("import v%d (latest is v%d), edit, apply", v1.Version, v2.Version), v1.Name, 0),
			},
		},
	})
}
