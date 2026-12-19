package provider

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"
	"time"
)

// computeConfigWarmPoolRetryInitialBackoff/MaxBackoff/BackoffFactor shape the
// bounded retry for a compute config create or update whose warm pool was just
// created in the same apply. With 5 attempts and backoff 1s, 2s, 4s, 8s the
// wait totals 15 seconds. Package vars so tests can shorten the waits.
var (
	computeConfigWarmPoolRetryInitialBackoff = 1 * time.Second
	computeConfigWarmPoolRetryMaxBackoff     = 8 * time.Second
)

const (
	computeConfigWarmPoolRetryMaxAttempts   = 5
	computeConfigWarmPoolRetryBackoffFactor = 2.0
)

// warmPoolNamesInComputeTemplateRequest returns every warm pool name the
// request references: top-level head and worker nodes plus every
// deployment_configs entry (the primary and each additional_resources entry).
// Head options are walked when present. Names are deduplicated and sorted.
func warmPoolNamesInComputeTemplateRequest(request *computeTemplateRequest) []string {
	if request == nil {
		return nil
	}
	seen := map[string]struct{}{}
	var addNode func(map[string]interface{})
	addNodes := func(nodes []map[string]interface{}) {
		for _, node := range nodes {
			addNode(node)
		}
	}
	addNode = func(node map[string]interface{}) {
		if node == nil {
			return
		}
		if name, ok := node["warm_pool"].(string); ok && name != "" {
			seen[name] = struct{}{}
		}
		switch options := node["head_options"].(type) {
		case []interface{}:
			for _, option := range options {
				if optionMap, ok := option.(map[string]interface{}); ok {
					addNode(optionMap)
				}
			}
		case []map[string]interface{}:
			addNodes(options)
		}
	}

	addNode(request.Config.HeadNodeType)
	addNodes(request.Config.WorkerNodeTypes)
	for _, deployment := range request.Config.DeploymentConfigs {
		addNode(deployment.HeadNodeType)
		addNodes(deployment.WorkerNodeTypes)
	}
	if len(seen) == 0 {
		return nil
	}
	names := make([]string, 0, len(seen))
	for name := range seen {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// warmPoolErrorDetail returns the human-readable text of a 422 response body:
// the backend's error.message/error.detail envelope when present, a flat
// {"detail": "..."} body next, and otherwise the body itself. The HTTP body
// JSON-escapes the quotes around names, so matching happens on this decoded
// text rather than on the raw bytes.
func warmPoolErrorDetail(body string) string {
	if detail, ok := backendErrorDetail(body); ok {
		return detail
	}
	var flat struct {
		Detail json.RawMessage `json:"detail"`
	}
	if json.Unmarshal([]byte(body), &flat) == nil {
		var detail string
		if json.Unmarshal(flat.Detail, &detail) == nil && detail != "" {
			return detail
		}
	}
	return body
}

// isWarmPoolNotVisibleYet reports whether err is the 422 a compute config gets
// when a node group names a warm pool the validation lookup cannot see yet.
// The match requires the error text for a warm pool name this request actually
// sends, with the backend's Go %q quoting: another pool name, another warm-pool
// message (zone, instance type, market, cloud resource, missing id), and any
// other status are returned at once. matched receives the name that matched so
// the retry warning can name it.
func isWarmPoolNotVisibleYet(names []string, matched *string) func(error) bool {
	needles := make([]string, len(names))
	for i, name := range names {
		needles[i] = fmt.Sprintf("names warm pool %q, which does not exist in this cloud", name)
	}
	return func(err error) bool {
		var statusErr *UnexpectedStatusError
		if !errors.As(err, &statusErr) || statusErr.StatusCode != http.StatusUnprocessableEntity {
			return false
		}
		detail := warmPoolErrorDetail(statusErr.Body)
		for i, needle := range needles {
			if strings.Contains(detail, needle) {
				if matched != nil {
					*matched = names[i]
				}
				return true
			}
		}
		return false
	}
}

// postComputeTemplateWithWarmPoolRetry posts a compute template create or
// update request, retrying only the 422 that means a warm pool this request
// references is not visible yet. Every other error, including other 422s,
// returns at once.
func postComputeTemplateWithWarmPoolRetry(ctx context.Context, client *Client, body io.Reader, warmPoolNames []string) (*computeTemplateResponse, error) {
	matchedPool := ""
	lastBody, err := doWriteWithRetry(ctx, client, writeRetryPolicy{
		initialBackoff: computeConfigWarmPoolRetryInitialBackoff,
		maxBackoff:     computeConfigWarmPoolRetryMaxBackoff,
		maxAttempts:    computeConfigWarmPoolRetryMaxAttempts,
		backoffFactor:  computeConfigWarmPoolRetryBackoffFactor,
		retryable:      isWarmPoolNotVisibleYet(warmPoolNames, &matchedPool),
		warnFields: func(error) map[string]any {
			if matchedPool == "" {
				return nil
			}
			return map[string]any{"warm_pool": matchedPool}
		},
		warnMessage: "Warm pool not visible yet for compute config, retrying",
	}, "POST", "/api/v2/compute_templates/", body, http.StatusOK, http.StatusCreated)
	if err != nil {
		return nil, err
	}

	var result computeTemplateResponse
	if err := json.Unmarshal(lastBody, &result); err != nil {
		return nil, fmt.Errorf("failed to parse JSON response: %w", err)
	}
	return &result, nil
}
