package provider

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

const (
	adoptTestEmail             = "adopt.pending@example.com"
	adoptSecretInvitationID    = "inv_adopt_secret_do_not_print"
	adoptReplacementInvitation = "inv_adopt_replacement_secret"
)

type adoptMockMember struct {
	identityID string
	userID     string
	email      string
}

type adoptMockInvitation struct {
	ID         string
	Email      string
	ExpiresAt  string
	AcceptedAt *string
}

type adoptMockServer struct {
	mu sync.Mutex

	listStatus    int
	listErrorBody string
	listRawBody   string
	listDrop      bool
	postDrop      bool
	postStatus    int
	postErrorBody string
	ssoMode       string
	member        *adoptMockMember
	invitations   map[string]*adoptMockInvitation
	nextID        int

	invitationPosts    int
	createdInvitations int
	invalidations      int
	memberDeletes      int
	userinfoReads      int
}

func newAdoptMockServer(t *testing.T) (*httptest.Server, *adoptMockServer) {
	t.Helper()
	s := &adoptMockServer{invitations: map[string]*adoptMockInvitation{}}
	server := httptest.NewServer(http.HandlerFunc(s.handle))
	t.Cleanup(server.Close)
	return server, s
}

func (s *adoptMockServer) seedInvitation(id, email, expiresAt string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.invitations[id] = &adoptMockInvitation{ID: id, Email: strings.ToLower(email), ExpiresAt: expiresAt}
}

func (s *adoptMockServer) acceptInvitation(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	at := "2026-02-01T00:00:00Z"
	if inv, ok := s.invitations[id]; ok {
		inv.AcceptedAt = &at
	}
}

func (s *adoptMockServer) setListStatus(status int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.listStatus = status
}

func (s *adoptMockServer) setListErrorBody(body string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.listErrorBody = body
}

func (s *adoptMockServer) setListRawBody(body string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.listRawBody = body
}

func (s *adoptMockServer) setListDrop() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.listDrop = true
}

func (s *adoptMockServer) setPostDrop() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.postDrop = true
}

func (s *adoptMockServer) setPostFailure(status int, body string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.postStatus = status
	s.postErrorBody = body
}

func (s *adoptMockServer) setSSOMode(mode string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ssoMode = mode
}

func (s *adoptMockServer) userinfoReadCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.userinfoReads
}

func (s *adoptMockServer) counts() (posts, created, invalidations, memberDeletes int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.invitationPosts, s.createdInvitations, s.invalidations, s.memberDeletes
}

func (s *adoptMockServer) invitation(id string) (adoptMockInvitation, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	inv, ok := s.invitations[id]
	if !ok {
		return adoptMockInvitation{}, false
	}
	copied := *inv
	if inv.AcceptedAt != nil {
		at := *inv.AcceptedAt
		copied.AcceptedAt = &at
	}
	return copied, true
}

func (s *adoptMockServer) handle(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	path := r.URL.Path

	switch {
	case r.Method == http.MethodGet && path == "/api/v2/userinfo/":
		s.userinfoReads++
		mode := s.ssoMode
		if mode == "" {
			mode = "off"
		}
		_, _ = fmt.Fprintf(w, `{"result":{"organizations":[{"sso_mode":%q}]}}`, mode)

	case r.Method == http.MethodGet && path == "/api/v2/organization_collaborators/":
		results := []OrganizationCollaboratorResult{}
		wanted := r.URL.Query().Get("email")
		if s.member != nil && (wanted == "" || strings.EqualFold(wanted, s.member.email)) {
			results = append(results, s.memberResult())
		}
		resp := OrganizationCollaboratorsListResponse{Results: results}
		resp.Metadata.Total = len(results)
		_ = json.NewEncoder(w).Encode(resp)

	case r.Method == http.MethodGet && s.member != nil &&
		path == "/api/v2/organization_collaborators/"+s.member.userID:
		userID := s.member.userID
		baseRole := "collaborator"
		_ = json.NewEncoder(w).Encode(OrganizationCollaboratorSingularResponse{Result: OrganizationCollaboratorResult{
			ID: s.member.identityID, UserID: &userID, Email: strings.ToLower(s.member.email),
			Name: strPtr("Adopt Mock Person"), PermissionLevel: "collaborator", BaseRole: &baseRole,
			AdditionalRoles: []string{}, CreatedAt: "2026-01-01T00:00:00Z",
		}})

	case r.Method == http.MethodGet && path == "/api/v2/organization_invitations/":
		if s.listDrop {
			panic(http.ErrAbortHandler)
		}
		if s.listStatus != 0 {
			w.WriteHeader(s.listStatus)
			if s.listErrorBody != "" {
				_, _ = fmt.Fprint(w, s.listErrorBody)
			} else {
				_, _ = fmt.Fprintf(w, `{"error":{"detail":"pending invitation list failed with %d"}}`, s.listStatus)
			}
			return
		}
		if s.listRawBody != "" {
			w.WriteHeader(http.StatusOK)
			_, _ = fmt.Fprint(w, s.listRawBody)
			return
		}
		wanted := r.URL.Query().Get("email")
		now := time.Now().UTC()
		results := []map[string]any{}
		for _, inv := range s.invitations {
			if wanted != "" && !strings.EqualFold(inv.Email, wanted) {
				continue
			}
			// The real list endpoint returns only live, unaccepted rows.
			if !adoptInvitationIsPending(inv, now) {
				continue
			}
			results = append(results, adoptInvitationPayload(inv))
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"results":  results,
			"metadata": map[string]any{"total": len(results), "next_paging_token": nil},
		})

	case r.Method == http.MethodPost && path == "/api/v2/organization_invitations/":
		s.invitationPosts++
		if s.postDrop {
			panic(http.ErrAbortHandler)
		}
		var req struct {
			Email string `json:"email"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		if s.postStatus != 0 {
			w.WriteHeader(s.postStatus)
			if s.postErrorBody != "" {
				_, _ = fmt.Fprint(w, s.postErrorBody)
			} else {
				_, _ = fmt.Fprint(w, `{"error":{"detail":"invitation create failed"}}`)
			}
			return
		}
		now := time.Now().UTC()
		for _, existing := range s.invitations {
			if strings.EqualFold(existing.Email, req.Email) && adoptInvitationIsPending(existing, now) {
				existing.ExpiresAt = "2020-01-01T00:00:00Z"
			}
		}
		s.nextID++
		s.createdInvitations++
		id := fmt.Sprintf("inv_adopt_sent_%d", s.nextID)
		inv := &adoptMockInvitation{
			ID:        id,
			Email:     strings.ToLower(req.Email),
			ExpiresAt: "2099-01-01T00:00:00Z",
		}
		s.invitations[id] = inv
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]any{"result": adoptInvitationPayload(inv)})

	case r.Method == http.MethodPost && strings.HasSuffix(path, "/invalidate"):
		s.invalidations++
		id := strings.TrimSuffix(strings.TrimPrefix(path, "/api/v2/organization_invitations/"), "/invalidate")
		if inv, ok := s.invitations[id]; ok {
			inv.ExpiresAt = "2020-01-01T00:00:00Z"
		}
		w.WriteHeader(http.StatusAccepted)
		_, _ = fmt.Fprint(w, `{"result":{}}`)

	case r.Method == http.MethodGet && strings.HasPrefix(path, "/api/v2/organization_invitations/"):
		id := strings.TrimPrefix(path, "/api/v2/organization_invitations/")
		inv, ok := s.invitations[id]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			_, _ = fmt.Fprint(w, `{"error":{"detail":"invitation not found"}}`)
			return
		}
		w.WriteHeader(http.StatusOK)
		_ = json.NewEncoder(w).Encode(map[string]any{"result": adoptInvitationPayload(inv)})

	case r.Method == http.MethodDelete && strings.HasPrefix(path, "/api/v2/organization_collaborators/"):
		s.memberDeletes++
		w.WriteHeader(http.StatusNoContent)

	default:
		w.WriteHeader(http.StatusNotFound)
		_, _ = fmt.Fprintf(w, `{"error":{"detail":"unexpected %s %s"}}`, r.Method, path)
	}
}

func adoptInvitationIsPending(inv *adoptMockInvitation, now time.Time) bool {
	if inv.AcceptedAt != nil {
		return false
	}
	expires, err := time.Parse(time.RFC3339, inv.ExpiresAt)
	if err != nil {
		return false
	}
	return expires.After(now)
}

func (s *adoptMockServer) memberResult() OrganizationCollaboratorResult {
	userID := s.member.userID
	baseRole := "collaborator"
	return OrganizationCollaboratorResult{
		ID:              s.member.identityID,
		UserID:          &userID,
		Email:           strings.ToLower(s.member.email),
		Name:            strPtr("Adopt Mock Person"),
		PermissionLevel: "collaborator",
		BaseRole:        &baseRole,
		AdditionalRoles: []string{},
		CreatedAt:       "2026-01-01T00:00:00Z",
	}
}

func adoptInvitationPayload(inv *adoptMockInvitation) map[string]any {
	return map[string]any{
		"id":              inv.ID,
		"email":           inv.Email,
		"organization_id": "org_adopt_mock",
		"created_at":      "2026-01-01T00:00:00Z",
		"expires_at":      inv.ExpiresAt,
		"accepted_at":     inv.AcceptedAt,
	}
}

func runAdoptCreate(t *testing.T, r *OrganizationUserResource, email string) (OrganizationUserResourceModel, diag.Diagnostics) {
	t.Helper()
	return runOrgUserCreate(t, r, OrganizationUserResourceModel{
		Email:             types.StringValue(email),
		ReinviteIfExpired: types.BoolValue(false),
	})
}

func newAdoptTestResource(serverURL string) *OrganizationUserResource {
	client := NewClientWithToken(serverURL, "test-token")
	client.SetRetrySleep(func(context.Context, time.Duration) error { return nil })
	return &OrganizationUserResource{client: client}
}

// TestOrganizationUserCreate_AdoptsPendingInvitationWithoutSending pins the
// behavior: a pending invitation is adopted, no POST is made, the warning says
// no email was sent and leaves the existing invitation and its link unchanged,
// and the invitation id stays out of diagnostics.
func TestOrganizationUserCreate_AdoptsPendingInvitationWithoutSending(t *testing.T) {
	httpServer, mock := newAdoptMockServer(t)
	mock.seedInvitation(adoptSecretInvitationID, adoptTestEmail, "2099-01-01T00:00:00Z")
	r := &OrganizationUserResource{client: NewClientWithToken(httpServer.URL, "test-token")}

	out, diags := runAdoptCreate(t, r, adoptTestEmail)
	if diags.HasError() {
		t.Fatalf("adopting a pending invitation must succeed: %v", diagsText(diags))
	}
	warnings := diags.Warnings()
	if len(warnings) != 1 || warnings[0].Summary() != "Organization Invitation Adopted" {
		t.Fatalf("warnings = %v, want one Organization Invitation Adopted warning", diagsText(diags))
	}
	detail := warnings[0].Detail()
	for _, want := range []string{
		"pending invitation already existed for " + adoptTestEmail,
		"sent no email",
		"Adopting leaves the existing invitation and its link unchanged",
		"Destroying this resource leaves the invitation standing",
	} {
		if !strings.Contains(detail, want) {
			t.Errorf("warning detail missing %q:\n%s", want, detail)
		}
	}
	requireNoDiagnosticText(t, diags, adoptSecretInvitationID, "did not send", "still works", "keeps working")
	if out.Email.ValueString() != adoptTestEmail {
		t.Errorf("email = %q, want %q", out.Email.ValueString(), adoptTestEmail)
	}
	if !out.UserID.IsNull() || !out.IdentityID.IsNull() || !out.Name.IsNull() || !out.CreatedAt.IsNull() {
		t.Errorf("member identity fields must be null for a pending invitation: user_id=%v identity_id=%v name=%v created_at=%v",
			out.UserID, out.IdentityID, out.Name, out.CreatedAt)
	}

	posts, created, invalidations, memberDeletes := mock.counts()
	if posts != 0 || created != 0 {
		t.Errorf("invitation POSTs = %d, created = %d; want 0 and 0 when adopting", posts, created)
	}
	if invalidations != 0 || memberDeletes != 0 {
		t.Errorf("unexpected writes: invalidations=%d memberDeletes=%d", invalidations, memberDeletes)
	}
}

func TestOrganizationUserCreate_InvitesWhenNoPendingInvitation(t *testing.T) {
	httpServer, mock := newAdoptMockServer(t)
	r := &OrganizationUserResource{client: NewClientWithToken(httpServer.URL, "test-token")}

	out, diags := runAdoptCreate(t, r, adoptTestEmail)
	if diags.HasError() {
		t.Fatalf("inviting with no pending invitation must succeed: %v", diagsText(diags))
	}
	if got := len(diags.Warnings()); got != 0 {
		t.Errorf("warnings = %d, want none when no pending invitation exists:\n%s", got, diagsText(diags))
	}
	if out.Email.ValueString() != adoptTestEmail {
		t.Errorf("email = %q, want %q", out.Email.ValueString(), adoptTestEmail)
	}
	posts, created, invalidations, memberDeletes := mock.counts()
	if posts != 1 || created != 1 {
		t.Errorf("invitation POSTs = %d, created = %d; want 1 and 1", posts, created)
	}
	if invalidations != 0 || memberDeletes != 0 {
		t.Errorf("unexpected writes: invalidations=%d memberDeletes=%d", invalidations, memberDeletes)
	}
}

func TestOrganizationUserCreate_WarnsAndInvitesWhenPendingListForbidden(t *testing.T) {
	httpServer, mock := newAdoptMockServer(t)
	mock.setListStatus(http.StatusForbidden)
	mock.seedInvitation(adoptSecretInvitationID, adoptTestEmail, "2099-01-01T00:00:00Z")
	r := &OrganizationUserResource{client: NewClientWithToken(httpServer.URL, "test-token")}

	_, diags := runAdoptCreate(t, r, adoptTestEmail)
	if diags.HasError() {
		t.Fatalf("a 403 from the pending list must warn and invite, not fail: %v", diagsText(diags))
	}
	warnings := diags.Warnings()
	if len(warnings) != 1 || warnings[0].Summary() != "Could Not Check for an Existing Organization Invitation" {
		t.Fatalf("warnings = %v, want one Could Not Check for an Existing Organization Invitation warning", diagsText(diags))
	}
	detail := warnings[0].Detail()
	for _, want := range []string{
		"HTTP 403",
		"could not check whether " + adoptTestEmail + " already had one",
		"its link no longer works",
	} {
		if !strings.Contains(detail, want) {
			t.Errorf("warning detail missing %q:\n%s", want, detail)
		}
	}
	requireNoDiagnosticText(t, diags, adoptSecretInvitationID)
	if inv, ok := mock.invitation(adoptSecretInvitationID); !ok || inv.ExpiresAt != "2020-01-01T00:00:00Z" {
		t.Errorf("seeded invitation should have been invalidated by the new POST, got ok=%v inv=%+v", ok, inv)
	}
	posts, created, _, _ := mock.counts()
	if posts != 1 || created != 1 {
		t.Errorf("invitation POSTs = %d, created = %d; want 1 and 1 on the 403 fallback", posts, created)
	}
}

func TestOrganizationUserCreate_StopsWhenPendingListFails(t *testing.T) {
	const errorSentinel = "inv_error_body_sentinel_secret"
	for _, tc := range []struct {
		name        string
		status      int
		wantDetails []string
	}{
		{name: "400", status: http.StatusBadRequest},
		{name: "401", status: http.StatusUnauthorized},
		{name: "404", status: http.StatusNotFound},
		{name: "429_retried", status: http.StatusTooManyRequests, wantDetails: []string{"after 3 attempts", "re-run the command"}},
		{name: "500", status: http.StatusInternalServerError},
	} {
		t.Run(tc.name, func(t *testing.T) {
			httpServer, mock := newAdoptMockServer(t)
			mock.setListStatus(tc.status)
			mock.setListErrorBody(fmt.Sprintf(`{"error":{"detail":"failed for invitation %s"}}`, errorSentinel))
			mock.seedInvitation(adoptSecretInvitationID, adoptTestEmail, "2099-01-01T00:00:00Z")
			r := newAdoptTestResource(httpServer.URL)

			_, diags := runAdoptCreate(t, r, adoptTestEmail)
			if !diags.HasError() {
				t.Fatalf("a %d from the pending list must stop before sending; got diagnostics: %s", tc.status, diagsText(diags))
			}
			text := diagsText(diags)
			wants := append([]string{
				"Could Not Check Pending Organization Invitations",
				"Failed to check whether " + adoptTestEmail + " already has a pending invitation before inviting them:",
				fmt.Sprintf("HTTP status %d", tc.status),
				"No invitation was sent.",
			}, tc.wantDetails...)
			for _, want := range wants {
				if !strings.Contains(text, want) {
					t.Errorf("error missing %q:\n%s", want, text)
				}
			}
			requireNoDiagnosticText(t, diags, adoptSecretInvitationID, errorSentinel, "failed for invitation")
			posts, created, invalidations, memberDeletes := mock.counts()
			if posts != 0 || created != 0 {
				t.Errorf("invitation POSTs = %d, created = %d; want 0 and 0 when the check fails", posts, created)
			}
			if invalidations != 0 || memberDeletes != 0 {
				t.Errorf("unexpected writes: invalidations=%d memberDeletes=%d", invalidations, memberDeletes)
			}
			if inv, ok := mock.invitation(adoptSecretInvitationID); !ok || inv.ExpiresAt != "2099-01-01T00:00:00Z" {
				t.Errorf("seeded pending invitation must be untouched, got ok=%v inv=%+v", ok, inv)
			}
		})
	}
}

func TestOrganizationUserCreate_StopsWhenPendingListConnectionDropped(t *testing.T) {
	httpServer, mock := newAdoptMockServer(t)
	mock.setListDrop()
	mock.seedInvitation(adoptSecretInvitationID, adoptTestEmail, "2099-01-01T00:00:00Z")
	r := newAdoptTestResource(httpServer.URL)

	_, diags := runAdoptCreate(t, r, adoptTestEmail)
	if !diags.HasError() {
		t.Fatalf("a dropped pending-list connection must stop before sending; got diagnostics: %s", diagsText(diags))
	}
	text := diagsText(diags)
	for _, want := range []string{
		"Could Not Check Pending Organization Invitations",
		"Failed to check whether " + adoptTestEmail + " already has a pending invitation before inviting them:",
		"No invitation was sent.",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("error missing %q:\n%s", want, text)
		}
	}
	requireNoDiagnosticText(t, diags, adoptSecretInvitationID, "HTTP status")
	posts, created, invalidations, memberDeletes := mock.counts()
	if posts != 0 || created != 0 {
		t.Errorf("invitation POSTs = %d, created = %d; want 0 and 0 when the check fails", posts, created)
	}
	if invalidations != 0 || memberDeletes != 0 {
		t.Errorf("unexpected writes: invalidations=%d memberDeletes=%d", invalidations, memberDeletes)
	}
	if inv, ok := mock.invitation(adoptSecretInvitationID); !ok || inv.ExpiresAt != "2099-01-01T00:00:00Z" {
		t.Errorf("seeded pending invitation must be untouched, got ok=%v inv=%+v", ok, inv)
	}
}

func TestOrganizationUserCreate_MemberWinsOverPendingInvitation(t *testing.T) {
	httpServer, mock := newAdoptMockServer(t)
	mock.mu.Lock()
	mock.member = &adoptMockMember{identityID: "ide_adopt_member", userID: "usr_adopt_member", email: adoptTestEmail}
	mock.mu.Unlock()
	mock.seedInvitation(adoptSecretInvitationID, adoptTestEmail, "2099-01-01T00:00:00Z")
	r := &OrganizationUserResource{client: NewClientWithToken(httpServer.URL, "test-token")}

	out, diags := runAdoptCreate(t, r, adoptTestEmail)
	if diags.HasError() {
		t.Fatalf("adopting an existing member must succeed: %v", diagsText(diags))
	}
	if got := len(diags.Warnings()); got != 0 {
		t.Errorf("warnings = %d, want none: the member is adopted, not the pending invitation:\n%s", got, diagsText(diags))
	}
	requireNoDiagnosticText(t, diags, "Organization Invitation Adopted")
	if out.IdentityID.ValueString() != "ide_adopt_member" || out.UserID.ValueString() != "usr_adopt_member" {
		t.Errorf("member identity = (%q, %q), want (ide_adopt_member, usr_adopt_member)",
			out.IdentityID.ValueString(), out.UserID.ValueString())
	}
	posts, created, invalidations, memberDeletes := mock.counts()
	if posts != 0 || created != 0 || invalidations != 0 || memberDeletes != 0 {
		t.Errorf("unexpected writes: posts=%d created=%d invalidations=%d memberDeletes=%d", posts, created, invalidations, memberDeletes)
	}
	if inv, ok := mock.invitation(adoptSecretInvitationID); !ok || inv.ExpiresAt != "2099-01-01T00:00:00Z" || inv.AcceptedAt != nil {
		t.Errorf("pending invitation must be untouched, got ok=%v inv=%+v", ok, inv)
	}
}

func TestOrganizationUserCreate_MixedCaseEmailAdoptsLowercaseInvitation(t *testing.T) {
	const configured = "Adopt.Pending@Example.com"
	httpServer, mock := newAdoptMockServer(t)
	mock.seedInvitation(adoptSecretInvitationID, adoptTestEmail, "2099-01-01T00:00:00Z")
	r := &OrganizationUserResource{client: NewClientWithToken(httpServer.URL, "test-token")}

	out, diags := runAdoptCreate(t, r, configured)
	if diags.HasError() {
		t.Fatalf("adopting a lowercase pending invitation with mixed-case config must succeed: %v", diagsText(diags))
	}
	warnings := diags.Warnings()
	if len(warnings) != 1 || warnings[0].Summary() != "Organization Invitation Adopted" {
		t.Fatalf("warnings = %v, want one Organization Invitation Adopted warning", diagsText(diags))
	}
	if out.Email.ValueString() != configured || out.ID.ValueString() != configured {
		t.Errorf("state email/id = (%q, %q), want configured casing %q", out.Email.ValueString(), out.ID.ValueString(), configured)
	}
	posts, created, _, _ := mock.counts()
	if posts != 0 || created != 0 {
		t.Errorf("invitation POSTs = %d, created = %d; want 0 and 0 when adopting", posts, created)
	}
	if inv, ok := mock.invitation(adoptSecretInvitationID); !ok || inv.ExpiresAt != "2099-01-01T00:00:00Z" || inv.AcceptedAt != nil {
		t.Errorf("pending invitation must be untouched, got ok=%v inv=%+v", ok, inv)
	}
}

func TestOrganizationUserCreate_StopsWhenPendingListMalformed(t *testing.T) {
	const inconsistentID = "inv_inconsistent_secret"
	blankEmailRow := `{"results":[{"id":"inv_blank_row","email":"","organization_id":"org_adopt_mock",` +
		`"created_at":"2026-01-01T00:00:00Z","expires_at":"2099-01-01T00:00:00Z"}],` +
		`"metadata":{"total":1,"next_paging_token":null}}`
	rowWithoutID := fmt.Sprintf(`{"results":[{"email":%q,"organization_id":"org_adopt_mock",`+
		`"created_at":"2026-01-01T00:00:00Z","expires_at":"2099-01-01T00:00:00Z"}],`+
		`"metadata":{"total":1,"next_paging_token":null}}`, adoptTestEmail)
	matchingRow := fmt.Sprintf(`{"id":%q,"email":%q,"organization_id":"org_adopt_mock",`+
		`"created_at":"2026-01-01T00:00:00Z","expires_at":"2099-01-01T00:00:00Z","accepted_at":null}`,
		inconsistentID, adoptTestEmail)
	blankEmailOtherRow := `{"id":"inv_blank_other_secret","email":"","organization_id":"org_adopt_mock",` +
		`"created_at":"2026-01-01T00:00:00Z","expires_at":"2099-01-01T00:00:00Z","accepted_at":null}`
	secondMatchRow := fmt.Sprintf(`{"id":"inv_second_match_secret","email":%q,"organization_id":"org_adopt_mock",`+
		`"created_at":"2026-01-01T00:00:00Z","expires_at":"2099-01-01T00:00:00Z","accepted_at":null}`,
		adoptTestEmail)
	acceptedMatchRow := fmt.Sprintf(`{"id":%q,"email":%q,"organization_id":"org_adopt_mock",`+
		`"created_at":"2026-01-01T00:00:00Z","expires_at":"2099-01-01T00:00:00Z","accepted_at":"2026-02-01T00:00:00Z"}`,
		inconsistentID, adoptTestEmail)
	inconsistentCases := []struct {
		name string
		body string
	}{
		{name: "missing_results", body: `{"metadata":{"total":0,"next_paging_token":null}}`},
		{name: "null_results", body: `{"results":null,"metadata":{"total":0,"next_paging_token":null}}`},
		{name: "invalid_json", body: `not-json`},
		{name: "blank_email_row", body: blankEmailRow},
		{name: "matching_row_without_id", body: rowWithoutID},
		{name: "matching_plus_null_row", body: `{"results":[` + matchingRow + `,null],"metadata":{"total":2,"next_paging_token":null}}`},
		{name: "matching_plus_blank_email_row", body: `{"results":[` + matchingRow + `,` + blankEmailOtherRow + `],"metadata":{"total":2,"next_paging_token":null}}`},
		{name: "matching_plus_blank_id_row", body: fmt.Sprintf(`{"results":[%s,{"id":"","email":"other@example.com","organization_id":"org_adopt_mock","created_at":"2026-01-01T00:00:00Z","expires_at":"2099-01-01T00:00:00Z"}],"metadata":{"total":2,"next_paging_token":null}}`, matchingRow)},
		{name: "two_matching_rows", body: `{"results":[` + matchingRow + `,` + secondMatchRow + `],"metadata":{"total":2,"next_paging_token":null}}`},
		{name: "matching_already_accepted", body: `{"results":[` + acceptedMatchRow + `],"metadata":{"total":1,"next_paging_token":null}}`},
		{name: "different_address_row_without_id", body: `{"results":[{"email":"other@example.com","organization_id":"org_adopt_mock","created_at":"2026-01-01T00:00:00Z","expires_at":"2099-01-01T00:00:00Z"}],"metadata":{"total":1,"next_paging_token":null}}`},
	}

	for _, tc := range inconsistentCases {
		t.Run(tc.name, func(t *testing.T) {
			httpServer, mock := newAdoptMockServer(t)
			mock.setListRawBody(tc.body)
			mock.seedInvitation(adoptSecretInvitationID, adoptTestEmail, "2099-01-01T00:00:00Z")
			r := &OrganizationUserResource{client: NewClientWithToken(httpServer.URL, "test-token")}

			_, diags := runAdoptCreate(t, r, adoptTestEmail)
			if !diags.HasError() {
				t.Fatalf("a malformed pending-invitation answer must stop before sending; got: %s", diagsText(diags))
			}
			text := diagsText(diags)
			for _, want := range []string{
				"Could Not Check Pending Organization Invitations",
				"No invitation was sent.",
			} {
				if !strings.Contains(text, want) {
					t.Errorf("error missing %q:\n%s", want, text)
				}
			}
			requireNoDiagnosticText(t, diags, adoptSecretInvitationID, inconsistentID,
				"inv_blank_row", "inv_blank_other_secret", "inv_second_match_secret")

			posts, created, invalidations, memberDeletes := mock.counts()
			if posts != 0 || created != 0 {
				t.Errorf("invitation POSTs = %d, created = %d; want 0 and 0 on a malformed answer", posts, created)
			}
			if invalidations != 0 || memberDeletes != 0 {
				t.Errorf("unexpected writes: invalidations=%d memberDeletes=%d", invalidations, memberDeletes)
			}
		})
	}
}

func TestOrganizationUserCreate_SkipsCompleteRowForDifferentAddress(t *testing.T) {
	body := `{"results":[{"id":"inv_other_row_secret","email":"other@example.com",` +
		`"organization_id":"org_adopt_mock","created_at":"2026-01-01T00:00:00Z",` +
		`"expires_at":"2099-01-01T00:00:00Z","accepted_at":null}],` +
		`"metadata":{"total":1,"next_paging_token":null}}`
	httpServer, mock := newAdoptMockServer(t)
	mock.setListRawBody(body)
	r := &OrganizationUserResource{client: NewClientWithToken(httpServer.URL, "test-token")}

	_, diags := runAdoptCreate(t, r, adoptTestEmail)
	if diags.HasError() {
		t.Fatalf("a complete row for another address must be skipped, not rejected: %v", diagsText(diags))
	}
	if got := len(diags.Warnings()); got != 0 {
		t.Errorf("warnings = %d, want none when the other-address row is skipped:\n%s", got, diagsText(diags))
	}
	requireNoDiagnosticText(t, diags, "inv_other_row_secret")
	posts, created, _, _ := mock.counts()
	if posts != 1 || created != 1 {
		t.Errorf("invitation POSTs = %d, created = %d; want 1 and 1", posts, created)
	}
}

// TestOrganizationUserRead_AdoptedInvitationFollowThrough pins what Read makes
// of an invitation this resource adopted at create (origin imported, id
// recorded): pending stays pending, accepted stays accepted until the member
// list catches up, a member wins over the invitation, a replacement is taken
// over while keeping origin imported, and expiry is reported as a lapse.
func TestOrganizationUserRead_AdoptedInvitationFollowThrough(t *testing.T) {
	adopted := func() organizationUserMembership {
		return organizationUserMembership{Origin: membershipOriginImported, InvitationID: adoptSecretInvitationID}
	}

	t.Run("pending", func(t *testing.T) {
		httpServer, mock := newAdoptMockServer(t)
		mock.seedInvitation(adoptSecretInvitationID, adoptTestEmail, "2099-01-01T00:00:00Z")
		r := &OrganizationUserResource{client: NewClientWithToken(httpServer.URL, "test-token")}

		resolution, diags := r.resolveMembership(context.Background(), adoptTestEmail, adopted())
		if diags.HasError() {
			t.Fatalf("unexpected error: %v", diagsText(diags))
		}
		if resolution.Location != locationPending {
			t.Errorf("location = %q, want pending", resolution.Location)
		}
		if resolution.Membership.Origin != membershipOriginImported || resolution.Membership.InvitationID != adoptSecretInvitationID {
			t.Errorf("membership = %+v, want imported with the adopted invitation id", resolution.Membership)
		}
		if resolution.Membership.LapsedAt != "" {
			t.Errorf("LapsedAt = %q, want empty", resolution.Membership.LapsedAt)
		}
	})

	t.Run("accepted_member_list_not_caught_up", func(t *testing.T) {
		httpServer, mock := newAdoptMockServer(t)
		mock.seedInvitation(adoptSecretInvitationID, adoptTestEmail, "2099-01-01T00:00:00Z")
		mock.acceptInvitation(adoptSecretInvitationID)
		r := &OrganizationUserResource{client: NewClientWithToken(httpServer.URL, "test-token")}

		resolution, diags := r.resolveMembership(context.Background(), adoptTestEmail, adopted())
		if diags.HasError() {
			t.Fatalf("unexpected error: %v", diagsText(diags))
		}
		if resolution.Location != locationAccepted {
			t.Errorf("location = %q, want accepted", resolution.Location)
		}
		if resolution.Membership.Origin != membershipOriginImported || resolution.Membership.InvitationID != adoptSecretInvitationID {
			t.Errorf("membership = %+v, want origin imported and the adopted invitation id kept", resolution.Membership)
		}
	})

	t.Run("accepted_member_visible", func(t *testing.T) {
		httpServer, mock := newAdoptMockServer(t)
		mock.seedInvitation(adoptSecretInvitationID, adoptTestEmail, "2099-01-01T00:00:00Z")
		mock.acceptInvitation(adoptSecretInvitationID)
		mock.mu.Lock()
		mock.member = &adoptMockMember{identityID: "ide_adopt_member", userID: "usr_adopt_member", email: adoptTestEmail}
		mock.mu.Unlock()
		r := &OrganizationUserResource{client: NewClientWithToken(httpServer.URL, "test-token")}

		resolution, diags := r.resolveMembership(context.Background(), adoptTestEmail, adopted())
		if diags.HasError() {
			t.Fatalf("unexpected error: %v", diagsText(diags))
		}
		if resolution.Location != locationMember {
			t.Errorf("location = %q, want member", resolution.Location)
		}
		if resolution.Membership.Origin != membershipOriginImported || resolution.Membership.InvitationID != adoptSecretInvitationID {
			t.Errorf("membership = %+v, want origin imported kept after acceptance", resolution.Membership)
		}
	})

	t.Run("replaced_by_another_invitation", func(t *testing.T) {
		httpServer, mock := newAdoptMockServer(t)
		mock.seedInvitation(adoptSecretInvitationID, adoptTestEmail, "2020-01-01T00:00:00Z")
		mock.seedInvitation(adoptReplacementInvitation, adoptTestEmail, "2099-01-01T00:00:00Z")
		r := &OrganizationUserResource{client: NewClientWithToken(httpServer.URL, "test-token")}

		resolution, diags := r.resolveMembership(context.Background(), adoptTestEmail, adopted())
		if diags.HasError() {
			t.Fatalf("unexpected error: %v", diagsText(diags))
		}
		if resolution.Location != locationPending {
			t.Errorf("location = %q, want pending", resolution.Location)
		}
		if resolution.Membership.Origin != membershipOriginImported {
			t.Errorf("origin = %q, want imported kept so destroy still leaves the replacement standing", resolution.Membership.Origin)
		}
		if resolution.Membership.InvitationID != adoptReplacementInvitation {
			t.Errorf("invitation id = %q, want the replacement recorded", resolution.Membership.InvitationID)
		}
		if resolution.Membership.LapsedAt != "" {
			t.Errorf("LapsedAt = %q, want empty", resolution.Membership.LapsedAt)
		}
	})

	t.Run("expired_no_replacement", func(t *testing.T) {
		httpServer, mock := newAdoptMockServer(t)
		mock.seedInvitation(adoptSecretInvitationID, adoptTestEmail, "2020-01-01T00:00:00Z")
		r := &OrganizationUserResource{client: NewClientWithToken(httpServer.URL, "test-token")}

		resolution, diags := r.resolveMembership(context.Background(), adoptTestEmail, adopted())
		if diags.HasError() {
			t.Fatalf("unexpected error: %v", diagsText(diags))
		}
		if resolution.Location != locationLapsed {
			t.Errorf("location = %q, want lapsed", resolution.Location)
		}
		if resolution.Membership.Origin != membershipOriginImported {
			t.Errorf("origin = %q, want imported", resolution.Membership.Origin)
		}
		if resolution.Membership.InvitationID != adoptSecretInvitationID {
			t.Errorf("invitation id = %q, want the expired one kept", resolution.Membership.InvitationID)
		}
		if resolution.Membership.LapsedAt != "2020-01-01T00:00:00Z" {
			t.Errorf("LapsedAt = %q, want the invitation's expiry", resolution.Membership.LapsedAt)
		}

		// reinvite_if_expired=false keeps the resource in state.
		state := messagesUserState()
		state.Email = types.StringValue(adoptTestEmail)
		state.ID = types.StringValue(adoptTestEmail)
		keep := runMessagesLapsed(t, state, resolution.Membership)
		if keep.Diagnostics.HasError() {
			t.Fatalf("lapsed refresh must warn, not fail: %v", diagsText(keep.Diagnostics))
		}
		if keep.State.Raw.IsNull() {
			t.Error("reinvite_if_expired=false must keep the lapsed adopted resource in state")
		}
		requireNoDiagnosticText(t, keep.Diagnostics, adoptSecretInvitationID)

		// reinvite_if_expired=true drops it so the next plan creates again.
		dropState := state
		dropState.ReinviteIfExpired = types.BoolValue(true)
		drop := runMessagesLapsed(t, dropState, resolution.Membership)
		if drop.Diagnostics.HasError() {
			t.Fatalf("lapsed refresh must warn, not fail: %v", diagsText(drop.Diagnostics))
		}
		if !drop.State.Raw.IsNull() {
			t.Error("reinvite_if_expired=true must drop the lapsed adopted resource from state")
		}
		requireNoDiagnosticText(t, drop.Diagnostics, adoptSecretInvitationID)
	})
}

// TestOrganizationUserDelete_ImportedInvitationWarningIsConditional pins item 3
// of the destroy wording: an adopted invitation that was later accepted keeps
// origin imported and its id, and destroy must not say they "can still accept"
// unconditionally, must not claim they still have access as a lookup result,
// and must make no API write.
func TestOrganizationUserDelete_ImportedInvitationWarningIsConditional(t *testing.T) {
	httpServer, mock := newAdoptMockServer(t)
	r := &OrganizationUserResource{client: NewClientWithToken(httpServer.URL, "test-token")}

	diags := runOrgUserDelete(t, r, messagesUserState(), organizationUserMembership{
		Origin:       membershipOriginImported,
		InvitationID: adoptSecretInvitationID,
	})
	if diags.HasError() {
		t.Fatalf("destroy must not fail: %v", diagsText(diags))
	}
	warnings := diags.Warnings()
	if len(warnings) != 1 || warnings[0].Summary() != "Organization Invitation Left Standing" {
		t.Fatalf("warnings = %v, want one Organization Invitation Left Standing warning", diagsText(diags))
	}
	detail := warnings[0].Detail()
	for _, want := range []string{
		"Terraform has no record of sending or importing the invitation for person@example.com, so destroying this resource did not cancel it.",
		"If it is still pending, it can still be accepted; if it was accepted, destroying this resource does not remove them from the organization.",
		"To withdraw a pending invitation, destroy the anyscale_iam_organization_invitation that owns it, or invalidate it from the Anyscale console.",
	} {
		if !strings.Contains(detail, want) {
			t.Errorf("warning detail missing %q:\n%s", want, detail)
		}
	}
	requireNoDiagnosticText(t, diags, adoptSecretInvitationID, "did not send", "keep their access")
	posts, created, invalidations, memberDeletes := mock.counts()
	if posts != 0 || created != 0 || invalidations != 0 || memberDeletes != 0 {
		t.Errorf("destroy made API writes: posts=%d created=%d invalidations=%d memberDeletes=%d",
			posts, created, invalidations, memberDeletes)
	}
}

func TestPendingInvitationListError_HidesResponseBody(t *testing.T) {
	const sentinel = "inv_sentinel_in_error_body"
	body := fmt.Sprintf(`{"error":{"detail":"echo %s"}}`, sentinel)

	err := pendingInvitationListErrorFor(fmt.Errorf("pagination request failed: %w", &UnexpectedStatusError{
		StatusCode: http.StatusInternalServerError, Body: body, Attempts: 1,
	}))
	text := err.Error()
	if strings.Contains(text, sentinel) || strings.Contains(text, "echo") {
		t.Errorf("sanitized error carried the response body:\n%s", text)
	}
	if !strings.Contains(text, "HTTP status 500") {
		t.Errorf("sanitized error missing HTTP status:\n%s", text)
	}
	if !isHTTPStatus(err, http.StatusInternalServerError) {
		t.Error("isHTTPStatus lost the underlying status through the sanitized error")
	}

	retried := pendingInvitationListErrorFor(fmt.Errorf("pagination request failed: %w", &UnexpectedStatusError{
		StatusCode: http.StatusServiceUnavailable, Body: body, Attempts: 3,
	}))
	retriedText := retried.Error()
	for _, want := range []string{"HTTP status 503", "after 3 attempts", "re-run the command"} {
		if !strings.Contains(retriedText, want) {
			t.Errorf("retried sanitized error missing %q:\n%s", want, retriedText)
		}
	}
	if strings.Contains(retriedText, sentinel) {
		t.Errorf("retried sanitized error carried the response body:\n%s", retriedText)
	}
	if !isHTTPStatus(retried, http.StatusServiceUnavailable) {
		t.Error("isHTTPStatus lost the retried status through the sanitized error")
	}

	conn := fmt.Errorf("API request failed: dial tcp 127.0.0.1:1: connect: connection refused")
	if got := pendingInvitationListErrorFor(conn); got.Error() != conn.Error() {
		t.Errorf("connection error text changed: got %q, want %q", got.Error(), conn.Error())
	}
}

// TestOrganizationUser_PendingListErrorsHideResponseBody pins all four callers
// of findPendingOrganizationInvitation: a 500 whose body names a sentinel
// invitation id reaches diagnostics as the HTTP status only.
func TestOrganizationUser_PendingListErrorsHideResponseBody(t *testing.T) {
	const sentinel = "inv_sentinel_refresh_or_import"
	body := fmt.Sprintf(`{"error":{"detail":"failed for invitation %s"}}`, sentinel)
	baseCfg := messagesMockConfig{
		invitationListStatus:    http.StatusInternalServerError,
		invitationListErrorBody: body,
	}
	check := func(t *testing.T, diags diag.Diagnostics, want ...string) {
		t.Helper()
		if !diags.HasError() {
			t.Fatalf("expected the invitation list failure to fail, got: %s", diagsText(diags))
		}
		text := diagsText(diags)
		for _, w := range append([]string{"HTTP status 500"}, want...) {
			if !strings.Contains(text, w) {
				t.Errorf("error missing %q:\n%s", w, text)
			}
		}
		requireNoDiagnosticText(t, diags, sentinel, "failed for invitation")
	}

	t.Run("create", func(t *testing.T) {
		httpServer, _ := newMessagesMockServer(t, baseCfg)
		r := &OrganizationUserResource{client: NewClientWithToken(httpServer.URL, "test-token")}
		_, diags := runAdoptCreate(t, r, adoptTestEmail)
		check(t, diags, "Could Not Check Pending Organization Invitations", "No invitation was sent.")
	})

	t.Run("refresh_expired_recorded_invitation", func(t *testing.T) {
		cfg := baseCfg
		cfg.invitationStatus = "expired"
		httpServer, _ := newMessagesMockServer(t, cfg)
		r := &OrganizationUserResource{client: NewClientWithToken(httpServer.URL, "test-token")}
		_, diags := r.resolveMembership(context.Background(), adoptTestEmail, organizationUserMembership{
			Origin:       membershipOriginInvited,
			InvitationID: messagesInvitationID,
		})
		check(t, diags, "has expired, but the pending-invitation list could not be checked")
	})

	t.Run("refresh_recovery", func(t *testing.T) {
		httpServer, _ := newMessagesMockServer(t, baseCfg)
		r := &OrganizationUserResource{client: NewClientWithToken(httpServer.URL, "test-token")}
		_, diags := r.resolveMembership(context.Background(), adoptTestEmail, organizationUserMembership{})
		check(t, diags, "Failed to look for a pending invitation")
	})

	t.Run("import", func(t *testing.T) {
		httpServer, _ := newMessagesMockServer(t, baseCfg)
		r := &OrganizationUserResource{client: NewClientWithToken(httpServer.URL, "test-token")}
		resp := &resource.ImportStateResponse{}
		r.ImportState(context.Background(), resource.ImportStateRequest{ID: adoptTestEmail}, resp)
		check(t, resp.Diagnostics, "pending-invitation list could not be checked")
	})
}

func TestOrganizationUserCreate_WarnsConditionallyWhenForbiddenListAndSendFails(t *testing.T) {
	cases := []struct {
		name             string
		configure        func(*adoptMockServer)
		wantErrorSummary string
		wantErrorDetail  []string
	}{
		{
			name:             "dropped_connection",
			configure:        func(m *adoptMockServer) { m.setPostDrop() },
			wantErrorSummary: "Could Not Invite Organization Member",
		},
		{
			name: "refusal_4xx",
			configure: func(m *adoptMockServer) {
				m.setPostFailure(http.StatusBadRequest, `{"error":{"detail":"Cannot invite: more than 20 pending invitations"}}`)
			},
			wantErrorSummary: "Organization Pending Invitation Limit Reached",
			wantErrorDetail:  []string{"No invitation was sent for " + adoptTestEmail + "."},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			httpServer, mock := newAdoptMockServer(t)
			mock.setListStatus(http.StatusForbidden)
			mock.seedInvitation(adoptSecretInvitationID, adoptTestEmail, "2099-01-01T00:00:00Z")
			tc.configure(mock)
			r := &OrganizationUserResource{client: NewClientWithToken(httpServer.URL, "test-token")}

			_, diags := runAdoptCreate(t, r, adoptTestEmail)
			if !diags.HasError() {
				t.Fatalf("expected the failed send to fail Create, got: %s", diagsText(diags))
			}
			warnings := diags.Warnings()
			if len(warnings) != 1 || warnings[0].Summary() != "Could Not Check for an Existing Organization Invitation" {
				t.Fatalf("warnings = %v, want one Could Not Check for an Existing Organization Invitation warning", diagsText(diags))
			}
			detail := warnings[0].Detail()
			for _, want := range []string{
				"HTTP 403",
				"could not check whether " + adoptTestEmail + " already had an earlier invitation",
				"Sending the invitation failed; if the request reached Anyscale, an earlier invitation's link may no longer work",
				"token that can manage the organization's access",
			} {
				if !strings.Contains(detail, want) {
					t.Errorf("warning detail missing %q:\n%s", want, detail)
				}
			}
			requireNoDiagnosticText(t, diags, adoptSecretInvitationID,
				"its link no longer works", "was replaced", "cancels", "replaced by")

			foundError := false
			for _, d := range diags.Errors() {
				if d.Summary() != tc.wantErrorSummary {
					continue
				}
				foundError = true
				for _, want := range tc.wantErrorDetail {
					if !strings.Contains(d.Detail(), want) {
						t.Errorf("error detail missing %q:\n%s", want, d.Detail())
					}
				}
			}
			if !foundError {
				t.Errorf("missing error summary %q; got:\n%s", tc.wantErrorSummary, diagsText(diags))
			}
			posts, created, _, _ := mock.counts()
			if posts != 1 {
				t.Errorf("invitation POST attempts = %d, want 1", posts)
			}
			if created != 0 {
				t.Errorf("created invitations = %d, want 0", created)
			}
		})
	}
}

func TestOrganizationUserCreate_TreatsPastExpiryAsNotPending(t *testing.T) {
	httpServer, mock := newAdoptMockServer(t)
	past := time.Now().UTC().Add(-time.Hour).Format(time.RFC3339)
	mock.seedInvitation(adoptSecretInvitationID, adoptTestEmail, past)
	r := &OrganizationUserResource{client: NewClientWithToken(httpServer.URL, "test-token")}

	_, diags := runAdoptCreate(t, r, adoptTestEmail)
	if diags.HasError() {
		t.Fatalf("unexpected error: %v", diagsText(diags))
	}
	if got := len(diags.Warnings()); got != 0 {
		t.Errorf("warnings = %d, want none for an expired invitation:\n%s", got, diagsText(diags))
	}
	posts, created, _, _ := mock.counts()
	if posts != 1 || created != 1 {
		t.Errorf("invitation POSTs = %d, created = %d; want 1 and 1", posts, created)
	}
}

func TestOrganizationUserCreate_AdoptsPendingInvitationUnderRequiredSSO(t *testing.T) {
	httpServer, mock := newAdoptMockServer(t)
	mock.setSSOMode("required")
	mock.seedInvitation(adoptSecretInvitationID, adoptTestEmail, "2099-01-01T00:00:00Z")
	r := &OrganizationUserResource{client: NewClientWithToken(httpServer.URL, "test-token")}

	_, diags := runAdoptCreate(t, r, adoptTestEmail)
	if diags.HasError() {
		t.Fatalf("adopting a pending invitation must succeed even when SSO is required: %v", diagsText(diags))
	}
	warnings := diags.Warnings()
	if len(warnings) != 1 || warnings[0].Summary() != "Organization Invitation Adopted" {
		t.Fatalf("warnings = %v, want one Organization Invitation Adopted warning", diagsText(diags))
	}
	detail := warnings[0].Detail()
	if !strings.Contains(detail, "Adopting leaves the existing invitation and its link unchanged") {
		t.Errorf("warning detail must say adoption leaves the existing invitation and its link unchanged:\n%s", detail)
	}
	requireNoDiagnosticText(t, diags, adoptSecretInvitationID, "still works", "keeps working", "link works")
	posts, created, _, _ := mock.counts()
	if posts != 0 || created != 0 {
		t.Errorf("invitation POSTs = %d, created = %d; want 0 and 0", posts, created)
	}
	if got := mock.userinfoReadCount(); got != 0 {
		t.Errorf("adoption read userinfo %d times; adopting a pending invitation needs no extra API read", got)
	}
}

func TestOrganizationUserCreate_ForbiddenListWithRequiredSSOSkipsLinkWarning(t *testing.T) {
	httpServer, mock := newAdoptMockServer(t)
	mock.setSSOMode("required")
	mock.setListStatus(http.StatusForbidden)
	mock.seedInvitation(adoptSecretInvitationID, adoptTestEmail, "2099-01-01T00:00:00Z")
	r := &OrganizationUserResource{client: NewClientWithToken(httpServer.URL, "test-token")}

	_, diags := runAdoptCreate(t, r, adoptTestEmail)
	if !diags.HasError() {
		t.Fatalf("expected the SSO refusal to fail Create, got: %s", diagsText(diags))
	}
	if got := len(diags.Warnings()); got != 0 {
		t.Errorf("warnings = %d, want none when the SSO guard refused before any POST:\n%s", got, diagsText(diags))
	}
	text := diagsText(diags)
	for _, want := range []string{
		"Could Not Invite Organization Member",
		ssoRequiredInviteDetail,
	} {
		if !strings.Contains(text, want) {
			t.Errorf("error missing %q:\n%s", want, text)
		}
	}
	requireNoDiagnosticText(t, diags, adoptSecretInvitationID,
		"Could Not Check for an Existing Organization Invitation",
		"earlier invitation", "link may no longer work", "its link no longer works")
	posts, created, _, _ := mock.counts()
	if posts != 0 || created != 0 {
		t.Errorf("invitation POSTs = %d, created = %d; want 0 and 0; the SSO refusal must happen before sending", posts, created)
	}
	if inv, ok := mock.invitation(adoptSecretInvitationID); !ok || inv.ExpiresAt != "2099-01-01T00:00:00Z" {
		t.Errorf("seeded invitation must be untouched, got ok=%v inv=%+v", ok, inv)
	}
}
