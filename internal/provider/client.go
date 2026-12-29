package provider

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math/rand/v2"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/hashicorp/terraform-plugin-log/tflog"
)

// Client represents the Anyscale API client
type Client struct {
	BaseURL    string
	Token      string
	HTTPClient *http.Client

	// userAgent is sent on every control-plane request, alongside the
	// X-Anyscale-Client header doAttempt sets. NewClientWithToken defaults it;
	// Configure overwrites it with the Terraform Core version it is told. It
	// lives here rather than on HTTPClient as a RoundTripper because the same
	// HTTPClient also PUTs to presigned bucket URLs, which must keep their
	// minimal header set.
	userAgent string

	// attemptTimeout overrides defaultRequestTimeout per attempt; 0 means
	// defaultRequestTimeout. sleep overrides the backoff wait; nil means a
	// timer that returns early with ctx.Err() if ctx is done. Both exist so
	// retry tests run in milliseconds.
	attemptTimeout time.Duration
	sleep          func(ctx context.Context, d time.Duration) error

	// azureControlPlaneHost is the API host when it is an Azure control plane, else "".
	// Set by the provider's Configure; RBAC resources and data sources refuse to run
	// against it (see azure_control_plane.go).
	azureControlPlaneHost string
}

// clientHeader identifies the client type on every control-plane request. The
// API also reads X-Anyscale-Client-Version, but only as the Anyscale CLI
// version (the cloud routers use it for CLI-version support gates), so this
// provider must never send it.
const (
	clientHeader      = "X-Anyscale-Client"
	clientHeaderValue = "Terraform"
)

// defaultRequestTimeout bounds an API call when the caller's context carries
// no deadline of its own. Long-running calls (e.g. add_resource, which
// legitimately runs for minutes while real cloud infra is registered) set
// their own longer deadline on ctx before calling DoRequest, which then
// leaves it untouched instead of overriding it with this default.
const defaultRequestTimeout = 60 * time.Second

// Read retry budget: DoRequest makes at most maxReadAttempts attempts of a
// GET or HEAD, waiting retryBaseBackoff, then twice that (each +/-20%
// jitter), before the next one. A Retry-After header on 429/503 replaces the
// computed wait. No wait exceeds maxRetryBackoff.
const (
	maxReadAttempts  = 3
	retryBaseBackoff = 1 * time.Second
	maxRetryBackoff  = 8 * time.Second
)

// addResourceRequestTimeout is the deadline for the add_resource call
// (POST/PUT .../add_resource), which registers real cloud infrastructure
// server-side and legitimately takes longer than defaultRequestTimeout.
const addResourceRequestTimeout = 15 * time.Minute

// Credentials represents the structure of ~/.anyscale/credentials.json
type Credentials struct {
	Token    string `json:"token"`
	CLIToken string `json:"cli_token"`
}

// NewClient creates a new Anyscale API client for baseURL with the resolved
// token. It trusts baseURL as the host: a caller that does not already know the
// host should resolve credentials instead (ResolveCredentials), so a profile's
// token travels to the profile's host and nowhere else.
func NewClient(baseURL string) (*Client, error) {
	token, err := GetAuthToken()
	if err != nil {
		return nil, fmt.Errorf("failed to get authentication token: %w", err)
	}
	return NewClientWithToken(baseURL, token), nil
}

// NewClientWithToken creates a new Anyscale API client with explicit token
func NewClientWithToken(baseURL, token string) *Client {
	return &Client{
		// A trailing slash would turn every request into //api/v2/...
		BaseURL: strings.TrimRight(baseURL, "/"),
		Token:   token,
		// No blanket Timeout here: it would cap every request (including
		// long-running ones like add_resource) regardless of context, which
		// is exactly the bug this shape previously had. DoRequest applies
		// defaultRequestTimeout via context instead, which callers can override.
		HTTPClient: &http.Client{CheckRedirect: checkRedirect},
		// No Terraform Core version here: callers that are not Configure (the
		// acceptance tests, the sweepers) have none. Configure adds it.
		userAgent: buildUserAgent(Version, ""),
	}
}

// Credential sources reported by resolveCredentials, for diagnostics and logs.
const (
	tokenSourceEnv           = "ANYSCALE_CLI_TOKEN environment variable"
	tokenSourceFile          = "credentials file"
	tokenSourceConfiguration = "provider configuration"
)

// realCredentialsOptInEnv lets a Go test binary opt in to reading local
// credential files (~/.anyscale/credentials.json and profile token files).
// Explicit credentials — the provider's `token`, ANYSCALE_CLI_TOKEN, and a
// built-in environment profile's ANYSCALE_TOKEN__<NAME> — never need it. See
// localCredentialFilesAllowed.
const realCredentialsOptInEnv = "ANYSCALE_TEST_REAL_CREDENTIALS"

// errCredentialsFileNotFound means there is no credentials file at all, as
// opposed to one that exists but cannot be used. Configure reports the two
// differently: "nothing supplied" versus "supplied but broken".
var errCredentialsFileNotFound = errors.New("credentials file not found")

// errLocalCredentialsRefused marks the test-binary refusal of local credential
// files (see localCredentialFilesAllowed), so Configure reports it as its own
// problem rather than as a broken credentials file.
var errLocalCredentialsRefused = errors.New("local Anyscale credentials are refused in a Go test binary")

// credentialsFilePath is where the Anyscale CLI (`anyscale login`) stores credentials.
func credentialsFilePath() (string, error) {
	homeDir, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("failed to get user home directory: %w", err)
	}
	return filepath.Join(homeDir, ".anyscale", "credentials.json"), nil
}

// localCredentialFilesAllowed reports whether credential resolution may read
// local credential files (~/.anyscale/credentials.json and profile token
// files). In a Go test binary (testing.Testing()), those files are refused
// unless ANYSCALE_TEST_REAL_CREDENTIALS=1 opts in; otherwise an ad-hoc
// `TF_ACC=1 go test ./internal/acctest` run silently picks up a developer's
// logged-in ~/.anyscale/credentials.json and runs real-API tests against
// their organization.
//
// make testacc fails closed the same way: resolve_acctest_token in the
// Makefile reads the token from the macOS Keychain and refuses to fall back
// to ~/.anyscale/credentials.json, but that guard covers only the make
// targets. This one covers every Go test binary. CI, make testacc and the
// scenario targets are unaffected: CI and make testacc pass
// ANYSCALE_CLI_TOKEN explicitly, and scenario targets run the built provider
// binary, where testing.Testing() is false.
func localCredentialFilesAllowed() bool {
	if !testing.Testing() {
		return true
	}
	return os.Getenv(realCredentialsOptInEnv) == "1"
}

// credentialResolution is one resolved set of credentials: the token, the API
// URL, and where each came from. They travel together because a profile
// supplies the host its token belongs to, and pairing that token with any other
// host is the failure profiles exist to prevent.
type credentialResolution struct {
	Token        string
	TokenSource  string
	APIURL       string
	APIURLSource string
}

// tokenProfileConflictError reports the `token` argument set together with an
// explicit profile: that names two identities, so the caller must choose one.
type tokenProfileConflictError struct {
	sources []string
}

func (e *tokenProfileConflictError) Error() string {
	return "The `token` argument is set, and so is " + strings.Join(e.sources, " and ") +
		". The provider takes its token from `token` or from a profile, not both: remove one of them."
}

// profileResolutionError reports a profile that could not be used. explicit
// says whether `profile` or ANYSCALE_PROFILE selected it, which decides whether
// the diagnostic belongs on `profile` or on `token`.
type profileResolutionError struct {
	explicit bool
	err      error
}

func (e *profileResolutionError) Error() string { return e.err.Error() }
func (e *profileResolutionError) Unwrap() error { return e.err }

// resolveCredentials is the one credential resolution: the provider's Configure
// and the acceptance-test helpers both use it, so a test authenticates exactly
// as the provider does (CLAUDE.md, Authentication). The arguments are the
// provider block's values. An empty argument counts as unset, as does an empty
// environment variable, so a module that passes an empty variable through falls
// back to the other sources.
//
// A token comes from `token`, a profile, ANYSCALE_CLI_TOKEN or the credentials
// file, and a profile also supplies the API host, which must agree with any
// host setting. Every failure is an error rather than a fallback, so no caller
// authenticates as an identity it did not ask for.
func resolveCredentials(ctx context.Context, configuredToken, configuredProfile, configuredAPIURL string) (*credentialResolution, error) {
	apiURL, apiURLSource := resolveAPIURL(configuredAPIURL)
	explicitProfile := configuredProfile != "" || os.Getenv(profileEnvVar) != ""

	if configuredToken != "" {
		// A profile would name a second identity, so this is an error rather
		// than a silent precedence rule.
		if sources := explicitProfileSources(configuredProfile); len(sources) > 0 {
			return nil, &tokenProfileConflictError{sources: sources}
		}
		return &credentialResolution{
			Token:        configuredToken,
			TokenSource:  tokenSourceConfiguration,
			APIURL:       apiURL,
			APIURLSource: apiURLSource,
		}, nil
	}

	selection, err := resolveProfile(ctx, configuredProfile, "the `profile` argument")
	if err != nil {
		return nil, &profileResolutionError{explicit: explicitProfile, err: err}
	}
	if selection == nil {
		token, tokenSource, err := resolveLegacyAuthToken(ctx)
		if err != nil {
			return nil, err
		}
		return &credentialResolution{
			Token:        token,
			TokenSource:  tokenSource,
			APIURL:       apiURL,
			APIURLSource: apiURLSource,
		}, nil
	}

	apiURL, apiURLSource, err = profileAPIURL(selection, apiURL, apiURLSource)
	if err != nil {
		// A profile supplied the host, so a disagreement is reported on `profile`.
		return nil, &profileResolutionError{explicit: true, err: err}
	}
	return &credentialResolution{
		Token:        selection.Token,
		TokenSource:  selection.TokenSource,
		APIURL:       apiURL,
		APIURLSource: apiURLSource,
	}, nil
}

// ResolveCredentials returns the token and API URL the acceptance tests
// authenticate with. A test has no provider block, so this resolves exactly as
// a provider configuration with no `token`, `profile` or `api_url` would,
// including the conflict errors: a profile's token never reaches a host the
// profile does not name.
func ResolveCredentials(ctx context.Context) (token, apiURL string, err error) {
	resolution, err := resolveCredentials(ctx, "", "", "")
	if err != nil {
		return "", "", err
	}
	return resolution.Token, resolution.APIURL, nil
}

// GetAuthToken retrieves the authentication token from a profile,
// ANYSCALE_CLI_TOKEN or ~/.anyscale/credentials.json.
func GetAuthToken() (string, error) {
	token, _, err := resolveAuthToken(context.Background())
	return token, err
}

// resolveAuthToken is GetAuthToken plus the source the token came from, for
// callers that need only the token. The host is resolved too, so a profile
// whose host disagrees with a host setting fails here instead of in whoever
// pairs the token with a host. A missing credentials file wraps
// errCredentialsFileNotFound; any other error means a source was found but
// could not be used.
func resolveAuthToken(ctx context.Context) (token, source string, err error) {
	resolution, err := resolveCredentials(ctx, "", "", "")
	if err != nil {
		return "", "", err
	}
	return resolution.Token, resolution.TokenSource, nil
}

// resolveLegacyAuthToken resolves the token sources that predate profiles:
// ANYSCALE_CLI_TOKEN, then ~/.anyscale/credentials.json.
func resolveLegacyAuthToken(ctx context.Context) (token, source string, err error) {
	// First, try to get token from environment variable
	if token := os.Getenv("ANYSCALE_CLI_TOKEN"); token != "" {
		return token, tokenSourceEnv, nil
	}

	// If not found, try to read from ~/.anyscale/credentials.json
	credentialsPath, err := credentialsFilePath()
	if err != nil {
		return "", "", err
	}
	if !localCredentialFilesAllowed() {
		return "", "", fmt.Errorf("%w: refusing to read %s; set %s=1 to opt in, or run the acceptance suite through `make testacc` (which supplies its token explicitly)", errLocalCredentialsRefused, credentialsPath, realCredentialsOptInEnv)
	}

	file, err := os.Open(credentialsPath)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return "", "", fmt.Errorf("no ANYSCALE_CLI_TOKEN environment variable set and failed to read %s: %w", credentialsPath, errors.Join(errCredentialsFileNotFound, err))
		}
		return "", "", fmt.Errorf("no ANYSCALE_CLI_TOKEN environment variable set and failed to read %s: %w", credentialsPath, err)
	}
	defer func() {
		if closeErr := file.Close(); closeErr != nil {
			// Log the error but don't override the primary error
			tflog.Warn(ctx, "failed to close credentials file", map[string]any{"error": closeErr.Error()})
		}
	}()

	data, err := io.ReadAll(file)
	if err != nil {
		return "", "", fmt.Errorf("failed to read credentials file: %w", err)
	}

	var creds Credentials
	if err := json.Unmarshal(data, &creds); err != nil {
		// No parser detail: encoding/json quotes a character from the file, and
		// this file holds a token. The same rule as the profile token files.
		return "", "", fmt.Errorf("the file is not valid JSON")
	}

	// Try cli_token first, then fall back to token
	token = creds.CLIToken
	if token == "" {
		token = creds.Token
	}

	if token == "" {
		return "", "", fmt.Errorf("token field is empty in credentials file")
	}

	return token, tokenSourceFile, nil
}

// DoRequest performs an authenticated HTTP request to the Anyscale API.
// The context is used for cancellation and timeouts: if ctx has no deadline
// of its own, each attempt gets defaultRequestTimeout; if it already has one
// (set by a caller that knows a particular call runs long), every attempt
// shares that deadline.
//
// GET and HEAD requests without a body are retried, up to maxReadAttempts in
// total, on transport timeouts and connection errors and on HTTP 429, 502,
// 503 and 504. Writes are never retried here: they are not idempotent, and
// the resources that need a write retry run their own. A non-2xx status is
// still returned as a response, not an error, once retries are exhausted; the
// attempt count rides on that response's request context (see
// requestAttempts). Retrying stops early when the caller's context is done
// or its deadline is too close for the next wait.
func (c *Client) DoRequest(ctx context.Context, method, path string, body io.Reader) (*http.Response, error) {
	maxAttempts := 1
	if body == nil && (method == http.MethodGet || method == http.MethodHead) {
		maxAttempts = maxReadAttempts
	}

	for attempt := 1; ; attempt++ {
		resp, err := c.doAttempt(ctx, method, path, body, attempt)
		reason := retryReason(ctx, resp, err)
		if reason == "" || attempt == maxAttempts {
			return finalAttempt(method, path, attempt, resp, err)
		}
		wait := retryWait(resp, attempt)
		if deadline, ok := ctx.Deadline(); ok && time.Until(deadline) < wait {
			return finalAttempt(method, path, attempt, resp, err)
		}

		if resp != nil {
			_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
			_ = resp.Body.Close()
		}
		tflog.Warn(ctx, "Retrying Anyscale API read request", map[string]any{
			"method":  method,
			"path":    sanitizeRequestPath(path),
			"attempt": attempt,
			"reason":  reason,
			"wait":    wait.String(),
		})
		sleep := c.sleep
		if sleep == nil {
			sleep = sleepCtx
		}
		if err := sleep(ctx, wait); err != nil {
			return nil, fmt.Errorf("%s %s: stopped retrying after %d attempts: %w", method, sanitizeRequestPath(path), attempt, err)
		}
	}
}

// SetRetrySleep replaces the wait between read retries; nil restores the
// default timer. Tests in other packages use it to skip real backoff.
func (c *Client) SetRetrySleep(sleep func(ctx context.Context, d time.Duration) error) {
	c.sleep = sleep
}

// finalAttempt returns the last attempt's outcome. A transport error after a
// retry says how many attempts were made; a status response is returned as is.
func finalAttempt(method, path string, attempt int, resp *http.Response, err error) (*http.Response, error) {
	if err != nil && attempt > 1 {
		return nil, fmt.Errorf("%s %s failed after %d attempts (last error: %w). This is usually a transient Anyscale API or network problem; re-run the command", method, sanitizeRequestPath(path), attempt, err)
	}
	return resp, err
}

// doAttempt sends one request. When ctx has no deadline the attempt gets its
// own timeout, released when the response body is closed.
func (c *Client) doAttempt(ctx context.Context, method, path string, body io.Reader, attempt int) (*http.Response, error) {
	requestURL := c.BaseURL + path

	var cancel context.CancelFunc
	if _, hasDeadline := ctx.Deadline(); !hasDeadline {
		timeout := c.attemptTimeout
		if timeout == 0 {
			timeout = defaultRequestTimeout
		}
		ctx, cancel = context.WithTimeout(ctx, timeout)
	}
	ctx = context.WithValue(ctx, attemptsKey{}, attempt)

	// Use NewRequestWithContext to support context cancellation
	req, err := http.NewRequestWithContext(ctx, method, requestURL, body)
	if err != nil {
		if cancel != nil {
			cancel()
		}
		return nil, fmt.Errorf("failed to create request: %w", sanitizeTransportError(err))
	}

	// Add authentication header
	req.Header.Set("Authorization", "Bearer "+c.Token)
	req.Header.Set("Content-Type", "application/json")
	// The client headers are set per request rather than on HTTPClient's
	// transport because the same client also PUTs to presigned bucket URLs,
	// which must not carry them.
	req.Header.Set(clientHeader, clientHeaderValue)
	if c.userAgent != "" {
		req.Header.Set("User-Agent", c.userAgent)
	}

	resp, err := c.HTTPClient.Do(req)
	if err != nil {
		if cancel != nil {
			cancel()
		}
		return nil, fmt.Errorf("failed to execute request: %w", sanitizeTransportError(err))
	}

	// Tie the timeout's cancel to the body close, not this function's return:
	// callers read resp.Body after DoRequest returns, and canceling any
	// earlier would abort that read.
	if cancel != nil {
		resp.Body = &cancelOnCloseBody{ReadCloser: resp.Body, cancel: cancel}
	}

	return resp, nil
}

// sanitizeTransportError replaces the URL inside a *url.Error with a form that
// cannot carry a credential. A *url.Error embeds the whole request URL in its
// message, so a base URL with userinfo or a query string would otherwise reach
// the user's Terraform output with the error.
//
// The error is rebuilt rather than flattened to a string, so errors.Is and
// errors.As still reach the same cause (context.Canceled, a net.Error, ...) and
// retryReason classifies the failure exactly as it would have otherwise.
func sanitizeTransportError(err error) error {
	urlErr, ok := err.(*url.Error)
	if !ok {
		return err
	}
	sanitized := *urlErr
	sanitized.URL = sanitizeErrorURL(urlErr.URL)
	sanitized.Err = sanitizeTransportError(urlErr.Err)
	return &sanitized
}

// sanitizeRequestPath drops a request path's query and fragment, which callers
// build from values (a filter, a pagination token) that must not reach the user
// through a retry message, and redacts an invitation id in the path.
func sanitizeRequestPath(path string) string {
	if i := strings.IndexAny(path, "?#"); i >= 0 {
		path = path[:i]
	}
	return redactInvitationPath(path)
}

// sanitizeErrorURL keeps a request URL's scheme, host and path, and drops the
// userinfo, query and fragment, each of which can hold a credential. A URL that
// cannot be parsed is replaced rather than echoed, for the same reason. An
// invitation id in the path is redacted.
func sanitizeErrorURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return "<unparseable URL>"
	}
	u.User = nil
	u.Opaque = ""
	u.RawQuery = ""
	u.ForceQuery = false
	u.Fragment = ""
	u.RawFragment = ""
	rawPath := u.RawPath
	if rawPath == "" {
		rawPath = u.EscapedPath()
	}
	redactedPath := redactInvitationPath(u.Path)
	redactedRaw := redactInvitationPath(rawPath)
	if redactedPath != u.Path || redactedRaw != rawPath {
		u.Path = redactedPath
		u.RawPath = redactedRaw
	}
	return u.String()
}

// attemptsKey carries the attempt number on each request's context, so
// DoRequestRaw can report how many attempts a final status took.
type attemptsKey struct{}

// requestAttempts returns the attempt number DoRequest recorded on resp's
// request, or 1 if there is none.
func requestAttempts(resp *http.Response) int {
	if resp == nil || resp.Request == nil {
		return 1
	}
	if n, ok := resp.Request.Context().Value(attemptsKey{}).(int); ok {
		return n
	}
	return 1
}

// retryReason returns why a read attempt is worth retrying, or "" if it is
// not. The caller's own cancellation or deadline is never retried.
func retryReason(ctx context.Context, resp *http.Response, err error) string {
	if ctx.Err() != nil {
		return ""
	}
	if err != nil {
		var netErr net.Error
		switch {
		case errors.Is(err, context.DeadlineExceeded):
			return "attempt timed out"
		case errors.As(err, &netErr) && netErr.Timeout():
			return "network timeout"
		case errors.Is(err, syscall.ECONNRESET):
			return "connection reset"
		case errors.Is(err, syscall.ECONNREFUSED):
			return "connection refused"
		case errors.Is(err, io.ErrUnexpectedEOF):
			return "unexpected EOF"
		}
		return ""
	}
	switch resp.StatusCode {
	case http.StatusTooManyRequests, http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
		return "HTTP " + strconv.Itoa(resp.StatusCode)
	}
	return ""
}

// retryWait is the wait before the attempt after this one: a Retry-After in
// seconds on 429/503, else retryBaseBackoff doubled per attempt with +/-20%
// jitter. Either is capped at maxRetryBackoff.
func retryWait(resp *http.Response, attempt int) time.Duration {
	if resp != nil && (resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode == http.StatusServiceUnavailable) {
		if secs, err := strconv.Atoi(strings.TrimSpace(resp.Header.Get("Retry-After"))); err == nil && secs >= 0 {
			return min(time.Duration(secs)*time.Second, maxRetryBackoff)
		}
	}
	backoff := retryBaseBackoff << (attempt - 1)
	jitter := 0.8 + 0.4*rand.Float64()
	return min(time.Duration(float64(backoff)*jitter), maxRetryBackoff)
}

// sleepCtx waits d, returning ctx.Err() early if ctx is done first.
func sleepCtx(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// cancelOnCloseBody releases a DoRequest-created context timeout when the
// response body is closed, rather than when DoRequest itself returns.
type cancelOnCloseBody struct {
	io.ReadCloser
	cancel context.CancelFunc
}

func (b *cancelOnCloseBody) Close() error {
	err := b.ReadCloser.Close()
	b.cancel()
	return err
}
