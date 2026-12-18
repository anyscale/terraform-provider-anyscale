// Mock-backed tests for the IN_PLACE update carrying the live version's
// ray_gcs_external_storage_config and tracing_config. The backend rejects an in-place upgrade
// with 400 "non-ray-serve config has been altered" when those fields, set outside Terraform,
// are left out of the request, so the provider reads the live primary version and sends them
// back unchanged. ROLLOUT deploys the config it is sent and must not carry them.
//
// The field shapes are the ones the real API returned: ray_gcs_external_storage_config
// {address, redis_certificate_path, enable} and tracing_config
// {exporter_import_path: null, sampling_ratio, enabled}.
package acctest

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
)

const (
	liveGCSConfigJSON     = `{"address":"redis.tfacc-probe.invalid:6379","redis_certificate_path":"/etc/ssl/certs/ca-certificates.crt","enable":true}`
	liveTracingConfigJSON = `{"exporter_import_path":null,"sampling_ratio":0.5,"enabled":true}`
)

// inPlaceCarryMock serves one service whose primary version carries the given extra fields, and
// records every apply body.
type inPlaceCarryMock struct {
	mu         sync.Mutex
	applies    []map[string]json.RawMessage
	terminated int32
	versions   int32 // versions created: every apply except an IN_PLACE upgrade, as the backend does
}

func (m *inPlaceCarryMock) apply(t *testing.T, i int) map[string]json.RawMessage {
	t.Helper()
	m.mu.Lock()
	defer m.mu.Unlock()
	if i >= len(m.applies) {
		t.Fatalf("apply %d not captured (have %d)", i, len(m.applies))
	}
	return m.applies[i]
}

// inPlaceCarryServiceJSON is deployStrategyServiceJSON with ray_gcs_external_storage_config and
// tracing_config set on the primary version as given (an empty string means JSON null).
func inPlaceCarryServiceJSON(t *testing.T, id, name, projectID, state, versionID, gcs, tracing string) string {
	t.Helper()
	var svc map[string]any
	if err := json.Unmarshal([]byte(deployStrategyServiceJSON(id, name, projectID, state, versionID)), &svc); err != nil {
		t.Fatal(err)
	}
	pv := svc["primary_version"].(map[string]any)
	for k, v := range map[string]string{"ray_gcs_external_storage_config": gcs, "tracing_config": tracing} {
		if v == "" {
			pv[k] = nil
		} else {
			pv[k] = json.RawMessage(v)
		}
	}
	out, err := json.Marshal(svc)
	if err != nil {
		t.Fatal(err)
	}
	return string(out)
}

func newInPlaceCarryServer(t *testing.T, serviceID, name, projectID, gcs, tracing string) (*inPlaceCarryMock, *httptest.Server) {
	t.Helper()
	m := &inPlaceCarryMock{}
	body := func() string {
		state := "RUNNING"
		if atomic.LoadInt32(&m.terminated) == 1 {
			state = "TERMINATED"
		}
		return inPlaceCarryServiceJSON(t, serviceID, name, projectID, state, fmt.Sprintf("svcver_carry_%d", atomic.LoadInt32(&m.versions)), gcs, tracing)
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
		m.mu.Unlock()
		if string(req["rollout_strategy"]) != `"IN_PLACE"` {
			atomic.AddInt32(&m.versions, 1)
		}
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

// runInPlaceCarryCase creates the service (ROLLOUT, as Create always does), then applies a
// ray_serve_config change with updatedExtra (the strategy line) and hands the update's apply
// body to check.
func runInPlaceCarryCase(t *testing.T, serviceID, gcs, tracing, updatedExtra string, check func(body map[string]json.RawMessage) error) {
	t.Helper()
	const projectID = "prj_inplace_carry"
	name := serviceID
	m, server := newInPlaceCarryServer(t, serviceID, name, projectID, gcs, tracing)

	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: ProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{Config: deployStrategyConfig(server.URL, name, projectID, "main:app", "")},
			{
				Config: deployStrategyConfig(server.URL, name, projectID, "main:app_v2", updatedExtra),
				Check: func(*terraform.State) error {
					return check(m.apply(t, 1))
				},
			},
		},
	})
}

func wantRawField(body map[string]json.RawMessage, field, want string) error {
	got, ok := body[field]
	if !ok {
		return fmt.Errorf("apply body has no %s, want %s", field, want)
	}
	var g, w any
	if err := json.Unmarshal(got, &g); err != nil {
		return err
	}
	if err := json.Unmarshal([]byte(want), &w); err != nil {
		return err
	}
	if fmt.Sprint(g) != fmt.Sprint(w) {
		return fmt.Errorf("apply body %s = %s, want %s", field, got, want)
	}
	return nil
}

func wantNoField(body map[string]json.RawMessage, field string) error {
	if got, ok := body[field]; ok {
		return fmt.Errorf("apply body carries %s = %s, want it absent", field, got)
	}
	return nil
}

// TestAccServiceResource_InPlaceCarriesLiveGCSAndTracing: an IN_PLACE update resends both fields
// from the live primary version.
func TestAccServiceResource_InPlaceCarriesLiveGCSAndTracing(t *testing.T) {
	SkipIfNotAcceptanceTest(t)
	runInPlaceCarryCase(t, "svc_inplace_carry", liveGCSConfigJSON, liveTracingConfigJSON,
		`  rollout_strategy = "IN_PLACE"`, func(body map[string]json.RawMessage) error {
			if err := wantRawField(body, "rollout_strategy", `"IN_PLACE"`); err != nil {
				return err
			}
			if err := wantRawField(body, "ray_gcs_external_storage_config", liveGCSConfigJSON); err != nil {
				return err
			}
			return wantRawField(body, "tracing_config", liveTracingConfigJSON)
		})
}

// TestAccServiceResource_InPlaceDisablesNullLiveGCSOmitsTracing: with both fields null on the live
// version, an IN_PLACE update sends {"enable":false} for GCS (so the backend does not re-enable
// the default) and no tracing_config.
func TestAccServiceResource_InPlaceDisablesNullLiveGCSOmitsTracing(t *testing.T) {
	SkipIfNotAcceptanceTest(t)
	runInPlaceCarryCase(t, "svc_inplace_null", "", "",
		`  rollout_strategy = "IN_PLACE"`, func(body map[string]json.RawMessage) error {
			if err := wantRawField(body, "ray_gcs_external_storage_config", `{"enable":false}`); err != nil {
				return err
			}
			return wantNoField(body, "tracing_config")
		})
}

// TestAccServiceResource_RolloutOmitsLiveGCSAndTracing: a ROLLOUT update does not carry the live
// fields; the config sent is the full spec.
func TestAccServiceResource_RolloutOmitsLiveGCSAndTracing(t *testing.T) {
	SkipIfNotAcceptanceTest(t)
	runInPlaceCarryCase(t, "svc_rollout_nocarry", liveGCSConfigJSON, liveTracingConfigJSON,
		"", func(body map[string]json.RawMessage) error {
			if err := wantRawField(body, "rollout_strategy", `"ROLLOUT"`); err != nil {
				return err
			}
			if err := wantNoField(body, "ray_gcs_external_storage_config"); err != nil {
				return err
			}
			return wantNoField(body, "tracing_config")
		})
}
