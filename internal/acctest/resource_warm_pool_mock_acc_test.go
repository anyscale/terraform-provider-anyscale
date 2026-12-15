package acctest

import (
	"context"
	"fmt"
	"regexp"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/knownvalue"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/statecheck"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
	"github.com/hashicorp/terraform-plugin-testing/tfjsonpath"
)

const warmPoolAddr = "anyscale_warm_pool.test"

func warmPoolConfig(m *warmPoolMockServer, extra string) string {
	return m.providerBlock() + fmt.Sprintf(`
resource "anyscale_warm_pool" "test" {
  cloud_id      = %q
  name          = "tfacc-wp-mock"
  instance_type = "g5.xlarge"
%s}
`, m.cloudID, extra)
}

func warmPoolExpectCalls(m *warmPoolMockServer, want ...string) resource.TestCheckFunc {
	return func(*terraform.State) error {
		got := m.takeCalls()
		if fmt.Sprint(got) != fmt.Sprint(want) {
			return fmt.Errorf("API write calls = %v, want %v", got, want)
		}
		return nil
	}
}

// Create (POST, never the upserting PUT) with the cloud resource omitted
// reports its name and the defaults; a limit change updates in place with PUT,
// never a replace; an unchanged config then plans clean.
func TestAccWarmPoolResource_MockLifecycle(t *testing.T) {
	t.Parallel()
	SkipIfNotAcceptanceTest(t)
	m := newWarmPoolMockServer(t)
	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: ProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				Config: warmPoolConfig(m, ""),
				Check:  warmPoolExpectCalls(m, "POST"),
				ConfigStateChecks: []statecheck.StateCheck{
					statecheck.ExpectKnownValue(warmPoolAddr, tfjsonpath.New("cloud_resource"), knownvalue.StringExact(m.resourceName)),
					statecheck.ExpectKnownValue(warmPoolAddr, tfjsonpath.New("cloud_resource_id"), knownvalue.StringExact(m.resourceID)),
					statecheck.ExpectKnownValue(warmPoolAddr, tfjsonpath.New("market"), knownvalue.StringExact("ON_DEMAND")),
					statecheck.ExpectKnownValue(warmPoolAddr, tfjsonpath.New("idle_timeout_seconds"), knownvalue.Int64Exact(600)),
					statecheck.ExpectKnownValue(warmPoolAddr, tfjsonpath.New("zones"), knownvalue.SetSizeExact(0)),
					statecheck.ExpectKnownValue(warmPoolAddr, tfjsonpath.New("max_host_age_seconds"), knownvalue.Null()),
					statecheck.ExpectKnownValue(warmPoolAddr, tfjsonpath.New("advanced_instance_config"), knownvalue.Null()),
				},
			},
			{
				Config: warmPoolConfig(m, "  idle_timeout_seconds = 120\n  max_host_age_seconds = 3600\n"),
				ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectResourceAction(warmPoolAddr, plancheck.ResourceActionUpdate),
				}},
				Check: warmPoolExpectCalls(m, "PUT"),
				ConfigStateChecks: []statecheck.StateCheck{
					statecheck.ExpectKnownValue(warmPoolAddr, tfjsonpath.New("idle_timeout_seconds"), knownvalue.Int64Exact(120)),
					statecheck.ExpectKnownValue(warmPoolAddr, tfjsonpath.New("max_host_age_seconds"), knownvalue.Int64Exact(3600)),
				},
			},
			{
				// Clearing the age limit is a PUT without it.
				Config: warmPoolConfig(m, "  idle_timeout_seconds = 120\n"),
				Check:  warmPoolExpectCalls(m, "PUT"),
				ConfigStateChecks: []statecheck.StateCheck{
					statecheck.ExpectKnownValue(warmPoolAddr, tfjsonpath.New("max_host_age_seconds"), knownvalue.Null()),
				},
			},
			{
				Config:           warmPoolConfig(m, "  idle_timeout_seconds = 120\n"),
				ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()}},
			},
		},
	})
}

// Changing a setting the API cannot change replaces the pool (DELETE then
// POST) instead of sending a PUT that would 409.
func TestAccWarmPoolResource_MockFixedSettingReplaces(t *testing.T) {
	t.Parallel()
	SkipIfNotAcceptanceTest(t)
	m := newWarmPoolMockServer(t)
	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: ProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{Config: warmPoolConfig(m, "  zones = [\"us-east-1a\"]\n")},
			{
				Config: warmPoolConfig(m, "  zones = [\"us-east-1b\"]\n"),
				ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectResourceAction(warmPoolAddr, plancheck.ResourceActionDestroyBeforeCreate),
				}},
			},
		},
	})
}

// A pool deleted outside Terraform leaves state; the next apply creates it
// with POST, and no PUT upsert re-creates it silently.
func TestAccWarmPoolResource_MockDeletedOutOfBandRecreates(t *testing.T) {
	t.Parallel()
	SkipIfNotAcceptanceTest(t)
	m := newWarmPoolMockServer(t)
	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: ProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{Config: warmPoolConfig(m, "  idle_timeout_seconds = 300\n")},
			{
				PreConfig: func() { m.deletePool("tfacc-wp-mock"); m.takeCalls() },
				Config:    warmPoolConfig(m, "  idle_timeout_seconds = 300\n"),
				ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectResourceAction(warmPoolAddr, plancheck.ResourceActionCreate),
				}},
				Check: warmPoolExpectCalls(m, "POST"),
			},
		},
	})
}

// A pool of the state's name that now has another ID is a different pool:
// refresh drops the resource instead of adopting it, the next apply creates
// the configured pool, and neither an update nor a destroy touches the
// unrelated one.
func TestAccWarmPoolResource_MockReplacedPoolNotAdopted(t *testing.T) {
	t.Parallel()
	SkipIfNotAcceptanceTest(t)
	m := newWarmPoolMockServer(t)
	var firstID, secondID string
	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: ProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				Config: warmPoolConfig(m, "  idle_timeout_seconds = 300\n"),
				Check: func(*terraform.State) error {
					firstID = m.poolID("tfacc-wp-mock")
					m.takeCalls()
					return nil
				},
			},
			{
				PreConfig: func() { m.replacePool("tfacc-wp-mock"); secondID = m.poolID("tfacc-wp-mock") },
				Config:    warmPoolConfig(m, "  idle_timeout_seconds = 300\n"),
				ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectResourceAction(warmPoolAddr, plancheck.ResourceActionCreate),
				}},
				// The create finds the name taken by the other pool: the POST
				// 409s, and the other pool is left alone.
				ExpectError: regexp.MustCompile(`(?i)already has a warm pool|409`),
			},
			{
				// With the other pool gone, the next apply creates ours.
				PreConfig: func() { m.deletePool("tfacc-wp-mock"); m.takeCalls() },
				Config:    warmPoolConfig(m, "  idle_timeout_seconds = 300\n"),
				Check: func(*terraform.State) error {
					if got := m.takeCalls(); fmt.Sprint(got) != "[POST]" {
						return fmt.Errorf("calls = %v, want [POST]", got)
					}
					if id := m.poolID("tfacc-wp-mock"); id == firstID || id == secondID {
						return fmt.Errorf("pool ID %s was reused", id)
					}
					return nil
				},
			},
		},
	})
}

// Import by "<cloud_id>/<name>" recovers every argument, including the cloud
// resource name when the pool carries none (taken from the cloud's list).
func TestAccWarmPoolResource_MockImport(t *testing.T) {
	t.Parallel()
	SkipIfNotAcceptanceTest(t)
	m := newWarmPoolMockServer(t)
	cfg := warmPoolConfig(m, `  market               = "SPOT"
  zones                = ["us-east-1a", "us-east-1b"]
  advanced_instance_config = jsonencode({ BlockDeviceMappings = [{ DeviceName = "/dev/sda1" }] })
  idle_timeout_seconds = 90
  max_host_age_seconds = 7200
`)
	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: ProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{Config: cfg},
			{
				// The pool no longer carries its cloud resource name, as when
				// the API leaves cloud_resource_name null.
				PreConfig:         func() { m.mu.Lock(); m.resourceNameOnPool = false; m.mu.Unlock() },
				Config:            cfg,
				ResourceName:      warmPoolAddr,
				ImportState:       true,
				ImportStateId:     m.cloudID + "/tfacc-wp-mock",
				ImportStateVerify: true,
			},
			{
				Config:           cfg,
				ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()}},
			},
		},
	})
}

func TestAccWarmPoolResource_MockValidation(t *testing.T) {
	t.Parallel()
	SkipIfNotAcceptanceTest(t)
	m := newWarmPoolMockServer(t)
	cases := []struct {
		name, extra, errRe string
	}{
		{"empty advanced config", "  advanced_instance_config = \"{}\"\n", `(?i)omit`},
		{"bad market", "  market = \"RESERVED\"\n", `(?i)market`},
		{"idle too long", "  idle_timeout_seconds = 86401\n", `(?i)idle_timeout_seconds`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			resource.Test(t, resource.TestCase{
				ProtoV6ProviderFactories: ProtoV6ProviderFactories,
				Steps: []resource.TestStep{{
					Config:      warmPoolConfig(m, c.extra),
					PlanOnly:    true,
					ExpectError: regexp.MustCompile(c.errRe),
				}},
			})
		})
	}
	// Names the API rejects.
	for _, bad := range []string{"new", "Upper", "-lead"} {
		resource.Test(t, resource.TestCase{
			ProtoV6ProviderFactories: ProtoV6ProviderFactories,
			Steps: []resource.TestStep{{
				Config: m.providerBlock() + fmt.Sprintf(`
resource "anyscale_warm_pool" "test" {
  cloud_id      = %q
  name          = %q
  instance_type = "g5.xlarge"
}
`, m.cloudID, bad),
				PlanOnly:    true,
				ExpectError: regexp.MustCompile(`(?i)name`),
			}},
		})
	}
}

// armReplace is a plan check that arms the mock to replace the pool as the
// next GET arrives: after the plan is final, so the guard read inside Update
// is the first to see the replacement.
type armReplace struct{ m *warmPoolMockServer }

func (a armReplace) CheckPlan(_ context.Context, _ plancheck.CheckPlanRequest, _ *plancheck.CheckPlanResponse) {
	a.m.replaceOnGet(1)
}

// A pool replaced after refresh but before the update (same name, new ID) is
// not written to: Update's guard read catches it, no PUT is sent, and the
// replacement keeps its settings.
func TestAccWarmPoolResource_MockUpdateGuardsReplacedPool(t *testing.T) {
	t.Parallel()
	SkipIfNotAcceptanceTest(t)
	m := newWarmPoolMockServer(t)
	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: ProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{Config: warmPoolConfig(m, "  idle_timeout_seconds = 300\n")},
			{
				PreConfig: func() { m.takeCalls() },
				Config:    warmPoolConfig(m, "  idle_timeout_seconds = 120\n"),
				ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectResourceAction(warmPoolAddr, plancheck.ResourceActionUpdate),
					armReplace{m},
				}},
				ExpectError: regexp.MustCompile(`(?s)Replaced Outside\s+Terraform`),
			},
			{
				// Nothing was written; the replacement is untouched.
				PreConfig: func() {
					if got := m.takeCalls(); len(got) != 0 {
						t.Errorf("write calls after guarded update = %v, want none", got)
					}
					m.mu.Lock()
					idle := m.pools["tfacc-wp-mock"]["idle_timeout_seconds"]
					m.mu.Unlock()
					if idle != float64(300) {
						t.Errorf("replacement idle_timeout_seconds = %v, want 300", idle)
					}
					m.deletePool("tfacc-wp-mock")
				},
				Config: warmPoolConfig(m, "  idle_timeout_seconds = 120\n"),
			},
		},
	})
}

// A pool replaced after refresh but before the destroy is not deleted:
// Delete's guard read catches it and the replacement survives.
func TestAccWarmPoolResource_MockDeleteGuardsReplacedPool(t *testing.T) {
	t.Parallel()
	SkipIfNotAcceptanceTest(t)
	m := newWarmPoolMockServer(t)
	var firstID string
	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: ProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				Config: warmPoolConfig(m, "  idle_timeout_seconds = 300\n"),
				Check: func(*terraform.State) error {
					firstID = m.poolID("tfacc-wp-mock")
					return nil
				},
			},
			{
				// Destroy reads the pool twice: refresh, then Delete's guard.
				PreConfig: func() { m.takeCalls(); m.replaceOnGet(2) },
				Config:    warmPoolConfig(m, "  idle_timeout_seconds = 300\n"),
				Destroy:   true,
			},
			{
				// Check does not run on a destroy step, so assert here: the
				// destroy sent no DELETE and the replacement survives.
				PreConfig: func() {
					for _, c := range m.takeCalls() {
						if c == "DELETE" {
							t.Errorf("destroy deleted the replacement pool")
						}
					}
					if id := m.poolID("tfacc-wp-mock"); id == "" || id == firstID {
						t.Errorf("replacement pool ID = %q, want a surviving pool other than %s", id, firstID)
					}
					m.deletePool("tfacc-wp-mock")
				},
				Config: warmPoolConfig(m, "  idle_timeout_seconds = 300\n"),
			},
		},
	})
}
