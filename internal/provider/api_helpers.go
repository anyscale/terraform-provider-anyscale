package provider

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"

	"github.com/hashicorp/terraform-plugin-log/tflog"
)

// ErrNotFound is a sentinel DoRequestRaw/DoRequestAndParse wrap into their
// returned error whenever the real HTTP response status is 404 AND
// http.StatusNotFound is NOT in the caller's expectedStatuses (a 404 the
// caller does list as expected/accepted is returned as a normal, non-error
// response instead). Callers that need to tell "genuinely gone" apart from
// any other failure (a transient 500, a network error, a permission loss)
// should check errors.Is(err, ErrNotFound) rather than either (a) listing
// StatusNotFound as an expected/accepted status - that makes a 404 look like
// success, not an error, and (b) inspecting the returned *T for nil/zero-valued
// fields - DoRequestAndParse returns a non-nil *T pointing at a zero-valued
// struct whenever a JSON body simply doesn't match T's shape, which a 404
// error body never does, so that's indistinguishable from "found but empty."
var ErrNotFound = errors.New("resource not found")

// UnexpectedStatusError carries the real numeric HTTP status code
// DoRequestRaw/DoRequestAndParse received when it did not match the caller's
// expectedStatuses, so a caller that needs to classify by status - a retry
// policy, a feature-gate detection - can check StatusCode directly via
// errors.As instead of matching the error text for a status-shaped substring
// like "unexpected status 503". Text matching is unsafe there in a way it
// is not for a fixed detail substring: the status code sits inside a format
// string that ALSO embeds the raw response BODY, so a response whose body
// happens to echo another status - a gateway or proxy relaying upstream
// status text, for instance - would false-positive a text match on the
// wrong code entirely.
//
// Error() deliberately reproduces the exact preexisting "unexpected status
// %d: %s" text so every current text-matching caller keeps working
// unchanged - this type is additive, layered under the existing string
// format via %w, never a replacement for it.
type UnexpectedStatusError struct {
	StatusCode int
	Body       string
	// Attempts is how many attempts DoRequest made before this status (more
	// than 1 only for a retried read). Error() appends it, with a re-run hint,
	// when it is above 1.
	Attempts int
}

func (e *UnexpectedStatusError) Error() string {
	if e.Attempts > 1 {
		return fmt.Sprintf("unexpected status %d: %s (after %d attempts; this is usually a transient Anyscale API problem, re-run the command)", e.StatusCode, e.Body, e.Attempts)
	}
	return fmt.Sprintf("unexpected status %d: %s", e.StatusCode, e.Body)
}

// isHTTPStatus reports whether err is, or wraps, an API response with this
// status code. Classify by this rather than by matching "status NNN" in
// err.Error(): that text also contains the response body, so a body that
// happens to mention another status would match.
func isHTTPStatus(err error, statusCode int) bool {
	var statusErr *UnexpectedStatusError
	return errors.As(err, &statusErr) && statusErr.StatusCode == statusCode
}

// DoRequestAndParse performs an HTTP request, reads and closes the response body,
// checks the status code, and unmarshals the JSON response into the provided type.
// This combines the most common request pattern used throughout the provider.
//
// Example usage:
//
//	project, err := DoRequestAndParse[ProjectResponse](
//	    ctx, r.client, "GET", "/api/v2/projects/"+id, nil, http.StatusOK,
//	)
func DoRequestAndParse[T any](
	ctx context.Context,
	client *Client,
	method, path string,
	body io.Reader,
	expectedStatuses ...int,
) (*T, error) {
	bodyBytes, err := DoRequestRaw(ctx, client, method, path, body, expectedStatuses...)
	if err != nil {
		return nil, err
	}

	var result T
	if err := json.Unmarshal(bodyBytes, &result); err != nil {
		return nil, fmt.Errorf("failed to parse JSON response: %w", err)
	}

	return &result, nil
}

// DoRequestRaw performs an HTTP request, reads and closes the response body,
// and checks the status code. Returns the raw response body bytes.
//
// If expectedStatuses is empty, it defaults to checking for http.StatusOK.
//
// Example usage:
//
//	bodyBytes, err := DoRequestRaw(
//	    ctx, r.client, "DELETE", "/api/v2/projects/"+id, nil, http.StatusNoContent,
//	)
func DoRequestRaw(
	ctx context.Context,
	client *Client,
	method, path string,
	body io.Reader,
	expectedStatuses ...int,
) ([]byte, error) {
	// Default to http.StatusOK if no expected statuses provided
	if len(expectedStatuses) == 0 {
		expectedStatuses = []int{http.StatusOK}
	}

	// Make the request
	httpResp, err := client.DoRequest(ctx, method, path, body)
	if err != nil {
		return nil, fmt.Errorf("API request failed: %w", err)
	}
	defer CloseBody(ctx, httpResp.Body)

	// Read the response body
	bodyBytes, err := io.ReadAll(httpResp.Body)
	if err != nil {
		return nil, fmt.Errorf("failed to read response body: %w", err)
	}

	// Check status code
	if !isStatusExpected(httpResp.StatusCode, expectedStatuses) {
		statusErr := &UnexpectedStatusError{StatusCode: httpResp.StatusCode, Body: string(bodyBytes), Attempts: requestAttempts(httpResp)}
		if httpResp.StatusCode == http.StatusNotFound {
			// Reuse the exact pre-sentinel phrasing ("unexpected status 404: ...")
			// verbatim, not just a bare "404" digit. No production code depends on
			// this text any more - every not-found call site now tests
			// errors.Is(err, ErrNotFound) instead. It survives solely as a
			// test-compatibility anchor for two tests that match the literal
			// phrase: the TestDoRequestRaw subtest in api_helpers_test.go that
			// asserts it, and the ExpectError regexp in
			// acctest/ephemeral_service_credentials_acc_test.go. Reword this and
			// both fail. errors.Is works via %w regardless of the trailing text.
			//
			// Two %w verbs (Go 1.20+): the resulting Error() text is byte-identical
			// to the old single-format-string version, since ErrNotFound formats as
			// "resource not found" and statusErr formats as "unexpected status 404:
			// ...", concatenated by the same ": " - but now BOTH errors.Is(err,
			// ErrNotFound) and errors.As(err, &statusErr) work against one value.
			return nil, fmt.Errorf("%w: %w", ErrNotFound, statusErr)
		}
		return nil, statusErr
	}

	return bodyBytes, nil
}

// CloseBody safely closes a response body with error logging.
// Use this in defer statements to ensure proper cleanup.
//
// Example usage:
//
//	defer CloseBody(ctx, httpResp.Body)
func CloseBody(ctx context.Context, body io.ReadCloser) {
	if body == nil {
		return
	}
	if closeErr := body.Close(); closeErr != nil {
		tflog.Warn(ctx, "Failed to close response body", map[string]any{"error": closeErr.Error()})
	}
}

// isStatusExpected checks if the status code matches any of the expected statuses
func isStatusExpected(statusCode int, expectedStatuses []int) bool {
	return slices.Contains(expectedStatuses, statusCode)
}

// listPage is the paginated envelope shared by the list endpoints: a results
// array and a metadata block carrying next_paging_token. Other metadata fields
// (such as total) are ignored by the parse function.
type listPage[T any] struct {
	Results  []T `json:"results"`
	Metadata struct {
		NextPagingToken *string `json:"next_paging_token"`
	} `json:"metadata"`
}

// parseListPage returns a PaginatedRequest parse function that decodes a body
// shaped like listPage[T]. wrap keeps each call site's error prefix; an empty
// wrap returns the unmarshal error unwrapped.
func parseListPage[T any](wrap string) func(body []byte) ([]T, *string, error) {
	return func(body []byte) ([]T, *string, error) {
		var page listPage[T]
		if err := json.Unmarshal(body, &page); err != nil {
			if wrap == "" {
				return nil, nil, err
			}
			return nil, nil, fmt.Errorf("%s: %w", wrap, err)
		}
		return page.Results, page.Metadata.NextPagingToken, nil
	}
}

// PaginatedRequest handles automatic pagination for list endpoints that use
// the Anyscale API pagination pattern (next_paging_token).
//
// The parseFunc should extract items and the next paging token from the response body.
// Returns all items collected across all pages.
//
// Example usage:
//
//	items, err := PaginatedRequest(ctx, client, "/api/v2/projects/", queryParams,
//	    func(body []byte) ([]ProjectResult, *string, error) {
//	        var resp ProjectsListResponse
//	        if err := json.Unmarshal(body, &resp); err != nil {
//	            return nil, nil, err
//	        }
//	        return resp.Results, resp.Metadata.NextPagingToken, nil
//	    },
//	)
func PaginatedRequest[T any](
	ctx context.Context,
	client *Client,
	basePath string,
	queryParams url.Values,
	parseFunc func(body []byte) (items []T, nextToken *string, err error),
) ([]T, error) {
	return PaginatedRequestWithBody(ctx, client, "GET", basePath, queryParams, nil, parseFunc)
}

// PaginatedRequestWithBody is PaginatedRequest for endpoints that page with a
// request body, such as the POST search endpoints. body, when non-nil, is sent
// unchanged with every page; count and paging_token still travel in the query
// string, because these endpoints read pagination there and ignore it in the
// body. A paging token the API has already returned is an error, not another
// request, so a server that never advances cannot hang the caller.
func PaginatedRequestWithBody[T any](
	ctx context.Context,
	client *Client,
	method string,
	basePath string,
	queryParams url.Values,
	body []byte,
	parseFunc func(body []byte) (items []T, nextToken *string, err error),
) ([]T, error) {
	allItems := []T{}
	nextToken := ""
	seenTokens := map[string]struct{}{}

	for {
		// Build query parameters for this page
		pageParams := url.Values{}
		for k, v := range queryParams {
			pageParams[k] = v
		}
		if nextToken != "" {
			pageParams.Add("paging_token", nextToken)
		}

		// Build the full path with query parameters
		path := basePath
		if len(pageParams) > 0 {
			path = fmt.Sprintf("%s?%s", basePath, pageParams.Encode())
		}

		// Make the request. A reader is consumed by the first request, so the
		// body is wrapped afresh for every page.
		var reqBody io.Reader
		if body != nil {
			reqBody = bytes.NewReader(body)
		}
		bodyBytes, err := DoRequestRaw(ctx, client, method, path, reqBody, http.StatusOK)
		if err != nil {
			return nil, fmt.Errorf("pagination request failed: %w", err)
		}

		// Parse the response
		items, nextTokenPtr, err := parseFunc(bodyBytes)
		if err != nil {
			return nil, fmt.Errorf("failed to parse paginated response: %w", err)
		}

		// Accumulate items
		allItems = append(allItems, items...)

		// Check if there are more pages
		if nextTokenPtr == nil || *nextTokenPtr == "" {
			break
		}
		nextToken = *nextTokenPtr
		if _, seen := seenTokens[nextToken]; seen {
			return nil, fmt.Errorf("pagination response repeated paging token %q", nextToken)
		}
		seenTokens[nextToken] = struct{}{}

		tflog.Debug(ctx, "Fetching next page", map[string]any{
			"items_so_far": len(allItems),
			"next_token":   nextToken,
		})
	}

	tflog.Debug(ctx, "Pagination complete", map[string]any{
		"total_items": len(allItems),
	})

	return allItems, nil
}

// PickMostRecentMatch scans candidates for every one satisfying matches, and returns the ID of
// the most-recently-created match (string comparison of getCreatedAt works because the API's
// created_at is an ISO-8601 timestamp: lexicographic order is chronological order). Warns via
// WarnIfMultipleMatches when more than one candidate satisfies matches. Returns "" if none do.
//
// This is the shared tiebreak for the by-name lookups whose names can repeat (project, compute
// config, container image). Cloud names are unique among non-deleted clouds and do not use it
// (see cloudIDByName). Each previously hand-rolled an
// identical "exact match, pick newest on duplicates, warn" loop, sometimes with the count subtly
// wrong (warning based on total candidates scanned rather than actual match count). Each call site
// still owns its own fetch (paginated GET via PaginatedRequest, or a paginated POST search) and its
// own match predicate, since those legitimately differ per endpoint.
//
// Example usage:
//
//	id := PickMostRecentMatch(ctx, "project", name, results,
//	    func(p ProjectResult) bool { return p.Name == name },
//	    func(p ProjectResult) string { return p.ID },
//	    func(p ProjectResult) string { return p.CreatedAt },
//	)
func PickMostRecentMatch[T any](
	ctx context.Context,
	resourceType string,
	name string,
	candidates []T,
	matches func(T) bool,
	getID func(T) string,
	getCreatedAt func(T) string,
) string {
	var matchedID, latestCreatedAt string
	matchCount := 0

	for _, c := range candidates {
		if !matches(c) {
			continue
		}
		matchCount++
		id, createdAt := getID(c), getCreatedAt(c)
		if matchedID == "" || createdAt > latestCreatedAt {
			matchedID = id
			latestCreatedAt = createdAt
		}
	}

	WarnIfMultipleMatches(ctx, resourceType, name, matchCount, matchedID)

	return matchedID
}

// MarshalRequestBody marshals a request struct to JSON and returns it as an io.Reader.
// This is a convenience helper for preparing request bodies.
//
// Example usage:
//
//	reqBody, err := MarshalRequestBody(createReq)
//	if err != nil {
//	    return err
//	}
//	resp, err := DoRequestAndParse[ProjectResponse](ctx, client, "POST", "/api/v2/projects/", reqBody, http.StatusCreated)
func MarshalRequestBody(v interface{}) (io.Reader, error) {
	jsonBytes, err := marshalRequestJSON(v)
	if err != nil {
		return nil, err
	}
	return bytes.NewReader(jsonBytes), nil
}

// marshalRequestJSON is MarshalRequestBody for a caller that also needs the
// bytes, e.g. to debug-log the request it sends without marshaling twice.
func marshalRequestJSON(v interface{}) ([]byte, error) {
	jsonBytes, err := json.Marshal(v)
	if err != nil {
		return nil, fmt.Errorf("failed to marshal request body: %w", err)
	}
	return jsonBytes, nil
}
