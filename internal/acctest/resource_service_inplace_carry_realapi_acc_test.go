package acctest

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/anyscale/terraform-provider-anyscale/internal/provider"
	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
)

var carryIDPattern = regexp.MustCompile(`\b[a-z]{2,10}_[a-z0-9]{16,}\b`)

func carryRedact(s string) string { return carryIDPattern.ReplaceAllString(s, "<id>") }

// carryDo sends one JSON request and returns the status and body.
func carryDo(t *testing.T, client *provider.Client, method, path string, payload any) (int, []byte) {
	t.Helper()
	var rd io.Reader
	if payload != nil {
		b, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		rd = bytes.NewReader(b)
	}
	resp, err := client.DoRequest(context.Background(), method, path, rd)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, raw
}

// TestAccServiceResource_InPlaceKeepsOutOfBandGCSAddressRealAPIResource is a real-API check of the
// IN_PLACE carry-forward. A service is created through the API with a custom
// ray_gcs_external_storage_config address (a field the resource does not manage), imported, then
// updated with IN_PLACE and a changed ray_serve_config. Without the carry-forward the backend
// answers 400 "non-ray-serve config has been altered" and the service keeps its old
// ray_serve_config. The cluster never becomes healthy with an unreachable Redis address, so the
// Terraform update may end in a wait error; the assertion is on what the API stored, read back
// with a GET: the new ray_serve_config is live and the address is kept. IDs are redacted in the log.
func TestAccServiceResource_InPlaceKeepsOutOfBandGCSAddressRealAPIResource(t *testing.T) {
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
	const address = "redis.tfacc-probe.invalid:6379"
	name := UniqueName(t, RunTaggedSlug(t, "inplace-carry"))

	// Out of band: a service whose version carries a custom GCS address.
	status, raw := carryDo(t, client, http.MethodPut, "/api/v2/services-v2/apply", map[string]any{
		"name":              name,
		"project_id":        projectID,
		"build_id":          buildID,
		"compute_config_id": cc.ConfigID,
		"rollout_strategy":  "ROLLOUT",
		"ray_serve_config": map[string]any{"applications": []any{map[string]any{
			"import_path": "main:app",
			"runtime_env": map[string]any{"working_dir": workingDir},
		}}},
		"ray_gcs_external_storage_config": map[string]any{"address": address},
	})
	if status != http.StatusAccepted {
		t.Fatalf("out-of-band apply: status %d body %s", status, carryRedact(string(raw)))
	}
	var created struct {
		Result struct {
			ID string `json:"id"`
		} `json:"result"`
	}
	_ = json.Unmarshal(raw, &created)
	serviceID := created.Result.ID
	if serviceID == "" {
		t.Fatal("out-of-band apply returned no service id")
	}
	t.Cleanup(func() { carryTeardown(t, client, serviceID) })

	cfg := func(envValue string) string {
		return fmt.Sprintf(`
resource "anyscale_service" "test" {
  name              = %[1]q
  project_id        = %[2]q
  build_id          = %[3]q
  compute_config_id = %[4]q
  rollout_strategy  = "IN_PLACE"

  timeouts {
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
`, name, projectID, buildID, cc.ConfigID, workingDir, envValue)
	}

	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: ProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				Config:             cfg("1"),
				ResourceName:       "anyscale_service.test",
				ImportState:        true,
				ImportStateId:      serviceID,
				ImportStatePersist: true,
			},
			{
				// The in-place update. The wait for a healthy version may fail; what matters is
				// what the API holds afterwards.
				Config:      cfg("2"),
				ExpectError: regexp.MustCompile(`(?s).`),
			},
			{
				// Runs after the update and before the framework destroys the service.
				PreConfig: func() { assertInPlaceCarried(t, client, serviceID, address) },
				Config:    cfg("2"),
				PlanOnly:  true,
			},
		},
	})
}

// assertInPlaceCarried reads the service and checks that the in-place update was accepted (the
// new ray_serve_config is live) and the custom address is still on the version.
func assertInPlaceCarried(t *testing.T, client *provider.Client, serviceID, address string) {
	t.Helper()
	status, raw := carryDo(t, client, http.MethodGet, "/api/v2/services-v2/"+serviceID, nil)
	if status != http.StatusOK {
		t.Fatalf("GET service: status %d", status)
	}
	var r struct {
		Result struct {
			PrimaryVersion map[string]json.RawMessage   `json:"primary_version"`
			Versions       []map[string]json.RawMessage `json:"versions"`
		} `json:"result"`
	}
	if err := json.Unmarshal(raw, &r); err != nil {
		t.Fatalf("parse service: %v", err)
	}
	pv := r.Result.PrimaryVersion
	gcs := string(pv["ray_gcs_external_storage_config"])
	rsc := string(pv["ray_serve_config"])
	t.Logf("after in-place update: primary_version ray_gcs_external_storage_config=%s", carryRedact(gcs))
	t.Logf("after in-place update: primary_version ray_serve_config=%s", carryRedact(rsc))
	t.Logf("after in-place update: %d version(s)", len(r.Result.Versions))
	if !strings.Contains(gcs, address) {
		t.Errorf("custom GCS address not kept: %s", carryRedact(gcs))
	}
	if !strings.Contains(rsc, `"PROBE":"2"`) {
		t.Errorf("the in-place ray_serve_config change was not applied: %s", carryRedact(rsc))
	}
}

// carryTeardown terminates, waits for TERMINATED, then deletes. Failures only log; the service
// sweeper is the backstop. A 404 at any point means it is already gone.
func carryTeardown(t *testing.T, client *provider.Client, serviceID string) {
	if status, _ := carryDo(t, client, http.MethodPost, "/api/v2/services-v2/"+serviceID+"/terminate", nil); status == http.StatusNotFound {
		return
	}
	deadline := time.Now().Add(8 * time.Minute)
	for time.Now().Before(deadline) {
		status, raw := carryDo(t, client, http.MethodGet, "/api/v2/services-v2/"+serviceID, nil)
		if status == http.StatusNotFound {
			return
		}
		var r struct {
			Result struct {
				CurrentState string `json:"current_state"`
			} `json:"result"`
		}
		_ = json.Unmarshal(raw, &r)
		if r.Result.CurrentState == "TERMINATED" {
			break
		}
		time.Sleep(10 * time.Second)
	}
	if status, _ := carryDo(t, client, http.MethodDelete, "/api/v2/services-v2/"+serviceID, nil); status != http.StatusNoContent && status != http.StatusNotFound {
		t.Logf("warning: delete answered %d; the service sweeper will collect it", status)
	}
}
