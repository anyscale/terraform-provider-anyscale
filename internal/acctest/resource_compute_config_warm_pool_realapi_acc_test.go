package acctest

// Real-API check of a compute config node group that names an anyscale_warm_pool, in one
// configuration: the pool is created first, the config refers to it by name, and the stored
// config is read back from the API at every step. Pools and the compute config are child records
// of the cloud with throwaway names; nothing about the cloud itself is changed.

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
)

const (
	ccWarmPoolRealConfigAddr = "anyscale_compute_config.test"
	ccWarmPoolRealPoolAAddr  = "anyscale_warm_pool.a"
	ccWarmPoolRealPoolBAddr  = "anyscale_warm_pool.b"
)

func ccWarmPoolRealConfig(cloudID, poolA, poolB, cfgName, workerPool string) string {
	attr := ""
	if workerPool != "" {
		attr = fmt.Sprintf("warm_pool    = %s.name", workerPool)
	}
	return fmt.Sprintf(`
resource "anyscale_warm_pool" "a" {
  cloud_id      = %[1]q
  name          = %[2]q
  instance_type = "m5.xlarge"
}

resource "anyscale_warm_pool" "b" {
  cloud_id      = %[1]q
  name          = %[3]q
  instance_type = "m5.xlarge"
}

resource "anyscale_compute_config" "test" {
  name     = %[4]q
  cloud_id = %[1]q

  head_node = {
    instance_type = "m5.large"
  }

  worker_nodes = [{
    instance_type = "m5.xlarge"
    min_nodes     = 0
    max_nodes     = 2
    market_type   = "ON_DEMAND"
    %[5]s
  }]
}
`, cloudID, poolA, poolB, cfgName, attr)
}

// ccStoredWorkerWarmPool GETs the compute config and returns the warm_pool of worker group 0 and
// whether the key is present, looking under deployment_configs when the top level has no workers.
func ccStoredWorkerWarmPool(id string) (string, bool, error) {
	var out struct {
		Result struct {
			Config struct {
				WorkerNodeTypes   []map[string]any `json:"worker_node_types"`
				DeploymentConfigs []struct {
					WorkerNodeTypes []map[string]any `json:"worker_node_types"`
				} `json:"deployment_configs"`
			} `json:"config"`
		} `json:"result"`
	}
	if err := registryAPIGet("/api/v2/compute_templates/"+id, &out); err != nil {
		return "", false, err
	}
	workers := out.Result.Config.WorkerNodeTypes
	if len(workers) == 0 && len(out.Result.Config.DeploymentConfigs) > 0 {
		workers = out.Result.Config.DeploymentConfigs[0].WorkerNodeTypes
	}
	if len(workers) == 0 {
		return "", false, fmt.Errorf("stored compute config %s has no worker node group", id)
	}
	v, present := workers[0]["warm_pool"]
	s, _ := v.(string)
	return s, present, nil
}

// ccCheckStoredWorkerWarmPool asserts the API's stored warm_pool on worker group 0 equals the name
// held in the state attribute poolAddr.name, or is absent when poolAddr is "".
func ccCheckStoredWorkerWarmPool(poolAddr string) resource.TestCheckFunc {
	return func(s *terraform.State) error {
		cfg, ok := s.RootModule().Resources[ccWarmPoolRealConfigAddr]
		if !ok {
			return fmt.Errorf("not found: %s", ccWarmPoolRealConfigAddr)
		}
		got, present, err := ccStoredWorkerWarmPool(computeConfigLookupID(cfg.Primary))
		if err != nil {
			return err
		}
		if poolAddr == "" {
			if present {
				return fmt.Errorf("API still stores warm_pool %q on the worker group, want none", got)
			}
			return nil
		}
		pool, ok := s.RootModule().Resources[poolAddr]
		if !ok {
			return fmt.Errorf("not found: %s", poolAddr)
		}
		want := pool.Primary.Attributes["name"]
		if !present || got != want {
			return fmt.Errorf("API stores warm_pool %q (present=%v) on the worker group, want %q", got, present, want)
		}
		return nil
	}
}

// A worker node group names a pool created in the same configuration: the API stores the pool's
// name on the group, a re-plan is empty, pointing at a second pool and then dropping the
// reference are each reflected in the stored config.
func TestAccComputeConfigResource_WarmPoolWithPoolResource_RealAPI(t *testing.T) {
	SkipIfNotAcceptanceTest(t)
	cloudID := GetComputeConfigCloudID(t)
	poolA := UniqueName(t, "wp-a")
	poolB := UniqueName(t, "wp-b")
	cfgName := UniqueName(t, "wp-cc")
	emptyPlan := resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()}}

	resource.Test(t, resource.TestCase{
		PreCheck:                 func() { PreCheck(t) },
		ProtoV6ProviderFactories: ProtoV6ProviderFactories,
		CheckDestroy: resource.ComposeTestCheckFunc(
			NewAPIArchivedDestroyCheckByAttr("anyscale_compute_config", "config_id", "/api/v2/compute_templates/%s", "result.archived_at"),
			// The destroyed state no longer lists the pools, so check them by name.
			func(*terraform.State) error { return ccWarmPoolNamesGone(poolA, poolB, cloudID) },
		),
		Steps: []resource.TestStep{
			{
				Config: ccWarmPoolRealConfig(cloudID, poolA, poolB, cfgName, "anyscale_warm_pool.a"),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttrPair(ccWarmPoolRealConfigAddr, "worker_nodes.0.warm_pool", ccWarmPoolRealPoolAAddr, "name"),
					resource.TestCheckResourceAttr(ccWarmPoolRealPoolAAddr, "market", "ON_DEMAND"),
					ccCheckStoredWorkerWarmPool(ccWarmPoolRealPoolAAddr),
				),
			},
			{
				Config:           ccWarmPoolRealConfig(cloudID, poolA, poolB, cfgName, "anyscale_warm_pool.a"),
				ConfigPlanChecks: emptyPlan,
			},
			{
				Config: ccWarmPoolRealConfig(cloudID, poolA, poolB, cfgName, "anyscale_warm_pool.b"),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttrPair(ccWarmPoolRealConfigAddr, "worker_nodes.0.warm_pool", ccWarmPoolRealPoolBAddr, "name"),
					ccCheckStoredWorkerWarmPool(ccWarmPoolRealPoolBAddr),
				),
			},
			{
				Config: ccWarmPoolRealConfig(cloudID, poolA, poolB, cfgName, ""),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckNoResourceAttr(ccWarmPoolRealConfigAddr, "worker_nodes.0.warm_pool"),
					ccCheckStoredWorkerWarmPool(""),
				),
			},
		},
	})
}

// ccWarmPoolNamesGone asserts GET on each named pool returns 404.
func ccWarmPoolNamesGone(poolA, poolB, cloudID string) error {
	client, err := GetTestClient()
	if err != nil {
		return err
	}
	for _, name := range []string{poolA, poolB} {
		path := fmt.Sprintf("/api/v2/clouds/%s/warm_pools/%s", url.PathEscape(cloudID), url.PathEscape(name))
		resp, err := client.DoRequest(context.Background(), http.MethodGet, path, nil)
		if err != nil {
			return fmt.Errorf("checking warm pool %s: %w", name, err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusNotFound {
			return fmt.Errorf("warm pool %s still exists after destroy (status %d)", name, resp.StatusCode)
		}
	}
	return nil
}
