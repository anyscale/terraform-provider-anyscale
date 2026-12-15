package acctest

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"testing"
	"time"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/terraform"

	"github.com/anyscale/terraform-provider-anyscale/internal/provider"
)

// systemClusterTestCloudEnv names the dedicated cloud the system cluster real-infra tests run
// on. Create enables the cloud's system cluster and a default destroy turns it off for good, so
// the tests never run on a resolved or shared cloud.
const systemClusterTestCloudEnv = "ANYSCALE_TEST_SYSTEM_CLUSTER_CLOUD_ID"

// systemClusterRevivalWaitEnv overrides how long the destroy test waits before re-reading the
// cluster to prove nothing restarted it (default 15m).
const systemClusterRevivalWaitEnv = "ANYSCALE_TEST_SYSTEM_CLUSTER_REVIVAL_WAIT"

// TestAccSystemClusterResource_RealInfra runs a default destroy against a real VM cloud: create
// starts the cluster and waits for Running; the next plan is empty; import by cloud_id recovers
// the same state; the anyscale_system_cluster data source reads it back. Destroy must then turn
// the cloud's System Cluster off and leave it Terminated, and a re-read after the revival wait
// (default 15 minutes, the reconciler's 10-minute cycle plus margin) must still find it off and
// Terminated: a cluster that was terminated but left enabled would have been restarted by then.
//
// Requires ANYSCALE_TEST_SYSTEM_CLUSTER_CLOUD_ID: a dedicated AWS or GCP VM cloud with a working
// primary cloud resource, never the static fixture. Kubernetes clouds are refused: the backend
// serves their System Cluster only behind a feature flag, so they cannot prove this behavior.
//
//	TF_ACC=1 ANYSCALE_TEST_REAL_INFRA=1 ANYSCALE_TEST_SYSTEM_CLUSTER_CLOUD_ID=<cloud id> \
//	  go test ./internal/acctest/ -run '^TestAccSystemClusterResource_RealInfra$' -v -timeout 60m
func TestAccSystemClusterResource_RealInfra(t *testing.T) {
	SkipIfNotAcceptanceTest(t)
	SkipIfNoRealInfra(t)
	cloud := requireSystemClusterTestCloud(t)
	client, err := GetTestClient()
	if err != nil {
		t.Fatalf("failed to get test client: %v", err)
	}

	const addr = "anyscale_system_cluster.test"
	config := fmt.Sprintf(`
resource "anyscale_system_cluster" "test" {
  cloud_id = %q

  timeouts {
    create = "30m"
  }
}
`, cloud.ID)
	withDataSource := config + `
data "anyscale_system_cluster" "test" {
  cloud_id = anyscale_system_cluster.test.cloud_id
}
`

	resource.Test(t, resource.TestCase{
		PreCheck:                 func() { PreCheck(t) },
		ProtoV6ProviderFactories: ProtoV6ProviderFactories,
		CheckDestroy: func(*terraform.State) error {
			if err := checkSystemClusterOffAndTerminated(client, cloud.ID); err != nil {
				return fmt.Errorf("right after destroy: %w", err)
			}
			wait := systemClusterRevivalWait(t)
			t.Logf("destroyed; waiting %s to see whether anything restarts the cluster", wait)
			time.Sleep(wait)
			if err := checkSystemClusterOffAndTerminated(client, cloud.ID); err != nil {
				return fmt.Errorf("after waiting %s: %w", wait, err)
			}
			return nil
		},
		Steps: []resource.TestStep{
			{
				Config: config,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr(addr, "cloud_id", cloud.ID),
					resource.TestCheckResourceAttr(addr, "state", "Running"),
					resource.TestCheckResourceAttr(addr, "is_enabled", "true"),
					resource.TestCheckResourceAttr(addr, "terminate_on_destroy", "true"),
					resource.TestCheckResourceAttrSet(addr, "cluster_id"),
				),
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PostApplyPostRefresh: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()},
				},
			},
			{
				ResourceName:            addr,
				ImportState:             true,
				ImportStateId:           cloud.ID,
				ImportStateVerify:       true,
				ImportStateVerifyIgnore: []string{"timeouts", "terminate_on_destroy"},
			},
			{
				Config: withDataSource,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttrPair("data.anyscale_system_cluster.test", "cluster_id", addr, "cluster_id"),
					resource.TestCheckResourceAttr("data.anyscale_system_cluster.test", "state", "Running"),
					resource.TestCheckResourceAttr("data.anyscale_system_cluster.test", "is_enabled", "true"),
				),
			},
		},
	})
}

// TestAccSystemClusterResource_RealInfraKeepRunning runs destroy with terminate_on_destroy =
// false against the same kind of dedicated cloud: the cluster must still be Running and enabled
// afterwards. A cleanup then returns the cloud to its starting state (off and Terminated), so
// the next run begins the same way.
//
//	TF_ACC=1 ANYSCALE_TEST_REAL_INFRA=1 ANYSCALE_TEST_SYSTEM_CLUSTER_CLOUD_ID=<cloud id> \
//	  go test ./internal/acctest/ -run '^TestAccSystemClusterResource_RealInfraKeepRunning$' -v -timeout 60m
func TestAccSystemClusterResource_RealInfraKeepRunning(t *testing.T) {
	SkipIfNotAcceptanceTest(t)
	SkipIfNoRealInfra(t)
	cloud := requireSystemClusterTestCloud(t)
	client, err := GetTestClient()
	if err != nil {
		t.Fatalf("failed to get test client: %v", err)
	}
	t.Cleanup(func() { restoreSystemClusterOff(t, client, cloud.ID) })

	config := fmt.Sprintf(`
resource "anyscale_system_cluster" "test" {
  cloud_id             = %q
  terminate_on_destroy = false

  timeouts {
    create = "30m"
  }
}
`, cloud.ID)

	resource.Test(t, resource.TestCase{
		PreCheck:                 func() { PreCheck(t) },
		ProtoV6ProviderFactories: ProtoV6ProviderFactories,
		CheckDestroy: func(*terraform.State) error {
			status, enabled, err := describeSystemClusterForTest(client, cloud.ID)
			if err != nil {
				return err
			}
			if status != "Running" || !enabled {
				return fmt.Errorf("after destroy with terminate_on_destroy = false the cluster is %q (enabled=%t), want Running and enabled", status, enabled)
			}
			return nil
		},
		Steps: []resource.TestStep{
			{
				Config: config,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("anyscale_system_cluster.test", "state", "Running"),
					resource.TestCheckResourceAttr("anyscale_system_cluster.test", "terminate_on_destroy", "false"),
				),
			},
		},
	})
}

// requireSystemClusterTestCloud returns the dedicated cloud named by systemClusterTestCloudEnv,
// or skips when it is unset. It refuses the static fixture by name and by ID, and any
// Kubernetes cloud.
func requireSystemClusterTestCloud(t *testing.T) CloudInfo {
	t.Helper()
	id := os.Getenv(systemClusterTestCloudEnv)
	if id == "" {
		t.Skip(systemClusterTestCloudEnv + " not set: a default destroy turns the cloud's system cluster off for good, so " +
			"this test needs an explicitly chosen dedicated cloud and never falls back to a resolved or shared one")
	}
	client, err := GetTestClient()
	if err != nil {
		t.Fatalf("failed to get test client: %v", err)
	}
	cloud, err := configuredCloudByID(client, id)
	if err != nil {
		t.Fatalf("%s=%s: %v", systemClusterTestCloudEnv, id, err)
	}
	if cloud.Name == defaultKnownGoodCloudName {
		t.Fatalf("%s points at the shared fixture %q; use a dedicated cloud", systemClusterTestCloudEnv, cloud.Name)
	}
	if staticID, err := resolveCloudNameToID(t, defaultKnownGoodCloudName); err == nil && staticID == id {
		t.Fatalf("%s is the shared fixture's ID; use a dedicated cloud", systemClusterTestCloudEnv)
	}
	if cloud.IsK8s() {
		t.Fatalf("%s is a Kubernetes cloud; the backend serves its System Cluster only behind a feature flag, so use a VM cloud", systemClusterTestCloudEnv)
	}
	return cloud
}

// systemClusterRevivalWait is how long the destroy test waits before its second read.
func systemClusterRevivalWait(t *testing.T) time.Duration {
	t.Helper()
	raw := os.Getenv(systemClusterRevivalWaitEnv)
	if raw == "" {
		return 15 * time.Minute
	}
	d, err := time.ParseDuration(raw)
	if err != nil {
		t.Fatalf("%s=%q: %v", systemClusterRevivalWaitEnv, raw, err)
	}
	return d
}

// describeSystemClusterForTest reads the cluster's status and the cloud-wide flag. The call is
// safe here: start_cluster=false never restarts a cluster, and the cluster already exists, so it
// cannot create one either.
func describeSystemClusterForTest(client *provider.Client, cloudID string) (status string, enabled bool, err error) {
	resp, err := provider.DoRequestAndParse[struct {
		Result struct {
			Status    *string `json:"status"`
			IsEnabled bool    `json:"is_enabled"`
		} `json:"result"`
	}](context.Background(), client, "POST",
		fmt.Sprintf("/api/v2/system_workload/%s/describe?workload_name=RAY_OBS_EVENTS_API_SERVICE&start_cluster=false", cloudID),
		nil, http.StatusOK)
	if err != nil {
		return "", false, fmt.Errorf("describe system cluster: %w", err)
	}
	if resp.Result.Status != nil {
		status = *resp.Result.Status
	}
	return status, resp.Result.IsEnabled, nil
}

// checkSystemClusterOffAndTerminated asserts the cloud's System Cluster is disabled and
// Terminated.
func checkSystemClusterOffAndTerminated(client *provider.Client, cloudID string) error {
	status, enabled, err := describeSystemClusterForTest(client, cloudID)
	if err != nil {
		return err
	}
	if enabled || status != "Terminated" {
		return fmt.Errorf("system cluster on %s is %q with is_enabled=%t, want Terminated and disabled", cloudID, status, enabled)
	}
	return nil
}

// restoreSystemClusterOff returns the dedicated cloud to its starting state: the cloud-wide flag
// off first (so nothing restarts the cluster), then terminate, as `anyscale cloud
// terminate-system-cluster` does. 404 (none was created) and 409 (already terminated) are fine.
func restoreSystemClusterOff(t *testing.T, client *provider.Client, cloudID string) {
	t.Helper()
	ctx := context.Background()
	off, err := client.DoRequest(ctx, "PUT", fmt.Sprintf("/api/v2/clouds/%s/update_system_cluster_config?is_enabled=false", cloudID), nil)
	if err != nil {
		t.Errorf("cleanup: turn the system cluster off on %s: %v", cloudID, err)
		return
	}
	_ = off.Body.Close()
	resp, err := client.DoRequest(ctx, "POST", fmt.Sprintf("/api/v2/system_workload/%s/terminate", cloudID), nil)
	if err != nil {
		t.Errorf("cleanup: terminate system cluster on %s: %v", cloudID, err)
		return
	}
	defer func() { _ = resp.Body.Close() }()
	switch resp.StatusCode {
	case http.StatusAccepted, http.StatusOK, http.StatusNotFound, http.StatusConflict:
		t.Logf("cleanup: turned the system cluster off and asked to terminate it on %s: HTTP %d", cloudID, resp.StatusCode)
	default:
		t.Errorf("cleanup: terminate system cluster on %s: HTTP %d; stop it by hand", cloudID, resp.StatusCode)
	}
}
