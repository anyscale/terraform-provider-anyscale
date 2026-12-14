package acctest

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
)

// k8sParentMock serves a split-layout cloud: an empty parent plus one K8S
// resource attached as its primary. Each cloud POST mints a new id and records
// the request body, so a recreate is visible. The cloud's own compute_stack
// reads VM (the API derives it from the primary resource, and the parent's
// stored is_k8s follows the create request), while the resource list reports
// the K8S primary.
type k8sParentMock struct {
	mu        sync.Mutex
	seq       int
	posts     []map[string]any
	clouds    map[string]bool // cloud id -> stored is_k8s
	names     map[string]string
	resources map[string]map[string]any // cloud id -> add_resource body
	removed   int
}

func newK8SParentMock(t *testing.T) (*httptest.Server, *k8sParentMock) {
	t.Helper()
	s := &k8sParentMock{
		clouds:    map[string]bool{},
		names:     map[string]string{},
		resources: map[string]map[string]any{},
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		defer s.mu.Unlock()
		path := strings.TrimPrefix(r.URL.Path, "/api/v2/clouds")
		if path == "" {
			if r.Method == http.MethodPost {
				var body map[string]any
				raw, _ := io.ReadAll(r.Body)
				_ = json.Unmarshal(raw, &body)
				s.posts = append(s.posts, body)
				s.seq++
				id := fmt.Sprintf("cld_k8sparent_%d", s.seq)
				s.clouds[id], _ = body["is_k8s"].(bool)
				s.names[id], _ = body["name"].(string)
				_, _ = fmt.Fprintf(w, `{"result": %s}`, s.cloudJSON(id))
				return
			}
			_, _ = fmt.Fprint(w, `{"results": [], "metadata": {"total": 0, "next_paging_token": null}}`)
			return
		}
		parts := strings.Split(strings.TrimPrefix(path, "/"), "/")
		id := parts[0]
		if _, ok := s.clouds[id]; !ok {
			http.Error(w, `{"error": "not found"}`, http.StatusNotFound)
			return
		}
		sub := ""
		if len(parts) > 1 {
			sub = parts[1]
		}
		switch {
		case sub == "" && r.Method == http.MethodDelete:
			delete(s.clouds, id)
			delete(s.resources, id)
			w.WriteHeader(http.StatusNoContent)
		case sub == "":
			_, _ = fmt.Fprintf(w, `{"result": %s}`, s.cloudJSON(id))
		case sub == "add_resource":
			var body map[string]any
			raw, _ := io.ReadAll(r.Body)
			_ = json.Unmarshal(raw, &body)
			s.resources[id] = body
			_, _ = fmt.Fprint(w, `{"result": {"name": "k8s-primary", "cloud_resource_id": "cldrsrc_k8sparent"}}`)
		case sub == "remove_resource":
			delete(s.resources, id)
			s.removed++
			w.WriteHeader(http.StatusNoContent)
		case sub == "resources":
			if _, ok := s.resources[id]; !ok {
				_, _ = fmt.Fprint(w, `{"results": [], "metadata": {"total": 0, "next_paging_token": null}}`)
				return
			}
			_, _ = fmt.Fprint(w, `{"results": [{
				"name": "k8s-primary", "is_default": true, "cloud_resource_id": "cldrsrc_k8sparent",
				"provider": "AWS", "compute_stack": "K8S", "region": "us-west-2",
				"kubernetes_config": {"anyscale_operator_iam_identity": "arn:aws:iam::123456789012:role/op", "zones": [], "redis_endpoint": ""},
				"object_storage": {"bucket_name": "s3://k8sparent-bucket"},
				"file_storage": null, "operator_status": null, "operator_status_details": null
			}], "metadata": {"total": 1, "next_paging_token": null}}`)
		default:
			_, _ = fmt.Fprint(w, `{"results": [], "metadata": {"total": 0, "next_paging_token": null}}`)
		}
	}))
	t.Cleanup(server.Close)
	return server, s
}

func (s *k8sParentMock) cloudJSON(id string) string {
	return fmt.Sprintf(`{"id": %q, "name": %q, "provider": "AWS", "region": "us-west-2",
		"status": "ready", "state": "ACTIVE", "compute_stack": "VM", "is_k8s": %t}`, id, s.names[id], s.clouds[id])
}

func k8sParentConfig(url string, parentStack bool) string {
	stack := ""
	if parentStack {
		stack = `compute_stack  = "K8S"`
	}
	return testAccProviderBlock(url) + fmt.Sprintf(`
resource "anyscale_cloud" "test" {
  name           = "k8sparent-mock"
  cloud_provider = "AWS"
  region         = "us-west-2"
  %s
}

resource "anyscale_cloud_resource" "test" {
  cloud_id       = anyscale_cloud.test.id
  name           = "k8s-primary"
  cloud_provider = "AWS"
  region         = "us-west-2"
  compute_stack  = "K8S"

  kubernetes_config {
    anyscale_operator_iam_identity = "arn:aws:iam::123456789012:role/op"
  }

  object_storage {
    bucket_name = "s3://k8sparent-bucket"
  }
}
`, stack)
}

// TestAccCloudResource_K8SParentAddedComputeStackRemediationResource: a parent
// created before the is_k8s fix has is_k8s=false and an unset compute_stack. A
// K8S primary resource is attached. Adding compute_stack = "K8S" to the parent
// afterwards must not plan a replacement, and a forced recreate (taint) must
// send is_k8s=true and re-attach the primary resource to the new cloud.
func TestAccCloudResource_K8SParentAddedComputeStackRemediationResource(t *testing.T) {
	SkipIfNotAcceptanceTest(t)
	server, mock := newK8SParentMock(t)
	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: ProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				Config: k8sParentConfig(server.URL, false),
				Check: func(*terraform.State) error {
					mock.mu.Lock()
					defer mock.mu.Unlock()
					if len(mock.posts) != 1 || mock.posts[0]["is_k8s"] != false {
						return fmt.Errorf("step 1: want one cloud POST with is_k8s=false, got %v", mock.posts)
					}
					return nil
				},
			},
			{
				Config: k8sParentConfig(server.URL, true),
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{
						plancheck.ExpectResourceAction("anyscale_cloud.test", plancheck.ResourceActionNoop),
						plancheck.ExpectResourceAction("anyscale_cloud_resource.test", plancheck.ResourceActionNoop),
					},
				},
				Check: resource.TestCheckResourceAttr("anyscale_cloud.test", "compute_stack", "K8S"),
			},
			{
				Taint:  []string{"anyscale_cloud.test"},
				Config: k8sParentConfig(server.URL, true),
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{
						plancheck.ExpectResourceAction("anyscale_cloud.test", plancheck.ResourceActionReplace),
						plancheck.ExpectResourceAction("anyscale_cloud_resource.test", plancheck.ResourceActionReplace),
					},
				},
				Check: func(*terraform.State) error {
					mock.mu.Lock()
					defer mock.mu.Unlock()
					if len(mock.posts) != 2 {
						return fmt.Errorf("step 3: want 2 cloud POSTs, got %d", len(mock.posts))
					}
					t.Logf("recreate POST body: %v; remove_resource calls: %d", mock.posts[1], mock.removed)
					if mock.posts[1]["is_k8s"] != true {
						return fmt.Errorf("step 3: recreated cloud POST is_k8s = %v, want true", mock.posts[1]["is_k8s"])
					}
					if len(mock.resources) != 1 {
						return fmt.Errorf("step 3: want the primary resource re-attached, have %d", len(mock.resources))
					}
					return nil
				},
			},
		},
	})
}
