package provider

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/hashicorp/terraform-plugin-framework/diag"
)

// What a request URL can carry that must never reach a user: a username, a
// password, and a query value.
const (
	sentinelUser     = "sentinel-transport-user"
	sentinelPassword = "sentinel-transport-password"
	sentinelQuery    = "sentinel-query-token"
)

const sentinelPath = "/api/v2/clouds/?access_token=" + sentinelQuery

// withUserinfo returns raw with sentinel userinfo in front of its host, so a
// request the client makes carries a credential in its URL.
func withUserinfo(t *testing.T, raw string) string {
	t.Helper()
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatalf("parse %q: %v", raw, err)
	}
	u.User = url.UserPassword(sentinelUser, sentinelPassword)
	return u.String()
}

// assertNoURLSecrets fails if text carries any sentinel, or the query key that
// introduced one.
func assertNoURLSecrets(t *testing.T, what, text string) {
	t.Helper()
	for _, secret := range []string{sentinelUser, sentinelPassword, sentinelQuery, "access_token"} {
		if strings.Contains(text, secret) {
			t.Errorf("%s still carries %q: %s", what, secret, text)
		}
	}
}

// assertDiagnosticsHideSecrets runs err through the provider's own diagnostic
// helper and checks the text a user would actually be shown.
func assertDiagnosticsHideSecrets(t *testing.T, err error) {
	t.Helper()
	var diags diag.Diagnostics
	AddAPIError(&diags, "reach the Anyscale API", err)
	if !diags.HasError() {
		t.Fatal("AddAPIError produced no diagnostic")
	}
	for _, d := range diags {
		assertNoURLSecrets(t, "diagnostic summary", d.Summary())
		assertNoURLSecrets(t, "diagnostic detail", d.Detail())
	}
}

// errorURL returns the URL the outermost *url.Error in err's chain carries.
func errorURL(t *testing.T, err error) string {
	t.Helper()
	var urlErr *url.Error
	if !errors.As(err, &urlErr) {
		t.Fatalf("error chain has no *url.Error: %v", err)
	}
	return urlErr.URL
}

// A *url.Error embeds the whole request URL in its message, so a base URL with
// userinfo or a query string used to reach the user through the diagnostic.
func TestDoRequest_TransportErrorHidesURLCredentials(t *testing.T) {
	t.Run("canceled request", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
		t.Cleanup(srv.Close)
		c := NewClientWithToken(withUserinfo(t, srv.URL), "test-token")

		ctx, cancel := context.WithCancel(context.Background())
		cancel()

		_, err := c.DoRequest(ctx, http.MethodPost, sentinelPath, strings.NewReader(`{}`))
		if err == nil {
			t.Fatal("got success, want the canceled request reported")
		}
		if !errors.Is(err, context.Canceled) {
			t.Errorf("errors.Is(err, context.Canceled) = false: %v", err)
		}
		assertNoURLSecrets(t, "error", err.Error())
		assertDiagnosticsHideSecrets(t, err)
		// The host and path stay, so the reader can still tell what failed.
		if want, got := srv.URL+"/api/v2/clouds/", errorURL(t, err); got != want {
			t.Errorf("*url.Error URL = %q, want %q", got, want)
		}
	})

	t.Run("per-attempt timeout", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
			// Outlast the 50ms attempt timeout, then answer a request the client
			// has already abandoned.
			time.Sleep(200 * time.Millisecond)
		}))
		t.Cleanup(srv.Close)
		c := NewClientWithToken(withUserinfo(t, srv.URL), "test-token")
		c.attemptTimeout = 50 * time.Millisecond

		_, err := c.DoRequest(context.Background(), http.MethodPost, sentinelPath, strings.NewReader(`{}`))
		if err == nil {
			t.Fatal("got success, want the timeout reported")
		}
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("errors.Is(err, context.DeadlineExceeded) = false: %v", err)
		}
		assertNoURLSecrets(t, "error", err.Error())
		assertDiagnosticsHideSecrets(t, err)
	})

	t.Run("connection refused", func(t *testing.T) {
		// Reserve a port and release it, so the connect is refused rather than
		// racing a listener that happens to be there.
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatalf("reserve a port: %v", err)
		}
		addr := l.Addr().String()
		if err := l.Close(); err != nil {
			t.Fatalf("release the reserved port: %v", err)
		}
		c := NewClientWithToken(withUserinfo(t, "http://"+addr), "test-token")

		_, err = c.DoRequest(context.Background(), http.MethodPost, sentinelPath, strings.NewReader(`{}`))
		if err == nil {
			t.Fatal("got success, want the refused connection reported")
		}
		if !errors.Is(err, syscall.ECONNREFUSED) {
			t.Errorf("errors.Is(err, syscall.ECONNREFUSED) = false: %v", err)
		}
		assertNoURLSecrets(t, "error", err.Error())
		assertDiagnosticsHideSecrets(t, err)
		if want, got := "http://"+addr+"/api/v2/clouds/", errorURL(t, err); got != want {
			t.Errorf("*url.Error URL = %q, want %q", got, want)
		}
	})
}

// Sanitizing must not change what is retryable: a per-attempt timeout on a GET
// is still retried, and the error that finally comes back is still sanitized
// and still classifiable.
func TestDoRequest_RetryStillWorksWithSanitizedURLError(t *testing.T) {
	t.Run("a timed-out attempt is retried", func(t *testing.T) {
		srv := newRetryTestServer(t, retryStep{status: http.StatusOK, stall: true}, retryStep{status: http.StatusOK})
		var sleeps []time.Duration
		c := newRetryTestClient(withUserinfo(t, srv.URL), &sleeps)

		if _, err := DoRequestAndParse[emptyResult](context.Background(), c, http.MethodGet, sentinelPath, nil); err != nil {
			t.Fatalf("GET after a stalled attempt: got error %v, want success", err)
		}
		if got := srv.attempts.Load(); got != 2 {
			t.Errorf("attempts = %d, want 2 (stalled attempt, then success)", got)
		}
	})

	t.Run("the final retried error is sanitized", func(t *testing.T) {
		srv := newRetryTestServer(t, retryStep{status: http.StatusOK, stall: true})
		var sleeps []time.Duration
		c := newRetryTestClient(withUserinfo(t, srv.URL), &sleeps)

		_, err := DoRequestAndParse[emptyResult](context.Background(), c, http.MethodGet, sentinelPath, nil)
		if err == nil {
			t.Fatal("got success, want the stalled GET reported")
		}
		if got := srv.attempts.Load(); got != maxReadAttempts {
			t.Errorf("attempts = %d, want %d exhausted retries", got, maxReadAttempts)
		}
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("errors.Is(err, context.DeadlineExceeded) = false: %v", err)
		}
		assertNoURLSecrets(t, "error", err.Error())
		assertDiagnosticsHideSecrets(t, err)
		// The retry message still names what was attempted and why.
		if !strings.Contains(err.Error(), "GET /api/v2/clouds/ failed after 3 attempts") {
			t.Errorf("error no longer names the request and attempts: %v", err)
		}
	})
}

func TestSanitizeRequestPath(t *testing.T) {
	for _, tc := range []struct{ name, in, want string }{
		{"query", "/api/v2/clouds/?access_token=abc", "/api/v2/clouds/"},
		{"fragment", "/api/v2/clouds/#section", "/api/v2/clouds/"},
		{"nothing to strip", "/api/v2/clouds/abc", "/api/v2/clouds/abc"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := sanitizeRequestPath(tc.in); got != tc.want {
				t.Errorf("sanitizeRequestPath(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

func TestSanitizeErrorURL(t *testing.T) {
	for _, tc := range []struct {
		name string
		in   string
		want string
	}{
		{"userinfo and query", "https://user:secret@api.example.com/api/v2/clouds/?token=abc", "https://api.example.com/api/v2/clouds/"},
		{"username only", "https://user@api.example.com/api/v2/clouds/", "https://api.example.com/api/v2/clouds/"},
		{"fragment", "https://api.example.com/api/v2/clouds/#secret", "https://api.example.com/api/v2/clouds/"},
		{"empty query", "https://api.example.com/api/v2/clouds/?", "https://api.example.com/api/v2/clouds/"},
		{"port kept", "https://api.example.com:8443/api/v2/clouds/?token=abc", "https://api.example.com:8443/api/v2/clouds/"},
		{"nothing to strip", "https://api.example.com/api/v2/clouds/", "https://api.example.com/api/v2/clouds/"},
		{"unparseable", "https://api.example.com/%zz?token=abc", "<unparseable URL>"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := sanitizeErrorURL(tc.in); got != tc.want {
				t.Errorf("sanitizeErrorURL(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}
