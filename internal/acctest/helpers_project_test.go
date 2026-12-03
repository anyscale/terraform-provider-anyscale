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
