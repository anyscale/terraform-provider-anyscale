package provider

import (
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

// TestCloudResourceCreate_SendsIsK8sPerComputeStack covers the cloud POST. The
// backend stores is_k8s once at creation and branches on it (per-cloud DNS,
// session and dashboard queries); no API changes it afterwards, so a Kubernetes
// cloud created with the default false stays non-Kubernetes for good. The
// request must carry is_k8s=true exactly for compute_stack K8S, and always
// carry the key, as the CLI's register path does.
func TestCloudResourceCreate_SendsIsK8sPerComputeStack(t *testing.T) {
	k8s := func(provider, region string) func(t *testing.T) CloudResourceModel {
		return func(t *testing.T) CloudResourceModel {
			p := preflightPlan(t, "tfacc-isk8s", provider, "K8S", region)
			p.KubernetesConfig = preflightK8SConfig(t)
			p.ObjectStorage = preflightObject(t, objectStorageAttrTypes(), map[string]attr.Value{
				"bucket_name": types.StringValue("s3://tfacc-bucket"),
			})
			return p
		}
	}
	cases := []struct {
		name      string
		plan      func(t *testing.T) CloudResourceModel
		wantIsK8s bool
		wantStack string // "" means the key must be absent
	}{
		{"AWS K8S", k8s("AWS", "us-east-2"), true, "K8S"},
		{"GCP K8S", k8s("GCP", "us-central1"), true, "K8S"},
		{
			name: "AWS VM",
			plan: func(t *testing.T) CloudResourceModel {
				p := preflightPlan(t, "tfacc-isk8s", "AWS", "VM", "us-east-2")
				p.AWSConfig = preflightAWSConfig(t)
				return p
			},
			wantStack: "VM",
		},
		{
			// An empty cloud has no compute stack yet; it is created non-Kubernetes.
			name: "empty cloud",
			plan: func(t *testing.T) CloudResourceModel {
				p := preflightPlan(t, "tfacc-isk8s", "AWS", "", "")
				p.ComputeStack, p.Region = types.StringNull(), types.StringNull()
				return p
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			server, bodies := createBodyServer(t)
			r := &CloudResource{client: NewClientWithToken(server.URL, "test-token")}
			_, diags := runCloudResourceCreate(t, r, tc.plan(t))

			got := bodies()
			if len(got) != 1 {
				t.Fatalf("POST /api/v2/clouds count = %d, want 1; diags: %v", len(got), diags)
			}
			if v, present := got[0]["is_k8s"]; !present || v != tc.wantIsK8s {
				t.Errorf("is_k8s = %v (present=%v), want %v always present", v, present, tc.wantIsK8s)
			}
			stack, present := got[0]["compute_stack"]
			switch {
			case tc.wantStack == "" && present:
				t.Errorf("compute_stack = %v, want the key absent", stack)
			case tc.wantStack != "" && stack != tc.wantStack:
				t.Errorf("compute_stack = %v (present=%v), want %q", stack, present, tc.wantStack)
			}
		})
	}
}
