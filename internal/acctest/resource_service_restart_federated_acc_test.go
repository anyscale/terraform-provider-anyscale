package acctest

import (
	"encoding/json"
	"fmt"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
)

// TestAccServiceResource_RestartKeepsFederatedConnectionsResource: restarting a terminated service
// whose config leaves connection_ids unset keeps its federated connection configs.
//
// The wire shapes are the ones a real backend returned. A version with only a federated config
// attached reports connection_ids = [] and connection_config_ids = ["ccfg_..."]. The backend takes
// the two request fields as the version's whole attached set whenever either is sent, so a restart
// that re-sent only connection_ids = [] produced a version reporting [] and [] - the federated
// config gone - while a restart sending both kept it.
//
// The mock applies that rule: the new version has exactly the connections the apply carried.
func TestAccServiceResource_RestartKeepsFederatedConnectionsResource(t *testing.T) {
	t.Parallel()
	SkipIfNotAcceptanceTest(t)

	const (
		name      = "outcome-restart-federated"
		federated = "ccfg_9b7k2m4x8q1w5e3r6t0y2u4i7o"
	)
	v1 := outcomeVersion{ID: "svcver_v1", Name: "v1", ImportPath: "main:app",
		ConnectionIDs: []string{}, ConnectionConfigIDs: []string{federated}}
	m, server := newOutcomeMock(t, "svc_outcome_restart_federated", name, func(n int, body map[string]any) outcomeApplyResult {
		if n == 1 {
			return outcomeCreateOf(v1)
		}
		v2 := outcomeVersion{ID: "svcver_v2", Name: "v2", ImportPath: "main:app"}
		_, sentIDs := body["connection_ids"]
		_, sentConfigs := body["connection_config_ids"]
		if sentIDs || sentConfigs {
			v2.ConnectionIDs, v2.ConnectionConfigIDs = anyStrings(body["connection_ids"]), anyStrings(body["connection_config_ids"])
		}
		return outcomeCreateOf(v2)
	})
	cfg := outcomeConfig(server.URL, name, "main:app", "")

	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: ProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{Config: cfg},
			{
				PreConfig: func() {
					m.setScript(outcomeSnapshot{CurrentState: "TERMINATED", GoalState: "TERMINATED", Primary: v1})
				},
				Config: cfg,
				Check: resource.ComposeAggregateTestCheckFunc(
					expectOutcomeApplyCount(m, 2),
					expectApplyBodyField(m, 1, "rollout_strategy", "ROLLOUT"),
					func(*terraform.State) error {
						body := m.applyBody(1)
						configs, _ := json.Marshal(body["connection_config_ids"])
						if want := fmt.Sprintf("[%q]", federated); string(configs) != want {
							return fmt.Errorf("restart sent connection_config_ids %s, want %s", configs, want)
						}
						ids, _ := json.Marshal(body["connection_ids"])
						if string(ids) != "[]" {
							return fmt.Errorf("restart sent connection_ids %s, want []", ids)
						}
						return nil
					},
				),
			},
		},
	})
}

// TestAccServiceResource_RestartExplicitConnectionsWinResource: restarting a terminated service
// whose config sets connection_ids replaces the whole attached set with that list. The restart must
// not re-read the live service and fill in its ids or its federated configs: a list replaces all of
// them, federated ones included, as the connection_ids description says.
func TestAccServiceResource_RestartExplicitConnectionsWinResource(t *testing.T) {
	t.Parallel()
	SkipIfNotAcceptanceTest(t)

	const (
		name       = "outcome-restart-explicit"
		configured = "cnn_configured_x"
		live       = "cnn_live_y"
		federated  = "ccfg_9b7k2m4x8q1w5e3r6t0y2u4i7o"
	)
	v1 := outcomeVersion{ID: "svcver_v1", Name: "v1", ImportPath: "main:app",
		ConnectionIDs: []string{live}, ConnectionConfigIDs: []string{federated}}
	m, server := newOutcomeMock(t, "svc_outcome_restart_explicit", name, func(n int, body map[string]any) outcomeApplyResult {
		if n == 1 {
			return outcomeCreateOf(v1)
		}
		v2 := outcomeVersion{ID: "svcver_v2", Name: "v2", ImportPath: "main:app"}
		v2.ConnectionIDs, v2.ConnectionConfigIDs = anyStrings(body["connection_ids"]), anyStrings(body["connection_config_ids"])
		return outcomeCreateOf(v2)
	})
	cfg := outcomeConfig(server.URL, name, "main:app", fmt.Sprintf("  connection_ids    = [%q]", configured))

	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: ProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{Config: cfg},
			{
				PreConfig: func() {
					m.setScript(outcomeSnapshot{CurrentState: "TERMINATED", GoalState: "TERMINATED", Primary: v1})
				},
				Config: cfg,
				Check: resource.ComposeAggregateTestCheckFunc(
					expectOutcomeApplyCount(m, 2),
					expectApplyBodyField(m, 1, "rollout_strategy", "ROLLOUT"),
					func(*terraform.State) error {
						body := m.applyBody(1)
						ids, _ := json.Marshal(body["connection_ids"])
						if want := fmt.Sprintf("[%q]", configured); string(ids) != want {
							return fmt.Errorf("restart sent connection_ids %s, want %s", ids, want)
						}
						if configs, present := body["connection_config_ids"]; present && configs != nil {
							return fmt.Errorf("restart sent connection_config_ids %v, want none: the configured list replaces the live set", configs)
						}
						return nil
					},
				),
			},
		},
	})
}

// anyStrings reads a decoded JSON array of strings, nil for anything else.
func anyStrings(v any) []string {
	list, ok := v.([]any)
	if !ok {
		return nil
	}
	out := make([]string, 0, len(list))
	for _, e := range list {
		s, _ := e.(string)
		out = append(out, s)
	}
	return out
}
