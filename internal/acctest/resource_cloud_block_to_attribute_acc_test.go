package acctest

// Upgrade tests for the v0.47.0 change from nested blocks to nested
// attributes on anyscale_cloud: apply with the released v0.46.0 provider in
// block syntax, then plan the same infrastructure with the current build in
// attribute syntax and require an empty plan.
//
// The mock is derivingBackend (resource_cloud_file_storage_derived_acc_test.go):
// like the real backend, it derives file_storage.mount_targets and
// file_storage.mount_path when config sets only file_storage_id, so state holds
// derived values that config never mentions.

import (
	"context"
	"fmt"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/compare"
	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/knownvalue"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/statecheck"
	"github.com/hashicorp/terraform-plugin-testing/tfjsonpath"
)

// releasedV046 pins the provider release the v0.47.0 upgrade starts from.
// It is deliberately independent of latestReleasedProviderVersion.
func releasedV046() map[string]resource.ExternalProvider {
	return map[string]resource.ExternalProvider{
		"anyscale": {Source: "anyscale/anyscale", VersionConstraint: "0.46.0"},
	}
}

// b2aCloudConfig renders an anyscale_cloud (GCP Kubernetes) with kubernetes_config and
// object_storage in block or attribute syntax, followed by extra (the file_storage group).
func b2aCloudConfig(serverURL, name string, attrSyntax bool, extra string) string {
	k8s, obj := "kubernetes_config {", "object_storage {"
	if attrSyntax {
		k8s, obj = "kubernetes_config = {", "object_storage = {"
	}
	return testAccProviderBlock(serverURL) + fmt.Sprintf(`
resource "anyscale_cloud" "test" {
  name           = %[1]q
  cloud_provider = "GCP"
  compute_stack  = "K8S"
  region         = "us-central1"

  %[2]s
    anyscale_operator_iam_identity = %[3]q
    zones                          = ["us-central1-a", "us-central1-b"]
  }

  %[4]s
    bucket_name = %[5]q
  }
%[6]s}
`, name, k8s, derivedFSOperator, obj, derivedFSBucket, extra)
}

const (
	b2aBlockFS = `
  file_storage {
    file_storage_id = "fs-b2a"
  }
`
	b2aAttrFS = `
  file_storage = {
    file_storage_id = "fs-b2a"
  }
`
	b2aDynamicFS = `
  dynamic "file_storage" {
    for_each = [1]
    content {
      file_storage_id = "fs-b2a"
    }
  }
`
	b2aConditionalFS = `
  file_storage = true ? {
    file_storage_id = "fs-b2a"
  } : null
`
)

const b2aAddr = "anyscale_cloud.test"

// logPlanAction records the planned action for addr and never fails, so a test can report
// what two provider versions plan for the same change.
type logPlanAction struct {
	t     *testing.T
	label string
}

func (c logPlanAction) CheckPlan(_ context.Context, req plancheck.CheckPlanRequest, resp *plancheck.CheckPlanResponse) {
	for _, rc := range req.Plan.ResourceChanges {
		if rc.Address == b2aAddr {
			c.t.Logf("PLAN ACTION %s: %v", c.label, rc.Change.Actions)
		}
	}
}

// logFileStorage prints file_storage from the state JSON, as terraform show -json reports it.
type logFileStorage struct {
	t     *testing.T
	label string
}

func (c logFileStorage) CheckState(_ context.Context, req statecheck.CheckStateRequest, _ *statecheck.CheckStateResponse) {
	for _, r := range req.State.Values.RootModule.Resources {
		if r.Address == b2aAddr {
			c.t.Logf("STATE %s: file_storage = %v", c.label, r.AttributeValues["file_storage"])
		}
	}
}

var b2aPaths = []string{"file_storage_id", "mount_path", "mount_targets"}

// b2aUpgradeSteps applies step1Cfg with v0.46.0, then plans step2Cfg with the build. When
// compare is set, each file_storage field must read the same after as before.
func b2aUpgradeSteps(t *testing.T, step1Cfg, step2Cfg string, compareFS bool) []resource.TestStep {
	before := []statecheck.StateCheck{logFileStorage{t, "after step 1 (v0.46.0)"}}
	after := []statecheck.StateCheck{logFileStorage{t, "after step 2 (build)"}}
	if compareFS {
		for _, p := range b2aPaths {
			cmp := statecheck.CompareValue(compare.ValuesSame())
			before = append(before, cmp.AddStateValue(b2aAddr, tfjsonpath.New("file_storage").AtMapKey(p)))
			after = append(after, cmp.AddStateValue(b2aAddr, tfjsonpath.New("file_storage").AtMapKey(p)))
		}
	}
	return []resource.TestStep{
		{ExternalProviders: releasedV046(), Config: step1Cfg, ConfigStateChecks: before},
		{
			ProtoV6ProviderFactories: ProtoV6ProviderFactories,
			Config:                   step2Cfg,
			ConfigPlanChecks: resource.ConfigPlanChecks{
				PreApply: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()},
			},
			ConfigStateChecks: after,
		},
	}
}

// (a) file_storage present, config sets only file_storage_id; the backend derives the rest.
func TestAccCloudResource_BlockToAttributePresent(t *testing.T) {
	SkipIfNotAcceptanceTest(t)
	useReleasedProviderFromRegistry(t)
	const name = "tfacc-b2a-present"
	server, _ := newDerivingBackend(t, "cld_b2a_present", name)
	resource.Test(t, resource.TestCase{Steps: b2aUpgradeSteps(t,
		b2aCloudConfig(server.URL, name, false, b2aBlockFS),
		b2aCloudConfig(server.URL, name, true, b2aAttrFS), true)})
}

// (b) file_storage omitted under both providers: state stays null and the plan is empty.
func TestAccCloudResource_BlockToAttributeAbsent(t *testing.T) {
	SkipIfNotAcceptanceTest(t)
	useReleasedProviderFromRegistry(t)
	const name = "tfacc-b2a-absent"
	server, _ := newDerivingBackend(t, "cld_b2a_absent", name)
	steps := b2aUpgradeSteps(t,
		b2aCloudConfig(server.URL, name, false, ""),
		b2aCloudConfig(server.URL, name, true, ""), false)
	steps[0].ConfigStateChecks = append(steps[0].ConfigStateChecks,
		statecheck.ExpectKnownValue(b2aAddr, tfjsonpath.New("file_storage"), knownvalue.Null()))
	steps[1].ConfigStateChecks = append(steps[1].ConfigStateChecks,
		statecheck.ExpectKnownValue(b2aAddr, tfjsonpath.New("file_storage"), knownvalue.Null()))
	resource.Test(t, resource.TestCase{Steps: steps})
}

// (c) a dynamic block with for_each = [1] becomes a conditional expression.
func TestAccCloudResource_BlockToAttributeDynamicToConditional(t *testing.T) {
	SkipIfNotAcceptanceTest(t)
	useReleasedProviderFromRegistry(t)
	const name = "tfacc-b2a-dynamic"
	server, _ := newDerivingBackend(t, "cld_b2a_dynamic", name)
	resource.Test(t, resource.TestCase{Steps: b2aUpgradeSteps(t,
		b2aCloudConfig(server.URL, name, false, b2aDynamicFS),
		b2aCloudConfig(server.URL, name, true, b2aConditionalFS), true)})
}

// (d) removal parity: removing file_storage from a present group plans the same action under
// v0.46.0 (block) and the build (attribute). Each test logs its action; the second asserts it.
func TestAccCloudResource_BlockToAttributeRemovalReleased(t *testing.T) {
	SkipIfNotAcceptanceTest(t)
	useReleasedProviderFromRegistry(t)
	const name = "tfacc-b2a-rm-old"
	server, _ := newDerivingBackend(t, "cld_b2a_rm_old", name)
	resource.Test(t, resource.TestCase{Steps: []resource.TestStep{
		{ExternalProviders: releasedV046(), Config: b2aCloudConfig(server.URL, name, false, b2aBlockFS)},
		{
			ExternalProviders: releasedV046(),
			Config:            b2aCloudConfig(server.URL, name, false, ""),
			ConfigPlanChecks: resource.ConfigPlanChecks{
				PreApply: []plancheck.PlanCheck{logPlanAction{t, "removal under v0.46.0"}},
			},
		},
	}})
}

func TestAccCloudResource_BlockToAttributeRemovalBuild(t *testing.T) {
	SkipIfNotAcceptanceTest(t)
	useReleasedProviderFromRegistry(t)
	const name = "tfacc-b2a-rm-new"
	server, _ := newDerivingBackend(t, "cld_b2a_rm_new", name)
	resource.Test(t, resource.TestCase{Steps: []resource.TestStep{
		{ExternalProviders: releasedV046(), Config: b2aCloudConfig(server.URL, name, false, b2aBlockFS)},
		{
			ProtoV6ProviderFactories: ProtoV6ProviderFactories,
			Config:                   b2aCloudConfig(server.URL, name, true, ""),
			ConfigPlanChecks: resource.ConfigPlanChecks{
				PreApply: []plancheck.PlanCheck{logPlanAction{t, "removal under build"}},
			},
		},
	}})
}

// anyscale_cloud: aws_config + object_storage on an AWS VM cloud.
func TestAccCloudResource_BlockToAttributeAWSVM(t *testing.T) {
	SkipIfNotAcceptanceTest(t)
	useReleasedProviderFromRegistry(t)
	const cloudID = "cld_b2a_cloud_aws"
	cloudJSON := fmt.Sprintf(`{"id": %q, "name": "b2a-cloud-aws", "provider": "AWS", "region": "us-east-2",
		"status": "ready", "state": "ACTIVE", "compute_stack": "VM", "is_default": false}`, cloudID)
	resourcesJSON := `[{
		"name": "default", "is_default": true, "cloud_resource_id": "cldrsrc_b2a_cloud_aws",
		"compute_stack": "VM", "region": "us-east-2",
		"aws_config": {
			"vpc_id": "vpc-b2a", "subnet_ids": ["subnet-b2a-1", "subnet-b2a-2"],
			"zones": ["us-east-2a", "us-east-2b"], "security_group_ids": ["sg-b2a"],
			"anyscale_iam_role_id": "arn:aws:iam::123456789012:role/b2a-crossaccount",
			"cluster_iam_role_id": "arn:aws:iam::123456789012:role/b2a-cluster-node",
			"cluster_instance_profile_id": "arn:aws:iam::123456789012:instance-profile/b2a-cluster-node",
			"external_id": "org_b2a-external-id"
		},
		"object_storage": {"bucket_name": "s3://b2a-bucket"}
	}]`
	server := newC3MockCloudServer(t, cloudID, cloudJSON, resourcesJSON, "cldrsrc_b2a_cloud_aws")
	cfg := testAccProviderBlock(server.URL) + `
resource "anyscale_cloud" "test" {
  name           = "b2a-cloud-aws"
  cloud_provider = "AWS"
  compute_stack  = "VM"
  region         = "us-east-2"

  aws_config = {
    vpc_id = "vpc-b2a"
    subnet_ids_to_az = {
      "subnet-b2a-1" = "us-east-2a"
      "subnet-b2a-2" = "us-east-2b"
    }
    security_group_ids          = ["sg-b2a"]
    controlplane_iam_role_arn   = "arn:aws:iam::123456789012:role/b2a-crossaccount"
    dataplane_iam_role_arn      = "arn:aws:iam::123456789012:role/b2a-cluster-node"
    cluster_instance_profile_id = "arn:aws:iam::123456789012:instance-profile/b2a-cluster-node"
    external_id                 = "org_b2a-external-id"
  }

  object_storage = {
    bucket_name = "b2a-bucket"
  }
}
`
	b2aReleasedThenBuild(t, b2aAddr, cfg)
}

// anyscale_cloud: gcp_config + object_storage on a GCP VM cloud.
func TestAccCloudResource_BlockToAttributeGCPVM(t *testing.T) {
	SkipIfNotAcceptanceTest(t)
	useReleasedProviderFromRegistry(t)
	const cloudID = "cld_b2a_cloud_gcp"
	cloudJSON := fmt.Sprintf(`{"id": %q, "name": "b2a-cloud-gcp", "provider": "GCP", "region": "us-central1",
		"status": "ready", "state": "ACTIVE", "compute_stack": "VM"}`, cloudID)
	resourcesJSON := `[{
		"name": "default", "is_default": true, "cloud_resource_id": "cldrsrc_b2a_cloud_gcp",
		"compute_stack": "VM", "region": "us-central1",
		"gcp_config": {
			"project_id": "b2a-gcp-project", "vpc_name": "b2a-vpc", "subnet_names": ["b2a-subnet-1"],
			"anyscale_service_account_email": "cp@b2a-gcp-project.iam.gserviceaccount.com",
			"cluster_service_account_email": "dp@b2a-gcp-project.iam.gserviceaccount.com"
		},
		"object_storage": {"bucket_name": "gs://b2a-gcs-bucket"}
	}]`
	server := newC3MockCloudServer(t, cloudID, cloudJSON, resourcesJSON, "cldrsrc_b2a_cloud_gcp")
	cfg := testAccProviderBlock(server.URL) + `
resource "anyscale_cloud" "test" {
  name           = "b2a-cloud-gcp"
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
`
	b2aReleasedThenBuild(t, b2aAddr, cfg)
}

// anyscale_cloud: kubernetes_config + object_storage + azure_config on an Azure Kubernetes cloud.
func TestAccCloudResource_BlockToAttributeAzureK8S(t *testing.T) {
	SkipIfNotAcceptanceTest(t)
	useReleasedProviderFromRegistry(t)
	const cloudID = "cld_b2a_cloud_azure"
	cloudJSON := fmt.Sprintf(`{"id": %q, "name": "b2a-cloud-azure", "provider": "AZURE", "region": "eastus",
		"status": "ready", "state": "ACTIVE", "compute_stack": "K8S"}`, cloudID)
	resourcesJSON := `[{
		"name": "default", "is_default": true, "cloud_resource_id": "cldrsrc_b2a_cloud_azure",
		"compute_stack": "K8S", "region": "eastus",
		"kubernetes_config": {
			"anyscale_operator_iam_identity": "11111111-2222-3333-4444-555555555555",
			"zones": ["1", "2"],
			"redis_endpoint": "redis.ray-system.svc.cluster.local:6379"
		},
		"object_storage": {"bucket_name": "abfss://ray-data@anyscaletest.dfs.core.windows.net"}
	}]`
	server := newC3MockCloudServer(t, cloudID, cloudJSON, resourcesJSON, "cldrsrc_b2a_cloud_azure")
	cfg := testAccProviderBlock(server.URL) + `
resource "anyscale_cloud" "test" {
  name           = "b2a-cloud-azure"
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
`
	b2aReleasedThenBuild(t, b2aAddr, cfg)
}
