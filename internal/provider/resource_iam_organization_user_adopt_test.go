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

	"github.com/hashicorp/terraform-plugin-framework/diag"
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

	listStatus  int
	listRawBody string
	member      *adoptMockMember
	invitations map[string]*adoptMockInvitation
	nextID      int

	invitationPosts    int
	createdInvitations int
	invalidations      int
	memberDeletes      int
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

func (s *adoptMockServer) setListRawBody(body string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.listRawBody = body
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
		_, _ = fmt.Fprint(w, `{"result":{"organizations":[{"sso_mode":"off"}]}}`)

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
		if s.listStatus != 0 {
			w.WriteHeader(s.listStatus)
			_, _ = fmt.Fprintf(w, `{"error":{"detail":"pending invitation list failed with %d"}}`, s.listStatus)
			return
		}
		if s.listRawBody != "" {
			w.WriteHeader(http.StatusOK)
			_, _ = fmt.Fprint(w, s.listRawBody)
			return
		}
		wanted := r.URL.Query().Get("email")
		results := []map[string]any{}
		for _, inv := range s.invitations {
			if wanted != "" && !strings.EqualFold(inv.Email, wanted) {
				continue
			}
			// The real list endpoint returns only live, unaccepted rows.
			if inv.AcceptedAt != nil || inv.ExpiresAt < "2026" {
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
		var req struct {
			Email string `json:"email"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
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

// TestOrganizationUserCreate_AdoptsPendingInvitationWithoutSending pins the
// behavior: a pending invitation is adopted, no POST is made, the warning says
// no email was sent and the existing link still works, and the invitation id
// stays out of diagnostics.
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
		"link they already have still works",
		"Destroying this resource leaves the invitation standing",
	} {
		if !strings.Contains(detail, want) {
			t.Errorf("warning detail missing %q:\n%s", want, detail)
		}
	}
	requireNoDiagnosticText(t, diags, adoptSecretInvitationID, "did not send")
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
	posts, created, _, _ := mock.counts()
	if posts != 1 || created != 1 {
		t.Errorf("invitation POSTs = %d, created = %d; want 1 and 1 on the 403 fallback", posts, created)
	}
}

func TestOrganizationUserCreate_StopsWhenPendingListFails(t *testing.T) {
	httpServer, mock := newAdoptMockServer(t)
	mock.setListStatus(http.StatusInternalServerError)
	mock.seedInvitation(adoptSecretInvitationID, adoptTestEmail, "2099-01-01T00:00:00Z")
	r := &OrganizationUserResource{client: NewClientWithToken(httpServer.URL, "test-token")}

	_, diags := runAdoptCreate(t, r, adoptTestEmail)
	if !diags.HasError() {
		t.Fatalf("a 500 from the pending list must stop before sending; got diagnostics: %s", diagsText(diags))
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
	requireNoDiagnosticText(t, diags, adoptSecretInvitationID)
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

func TestOrganizationUserCreate_StopsWhenPendingListMalformed(t *testing.T) {
	blankEmailRow := `{"results":[{"id":"inv_blank_row","email":"","organization_id":"org_adopt_mock",` +
		`"created_at":"2026-01-01T00:00:00Z","expires_at":"2099-01-01T00:00:00Z"}],` +
		`"metadata":{"total":1,"next_paging_token":null}}`
	rowWithoutID := fmt.Sprintf(`{"results":[{"email":%q,"organization_id":"org_adopt_mock",`+
		`"created_at":"2026-01-01T00:00:00Z","expires_at":"2099-01-01T00:00:00Z"}],`+
		`"metadata":{"total":1,"next_paging_token":null}}`, adoptTestEmail)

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
			requireNoDiagnosticText(t, diags, adoptSecretInvitationID)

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
