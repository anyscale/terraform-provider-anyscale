package acctest

import (
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"testing"

	"github.com/anyscale/terraform-provider-anyscale/internal/provider"
	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
)

// TestAccServiceResource_GcsTracingWriteThrough is the real-API check of ray_gcs_external_storage_config
// and tracing_config (docs/decisions/service-gcs-tracing, Gate 2). One service, five steps:
//
//  1. ROLLOUT with a custom GCS address and tracing: state equals the configuration (the
//     backend-filled redis_certificate_path is not read back) and a GET shows both on the live
//     primary version.
//  2. The same configuration plans empty.
//  3. IN_PLACE with both attributes removed and a changed ray_serve_config: the update succeeds
//     and a GET shows the address and tracing unchanged.
//  4. ROLLOUT with both still unset: a GET shows both null (the default for a cloud with no Redis).
//  5. IN_PLACE that adds tracing is rejected at plan time (the backend refuses it too, logged in
//     the Gate 1 probe, so no apply is attempted).
//
// The address is unreachable on purpose, so the steps use short timeouts. Run it only against
// the sandbox org:
//
//	TF_ACC=1 go test ./internal/acctest -run '^TestAccServiceResource_GcsTracingWriteThrough$' -v -count=1
func TestAccServiceResource_GcsTracingWriteThrough(t *testing.T) {
	SkipIfNotAcceptanceTest(t)
	PreCheck(t)

	cloud, headInstanceType := pinnedWorkloadCloud(t)
	client, err := GetTestClient()
	if err != nil {
		t.Fatal(err)
	}
	projectID, _, err := CreateEphemeralTestProjectForCloud(t, cloud.ID)
	if err != nil {
		t.Fatalf("create project: %v", err)
	}
	cc, err := CreateEphemeralComputeConfig(t, cloud.ID, headInstanceType)
	if err != nil {
		t.Fatalf("create compute config: %v", err)
	}

	const buildID = "anyscaleray2561-slim-py312-cu129"
	const workingDir = "https://github.com/anyscale/first-service/archive/refs/heads/main.zip"
	const address = "redis.tfacc-probe.invalid:6379"
	name := UniqueName(t, "gcs-tracing")

	cfg := func(strategy, marker, attrs string) string {
		return fmt.Sprintf(`
resource "anyscale_service" "test" {
  name              = %[1]q
  project_id        = %[2]q
  build_id          = %[3]q
  compute_config_id = %[4]q
  rollout_strategy  = %[7]q
%[8]s
  timeouts {
    create = "3m"
    update = "3m"
    delete = "10m"
  }

  ray_serve_config = {
    applications = [
      {
        import_path = "main:app"
        runtime_env = {
          working_dir = %[5]q
          env_vars = {
            PROBE = %[6]q
          }
        }
      }
    ]
  }
}
`, name, projectID, buildID, cc.ConfigID, workingDir, marker, strategy, attrs)
	}
	attrs := fmt.Sprintf(`
  ray_gcs_external_storage_config = {
    address = %q
  }
  tracing_config = {
    enabled        = true
    sampling_ratio = 0.5
  }
`, address)
	addTracingOnly := `
  tracing_config = {
    enabled        = true
    sampling_ratio = 0.5
  }
`

	// live reads the primary version's two fields from the API.
	live := func(s *terraform.State) (gcs, tracing string, err error) {
		rs, ok := s.RootModule().Resources["anyscale_service.test"]
		if !ok {
			return "", "", fmt.Errorf("anyscale_service.test not in state")
		}
		return liveServiceGCSAndTracing(t, client, rs.Primary.ID)
	}
	checkLive := func(wantGCS, wantTracing func(string) bool, label string) resource.TestCheckFunc {
		return func(s *terraform.State) error {
			gcs, tracing, err := live(s)
			if err != nil {
				return err
			}
			t.Logf("%s: ray_gcs_external_storage_config=%s tracing_config=%s", label, carryRedact(gcs), carryRedact(tracing))
			if !wantGCS(gcs) {
				return fmt.Errorf("%s: live ray_gcs_external_storage_config = %s", label, carryRedact(gcs))
			}
			if !wantTracing(tracing) {
				return fmt.Errorf("%s: live tracing_config = %s", label, carryRedact(tracing))
			}
			return nil
		}
	}
	hasAddress := func(g string) bool { return strings.Contains(g, address) }
	hasTracing := func(tr string) bool {
		return strings.Contains(tr, `"sampling_ratio":0.5`) && strings.Contains(tr, `"enabled":true`)
	}
	isNull := func(v string) bool { return v == "null" }

	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: ProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				Config: cfg("ROLLOUT", "1", attrs),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("anyscale_service.test", "ray_gcs_external_storage_config.address", address),
					resource.TestCheckNoResourceAttr("anyscale_service.test", "ray_gcs_external_storage_config.redis_certificate_path"),
					resource.TestCheckNoResourceAttr("anyscale_service.test", "ray_gcs_external_storage_config.enable"),
					resource.TestCheckResourceAttr("anyscale_service.test", "tracing_config.enabled", "true"),
					resource.TestCheckResourceAttr("anyscale_service.test", "tracing_config.sampling_ratio", "0.5"),
					resource.TestCheckNoResourceAttr("anyscale_service.test", "tracing_config.exporter_import_path"),
					checkLive(hasAddress, hasTracing, "step 1 rollout"),
				),
			},
			{
				Config:           cfg("ROLLOUT", "1", attrs),
				ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()}},
			},
			{
				Config: cfg("IN_PLACE", "2", ""),
				Check:  checkLive(hasAddress, hasTracing, "step 3 in-place, attributes removed"),
			},
			{
				Config: cfg("ROLLOUT", "3", ""),
				Check:  checkLive(isNull, isNull, "step 4 rollout, attributes unset"),
			},
			{
				Config:      cfg("IN_PLACE", "4", addTracingOnly),
				ExpectError: regexp.MustCompile(`(?s)IN_PLACE.*permits changing only ray_serve_config.*tracing_config`),
			},
		},
	})
}

// liveServiceGCSAndTracing returns the primary version's ray_gcs_external_storage_config and
// tracing_config as raw JSON ("null" when null or absent).
func liveServiceGCSAndTracing(t *testing.T, client *provider.Client, serviceID string) (string, string, error) {
	t.Helper()
	status, raw := carryDo(t, client, http.MethodGet, "/api/v2/services-v2/"+serviceID, nil)
	if status != http.StatusOK {
		return "", "", fmt.Errorf("GET service: status %d", status)
	}
	var r struct {
		Result struct {
			PrimaryVersion map[string]json.RawMessage `json:"primary_version"`
		} `json:"result"`
	}
	if err := json.Unmarshal(raw, &r); err != nil {
		return "", "", err
	}
	get := func(k string) string {
		v := strings.TrimSpace(string(r.Result.PrimaryVersion[k]))
		if v == "" {
			return "null"
		}
		return v
	}
	return get("ray_gcs_external_storage_config"), get("tracing_config"), nil
}
