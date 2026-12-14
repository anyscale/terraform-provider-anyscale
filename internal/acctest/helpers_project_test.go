package acctest

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
)

// POST /api/v2/projects returns only {"result": {"id": ...}} - the name is not
// echoed - so CreateEphemeralTestProjectForCloud must hand back the name it
// sent. This pins that contract; it is a guard, not a regression for a bug (the
// helper always returned the requested name).
func TestCreateEphemeralTestProjectForCloudUsesRequestedNameWhenNotEchoed(t *testing.T) {
	var sentName string
	mux := http.NewServeMux()
	handler := func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.Method {
		case http.MethodPost:
			raw, _ := io.ReadAll(r.Body)
			var req struct {
				Name string `json:"name"`
			}
			_ = json.Unmarshal(raw, &req)
			sentName = req.Name
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"result":{"id":"prj_mock_created"}}`))
		default: // cleanup DELETE
			w.WriteHeader(http.StatusNoContent)
		}
	}
	mux.HandleFunc("/api/v2/projects", handler)
	mux.HandleFunc("/api/v2/projects/", handler)
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	pointResolverAt(t, server.URL)

	id, name, err := CreateEphemeralTestProjectForCloud(t, "cld_mock")
	if err != nil {
		t.Fatalf("CreateEphemeralTestProjectForCloud: %v", err)
	}
	if id != "prj_mock_created" {
		t.Errorf("project id = %q, want prj_mock_created", id)
	}
	if name == "" || name != sentName {
		t.Errorf("project name = %q, want the name sent in the request (%q)", name, sentName)
	}
}

// GET /api/v2/clouds/{id}/additional_instance_types returns one entry per cloud
// resource with its instance types nested under instance_types[]; the helper
// must read that nested shape. Decoding a flat results[]{name,cpu_count} makes
// every K8S compute-config test skip silently, because the name is always "".
func TestResolveK8sInstanceTypeReadsNestedInstanceTypes(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v2/clouds/cld_k8s/additional_instance_types", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"results":[
			{"cloud_resource_id":"cldrsrc_a","instance_types":[
				{"name":"8CPU-32GB","cpu_count":8,"gpu_count":0},
				{"name":"gpu-1xA10","cpu_count":4,"gpu_count":1},
				{"name":"4CPU-16GB","cpu_count":4,"gpu_count":0}]},
			{"cloud_resource_id":"cldrsrc_b","instance_types":[
				{"name":"2CPU-8GB","cpu_count":2,"gpu_count":0}]}],
			"metadata":{"total":2,"next_paging_token":null}}`))
	})
	// cldrsrc_a is the default resource; the secondary cldrsrc_b has a smaller
	// shape that is not valid for a config created with cloud_id only.
	mux.HandleFunc("/api/v2/clouds/cld_k8s/resources", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"results":[
			{"cloud_resource_id":"cldrsrc_b","name":"secondary","is_default":false},
			{"cloud_resource_id":"cldrsrc_a","name":"primary","is_default":true}],
			"metadata":{"total":2,"next_paging_token":null}}`))
	})
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	pointResolverAt(t, server.URL)

	if got := ResolveK8sInstanceType(t, "cld_k8s"); got != "4CPU-16GB" {
		t.Errorf("ResolveK8sInstanceType = %q, want the smallest CPU-only type of the default resource %q", got, "4CPU-16GB")
	}
}
