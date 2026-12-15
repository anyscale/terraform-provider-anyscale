// Mock-backed tests for the ray_gcs_external_storage_config and tracing_config attributes of
// anyscale_service (docs/decisions/service-gcs-tracing).
//
// The mock returns the shapes the real API returned for these fields, which differ from what was
// sent: a custom address comes back with the backend-filled redis_certificate_path and enable, so
// reading the stored value back into state would show a diff against the configuration. The tests
// pin three things: a set attribute is sent as written (only the keys the configuration has),
// an unset one is omitted on ROLLOUT (Anyscale's default applies), and an unset one carries the
// live value on IN_PLACE.
package acctest

import (
	"encoding/json"
	"regexp"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
)

const (
	gcsTracingAttrs = `
  ray_gcs_external_storage_config = {
    address = "redis.tfacc-probe.invalid:6379"
  }
  tracing_config = {
    enabled        = true
    sampling_ratio = 0.5
  }
`
	// What is sent for gcsTracingAttrs: only the keys the configuration sets.
	gcsTracingSentGCS     = `{"address":"redis.tfacc-probe.invalid:6379"}`
	gcsTracingSentTracing = `{"enabled":true,"sampling_ratio":0.5}`
)

// runGCSTracingCase applies steps[0] (a create) and then each later step, handing every later
// step's apply body (the 2nd apply onward) to its check. The mock's live version carries the
// backend-derived shapes liveGCSConfigJSON and liveTracingConfigJSON throughout.
func runGCSTracingCase(t *testing.T, serviceID string, configs []func(string) string, checks []func(body map[string]json.RawMessage) error, planChecks ...resource.ConfigPlanChecks) {
	t.Helper()
	m, server := newInPlaceCarryServer(t, serviceID, serviceID, "prj_gcs_tracing", liveGCSConfigJSON, liveTracingConfigJSON)
	var steps []resource.TestStep
	for i, cfgFn := range configs {
		i := i
		step := resource.TestStep{Config: cfgFn(server.URL)}
		if i < len(checks) && checks[i] != nil {
			step.Check = func(*terraform.State) error { return checks[i](m.apply(t, i)) }
		}
		if i < len(planChecks) {
			step.ConfigPlanChecks = planChecks[i]
		}
		steps = append(steps, step)
	}
	resource.Test(t, resource.TestCase{ProtoV6ProviderFactories: ProtoV6ProviderFactories, Steps: steps})
}

// gcsTracingService renders the service config (provider block included) against a mock URL.
func gcsTracingService(name, importPath, extra string) func(serverURL string) string {
	return func(serverURL string) string {
		return deployStrategyConfig(serverURL, name, "prj_gcs_tracing", importPath, extra)
	}
}

// TestAccServiceResource_GcsTracingSentAsWritten: a deploy sends exactly the keys the
// configuration sets, state equals the configuration although the API stores more, and an
// unchanged re-plan is empty (no read-back).
func TestAccServiceResource_GcsTracingSentAsWritten(t *testing.T) {
	SkipIfNotAcceptanceTest(t)
	const id = "svc_gcs_tracing_sent"
	cfg := gcsTracingService(id, "main:app", gcsTracingAttrs)
	runGCSTracingCase(t, id, []func(string) string{cfg, cfg},
		[]func(map[string]json.RawMessage) error{func(body map[string]json.RawMessage) error {
			if err := wantRawField(body, "ray_gcs_external_storage_config", gcsTracingSentGCS); err != nil {
				return err
			}
			return wantRawField(body, "tracing_config", gcsTracingSentTracing)
		}},
		resource.ConfigPlanChecks{},
		resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()}},
	)
}

// TestAccServiceResource_GcsTracingStateEqualsConfig: the backend-filled redis_certificate_path
// and enable never reach state.
func TestAccServiceResource_GcsTracingStateEqualsConfig(t *testing.T) {
	t.Parallel()
	SkipIfNotAcceptanceTest(t)
	const id = "svc_gcs_tracing_state"
	_, server := newInPlaceCarryServer(t, id, id, "prj_gcs_tracing", liveGCSConfigJSON, liveTracingConfigJSON)
	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: ProtoV6ProviderFactories,
		Steps: []resource.TestStep{{
			Config: gcsTracingService(id, "main:app", gcsTracingAttrs)(server.URL),
			Check: resource.ComposeAggregateTestCheckFunc(
				resource.TestCheckResourceAttr("anyscale_service.test", "ray_gcs_external_storage_config.address", "redis.tfacc-probe.invalid:6379"),
				resource.TestCheckNoResourceAttr("anyscale_service.test", "ray_gcs_external_storage_config.redis_certificate_path"),
				resource.TestCheckNoResourceAttr("anyscale_service.test", "ray_gcs_external_storage_config.enable"),
				resource.TestCheckResourceAttr("anyscale_service.test", "tracing_config.sampling_ratio", "0.5"),
				resource.TestCheckNoResourceAttr("anyscale_service.test", "tracing_config.exporter_import_path"),
			),
		}},
	})
}

// TestAccServiceResource_GcsTracingInPlaceKeepsLiveWhenRemoved: removing both attributes under
// IN_PLACE resends the live values, so the backend sees no change to the non-ray-serve config.
func TestAccServiceResource_GcsTracingInPlaceKeepsLiveWhenRemoved(t *testing.T) {
	SkipIfNotAcceptanceTest(t)
	const id = "svc_gcs_tracing_inplace"
	runGCSTracingCase(t, id, []func(string) string{
		gcsTracingService(id, "main:app", gcsTracingAttrs),
		gcsTracingService(id, "main:app_v2", `  rollout_strategy = "IN_PLACE"`),
	}, []func(map[string]json.RawMessage) error{nil, func(body map[string]json.RawMessage) error {
		if err := wantRawField(body, "rollout_strategy", `"IN_PLACE"`); err != nil {
			return err
		}
		if err := wantRawField(body, "ray_gcs_external_storage_config", liveGCSConfigJSON); err != nil {
			return err
		}
		return wantRawField(body, "tracing_config", liveTracingConfigJSON)
	}})
}

// TestAccServiceResource_GcsTracingInPlaceSendsSetValueAsWritten: a set attribute is sent as
// written under IN_PLACE, not replaced by the live value.
func TestAccServiceResource_GcsTracingInPlaceSendsSetValueAsWritten(t *testing.T) {
	SkipIfNotAcceptanceTest(t)
	const id = "svc_gcs_tracing_inplace_set"
	runGCSTracingCase(t, id, []func(string) string{
		gcsTracingService(id, "main:app", gcsTracingAttrs),
		gcsTracingService(id, "main:app_v2", `  rollout_strategy = "IN_PLACE"`+gcsTracingAttrs),
	}, []func(map[string]json.RawMessage) error{nil, func(body map[string]json.RawMessage) error {
		if err := wantRawField(body, "ray_gcs_external_storage_config", gcsTracingSentGCS); err != nil {
			return err
		}
		return wantRawField(body, "tracing_config", gcsTracingSentTracing)
	}})
}

// TestAccServiceResource_GcsTracingRolloutOmitsWhenRemoved: removing both attributes under
// ROLLOUT omits the keys, so Anyscale's default applies; the live value is not carried.
func TestAccServiceResource_GcsTracingRolloutOmitsWhenRemoved(t *testing.T) {
	SkipIfNotAcceptanceTest(t)
	const id = "svc_gcs_tracing_rollout"
	runGCSTracingCase(t, id, []func(string) string{
		gcsTracingService(id, "main:app", gcsTracingAttrs),
		gcsTracingService(id, "main:app_v2", ""),
	}, []func(map[string]json.RawMessage) error{nil, func(body map[string]json.RawMessage) error {
		if err := wantNoField(body, "ray_gcs_external_storage_config"); err != nil {
			return err
		}
		return wantNoField(body, "tracing_config")
	}})
}

// TestAccServiceResource_GcsTracingCreateWithoutAttributesOmitsKeys: an unset attribute is never
// sent as {"enable": false}.
func TestAccServiceResource_GcsTracingCreateWithoutAttributesOmitsKeys(t *testing.T) {
	SkipIfNotAcceptanceTest(t)
	const id = "svc_gcs_tracing_create_null"
	runGCSTracingCase(t, id, []func(string) string{gcsTracingService(id, "main:app", "")},
		[]func(map[string]json.RawMessage) error{func(body map[string]json.RawMessage) error {
			if err := wantNoField(body, "ray_gcs_external_storage_config"); err != nil {
				return err
			}
			return wantNoField(body, "tracing_config")
		}})
}

// runGCSTracingInPlaceAddRejected creates a service with neither attribute, then adds one under
// IN_PLACE. The mock would accept the apply, so only the plan-time guard can produce the error.
func runGCSTracingInPlaceAddRejected(t *testing.T, id, attr string) {
	t.Helper()
	_, server := newInPlaceCarryServer(t, id, id, "prj_gcs_tracing", "", "")
	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: ProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{Config: gcsTracingService(id, "main:app", "")(server.URL)},
			{
				Config:      gcsTracingService(id, "main:app_v2", `  rollout_strategy = "IN_PLACE"`+attr)(server.URL),
				ExpectError: regexp.MustCompile(`Invalid Change Under IN_PLACE Rollout Strategy`),
			},
		},
	})
}

// TestAccServiceResource_GcsTracingInPlaceAddGCSRejectedAtPlan: adding only
// ray_gcs_external_storage_config under IN_PLACE is rejected before any apply is sent.
func TestAccServiceResource_GcsTracingInPlaceAddGCSRejectedAtPlan(t *testing.T) {
	SkipIfNotAcceptanceTest(t)
	runGCSTracingInPlaceAddRejected(t, "svc_gcs_inplace_add_gcs", `
  ray_gcs_external_storage_config = {
    address = "redis.tfacc-probe.invalid:6379"
  }
`)
}

// TestAccServiceResource_GcsTracingInPlaceAddTracingRejectedAtPlan: adding only tracing_config
// under IN_PLACE is rejected before any apply is sent.
func TestAccServiceResource_GcsTracingInPlaceAddTracingRejectedAtPlan(t *testing.T) {
	SkipIfNotAcceptanceTest(t)
	runGCSTracingInPlaceAddRejected(t, "svc_gcs_inplace_add_tracing", `
  tracing_config = {
    enabled        = true
    sampling_ratio = 0.5
  }
`)
}

// TestAccServiceResource_GcsTracingRolloutRemovalAloneDeploys: under ROLLOUT, removing both
// attributes with nothing else changed is itself a deploy, sent without the keys. m.apply fails the
// test if no second PUT /apply happened, so a plan diff that never deploys cannot pass.
func TestAccServiceResource_GcsTracingRolloutRemovalAloneDeploys(t *testing.T) {
	t.Parallel()
	SkipIfNotAcceptanceTest(t)
	const id = "svc_gcs_tracing_removal_alone"
	m, server := newInPlaceCarryServer(t, id, id, "prj_gcs_tracing", liveGCSConfigJSON, liveTracingConfigJSON)
	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: ProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{Config: gcsTracingService(id, "main:app", gcsTracingAttrs)(server.URL)},
			{
				// Same import path: the removal is the only change.
				Config: gcsTracingService(id, "main:app", "")(server.URL),
				ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectResourceAction("anyscale_service.test", plancheck.ResourceActionUpdate),
				}},
				Check: func(*terraform.State) error {
					body := m.apply(t, 1)
					if err := wantNoField(body, "ray_gcs_external_storage_config"); err != nil {
						return err
					}
					return wantNoField(body, "tracing_config")
				},
			},
		},
	})
}
