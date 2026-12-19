package acctest

// additional_resources[].advanced_instance_config and .flags are JSON strings
// compared semantically (jsontypes.Normalized) and must decode to a JSON
// object. Malformed JSON and non-object JSON (arrays, strings, numbers,
// booleans, null) are rejected at plan time.
//
// Before this, advanced_instance_config was silently dropped when it was not
// a JSON object or was an empty string, and flags = "null" was silently
// omitted or panicked when enable_cross_zone_scaling wrote to the nil map.

import (
	"fmt"
	"regexp"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
)

// additionalResourceEntryConfig renders a config with one additional_resources
// entry carrying entryAttrs at six-space indentation.
func additionalResourceEntryConfig(serverURL, name, entryAttrs string) string {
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
      cloud_resource = "resource-secondary"
      head_node = {
        instance_type = "m5.large"
      }
%s
    }
  ]
}
`, name, entryAttrs)
}

func TestAccComputeConfigResource_AdditionalAdvancedInstanceConfigNotObjectRejected_MockServer(t *testing.T) {
	t.Parallel()
	SkipIfNotAcceptanceTest(t)
	server := newMockComputeConfigServer(t)

	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: ProtoV6ProviderFactories,
		Steps: []resource.TestStep{{
			Config:      additionalResourceEntryConfig(server.URL, "cc-addl-advanced-json", `      advanced_instance_config = "[1, 2]"`),
			PlanOnly:    true,
			ExpectError: regexp.MustCompile(`Expected a JSON Object`),
		}},
	})
}

func TestAccComputeConfigResource_AdditionalEntryEmptyOrNullJSONRejected_MockServer(t *testing.T) {
	t.Parallel()
	SkipIfNotAcceptanceTest(t)

	cases := []struct {
		name    string
		attrs   string
		wantErr string
	}{
		{
			name:    "advanced_instance_config empty string",
			attrs:   `      advanced_instance_config = ""`,
			wantErr: `Invalid JSON String Value`,
		},
		{
			name:    "advanced_instance_config JSON null",
			attrs:   `      advanced_instance_config = "null"`,
			wantErr: `Expected a JSON Object`,
		},
		{
			name:    "flags empty string",
			attrs:   `      flags = ""`,
			wantErr: `Invalid JSON String Value`,
		},
		{
			name:    "advanced_instance_config malformed JSON",
			attrs:   `      advanced_instance_config = "not json"`,
			wantErr: `Invalid JSON String Value`,
		},
		{
			name:    "flags malformed JSON",
			attrs:   `      flags = "not json"`,
			wantErr: `Invalid JSON String Value`,
		},
		{
			name:    "flags JSON null with cross-zone scaling",
			attrs:   "      flags = \"null\"\n      enable_cross_zone_scaling = true",
			wantErr: `Expected a JSON Object`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			server := newMockComputeConfigServer(t)
			resource.Test(t, resource.TestCase{
				ProtoV6ProviderFactories: ProtoV6ProviderFactories,
				Steps: []resource.TestStep{{
					Config:      additionalResourceEntryConfig(server.URL, "cc-addl-json", tc.attrs),
					PlanOnly:    true,
					ExpectError: regexp.MustCompile(tc.wantErr),
				}},
			})
		})
	}
}
