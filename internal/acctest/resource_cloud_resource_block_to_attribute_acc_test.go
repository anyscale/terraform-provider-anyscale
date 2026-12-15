package acctest

// anyscale_cloud_resource counterpart of resource_cloud_block_to_attribute_acc_test.go:
// v0.46.0 (block syntax) state must plan empty under the build (attribute syntax).
// Together the two files cover all six config groups on both resources.

import (
	"fmt"
	"regexp"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/compare"
	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/statecheck"
	"github.com/hashicorp/terraform-plugin-testing/tfjsonpath"
)

var b2aGroupAssign = regexp.MustCompile(`(?m)^(\s*)(aws_config|gcp_config|azure_config|kubernetes_config|object_storage|file_storage) = \{`)

// b2aToBlockSyntax rewrites attribute-syntax config groups to v0.46.0's block syntax.
func b2aToBlockSyntax(cfg string) string { return b2aGroupAssign.ReplaceAllString(cfg, "${1}${2} {") }

// b2aReleasedThenBuild applies cfg (given in attribute syntax) with v0.46.0 as blocks, then
// plans it unchanged with the build and requires an empty plan. Each of fsPaths on addr must
// read the same after as before.
func b2aReleasedThenBuild(t *testing.T, addr, cfg string, fsPaths ...string) {
	t.Helper()
	var before, after []statecheck.StateCheck
	for _, p := range fsPaths {
		cmp := statecheck.CompareValue(compare.ValuesSame())
		before = append(before, cmp.AddStateValue(addr, tfjsonpath.New("file_storage").AtMapKey(p)))
		after = append(after, cmp.AddStateValue(addr, tfjsonpath.New("file_storage").AtMapKey(p)))
	}
	resource.Test(t, resource.TestCase{Steps: []resource.TestStep{
		{ExternalProviders: releasedV046(), Config: b2aToBlockSyntax(cfg), ConfigStateChecks: before},
		{
			ProtoV6ProviderFactories: ProtoV6ProviderFactories,
			Config:                   cfg,
			ConfigPlanChecks:         resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()}},
			ConfigStateChecks:        after,
		},
	}})
}

// anyscale_cloud_resource: aws_config + object_storage + file_storage, with the backend-derived
// mount_targets the mock adds when config sets only file_storage_id.
func TestAccCloudResourceResource_BlockToAttributeAWSVM(t *testing.T) {
	SkipIfNotAcceptanceTest(t)
	useReleasedProviderFromRegistry(t)
	const cloudID = "cld_b2a_resource_aws"
	server, _ := newCloudResourceIVMockServer(t, cloudID)
	cfg := testAccProviderBlock(server.URL) + fmt.Sprintf(`
resource "anyscale_cloud_resource" "test" {
  cloud_id      = %[1]q
  name          = "iv-secondary"
  compute_stack = "VM"
  region        = "us-east-2"

  aws_config = {
    vpc_id = "vpc-iv-secondary"
    subnet_ids_to_az = {
      "subnet-iv-secondary-a" = "us-east-2a"
      "subnet-iv-secondary-b" = "us-east-2b"
    }
    security_group_ids        = ["sg-iv-secondary"]
    controlplane_iam_role_arn = "arn:aws:iam::123456789012:role/iv-secondary-crossaccount"
    dataplane_iam_role_arn    = "arn:aws:iam::123456789012:role/iv-secondary-node"
    external_id               = "iv-secondary-external-id"
  }

  object_storage = {
    bucket_name = "iv-secondary-bucket"
  }

  file_storage = {
    file_storage_id = "fs-iv-secondary"
  }
}
`, cloudID)
	b2aReleasedThenBuild(t, "anyscale_cloud_resource.test", cfg, b2aPaths...)
}

// anyscale_cloud_resource: gcp_config + object_storage on a GCP VM cloud.
func TestAccCloudResourceResource_BlockToAttributeGCPVM(t *testing.T) {
	SkipIfNotAcceptanceTest(t)
	useReleasedProviderFromRegistry(t)
	const cloudID, name = "cld_b2a_resource_gcp", "res-b2a-gcp"
	cloudJSON := fmt.Sprintf(`{"id": %q, "name": %q, "provider": "GCP", "region": "us-central1",
		"status": "ready", "state": "ACTIVE", "compute_stack": "VM", "is_default": false}`, cloudID, cloudID)
	resourcesJSON := fmt.Sprintf(`[{
		"name": %q, "is_default": false, "cloud_resource_id": "cldrsrc_b2a_gcp", "provider": "GCP",
		"compute_stack": "VM", "region": "us-central1",
		"gcp_config": {
			"project_id": "b2a-gcp-project", "vpc_name": "b2a-vpc", "subnet_names": ["b2a-subnet-1"],
			"anyscale_service_account_email": "cp@b2a-gcp-project.iam.gserviceaccount.com",
			"cluster_service_account_email": "dp@b2a-gcp-project.iam.gserviceaccount.com"
		},
		"object_storage": {"bucket_name": "gs://b2a-gcs-bucket", "region": null}
	}]`, name)
	server := newCloudResourceMockServer(t, cloudID, cloudJSON, resourcesJSON, "cldrsrc_b2a_gcp", name)
	cfg := testAccProviderBlock(server.URL) + fmt.Sprintf(`
resource "anyscale_cloud_resource" "test" {
  cloud_id       = %[1]q
  name           = %[2]q
  cloud_provider = "GCP"
  compute_stack  = "VM"
  region         = "us-central1"

  gcp_config = {
    project_id                         = "b2a-gcp-project"
    vpc_name                           = "b2a-vpc"
    subnet_names                       = ["b2a-subnet-1"]
    controlplane_service_account_email = "cp@b2a-gcp-project.iam.gserviceaccount.com"
    dataplane_service_account_email    = "dp@b2a-gcp-project.iam.gserviceaccount.com"
  }

  object_storage = {
    bucket_name = "gs://b2a-gcs-bucket"
  }
}
`, cloudID, name)
	b2aReleasedThenBuild(t, "anyscale_cloud_resource.test", cfg)
}

// anyscale_cloud_resource: kubernetes_config + azure_config + object_storage on an Azure
// Kubernetes cloud.
func TestAccCloudResourceResource_BlockToAttributeAzureK8S(t *testing.T) {
	SkipIfNotAcceptanceTest(t)
	useReleasedProviderFromRegistry(t)
	const cloudID, name = "cld_b2a_resource_azure", "res-b2a-azure"
	cloudJSON := fmt.Sprintf(`{"id": %q, "name": %q, "provider": "AZURE", "region": "eastus",
		"status": "ready", "state": "ACTIVE", "compute_stack": "K8S", "is_default": false}`, cloudID, cloudID)
	resourcesJSON := fmt.Sprintf(`[{
		"name": %q, "is_default": false, "cloud_resource_id": "cldrsrc_b2a_azure", "provider": "AZURE",
		"compute_stack": "K8S", "region": "eastus",
		"kubernetes_config": {
			"anyscale_operator_iam_identity": "11111111-2222-3333-4444-555555555555",
			"zones": ["1", "2"],
			"redis_endpoint": "redis.ray-system.svc.cluster.local:6379"
		},
		"object_storage": {"bucket_name": "abfss://ray-data@anyscaletest.dfs.core.windows.net"}
	}]`, name)
	server := newCloudResourceMockServer(t, cloudID, cloudJSON, resourcesJSON, "cldrsrc_b2a_azure", name)
	cfg := testAccProviderBlock(server.URL) + fmt.Sprintf(`
resource "anyscale_cloud_resource" "test" {
  cloud_id       = %[1]q
  name           = %[2]q
  cloud_provider = "AZURE"
  compute_stack  = "K8S"
  region         = "eastus"

  kubernetes_config = {
    anyscale_operator_iam_identity = "11111111-2222-3333-4444-555555555555"
    zones                          = ["1", "2"]
    redis_endpoint                 = "redis.ray-system.svc.cluster.local:6379"
  }

  object_storage = {
    bucket_name = "abfss://ray-data@anyscaletest.dfs.core.windows.net"
  }

  azure_config = {
    tenant_id = "66666666-7777-8888-9999-aaaaaaaaaaaa"
  }
}
`, cloudID, name)
	b2aReleasedThenBuild(t, "anyscale_cloud_resource.test", cfg)
}
