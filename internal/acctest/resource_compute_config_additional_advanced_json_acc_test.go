package acctest

// additional_resources[].advanced_instance_config and .flags are plain strings
// nested in a list, so they have no schema-level JSON validation.
//
// advanced_instance_config was silently dropped from the request when it was
// not a JSON object (the unmarshal error was ignored) and when it was an empty
// string (skipped by an explicit empty-string check); because the field is
// write-only state kept the configuration, so every later plan looked clean.
//
// flags already failed on malformed or non-object JSON, but an empty string
// was skipped and a JSON null unmarshals to a nil map: it was silently omitted,
// or panicked when enable_cross_zone_scaling wrote to the nil map.
//
// Both fields must fail the apply with a parse error naming the field instead.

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
			ExpectError: regexp.MustCompile(`failed to parse additional_resources advanced_instance_config JSON`),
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
			wantErr: `failed to parse additional_resources advanced_instance_config JSON`,
		},
		{
			name:    "advanced_instance_config JSON null",
			attrs:   `      advanced_instance_config = "null"`,
			wantErr: `failed to parse additional_resources advanced_instance_config JSON: expected\s+a JSON object`,
		},
		{
			name:    "flags empty string",
			attrs:   `      flags = ""`,
			wantErr: `failed to parse additional_resources flags JSON`,
		},
		{
			name:    "flags JSON null with cross-zone scaling",
			attrs:   "      flags = \"null\"\n      enable_cross_zone_scaling = true",
			wantErr: `failed to parse additional_resources flags JSON: expected\s+a JSON object`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			server := newMockComputeConfigServer(t)
			resource.Test(t, resource.TestCase{
				ProtoV6ProviderFactories: ProtoV6ProviderFactories,
				Steps: []resource.TestStep{{
					Config:      additionalResourceEntryConfig(server.URL, "cc-addl-json", tc.attrs),
					ExpectError: regexp.MustCompile(tc.wantErr),
				}},
			})
		})
	}
}
