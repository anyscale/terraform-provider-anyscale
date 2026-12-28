package acctest

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"
)

const (
	adoptAccEmail            = "adopt.pending@example.com"
	adoptAccSeededInvitation = "invite_adopt_secret_seed"
	adoptAccReplacement      = "invite_adopt_secret_replacement"
	adoptAccResourceAddr     = "anyscale_iam_organization_user.test"
)

func (s *mockOrganizationUserOriginServer) seedPendingInvitation(id, email, expiresAt string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.invitations[id] = &mockOriginInvitation{
		ID:        id,
		Email:     strings.ToLower(email),
		ExpiresAt: expiresAt,
	}
}

func (s *mockOrganizationUserOriginServer) acceptInvitation(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	at := "2026-02-01T00:00:00Z"
	if inv, ok := s.invitations[id]; ok {
		inv.AcceptedAt = &at
	}
}

func (s *mockOrganizationUserOriginServer) expireInvitation(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if inv, ok := s.invitations[id]; ok {
		inv.ExpiresAt = "2020-01-01T00:00:00Z"
	}
}

func (s *mockOrganizationUserOriginServer) setInvitationListStatus(status int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.invitationListStatus = status
}

func (s *mockOrganizationUserOriginServer) setInvitationListRawBody(body string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.invitationListRawBody = body
}

func (s *mockOrganizationUserOriginServer) setInvitationListErrorBody(body string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.invitationListErrorBody = body
}

func (s *mockOrganizationUserOriginServer) invitationPostCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.invitePostAttempts
}

func (s *mockOrganizationUserOriginServer) invitation(id string) (mockOriginInvitation, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	inv, ok := s.invitations[id]
	if !ok {
		return mockOriginInvitation{}, false
	}
	copied := *inv
	if inv.AcceptedAt != nil {
		at := *inv.AcceptedAt
		copied.AcceptedAt = &at
	}
	return copied, true
}

func TestMockOrganizationUserOriginServer_ExpiryUsesParsedTime(t *testing.T) {
	server, mock := newMockOrganizationUserOriginServer(t, "")
	past := time.Now().UTC().Add(-time.Hour).Format(time.RFC3339)
	mock.seedPendingInvitation("invite_past", adoptAccEmail, past)

	resp, err := http.Get(server.URL + "/api/v2/organization_invitations/?email=" + url.QueryEscape(adoptAccEmail))
	if err != nil {
		t.Fatalf("pending invitation list: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	var body struct {
		Results []map[string]any `json:"results"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		t.Fatalf("decoding pending invitation list: %v", err)
	}
	if len(body.Results) != 0 {
		t.Errorf("an invitation with a past RFC3339 expiry must not be listed as pending: %+v", body.Results)
	}
}

func adoptStatusConfig(serverURL, email string, reinvite bool) string {
	if !reinvite {
		return originTestConfig(serverURL, email)
	}
	return testAccProviderBlock(serverURL) + fmt.Sprintf(`
resource "anyscale_iam_organization_user" "test" {
  email               = %[1]q
  reinvite_if_expired = true
}
`, email)
}

func adoptExpectError(t *testing.T, lines []tfApplyJSONLine, summary string, want ...string) {
	t.Helper()
	for _, l := range lines {
		if l.Type != "diagnostic" || l.Diagnostic.Severity != "error" || l.Diagnostic.Summary != summary {
			continue
		}
		for _, w := range want {
			if !strings.Contains(l.Diagnostic.Detail, w) {
				t.Errorf("error %q detail missing %q:\n%s", summary, w, l.Diagnostic.Detail)
				return
			}
		}
		return
	}
	t.Errorf("no error diagnostic %q; diagnostics: %v", summary, cliDiagnostics(lines, ""))
}

func adoptAssertPending(t *testing.T, mock *mockOrganizationUserOriginServer, id string) {
	t.Helper()
	inv, ok := mock.invitation(id)
	if !ok {
		t.Fatalf("seeded invitation %s disappeared from the mock", id)
	}
	if inv.ExpiresAt != "2099-01-01T00:00:00Z" || inv.AcceptedAt != nil {
		t.Errorf("invitation %s should still be pending, got expires_at=%q accepted_at=%v", id, inv.ExpiresAt, inv.AcceptedAt)
	}
}

func adoptAssertExpired(t *testing.T, mock *mockOrganizationUserOriginServer, id string) {
	t.Helper()
	inv, ok := mock.invitation(id)
	if !ok {
		t.Fatalf("seeded invitation %s disappeared from the mock", id)
	}
	if inv.ExpiresAt != "2020-01-01T00:00:00Z" || inv.AcceptedAt != nil {
		t.Errorf("invitation %s should have been invalidated by the newer POST, got expires_at=%q accepted_at=%v",
			id, inv.ExpiresAt, inv.AcceptedAt)
	}
}

func adoptAssertNoDestructiveCall(t *testing.T, mock *mockOrganizationUserOriginServer) {
	t.Helper()
	eviction, invalidate, _ := mock.snapshot()
	if eviction {
		t.Error("destroy called the member-eviction endpoint")
	}
	if invalidate {
		t.Error("destroy invalidated an invitation Terraform adopted rather than sent or imported")
	}
}

// TestAccIAMOrganizationUserResource_CreateAdoptsPendingInvitation drives the
// found case through the CLI: create sends no invitation, warns that no email
// was sent and leaves the existing invitation and its link unchanged, the next
// plan is empty, and destroy leaves the adopted invitation standing.
func TestAccIAMOrganizationUserResource_CreateAdoptsPendingInvitation(t *testing.T) {
	t.Parallel()
	SkipIfNotAcceptanceTest(t)

	server, mock := newMockOrganizationUserOriginServer(t, "")
	mock.seedPendingInvitation(adoptAccSeededInvitation, adoptAccEmail, "2099-01-01T00:00:00Z")
	run := cliDevWorkspace(t, originTestConfig(server.URL, adoptAccEmail))

	lines := pmRunOK(t, run, "apply", "-auto-approve", "-json")
	pmExpectWarning(t, lines, "Organization Invitation Adopted",
		"sent no email",
		"Adopting leaves the existing invitation and its link unchanged",
		"Destroying this resource leaves the invitation standing",
	)
	if all := cliAllDiagnostics(lines); strings.Contains(all, "still works") || strings.Contains(all, "keeps working") {
		t.Errorf("apply diagnostics must not claim the link works:\n%s", all)
	}
	if strings.Contains(cliAllDiagnostics(lines), adoptAccSeededInvitation) {
		t.Errorf("apply diagnostics printed the invitation id:\n%s", cliAllDiagnostics(lines))
	}
	if got := mock.invitationPostCount(); got != 0 {
		t.Errorf("invitation POST attempts = %d, want 0 when adopting a pending invitation", got)
	}
	if _, listed, err := run("state", "list"); err != nil || !strings.Contains(listed, adoptAccResourceAddr) {
		t.Fatalf("apply did not put %s in state: %v\n%s", adoptAccResourceAddr, err, listed)
	}

	// The next plan is empty.
	pmRunOK(t, run, "plan", "-detailed-exitcode", "-json")

	destroyLines := pmRunOK(t, run, "destroy", "-auto-approve", "-json")
	pmExpectWarning(t, destroyLines, "Organization Invitation Left Standing",
		"Terraform has no record of sending or importing the invitation for "+adoptAccEmail,
		"If it is still pending, it can still be accepted; if it was accepted, destroying this resource does not remove them from the organization.",
		"To withdraw a pending invitation, destroy the anyscale_iam_organization_invitation that owns it, or invalidate it from the Anyscale console.",
	)
	if strings.Contains(cliAllDiagnostics(destroyLines), adoptAccSeededInvitation) {
		t.Errorf("destroy diagnostics printed the invitation id:\n%s", cliAllDiagnostics(destroyLines))
	}
	if _, listed, _ := run("state", "list"); strings.Contains(listed, adoptAccResourceAddr) {
		t.Errorf("%s still in state after destroy:\n%s", adoptAccResourceAddr, listed)
	}
	if got := mock.invitationPostCount(); got != 0 {
		t.Errorf("invitation POST attempts = %d, want 0 after destroy", got)
	}
	adoptAssertNoDestructiveCall(t, mock)
	adoptAssertPending(t, mock, adoptAccSeededInvitation)
}

// TestAccIAMOrganizationUserResource_CreateInvitesWhenNoPendingInvitation
// pins the none case: exactly one invitation POST, then destroy cancels the
// invitation this resource sent.
func TestAccIAMOrganizationUserResource_CreateInvitesWhenNoPendingInvitation(t *testing.T) {
	t.Parallel()
	SkipIfNotAcceptanceTest(t)

	server, mock := newMockOrganizationUserOriginServer(t, "")
	run := cliDevWorkspace(t, originTestConfig(server.URL, adoptAccEmail))

	lines := pmRunOK(t, run, "apply", "-auto-approve", "-json")
	if all := cliAllDiagnostics(lines); strings.Contains(all, "Organization Invitation Adopted") {
		t.Errorf("apply adopted an invitation that does not exist:\n%s", all)
	}
	if got := mock.invitationPostCount(); got != 1 {
		t.Errorf("invitation POST attempts = %d, want 1 when no pending invitation exists", got)
	}
	pmRunOK(t, run, "plan", "-detailed-exitcode", "-json")

	destroyLines := pmRunOK(t, run, "destroy", "-auto-approve", "-json")
	if all := cliAllDiagnostics(destroyLines); strings.Contains(all, "Organization Invitation Left Standing") {
		t.Errorf("destroy treated the invitation it sent as left standing:\n%s", all)
	}
	eviction, invalidate, invited := mock.snapshot()
	if eviction {
		t.Error("destroy called the member-eviction endpoint")
	}
	if !invited {
		t.Error("create never sent an invitation")
	}
	if !invalidate {
		t.Error("destroy did not cancel the invitation this resource sent")
	}
	if got := mock.invitationPostCount(); got != 1 {
		t.Errorf("invitation POST attempts = %d, want 1 after destroy", got)
	}
}

// TestAccIAMOrganizationUserResource_CreateInvitesWhenPendingListForbidden
// pins the 403 fallback: the token cannot list pending invitations, so create
// warns and sends an invitation as before. Sending it invalidates the one
// seeded out of band; the newly sent invitation is the one destroy cancels.
func TestAccIAMOrganizationUserResource_CreateInvitesWhenPendingListForbidden(t *testing.T) {
	t.Parallel()
	SkipIfNotAcceptanceTest(t)

	server, mock := newMockOrganizationUserOriginServer(t, "")
	mock.setInvitationListStatus(http.StatusForbidden)
	mock.seedPendingInvitation(adoptAccSeededInvitation, adoptAccEmail, "2099-01-01T00:00:00Z")
	run := cliDevWorkspace(t, originTestConfig(server.URL, adoptAccEmail))

	lines := pmRunOK(t, run, "apply", "-auto-approve", "-json")
	pmExpectWarning(t, lines, "Could Not Check for an Existing Organization Invitation",
		"HTTP 403",
		"already had one before sending this invitation",
		"its link no longer works",
		"token that can manage the organization's access",
	)
	if strings.Contains(cliAllDiagnostics(lines), adoptAccSeededInvitation) {
		t.Errorf("apply diagnostics printed the invitation id:\n%s", cliAllDiagnostics(lines))
	}
	if got := mock.invitationPostCount(); got != 1 {
		t.Errorf("invitation POST attempts = %d, want 1 on the 403 fallback", got)
	}
	adoptAssertExpired(t, mock, adoptAccSeededInvitation)
	if _, listed, err := run("state", "list"); err != nil || !strings.Contains(listed, adoptAccResourceAddr) {
		t.Fatalf("apply did not put %s in state: %v\n%s", adoptAccResourceAddr, err, listed)
	}

	destroyLines := pmRunOK(t, run, "destroy", "-auto-approve", "-json")
	if all := cliAllDiagnostics(destroyLines); strings.Contains(all, "Organization Invitation Left Standing") {
		t.Errorf("destroy treated the invitation it sent as left standing:\n%s", all)
	}
	eviction, invalidate, invited := mock.snapshot()
	if eviction {
		t.Error("destroy called the member-eviction endpoint")
	}
	if !invited || !invalidate {
		t.Errorf("want the new invitation sent and cancelled: invited=%v invalidate=%v", invited, invalidate)
	}
	if got := mock.invitationPostCount(); got != 1 {
		t.Errorf("invitation POST attempts = %d, want 1 after destroy", got)
	}
	adoptAssertExpired(t, mock, adoptAccSeededInvitation)
}

// TestAccIAMOrganizationUserResource_CreateStopsWhenPendingListFails pins the
// 500 case: create stops before sending, reports the check failure, and leaves
// any existing pending invitation untouched.
func TestAccIAMOrganizationUserResource_CreateStopsWhenPendingListFails(t *testing.T) {
	t.Parallel()
	SkipIfNotAcceptanceTest(t)

	const errorSentinel = "invite_adopt_secret_in_error_body"
	server, mock := newMockOrganizationUserOriginServer(t, "")
	mock.setInvitationListStatus(http.StatusInternalServerError)
	mock.setInvitationListErrorBody(fmt.Sprintf(`{"error":{"detail":"list failed for invitation %s"}}`, errorSentinel))
	mock.seedPendingInvitation(adoptAccSeededInvitation, adoptAccEmail, "2099-01-01T00:00:00Z")
	run := cliDevWorkspace(t, originTestConfig(server.URL, adoptAccEmail))

	lines, out, err := run("apply", "-auto-approve", "-json")
	if err == nil {
		t.Fatalf("apply must fail when the pending-invitation list fails:\n%s", out)
	}
	adoptExpectError(t, lines, "Could Not Check Pending Organization Invitations",
		"HTTP status 500",
		"No invitation was sent.",
	)
	all := cliAllDiagnostics(lines)
	for _, forbidden := range []string{adoptAccSeededInvitation, errorSentinel, "list failed for invitation"} {
		if strings.Contains(all, forbidden) {
			t.Errorf("apply diagnostics carried %q:\n%s", forbidden, all)
		}
	}
	if got := mock.invitationPostCount(); got != 0 {
		t.Errorf("invitation POST attempts = %d, want 0 when the invitation check fails", got)
	}
	if _, listed, _ := run("state", "list"); strings.Contains(listed, adoptAccResourceAddr) {
		t.Errorf("%s must not be in state after a failed create:\n%s", adoptAccResourceAddr, listed)
	}
	adoptAssertNoDestructiveCall(t, mock)
	adoptAssertPending(t, mock, adoptAccSeededInvitation)
}

// TestAccIAMOrganizationUserResource_CreateStopsWhenPendingListMalformed pins
// malformed 200 answers to the pending-invitation list: create must stop
// before sending rather than read them as "no pending invitation".
func TestAccIAMOrganizationUserResource_CreateStopsWhenPendingListMalformed(t *testing.T) {
	t.Parallel()
	SkipIfNotAcceptanceTest(t)

	binDir := buildProviderBinaryForCLICheck(t)
	blankEmailRow := `{"results":[{"id":"inv_blank_row","email":"","organization_id":"org_origin_mock",` +
		`"created_at":"2026-01-01T00:00:00Z","expires_at":"2099-01-01T00:00:00Z"}],` +
		`"metadata":{"total":1,"next_paging_token":null}}`
	rowWithoutID := fmt.Sprintf(`{"results":[{"email":%q,"organization_id":"org_origin_mock",`+
		`"created_at":"2026-01-01T00:00:00Z","expires_at":"2099-01-01T00:00:00Z"}],`+
		`"metadata":{"total":1,"next_paging_token":null}}`, adoptAccEmail)

	for _, tc := range []struct {
		name string
		body string
	}{
		{name: "missing_results", body: `{"metadata":{"total":0,"next_paging_token":null}}`},
		{name: "null_results", body: `{"results":null,"metadata":{"total":0,"next_paging_token":null}}`},
		{name: "invalid_json", body: `not-json`},
		{name: "blank_email_row", body: blankEmailRow},
		{name: "matching_row_without_id", body: rowWithoutID},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server, mock := newMockOrganizationUserOriginServer(t, "")
			mock.setInvitationListRawBody(tc.body)
			mock.seedPendingInvitation(adoptAccSeededInvitation, adoptAccEmail, "2099-01-01T00:00:00Z")

			workDir, cliConfig := writeCLIWorkspace(t, binDir, originTestConfig(server.URL, adoptAccEmail))
			out, err := runTerraformCLI(workDir, cliConfig, "apply", "-auto-approve", "-json")
			lines := parseTFJSONLines(out)
			if err == nil {
				t.Fatalf("apply must fail on a malformed invitation list answer:\n%s", out)
			}
			adoptExpectError(t, lines, "Could Not Check Pending Organization Invitations", "No invitation was sent.")
			if strings.Contains(cliAllDiagnostics(lines), adoptAccSeededInvitation) {
				t.Errorf("apply diagnostics printed the invitation id:\n%s", cliAllDiagnostics(lines))
			}
			if got := mock.invitationPostCount(); got != 0 {
				t.Errorf("invitation POST attempts = %d, want 0 on a malformed answer", got)
			}
			listed, _ := runTerraformCLI(workDir, cliConfig, "state", "list")
			if strings.Contains(string(listed), adoptAccResourceAddr) {
				t.Errorf("%s must not be in state after a failed create:\n%s", adoptAccResourceAddr, listed)
			}
			adoptAssertNoDestructiveCall(t, mock)
			adoptAssertPending(t, mock, adoptAccSeededInvitation)
		})
	}
}

// TestAccIAMOrganizationUserResource_AdoptedPendingInvitationFollowThrough
// covers what Read does with an invitation adopted at create: accepted, a
// replacement invitation, and expiry with reinvite_if_expired false and true.
func TestAccIAMOrganizationUserResource_AdoptedPendingInvitationFollowThrough(t *testing.T) {
	t.Parallel()
	SkipIfNotAcceptanceTest(t)

	binDir := buildProviderBinaryForCLICheck(t)

	t.Run("accepted", func(t *testing.T) {
		server, mock := newMockOrganizationUserOriginServer(t, "")
		mock.seedPendingInvitation(adoptAccSeededInvitation, adoptAccEmail, "2099-01-01T00:00:00Z")
		workDir, cliConfig := writeCLIWorkspace(t, binDir, originTestConfig(server.URL, adoptAccEmail))
		run := func(args ...string) ([]tfApplyJSONLine, string, error) {
			out, err := runTerraformCLI(workDir, cliConfig, args...)
			return parseTFJSONLines(out), string(out), err
		}
		pmRunOK(t, run, "apply", "-auto-approve", "-json")

		// They accept and become a visible member.
		mock.acceptInvitation(adoptAccSeededInvitation)
		mock.mu.Lock()
		mock.memberEmail = adoptAccEmail
		mock.mu.Unlock()

		pmRunOK(t, run, "plan", "-detailed-exitcode", "-json")
		destroyLines := pmRunOK(t, run, "destroy", "-auto-approve", "-json")
		pmExpectWarning(t, destroyLines, "Organization Invitation Left Standing",
			"Terraform has no record of sending or importing the invitation for "+adoptAccEmail,
			"If it is still pending, it can still be accepted; if it was accepted, destroying this resource does not remove them from the organization.",
			"To withdraw a pending invitation, destroy the anyscale_iam_organization_invitation that owns it, or invalidate it from the Anyscale console.",
		)
		if strings.Contains(cliAllDiagnostics(destroyLines), adoptAccSeededInvitation) {
			t.Errorf("destroy diagnostics printed the invitation id:\n%s", cliAllDiagnostics(destroyLines))
		}
		adoptAssertNoDestructiveCall(t, mock)
		if got := mock.invitationPostCount(); got != 0 {
			t.Errorf("invitation POST attempts = %d, want 0", got)
		}
	})

	t.Run("replaced", func(t *testing.T) {
		server, mock := newMockOrganizationUserOriginServer(t, "")
		mock.seedPendingInvitation(adoptAccSeededInvitation, adoptAccEmail, "2099-01-01T00:00:00Z")
		run := cliDevWorkspace(t, originTestConfig(server.URL, adoptAccEmail))
		pmRunOK(t, run, "apply", "-auto-approve", "-json")

		// Another invitation replaces the adopted one; the old row expires.
		mock.expireInvitation(adoptAccSeededInvitation)
		mock.seedPendingInvitation(adoptAccReplacement, adoptAccEmail, "2099-01-01T00:00:00Z")

		pmRunOK(t, run, "plan", "-detailed-exitcode", "-json")
		destroyLines := pmRunOK(t, run, "destroy", "-auto-approve", "-json")
		pmExpectWarning(t, destroyLines, "Organization Invitation Left Standing",
			"Terraform has no record of sending or importing the invitation for "+adoptAccEmail,
			"If it is still pending, it can still be accepted; if it was accepted, destroying this resource does not remove them from the organization.",
			"To withdraw a pending invitation, destroy the anyscale_iam_organization_invitation that owns it, or invalidate it from the Anyscale console.",
		)
		adoptAssertNoDestructiveCall(t, mock)
		adoptAssertPending(t, mock, adoptAccReplacement)
		if got := mock.invitationPostCount(); got != 0 {
			t.Errorf("invitation POST attempts = %d, want 0", got)
		}
	})

	t.Run("expired_reinvite_false", func(t *testing.T) {
		server, mock := newMockOrganizationUserOriginServer(t, "")
		mock.seedPendingInvitation(adoptAccSeededInvitation, adoptAccEmail, "2099-01-01T00:00:00Z")
		run := cliDevWorkspace(t, originTestConfig(server.URL, adoptAccEmail))
		pmRunOK(t, run, "apply", "-auto-approve", "-json")

		mock.expireInvitation(adoptAccSeededInvitation)
		planLines := pmRunOK(t, run, "plan", "-detailed-exitcode", "-json")
		pmExpectWarning(t, planLines, "Organization Invitation Expired Without Being Accepted",
			"Nothing has been sent",
		)
		if strings.Contains(cliAllDiagnostics(planLines), adoptAccSeededInvitation) {
			t.Errorf("plan diagnostics printed the invitation id:\n%s", cliAllDiagnostics(planLines))
		}
		if got := mock.invitationPostCount(); got != 0 {
			t.Errorf("invitation POST attempts = %d, want 0 with reinvite_if_expired=false", got)
		}
		destroyLines := pmRunOK(t, run, "destroy", "-auto-approve", "-json")
		pmExpectWarning(t, destroyLines, "Organization Invitation Left Standing",
			"Terraform has no record of sending or importing the invitation for "+adoptAccEmail,
			"If it is still pending, it can still be accepted; if it was accepted, destroying this resource does not remove them from the organization.",
			"To withdraw a pending invitation, destroy the anyscale_iam_organization_invitation that owns it, or invalidate it from the Anyscale console.",
		)
		adoptAssertNoDestructiveCall(t, mock)
	})

	t.Run("expired_reinvite_true", func(t *testing.T) {
		server, mock := newMockOrganizationUserOriginServer(t, "")
		mock.seedPendingInvitation(adoptAccSeededInvitation, adoptAccEmail, "2099-01-01T00:00:00Z")
		run := cliDevWorkspace(t, adoptStatusConfig(server.URL, adoptAccEmail, true))
		pmRunOK(t, run, "apply", "-auto-approve", "-json")

		mock.expireInvitation(adoptAccSeededInvitation)
		// The refresh drops the lapsed resource, so the plan is a create.
		planLines, out, err := run("plan", "-detailed-exitcode", "-json")
		if err == nil {
			t.Fatalf("plan must show a create after a lapsed invitation with reinvite_if_expired=true:\n%s", out)
		}
		pmExpectWarning(t, planLines, "Organization Invitation Expired and Resource Dropped From State",
			"this resource has been dropped from state",
		)
		if got := mock.invitationPostCount(); got != 0 {
			t.Errorf("invitation POST attempts = %d, want 0 during plan", got)
		}
		applyLines := pmRunOK(t, run, "apply", "-auto-approve", "-json")
		if all := cliAllDiagnostics(applyLines); strings.Contains(all, "Organization Invitation Adopted") {
			t.Errorf("re-created lapsed resource adopted an expired invitation:\n%s", all)
		}
		if got := mock.invitationPostCount(); got != 1 {
			t.Errorf("invitation POST attempts = %d, want 1 after re-creating the lapsed resource", got)
		}
		pmRunOK(t, run, "plan", "-detailed-exitcode", "-json")
		pmRunOK(t, run, "destroy", "-auto-approve", "-json")
		eviction, invalidate, invited := mock.snapshot()
		if eviction {
			t.Error("destroy called the member-eviction endpoint")
		}
		if !invited || !invalidate {
			t.Errorf("want the new invitation sent and cancelled: invited=%v invalidate=%v", invited, invalidate)
		}
	})
}
