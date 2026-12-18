package acctest

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

// TestMain labels this process's traffic through TF_APPEND_USER_AGENT. These
// tests pin the labelling itself and that it reaches a client built without
// the provider's Configure.

func TestLabelTestTraffic(t *testing.T) {
	cases := []struct {
		name    string
		sweep   bool
		initial string
		want    string
	}{
		{name: "unset becomes acctest", sweep: false, initial: "", want: "acctest"},
		{name: "sweep becomes sweeper", sweep: true, initial: "", want: "sweeper"},
		{name: "the label goes before an existing value", sweep: false, initial: "x", want: "acctest x"},
		{name: "a sweep puts its label first too", sweep: true, initial: "x", want: "sweeper x"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("TF_APPEND_USER_AGENT", tc.initial)
			labelTestTraffic(tc.sweep)
			if got := os.Getenv("TF_APPEND_USER_AGENT"); got != tc.want {
				t.Errorf("TF_APPEND_USER_AGENT = %q, want %q", got, tc.want)
			}
		})
	}
}

// GetTestClient builds a client straight from NewClientWithToken, with no
// Configure, so this proves TestMain's label reaches the acceptance tests and
// sweepers rather than only the in-process provider.
func TestGetTestClientUserAgentLabelled(t *testing.T) {
	isolateCredentialResolutionEnv(t)

	var gotUA string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotUA = r.Header.Get("User-Agent")
		_, _ = io.WriteString(w, `{}`)
	}))
	defer srv.Close()
	t.Setenv("ANYSCALE_CLI_TOKEN", "test-token")
	t.Setenv("ANYSCALE_API_URL", srv.URL)

	client, err := GetTestClient()
	if err != nil {
		t.Fatalf("GetTestClient: %v", err)
	}
	resp, err := client.DoRequest(context.Background(), http.MethodGet, "/api/v2/userinfo", nil)
	if err != nil {
		t.Fatalf("request: %v", err)
	}
	_ = resp.Body.Close()

	if !strings.Contains(gotUA, " acctest") {
		t.Errorf("User-Agent = %q, want TestMain's %q label appended", gotUA, "acctest")
	}
}

// The provider caps the appended text, so the label has to sit before any
// inherited value: a 256-byte inherited value truncated from the end used to
// push the label past the cut and make this traffic anonymous again.
func TestGetTestClientUserAgentLabelled_SurvivesLongInheritedValue(t *testing.T) {
	isolateCredentialResolutionEnv(t)

	var gotUA string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotUA = r.Header.Get("User-Agent")
		_, _ = io.WriteString(w, `{}`)
	}))
	defer srv.Close()
	t.Setenv("ANYSCALE_CLI_TOKEN", "test-token")
	t.Setenv("ANYSCALE_API_URL", srv.URL)
	t.Setenv("TF_APPEND_USER_AGENT", strings.Repeat("x", 256))
	labelTestTraffic(false)

	client, err := GetTestClient()
	if err != nil {
		t.Fatalf("GetTestClient: %v", err)
	}
	resp, err := client.DoRequest(context.Background(), http.MethodGet, "/api/v2/userinfo", nil)
	if err != nil {
		t.Fatalf("request: %v", err)
	}
	_ = resp.Body.Close()

	if !strings.Contains(gotUA, " acctest") {
		t.Errorf("User-Agent = %q, want the acctest label to survive the length cap", gotUA)
	}
}
