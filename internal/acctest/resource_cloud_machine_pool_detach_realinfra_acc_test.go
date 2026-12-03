package acctest

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/terraform"

	"github.com/anyscale/terraform-provider-anyscale/internal/provider"
)

// TestAccCloudMachinePoolDetachResource_AllCloudResources_RealInfra proves that
// destroying an anyscale_cloud detaches a machine pool from EVERY cloud resource
// it is attached through, not only the cloud's primary one.
//
// It builds a real AWS VM cloud with two cloud resources (real VPC, IAM roles
// and S3 bucket, no compute), creates a throwaway machine pool, attaches it to
// both resources, and logs GET /api/v2/machine_pools/ for that pool before the
// attach, after the attach and after the destroy. The backend refuses to delete
// a cloud that still has a pool attached, so a detach that only reached the
// primary resource fails the destroy; the closing check also asserts the pool
// is detached from the cloud.
//
// The pool is created and deleted through the API: the provider has no machine
// pool resource. A cleanup detaches and deletes it even when the destroy fails.
//
//	TF_ACC=1 ANYSCALE_TEST_REAL_INFRA=1 AWS_PROFILE=<profile> \
//	  go test ./internal/acctest -run '^TestAccCloudMachinePoolDetachResource_AllCloudResources_RealInfra$' \
//	  -v -count=1 -timeout 60m
func TestAccCloudMachinePoolDetachResource_AllCloudResources_RealInfra(t *testing.T) {
	SkipIfNotAcceptanceTest(t)
	SkipIfNoRealInfra(t)

	client, err := GetTestClient()
	if err != nil {
		t.Fatalf("failed to get test client: %v", err)
	}

	cloudName := UniqueName(t, "poolcloud")
	poolName := UniqueName(t, "pool")
	var cloudID string
	var resourceIDs []string

	t.Cleanup(func() { cleanUpMachinePool(t, client, poolName) })

	resource.Test(t, resource.TestCase{
		PreCheck:                 func() { PreCheck(t) },
		ProtoV6ProviderFactories: ProtoV6ProviderFactories,
		ExternalProviders: map[string]resource.ExternalProvider{
			"aws": {Source: "hashicorp/aws", VersionConstraint: ">= 6.37.0, < 7.0.0"},
		},
		CheckDestroy: func(*terraform.State) error {
			pool := logMachinePool(t, client, poolName, "after destroy (detach path ran)")
			if pool != nil && slices.Contains(pool.CloudIDs, cloudID) {
				return fmt.Errorf("pool %s is still attached to cloud %s after destroy: %v", poolName, cloudID, pool.CloudResourceIDs)
			}
			return nil
		},
		Steps: []resource.TestStep{{
			Config: machinePoolDetachConfig(cloudName),
			Check: func(s *terraform.State) error {
				cloudID = s.RootModule().Resources["anyscale_cloud.primary"].Primary.ID
				for _, addr := range []string{"anyscale_cloud_resource.primary", "anyscale_cloud_resource.secondary"} {
					id := s.RootModule().Resources[addr].Primary.Attributes["cloud_resource_id"]
					if id == "" {
						return fmt.Errorf("%s has no cloud_resource_id", addr)
					}
					resourceIDs = append(resourceIDs, id)
				}
				return attachPoolToResources(t, client, poolName, cloudID, resourceIDs)
			},
		}},
	})
}

type machinePoolRow struct {
	Name             string              `json:"machine_pool_name"`
	ID               string              `json:"machine_pool_id"`
	CloudIDs         []string            `json:"cloud_ids"`
	CloudResourceIDs map[string][]string `json:"cloud_resource_ids"`
	Spec             map[string]any      `json:"spec"`
}

// logMachinePool logs the named pool's entry from GET /api/v2/machine_pools/
// (organization_id left out) and returns it, or nil when the list has no such pool.
func logMachinePool(t *testing.T, client *provider.Client, name, when string) *machinePoolRow {
	t.Helper()
	body, err := provider.DoRequestRaw(context.Background(), client, http.MethodGet, "/api/v2/machine_pools/", nil, http.StatusOK)
	if err != nil {
		t.Errorf("list machine pools (%s): %v", when, err)
		return nil
	}
	var list struct {
		Result struct {
			MachinePools []machinePoolRow `json:"machine_pools"`
		} `json:"result"`
	}
	if err := json.Unmarshal(body, &list); err != nil {
		t.Errorf("decode machine pool list (%s): %v", when, err)
		return nil
	}
	for i := range list.Result.MachinePools {
		if list.Result.MachinePools[i].Name == name {
			row := list.Result.MachinePools[i]
			pretty, _ := json.Marshal(row)
			t.Logf("GET /api/v2/machine_pools/ %s: %s", when, pretty)
			return &row
		}
	}
	t.Logf("GET /api/v2/machine_pools/ %s: pool %s not in the list", when, name)
	return nil
}

func attachPoolToResources(t *testing.T, client *provider.Client, pool, cloudID string, resourceIDs []string) error {
	t.Helper()
	ctx := context.Background()
	reqBody := func(fields map[string]string) *strings.Reader {
		b, _ := json.Marshal(fields)
		return strings.NewReader(string(b))
	}
	if _, err := provider.DoRequestRaw(ctx, client, http.MethodPost, "/api/v2/machine_pools/create",
		reqBody(map[string]string{"machine_pool_name": pool}), http.StatusOK); err != nil {
		return fmt.Errorf("create pool %s: %w", pool, err)
	}
	logMachinePool(t, client, pool, "before attach")
	for _, id := range resourceIDs {
		if _, err := provider.DoRequestRaw(ctx, client, http.MethodPost, "/api/v2/machine_pools/attach",
			reqBody(map[string]string{"machine_pool_name": pool, "cloud_id": cloudID, "cloud_resource_id": id}), http.StatusOK); err != nil {
			return fmt.Errorf("attach pool %s to cloud resource %s: %w", pool, id, err)
		}
	}
	row := logMachinePool(t, client, pool, "after attach")
	if row == nil {
		return fmt.Errorf("pool %s missing from the list after attach", pool)
	}
	got := slices.Clone(row.CloudResourceIDs[cloudID])
	want := slices.Clone(resourceIDs)
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		return fmt.Errorf("cloud_resource_ids[%s] = %v after attach, want %v", cloudID, got, want)
	}
	return nil
}

// cleanUpMachinePool detaches the pool from anything still holding it and
// deletes it. It tolerates a pool that is already gone.
func cleanUpMachinePool(t *testing.T, client *provider.Client, name string) {
	t.Helper()
	ctx := context.Background()
	if row := logMachinePool(t, client, name, "at cleanup"); row != nil {
		for cloudID, ids := range row.CloudResourceIDs {
			for _, id := range ids {
				b, _ := json.Marshal(map[string]string{"machine_pool_name": name, "cloud_id": cloudID, "cloud_resource_id": id})
				if _, err := provider.DoRequestRaw(ctx, client, http.MethodPost, "/api/v2/machine_pools/detach",
					strings.NewReader(string(b)), http.StatusOK, http.StatusNotFound); err != nil {
					t.Logf("cleanup: detach %s from %s: %v", name, id, err)
				}
			}
		}
	}
	b, _ := json.Marshal(map[string]string{"machine_pool_name": name})
	if _, err := provider.DoRequestRaw(ctx, client, http.MethodPost, "/api/v2/machine_pools/delete",
		strings.NewReader(string(b)), http.StatusOK, http.StatusNotFound); err != nil {
		t.Errorf("cleanup: delete pool %s: %v", name, err)
	}
}

// machinePoolDetachConfig is the split pattern from examples/aws-vm-basic-resource
// (no EFS, no MemoryDB) with a second cloud resource on the same infrastructure.
func machinePoolDetachConfig(cloudName string) string {
	return fmt.Sprintf(`
locals {
  access_role_name = "%[1]s-access"
}

data "aws_caller_identity" "current" {}
data "anyscale_organization" "current" {}

resource "anyscale_cloud" "primary" {
  name           = %[1]q
  cloud_provider = "AWS"
  region         = "us-east-2"
  credentials    = "arn:aws:iam::${data.aws_caller_identity.current.account_id}:role/${local.access_role_name}"
}

module "aws_anyscale_v2" {
  source = "anyscale/anyscale-cloudfoundation-modules/aws"

  anyscale_deploy_env           = "test"
  anyscale_cloud_id             = anyscale_cloud.primary.id
  anyscale_org_id               = data.anyscale_organization.current.id
  anyscale_iam_access_role_name = local.access_role_name

  anyscale_vpc_cidr_block     = "172.24.0.0/16"
  anyscale_vpc_public_subnets = ["172.24.21.0/24", "172.24.22.0/24", "172.24.23.0/24"]

  common_prefix   = "%[1]s-"
  use_common_name = true

  security_group_ingress_allow_access_from_cidr_range = "203.0.113.0/24"

  create_efs_resources      = false
  anyscale_s3_force_destroy = true

  tags = { anyscale-cloud-id = anyscale_cloud.primary.id }
}

resource "anyscale_cloud_resource" "primary" {
  depends_on = [module.aws_anyscale_v2]

  name          = %[1]q
  cloud_id      = anyscale_cloud.primary.id
  region        = "us-east-2"
  compute_stack = "VM"

  aws_config {
    vpc_id                    = module.aws_anyscale_v2.anyscale_vpc_id
    subnet_ids_to_az          = module.aws_anyscale_v2.anyscale_vpc_public_subnet_ids_az_map
    security_group_ids        = [module.aws_anyscale_v2.anyscale_security_group_id]
    controlplane_iam_role_arn = module.aws_anyscale_v2.anyscale_iam_role_arn
    dataplane_iam_role_arn    = module.aws_anyscale_v2.anyscale_iam_role_cluster_node_arn
    external_id               = module.aws_anyscale_v2.anyscale_iam_role_external_id
  }

  object_storage {
    bucket_name = module.aws_anyscale_v2.anyscale_s3_bucket_id
  }
}

resource "anyscale_cloud_resource" "secondary" {
  depends_on = [anyscale_cloud_resource.primary]

  name          = "%[1]s-b"
  cloud_id      = anyscale_cloud.primary.id
  region        = "us-east-2"
  compute_stack = "VM"

  aws_config {
    vpc_id                    = module.aws_anyscale_v2.anyscale_vpc_id
    subnet_ids_to_az          = module.aws_anyscale_v2.anyscale_vpc_public_subnet_ids_az_map
    security_group_ids        = [module.aws_anyscale_v2.anyscale_security_group_id]
    controlplane_iam_role_arn = module.aws_anyscale_v2.anyscale_iam_role_arn
    dataplane_iam_role_arn    = module.aws_anyscale_v2.anyscale_iam_role_cluster_node_arn
    external_id               = module.aws_anyscale_v2.anyscale_iam_role_external_id
  }

  object_storage {
    bucket_name = module.aws_anyscale_v2.anyscale_s3_bucket_id
  }
}
`, cloudName)
}
