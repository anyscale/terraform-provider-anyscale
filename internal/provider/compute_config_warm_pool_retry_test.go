package provider

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"
)

// withFastComputeConfigWarmPoolRetryBackoff shortens the package-level retry
// waits to milliseconds for a test and restores them afterward.
func withFastComputeConfigWarmPoolRetryBackoff(t *testing.T) {
	t.Helper()
	origInitial, origMax := computeConfigWarmPoolRetryInitialBackoff, computeConfigWarmPoolRetryMaxBackoff
	computeConfigWarmPoolRetryInitialBackoff = time.Millisecond
	computeConfigWarmPoolRetryMaxBackoff = 3 * time.Millisecond
	t.Cleanup(func() {
		computeConfigWarmPoolRetryInitialBackoff, computeConfigWarmPoolRetryMaxBackoff = origInitial, origMax
	})
}

// warmPoolNotVisibleBody is the 422 wire body for a node group naming a warm
// pool that does not exist yet. The detail uses Go's %q quoting, as the
// backend's error text does; JSON escapes the quotes on the wire, as it does
// for the real response.
func warmPoolNotVisibleBody(poolName string) string {
	detail := fmt.Sprintf(
		`Validation Error: generate instance group configs: node group %q names warm pool %q, which does not exist in this cloud`,
		"m5.xlarge", poolName,
	)
	body, err := json.Marshal(map[string]any{"error": map[string]any{"detail": detail}})
	if err != nil {
		panic(err)
	}
	return string(body)
}

func warmPoolRetryTestRequest(t *testing.T, poolName string) (*computeTemplateRequest, string, []string) {
	t.Helper()
	req := &computeTemplateRequest{
		Name: "cfg",
		Config: computeTemplateConfig{
			CloudID: "cld_x",
			HeadNodeType: map[string]interface{}{
				"name":          "head",
				"instance_type": "m5.large",
			},
			WorkerNodeTypes: []map[string]interface{}{{
				"name":          "m5.xlarge",
				"instance_type": "m5.xlarge",
				"warm_pool":     poolName,
			}},
			DeploymentConfigs: []cloudDeploymentComputeConfig{{
				HeadNodeType: map[string]interface{}{
					"name":          "head",
					"instance_type": "m5.large",
				},
				WorkerNodeTypes: []map[string]interface{}{{
					"name":          "m5.xlarge",
					"instance_type": "m5.xlarge",
					"warm_pool":     poolName,
				}},
			}},
		},
	}
	body, err := json.Marshal(req)
	if err != nil {
		t.Fatalf("marshal request: %v", err)
	}
	return req, string(body), warmPoolNamesInComputeTemplateRequest(req)
}

func TestPostComputeTemplateWithWarmPoolRetry_Two422Then200Succeeds(t *testing.T) {
	withFastComputeConfigWarmPoolRetryBackoff(t)
	_, rawBody, names := warmPoolRetryTestRequest(t, "tfacc-wp-test")

	var requestCount int
	var bodies []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requestCount++
		var buf bytes.Buffer
		_, _ = buf.ReadFrom(r.Body)
		bodies = append(bodies, buf.String())
		if requestCount <= 2 {
			w.WriteHeader(http.StatusUnprocessableEntity)
			_, _ = w.Write([]byte(warmPoolNotVisibleBody("tfacc-wp-test")))
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"result":{"id":"cpt_ok","name":"cfg","version":1}}`))
	}))
	defer server.Close()
	client := NewClientWithToken(server.URL, "test-token")

	result, err := postComputeTemplateWithWarmPoolRetry(context.Background(), client, strings.NewReader(rawBody), names)
	if err != nil {
		t.Fatalf("two warm-pool 422s then 200 must succeed, got: %v", err)
	}
	if result.Result.ID != "cpt_ok" {
		t.Errorf("result ID = %q, want cpt_ok", result.Result.ID)
	}
	if requestCount != 3 {
		t.Errorf("request count = %d, want 3 (two 422s, then success)", requestCount)
	}
	if len(bodies) != 3 {
		t.Fatalf("recorded %d bodies, want 3", len(bodies))
	}
	for i, b := range bodies {
		if b == "" || b != bodies[0] {
			t.Errorf("attempt %d body = %q, want the original body %q resent", i+1, b, bodies[0])
		}
	}
}

func TestPostComputeTemplateWithWarmPoolRetry_Persistent422SurfacesOriginalError(t *testing.T) {
	withFastComputeConfigWarmPoolRetryBackoff(t)
	_, rawBody, names := warmPoolRetryTestRequest(t, "tfacc-wp-test")
	responseBody := warmPoolNotVisibleBody("tfacc-wp-test")

	var requestCount int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requestCount++
		w.WriteHeader(http.StatusUnprocessableEntity)
		_, _ = w.Write([]byte(responseBody))
	}))
	defer server.Close()
	client := NewClientWithToken(server.URL, "test-token")

	_, err := postComputeTemplateWithWarmPoolRetry(context.Background(), client, strings.NewReader(rawBody), names)
	if err == nil {
		t.Fatal("expected the persistent warm-pool 422 to surface after the retry bound")
	}
	var statusErr *UnexpectedStatusError
	if !errors.As(err, &statusErr) || statusErr.StatusCode != http.StatusUnprocessableEntity {
		t.Errorf("error = %v, want the original 422 UnexpectedStatusError", err)
	}
	if !strings.Contains(warmPoolErrorDetail(statusErr.Body), `names warm pool "tfacc-wp-test", which does not exist in this cloud`) {
		t.Errorf("error body = %q, want the original warm-pool message surfaced", statusErr.Body)
	}
	if requestCount != computeConfigWarmPoolRetryMaxAttempts {
		t.Errorf("request count = %d, want exactly %d (the bound must be enforced)", requestCount, computeConfigWarmPoolRetryMaxAttempts)
	}
}

func TestPostComputeTemplateWithWarmPoolRetry_OtherErrorsNotRetried(t *testing.T) {
	withFastComputeConfigWarmPoolRetryBackoff(t)
	_, rawBody, names := warmPoolRetryTestRequest(t, "tfacc-wp-requested")

	cases := []struct {
		name   string
		status int
		body   string
		want   string
	}{
		{
			name:   "another_pool_name",
			status: http.StatusUnprocessableEntity,
			body:   warmPoolNotVisibleBody("tfacc-wp-other"),
			want:   `names warm pool "tfacc-wp-other", which does not exist in this cloud`,
		},
		{
			name:   "different_warm_pool_message",
			status: http.StatusUnprocessableEntity,
			body:   `{"error":{"detail":"Validation Error: node group \"m5.xlarge\" sets instance type m5.large, but warm pool \"tfacc-wp-requested\" uses m5.xlarge"}}`,
			want:   `but warm pool "tfacc-wp-requested" uses m5.xlarge`,
		},
		{
			name:   "another_status_same_text",
			status: http.StatusBadRequest,
			body:   warmPoolNotVisibleBody("tfacc-wp-requested"),
			want:   `names warm pool "tfacc-wp-requested", which does not exist in this cloud`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var requestCount int
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requestCount++
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer server.Close()
			client := NewClientWithToken(server.URL, "test-token")

			_, err := postComputeTemplateWithWarmPoolRetry(context.Background(), client, strings.NewReader(rawBody), names)
			if err == nil {
				t.Fatal("expected the response error to surface")
			}
			if requestCount != 1 {
				t.Errorf("request count = %d, want exactly 1 (this must not be retried)", requestCount)
			}
			var statusErr *UnexpectedStatusError
			if !errors.As(err, &statusErr) {
				t.Fatalf("error = %v, want an UnexpectedStatusError", err)
			}
			if !strings.Contains(warmPoolErrorDetail(statusErr.Body), tc.want) {
				t.Errorf("error body detail = %q, want %q surfaced", warmPoolErrorDetail(statusErr.Body), tc.want)
			}
		})
	}
}

func TestIsWarmPoolNotVisibleYet_NamesMatchedPool(t *testing.T) {
	matched := ""
	predicate := isWarmPoolNotVisibleYet([]string{"tfacc-wp-a", "tfacc-wp-b"}, &matched)
	err := &UnexpectedStatusError{
		StatusCode: http.StatusUnprocessableEntity,
		Body:       warmPoolNotVisibleBody("tfacc-wp-b"),
	}
	if !predicate(err) {
		t.Fatal("expected the exact warm-pool 422 for a pool in the request to match")
	}
	if matched != "tfacc-wp-b" {
		t.Errorf("matched = %q, want tfacc-wp-b", matched)
	}
}

func TestWarmPoolNamesInComputeTemplateRequest(t *testing.T) {
	req := &computeTemplateRequest{
		Config: computeTemplateConfig{
			HeadNodeType: map[string]interface{}{"warm_pool": "head-top"},
			WorkerNodeTypes: []map[string]interface{}{
				{"warm_pool": "worker-top"},
				{"name": "no-pool"},
			},
			DeploymentConfigs: []cloudDeploymentComputeConfig{
				{
					HeadNodeType:    map[string]interface{}{"warm_pool": "head-top"},
					WorkerNodeTypes: []map[string]interface{}{{"warm_pool": "worker-top"}},
				},
				{
					HeadNodeType: map[string]interface{}{
						"warm_pool": "head-extra",
						"head_options": []interface{}{
							map[string]interface{}{"warm_pool": "option-pool"},
						},
					},
					WorkerNodeTypes: []map[string]interface{}{{"warm_pool": "worker-extra"}},
				},
			},
		},
	}
	got := warmPoolNamesInComputeTemplateRequest(req)
	want := []string{"head-extra", "head-top", "option-pool", "worker-extra", "worker-top"}
	if !slices.Equal(got, want) {
		t.Errorf("warm pool names = %v, want %v", got, want)
	}
}

func TestPostComputeTemplateWithWarmPoolRetry_HonorsContextCancellation(t *testing.T) {
	_, rawBody, names := warmPoolRetryTestRequest(t, "tfacc-wp-test")

	var requestCount int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requestCount++
		w.WriteHeader(http.StatusUnprocessableEntity)
		_, _ = w.Write([]byte(warmPoolNotVisibleBody("tfacc-wp-test")))
	}))
	defer server.Close()
	client := NewClientWithToken(server.URL, "test-token")

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err := postComputeTemplateWithWarmPoolRetry(ctx, client, strings.NewReader(rawBody), names)
	elapsed := time.Since(start)
	if err == nil {
		t.Fatal("expected the cancelled context to end the retries with an error")
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("error = %v, want it to wrap context.DeadlineExceeded", err)
	}
	if elapsed > 2*time.Second {
		t.Errorf("returned after %v, want it to stop during the first backoff (about 20ms)", elapsed)
	}
	if requestCount != 1 {
		t.Errorf("request count = %d, want 1 (no further attempt after cancellation)", requestCount)
	}
}
