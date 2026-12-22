package provider

import (
	"context"
	"fmt"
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

// requestRecord is the client-identification headers one request carried.
type requestRecord struct {
	userAgent     string
	clientHeader  string
	clientVersion []string
}

// uaRecorder collects the client-identification headers of every request a
// handler sees.
type uaRecorder struct {
	mu   sync.Mutex
	recs []requestRecord
}

func (r *uaRecorder) add(req *http.Request) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.recs = append(r.recs, requestRecord{
		userAgent:     req.Header.Get("User-Agent"),
		clientHeader:  req.Header.Get("X-Anyscale-Client"),
		clientVersion: req.Header.Values("X-Anyscale-Client-Version"),
	})
}

func (r *uaRecorder) all() []requestRecord {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]requestRecord(nil), r.recs...)
}

// assertClientHeaders checks the headers every control-plane request carries.
// X-Anyscale-Client-Version must never be sent: the cloud routers read it as
// the Anyscale CLI version.
func assertClientHeaders(t *testing.T, label string, rec requestRecord) {
	t.Helper()
	if rec.clientHeader != clientHeaderValue {
		t.Errorf("%s: X-Anyscale-Client = %q, want %q", label, rec.clientHeader, clientHeaderValue)
	}
	if len(rec.clientVersion) != 0 {
		t.Errorf("%s: sent X-Anyscale-Client-Version %q; the cloud routers read it as the Anyscale CLI version", label, rec.clientVersion)
	}
}

// A client built without Configure (the acceptance tests and sweepers go
// through NewClientWithToken) still sends the headers on every request.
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

	recs := rec.all()
	if len(recs) != 2 {
		t.Fatalf("handler saw %d requests, want 2: %v", len(recs), recs)
	}
	// The framework version resolves from build info under go test; an
	// "unknown" here would mean it did not. There is no Core version lead: this
	// client was built without Configure.
	want := regexp.MustCompile(`^terraform-provider-anyscale/dev \(terraform-plugin-framework/\d+\.\d+\.\d+\)$`)
	for i, r := range recs {
		label := []string{"GET", "POST"}[i]
		if !want.MatchString(r.userAgent) {
			t.Errorf("%s: User-Agent %q does not match %s", label, r.userAgent, want)
		}
		assertClientHeaders(t, label, r)
	}
}

// Every retry attempt is a fresh request, so each one must carry the headers
// and the Core version lead.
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
	client.userAgent = buildUserAgent(Version, "1.17.3")
	client.SetRetrySleep(func(context.Context, time.Duration) error { return nil })

	resp, err := client.DoRequest(context.Background(), http.MethodGet, "/api/v2/userinfo", nil)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()

	recs := rec.all()
	if len(recs) != 2 {
		t.Fatalf("handler saw %d attempts, want 2: %v", len(recs), recs)
	}
	want := regexp.MustCompile(`^Terraform/1\.17\.3 terraform-provider-anyscale/dev \(terraform-plugin-framework/\d+\.\d+\.\d+; terraform/1\.17\.3\)$`)
	for i, r := range recs {
		label := fmt.Sprintf("attempt %d", i+1)
		if !want.MatchString(r.userAgent) {
			t.Errorf("%s: User-Agent = %q, want match %s", label, r.userAgent, want)
		}
		assertClientHeaders(t, label, r)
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
	client.userAgent = buildUserAgent(Version, "1.17.3")
	resp, err := client.DoRequest(context.Background(), http.MethodGet, "/api/v2/userinfo", nil)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()

	recs := rec.all()
	if len(recs) != 2 {
		t.Fatalf("handler saw %d requests, want the redirect and its target: %v", len(recs), recs)
	}
	want := regexp.MustCompile(`^Terraform/1\.17\.3 terraform-provider-anyscale/dev \(terraform-plugin-framework/\d+\.\d+\.\d+; terraform/1\.17\.3\)$`)
	for i, r := range recs {
		label := fmt.Sprintf("leg %d", i+1)
		if !want.MatchString(r.userAgent) {
			t.Errorf("%s: User-Agent = %q, want match %s", label, r.userAgent, want)
		}
		assertClientHeaders(t, label, r)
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
			want:            "Terraform/1.17.3 terraform-provider-anyscale/0.49.0 (" + framework + "; terraform/1.17.3)",
		},
		{
			name:      "empty provider version",
			terraform: "1.17.3",
			want:      "Terraform/1.17.3 terraform-provider-anyscale/unknown (" + framework + "; terraform/1.17.3)",
		},
		{
			name:            "append unset",
			providerVersion: "0.49.0",
			terraform:       "1.17.3",
			want:            "Terraform/1.17.3 terraform-provider-anyscale/0.49.0 (" + framework + "; terraform/1.17.3)",
		},
		{
			name:            "whitespace-only append is ignored",
			providerVersion: "0.49.0",
			terraform:       "1.17.3",
			appendEnv:       " \t ",
			want:            "Terraform/1.17.3 terraform-provider-anyscale/0.49.0 (" + framework + "; terraform/1.17.3)",
		},
		{
			name:            "append is appended",
			providerVersion: "0.49.0",
			terraform:       "1.17.3",
			appendEnv:       "a b",
			want:            "Terraform/1.17.3 terraform-provider-anyscale/0.49.0 (" + framework + "; terraform/1.17.3) a b",
		},
		{
			name:            "append without Terraform Core version is appended",
			providerVersion: "0.49.0",
			appendEnv:       "a b",
			want:            "terraform-provider-anyscale/0.49.0 (" + framework + ") a b",
		},
		{
			name:            "control characters are mapped to spaces",
			providerVersion: "0.49.0",
			terraform:       "1.17.3",
			appendEnv:       "bad\r\nX-Injected: 1",
			want:            "Terraform/1.17.3 terraform-provider-anyscale/0.49.0 (" + framework + "; terraform/1.17.3) bad X-Injected: 1",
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
