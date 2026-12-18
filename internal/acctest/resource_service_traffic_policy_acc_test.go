// Mock-backed tests for the traffic_policy attribute of anyscale_service.
//
// The mock behaves as the real API did when probed against the static test cloud: a deploy stores
// the policy it is sent on the new version (type lowercase, static.weights keyed by cloud resource
// NAME), a deploy without one stores null, an IN_PLACE upgrade ignores the field and leaves the live
// policy untouched, and GET returns the stored policy on the primary version.
package acctest

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
)

const (
	trafficPolicyProject = "prj_traffic_policy"

	trafficPolicyStaticHCL = `
  traffic_policy = {
    type = "STATIC"
    static = {
      weights = {
        "vm-aws-us-east-2" = 100
      }
    }
  }
`
	trafficPolicyStaticHCL50 = `
  traffic_policy = {
    type = "STATIC"
    static = {
      weights = {
        "vm-aws-us-east-2" = 50
      }
    }
  }
`
	trafficPolicyEqualHCL = `
  traffic_policy = {
    type = "EQUAL"
  }
`
	// What the API sends and returns for those policies.
	trafficPolicyStaticWire   = `{"type":"static","static":{"weights":{"vm-aws-us-east-2":100}}}`
	trafficPolicyStaticWire50 = `{"type":"static","static":{"weights":{"vm-aws-us-east-2":50}}}`
	trafficPolicyEqualWire    = `{"type":"equal"}`
	trafficPolicyEqualLive    = `{"type":"equal","static":null}`
)

// trafficPolicyMock serves one service and records every apply body. live is the policy of its
// primary version as the API would return it ("" is JSON null).
type trafficPolicyMock struct {
	mu         sync.Mutex
	applies    []map[string]json.RawMessage
	live       string
	terminated int32
	versions   int32
}

func (m *trafficPolicyMock) apply(t *testing.T, i int) map[string]json.RawMessage {
	t.Helper()
	m.mu.Lock()
	defer m.mu.Unlock()
	if i >= len(m.applies) {
		t.Fatalf("apply %d not captured (have %d)", i, len(m.applies))
	}
	return m.applies[i]
}

func (m *trafficPolicyMock) applyCount() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.applies)
}

// configOf returns the apply body's `config` object.
func (m *trafficPolicyMock) configOf(t *testing.T, i int) map[string]json.RawMessage {
	t.Helper()
	var cfg map[string]json.RawMessage
	raw, ok := m.apply(t, i)["config"]
	if !ok {
		t.Fatalf("apply %d has no config", i)
	}
	if err := json.Unmarshal(raw, &cfg); err != nil {
		t.Fatalf("apply %d config: %v", i, err)
	}
	return cfg
}

// normalizeLiveTrafficPolicy returns the policy as the API stores and returns it: an equal policy
// comes back with "static": null, which the real API did when probed.
func normalizeLiveTrafficPolicy(sent string) string {
	var p map[string]any
	if json.Unmarshal([]byte(sent), &p) != nil || p["type"] != "equal" {
		return sent
	}
	p["static"] = nil
	out, _ := json.Marshal(p)
	return string(out)
}

func newTrafficPolicyServer(t *testing.T, serviceID, initialLive string) (*trafficPolicyMock, *httptest.Server) {
	t.Helper()
	m := &trafficPolicyMock{live: initialLive}
	body := func() string {
		state := "RUNNING"
		if atomic.LoadInt32(&m.terminated) == 1 {
			state = "TERMINATED"
		}
		var svc map[string]any
		raw := deployStrategyServiceJSON(serviceID, serviceID, trafficPolicyProject, state, fmt.Sprintf("svcver_tp_%d", atomic.LoadInt32(&m.versions)))
		if err := json.Unmarshal([]byte(raw), &svc); err != nil {
			t.Fatal(err)
		}
		m.mu.Lock()
		live := m.live
		m.mu.Unlock()
		pv := svc["primary_version"].(map[string]any)
		if live == "" {
			pv["traffic_policy"] = nil
		} else {
			pv["traffic_policy"] = json.RawMessage(live)
		}
		out, err := json.Marshal(svc)
		if err != nil {
			t.Fatal(err)
		}
		return string(out)
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/api/v2/services-v2/apply", func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var req map[string]json.RawMessage
		if err := json.Unmarshal(raw, &req); err != nil {
			t.Errorf("decode apply body: %v", err)
		}
		m.mu.Lock()
		m.applies = append(m.applies, req)
		if string(req["rollout_strategy"]) != `"IN_PLACE"` {
			// A new version takes exactly the policy sent, or null when none was.
			m.live = ""
			var cfg map[string]json.RawMessage
			if json.Unmarshal(req["config"], &cfg) == nil {
				m.live = normalizeLiveTrafficPolicy(string(cfg["traffic_policy"]))
			}
			atomic.AddInt32(&m.versions, 1)
		}
		m.mu.Unlock()
		w.WriteHeader(http.StatusAccepted)
		_, _ = fmt.Fprint(w, `{"result": `+body()+`}`)
	})
	mux.HandleFunc("/api/v2/services-v2/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v2/services-v2/" {
			http.NotFound(w, r)
			return
		}
		_, _ = fmt.Fprint(w, `{"results": [], "metadata": {"total": 0, "next_paging_token": null}}`)
	})
	mux.HandleFunc("/api/v2/services-v2/"+serviceID, func(w http.ResponseWriter, r *http.Request) {
		serveServiceGetOrDelete(t, w, r, body())
	})
	mux.HandleFunc("/api/v2/services-v2/"+serviceID+"/terminate", func(w http.ResponseWriter, r *http.Request) {
		atomic.StoreInt32(&m.terminated, 1)
		w.WriteHeader(http.StatusAccepted)
		_, _ = fmt.Fprint(w, `{"result": {}}`)
	})
	mux.HandleFunc("/api/v2/tags/resource", func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprint(w, emptyTagsBody)
	})
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	return m, server
}

func trafficPolicyService(id, importPath, extra string) func(serverURL string) string {
	return func(serverURL string) string {
		return deployStrategyConfig(serverURL, id, trafficPolicyProject, importPath, extra)
	}
}

func wantNoTrafficPolicy(cfg map[string]json.RawMessage) error {
	if got, ok := cfg["traffic_policy"]; ok {
		return fmt.Errorf("apply config carries traffic_policy = %s, want it absent", got)
	}
	return nil
}

func wantTrafficPolicy(cfg map[string]json.RawMessage, want string) error {
	got, ok := cfg["traffic_policy"]
	if !ok {
		return fmt.Errorf("apply config has no traffic_policy, want %s", want)
	}
	if !sameJSON(string(got), want) {
		return fmt.Errorf("apply config traffic_policy = %s, want %s", got, want)
	}
	return nil
}

// TestAccServiceResource_TrafficPolicySentOnCreateAndRollout: a set policy is sent in the deploy's
// config with a lowercase type and name-keyed weights, a changed one is sent with the next ROLLOUT,
// and an unchanged re-plan is empty (Read never refreshes it).
func TestAccServiceResource_TrafficPolicySentOnCreateAndRollout(t *testing.T) {
	SkipIfNotAcceptanceTest(t)
	const id = "svc_tp_sent"
	m, server := newTrafficPolicyServer(t, id, "")
	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: ProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				Config: trafficPolicyService(id, "main:app", trafficPolicyStaticHCL)(server.URL),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("anyscale_service.test", "traffic_policy.type", "STATIC"),
					resource.TestCheckResourceAttr("anyscale_service.test", "traffic_policy.static.weights.vm-aws-us-east-2", "100"),
					func(*terraform.State) error { return wantTrafficPolicy(m.configOf(t, 0), trafficPolicyStaticWire) },
				),
			},
			{
				Config:           trafficPolicyService(id, "main:app", trafficPolicyStaticHCL)(server.URL),
				ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()}},
			},
			{
				Config: trafficPolicyService(id, "main:app", trafficPolicyStaticHCL50)(server.URL),
				ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectResourceAction("anyscale_service.test", plancheck.ResourceActionUpdate),
				}},
				Check: func(*terraform.State) error {
					return wantTrafficPolicy(m.configOf(t, 1), trafficPolicyStaticWire50)
				},
			},
		},
	})
}

// TestAccServiceResource_TrafficPolicyEqualSentLowercase: EQUAL goes out as {"type":"equal"} with
// no static key.
func TestAccServiceResource_TrafficPolicyEqualSentLowercase(t *testing.T) {
	SkipIfNotAcceptanceTest(t)
	const id = "svc_tp_equal"
	m, server := newTrafficPolicyServer(t, id, "")
	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: ProtoV6ProviderFactories,
		Steps: []resource.TestStep{{
			Config: trafficPolicyService(id, "main:app", trafficPolicyEqualHCL)(server.URL),
			Check: resource.ComposeAggregateTestCheckFunc(
				resource.TestCheckResourceAttr("anyscale_service.test", "traffic_policy.type", "EQUAL"),
				resource.TestCheckNoResourceAttr("anyscale_service.test", "traffic_policy.static"),
				func(*terraform.State) error { return wantTrafficPolicy(m.configOf(t, 0), trafficPolicyEqualWire) },
			),
		}},
	})
}

// TestAccServiceResource_TrafficPolicyUnsetOmitsKey: an unset policy is never sent, on create or on
// a later ROLLOUT.
func TestAccServiceResource_TrafficPolicyUnsetOmitsKey(t *testing.T) {
	SkipIfNotAcceptanceTest(t)
	const id = "svc_tp_unset"
	m, server := newTrafficPolicyServer(t, id, "")
	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: ProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				Config: trafficPolicyService(id, "main:app", "")(server.URL),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckNoResourceAttr("anyscale_service.test", "traffic_policy.type"),
					func(*terraform.State) error { return wantNoTrafficPolicy(m.configOf(t, 0)) },
				),
			},
			{
				Config: trafficPolicyService(id, "main:app_v2", "")(server.URL),
				Check:  func(*terraform.State) error { return wantNoTrafficPolicy(m.configOf(t, 1)) },
			},
		},
	})
}

// TestAccServiceResource_TrafficPolicyRolloutRemovalSendsNone: under ROLLOUT, removing the policy
// with nothing else changed is itself a deploy, sent without the key (Anyscale then splits evenly).
func TestAccServiceResource_TrafficPolicyRolloutRemovalSendsNone(t *testing.T) {
	SkipIfNotAcceptanceTest(t)
	const id = "svc_tp_removal"
	m, server := newTrafficPolicyServer(t, id, "")
	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: ProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{Config: trafficPolicyService(id, "main:app", trafficPolicyStaticHCL)(server.URL)},
			{
				Config: trafficPolicyService(id, "main:app", "")(server.URL),
				ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectResourceAction("anyscale_service.test", plancheck.ResourceActionUpdate),
				}},
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckNoResourceAttr("anyscale_service.test", "traffic_policy.type"),
					func(*terraform.State) error { return wantNoTrafficPolicy(m.configOf(t, 1)) },
				),
			},
		},
	})
}

// runTrafficPolicyInPlaceCase creates a service with createExtra, then updates it under IN_PLACE
// with updateExtra and a changed ray_serve_config. The mock would accept every apply, so only the
// plan-time guard can produce an error.
func runTrafficPolicyInPlaceCase(t *testing.T, id, createExtra, updateExtra string, wantErr *regexp.Regexp, check func(m *trafficPolicyMock) error) {
	t.Helper()
	m, server := newTrafficPolicyServer(t, id, "")
	step2 := resource.TestStep{
		Config:      trafficPolicyService(id, "main:app_v2", `  rollout_strategy = "IN_PLACE"`+updateExtra)(server.URL),
		ExpectError: wantErr,
	}
	if check != nil {
		step2.Check = func(*terraform.State) error { return check(m) }
	}
	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: ProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{Config: trafficPolicyService(id, "main:app", createExtra)(server.URL)},
			step2,
		},
	})
	if wantErr != nil && m.applyCount() != 1 {
		t.Errorf("PUT /services-v2/apply called %d time(s), want 1 (the create): a refused plan must send nothing", m.applyCount())
	}
}

var inPlaceTrafficPolicyError = regexp.MustCompile(`(?s)Invalid Change Under IN_PLACE Rollout Strategy.*attribute\(s\)\s+changed:\s+([a-z_]+,\s+)*traffic_policy`)

// TestAccServiceResource_TrafficPolicyInPlaceAddRejectedAtPlan: adding a policy under IN_PLACE is
// refused before any apply is sent.
func TestAccServiceResource_TrafficPolicyInPlaceAddRejectedAtPlan(t *testing.T) {
	SkipIfNotAcceptanceTest(t)
	runTrafficPolicyInPlaceCase(t, "svc_tp_inplace_add", "", trafficPolicyStaticHCL, inPlaceTrafficPolicyError, nil)
}

// TestAccServiceResource_TrafficPolicyInPlaceChangeRejectedAtPlan: changing a policy under IN_PLACE
// is refused.
func TestAccServiceResource_TrafficPolicyInPlaceChangeRejectedAtPlan(t *testing.T) {
	SkipIfNotAcceptanceTest(t)
	runTrafficPolicyInPlaceCase(t, "svc_tp_inplace_change", trafficPolicyStaticHCL, trafficPolicyStaticHCL50, inPlaceTrafficPolicyError, nil)
}

// TestAccServiceResource_TrafficPolicyInPlaceRemovalRejectedAtPlan: removing a policy under IN_PLACE
// is refused too, because Anyscale would keep the live weights while state read null.
func TestAccServiceResource_TrafficPolicyInPlaceRemovalRejectedAtPlan(t *testing.T) {
	SkipIfNotAcceptanceTest(t)
	runTrafficPolicyInPlaceCase(t, "svc_tp_inplace_remove", trafficPolicyStaticHCL, "", inPlaceTrafficPolicyError, nil)
}

// TestAccServiceResource_TrafficPolicyInPlaceUnchangedIsNotSent: an IN_PLACE update that leaves the
// policy as it is applies, and sends none, since Anyscale ignores it on an in-place upgrade.
func TestAccServiceResource_TrafficPolicyInPlaceUnchangedIsNotSent(t *testing.T) {
	SkipIfNotAcceptanceTest(t)
	const id = "svc_tp_inplace_same"
	runTrafficPolicyInPlaceCase(t, id, trafficPolicyStaticHCL, trafficPolicyStaticHCL, nil, func(m *trafficPolicyMock) error {
		if err := wantRawField(m.apply(t, 1), "rollout_strategy", `"IN_PLACE"`); err != nil {
			return err
		}
		return wantNoTrafficPolicy(m.configOf(t, 1))
	})
}

// TestAccServiceResource_TrafficPolicyValidation: a configuration the backend would reject is
// rejected at plan time.
func TestAccServiceResource_TrafficPolicyValidation(t *testing.T) {
	SkipIfNotAcceptanceTest(t)
	cases := []struct {
		name, hcl string
		wantErr   *regexp.Regexp
	}{
		{"static missing for STATIC", `
  traffic_policy = {
    type = "STATIC"
  }`, regexp.MustCompile(`static Required For A STATIC Traffic Policy`)},
		{"static given for EQUAL", `
  traffic_policy = {
    type = "EQUAL"
    static = {
      weights = { "vm-aws-us-east-2" = 100 }
    }
  }`, regexp.MustCompile(`static Not Allowed For An EQUAL Traffic Policy`)},
		{"weight below 1", `
  traffic_policy = {
    type = "STATIC"
    static = {
      weights = { "vm-aws-us-east-2" = 0 }
    }
  }`, regexp.MustCompile(`(?s)Invalid Attribute Value.*between 1 and 100|between 1 and 100`)},
		{"weight above 100", `
  traffic_policy = {
    type = "STATIC"
    static = {
      weights = { "vm-aws-us-east-2" = 101 }
    }
  }`, regexp.MustCompile(`between 1 and 100`)},
		{"no weights", `
  traffic_policy = {
    type = "STATIC"
    static = {
      weights = {}
    }
  }`, regexp.MustCompile(`(?s)at least 1`)},
		{"lowercase type", `
  traffic_policy = {
    type = "static"
    static = {
      weights = { "vm-aws-us-east-2" = 100 }
    }
  }`, regexp.MustCompile(`(?s)value must be one of`)},
	}
	for i, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			id := fmt.Sprintf("svc_tp_validate_%d", i)
			_, server := newTrafficPolicyServer(t, id, "")
			resource.Test(t, resource.TestCase{
				ProtoV6ProviderFactories: ProtoV6ProviderFactories,
				Steps: []resource.TestStep{{
					Config:      trafficPolicyService(id, "main:app", c.hcl)(server.URL),
					PlanOnly:    true,
					ExpectError: c.wantErr,
				}},
			})
		})
	}
}

// TestAccServiceResource_TrafficPolicyColdImportRecoversLivePolicy is the import test for a
// recovered value (Test A): a service created outside Terraform with a static policy is imported
// cold, the imported state holds that policy, and the same configuration then plans no deploy.
// Without the recovery the state is null against a configured policy, which deploys a new version.
func TestAccServiceResource_TrafficPolicyColdImportRecoversLivePolicy(t *testing.T) {
	SkipIfNotAcceptanceTest(t)
	const id = "svc_tp_import"
	m, server := newTrafficPolicyServer(t, id, trafficPolicyStaticWire)
	config := trafficPolicyService(id, "main:app", trafficPolicyStaticHCL)(server.URL)
	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: ProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				ResourceName:       "anyscale_service.test",
				ImportState:        true,
				ImportStateId:      id,
				ImportStatePersist: true,
				Config:             config,
				ImportStateCheck: func(states []*terraform.InstanceState) error {
					if len(states) != 1 {
						return fmt.Errorf("expected 1 imported instance state, got %d", len(states))
					}
					a := states[0].Attributes
					if a["traffic_policy.type"] != "STATIC" || a["traffic_policy.static.weights.vm-aws-us-east-2"] != "100" {
						return fmt.Errorf("imported traffic_policy = %v, want STATIC with vm-aws-us-east-2 = 100", a)
					}
					return nil
				},
			},
			{
				Config: config,
				Check:  expectTrafficPolicyApplies(m, 0, "an unchanged config after import must not deploy a new version"),
			},
		},
	})
}

func expectTrafficPolicyApplies(m *trafficPolicyMock, want int, why string) resource.TestCheckFunc {
	return func(*terraform.State) error {
		if got := m.applyCount(); got != want {
			return fmt.Errorf("PUT /services-v2/apply called %d time(s), want %d: %s", got, want, why)
		}
		return nil
	}
}

// TestAccServiceResource_TrafficPolicyColdImportOfEqualAndNull: an EQUAL policy imports as EQUAL, and
// a version with no policy imports null.
func TestAccServiceResource_TrafficPolicyColdImportOfEqualAndNull(t *testing.T) {
	SkipIfNotAcceptanceTest(t)
	for _, c := range []struct {
		name, live, extra, wantType string
	}{
		{"equal", trafficPolicyEqualLive, trafficPolicyEqualHCL, "EQUAL"},
		{"null", "", "", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			id := "svc_tp_import_" + c.name
			m, server := newTrafficPolicyServer(t, id, c.live)
			config := trafficPolicyService(id, "main:app", c.extra)(server.URL)
			resource.Test(t, resource.TestCase{
				ProtoV6ProviderFactories: ProtoV6ProviderFactories,
				Steps: []resource.TestStep{
					{
						ResourceName:       "anyscale_service.test",
						ImportState:        true,
						ImportStateId:      id,
						ImportStatePersist: true,
						Config:             config,
						ImportStateCheck: func(states []*terraform.InstanceState) error {
							if got := states[0].Attributes["traffic_policy.type"]; got != c.wantType {
								return fmt.Errorf("imported traffic_policy.type = %q, want %q", got, c.wantType)
							}
							return nil
						},
					},
					{Config: config, Check: expectTrafficPolicyApplies(m, 0, "an unchanged config after import must not deploy")},
				},
			})
		})
	}
}

// TestAccServiceResource_TrafficPolicyImportedPolicyIsNeverReplaced is the planning test for the
// shape import produces (Test B): a state holding a policy plans an in-place update, never a
// replacement, when the configuration drops it or changes it.
func TestAccServiceResource_TrafficPolicyImportedPolicyIsNeverReplaced(t *testing.T) {
	SkipIfNotAcceptanceTest(t)
	const id = "svc_tp_never_replaced"
	_, server := newTrafficPolicyServer(t, id, "")
	update := resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
		plancheck.ExpectResourceAction("anyscale_service.test", plancheck.ResourceActionUpdate),
	}}
	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: ProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{Config: trafficPolicyService(id, "main:app", trafficPolicyStaticHCL)(server.URL)},
			{Config: trafficPolicyService(id, "main:app", trafficPolicyEqualHCL)(server.URL), ConfigPlanChecks: update},
			{Config: trafficPolicyService(id, "main:app", "")(server.URL), ConfigPlanChecks: update},
			{Config: trafficPolicyService(id, "main:app", trafficPolicyStaticHCL50)(server.URL), ConfigPlanChecks: update},
		},
	})
}

// trafficPolicyFromUnknown renders a service whose traffic_policy comes from a value Terraform only
// knows at apply time (a new terraform_data's output), so the planned policy is wholly unknown.
func trafficPolicyFromUnknown(id, importPath, extra string) func(serverURL string) string {
	return func(serverURL string) string {
		return deployStrategyConfig(serverURL, id, trafficPolicyProject, importPath,
			extra+"\n  traffic_policy = terraform_data.policy.output\n") + `
resource "terraform_data" "policy" {
  input = {
    type = "STATIC"
    static = {
      weights = {
        "vm-aws-us-east-2" = 100
      }
    }
  }
}
`
	}
}

// TestAccServiceResource_TrafficPolicyUnknownUnderRolloutDeploys: a policy that resolves only at apply
// time, with nothing else changed, is a deploy: the plan marks the new version's name unknown, apply
// succeeds, and the resolved policy is sent. Treating an unknown policy as "no change" leaves
// version_name known and fails with an inconsistent result after apply.
func TestAccServiceResource_TrafficPolicyUnknownUnderRolloutDeploys(t *testing.T) {
	SkipIfNotAcceptanceTest(t)
	const id = "svc_tp_unknown_rollout"
	m, server := newTrafficPolicyServer(t, id, "")
	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: ProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{Config: trafficPolicyService(id, "main:app", "")(server.URL)},
			{
				Config: trafficPolicyFromUnknown(id, "main:app", "")(server.URL),
				ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectResourceAction("anyscale_service.test", plancheck.ResourceActionUpdate),
				}},
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("anyscale_service.test", "traffic_policy.type", "STATIC"),
					func(*terraform.State) error { return wantTrafficPolicy(m.configOf(t, 1), trafficPolicyStaticWire) },
				),
			},
			{
				Config:           trafficPolicyFromUnknown(id, "main:app", "")(server.URL),
				ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()}},
			},
		},
	})
}

// TestAccServiceResource_TrafficPolicyUnknownUnderInPlaceRejected: the same unknown policy under
// IN_PLACE is a plan error, not a silent apply that records weights the live version does not have.
func TestAccServiceResource_TrafficPolicyUnknownUnderInPlaceRejected(t *testing.T) {
	SkipIfNotAcceptanceTest(t)
	const id = "svc_tp_unknown_inplace"
	m, server := newTrafficPolicyServer(t, id, "")
	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: ProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{Config: trafficPolicyService(id, "main:app", "")(server.URL)},
			{
				Config: trafficPolicyFromUnknown(id, "main:app", `  rollout_strategy = "IN_PLACE"`)(server.URL),
				// PlanOnly: the refusal must come from the plan itself. Terraform plans again at apply
				// with the resolved value, which would hide a plan that let the unknown through.
				PlanOnly:    true,
				ExpectError: inPlaceTrafficPolicyError,
			},
		},
	})
	if m.applyCount() != 1 {
		t.Errorf("PUT /services-v2/apply called %d time(s), want 1 (the create): a refused plan must send nothing", m.applyCount())
	}
}
