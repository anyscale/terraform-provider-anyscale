package acctest

import (
	"encoding/json"
	"net/http"
	"sync"
	"testing"
)

// writeMockJSON answers a mock request with a JSON body at status. A nil body
// sends the status alone.
func writeMockJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if body != nil {
		_ = json.NewEncoder(w).Encode(body)
	}
}

// writeMockFail answers a mock request with the API's error-detail envelope.
func writeMockFail(w http.ResponseWriter, status int, detail string) {
	writeMockJSON(w, status, map[string]any{"error": map[string]any{"detail": detail}})
}

// takeWrites returns the writes recorded since the last call and resets the
// log, under mu.
func takeWrites(mu *sync.Mutex, writes *[]string) []string {
	mu.Lock()
	defer mu.Unlock()
	w := *writes
	*writes = nil
	return w
}

// pointTestClientAt points credential resolution at url with token for the
// duration of the test.
func pointTestClientAt(t *testing.T, url, token string) {
	t.Helper()
	t.Setenv("ANYSCALE_API_URL", url)
	t.Setenv("ANYSCALE_CLI_TOKEN", token)
}
