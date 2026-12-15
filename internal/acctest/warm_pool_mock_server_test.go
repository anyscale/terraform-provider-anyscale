package acctest

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// warmPoolMockServer is a stateful fake of the warm pool routes, following
// the live OpenAPI spec and the backend's service rules:
//   - POST creates (201) and 409s on a taken name; the body's omitted
//     cloud_resource resolves to the cloud's only eligible resource.
//   - PUT is an upsert; on an existing pool it 409s when any setting other
//     than idle_timeout_seconds and max_host_age_seconds differs, and a limit
//     left out takes its default (max_host_age_seconds: null).
//   - PUT rejects a body that carries "name" with 422 extra_forbidden: the
//     name is the path's only; cloud_resource is accepted, with or without.
//   - GET and DELETE of a missing pool are 404; DELETE answers 204.
//   - An empty advanced_instance_config is stored as null.
type warmPoolMockServer struct {
	*httptest.Server
	t  *testing.T
	mu sync.Mutex

	cloudID, resourceID string
	// resourceNameOnPool controls whether WarmPool.cloud_resource_name is set;
	// the name is always available from the cloud resources list.
	resourceName       string
	resourceNameOnPool bool

	pools map[string]map[string]any
	seq   int
	// replaceAtGet, when positive, counts down on each pool GET and replaces
	// the pool (new ID, same name) as the count reaches zero, before that GET
	// is answered. It lands a replacement between a resource's refresh and the
	// guard read inside Update or Delete.
	replaceAtGet int
	calls        []string
}

func newWarmPoolMockServer(t *testing.T) *warmPoolMockServer {
	t.Helper()
	m := &warmPoolMockServer{
		t: t, cloudID: "cld_mockwarmpool0000000000000", resourceID: "cldrsrc_mockwarmpool0000000000",
		resourceName: "mock-aws-vm", resourceNameOnPool: true, pools: map[string]map[string]any{},
	}
	m.Server = httptest.NewServer(http.HandlerFunc(m.serve))
	t.Cleanup(m.Close)
	return m
}

func (m *warmPoolMockServer) providerBlock() string {
	return fmt.Sprintf("\nprovider \"anyscale\" {\n  api_url = %q\n  token   = \"mock-token\"\n}\n", m.URL)
}

func (m *warmPoolMockServer) takeCalls() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	c := m.calls
	m.calls = nil
	return c
}

func (m *warmPoolMockServer) deletePool(name string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.pools, name)
}

// replacePool re-creates the named pool under a new ID, as a delete followed
// by a create of the same name does outside Terraform.
func (m *warmPoolMockServer) replacePool(name string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	old := m.pools[name]
	m.seq++
	old["id"] = fmt.Sprintf("wp_%026d", m.seq)
}

// replaceOnGet replaces the named pool as the nth pool GET from now arrives.
func (m *warmPoolMockServer) replaceOnGet(n int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.replaceAtGet = n
}

func (m *warmPoolMockServer) poolID(name string) string {
	m.mu.Lock()
	defer m.mu.Unlock()
	id, _ := m.pools[name]["id"].(string)
	return id
}

func (m *warmPoolMockServer) reply(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if body != nil {
		_ = json.NewEncoder(w).Encode(body)
	}
}

func (m *warmPoolMockServer) fail(w http.ResponseWriter, status int, detail string) {
	m.reply(w, status, map[string]any{"error": map[string]any{"detail": detail}})
}

func (m *warmPoolMockServer) poolJSON(p map[string]any) map[string]any {
	out := map[string]any{}
	for k, v := range p {
		out[k] = v
	}
	if !m.resourceNameOnPool {
		out["cloud_resource_name"] = nil
	}
	return out
}

func (m *warmPoolMockServer) serve(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	m.mu.Lock()
	defer m.mu.Unlock()
	base := "/api/v2/clouds/" + m.cloudID
	path := r.URL.Path
	switch {
	case path == base+"/warm_pool_cloud_resources" && r.Method == http.MethodGet:
		m.reply(w, http.StatusOK, map[string]any{"results": []any{
			map[string]any{"id": m.resourceID, "name": m.resourceName, "unsupported_reason": nil},
		}, "metadata": map[string]any{"total_is_lower_bound": false}})
	case path == base+"/warm_pools" && r.Method == http.MethodPost:
		m.calls = append(m.calls, "POST")
		var req map[string]any
		_ = json.Unmarshal(body, &req)
		name, _ := req["name"].(string)
		if _, taken := m.pools[name]; taken {
			m.fail(w, http.StatusConflict, fmt.Sprintf("Cloud %s already has a warm pool named %q.", m.cloudID, name))
			return
		}
		m.reply(w, http.StatusCreated, map[string]any{"result": m.poolJSON(m.insert(name, req))})
	case strings.HasPrefix(path, base+"/warm_pools/"):
		name := strings.TrimPrefix(path, base+"/warm_pools/")
		pool, ok := m.pools[name]
		switch r.Method {
		case http.MethodGet:
			if m.replaceAtGet > 0 {
				m.replaceAtGet--
				if m.replaceAtGet == 0 && ok {
					m.seq++
					pool["id"] = fmt.Sprintf("wp_%026d", m.seq)
				}
			}
			if !ok {
				m.fail(w, http.StatusNotFound, fmt.Sprintf("Cloud %s has no warm pool named %q.", m.cloudID, name))
				return
			}
			m.reply(w, http.StatusOK, map[string]any{"result": m.poolJSON(pool)})
		case http.MethodPut:
			m.calls = append(m.calls, "PUT")
			var req map[string]any
			_ = json.Unmarshal(body, &req)
			if _, named := req["name"]; named {
				m.reply(w, http.StatusUnprocessableEntity, map[string]any{"detail": []any{map[string]any{
					"type": "extra_forbidden", "loc": []any{"body", "name"}, "msg": "Extra inputs are not permitted"}}})
				return
			}
			if !ok {
				m.reply(w, http.StatusOK, map[string]any{"result": m.poolJSON(m.insert(name, req))})
				return
			}
			for _, k := range []string{"instance_type", "market"} {
				if req[k] != pool[k] {
					m.fail(w, http.StatusConflict, fmt.Sprintf("Warm pool %q exists with other values for %s. Only the idle timeout and max host age can change.", name, k))
					return
				}
			}
			if cr, set := req["cloud_resource"].(string); set && cr != m.resourceID && cr != m.resourceName {
				m.fail(w, http.StatusConflict, fmt.Sprintf("Warm pool %q exists with other values for cloud_resource.", name))
				return
			}
			pool["idle_timeout_seconds"] = req["idle_timeout_seconds"]
			pool["max_host_age_seconds"] = req["max_host_age_seconds"]
			m.reply(w, http.StatusOK, map[string]any{"result": m.poolJSON(pool)})
		case http.MethodDelete:
			m.calls = append(m.calls, "DELETE")
			if !ok {
				m.fail(w, http.StatusNotFound, fmt.Sprintf("Cloud %s has no warm pool named %q.", m.cloudID, name))
				return
			}
			delete(m.pools, name)
			w.WriteHeader(http.StatusNoContent)
		}
	default:
		m.t.Errorf("mock: unexpected request %s %s", r.Method, r.URL.String())
		m.fail(w, http.StatusNotFound, "Not Found")
	}
}

// insert stores a pool from a create or apply body, with the API's defaults.
func (m *warmPoolMockServer) insert(name string, req map[string]any) map[string]any {
	m.seq++
	market := "ON_DEMAND"
	if v, ok := req["market"].(string); ok && v != "" {
		market = v
	}
	zones := req["zones"]
	if zones == nil {
		zones = []any{}
	}
	idle := float64(600)
	if v, ok := req["idle_timeout_seconds"].(float64); ok {
		idle = v
	}
	var advanced any
	if cfg, ok := req["advanced_instance_config"].(map[string]any); ok && len(cfg) > 0 {
		advanced = cfg
	}
	p := map[string]any{
		"id": fmt.Sprintf("wp_%026d", m.seq), "name": name, "cloud_id": m.cloudID,
		"cloud_resource_id": m.resourceID, "cloud_resource_name": m.resourceName,
		"instance_type": req["instance_type"], "market": market, "zones": zones,
		"advanced_instance_config": advanced, "idle_timeout_seconds": idle,
		"max_host_age_seconds": req["max_host_age_seconds"], "creator_id": "usr_mock",
		"created_at": "2026-12-10T00:00:00+00:00", "updated_at": "2026-12-10T00:00:00+00:00",
	}
	m.pools[name] = p
	return p
}
