package acctest

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/knownvalue"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/statecheck"
	"github.com/hashicorp/terraform-plugin-testing/tfjsonpath"
)

const emptyParentResourceID = "cldrsrc_emptyparent_mock"

// newEmptyParentMock serves an empty K8S parent whose primary resource only
// appears once add_resource has run, as the API does in the multi-resource
// pattern: the parent's Create lists no resources, so is_empty_cloud resolves
// true and cloud_resource_id has nothing to read yet.
func newEmptyParentMock(t *testing.T, cloudID string) *httptest.Server {
	t.Helper()
	var (
		mu       sync.Mutex
		deployed bool
	)
	cloud := fmt.Sprintf(`{"id": %q, "name": "emptyparent-mock", "provider": "AWS", "region": "us-east-2",
		"status": "ready", "state": "ACTIVE", "compute_stack": "VM", "is_k8s": true}`, cloudID)
	const emptyList = `{"results": [], "metadata": {"total": 0, "next_paging_token": null}}`
	resources := fmt.Sprintf(`{"results": [{
		"name": "primary", "is_default": true, "cloud_resource_id": %q,
		"provider": "AWS", "compute_stack": "K8S", "region": "us-east-2",
		"kubernetes_config": {
			"anyscale_operator_iam_identity": "arn:aws:iam::123456789012:role/emptyparent-operator",
			"zones": ["us-east-2a"], "redis_endpoint": ""
		},
		"object_storage": {"bucket_name": "s3://emptyparent-bucket"},
		"file_storage": null
	}], "metadata": {"total": 1, "next_paging_token": null}}`, emptyParentResourceID)

	mux := http.NewServeMux()
	mux.HandleFunc("/api/v2/clouds/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v2/clouds/" {
			http.NotFound(w, r)
			return
		}
		if r.Method == http.MethodPost {
			_, _ = fmt.Fprintf(w, `{"result": %s}`, cloud)
			return
		}
		_, _ = fmt.Fprint(w, emptyList)
	})
	mux.HandleFunc("/api/v2/clouds/"+cloudID, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodDelete {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		_, _ = fmt.Fprintf(w, `{"result": %s}`, cloud)
	})
	mux.HandleFunc("/api/v2/clouds/"+cloudID+"/resources", func(w http.ResponseWriter, _ *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if deployed {
			_, _ = fmt.Fprint(w, resources)
			return
		}
		_, _ = fmt.Fprint(w, emptyList)
	})
	mux.HandleFunc("/api/v2/clouds/"+cloudID+"/add_resource", func(w http.ResponseWriter, _ *http.Request) {
		mu.Lock()
		deployed = true
		mu.Unlock()
		_, _ = fmt.Fprintf(w, `{"result": {"name": "primary", "cloud_resource_id": %q}}`, emptyParentResourceID)
	})
	mux.HandleFunc("/api/v2/clouds/"+cloudID+"/remove_resource", func(w http.ResponseWriter, _ *http.Request) {
		mu.Lock()
		deployed = false
		mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("/api/v2/clouds/"+cloudID+"/machine_pools", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = fmt.Fprint(w, emptyList)
	})
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	return server
}

func emptyParentConfig(url string) string {
	return testAccProviderBlock(url) + `
resource "anyscale_cloud" "test" {
  name           = "emptyparent-mock"
  cloud_provider = "AWS"
  region         = "us-east-2"
  compute_stack  = "K8S"
}

resource "anyscale_cloud_resource" "test" {
  cloud_id       = anyscale_cloud.test.id
  cloud_provider = "AWS"
  name           = "primary"
  compute_stack  = "K8S"
  region         = "us-east-2"

  kubernetes_config {
    anyscale_operator_iam_identity = "arn:aws:iam::123456789012:role/emptyparent-operator"
    zones                          = ["us-east-2a"]
  }

  object_storage {
    bucket_name = "emptyparent-bucket"
  }
}
`
}

// An empty parent and its primary anyscale_cloud_resource applied together:
// the parent reads no resources at Create, so cloud_resource_id is null after
// that apply and appears on the next refresh, with nothing planned on either
// resource.
func TestAccCloudResource_EmptyParentBackfillsCloudResourceID_MockServer(t *testing.T) {
	t.Parallel()
	SkipIfNotAcceptanceTest(t)
	const cloudID = "cld_emptyparent_mock"
	server := newEmptyParentMock(t, cloudID)
	cfg := emptyParentConfig(server.URL)
	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: ProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				Config: cfg,
				ConfigStateChecks: []statecheck.StateCheck{
					statecheck.ExpectKnownValue("anyscale_cloud.test", tfjsonpath.New("is_empty_cloud"), knownvalue.Bool(true)),
					statecheck.ExpectKnownValue("anyscale_cloud.test", tfjsonpath.New("cloud_resource_id"), knownvalue.Null()),
				},
				// Create-time null is expected; the refresh in the
				// post-apply plan is what fills it.
				ExpectNonEmptyPlan: false,
			},
			{
				Config: cfg,
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{
						plancheck.ExpectResourceAction("anyscale_cloud.test", plancheck.ResourceActionNoop),
						plancheck.ExpectResourceAction("anyscale_cloud_resource.test", plancheck.ResourceActionNoop),
					},
				},
				ConfigStateChecks: []statecheck.StateCheck{
					statecheck.ExpectKnownValue("anyscale_cloud.test", tfjsonpath.New("cloud_resource_id"), knownvalue.StringExact(emptyParentResourceID)),
					statecheck.ExpectKnownValue("anyscale_cloud.test", tfjsonpath.New("is_empty_cloud"), knownvalue.Bool(true)),
				},
			},
		},
	})
}

// The all-in-one pattern is unchanged: the cloud's own resource fills
// cloud_resource_id at Create and a later refresh leaves it alone.
func TestAccCloudResource_AllInOneKeepsCloudResourceID_MockServer(t *testing.T) {
	t.Parallel()
	SkipIfNotAcceptanceTest(t)
	const cloudID = "cld_allinone_rid_mock"
	cloudJSON := fmt.Sprintf(`{
		"id": %q, "name": "allinone-rid-mock", "provider": "AWS", "region": "us-east-2",
		"status": "ready", "state": "ACTIVE", "compute_stack": "VM"
	}`, cloudID)
	resourcesJSON := `[{
		"name": "default", "is_default": true, "cloud_resource_id": "cldrsrc_mock_default",
		"compute_stack": "VM", "region": "us-east-2",
		"aws_config": {
			"vpc_id": "vpc-real123",
			"subnet_ids": ["subnet-real1"],
			"zones": ["us-east-2a"],
			"security_group_ids": ["sg-real1"],
			"anyscale_iam_role_id": "arn:aws:iam::123456789012:role/real-crossaccount",
			"cluster_iam_role_id": "arn:aws:iam::123456789012:role/real-cluster-node",
			"external_id": "org_real-external-id"
		},
		"object_storage": {"bucket_name": "s3://real-bucket-name"}
	}]`
	server := newC3MockCloudServer(t, cloudID, cloudJSON, resourcesJSON, "cldrsrc_mock_default")
	cfg := testAccProviderBlock(server.URL) + `
resource "anyscale_cloud" "test" {
  name           = "allinone-rid-mock"
  cloud_provider = "AWS"
  compute_stack  = "VM"
  region         = "us-east-2"

  aws_config {
    vpc_id = "vpc-real123"
    subnet_ids_to_az = {
      "subnet-real1" = "us-east-2a"
    }
    security_group_ids        = ["sg-real1"]
    controlplane_iam_role_arn = "arn:aws:iam::123456789012:role/real-crossaccount"
    dataplane_iam_role_arn    = "arn:aws:iam::123456789012:role/real-cluster-node"
    external_id               = "org_real-external-id"
  }

  object_storage {
    bucket_name = "real-bucket-name"
  }
}
`
	check := statecheck.ExpectKnownValue("anyscale_cloud.test", tfjsonpath.New("cloud_resource_id"), knownvalue.StringExact("cldrsrc_mock_default"))
	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: ProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				Config:            cfg,
				ConfigStateChecks: []statecheck.StateCheck{check, statecheck.ExpectKnownValue("anyscale_cloud.test", tfjsonpath.New("is_empty_cloud"), knownvalue.Bool(false))},
			},
			{
				Config: cfg,
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()},
				},
				ConfigStateChecks: []statecheck.StateCheck{check},
			},
		},
	})
}
