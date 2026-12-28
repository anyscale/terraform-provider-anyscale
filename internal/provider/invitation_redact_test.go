package provider

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-log/tflog"
	"github.com/hashicorp/terraform-plugin-log/tfsdklog"
)

// captureInvitationLogs runs write with a provider root logger whose output
// goes to a temporary file, and returns what was logged.
func captureInvitationLogs(t *testing.T, write func(ctx context.Context)) string {
	t.Helper()
	logPath := filepath.Join(t.TempDir(), "provider.log")
	t.Setenv("TF_LOG", "TRACE")
	t.Setenv("TF_LOG_PATH", logPath)
	ctx := tfsdklog.ContextWithTestLogging(context.Background(), t.Name())
	ctx = tfsdklog.NewRootProviderLogger(ctx)
	write(ctx)
	data, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatalf("reading captured log: %v", err)
	}
	return string(data)
}

func TestMaskInvitationLogsMasksKeysWithoutPrefix(t *testing.T) {
	const (
		invitationID         = "opaque_invitation_without_prefix"
		previousInvitationID = "opaque_previous_without_prefix"
	)
	logged := captureInvitationLogs(t, func(ctx context.Context) {
		ctx = maskInvitationLogs(ctx)
		tflog.Info(ctx, "invitation operation", map[string]any{
			"invitation_id":          invitationID,
			"previous_invitation_id": previousInvitationID,
			"email_domain":           "@example.com",
		})
	})
	for _, id := range []string{invitationID, previousInvitationID} {
		if strings.Contains(logged, id) {
			t.Errorf("log still contains %q:\n%s", id, logged)
		}
	}
	for _, want := range []string{"invitation operation", "@example.com", "***"} {
		if !strings.Contains(logged, want) {
			t.Errorf("log is missing %q:\n%s", want, logged)
		}
	}
}

func TestMaskInvitationLogsMasksPatternInMessageAndOtherFields(t *testing.T) {
	const (
		messageID = "orginv_MessageId0123456789abcdefghij"
		fieldID   = "orginv_FieldId0123456789abcdefghijklmn"
	)
	logged := captureInvitationLogs(t, func(ctx context.Context) {
		ctx = maskInvitationLogs(ctx)
		tflog.Info(ctx, "lookup failed for "+messageID, map[string]any{
			"unrelated_key": fieldID,
			"mixed_value":   "prefix " + fieldID + " suffix",
		})
	})
	for _, id := range []string{messageID, fieldID} {
		if strings.Contains(logged, id) {
			t.Errorf("log still contains %q:\n%s", id, logged)
		}
	}
	for _, want := range []string{"lookup failed for ***", "prefix *** suffix"} {
		if !strings.Contains(logged, want) {
			t.Errorf("log is missing %q:\n%s", want, logged)
		}
	}
}

func TestDoRequestRawRedactsInvitationIDInErrorBody(t *testing.T) {
	const (
		prefixedID    = "orginv_AbCdEf0123456789abcdefghij"
		unprefixedID  = "opaque_invitation_id_42"
		bodyOnlyID    = "orginv_BodyOnly0123456789abcdefghij"
		unrelatedText = "No invitation found with id: "
	)
	cases := []struct {
		name      string
		path      string
		body      string
		secret    string
		alsoCheck string
	}{
		{
			name:      "id without prefix in path and body",
			path:      "/api/v2/organization_invitations/" + unprefixedID,
			body:      fmt.Sprintf(`{"error":{"detail":"%s%s"}}`, unrelatedText, unprefixedID),
			secret:    unprefixedID,
			alsoCheck: redactedInvitationValue,
		},
		{
			name:      "prefixed id in path and body",
			path:      "/api/v2/organization_invitations/" + prefixedID,
			body:      fmt.Sprintf(`{"error":{"detail":"%s%s"}}`, unrelatedText, prefixedID),
			secret:    prefixedID,
			alsoCheck: redactedInvitationValue,
		},
		{
			name:      "prefixed id only in body",
			path:      "/api/v2/organization_invitations/",
			body:      fmt.Sprintf(`{"error":{"detail":"%s%s"}}`, unrelatedText, bodyOnlyID),
			secret:    bodyOnlyID,
			alsoCheck: redactedInvitationValue,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusServiceUnavailable)
				_, _ = fmt.Fprint(w, tc.body)
			}))
			t.Cleanup(server.Close)
			client := NewClientWithToken(server.URL, "test-token")
			client.SetRetrySleep(func(context.Context, time.Duration) error { return nil })

			_, err := DoRequestRaw(context.Background(), client, http.MethodGet, tc.path, nil, http.StatusOK)
			if err == nil {
				t.Fatal("got success, want the 503 as an error")
			}
			text := err.Error()
			if strings.Contains(text, tc.secret) {
				t.Errorf("error still contains invitation id %q: %s", tc.secret, text)
			}
			if !strings.Contains(text, tc.alsoCheck) {
				t.Errorf("error does not show %q: %s", tc.alsoCheck, text)
			}
			if !strings.Contains(text, unrelatedText) {
				t.Errorf("error lost the readable detail %q: %s", unrelatedText, text)
			}
		})
	}
}

func TestDoRequestRawRedactsEscapedInvitationID(t *testing.T) {
	const (
		decodedID    = "orginv_AbCdEf0123456789abcdefghij"
		escapedLower = `orginv\u005fAbCdEf0123456789abcdefghij`
		escapedUpper = `orginv\u005FAbCdEf0123456789abcdefghij`
	)
	for _, tc := range []struct{ name, bodyID string }{
		{"lowercase escape", escapedLower},
		{"uppercase escape", escapedUpper},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := fmt.Sprintf(`{"error":{"detail":"No invitation found with id %s"}}`, tc.bodyID)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusServiceUnavailable)
				_, _ = fmt.Fprint(w, body)
			}))
			t.Cleanup(server.Close)
			client := NewClientWithToken(server.URL, "test-token")
			client.SetRetrySleep(func(context.Context, time.Duration) error { return nil })

			_, err := DoRequestRaw(context.Background(), client, http.MethodGet, "/api/v2/organization_invitations/", nil, http.StatusOK)
			if err == nil {
				t.Fatal("got success, want the 503 as an error")
			}
			text := err.Error()
			for _, leaked := range []string{tc.bodyID, decodedID} {
				if strings.Contains(text, leaked) {
					t.Errorf("error still contains invitation id %q: %s", leaked, text)
				}
			}
			if !strings.Contains(text, redactedInvitationValue) {
				t.Errorf("error does not show %q: %s", redactedInvitationValue, text)
			}
		})
	}
}

func TestBackendErrorDetailRedactsEscapedInvitationID(t *testing.T) {
	const (
		escapedID = `orginv\u005fAbCdEf0123456789abcdefghij`
		decodedID = "orginv_AbCdEf0123456789abcdefghij"
	)
	cases := []struct{ name, body string }{
		{"detail", `{"error":{"detail":"No invitation found with id ` + escapedID + `"}}`},
		{"message", `{"error":{"detail":[],"message":"Failed for ` + escapedID + `"}}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := &UnexpectedStatusError{StatusCode: http.StatusNotFound, Body: tc.body}

			detail := extractAPIErrorDetail(err)
			if strings.Contains(detail, decodedID) {
				t.Errorf("extractAPIErrorDetail still contains the invitation id: %s", detail)
			}
			if !strings.Contains(detail, redactedInvitationValue) {
				t.Errorf("extractAPIErrorDetail does not show %q: %s", redactedInvitationValue, detail)
			}

			var diags diag.Diagnostics
			AddAPIError(&diags, "read the invitation", err)
			if len(diags) != 1 {
				t.Fatalf("AddAPIError produced %d diagnostics, want 1", len(diags))
			}
			if got := diags[0].Detail(); strings.Contains(got, decodedID) {
				t.Errorf("AddAPIError detail still contains the invitation id: %s", got)
			} else if !strings.Contains(got, redactedInvitationValue) {
				t.Errorf("AddAPIError detail does not show %q: %s", redactedInvitationValue, got)
			}
		})
	}
}

func TestInvitationPathsAreRedacted(t *testing.T) {
	const invitationID = "orginv_AbCdEf0123456789abcdefghij"
	t.Run("request path", func(t *testing.T) {
		for _, tc := range []struct{ in, want string }{
			{"/api/v2/organization_invitations/" + invitationID, "/api/v2/organization_invitations/[REDACTED]"},
			{"/api/v2/organization_invitations/" + invitationID + "/invalidate", "/api/v2/organization_invitations/[REDACTED]/invalidate"},
			{"/api/v2/organization_invitations/opaque_id?email=a@example.com", "/api/v2/organization_invitations/[REDACTED]"},
			{"/api/v2/organization_invitations/", "/api/v2/organization_invitations/"},
			{"/api/v2/organization_invitations/?email=a@example.com", "/api/v2/organization_invitations/"},
		} {
			if got := sanitizeRequestPath(tc.in); got != tc.want {
				t.Errorf("sanitizeRequestPath(%q) = %q, want %q", tc.in, got, tc.want)
			}
		}
	})
	t.Run("error URL", func(t *testing.T) {
		for _, tc := range []struct{ in, want string }{
			{"https://api.example.com/api/v2/organization_invitations/" + invitationID, "https://api.example.com/api/v2/organization_invitations/[REDACTED]"},
			{"https://api.example.com/api/v2/organization_invitations/" + invitationID + "/invalidate?token=secret", "https://api.example.com/api/v2/organization_invitations/[REDACTED]/invalidate"},
			{"https://api.example.com/api/v2/organization_invitations/opaque_id", "https://api.example.com/api/v2/organization_invitations/[REDACTED]"},
			{"https://api.example.com/api/v2/x/a%2Fb/c", "https://api.example.com/api/v2/x/a%2Fb/c"},
			{"https://api.example.com/api/v2/x/a%2Fb/organization_invitations/" + invitationID + "/invalidate", "https://api.example.com/api/v2/x/a%2Fb/organization_invitations/[REDACTED]/invalidate"},
		} {
			if got := sanitizeErrorURL(tc.in); got != tc.want {
				t.Errorf("sanitizeErrorURL(%q) = %q, want %q", tc.in, got, tc.want)
			}
		}
	})
}
