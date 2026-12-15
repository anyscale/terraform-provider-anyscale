package acctest

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/anyscale/terraform-provider-anyscale/internal/provider"
	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
)

// TestAccServiceResource_GcsTracingWriteThroughRealAPIResource is the real-API check of ray_gcs_external_storage_config
// and tracing_config (docs/decisions/service-gcs-tracing, Gate 2). It needs no Redis and no
// unhealthy service: the service is RUNNING at every step. One service, five steps:
//
//  1. ROLLOUT with tracing {enabled, sampling_ratio 0.5} and gcs {enable = true}, no address.
//     A GET shows the stored tracing exactly as sent and the stored gcs null (the no-Redis shape
//     from the Gate 1 probe), so the test fails loudly if the cloud ever has Redis. State equals
//     the configuration.
//  2. The same configuration plans empty.
//  3. IN_PLACE with both attributes removed and a changed ray_serve_config: applies, and a GET still
//     shows tracing 0.5.
//  4. ROLLOUT with both still unset: a GET shows tracing null.
//  5. IN_PLACE adding tracing is rejected.
//
// Step 5 matches the provider's own plan-time error title, which the backend's 400 never carries,
// so it fails if the plan-time guard is removed. The apply is never sent.
// The backend's own refusal is the Gate 1 probe row. A custom Redis address is covered by the mock
// tests only: no live deploy with one has been verified here.
//
//	TF_ACC=1 go test ./internal/acctest -run '^TestAccServiceResource_GcsTracingWriteThroughRealAPIResource$' -v -count=1
//
// Set ANYSCALE_TEST_LOG_IDS=1 to log the service id.
func TestAccServiceResource_GcsTracingWriteThroughRealAPIResource(t *testing.T) {
	t.Parallel()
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
	name := UniqueName(t, RunTaggedSlug(t, "gcs-tracing"))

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
    create = "30m"
    update = "30m"
    delete = "15m"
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
	attrs := `
  ray_gcs_external_storage_config = {
    enable = true
  }
  tracing_config = {
    enabled        = true
    sampling_ratio = 0.5
  }
`
	addTracing := `
  tracing_config = {
    sampling_ratio = 0.25
  }
`
	const tracingAsSent = `{"exporter_import_path":null,"sampling_ratio":0.5,"enabled":true}`

	checkLive := func(label, wantGCS, wantTracing string) resource.TestCheckFunc {
		return func(s *terraform.State) error {
			rs, ok := s.RootModule().Resources["anyscale_service.test"]
			if !ok {
				return fmt.Errorf("anyscale_service.test not in state")
			}
			if os.Getenv("ANYSCALE_TEST_LOG_IDS") == "1" {
				t.Logf("service id: %s", rs.Primary.ID)
			}
			gcs, tracing, err := liveServiceGCSAndTracing(t, client, rs.Primary.ID)
			if err != nil {
				return err
			}
			t.Logf("%s: live ray_gcs_external_storage_config=%s tracing_config=%s", label, gcs, tracing)
			if !sameJSON(gcs, wantGCS) {
				return fmt.Errorf("%s: live ray_gcs_external_storage_config = %s, want %s", label, gcs, wantGCS)
			}
			if !sameJSON(tracing, wantTracing) {
				return fmt.Errorf("%s: live tracing_config = %s, want %s", label, tracing, wantTracing)
			}
			return nil
		}
	}

	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: ProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				Config: cfg("ROLLOUT", "1", attrs),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("anyscale_service.test", "ray_gcs_external_storage_config.enable", "true"),
					resource.TestCheckNoResourceAttr("anyscale_service.test", "ray_gcs_external_storage_config.address"),
					resource.TestCheckNoResourceAttr("anyscale_service.test", "ray_gcs_external_storage_config.redis_certificate_path"),
					resource.TestCheckResourceAttr("anyscale_service.test", "tracing_config.enabled", "true"),
					resource.TestCheckResourceAttr("anyscale_service.test", "tracing_config.sampling_ratio", "0.5"),
					resource.TestCheckNoResourceAttr("anyscale_service.test", "tracing_config.exporter_import_path"),
					checkLive("step 1 rollout", "null", tracingAsSent),
				),
			},
			{
				Config:           cfg("ROLLOUT", "1", attrs),
				ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()}},
			},
			{
				Config: cfg("IN_PLACE", "2", ""),
				Check:  checkLive("step 3 in-place, attributes removed", "null", tracingAsSent),
			},
			{
				Config: cfg("ROLLOUT", "3", ""),
				Check:  checkLive("step 4 rollout, attributes unset", "null", "null"),
			},
			{
				Config:      cfg("IN_PLACE", "4", addTracing),
				ExpectError: regexp.MustCompile(`Invalid Change Under IN_PLACE Rollout Strategy`),
			},
		},
	})
}

// sameJSON reports whether two JSON documents are equal ignoring key order and whitespace.
func sameJSON(a, b string) bool {
	var x, y any
	if json.Unmarshal([]byte(a), &x) != nil || json.Unmarshal([]byte(b), &y) != nil {
		return false
	}
	return fmt.Sprint(x) == fmt.Sprint(y)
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
