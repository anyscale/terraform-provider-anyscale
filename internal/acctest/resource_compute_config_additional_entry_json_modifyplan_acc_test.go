package acctest

// ModifyPlan restores computed attributes from state only when the whole
// resulting plan equals state, and only after a node's required_labels or an
// additional_resources entry's JSON is a respelling of the stored value. These
// tests pin that a real change alongside a JSON respelling is never masked and
// that computed values stay unknown in the resulting update plan.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"testing"

	tfjson "github.com/hashicorp/terraform-json"
	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
)

// expectTestResourcePlan asserts the action and unknown computed attributes of
// anyscale_compute_config.test in the saved plan. afterUnknown lists attribute
// names that must be true in after_unknown.
type expectTestResourcePlan struct {
	wantAction   tfjson.Action
	afterUnknown []string
	// wantFirstAdditionalCloudResource, when set, checks the planned
	// additional_resources[0].cloud_resource.
	wantFirstAdditionalCloudResource string
}

func (c expectTestResourcePlan) CheckPlan(_ context.Context, req plancheck.CheckPlanRequest, resp *plancheck.CheckPlanResponse) {
	var rc *tfjson.ResourceChange
	for i := range req.Plan.ResourceChanges {
		if req.Plan.ResourceChanges[i].Address == "anyscale_compute_config.test" {
			rc = req.Plan.ResourceChanges[i]
			break
		}
	}
	if rc == nil {
		resp.Error = errors.New("anyscale_compute_config.test not found in plan")
		return
	}
	if !slices.Contains(rc.Change.Actions, c.wantAction) {
		resp.Error = fmt.Errorf("planned actions = %v, want %v", rc.Change.Actions, c.wantAction)
		return
	}
	afterUnknown, _ := rc.Change.AfterUnknown.(map[string]any)
	for _, name := range c.afterUnknown {
		if afterUnknown[name] != true {
			resp.Error = fmt.Errorf("%s is not unknown in the %v plan (after_unknown=%v); a real change must not restore its computed value from state", name, c.wantAction, afterUnknown[name])
			return
		}
	}
	if c.wantFirstAdditionalCloudResource != "" {
		after, _ := rc.Change.After.(map[string]any)
		entries, _ := after["additional_resources"].([]any)
		if len(entries) == 0 {
			resp.Error = errors.New("planned additional_resources is empty")
			return
		}
		first, _ := entries[0].(map[string]any)
		if got, _ := first["cloud_resource"].(string); got != c.wantFirstAdditionalCloudResource {
			resp.Error = fmt.Errorf("planned additional_resources[0].cloud_resource = %q, want %q (the real reorder is not shown)", got, c.wantFirstAdditionalCloudResource)
		}
	}
}

func twoAdditionalEntriesConfig(serverURL, name, headInstance, entryA, entryB string) string {
	return testAccProviderBlock(serverURL) + fmt.Sprintf(`
resource "anyscale_compute_config" "test" {
  name           = %q
  cloud_id       = "cld_mock_cc"
  cloud_resource = "resource-primary"

  head_node = {
    instance_type = %q
  }

  additional_resources = [
%s,
%s
  ]
}
`, name, headInstance, entryA, entryB)
}

func additionalEntryBlock(cloudResource string, flags map[string]any) string {
	b, err := json.Marshal(flags)
	if err != nil {
		panic(err)
	}
	return fmt.Sprintf(`    {
      cloud_resource = %q
      head_node = {
        instance_type = "m5.large"
      }
      flags = %q
    }`, cloudResource, string(b))
}

// (a) Reordering additional_resources entries while reformatting one entry's
// JSON: index-based respelling detection sees a semantically equal string, but
// the real reorder must still plan an update with computed values unknown.
func TestAccComputeConfigResource_AdditionalEntryJSONReorderWithRespellingNotMasked_MockServer(t *testing.T) {
	t.Parallel()
	SkipIfNotAcceptanceTest(t)
	server := newMockComputeConfigServer(t)
	name := UniqueName(t, "b1-reorder-cc")

	entryA := additionalEntryBlock("resource-a", map[string]any{"max-cpus": 10})
	entryB := additionalEntryBlock("resource-b", map[string]any{"max-cpus": 10})
	// Same flags value, reformatted on the entry that moves to index 0, so an
	// index-wise comparison sees a respelling.
	entryAReformatted := `    {
      cloud_resource = "resource-a"
      head_node = {
        instance_type = "m5.large"
      }
      flags = "{ \"max-cpus\": 10 }"
    }`

	initial := twoAdditionalEntriesConfig(server.URL, name, "m5.large", entryA, entryB)
	reordered := twoAdditionalEntriesConfig(server.URL, name, "m5.large", entryB, entryAReformatted)

	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: ProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{Config: initial},
			{
				Config: reordered,
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{expectTestResourcePlan{
						wantAction:                       tfjson.ActionUpdate,
						afterUnknown:                     []string{"config_id", "version", "created_at"},
						wantFirstAdditionalCloudResource: "resource-b",
					}},
				},
			},
		},
	})
}

// (b) A JSON respelling on one entry plus a real change elsewhere: the real
// change must plan an update and computed values must stay unknown.
func TestAccComputeConfigResource_AdditionalEntryJSONRespellingWithRealChangeKeepsComputedUnknown_MockServer(t *testing.T) {
	t.Parallel()
	SkipIfNotAcceptanceTest(t)
	server := newMockComputeConfigServer(t)
	name := UniqueName(t, "b1-respell-change-cc")

	entryA := additionalEntryBlock("resource-a", map[string]any{"max-cpus": 10})
	entryB := additionalEntryBlock("resource-b", map[string]any{"max-cpus": 20})
	entryAReformatted := `    {
      cloud_resource = "resource-a"
      head_node = {
        instance_type = "m5.large"
      }
      flags = "{ \"max-cpus\": 10 }"
    }`
	entryBChanged := additionalEntryBlock("resource-b", map[string]any{"max-cpus": 30})

	initial := twoAdditionalEntriesConfig(server.URL, name, "m5.large", entryA, entryB)
	changed := twoAdditionalEntriesConfig(server.URL, name, "m5.large", entryAReformatted, entryBChanged)

	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: ProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{Config: initial},
			{
				Config: changed,
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{expectTestResourcePlan{
						wantAction:   tfjson.ActionUpdate,
						afterUnknown: []string{"config_id", "version", "created_at"},
					}},
				},
			},
		},
	})
}
