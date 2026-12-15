package acctest

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
)

// TestAccCloudResource_AWS_EmptyK8SCloud creates only a cloud record (no
// infrastructure) with compute_stack = "K8S", the parent of a split layout
// whose resources attach later. The API stores is_k8s at creation and reports
// compute_stack as VM for a cloud with no resources, so this proves against the
// real API that the provider reads K8S back and plans no replacement. The raw
// GET values are logged for the record.
func TestAccCloudResource_AWS_EmptyK8SCloud(t *testing.T) {
	SkipIfNotAcceptanceTest(t)

	cloudName := UniqueName(t, "cloud-k8s-empty")
	cfg := fmt.Sprintf(`
resource "anyscale_cloud" "test" {
  name           = %q
  cloud_provider = "AWS"
  region         = "us-east-2"
  compute_stack  = "K8S"
}
`, cloudName)

	resource.Test(t, resource.TestCase{
		PreCheck:                 func() { PreCheck(t) },
		ProtoV6ProviderFactories: ProtoV6ProviderFactories,
		CheckDestroy:             testAccCheckCloudDestroy,
		Steps: []resource.TestStep{
			{
				Config: cfg,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("anyscale_cloud.test", "compute_stack", "K8S"),
					resource.TestCheckResourceAttr("anyscale_cloud.test", "is_empty_cloud", "true"),
					func(s *terraform.State) error {
						rs, ok := s.RootModule().Resources["anyscale_cloud.test"]
						if !ok {
							return fmt.Errorf("anyscale_cloud.test not in state")
						}
						client, err := GetTestClient()
						if err != nil {
							return err
						}
						resp, err := client.DoRequest(context.Background(), "GET", "/api/v2/clouds/"+rs.Primary.ID, nil)
						if err != nil {
							return err
						}
						defer func() { _ = resp.Body.Close() }()
						body, err := io.ReadAll(resp.Body)
						if err != nil {
							return err
						}
						if resp.StatusCode != http.StatusOK {
							return fmt.Errorf("GET cloud: status %d", resp.StatusCode)
						}
						var got struct {
							Result struct {
								IsK8s        *bool   `json:"is_k8s"`
								ComputeStack *string `json:"compute_stack"`
							} `json:"result"`
						}
						if err := json.Unmarshal(body, &got); err != nil {
							return err
						}
						t.Logf("GET /api/v2/clouds/{id}: is_k8s=%s compute_stack=%s",
							fmtPtr(got.Result.IsK8s), fmtPtr(got.Result.ComputeStack))
						if got.Result.IsK8s == nil || !*got.Result.IsK8s {
							return fmt.Errorf("API did not store is_k8s=true")
						}
						return nil
					},
				),
			},
			{
				// Refresh and plan the existing parent: no replacement.
				Config: cfg,
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()},
				},
			},
		},
	})
}

func fmtPtr[T any](p *T) string {
	if p == nil {
		return "<absent>"
	}
	return fmt.Sprint(*p)
}
