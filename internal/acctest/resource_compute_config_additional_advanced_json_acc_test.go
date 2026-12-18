package acctest

// additional_resources[].advanced_instance_config is a plain string nested in
// a list, so it has no schema-level JSON validation. A value that is not a
// JSON object used to be silently dropped from the request: nothing was sent,
// no error was returned, and because the field is write-only state kept the
// configuration, so every later plan looked clean. It must fail the apply with
// a parse error naming the field instead.

import (
	"fmt"
	"regexp"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
)

func additionalAdvancedInstanceConfigConfig(serverURL, name, value string) string {
	return testAccProviderBlock(serverURL) + fmt.Sprintf(`
resource "anyscale_compute_config" "test" {
  name           = %q
  cloud_id       = "cld_mock_cc"
  cloud_resource = "resource-primary"

  head_node = {
    instance_type = "m5.large"
  }

  additional_resources = [
    {
      cloud_resource           = "resource-secondary"
      advanced_instance_config = %q
      head_node = {
        instance_type = "m5.large"
      }
    }
  ]
}
`, name, value)
}

func TestAccComputeConfigResource_AdditionalAdvancedInstanceConfigNotObjectRejected_MockServer(t *testing.T) {
	t.Parallel()
	SkipIfNotAcceptanceTest(t)
	server := newMockComputeConfigServer(t)

	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: ProtoV6ProviderFactories,
		Steps: []resource.TestStep{{
			Config:      additionalAdvancedInstanceConfigConfig(server.URL, "cc-addl-advanced-json", "[1, 2]"),
			ExpectError: regexp.MustCompile(`failed to parse additional_resources advanced_instance_config JSON`),
		}},
	})
}
