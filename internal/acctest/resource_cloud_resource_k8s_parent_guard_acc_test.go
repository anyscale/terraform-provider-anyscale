package acctest

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
)

// k8sParentMock serves a parent cloud with the wire shape the API returns:
// is_k8s is the flag stored at creation, compute_stack is derived from the
// resources (VM while there are none), and each resource carries its provider.
// It counts add_resource calls so a refused create can be shown to write nothing.
type k8sParentMock struct {
	server *httptest.Server
	mu     sync.Mutex
	adds   int
	// addBody overrides the resource add_resource returns (default: a K8S one).
	addBody string
}

func (m *k8sParentMock) addCount() int { m.mu.Lock(); defer m.mu.Unlock(); return m.adds }

// existing is the JSON of resources already on the parent, comma-separated.
func newK8sParentMock(t *testing.T, isK8s bool, existing string) *k8sParentMock {
	t.Helper()
	const id = "cld_k8sparent_mock"
	m := &k8sParentMock{}
	var added string
	stack := func() string {
		if existing == "" && added == "" {
			return "VM"
		}
		return "K8S"
	}
	resources := func() string {
		parts := []string{}
		for _, r := range []string{existing, added} {
			if r != "" {
				parts = append(parts, r)
			}
		}
		return strings.Join(parts, ",")
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v2/clouds/"+id, func(w http.ResponseWriter, _ *http.Request) {
		m.mu.Lock()
		defer m.mu.Unlock()
		_, _ = fmt.Fprintf(w, `{"result": {"id": %q, "name": "k8sparent-mock", "provider": "AWS", "region": "us-west-2",
			"status": "ready", "state": "ACTIVE", "compute_stack": %q, "is_k8s": %t}}`, id, stack(), isK8s)
	})
	mux.HandleFunc("/api/v2/clouds/"+id+"/resources", func(w http.ResponseWriter, _ *http.Request) {
		m.mu.Lock()
		defer m.mu.Unlock()
		_, _ = fmt.Fprintf(w, `{"results": [%s], "metadata": {"total": 0, "next_paging_token": null}}`, resources())
	})
	mux.HandleFunc("/api/v2/clouds/"+id+"/add_resource", func(w http.ResponseWriter, _ *http.Request) {
		m.mu.Lock()
		defer m.mu.Unlock()
		m.adds++
		added = `{"name": "k8s-extra", "cloud_resource_id": "cldrsrc_k8sextra", "provider": "AWS", "compute_stack": "K8S",
			"region": "us-west-2", "networking_mode": "PUBLIC",
			"kubernetes_config": {"anyscale_operator_iam_identity": "arn:aws:iam::123456789012:role/op", "zones": ["us-west-2a"]},
			"object_storage": {"bucket_name": "s3://k8s-bucket"}}`
		if m.addBody != "" {
			added = m.addBody
		}
		_, _ = fmt.Fprintf(w, `{"result": %s}`, added)
	})
	mux.HandleFunc("/api/v2/clouds/"+id+"/remove_resource", func(w http.ResponseWriter, _ *http.Request) {
		m.mu.Lock()
		defer m.mu.Unlock()
		added = ""
		w.WriteHeader(http.StatusNoContent)
	})
	m.server = httptest.NewServer(mux)
	t.Cleanup(m.server.Close)
	return m
}

const k8sGuardResourceConfig = `
resource "anyscale_cloud_resource" "k8s" {
  cloud_id       = "cld_k8sparent_mock"
  name           = "k8s-extra"
  cloud_provider = "AWS"
  region         = "us-west-2"
  compute_stack  = "K8S"

  kubernetes_config {
    anyscale_operator_iam_identity = "arn:aws:iam::123456789012:role/op"
    zones                          = ["us-west-2a"]
  }

  object_storage {
    bucket_name = "k8s-bucket"
  }
}
`

func runK8sGuard(t *testing.T, m *k8sParentMock, expectErr *regexp.Regexp) {
	t.Helper()
	runGuardConfig(t, m, k8sGuardResourceConfig, expectErr)
}

func runGuardConfig(t *testing.T, m *k8sParentMock, config string, expectErr *regexp.Regexp) {
	t.Helper()
	runGuardConfigForbidding(t, m, config, expectErr, nil)
}

// forbid, when set, must NOT match the error text: ExpectError can only
// assert presence, so the check runs in ErrorCheck, which sees the raw error.
func runGuardConfigForbidding(t *testing.T, m *k8sParentMock, config string, expectErr, forbid *regexp.Regexp) {
	t.Helper()
	step := resource.TestStep{Config: testAccProviderBlock(m.server.URL) + config}
	tc := resource.TestCase{ProtoV6ProviderFactories: ProtoV6ProviderFactories}
	switch {
	case forbid != nil:
		tc.ErrorCheck = func(err error) error {
			if err == nil {
				return nil
			}
			if !expectErr.MatchString(err.Error()) {
				return fmt.Errorf("error did not match %v: %w", expectErr, err)
			}
			if forbid.MatchString(err.Error()) {
				return fmt.Errorf("error must not match %v: %w", forbid, err)
			}
			return nil
		}
	case expectErr != nil:
		step.ExpectError = expectErr
	}
	tc.Steps = []resource.TestStep{step}
	resource.Test(t, tc)
}

// An empty parent created without is_k8s must refuse a K8S resource before any write.
func TestAccCloudResource_K8SOnNonK8SEmptyParentRefused(t *testing.T) {
	t.Parallel()
	SkipIfNotAcceptanceTest(t)
	m := newK8sParentMock(t, false, "")
	// An empty parent has no machine-pool resources to remove, so the \"also removes its machine-pool\" clause must be absent
	// (the base text mentions machine-pool, so forbid the clause, not the word).
	runGuardConfigForbidding(t, m, k8sGuardResourceConfig,
		regexp.MustCompile(`(?s)Needs a Kubernetes Parent Cloud.*Review\s+the\s+replacement\s+plan`),
		regexp.MustCompile(`(?s)also\s+removes\s+its\s+machine-pool`))
	if n := m.addCount(); n != 0 {
		t.Fatalf("add_resource was called %d time(s); the guard must refuse before any write", n)
	}
}

// A PCP-only parent has no primary yet, so the K8S resource would become it: refused.
func TestAccCloudResource_K8SOnPCPOnlyParentRefused(t *testing.T) {
	t.Parallel()
	SkipIfNotAcceptanceTest(t)
	m := newK8sParentMock(t, false, `{"name": "pool", "cloud_resource_id": "cldrsrc_pcp", "provider": "PCP", "compute_stack": "VM"}`)
	runK8sGuard(t, m, regexp.MustCompile(`(?s)Needs a Kubernetes Parent Cloud.*also\s+removes\s+its\s+machine-pool \(PCP\)\s+resources`))
	if n := m.addCount(); n != 0 {
		t.Fatalf("add_resource was called %d time(s)", n)
	}
}

// A parent already holding a VM resource is the mixed-stack case: allowed.
func TestAccCloudResource_K8SAddedToMixedStackParentAllowed(t *testing.T) {
	t.Parallel()
	SkipIfNotAcceptanceTest(t)
	m := newK8sParentMock(t, false, `{"name": "default", "cloud_resource_id": "cldrsrc_vm", "provider": "AWS", "compute_stack": "VM", "is_default": true, "region": "us-west-2"}`)
	runK8sGuard(t, m, nil)
	if n := m.addCount(); n != 1 {
		t.Fatalf("add_resource called %d time(s), want 1", n)
	}
}

// A parent created with is_k8s = true is the intended shape: allowed.
func TestAccCloudResource_K8SOnK8SParentAllowed(t *testing.T) {
	t.Parallel()
	SkipIfNotAcceptanceTest(t)
	m := newK8sParentMock(t, true, "")
	runK8sGuard(t, m, nil)
	if n := m.addCount(); n != 1 {
		t.Fatalf("add_resource called %d time(s), want 1", n)
	}
}

// A non-K8S resource is never subject to the K8S parent guard, even on an
// empty parent with is_k8s = false.
func TestAccCloudResource_VMOnNonK8SEmptyParentAllowedResource(t *testing.T) {
	t.Parallel()
	SkipIfNotAcceptanceTest(t)
	m := newK8sParentMock(t, false, "")
	m.addBody = `{"name": "vm-extra", "cloud_resource_id": "cldrsrc_vmextra", "provider": "AWS", "compute_stack": "VM",
		"region": "us-west-2", "networking_mode": "PUBLIC",
		"aws_config": {"vpc_id": "vpc-guard", "subnet_ids": ["subnet-guard"], "security_group_ids": ["sg-guard"],
			"anyscale_iam_role_id": "arn:aws:iam::123456789012:role/cp", "cluster_iam_role_id": "arn:aws:iam::123456789012:role/dp",
			"external_id": "guard-ext"},
		"object_storage": {"bucket_name": "s3://vm-bucket"}}`
	runGuardConfig(t, m, vmGuardResourceConfig, nil)
	if n := m.addCount(); n != 1 {
		t.Fatalf("add_resource called %d time(s), want 1", n)
	}
}

const vmGuardResourceConfig = `
resource "anyscale_cloud_resource" "vm" {
  cloud_id       = "cld_k8sparent_mock"
  name           = "vm-extra"
  cloud_provider = "AWS"
  region         = "us-west-2"
  compute_stack  = "VM"

  aws_config {
    vpc_id = "vpc-guard"
    subnet_ids_to_az = {
      "subnet-guard" = "us-west-2a"
    }
    security_group_ids        = ["sg-guard"]
    controlplane_iam_role_arn = "arn:aws:iam::123456789012:role/cp"
    dataplane_iam_role_arn    = "arn:aws:iam::123456789012:role/dp"
    external_id               = "guard-ext"
  }

  object_storage {
    bucket_name = "vm-bucket"
  }
}
`
