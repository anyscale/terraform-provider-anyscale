package provider

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// waitForServiceHold had no direct test: only its settled predicate did. This
// drives the poll loop against a mock service for each outcome it names.
func TestWaitForServiceHold(t *testing.T) {
	const serviceID = "svc_wait"
	const canaryID = "v2"

	clientFor := func(t *testing.T, body string) *Client {
		t.Helper()
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodGet || r.URL.Path != "/api/v2/services-v2/"+serviceID {
				t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
				w.WriteHeader(http.StatusNotFound)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"result":`+body+`}`)
		}))
		t.Cleanup(srv.Close)
		return NewClientWithToken(srv.URL, "test-token")
	}
	wait := func(client *Client, timeout time.Duration) (*ServiceResult, error) {
		return waitForServiceHoldWithTiming(context.Background(), client, serviceID, canaryID, 10, timeout, time.Millisecond)
	}

	t.Run("holds", func(t *testing.T) {
		client := clientFor(t, `{"id":"svc_wait","current_state":"RUNNING","goal_state":"RUNNING",`+
			`"canary_version":{"id":"v2","current_state":"RUNNING","current_weight":10,"target_weight":10}}`)
		svc, err := wait(client, time.Second)
		if err != nil {
			t.Fatalf("waitForServiceHold: %v", err)
		}
		if svc.CanaryVersion == nil || svc.CanaryVersion.ID != canaryID {
			t.Fatalf("returned service has canary %+v, want %s", svc.CanaryVersion, canaryID)
		}
	})

	t.Run("terminated", func(t *testing.T) {
		client := clientFor(t, `{"id":"svc_wait","current_state":"TERMINATED","goal_state":"TERMINATED",`+
			`"canary_version":{"id":"v2","current_state":"RUNNING","current_weight":10,"target_weight":10}}`)
		_, err := wait(client, time.Second)
		if err == nil || !strings.Contains(err.Error(), "service was terminated") {
			t.Fatalf("got %v, want the terminated error", err)
		}
	})

	t.Run("canary gone", func(t *testing.T) {
		client := clientFor(t, `{"id":"svc_wait","current_state":"RUNNING","goal_state":"RUNNING"}`)
		_, err := wait(client, time.Second)
		if err == nil || !strings.Contains(err.Error(), "no longer present") {
			t.Fatalf("got %v, want the canary-gone error", err)
		}
	})

	t.Run("canary failed", func(t *testing.T) {
		client := clientFor(t, `{"id":"svc_wait","current_state":"RUNNING","goal_state":"RUNNING",`+
			`"canary_version":{"id":"v2","current_state":"SYSTEM_FAILURE","current_weight":10,"target_weight":10},`+
			`"service_status_checklist":{"per_version":[{"version_id":"v2","items":[{"state":"UNHEALTHY"}]}]}}`)
		_, err := wait(client, time.Second)
		if !errors.Is(err, errServiceCanaryFailed) {
			t.Fatalf("got %v, want errServiceCanaryFailed", err)
		}
	})

	t.Run("times out", func(t *testing.T) {
		client := clientFor(t, `{"id":"svc_wait","current_state":"RUNNING","goal_state":"RUNNING",`+
			`"canary_version":{"id":"v2","current_state":"RUNNING","current_weight":5,"target_weight":10}}`)
		_, err := wait(client, 20*time.Millisecond)
		if err == nil || !strings.Contains(err.Error(), "timed out after") {
			t.Fatalf("got %v, want the timeout error", err)
		}
	})
}
