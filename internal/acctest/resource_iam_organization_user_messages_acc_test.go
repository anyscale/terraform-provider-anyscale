package acctest

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

const messagesAccEmail = "messages@example.com"

// messagesOriginProxy wraps the shared organization-user origin mock and can
// answer as a converted organization whose people filter hides an existing
// member, and can fail the collaborator list on a chosen call to exercise the
// destroy warning when the lookup fails.
//
// The hidden shape matches what a converted organization returns for a member
// this token cannot see: the email lookup is 200 with no results, the by-ID
// read is 404, and inviting them is refused with the already-member 400. The
// origin mock still holds them as a member throughout.
type messagesOriginProxy struct {
	mu          sync.Mutex
	hidden      bool
	failListAt  int // 1-based collaborator-list call number that starts failing; 0 disables
	listCalls   int
	postTries   int
	releaseRead int
	next        http.Handler
}

func newMessagesOrigin(t *testing.T, existingMemberEmail string) (*httptest.Server, *messagesOriginProxy, *mockOrganizationUserOriginServer) {
	t.Helper()
	originURL, origin := newMockOrganizationUserOriginServer(t, existingMemberEmail)
	// Keep the origin server alive for the proxy's lifetime; its own URL is not used.
	_ = originURL
	proxy := &messagesOriginProxy{next: http.HandlerFunc(origin.handle)}
	server := httptest.NewServer(proxy)
	t.Cleanup(server.Close)
	return server, proxy, origin
}

func (p *messagesOriginProxy) setHidden(hidden bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.hidden = hidden
}

func (p *messagesOriginProxy) failListFrom(call int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.failListAt = call
}

func (p *messagesOriginProxy) counts() (listCalls, postTries, releaseReads int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.listCalls, p.postTries, p.releaseRead
}

func (p *messagesOriginProxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	p.mu.Lock()
	hidden := p.hidden
	failAt := p.failListAt
	p.mu.Unlock()

	w.Header().Set("Content-Type", "application/json")
	path := r.URL.Path

	if r.Method == http.MethodGet && path == "/api/v2/iam_migration/release_state" {
		p.mu.Lock()
		p.releaseRead++
		p.mu.Unlock()
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = fmt.Fprint(w, `{"error":{"detail":"release state must not be read"}}`)
		return
	}

	if r.Method == http.MethodGet && path == "/api/v2/organization_collaborators/" {
		p.mu.Lock()
		p.listCalls++
		call := p.listCalls
		p.mu.Unlock()
		if hidden {
			_, _ = fmt.Fprint(w, `{"results":[],"metadata":{"total":0,"next_paging_token":null}}`)
			return
		}
		if failAt > 0 && call >= failAt {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = fmt.Fprint(w, `{"error":{"detail":"collaborator lookup failed"}}`)
			return
		}
	}

	if hidden && r.Method == http.MethodGet && strings.HasPrefix(path, "/api/v2/organization_collaborators/") {
		w.WriteHeader(http.StatusNotFound)
		_, _ = fmt.Fprint(w, `{"error":{"detail":"User not found in organization."}}`)
		return
	}

	if r.Method == http.MethodPost && path == "/api/v2/organization_invitations/" {
		p.mu.Lock()
		p.postTries++
		p.mu.Unlock()
		if hidden {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = fmt.Fprintf(w, `{"error":{"detail":"User with email %s is already a member of your organization."}}`, messagesAccEmail)
			return
		}
	}

	p.next.ServeHTTP(w, r)
}

func markOriginInvitationsAccepted(m *mockOrganizationUserOriginServer) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, inv := range m.invitations {
		at := "2026-02-01T00:00:00Z"
		inv.AcceptedAt = &at
	}
}

func assertHiddenMemberFixture(t *testing.T, serverURL, userID string) {
	t.Helper()
	resp, err := http.Get(serverURL + "/api/v2/organization_collaborators/?email=" + url.QueryEscape(messagesAccEmail))
	if err != nil {
		t.Fatalf("hidden member email lookup: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), `"results":[]`) {
		t.Errorf("hidden member email lookup = %d %s, want 200 with an empty results list", resp.StatusCode, body)
	}

	resp, err = http.Get(serverURL + "/api/v2/organization_collaborators/" + userID)
	if err != nil {
		t.Fatalf("hidden member by-ID read: %v", err)
	}
	body, _ = io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Errorf("hidden member by-ID read = %d %s, want 404", resp.StatusCode, body)
	}
}

func cliAllDiagnostics(lines []tfApplyJSONLine) string {
	return strings.Join(cliDiagnostics(lines, ""), "\n")
}

// TestAccIAMOrganizationUserResource_ReadWarnsNotVisibleAndDropsState proves
// the refresh warning reaches the CLI, keeps the existing drop from state, and
// makes no API write.
func TestAccIAMOrganizationUserResource_ReadWarnsNotVisibleAndDropsState(t *testing.T) {
	t.Parallel()
	SkipIfNotAcceptanceTest(t)

	server, proxy, origin := newMessagesOrigin(t, messagesAccEmail)
	const addr = "anyscale_iam_organization_user.test"
	run := cliDevWorkspace(t, originTestConfig(server.URL, messagesAccEmail))

	pmRunOK(t, run, "apply", "-auto-approve", "-json")
	_, listed, err := run("state", "list")
	if err != nil || !strings.Contains(listed, addr) {
		t.Fatalf("setup apply did not put %s in state: %v\n%s", addr, err, listed)
	}

	// The member is still in the organization, but the token can no longer see them.
	proxy.setHidden(true)
	assertHiddenMemberFixture(t, server.URL, origin.userID)

	lines := pmRunOK(t, run, "apply", "-refresh-only", "-auto-approve", "-json")
	pmExpectWarning(t, lines, "Organization User Not Found or Not Visible",
		messagesAccEmail+" was not found, or is not visible to this token, and has no pending invitation.",
		"If your configuration still declares them, the next apply tries to invite them.",
		"Delete the block if they left.",
	)
	all := strings.ToLower(cliAllDiagnostics(lines))
	for _, forbidden := range []string{"is no longer a member", "still has access", "still have access", "invite_origin_mock"} {
		if strings.Contains(all, forbidden) {
			t.Errorf("diagnostics must not say %q:\n%s", forbidden, all)
		}
	}

	_, listed, _ = run("state", "list")
	if strings.Contains(listed, addr) {
		t.Errorf("%s must still be removed from state on refresh, got:\n%s", addr, listed)
	}

	eviction, invalidate, invited := origin.snapshot()
	listCalls, posts, releaseReads := proxy.counts()
	if eviction || invalidate || invited || posts != 0 {
		t.Errorf("refresh made API writes: eviction=%v invalidate=%v invited=%v posts=%d", eviction, invalidate, invited, posts)
	}
	if listCalls == 0 {
		t.Error("the hidden email lookup did not run")
	}
	if releaseReads != 0 {
		t.Errorf("refresh read the release state %d times; this change must not read it", releaseReads)
	}
}

// TestAccIAMOrganizationUserResource_DestroyWarnsFromLookup drives destroy
// through the CLI so the warning text is actually served: member found keeps
// today's message, nobody found and hidden member use the unproven wording,
// and a failed lookup warns without failing the destroy. No branch makes an API
// write other than the lookup reads.
func TestAccIAMOrganizationUserResource_DestroyWarnsFromLookup(t *testing.T) {
	t.Parallel()
	SkipIfNotAcceptanceTest(t)

	const addr = "anyscale_iam_organization_user.test"

	type testCase struct {
		name          string
		stillMember   bool
		hidden        bool
		failListAt    int
		wantSummary   string
		wantDetail    []string
		forbidDetail  []string
		wantPostTries int
	}
	cases := []testCase{
		{
			name:          "member_found",
			stillMember:   true,
			wantSummary:   "Organization Member Left In Place",
			wantDetail:    []string{"accepted their invitation and is now a member of the organization", "they still have access"},
			forbidDetail:  []string{"invite_origin_mock"},
			wantPostTries: 1,
		},
		{
			name:          "nobody_found",
			wantSummary:   "Organization Member Not Found or Not Visible",
			wantDetail:    []string{"was not found, or is not visible to this token", "if they are still a member, they keep their access"},
			forbidDetail:  []string{"they still have access", "no longer", "have no access", "left the organization", "invite_origin_mock"},
			wantPostTries: 1,
		},
		{
			name:          "lookup_failed",
			failListAt:    3,
			wantSummary:   "Organization Membership Could Not Be Checked",
			wantDetail:    []string{"Destroying this resource removed no one from the organization.", "could not be checked", "If they are a member, they keep their access."},
			forbidDetail:  []string{"they still have access", "no longer", "have no access", "invite_origin_mock"},
			wantPostTries: 1,
		},
		{
			name:          "hidden_member_email_empty_by_id_404",
			stillMember:   true,
			hidden:        true,
			wantSummary:   "Organization Member Not Found or Not Visible",
			wantDetail:    []string{"was not found, or is not visible to this token", "if they are still a member, they keep their access"},
			forbidDetail:  []string{"they still have access", "no longer", "have no access", "left the organization", "invite_origin_mock"},
			wantPostTries: 1,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			server, proxy, origin := newMessagesOrigin(t, "")
			run := cliDevWorkspace(t, originTestConfig(server.URL, messagesAccEmail))

			pmRunOK(t, run, "apply", "-auto-approve", "-json")
			markOriginInvitationsAccepted(origin)
			if tc.stillMember {
				origin.mu.Lock()
				origin.memberEmail = messagesAccEmail
				origin.mu.Unlock()
			}
			if tc.hidden {
				proxy.setHidden(true)
				assertHiddenMemberFixture(t, server.URL, origin.userID)
			}
			if tc.failListAt > 0 {
				proxy.failListFrom(tc.failListAt)
			}

			lines := pmRunOK(t, run, "destroy", "-auto-approve", "-json")
			pmExpectWarning(t, lines, tc.wantSummary, tc.wantDetail...)
			all := strings.ToLower(cliAllDiagnostics(lines))
			for _, not := range append(tc.forbidDetail, "invite_origin_mock") {
				if strings.Contains(all, strings.ToLower(not)) {
					t.Errorf("diagnostics must not say %q:\n%s", not, all)
				}
			}
			if tc.hidden {
				origin.mu.Lock()
				stillMember := origin.memberEmail == messagesAccEmail
				origin.mu.Unlock()
				if !stillMember {
					t.Error("hidden-member fixture must keep the person as a member")
				}
			}

			_, listed, _ := run("state", "list")
			if strings.Contains(listed, addr) {
				t.Errorf("%s still in state after a successful destroy:\n%s", addr, listed)
			}

			eviction, invalidate, invited := origin.snapshot()
			_, posts, releaseReads := proxy.counts()
			if eviction || invalidate {
				t.Errorf("destroy made an API write: eviction=%v invalidate=%v", eviction, invalidate)
			}
			if !invited {
				t.Error("setup apply never created the invitation, so the accepted-invitation destroy path was not exercised")
			}
			if posts != tc.wantPostTries {
				t.Errorf("invitation POST attempts = %d, want %d (only the setup apply's invitation)", posts, tc.wantPostTries)
			}
			if releaseReads != 0 {
				t.Errorf("destroy read the release state %d times; this change must not read it", releaseReads)
			}
		})
	}
}

// TestAccIAMOrganizationUserResource_ImportedPendingInvitationCancelledOnDestroy
// pins that importing a pending invitation records ownership, so destroying the
// resource cancels that invitation. An invitation only found by a refresh's
// by-email recovery is left standing; import is different.
func TestAccIAMOrganizationUserResource_ImportedPendingInvitationCancelledOnDestroy(t *testing.T) {
	t.Parallel()
	SkipIfNotAcceptanceTest(t)

	const (
		addr       = "anyscale_iam_organization_user.test"
		importedID = "invite_origin_mock_imported"
	)
	server, origin := newMockOrganizationUserOriginServer(t, "")
	// A pending invitation sent outside Terraform, so import has one to find.
	origin.mu.Lock()
	origin.invitations[importedID] = &mockOriginInvitation{
		ID:        importedID,
		Email:     strings.ToLower(originTestInvitedEmail),
		ExpiresAt: "2099-01-01T00:00:00Z",
	}
	origin.mu.Unlock()

	run := cliDevWorkspace(t, originTestConfig(server.URL, originTestInvitedEmail))

	_, importOut, err := run("import", addr, originTestInvitedEmail)
	if err != nil {
		t.Fatalf("terraform import failed: %v\n%s", err, importOut)
	}
	if strings.Contains(importOut, importedID) {
		t.Errorf("import output printed the invitation id:\n%s", importOut)
	}
	if _, listed, err := run("state", "list"); err != nil || !strings.Contains(listed, addr) {
		t.Fatalf("import did not put %s in state: %v\n%s", addr, err, listed)
	}
	if eviction, invalidate, invited := origin.snapshot(); eviction || invalidate || invited {
		t.Fatalf("import made API writes: eviction=%v invalidate=%v invited=%v", eviction, invalidate, invited)
	}

	destroyLines := pmRunOK(t, run, "destroy", "-auto-approve", "-json")
	if text := strings.ToLower(cliAllDiagnostics(destroyLines)); strings.Contains(text, "invitation left standing") {
		t.Errorf("destroy treated the imported invitation as not owned:\n%s", text)
	}
	if _, listed, _ := run("state", "list"); strings.Contains(listed, addr) {
		t.Errorf("%s still in state after a successful destroy:\n%s", addr, listed)
	}

	eviction, invalidate, invited := origin.snapshot()
	if eviction {
		t.Error("destroy called the member-eviction endpoint")
	}
	if invited {
		t.Error("destroy sent an invitation; the fixture seeds one directly")
	}
	if !invalidate {
		t.Error("destroy did not cancel the imported pending invitation")
	}
	origin.mu.Lock()
	inv := origin.invitations[importedID]
	origin.mu.Unlock()
	if inv == nil || inv.ExpiresAt != "2020-01-01T00:00:00Z" {
		t.Errorf("imported invitation was not invalidated: %+v", inv)
	}
}

func clearOrganizationUserPrivateState(t *testing.T, workDir string) {
	t.Helper()
	statePath := filepath.Join(workDir, "terraform.tfstate")
	raw, err := os.ReadFile(statePath)
	if err != nil {
		t.Fatalf("reading state: %v", err)
	}
	var state map[string]any
	if err := json.Unmarshal(raw, &state); err != nil {
		t.Fatalf("parsing state: %v", err)
	}
	resources, _ := state["resources"].([]any)
	found := false
	for _, r := range resources {
		rm, _ := r.(map[string]any)
		if rm["type"] != "anyscale_iam_organization_user" || rm["name"] != "test" {
			continue
		}
		instances, _ := rm["instances"].([]any)
		if len(instances) == 0 {
			continue
		}
		inst, _ := instances[0].(map[string]any)
		// Terraform stores provider private state as base64 of the framework's
		// map[string][]byte JSON; "{}" is an empty map, so no membership key.
		inst["private"] = base64.StdEncoding.EncodeToString([]byte("{}"))
		found = true
	}
	if !found {
		t.Fatal("no anyscale_iam_organization_user.test in state")
	}
	out, err := json.Marshal(state)
	if err != nil {
		t.Fatalf("encoding state: %v", err)
	}
	if err := os.WriteFile(statePath, out, 0o600); err != nil {
		t.Fatalf("writing state: %v", err)
	}
}

// TestAccIAMOrganizationUserResource_RefreshRecoveryLeavesInvitationStanding
// starts with no membership record, lets a refresh find the pending invitation
// (which records origin imported), then destroys: no cancel call.
func TestAccIAMOrganizationUserResource_RefreshRecoveryLeavesInvitationStanding(t *testing.T) {
	t.Parallel()
	SkipIfNotAcceptanceTest(t)

	const addr = "anyscale_iam_organization_user.test"
	server, origin := newMockOrganizationUserOriginServer(t, "")
	workDir, cliConfigPath := writeCLIWorkspace(t, buildProviderBinaryForCLICheck(t), originTestConfig(server.URL, originTestInvitedEmail))
	run := func(args ...string) ([]tfApplyJSONLine, string, error) {
		out, err := runTerraformCLI(workDir, cliConfigPath, args...)
		return parseTFJSONLines(out), string(out), err
	}

	pmRunOK(t, run, "apply", "-auto-approve", "-json")
	if _, _, invited := origin.snapshot(); !invited {
		t.Fatal("setup apply did not send an invitation")
	}
	clearOrganizationUserPrivateState(t, workDir)

	pmRunOK(t, run, "apply", "-refresh-only", "-auto-approve", "-json")

	destroyLines := pmRunOK(t, run, "destroy", "-auto-approve", "-json")
	pmExpectWarning(t, destroyLines, "Organization Invitation Left Standing",
		"Terraform has no record of sending or importing the invitation for "+originTestInvitedEmail+", so destroying this resource did not cancel it.",
		"If it is still pending, it can still be accepted; if it was accepted, destroying this resource does not remove them from the organization.",
		"To withdraw a pending invitation, destroy the anyscale_iam_organization_invitation that owns it, or invalidate it from the Anyscale console.",
	)
	if text := strings.ToLower(cliAllDiagnostics(destroyLines)); strings.Contains(text, "did not send") || strings.Contains(text, "keep their access") {
		t.Errorf("left-standing warning must not say did not send or keep their access:\n%s", text)
	}
	if _, invalidate, _ := origin.snapshot(); invalidate {
		t.Error("destroy cancelled an invitation Read recovered without a record of sending it")
	}
	origin.mu.Lock()
	for id, inv := range origin.invitations {
		if inv.ExpiresAt != "2099-01-01T00:00:00Z" {
			t.Errorf("invitation %s was invalidated: expires_at=%s", id, inv.ExpiresAt)
		}
	}
	origin.mu.Unlock()
	if _, listed, _ := run("state", "list"); strings.Contains(listed, addr) {
		t.Errorf("%s still in state after a successful destroy:\n%s", addr, listed)
	}
}

// TestAccIAMOrganizationUserResource_ReplacementInvitationCancelledOnDestroy
// replaces a recorded invitation with a newer pending one, lets a refresh take
// over the replacement, then destroys: the replacement is cancelled.
func TestAccIAMOrganizationUserResource_ReplacementInvitationCancelledOnDestroy(t *testing.T) {
	t.Parallel()
	SkipIfNotAcceptanceTest(t)

	const addr = "anyscale_iam_organization_user.test"
	const replacementID = "invite_origin_mock_replacement"
	server, origin := newMockOrganizationUserOriginServer(t, "")
	run := cliDevWorkspace(t, originTestConfig(server.URL, originTestInvitedEmail))

	pmRunOK(t, run, "apply", "-auto-approve", "-json")

	origin.mu.Lock()
	var originalID string
	for id := range origin.invitations {
		originalID = id
	}
	if originalID == "" {
		origin.mu.Unlock()
		t.Fatal("setup apply did not record an invitation")
	}
	origin.invitations[originalID].ExpiresAt = "2020-01-01T00:00:00Z"
	origin.invitations[replacementID] = &mockOriginInvitation{
		ID:        replacementID,
		Email:     strings.ToLower(originTestInvitedEmail),
		ExpiresAt: "2099-01-01T00:00:00Z",
	}
	origin.mu.Unlock()

	refreshLines := pmRunOK(t, run, "apply", "-refresh-only", "-auto-approve", "-json")
	if text := strings.ToLower(cliAllDiagnostics(refreshLines)); strings.Contains(text, "dropped from state") || strings.Contains(text, "expired without being accepted") {
		t.Errorf("refresh treated a replaced invitation as lapsed:\n%s", text)
	}

	destroyLines := pmRunOK(t, run, "destroy", "-auto-approve", "-json")
	if text := strings.ToLower(cliAllDiagnostics(destroyLines)); strings.Contains(text, "invitation left standing") {
		t.Errorf("destroy left the replacement invitation standing:\n%s", text)
	}

	origin.mu.Lock()
	replacement := origin.invitations[replacementID]
	origin.mu.Unlock()
	if replacement == nil || replacement.ExpiresAt != "2020-01-01T00:00:00Z" {
		t.Errorf("destroy did not cancel the replacement invitation: %+v", replacement)
	}
	if _, invalidate, _ := origin.snapshot(); !invalidate {
		t.Error("destroy did not call the invitation invalidate endpoint")
	}
	if _, listed, _ := run("state", "list"); strings.Contains(listed, addr) {
		t.Errorf("%s still in state after a successful destroy:\n%s", addr, listed)
	}
}

// TestAccIAMOrganizationUserResource_CreateHiddenMemberAlreadyMember400 proves
// the corrected 400 text reaches the CLI for a hidden member, no invitation is
// created, and the only write attempted is the same invitation POST Create made
// before this change.
func TestAccIAMOrganizationUserResource_CreateHiddenMemberAlreadyMember400(t *testing.T) {
	t.Parallel()
	SkipIfNotAcceptanceTest(t)

	server, proxy, origin := newMessagesOrigin(t, messagesAccEmail)
	const addr = "anyscale_iam_organization_user.test"
	run := cliDevWorkspace(t, originTestConfig(server.URL, messagesAccEmail))
	proxy.setHidden(true)
	assertHiddenMemberFixture(t, server.URL, origin.userID)

	lines, out, err := run("apply", "-auto-approve", "-json")
	if err == nil {
		t.Fatalf("apply for a hidden member must fail with the already-member 400:\n%s", out)
	}
	errorsOut := cliDiagnostics(lines, "error")
	var detail string
	for _, e := range errorsOut {
		if strings.Contains(e, "Email Already Belongs to an Organization Member") {
			detail = e
		}
	}
	if detail == "" {
		t.Fatalf("missing Email Already Belongs to an Organization Member error; got:\n%s", strings.Join(errorsOut, "\n"))
	}
	for _, want := range []string{
		messagesAccEmail + " is already a member of the organization, but this token may not be able to see them in the member list",
		"example in an organization converted to role bindings",
		"No invitation was sent.",
		"Re-running the apply adopts them only if this token can see them.",
	} {
		if !strings.Contains(detail, want) {
			t.Errorf("error detail missing %q:\n%s", want, detail)
		}
	}
	for _, forbidden := range []string{
		"Re-run the apply: the membership check will find them and adopt them",
		"became a member in between",
	} {
		if strings.Contains(detail, forbidden) {
			t.Errorf("error detail must not say %q:\n%s", forbidden, detail)
		}
	}
	if strings.Contains(cliAllDiagnostics(lines), "invite_origin_mock") {
		t.Errorf("diagnostics printed the invitation id:\n%s", cliAllDiagnostics(lines))
	}

	_, listed, _ := run("state", "list")
	if strings.Contains(listed, addr) {
		t.Errorf("%s must not be in state after the failed create:\n%s", addr, listed)
	}

	eviction, invalidate, invited := origin.snapshot()
	_, posts, releaseReads := proxy.counts()
	if eviction || invalidate || invited {
		t.Errorf("failed create made an unexpected write: eviction=%v invalidate=%v invited=%v", eviction, invalidate, invited)
	}
	if posts != 1 {
		t.Errorf("invitation POST attempts = %d, want 1 (Create still attempts the invitation as before)", posts)
	}
	if releaseReads != 0 {
		t.Errorf("create read the release state %d times; this change must not read it", releaseReads)
	}
	origin.mu.Lock()
	stillMember := origin.memberEmail == messagesAccEmail
	origin.mu.Unlock()
	if !stillMember {
		t.Error("hidden-member fixture must keep the person as a member")
	}
}
