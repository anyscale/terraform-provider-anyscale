package acctest

import (
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/knownvalue"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/statecheck"
	"github.com/hashicorp/terraform-plugin-testing/tfjsonpath"
)

// These two tests cover upgrading an anyscale_system_cluster created by a release that has no
// terminate_on_destroy. The state keeps a null there, so the first plan with this build proposes
// an in-place update to true, and until it is applied destroy must behave as before: leave the
// cluster running. Step 1 uses that release's provider from the Registry and needs network access
// (see resource_upgrade_latest_release_acc_test.go).

const systemClusterAddr = "anyscale_system_cluster.test"

// systemClusterPreTerminateOnDestroyVersion is the last release whose anyscale_system_cluster had
// no terminate_on_destroy. It must NOT follow latestReleasedProviderVersion: once the newest
// release has the attribute, step 1 stores true, the first plan proposes no change, and the
// upgrade these tests assert never happens.
const systemClusterPreTerminateOnDestroyVersion = "0.46.0"

// TestAccSystemClusterResource_UpgradePlansInPlaceThenDestroyLeavesItRunning: plan with the
// build shows terminate_on_destroy null -> true as an in-place update (never a replacement), and
// a destroy run BEFORE that update is applied sends no switch-off and no terminate.
func TestAccSystemClusterResource_UpgradePlansInPlaceThenDestroyLeavesItRunning(t *testing.T) {
	SkipIfNotAcceptanceTest(t)
	useReleasedProviderFromRegistry(t)
	server, mockServer := newMockSystemClusterServer(t)
	cfg := testAccProviderBlock(server.URL) + syscClusterConfig("")

	resource.Test(t, resource.TestCase{
		Steps: []resource.TestStep{
			{
				ExternalProviders: releasedProviderAt(systemClusterPreTerminateOnDestroyVersion),
				Config:            cfg,
				Check:             resource.TestCheckResourceAttr(systemClusterAddr, "state", "Running"),
			},
			{
				ProtoV6ProviderFactories: ProtoV6ProviderFactories,
				Config:                   cfg,
				PlanOnly:                 true,
				ExpectNonEmptyPlan:       true,
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PostApplyPostRefresh: []plancheck.PlanCheck{
						plancheck.ExpectResourceAction(systemClusterAddr, plancheck.ResourceActionUpdate),
						plancheck.ExpectKnownValue(systemClusterAddr, tfjsonpath.New("terminate_on_destroy"), knownvalue.Bool(true)),
					},
				},
			},
			{
				// Destroy with the new build while state still holds null.
				ProtoV6ProviderFactories: ProtoV6ProviderFactories,
				Config:                   cfg,
				Destroy:                  true,
			},
		},
	})

	for _, e := range mockServer.eventLog() {
		if e == "terminate" || e == "enable:false" {
			t.Errorf("destroying before the upgrade plan was applied sent %q; null must keep the old behavior (events: %v)", e, mockServer.eventLog())
		}
	}
}

// TestAccSystemClusterResource_UpgradeApplyUpdatesInPlaceThenDestroyTerminates: applying the
// upgrade plan changes only terminate_on_destroy, in place and without touching the cluster;
// the destroy after that terminates it.
func TestAccSystemClusterResource_UpgradeApplyUpdatesInPlaceThenDestroyTerminates(t *testing.T) {
	SkipIfNotAcceptanceTest(t)
	useReleasedProviderFromRegistry(t)
	server, mockServer := newMockSystemClusterServer(t)
	cfg := testAccProviderBlock(server.URL) + syscClusterConfig("  timeouts {\n    delete = \"30s\"\n  }\n")
	// The released provider has no delete timeout.
	released := testAccProviderBlock(server.URL) + syscClusterConfig("")

	var eventsBeforeUpgrade int
	resource.Test(t, resource.TestCase{
		Steps: []resource.TestStep{
			{
				ExternalProviders: releasedProviderAt(systemClusterPreTerminateOnDestroyVersion),
				Config:            released,
				Check:             resource.TestCheckResourceAttr(systemClusterAddr, "state", "Running"),
			},
			{
				ProtoV6ProviderFactories: ProtoV6ProviderFactories,
				Config:                   cfg,
				PreConfig: func() {
					eventsBeforeUpgrade = len(mockServer.eventLog())
				},
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{
						plancheck.ExpectResourceAction(systemClusterAddr, plancheck.ResourceActionUpdate),
					},
				},
				ConfigStateChecks: []statecheck.StateCheck{
					statecheck.ExpectKnownValue(systemClusterAddr, tfjsonpath.New("terminate_on_destroy"), knownvalue.Bool(true)),
				},
			},
		},
	})

	events := mockServer.eventLog()
	sawOff := false
	for i, e := range events {
		if e == "enable:false" {
			sawOff = true
			if i < eventsBeforeUpgrade {
				t.Errorf("a switch-off was sent before the upgrade was applied: %v", events)
			}
		}
	}
	if !sawOff {
		t.Errorf("destroy after applying the upgrade never turned the cluster off: %v", events)
	}
	if _, _, terminated := mockServer.snapshot(); !terminated {
		t.Errorf("destroy after applying the upgrade never terminated the cluster: %v", events)
	}
}
