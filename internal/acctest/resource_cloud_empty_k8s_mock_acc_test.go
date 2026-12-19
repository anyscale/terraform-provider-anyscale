package acctest

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
)

// emptyCloudMock serves an empty cloud the way the API does: is_k8s is stored
// from the create request and never changes, and compute_stack is derived from
// the (absent) primary resource, so it reads VM whatever the cloud was created as.
func newEmptyCloudMock(t *testing.T) (*httptest.Server, func() bool) {
	t.Helper()
	return newEmptyCloudMockFailing(t, nil)
}

// newEmptyCloudMockFailing is newEmptyCloudMock with a switch that makes the
// resource list answer 500 while set.
func newEmptyCloudMockFailing(t *testing.T, failList *atomic.Bool) (*httptest.Server, func() bool) {
	t.Helper()
	const id = "cld_emptyk8s_mock"
	var (
		mu    sync.Mutex
		isK8s bool
		name  string
	)
	cloud := func() string {
		return fmt.Sprintf(`{"id": %q, "name": %q, "provider": "AWS", "region": "us-west-2",
			"status": "ready", "state": "ACTIVE", "compute_stack": "VM", "is_k8s": %t}`, id, name, isK8s)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v2/clouds/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v2/clouds/" {
			http.NotFound(w, r)
			return
		}
		mu.Lock()
		defer mu.Unlock()
		switch r.Method {
		case http.MethodPost:
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			isK8s, _ = body["is_k8s"].(bool)
			name, _ = body["name"].(string)
			_, _ = fmt.Fprintf(w, `{"result": %s}`, cloud())
		default:
			_, _ = fmt.Fprint(w, `{"results": [], "metadata": {"total": 0, "next_paging_token": null}}`)
		}
	})
	mux.HandleFunc("/api/v2/clouds/"+id, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if r.Method == http.MethodDelete {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		_, _ = fmt.Fprintf(w, `{"result": %s}`, cloud())
	})
	mux.HandleFunc("/api/v2/clouds/"+id+"/resources", func(w http.ResponseWriter, _ *http.Request) {
		if failList != nil && failList.Load() {
			http.Error(w, `{"error": "unavailable"}`, http.StatusInternalServerError)
			return
		}
		_, _ = fmt.Fprint(w, `{"results": [], "metadata": {"total": 0, "next_paging_token": null}}`)
	})
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	return server, func() bool { mu.Lock(); defer mu.Unlock(); return isK8s }
}

func emptyCloudConfig(url, stack string) string {
	return testAccProviderBlock(url) + fmt.Sprintf(`
resource "anyscale_cloud" "test" {
  name           = "emptyk8s-mock"
  cloud_provider = "AWS"
  region         = "us-west-2"
  compute_stack  = %q
}
`, stack)
}

// TestAccCloudResource_EmptyK8SParentKeepsComputeStackResource: a K8S parent
// created ahead of its resources (the state after a partial apply, where the
// child failed) reads compute_stack from is_k8s, so refresh and plan do not
// turn it into a replacement of the parent.
func TestAccCloudResource_EmptyK8SParentKeepsComputeStackResource(t *testing.T) {
	t.Parallel()
	SkipIfNotAcceptanceTest(t)
	server, created := newEmptyCloudMock(t)
	cfg := emptyCloudConfig(server.URL, "K8S")
	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: ProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				Config: cfg,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("anyscale_cloud.test", "compute_stack", "K8S"),
					func(*terraform.State) error {
						if !created() {
							return fmt.Errorf("create did not send is_k8s=true")
						}
						return nil
					},
				),
			},
			{
				// A fresh refresh and plan of the existing parent.
				Config: cfg,
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()},
				},
			},
		},
	})
}

// A VM parent reads VM and stays put.
func TestAccCloudResource_EmptyVMParentReadsVMResource(t *testing.T) {
	t.Parallel()
	SkipIfNotAcceptanceTest(t)
	server, created := newEmptyCloudMock(t)
	cfg := emptyCloudConfig(server.URL, "VM")
	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: ProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				Config: cfg,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("anyscale_cloud.test", "compute_stack", "VM"),
					func(*terraform.State) error {
						if created() {
							return fmt.Errorf("a VM cloud was created with is_k8s=true")
						}
						return nil
					},
				),
			},
			{
				Config: cfg,
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()},
				},
			},
		},
	})
}

// A transient resource-list failure must not move an empty K8S parent to the
// API's VM: the refresh keeps the prior compute_stack, so the plan is empty.
func TestAccCloudResource_EmptyK8SParentListFailureKeepsComputeStackResource(t *testing.T) {
	t.Parallel()
	SkipIfNotAcceptanceTest(t)
	var failList atomic.Bool
	server, _ := newEmptyCloudMockFailing(t, &failList)
	cfg := emptyCloudConfig(server.URL, "K8S")
	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: ProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{Config: cfg},
			{
				PreConfig: func() { failList.Store(true) },
				Config:    cfg,
				Check:     resource.TestCheckResourceAttr("anyscale_cloud.test", "compute_stack", "K8S"),
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()},
				},
			},
			{
				PreConfig: func() { failList.Store(false) },
				Config:    cfg,
			},
		},
	})
}
