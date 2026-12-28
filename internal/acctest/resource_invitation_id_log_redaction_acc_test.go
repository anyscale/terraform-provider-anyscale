package acctest

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// invitationLogID returns the nth invitation id this test file's mock hands
// out: the orginv_ prefix plus 26 characters, the shape real invitation ids
// have, so both the exact-id and the prefix redaction are exercised.
func invitationLogID(n int) string {
	return fmt.Sprintf("orginv_%026d", n)
}

// escapedInvitationLogID is the same id with its underscore JSON-escaped, as
// a raw response body can carry it.
func escapedInvitationLogID(id string) string {
	return strings.Replace(id, "orginv_", `orginv\u005f`, 1)
}

type invitationLogRecord struct {
	ID         string
	Email      string
	ExpiresAt  string
	AcceptedAt *string
}

func (r *invitationLogRecord) payload() map[string]any {
	return map[string]any{
		"id":              r.ID,
		"email":           r.Email,
		"organization_id": "org_log_mock",
		"created_at":      "2026-01-01T00:00:00Z",
		"expires_at":      r.ExpiresAt,
		"accepted_at":     r.AcceptedAt,
	}
}

// invitationLogMock is a small scripted Anyscale control plane for the two
// invitation-id log-redaction CLI tests. It serves the userinfo, collaborator
// and invitation routes those resources call and can fail chosen invitation
// calls with a response body that names the invitation id, or by dropping the
// connection.
type invitationLogMock struct {
	mu sync.Mutex

	nextID       int
	invitations  map[string]*invitationLogRecord
	memberEmail  string
	memberID     string
	memberUserID string

	getFailureStatus       int
	dropGet                bool
	invalidateFailureState int
	dropInvalidate         bool
}

const (
	invitationLogMemberIdentityID = "ide_log_mock_member"
	invitationLogMemberUserID     = "usr_log_mock_member"
)

func newInvitationLogMock(t *testing.T) (*httptest.Server, *invitationLogMock) {
	t.Helper()
	m := &invitationLogMock{
		invitations:  make(map[string]*invitationLogRecord),
		memberID:     invitationLogMemberIdentityID,
		memberUserID: invitationLogMemberUserID,
	}
	server := httptest.NewServer(http.HandlerFunc(m.handle))
	t.Cleanup(server.Close)
	return server, m
}

func (m *invitationLogMock) setGetFailure(status int, drop bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.getFailureStatus = status
	m.dropGet = drop
}

func (m *invitationLogMock) setInvalidateFailure(status int, drop bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.invalidateFailureState = status
	m.dropInvalidate = drop
}

// seedPending adds a pending invitation directly, as one sent outside
// Terraform would exist, and returns its id.
func (m *invitationLogMock) seedPending(email string) string {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.nextID++
	id := invitationLogID(m.nextID)
	m.invitations[id] = &invitationLogRecord{
		ID:        id,
		Email:     strings.ToLower(email),
		ExpiresAt: "2099-01-01T00:00:00Z",
	}
	return id
}

func (m *invitationLogMock) expire(id string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if inv, ok := m.invitations[id]; ok {
		inv.ExpiresAt = "2020-01-01T00:00:00Z"
	}
}

func (m *invitationLogMock) invitation(id string) (invitationLogRecord, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	inv, ok := m.invitations[id]
	if !ok {
		return invitationLogRecord{}, false
	}
	return *inv, true
}

func (m *invitationLogMock) invitationCount() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.invitations)
}

func (m *invitationLogMock) handle(w http.ResponseWriter, r *http.Request) {
	m.mu.Lock()
	defer m.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")

	path := r.URL.Path
	switch {
	case r.Method == http.MethodGet && path == "/api/v2/userinfo/":
		_, _ = fmt.Fprint(w, `{"result":{"organizations":[{"sso_mode":"off"}]}}`)

	case r.Method == http.MethodGet && path == "/api/v2/organization_collaborators/":
		m.handleListCollaborators(w, r)

	case r.Method == http.MethodGet && strings.HasPrefix(path, "/api/v2/organization_collaborators/"):
		m.handleSingularCollaborator(w, strings.TrimPrefix(path, "/api/v2/organization_collaborators/"))

	case r.Method == http.MethodGet && path == "/api/v2/organization_invitations/":
		m.handleListInvitations(w, r)

	case r.Method == http.MethodPost && path == "/api/v2/organization_invitations/":
		m.handleCreateInvitation(w, r)

	case r.Method == http.MethodPost && strings.HasSuffix(path, "/invalidate"):
		id := strings.TrimSuffix(strings.TrimPrefix(path, "/api/v2/organization_invitations/"), "/invalidate")
		m.handleInvalidate(w, id)

	case r.Method == http.MethodGet && strings.HasPrefix(path, "/api/v2/organization_invitations/"):
		m.handleGetInvitation(w, strings.TrimPrefix(path, "/api/v2/organization_invitations/"))

	default:
		w.WriteHeader(http.StatusNotFound)
		_, _ = fmt.Fprintf(w, `{"error":{"detail":"unexpected %s %s"}}`, r.Method, path)
	}
}

func (m *invitationLogMock) handleListCollaborators(w http.ResponseWriter, r *http.Request) {
	results := []map[string]any{}
	wanted := r.URL.Query().Get("email")
	if m.memberEmail != "" && (wanted == "" || strings.EqualFold(wanted, m.memberEmail)) {
		results = append(results, m.memberPayload())
	}
	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"results":  results,
		"metadata": map[string]any{"total": len(results), "next_paging_token": nil},
	})
}

func (m *invitationLogMock) handleSingularCollaborator(w http.ResponseWriter, userID string) {
	if m.memberEmail == "" || userID != m.memberUserID {
		w.WriteHeader(http.StatusNotFound)
		_, _ = fmt.Fprint(w, `{"error":{"detail":"User not found in organization."}}`)
		return
	}
	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(map[string]any{"result": m.memberPayload()})
}

func (m *invitationLogMock) memberPayload() map[string]any {
	return map[string]any{
		"id":               m.memberID,
		"email":            strings.ToLower(m.memberEmail),
		"name":             "Log Mock Member",
		"permission_level": "collaborator",
		"base_role":        "collaborator",
		"additional_roles": []string{},
		"created_at":       "2026-01-01T00:00:00Z",
		"user_id":          m.memberUserID,
	}
}

func (m *invitationLogMock) handleListInvitations(w http.ResponseWriter, r *http.Request) {
	wanted := r.URL.Query().Get("email")
	now := time.Now().UTC()
	results := []map[string]any{}
	for _, inv := range m.invitations {
		if wanted != "" && !strings.EqualFold(inv.Email, wanted) {
			continue
		}
		if inv.AcceptedAt != nil {
			continue
		}
		expires, err := time.Parse(time.RFC3339, inv.ExpiresAt)
		if err != nil || !expires.After(now) {
			continue
		}
		results = append(results, inv.payload())
	}
	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"results":  results,
		"metadata": map[string]any{"total": len(results), "next_paging_token": nil},
	})
}

func (m *invitationLogMock) handleCreateInvitation(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Email string `json:"email"`
	}
	_ = json.NewDecoder(r.Body).Decode(&req)
	now := time.Now().UTC()
	for _, inv := range m.invitations {
		if strings.EqualFold(inv.Email, req.Email) && inv.AcceptedAt == nil {
			expires, err := time.Parse(time.RFC3339, inv.ExpiresAt)
			if err == nil && expires.After(now) {
				inv.ExpiresAt = "2020-01-01T00:00:00Z"
			}
		}
	}
	m.nextID++
	id := invitationLogID(m.nextID)
	m.invitations[id] = &invitationLogRecord{
		ID:        id,
		Email:     strings.ToLower(req.Email),
		ExpiresAt: "2099-01-01T00:00:00Z",
	}
	w.WriteHeader(http.StatusCreated)
	_ = json.NewEncoder(w).Encode(map[string]any{"result": m.invitations[id].payload()})
}

func (m *invitationLogMock) handleGetInvitation(w http.ResponseWriter, id string) {
	if m.dropGet {
		panic(http.ErrAbortHandler)
	}
	if m.getFailureStatus != 0 {
		bodyID := id
		if m.getFailureStatus == http.StatusServiceUnavailable {
			w.Header().Set("Retry-After", "0")
			bodyID = escapedInvitationLogID(id)
		}
		w.WriteHeader(m.getFailureStatus)
		_, _ = fmt.Fprintf(w, `{"error":{"detail":"No invitation found with id %s"}}`, bodyID)
		return
	}
	inv, ok := m.invitations[id]
	if !ok {
		w.WriteHeader(http.StatusNotFound)
		_, _ = fmt.Fprintf(w, `{"error":{"detail":"No invitation found with id %s"}}`, id)
		return
	}
	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(map[string]any{"result": inv.payload()})
}

func (m *invitationLogMock) handleInvalidate(w http.ResponseWriter, id string) {
	if m.dropInvalidate {
		panic(http.ErrAbortHandler)
	}
	if m.invalidateFailureState != 0 {
		w.WriteHeader(m.invalidateFailureState)
		_, _ = fmt.Fprintf(w, `{"error":{"detail":"Failed to invalidate invitation with id: %s"}}`, id)
		return
	}
	inv, ok := m.invitations[id]
	if !ok {
		w.WriteHeader(http.StatusNotFound)
		_, _ = fmt.Fprintf(w, `{"error":{"detail":"No invitation found with id %s"}}`, id)
		return
	}
	inv.ExpiresAt = "2020-01-01T00:00:00Z"
	w.WriteHeader(http.StatusAccepted)
	_, _ = fmt.Fprint(w, `{"result":{}}`)
}

// traceCLI runs the terraform CLI from cliDevWorkspace with TF_LOG=TRACE
// written to a fresh TF_LOG_PATH for each command, so every provider log line
// can be inspected.
type traceCLI struct {
	run     func(args ...string) ([]tfApplyJSONLine, string, error)
	logPath string
	logs    strings.Builder
}

func newTraceCLI(t *testing.T, hcl string) *traceCLI {
	t.Helper()
	logPath := filepath.Join(t.TempDir(), "terraform.log")
	t.Setenv("TF_LOG", "TRACE")
	t.Setenv("TF_LOG_PATH", logPath)
	return &traceCLI{run: cliDevWorkspace(t, hcl), logPath: logPath}
}

func (c *traceCLI) exec(t *testing.T, args ...string) (lines []tfApplyJSONLine, out, logText string, err error) {
	t.Helper()
	if removeErr := os.Remove(c.logPath); removeErr != nil && !os.IsNotExist(removeErr) {
		t.Fatalf("clearing TF_LOG_PATH before terraform %v: %v", args, removeErr)
	}
	lines, out, err = c.run(args...)
	data, readErr := os.ReadFile(c.logPath)
	if readErr != nil {
		t.Fatalf("reading TF_LOG_PATH after terraform %v: %v\noutput:\n%s", args, readErr, out)
	}
	logText = string(data)
	c.logs.WriteString(logText)
	return lines, out, logText, err
}

func traceRunOK(t *testing.T, cli *traceCLI, args ...string) (lines []tfApplyJSONLine, logText string) {
	t.Helper()
	lines, out, logText, err := cli.exec(t, args...)
	if err != nil || len(cliDiagnostics(lines, "error")) > 0 {
		t.Fatalf("terraform %v failed: %v %v\n%s", args, err, cliDiagnostics(lines, "error"), out)
	}
	return lines, logText
}

func traceRunFail(t *testing.T, cli *traceCLI, args ...string) (lines []tfApplyJSONLine, out, logText string) {
	t.Helper()
	lines, out, logText, err := cli.exec(t, args...)
	if err == nil && len(cliDiagnostics(lines, "error")) == 0 {
		t.Fatalf("terraform %v succeeded, want a failure:\n%s", args, out)
	}
	return lines, out, logText
}

func assertNoInvitationIDInProviderLogs(t *testing.T, step, invitationID, logText string) {
	t.Helper()
	providerLines := 0
	for _, line := range strings.Split(logText, "\n") {
		if !strings.Contains(line, "provider.terraform-provider-anyscale") {
			continue
		}
		providerLines++
		if strings.Contains(line, invitationID) {
			t.Errorf("%s: provider log line contains invitation id %s:\n%s", step, invitationID, line)
		}
	}
	if providerLines == 0 {
		t.Errorf("%s: no provider log lines were captured in TF_LOG_PATH", step)
	}
}

func assertNoInvitationIDInDiagnostics(t *testing.T, step, invitationID string, lines []tfApplyJSONLine) {
	t.Helper()
	for _, d := range cliDiagnostics(lines, "") {
		if strings.Contains(d, invitationID) {
			t.Errorf("%s: diagnostic contains invitation id %s:\n%s", step, invitationID, d)
		}
	}
}

// assertNoEscapedInvitationID checks the JSON-escaped underscore form too.
// Provider log lines can double the backslash when they quote a value, so both
// forms are checked there.
func assertNoEscapedInvitationID(t *testing.T, step, invitationID, logText string, lines []tfApplyJSONLine) {
	t.Helper()
	escaped := escapedInvitationLogID(invitationID)
	doubleEscaped := strings.ReplaceAll(escaped, `\`, `\\`)
	assertNoInvitationIDInProviderLogs(t, step, escaped, logText)
	assertNoInvitationIDInProviderLogs(t, step, doubleEscaped, logText)
	assertNoInvitationIDInDiagnostics(t, step, escaped, lines)
	assertNoInvitationIDInDiagnostics(t, step, doubleEscaped, lines)
}

func requireLogSubstrings(t *testing.T, step, logText string, wants ...string) {
	t.Helper()
	for _, want := range wants {
		if !strings.Contains(logText, want) {
			t.Errorf("%s: log is missing %q", step, want)
		}
	}
}

// TestAccIAMOrganizationInvitationResource_InvitationIDNotInProviderLogs drives
// the invitation resource through create, read, a 503 whose body names the id,
// a dropped connection, import and a failed and successful cancel, with
// TF_LOG=TRACE captured, and proves the invitation id never reaches a provider
// log line or a diagnostic.
func TestAccIAMOrganizationInvitationResource_InvitationIDNotInProviderLogs(t *testing.T) {
	SkipIfNotAcceptanceTest(t)

	server, mock := newInvitationLogMock(t)
	const (
		email      = "log.redaction.invitation@example.com"
		addr       = "anyscale_iam_organization_invitation.test"
		bodyDetail = "No invitation found with id"
	)
	config := testAccProviderBlock(server.URL) + fmt.Sprintf(`
resource "anyscale_iam_organization_invitation" "test" {
  email = %q
}
`, email)
	cli := newTraceCLI(t, config)
	invitationID := invitationLogID(1)

	// Create.
	lines, logText := traceRunOK(t, cli, "apply", "-auto-approve", "-json")
	assertNoInvitationIDInProviderLogs(t, "create", invitationID, logText)
	assertNoInvitationIDInDiagnostics(t, "create", invitationID, lines)
	requireLogSubstrings(t, "create", logText,
		"Creating organization invitation",
		"Created organization invitation",
		"Fetched full invitation details",
	)
	if _, ok := mock.invitation(invitationID); !ok {
		t.Fatalf("mock did not create invitation %s", invitationID)
	}

	// Read.
	lines, logText = traceRunOK(t, cli, "apply", "-refresh-only", "-auto-approve", "-json")
	assertNoInvitationIDInProviderLogs(t, "read", invitationID, logText)
	assertNoInvitationIDInDiagnostics(t, "read", invitationID, lines)
	requireLogSubstrings(t, "read", logText, "Reading organization invitation")

	// 503 whose body names the id. Retries log the path; the final diagnostic
	// carries the body.
	mock.setGetFailure(http.StatusServiceUnavailable, false)
	lines, _, logText = traceRunFail(t, cli, "apply", "-refresh-only", "-auto-approve", "-json")
	assertNoInvitationIDInProviderLogs(t, "503", invitationID, logText)
	assertNoInvitationIDInDiagnostics(t, "503", invitationID, lines)
	assertNoEscapedInvitationID(t, "503", invitationID, logText, lines)
	requireLogSubstrings(t, "503", logText, "Retrying Anyscale API read request", "Response contains error diagnostic")
	if detail := cliAllDiagnostics(lines); !strings.Contains(detail, bodyDetail+" [REDACTED]") {
		t.Errorf("503 diagnostic did not show the redacted body detail:\n%s", detail)
	}

	// Dropped connection: the transport error carries the request URL.
	mock.setGetFailure(0, true)
	lines, _, logText = traceRunFail(t, cli, "apply", "-refresh-only", "-auto-approve", "-json")
	assertNoInvitationIDInProviderLogs(t, "dropped", invitationID, logText)
	assertNoInvitationIDInDiagnostics(t, "dropped", invitationID, lines)
	requireLogSubstrings(t, "dropped", logText, "Response contains error diagnostic")
	if detail := cliAllDiagnostics(lines); !strings.Contains(detail, "/api/v2/organization_invitations/[REDACTED]") {
		t.Errorf("dropped-connection diagnostic did not show the redacted path:\n%s", detail)
	}
	mock.setGetFailure(0, false)

	// Import: remove the resource from state first so terraform import is a
	// cold import, then import by id.
	traceRunOK(t, cli, "state", "rm", addr)
	lines, importLog := traceRunOK(t, cli, "import", addr, invitationID)
	assertNoInvitationIDInProviderLogs(t, "import", invitationID, importLog)
	assertNoInvitationIDInDiagnostics(t, "import", invitationID, lines)
	requireLogSubstrings(t, "import", importLog, "Importing organization invitation")

	// Failed cancel: the error body names the id.
	mock.setInvalidateFailure(http.StatusInternalServerError, false)
	lines, _, logText = traceRunFail(t, cli, "destroy", "-auto-approve", "-json")
	assertNoInvitationIDInProviderLogs(t, "failed cancel", invitationID, logText)
	assertNoInvitationIDInDiagnostics(t, "failed cancel", invitationID, lines)
	requireLogSubstrings(t, "failed cancel", logText, "Invalidating organization invitation", "Response contains error diagnostic")
	if detail := cliAllDiagnostics(lines); !strings.Contains(detail, "Failed to invalidate the invitation (HTTP 500): Failed to invalidate invitation with id: [REDACTED]") {
		t.Errorf("failed-cancel diagnostic did not show the redacted body detail:\n%s", detail)
	}
	mock.setInvalidateFailure(0, false)

	// Cancel.
	lines, logText = traceRunOK(t, cli, "destroy", "-auto-approve", "-json")
	assertNoInvitationIDInProviderLogs(t, "cancel", invitationID, logText)
	assertNoInvitationIDInDiagnostics(t, "cancel", invitationID, lines)
	requireLogSubstrings(t, "cancel", logText, "Invalidating organization invitation", "Invalidated organization invitation")
	inv, ok := mock.invitation(invitationID)
	if !ok || inv.ExpiresAt != "2020-01-01T00:00:00Z" {
		t.Errorf("invitation %s was not invalidated: %+v", invitationID, inv)
	}

	allLogs := cli.logs.String()
	assertNoInvitationIDInProviderLogs(t, "all steps", invitationID, allLogs)
	assertNoEscapedInvitationID(t, "all steps", invitationID, allLogs, nil)
	requireLogSubstrings(t, "all steps", allLogs,
		"Retrying Anyscale API read request",
		"Response contains error diagnostic",
		"Creating organization invitation",
		"Created organization invitation",
		"Fetched full invitation details",
		"Reading organization invitation",
		"Importing organization invitation",
		"Invalidating organization invitation",
		"Invalidated organization invitation",
	)
}

// TestAccIAMOrganizationUserResource_InvitationIDNotInProviderLogs drives the
// user resource through invite, read, a 503 whose body names the id, a dropped
// connection, taking over a replacement invitation, import, a failed and
// successful cancel, and adopting a pending invitation, with TF_LOG=TRACE
// captured. The invitation id must not reach a provider log line or diagnostic.
func TestAccIAMOrganizationUserResource_InvitationIDNotInProviderLogs(t *testing.T) {
	SkipIfNotAcceptanceTest(t)

	server, mock := newInvitationLogMock(t)
	const (
		email = "log.redaction.user@example.com"
		addr  = "anyscale_iam_organization_user.test"
	)
	cli := newTraceCLI(t, originTestConfig(server.URL, email))
	originalID := invitationLogID(1)

	// Create: invites, because there is no member and no pending invitation.
	lines, logText := traceRunOK(t, cli, "apply", "-auto-approve", "-json")
	assertNoInvitationIDInProviderLogs(t, "create", originalID, logText)
	assertNoInvitationIDInDiagnostics(t, "create", originalID, lines)
	requireLogSubstrings(t, "create", logText, "Inviting organization member", "Invited organization member")
	if _, ok := mock.invitation(originalID); !ok {
		t.Fatalf("mock did not create invitation %s", originalID)
	}

	// Read.
	lines, logText = traceRunOK(t, cli, "apply", "-refresh-only", "-auto-approve", "-json")
	assertNoInvitationIDInProviderLogs(t, "read", originalID, logText)
	assertNoInvitationIDInDiagnostics(t, "read", originalID, lines)
	requireLogSubstrings(t, "read", logText, "Reading organization user")

	// 503 whose body names the id with a JSON-escaped underscore.
	mock.setGetFailure(http.StatusServiceUnavailable, false)
	lines, _, logText = traceRunFail(t, cli, "apply", "-refresh-only", "-auto-approve", "-json")
	assertNoInvitationIDInProviderLogs(t, "503", originalID, logText)
	assertNoInvitationIDInDiagnostics(t, "503", originalID, lines)
	assertNoEscapedInvitationID(t, "503", originalID, logText, lines)
	requireLogSubstrings(t, "503", logText, "Retrying Anyscale API read request", "Response contains error diagnostic")
	if detail := cliAllDiagnostics(lines); !strings.Contains(detail, "No invitation found with id [REDACTED]") {
		t.Errorf("503 diagnostic did not show the redacted body detail:\n%s", detail)
	}

	// Dropped connection.
	mock.setGetFailure(0, true)
	lines, _, logText = traceRunFail(t, cli, "apply", "-refresh-only", "-auto-approve", "-json")
	assertNoInvitationIDInProviderLogs(t, "dropped", originalID, logText)
	assertNoInvitationIDInDiagnostics(t, "dropped", originalID, lines)
	requireLogSubstrings(t, "dropped", logText, "Response contains error diagnostic")
	if detail := cliAllDiagnostics(lines); !strings.Contains(detail, "/api/v2/organization_invitations/[REDACTED]") {
		t.Errorf("dropped-connection diagnostic did not show the redacted path:\n%s", detail)
	}
	mock.setGetFailure(0, false)

	// A newer pending invitation replaces the recorded one; refresh takes it over.
	mock.expire(originalID)
	replacementID := mock.seedPending(email)
	lines, logText = traceRunOK(t, cli, "apply", "-refresh-only", "-auto-approve", "-json")
	for _, id := range []string{originalID, replacementID} {
		assertNoInvitationIDInProviderLogs(t, "replacement", id, logText)
	}
	assertNoInvitationIDInDiagnostics(t, "replacement", replacementID, lines)
	requireLogSubstrings(t, "replacement", logText, "Adopting a newer pending invitation that replaced the recorded one")

	// Import the pending invitation, then fail a cancel and cancel for real.
	traceRunOK(t, cli, "state", "rm", addr)
	lines, importLog := traceRunOK(t, cli, "import", addr, email)
	assertNoInvitationIDInProviderLogs(t, "import", replacementID, importLog)
	assertNoInvitationIDInProviderLogs(t, "import", originalID, importLog)
	assertNoInvitationIDInDiagnostics(t, "import", replacementID, lines)
	assertNoInvitationIDInDiagnostics(t, "import", originalID, lines)
	requireLogSubstrings(t, "import", importLog, "Importing organization user")

	mock.setInvalidateFailure(http.StatusInternalServerError, false)
	lines, _, logText = traceRunFail(t, cli, "destroy", "-auto-approve", "-json")
	assertNoInvitationIDInProviderLogs(t, "failed cancel", replacementID, logText)
	assertNoInvitationIDInDiagnostics(t, "failed cancel", replacementID, lines)
	requireLogSubstrings(t, "failed cancel", logText, "Invalidating organization invitation", "Response contains error diagnostic")
	if detail := cliAllDiagnostics(lines); !strings.Contains(detail, "Failed to invalidate invitation with id: [REDACTED]") {
		t.Errorf("failed-cancel diagnostic did not show the redacted body detail:\n%s", detail)
	}
	mock.setInvalidateFailure(0, false)

	lines, logText = traceRunOK(t, cli, "destroy", "-auto-approve", "-json")
	assertNoInvitationIDInProviderLogs(t, "cancel", replacementID, logText)
	assertNoInvitationIDInDiagnostics(t, "cancel", replacementID, lines)
	requireLogSubstrings(t, "cancel", logText, "Invalidating organization invitation")
	inv, ok := mock.invitation(replacementID)
	if !ok || inv.ExpiresAt != "2020-01-01T00:00:00Z" {
		t.Errorf("replacement invitation %s was not invalidated: %+v", replacementID, inv)
	}

	// Adopting an existing pending invitation sends no invitation and leaks no id.
	adoptedID := mock.seedPending(email)
	before := mock.invitationCount()
	lines, logText = traceRunOK(t, cli, "apply", "-auto-approve", "-json")
	assertNoInvitationIDInProviderLogs(t, "adopt", adoptedID, logText)
	assertNoInvitationIDInDiagnostics(t, "adopt", adoptedID, lines)
	requireLogSubstrings(t, "adopt", logText, "Adopted pending organization invitation")
	if after := mock.invitationCount(); after != before {
		t.Errorf("adopting a pending invitation created another invitation: count %d -> %d", before, after)
	}
	lines, logText = traceRunOK(t, cli, "destroy", "-auto-approve", "-json")
	assertNoInvitationIDInProviderLogs(t, "adopted destroy", adoptedID, logText)
	assertNoInvitationIDInDiagnostics(t, "adopted destroy", adoptedID, lines)

	allLogs := cli.logs.String()
	for _, id := range []string{originalID, replacementID, adoptedID} {
		assertNoInvitationIDInProviderLogs(t, "all steps", id, allLogs)
		assertNoEscapedInvitationID(t, "all steps", id, allLogs, nil)
	}
	requireLogSubstrings(t, "all steps", allLogs,
		"Retrying Anyscale API read request",
		"Response contains error diagnostic",
		"Reading organization user",
		"Inviting organization member",
		"Invited organization member",
		"Adopting a newer pending invitation that replaced the recorded one",
		"Importing organization user",
		"Adopted pending organization invitation",
		"Invalidating organization invitation",
	)
}
