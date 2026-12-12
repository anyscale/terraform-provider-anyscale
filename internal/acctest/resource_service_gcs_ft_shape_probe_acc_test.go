package acctest

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"testing"
	"time"

	"github.com/anyscale/terraform-provider-anyscale/internal/provider"
)

// Gate 1 evidence probe, not a regression test. The ray_gcs_external_storage_config and
// tracing_config service fields are not modelled in the anyscale_service schema, so this deploys
// three services straight through PUT /api/v2/services-v2/apply and logs what the API stores for
// each version:
//
//	a) no ray_gcs_external_storage_config
//	b) ray_gcs_external_storage_config {enable: false}
//	c) ray_gcs_external_storage_config {address: <custom>}, then an IN_PLACE redeploy of the
//	   same service without the field, to see whether the custom address is kept
//	d) tracing_config {enabled: true, sampling_ratio: 0.5}, no fault-tolerance field
//
// It also logs whether the pinned cloud has Redis registered (true/false only). It asserts only
// that the API answers 202 and a GET; the logged lines are the output. A rejected apply is
// logged with its status and body, not failed, because the rejection is itself the answer.
// Every service is terminated and deleted, and the project and compute config are removed by
// their helpers. IDs are redacted in the log. Request model: RayGCSExternalStorageConfig and
// TracingConfig in the backend's services_base_api_models.
func TestAccServiceResource_GCSFTShapeProbeRealAPIResource(t *testing.T) {
	SkipIfNotAcceptanceTest(t)
	PreCheck(t)

	cloud, headInstanceType := pinnedWorkloadCloud(t)
	client, err := GetTestClient()
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()

	t.Logf("cloud has redis registered: %t", cloudHasRedisRegistered(t, ctx, cloud.ID))

	projectID, _, err := CreateEphemeralTestProjectForCloud(t, cloud.ID)
	if err != nil {
		t.Fatalf("create project: %v", err)
	}
	cc, err := CreateEphemeralComputeConfig(t, cloud.ID, headInstanceType)
	if err != nil {
		t.Fatalf("create compute config: %v", err)
	}

	variants := []struct {
		slug    string
		fields  map[string]any // extra apply fields, nil for none
		inPlace bool           // redeploy IN_PLACE without the extra fields after the first apply
	}{
		{"a-omitted", nil, false},
		{"b-enable-false", map[string]any{"ray_gcs_external_storage_config": map[string]any{"enable": false}}, false},
		{"c-custom-address", map[string]any{"ray_gcs_external_storage_config": map[string]any{"address": "redis.tfacc-probe.invalid:6379"}}, true},
		{"d-tracing", map[string]any{"tracing_config": map[string]any{"enabled": true, "sampling_ratio": 0.5}}, false},
	}
	for _, v := range variants {
		t.Run(v.slug, func(t *testing.T) {
			t.Parallel()
			name := UniqueName(t, "gcsft")
			newBody := func(strategy, marker string) map[string]any {
				return map[string]any{
					"name":              name,
					"project_id":        projectID,
					"build_id":          "anyscaleray2561-slim-py312-cu129",
					"compute_config_id": cc.ConfigID,
					"rollout_strategy":  strategy,
					"ray_serve_config": map[string]any{
						"applications": []any{map[string]any{
							"import_path": "main:app",
							"runtime_env": map[string]any{
								"working_dir": "https://github.com/anyscale/first-service/archive/refs/heads/main.zip",
								"env_vars":    map[string]any{"PROBE": marker},
							},
						}},
					},
				}
			}
			body := newBody("ROLLOUT", "1")
			for k, f := range v.fields {
				body[k] = f
			}
			status, raw := probeDo(t, ctx, client, http.MethodPut, "/api/v2/services-v2/apply", body)
			if status != http.StatusAccepted {
				t.Logf("[%s] apply rejected: status %d body %s", v.slug, status, redactProbeIDs(string(raw)))
				return
			}
			serviceID := probeServiceID(raw)
			if serviceID == "" {
				t.Fatalf("[%s] apply returned 202 without a service id", v.slug)
			}
			t.Cleanup(func() { probeTeardown(t, ctx, client, serviceID) })

			logVersionConfigs(t, v.slug+" apply response", raw)
			status, raw = probeDo(t, ctx, client, http.MethodGet, "/api/v2/services-v2/"+serviceID, nil)
			if status != http.StatusOK {
				t.Fatalf("[%s] GET service: status %d", v.slug, status)
			}
			logVersionConfigs(t, v.slug+" GET", raw)

			if v.inPlace {
				// Same service, IN_PLACE, the field left out: does the backend keep it?
				status, raw = probeDo(t, ctx, client, http.MethodPut, "/api/v2/services-v2/apply", newBody("IN_PLACE", "2"))
				if status != http.StatusAccepted {
					t.Logf("[%s in-place redeploy] rejected: status %d body %s", v.slug, status, redactProbeIDs(string(raw)))
					return
				}
				logVersionConfigs(t, v.slug+" in-place apply response", raw)
				status, raw = probeDo(t, ctx, client, http.MethodGet, "/api/v2/services-v2/"+serviceID, nil)
				if status != http.StatusOK {
					t.Fatalf("[%s] GET after in-place: status %d", v.slug, status)
				}
				logVersionConfigs(t, v.slug+" in-place GET", raw)
			}
		})
	}
}

var probeIDPattern = regexp.MustCompile(`\b[a-z]{2,10}_[a-z0-9]{16,}\b`)

func redactProbeIDs(s string) string { return probeIDPattern.ReplaceAllString(s, "<id>") }

// probeDo sends one JSON request and returns the status and body.
func probeDo(t *testing.T, ctx context.Context, client *provider.Client, method, path string, payload any) (int, []byte) {
	t.Helper()
	var rd io.Reader
	if payload != nil {
		b, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		rd = bytes.NewReader(b)
	}
	resp, err := client.DoRequest(ctx, method, path, rd)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, raw
}

func probeServiceID(raw []byte) string {
	var r struct {
		Result struct {
			ID string `json:"id"`
		} `json:"result"`
	}
	_ = json.Unmarshal(raw, &r)
	return r.Result.ID
}

// logVersionConfigs logs ray_gcs_external_storage_config and tracing_config verbatim for every
// version object in a service response (primary_version, canary_version, versions[]).
func logVersionConfigs(t *testing.T, label string, raw []byte) {
	t.Helper()
	var r struct {
		Result map[string]json.RawMessage `json:"result"`
	}
	if err := json.Unmarshal(raw, &r); err != nil {
		t.Logf("[%s] unparseable response: %v", label, err)
		return
	}
	logOne := func(name string, v json.RawMessage) {
		var ver map[string]json.RawMessage
		if json.Unmarshal(v, &ver) != nil || ver == nil {
			t.Logf("[%s] %s: null", label, name)
			return
		}
		show := func(k string) string {
			if x, ok := ver[k]; ok {
				return redactProbeIDs(string(x))
			}
			return "<key absent>"
		}
		t.Logf("[%s] %s: ray_gcs_external_storage_config=%s tracing_config=%s",
			label, name, show("ray_gcs_external_storage_config"), show("tracing_config"))
	}
	for _, k := range []string{"primary_version", "canary_version"} {
		if v, ok := r.Result[k]; ok {
			logOne(k, v)
		}
	}
	var versions []json.RawMessage
	if json.Unmarshal(r.Result["versions"], &versions) == nil {
		for i, v := range versions {
			logOne(fmt.Sprintf("versions[%d]", i), v)
		}
	}
}

// probeTeardown terminates a probe service, waits for TERMINATED, then deletes it. Failures only
// log; the service sweeper is the backstop.
func probeTeardown(t *testing.T, ctx context.Context, client *provider.Client, serviceID string) {
	if status, _ := probeDo(t, ctx, client, http.MethodPost, "/api/v2/services-v2/"+serviceID+"/terminate", nil); status != http.StatusAccepted && status != http.StatusNotFound {
		t.Logf("warning: terminate answered %d", status)
	}
	deadline := time.Now().Add(8 * time.Minute)
	for time.Now().Before(deadline) {
		status, raw := probeDo(t, ctx, client, http.MethodGet, "/api/v2/services-v2/"+serviceID, nil)
		if status == http.StatusNotFound {
			return
		}
		var r struct {
			Result struct {
				CurrentState string `json:"current_state"`
			} `json:"result"`
		}
		_ = json.Unmarshal(raw, &r)
		if r.Result.CurrentState == "TERMINATED" {
			break
		}
		time.Sleep(10 * time.Second)
	}
	if status, _ := probeDo(t, ctx, client, http.MethodDelete, "/api/v2/services-v2/"+serviceID, nil); status != http.StatusNoContent && status != http.StatusNotFound {
		t.Logf("warning: delete answered %d; the service sweeper will collect it", status)
	}
}

// cloudHasRedisRegistered reports whether any resource of the cloud has Redis registered
// (memorydb, memorystore or a Kubernetes redis endpoint). True/false only; nothing else is logged.
func cloudHasRedisRegistered(t *testing.T, ctx context.Context, cloudID string) bool {
	t.Helper()
	client, err := GetTestClient()
	if err != nil {
		t.Fatal(err)
	}
	status, raw := probeDo(t, ctx, client, http.MethodGet, "/api/v2/clouds/"+cloudID+"/resources", nil)
	if status != http.StatusOK {
		t.Logf("cloud resources list answered %d; reporting false", status)
		return false
	}
	var page struct {
		Results []map[string]any `json:"results"`
	}
	if err := json.Unmarshal(raw, &page); err != nil {
		t.Logf("cloud resources unparseable; reporting false")
		return false
	}
	nonEmpty := func(v any) bool {
		switch x := v.(type) {
		case nil:
			return false
		case string:
			return x != ""
		case map[string]any:
			return len(x) > 0
		}
		return true
	}
	for _, res := range page.Results {
		if nonEmpty(res["memorydb_cluster_config"]) || nonEmpty(res["kubernetes_redis_endpoint"]) {
			return true
		}
		for _, cfgKey := range []string{"aws_config", "gcp_config", "kubernetes_config"} {
			cfg, _ := res[cfgKey].(map[string]any)
			for _, k := range []string{"memorydb_cluster_endpoint", "memorystore_endpoint", "redis_endpoint"} {
				if nonEmpty(cfg[k]) {
					return true
				}
			}
		}
	}
	return false
}
