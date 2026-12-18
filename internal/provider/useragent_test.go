package provider

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"
)

// uaRecorder collects the User-Agent of every request a handler sees.
type uaRecorder struct {
	mu  sync.Mutex
	uas []string
}

func (r *uaRecorder) add(req *http.Request) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.uas = append(r.uas, req.Header.Get("User-Agent"))
}

func (r *uaRecorder) all() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.uas...)
}

// A client built without Configure (the acceptance tests and sweepers go
// through NewClientWithToken) still sends the header on every request.
func TestClientUserAgent_EveryRequest(t *testing.T) {
	t.Setenv(appendUserAgentEnvVar, "")

	var rec uaRecorder
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec.add(r)
		_, _ = io.WriteString(w, `{}`)
	}))
	defer srv.Close()

	client := NewClientWithToken(srv.URL, "test-token")
	for _, tc := range []struct {
		method string
		body   io.Reader
	}{
		{http.MethodGet, nil},
		{http.MethodPost, strings.NewReader(`{}`)},
	} {
		resp, err := client.DoRequest(context.Background(), tc.method, "/api/v2/userinfo", tc.body)
		if err != nil {
			t.Fatalf("%s: %v", tc.method, err)
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
	}

	uas := rec.all()
	if len(uas) != 2 {
		t.Fatalf("handler saw %d requests, want 2: %v", len(uas), uas)
	}
	// The framework version resolves from build info under go test; an
	// "unknown" here would mean it did not.
	want := regexp.MustCompile(`^terraform-provider-anyscale/dev \(terraform-plugin-framework/\d+\.\d+\.\d+\)$`)
	for _, ua := range uas {
		if !want.MatchString(ua) {
			t.Errorf("User-Agent %q does not match %s", ua, want)
		}
	}
}

// Every retry attempt is a fresh request, so each one must carry the header.
func TestClientUserAgent_Retry(t *testing.T) {
	t.Setenv(appendUserAgentEnvVar, "")

	var rec uaRecorder
	var mu sync.Mutex
	attempts := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec.add(r)
		mu.Lock()
		attempts++
		n := attempts
		mu.Unlock()
		if n == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		_, _ = io.WriteString(w, `{}`)
	}))
	defer srv.Close()

	client := NewClientWithToken(srv.URL, "test-token")
	client.SetRetrySleep(func(context.Context, time.Duration) error { return nil })

	resp, err := client.DoRequest(context.Background(), http.MethodGet, "/api/v2/userinfo", nil)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()

	uas := rec.all()
	if len(uas) != 2 {
		t.Fatalf("handler saw %d attempts, want 2: %v", len(uas), uas)
	}
	for i, ua := range uas {
		if !strings.HasPrefix(ua, userAgentProduct+"/") {
			t.Errorf("attempt %d User-Agent = %q, want the provider prefix", i+1, ua)
		}
	}
}

// The API answers paths without a trailing slash with a 307 to the slash form.
// Go carries the original headers onto the redirected request, so both legs
// must be labelled.
func TestClientUserAgent_Redirect(t *testing.T) {
	t.Setenv(appendUserAgentEnvVar, "")

	var rec uaRecorder
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec.add(r)
		if r.URL.Path == "/api/v2/userinfo" {
			http.Redirect(w, r, "/api/v2/userinfo/", http.StatusTemporaryRedirect)
			return
		}
		_, _ = io.WriteString(w, `{}`)
	}))
	defer srv.Close()

	client := NewClientWithToken(srv.URL, "test-token")
	resp, err := client.DoRequest(context.Background(), http.MethodGet, "/api/v2/userinfo", nil)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()

	uas := rec.all()
	if len(uas) != 2 {
		t.Fatalf("handler saw %d requests, want the redirect and its target: %v", len(uas), uas)
	}
	for i, ua := range uas {
		if !strings.HasPrefix(ua, userAgentProduct+"/") {
			t.Errorf("leg %d User-Agent = %q, want the provider prefix", i+1, ua)
		}
	}
}

func TestBuildUserAgent(t *testing.T) {
	framework := "terraform-plugin-framework/" + frameworkVersion()
	cases := []struct {
		name            string
		providerVersion string
		terraform       string
		appendEnv       string
		want            string
	}{
		{
			name:            "no Terraform Core version",
			providerVersion: "0.49.0",
			want:            "terraform-provider-anyscale/0.49.0 (" + framework + ")",
		},
		{
			name:            "with Terraform Core version",
			providerVersion: "0.49.0",
			terraform:       "1.17.3",
			want:            "terraform-provider-anyscale/0.49.0 (" + framework + "; terraform/1.17.3)",
		},
		{
			name:      "empty provider version",
			terraform: "1.17.3",
			want:      "terraform-provider-anyscale/unknown (" + framework + "; terraform/1.17.3)",
		},
		{
			name:            "append unset",
			providerVersion: "0.49.0",
			terraform:       "1.17.3",
			want:            "terraform-provider-anyscale/0.49.0 (" + framework + "; terraform/1.17.3)",
		},
		{
			name:            "whitespace-only append is ignored",
			providerVersion: "0.49.0",
			terraform:       "1.17.3",
			appendEnv:       " \t ",
			want:            "terraform-provider-anyscale/0.49.0 (" + framework + "; terraform/1.17.3)",
		},
		{
			name:            "append is appended",
			providerVersion: "0.49.0",
			terraform:       "1.17.3",
			appendEnv:       "a b",
			want:            "terraform-provider-anyscale/0.49.0 (" + framework + "; terraform/1.17.3) a b",
		},
		{
			name:            "control characters are mapped to spaces",
			providerVersion: "0.49.0",
			terraform:       "1.17.3",
			appendEnv:       "bad\r\nX-Injected: 1",
			want:            "terraform-provider-anyscale/0.49.0 (" + framework + "; terraform/1.17.3) bad X-Injected: 1",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv(appendUserAgentEnvVar, tc.appendEnv)
			got := buildUserAgent(tc.providerVersion, tc.terraform)
			if got != tc.want {
				t.Errorf("buildUserAgent(%q, %q) = %q, want %q", tc.providerVersion, tc.terraform, got, tc.want)
			}
			if strings.ContainsAny(got, "\r\n") {
				t.Errorf("User-Agent %q contains CR or LF; Go's transport would reject every request", got)
			}
		})
	}
}

// The appended text rides on every request, so it is capped after sanitising.
func TestBuildUserAgent_AppendedTextIsCapped(t *testing.T) {
	t.Setenv(appendUserAgentEnvVar, "")
	generated := buildUserAgent("0.49.0", "1.17.3")

	t.Run("long ASCII value is truncated", func(t *testing.T) {
		t.Setenv(appendUserAgentEnvVar, strings.Repeat("a", 400))
		got := buildUserAgent("0.49.0", "1.17.3")
		want := generated + " " + strings.Repeat("a", maxAppendedUserAgentLen)
		if got != want {
			t.Errorf("User-Agent is %d bytes, want the appended text capped at %d bytes", len(got)-len(generated)-1, maxAppendedUserAgentLen)
		}
	})

	t.Run("the cut does not split a UTF-8 sequence", func(t *testing.T) {
		// 3-byte runes, so 256 is not a rune boundary.
		t.Setenv(appendUserAgentEnvVar, strings.Repeat("€", 100))
		got := buildUserAgent("0.49.0", "1.17.3")
		if !utf8.ValidString(got) {
			t.Errorf("User-Agent is not valid UTF-8: %q", got)
		}
		if max := len(generated) + 1 + maxAppendedUserAgentLen; len(got) > max {
			t.Errorf("User-Agent is %d bytes, want at most %d", len(got), max)
		}
	})
}

// An unsanitised TF_APPEND_USER_AGENT would make Go's transport reject the
// request outright, so this proves the value that reaches the wire is usable.
func TestBuildUserAgent_InjectedControlCharactersStillRequest(t *testing.T) {
	t.Setenv(appendUserAgentEnvVar, "bad\r\nX-Injected: 1")

	var gotUA string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotUA = r.Header.Get("User-Agent")
		_, _ = io.WriteString(w, `{}`)
	}))
	defer srv.Close()

	client := NewClientWithToken(srv.URL, "test-token")
	resp, err := client.DoRequest(context.Background(), http.MethodGet, "/api/v2/userinfo", nil)
	if err != nil {
		t.Fatalf("request failed: %v", err)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()

	if gotUA != client.userAgent {
		t.Errorf("wire User-Agent = %q, want the client's %q", gotUA, client.userAgent)
	}
	if strings.ContainsAny(gotUA, "\r\n") {
		t.Errorf("wire User-Agent %q contains CR or LF", gotUA)
	}
	if !strings.HasSuffix(gotUA, " bad X-Injected: 1") {
		t.Errorf("wire User-Agent = %q, want the injected text flattened into one value", gotUA)
	}
}
