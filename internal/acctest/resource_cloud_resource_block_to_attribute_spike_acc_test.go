package acctest

// Gate 2 spike: converting anyscale_cloud_resource's object_storage from a
// SingleNestedBlock to a SingleNestedAttribute. Evidence only; see the PR.
//
// Question 1: does state written by the released provider (block schema)
// carry over to the attribute schema with NO schema-version bump and NO state
// upgrader, and plan empty?
// Question 2: do import recovery (Test A) and planning against the recovered
// shape (Test B) still behave on the attribute?

import (
	"fmt"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
)

const spikeReleasedVersion = "0.46.0"

func spikeCloudResourceFixture(t *testing.T, slug string) (cloudID, resName string, serverURL string) {
	t.Helper()
	cloudID = "cld_" + slug
	resName = "res-" + slug
	cloudJSON := fmt.Sprintf(`{
		"id": %[1]q, "name": %[1]q, "provider": "GCP", "region": "us-central1",
		"status": "ready", "state": "ACTIVE", "compute_stack": "K8S", "is_default": false
	}`, cloudID)
	resourcesJSON := fmt.Sprintf(`[{
		"name": %q, "is_default": false, "cloud_resource_id": "cldrsrc_%s", "provider": "GCP",
		"compute_stack": "K8S", "region": "us-central1",
		"kubernetes_config": {
			"anyscale_operator_iam_identity": "spike-operator@my-gcp-project.iam.gserviceaccount.com",
			"zones": ["us-central1-a"]
		},
		"object_storage": {"bucket_name": "gs://spike-gcs", "region": null}
	}]`, resName, slug)
	server := newCloudResourceMockServer(t, cloudID, cloudJSON, resourcesJSON, "cldrsrc_"+slug, resName)
	return cloudID, resName, server.URL
}

func spikeConfig(serverURL, cloudID, resName, objectStorage string) string {
	return testAccProviderBlock(serverURL) + fmt.Sprintf(`
resource "anyscale_cloud_resource" "test" {
  cloud_id      = %[1]q
  name          = %[2]q
  cloud_provider = "GCP"
  compute_stack = "K8S"
  region        = "us-central1"

  kubernetes_config {
    anyscale_operator_iam_identity = "spike-operator@my-gcp-project.iam.gserviceaccount.com"
    zones                          = ["us-central1-a"]
  }

  %[3]s
}
`, cloudID, resName, objectStorage)
}

// Released v0.46.0 writes state with the block; the current build reads it
// with the attribute schema (Version unchanged, no upgrader) and plans empty.
func TestAccCloudResourceResource_SpikeObjectStorageBlockToAttributeUpgrade(t *testing.T) {
	SkipIfNotAcceptanceTest(t)
	useReleasedProviderFromRegistry(t)
	cloudID, resName, url := spikeCloudResourceFixture(t, "spike_upgrade")

	blockCfg := spikeConfig(url, cloudID, resName, `object_storage {
    bucket_name = "spike-gcs"
  }`)
	attrCfg := spikeConfig(url, cloudID, resName, `object_storage = {
    bucket_name = "spike-gcs"
  }`)

	resource.Test(t, resource.TestCase{
		Steps: []resource.TestStep{
			{
				ExternalProviders: map[string]resource.ExternalProvider{
					"anyscale": {Source: "anyscale/anyscale", VersionConstraint: spikeReleasedVersion},
				},
				Config: blockCfg,
				Check:  resource.TestCheckResourceAttr("anyscale_cloud_resource.test", "object_storage.bucket_name", "spike-gcs"),
			},
			{
				ProtoV6ProviderFactories: ProtoV6ProviderFactories,
				Config:                   attrCfg,
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{
						plancheck.ExpectEmptyPlan(),
						plancheck.ExpectResourceAction("anyscale_cloud_resource.test", plancheck.ResourceActionNoop),
					},
				},
				Check: resource.TestCheckResourceAttr("anyscale_cloud_resource.test", "object_storage.bucket_name", "spike-gcs"),
			},
		},
	})
}

// Test A: what import recovers on the attribute shape (cold import, so the
// check sees the real imported values), then the persisted import state plans
// clean against attribute-syntax config.
func TestAccCloudResourceResource_SpikeObjectStorageAttributeImportRecovery(t *testing.T) {
	SkipIfNotAcceptanceTest(t)
	cloudID, resName, url := spikeCloudResourceFixture(t, "spike_import")
	cfg := spikeConfig(url, cloudID, resName, `object_storage = {
    bucket_name = "spike-gcs"
  }`)

	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: ProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				Config:             cfg,
				ResourceName:       "anyscale_cloud_resource.test",
				ImportState:        true,
				ImportStateId:      cloudID + ":" + resName,
				ImportStatePersist: true,
				ImportStateCheck: func(states []*terraform.InstanceState) error {
					if len(states) != 1 {
						return fmt.Errorf("expected 1 imported state, got %d", len(states))
					}
					a := states[0].Attributes
					if got := a["object_storage.bucket_name"]; got != "gs://spike-gcs" {
						return fmt.Errorf("imported object_storage.bucket_name = %q, want gs://spike-gcs", got)
					}
					if got, ok := a["object_storage.region"]; ok && got != "" {
						return fmt.Errorf("imported object_storage.region = %q, want null", got)
					}
					return nil
				},
			},
			{
				// Plan against the persisted import state: PlanOnly fails on any
				// diff, so passing means no replace and no change.
				Config:   cfg,
				PlanOnly: true,
			},
		},
	})
}

// Test B: two Config-only steps, which carry state forward. Step 1 leaves the
// optional region unset (the shape import recovers); step 2 declares it as the
// cloud's own region. Must be an in-place update at most, never a replace.
func TestAccCloudResourceResource_SpikeObjectStorageAttributePlansNoReplace(t *testing.T) {
	SkipIfNotAcceptanceTest(t)
	cloudID, resName, url := spikeCloudResourceFixture(t, "spike_planb")
	omitted := spikeConfig(url, cloudID, resName, `object_storage = {
    bucket_name = "spike-gcs"
  }`)
	declared := spikeConfig(url, cloudID, resName, `object_storage = {
    bucket_name = "spike-gcs"
    region      = "us-central1"
  }`)

	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: ProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{Config: omitted},
			{
				Config: declared,
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{
						plancheck.ExpectResourceAction("anyscale_cloud_resource.test", plancheck.ResourceActionUpdate),
					},
				},
			},
		},
	})
}
