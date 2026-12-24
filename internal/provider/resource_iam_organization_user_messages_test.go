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
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
)

const (
	messagesTestEmail     = "person@example.com"
	messagesTestUserID    = "usr_messages_mock"
	messagesInvitationID  = "inv_messages_secret_do_not_print"
	alreadyMemberDetailFm = "User with email %s is already a member of your organization."
)

type messagesMockMember struct {
	identityID string
	userID     string
	email      string
}

type messagesMockConfig struct {
	// member, when non-nil, is visible in the collaborator list and by-ID read.
	member *messagesMockMember
	// hidden models a member the token cannot see: the email lookup returns an
	// empty list, the by-ID read answers 404, and inviting them is refused with
	// the "already a member" 400. It is still a member in the backend.
	hidden bool
	// listStatus, when non-zero, makes the collaborator list fail with it.
	listStatus int
	// invitationStatus is the status of the recorded invitation: pending,
	// accepted, expired, or empty for a by-ID 404.
	invitationStatus string
	// invitationGetStatus, when non-zero, makes the by-ID invitation read fail.
	invitationGetStatus int
}

type messagesMockServer struct {
	mu  sync.Mutex
	cfg messagesMockConfig

	calls []string

	invitationPosts    int
	createdInvitations int
	invalidations      int
	memberDeletes      int
	releaseStateReads  int
}

func newMessagesMockServer(t *testing.T, cfg messagesMockConfig) (*httptest.Server, *messagesMockServer) {
	t.Helper()
	s := &messagesMockServer{cfg: cfg}
	server := httptest.NewServer(http.HandlerFunc(s.handle))
	t.Cleanup(server.Close)
	return server, s
}

func (s *messagesMockServer) handle(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	path := r.URL.Path
	s.calls = append(s.calls, r.Method+" "+path)

	switch {
	case r.Method == http.MethodGet && path == "/api/v2/userinfo/":
		_, _ = fmt.Fprint(w, `{"result":{"organizations":[{"sso_mode":"off"}]}}`)

	case r.Method == http.MethodGet && path == "/api/v2/iam_migration/release_state":
		s.releaseStateReads++
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = fmt.Fprint(w, `{"error":{"detail":"release state must not be read"}}`)

	case r.Method == http.MethodGet && path == "/api/v2/organization_collaborators/":
		if s.cfg.listStatus != 0 {
			w.WriteHeader(s.cfg.listStatus)
			_, _ = fmt.Fprint(w, `{"error":{"detail":"collaborator lookup failed"}}`)
			return
		}
		results := []OrganizationCollaboratorResult{}
		if !s.cfg.hidden && s.cfg.member != nil && (r.URL.Query().Get("email") == "" || strings.EqualFold(r.URL.Query().Get("email"), s.cfg.member.email)) {
			results = append(results, s.collaboratorResult())
		}
		resp := OrganizationCollaboratorsListResponse{Results: results}
		resp.Metadata.Total = len(results)
		_ = json.NewEncoder(w).Encode(resp)

	case r.Method == http.MethodGet && strings.HasPrefix(path, "/api/v2/organization_collaborators/"):
		userID := strings.TrimPrefix(path, "/api/v2/organization_collaborators/")
		if s.cfg.hidden || s.cfg.member == nil || s.cfg.member.userID != userID {
			w.WriteHeader(http.StatusNotFound)
			_, _ = fmt.Fprint(w, `{"error":{"detail":"User not found in organization."}}`)
			return
		}
		_ = json.NewEncoder(w).Encode(OrganizationCollaboratorSingularResponse{Result: s.collaboratorResult()})

	case r.Method == http.MethodGet && path == "/api/v2/organization_invitations/":
		_, _ = fmt.Fprint(w, `{"results":[],"metadata":{"total":0,"next_paging_token":null}}`)

	case r.Method == http.MethodPost && path == "/api/v2/organization_invitations/":
		s.invitationPosts++
		if s.cfg.hidden {
			email := s.memberEmail()
			w.WriteHeader(http.StatusBadRequest)
			_, _ = fmt.Fprintf(w, `{"error":{"detail":"User with email %s is already a member of your organization."}}`, email)
			return
		}
		s.createdInvitations++
		w.WriteHeader(http.StatusCreated)
		_, _ = fmt.Fprintf(w, `{"result":{"id":%q,"email":%q,"organization_id":"org_messages_mock","created_at":"2026-01-01T00:00:00Z","expires_at":"2099-01-01T00:00:00Z","accepted_at":null}}`,
			messagesInvitationID, s.memberEmail())

	case r.Method == http.MethodGet && strings.HasPrefix(path, "/api/v2/organization_invitations/"):
		if s.cfg.invitationGetStatus != 0 {
			w.WriteHeader(s.cfg.invitationGetStatus)
			_, _ = fmt.Fprint(w, `{"error":{"detail":"invitation read failed"}}`)
			return
		}
		id := strings.TrimPrefix(path, "/api/v2/organization_invitations/")
		if id != messagesInvitationID || s.cfg.invitationStatus == "" {
			w.WriteHeader(http.StatusNotFound)
			_, _ = fmt.Fprint(w, `{"error":{"detail":"No invitation found"}}`)
			return
		}
		_, _ = fmt.Fprint(w, s.invitationPayload())

	case r.Method == http.MethodPost && strings.HasSuffix(path, "/invalidate"):
		s.invalidations++
		w.WriteHeader(http.StatusAccepted)
		_, _ = fmt.Fprint(w, `{"result":{}}`)

	case r.Method == http.MethodDelete && strings.HasPrefix(path, "/api/v2/organization_collaborators/"):
		s.memberDeletes++
		w.WriteHeader(http.StatusNoContent)

	default:
		w.WriteHeader(http.StatusNotFound)
		_, _ = fmt.Fprintf(w, `{"error":{"detail":"unexpected %s %s"}}`, r.Method, path)
	}
}

func (s *messagesMockServer) memberEmail() string {
	if s.cfg.member != nil && s.cfg.member.email != "" {
		return s.cfg.member.email
	}
	if s.cfg.hidden {
		return messagesTestEmail
	}
	return ""
}

func (s *messagesMockServer) collaboratorResult() OrganizationCollaboratorResult {
	userID := s.cfg.member.userID
	baseRole := "collaborator"
	return OrganizationCollaboratorResult{
		ID:              s.cfg.member.identityID,
		UserID:          &userID,
		Email:           strings.ToLower(s.cfg.member.email),
		Name:            strPtr("Mock Person"),
		PermissionLevel: "collaborator",
		BaseRole:        &baseRole,
		AdditionalRoles: []string{},
		CreatedAt:       "2026-01-01T00:00:00Z",
	}
}

func (s *messagesMockServer) invitationPayload() string {
	inv := OrganizationInvitationResult{
		ID:             messagesInvitationID,
		Email:          s.memberEmail(),
		OrganizationID: "org_messages_mock",
		CreatedAt:      "2026-01-01T00:00:00Z",
		ExpiresAt:      "2099-01-01T00:00:00Z",
	}
	switch s.cfg.invitationStatus {
	case "accepted":
		acceptedAt := "2026-02-01T00:00:00Z"
		inv.AcceptedAt = &acceptedAt
	case "expired":
		inv.ExpiresAt = "2020-01-01T00:00:00Z"
	}
	payload, _ := json.Marshal(map[string]any{"result": inv})
	return string(payload)
}

func (s *messagesMockServer) writeCalls() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []string
	for _, c := range s.calls {
		if !strings.HasPrefix(c, "GET ") {
			out = append(out, c)
		}
	}
	return out
}

func (s *messagesMockServer) counts() (invitationPosts, createdInvitations, invalidations, memberDeletes, releaseStateReads int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.invitationPosts, s.createdInvitations, s.invalidations, s.memberDeletes, s.releaseStateReads
}

func messagesUserState() OrganizationUserResourceModel {
	return OrganizationUserResourceModel{
		ID:                types.StringValue(messagesTestEmail),
		Email:             types.StringValue(messagesTestEmail),
		UserID:            types.StringValue(messagesTestUserID),
		IdentityID:        types.StringValue("ide_messages_mock"),
		Name:              types.StringValue("Mock Person"),
		CreatedAt:         types.StringValue("2026-01-01T00:00:00Z"),
		ReinviteIfExpired: types.BoolValue(false),
	}
}

func runMessagesRead(t *testing.T, r *OrganizationUserResource, state OrganizationUserResourceModel) (*resource.ReadResponse, OrganizationUserResourceModel) {
	t.Helper()
	ctx := context.Background()
	var schemaResp resource.SchemaResponse
	r.Schema(ctx, resource.SchemaRequest{}, &schemaResp)
	if schemaResp.Diagnostics.HasError() {
		t.Fatalf("failed to build schema: %v", schemaResp.Diagnostics)
	}
	rawType := schemaResp.Schema.Type().TerraformType(ctx)
	holder := tfsdk.State{Schema: schemaResp.Schema, Raw: tftypes.NewValue(rawType, nil)}
	if diags := holder.Set(ctx, &state); diags.HasError() {
		t.Fatalf("failed to build prior-state fixture: %v", diags)
	}
	resp := &resource.ReadResponse{State: tfsdk.State{Schema: schemaResp.Schema, Raw: holder.Raw}}
	r.Read(ctx, resource.ReadRequest{State: holder}, resp)

	var got OrganizationUserResourceModel
	if !resp.State.Raw.IsNull() {
		if diags := resp.State.Get(ctx, &got); diags.HasError() {
			t.Fatalf("failed to read resulting state: %v", diags)
		}
	}
	return resp, got
}

func diagsText(diags diag.Diagnostics) string {
	var parts []string
	for _, d := range diags {
		parts = append(parts, d.Summary()+": "+d.Detail())
	}
	return strings.Join(parts, "\n")
}

func requireNoDiagnosticText(t *testing.T, diags diag.Diagnostics, forbidden ...string) {
	t.Helper()
	text := diagsText(diags)
	for _, want := range forbidden {
		if strings.Contains(strings.ToLower(text), strings.ToLower(want)) {
			t.Errorf("diagnostics must not say %q, got:\n%s", want, text)
		}
	}
}

// TestOrganizationUserRead_AbsentWarnsNotVisibleAndDropsState pins item 2: the
// resource still leaves state exactly as before, and the refresh warning says
// the person was not found or is not visible to this token, that the next apply
// tries to invite them if the configuration still declares them, and never
// claims they left or are no longer a member.
func TestOrganizationUserRead_AbsentWarnsNotVisibleAndDropsState(t *testing.T) {
	for _, tc := range []struct {
		name string
		cfg  messagesMockConfig
	}{
		{
			name: "unconverted_absent",
			cfg:  messagesMockConfig{},
		},
		{
			name: "converted_hidden_member_email_empty_by_id_404",
			cfg:  messagesMockConfig{hidden: true},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			httpServer, mock := newMessagesMockServer(t, tc.cfg)
			r := &OrganizationUserResource{client: NewClientWithToken(httpServer.URL, "test-token")}

			resp, _ := runMessagesRead(t, r, messagesUserState())
			if resp.Diagnostics.HasError() {
				t.Fatalf("refresh must drop the person from state with a warning, not fail: %v", resp.Diagnostics)
			}
			if !resp.State.Raw.IsNull() {
				t.Fatal("the person must still be removed from state, exactly as before this change")
			}
			warnings := resp.Diagnostics.Warnings()
			if len(warnings) != 1 || warnings[0].Summary() != "Organization User Not Found or Not Visible" {
				t.Fatalf("warnings = %v, want one Organization User Not Found or Not Visible warning", diagsText(resp.Diagnostics))
			}
			detail := warnings[0].Detail()
			for _, want := range []string{
				"person@example.com was not found, or is not visible to this token, and has no pending invitation.",
				"If your configuration still declares them, the next apply tries to invite them.",
				"Delete the block if they left.",
			} {
				if !strings.Contains(detail, want) {
					t.Errorf("warning detail missing %q:\n%s", want, detail)
				}
			}
			requireNoDiagnosticText(t, resp.Diagnostics,
				"is no longer a member",
				"still has access",
				"still have access",
				messagesInvitationID,
			)

			posts, created, invalidations, memberDeletes, releaseStateReads := mock.counts()
			if posts != 0 || created != 0 || invalidations != 0 || memberDeletes != 0 {
				t.Errorf("refresh made API writes: posts=%d created=%d invalidations=%d deletes=%d", posts, created, invalidations, memberDeletes)
			}
			if releaseStateReads != 0 {
				t.Errorf("refresh read the release state %d times; this change must not read it", releaseStateReads)
			}
		})
	}
}

// TestOrganizationUserDelete_LookupDecidesTheWarning pins item 3 for both
// destroy warnings: the lookup decides member / nobody found / lookup failed,
// a failed lookup never fails the destroy, no branch claims someone left or
// still has access without proof, and destroy still makes no API write.
func TestOrganizationUserDelete_LookupDecidesTheWarning(t *testing.T) {
	accepted := organizationUserMembership{Origin: membershipOriginInvited, InvitationID: messagesInvitationID}

	for _, tc := range []struct {
		name           string
		cfg            messagesMockConfig
		membership     organizationUserMembership
		wantSummary    string
		wantDetail     []string
		forbidDetail   []string
		wantLookupFail bool
	}{
		{
			name:        "accepted_invitation_member_found",
			cfg:         messagesMockConfig{invitationStatus: "accepted", member: &messagesMockMember{identityID: "ide_member", userID: "usr_member", email: messagesTestEmail}},
			membership:  accepted,
			wantSummary: "Organization Member Left In Place",
			wantDetail: []string{
				"accepted their invitation and is now a member of the organization",
				"they still have access",
				"Cancelling an invitation that has already been used does not undo the membership it created",
			},
			forbidDetail: []string{messagesInvitationID},
		},
		{
			name:        "accepted_invitation_nobody_found",
			cfg:         messagesMockConfig{invitationStatus: "accepted"},
			membership:  accepted,
			wantSummary: "Organization Member Not Found or Not Visible",
			wantDetail: []string{
				"person@example.com was not found, or is not visible to this token.",
				"Destroying this resource removed no one from the organization; if they are still a member, they keep their access.",
			},
			forbidDetail: []string{
				"they still have access",
				"is no longer a member",
				"no longer a member",
				"have no access",
				"left the organization",
				messagesInvitationID,
			},
		},
		{
			name:        "accepted_invitation_lookup_failed",
			cfg:         messagesMockConfig{invitationStatus: "accepted", listStatus: http.StatusInternalServerError},
			membership:  accepted,
			wantSummary: "Organization Membership Could Not Be Checked",
			wantDetail: []string{
				"Destroying this resource removed no one from the organization.",
				"Whether person@example.com is a member could not be checked:",
				"If they are a member, they keep their access.",
			},
			forbidDetail: []string{
				"they still have access",
				"is no longer a member",
				"no longer a member",
				"have no access",
				"left the organization",
				messagesInvitationID,
			},
			wantLookupFail: true,
		},
		{
			name:        "accepted_invitation_hidden_member_email_empty_by_id_404",
			cfg:         messagesMockConfig{invitationStatus: "accepted", hidden: true},
			membership:  accepted,
			wantSummary: "Organization Member Not Found or Not Visible",
			wantDetail: []string{
				"person@example.com was not found, or is not visible to this token.",
				"if they are still a member, they keep their access.",
			},
			forbidDetail: []string{
				"they still have access",
				"no longer",
				"left the organization",
				"no access",
				messagesInvitationID,
			},
		},
		{
			name:        "adopted_member_found",
			cfg:         messagesMockConfig{member: &messagesMockMember{identityID: "ide_member", userID: "usr_member", email: messagesTestEmail}},
			membership:  organizationUserMembership{Origin: membershipOriginAdopted},
			wantSummary: "Organization Member Left In Place",
			wantDetail: []string{
				"was already a member of the organization when this resource adopted them",
				"they still have access",
			},
			forbidDetail: []string{messagesInvitationID},
		},
		{
			name:        "adopted_nobody_found",
			cfg:         messagesMockConfig{},
			membership:  organizationUserMembership{Origin: membershipOriginAdopted},
			wantSummary: "Organization Member Not Found or Not Visible",
			wantDetail: []string{
				"person@example.com was not found, or is not visible to this token.",
				"Destroying this resource removed no one from the organization; if they are still a member, they keep their access.",
			},
			forbidDetail: []string{
				"they still have access",
				"no longer a member",
				"have no access",
				messagesInvitationID,
			},
		},
		{
			name:        "adopted_lookup_failed",
			cfg:         messagesMockConfig{listStatus: http.StatusInternalServerError},
			membership:  organizationUserMembership{Origin: membershipOriginAdopted},
			wantSummary: "Organization Membership Could Not Be Checked",
			wantDetail: []string{
				"Destroying this resource removed no one from the organization.",
				"Whether person@example.com is a member could not be checked:",
				"If they are a member, they keep their access.",
			},
			forbidDetail: []string{
				"they still have access",
				"no longer a member",
				"have no access",
				messagesInvitationID,
			},
			wantLookupFail: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			httpServer, mock := newMessagesMockServer(t, tc.cfg)
			r := &OrganizationUserResource{client: NewClientWithToken(httpServer.URL, "test-token")}

			diags := runOrgUserDelete(t, r, messagesUserState(), tc.membership)
			if diags.HasError() {
				t.Fatalf("destroy must not fail, including when the lookup fails: %v", diags)
			}
			warnings := diags.Warnings()
			if len(warnings) != 1 || warnings[0].Summary() != tc.wantSummary {
				t.Fatalf("warnings = %v, want exactly one %q", diagsText(diags), tc.wantSummary)
			}
			detail := warnings[0].Detail()
			for _, want := range tc.wantDetail {
				if !strings.Contains(detail, want) {
					t.Errorf("warning detail missing %q:\n%s", want, detail)
				}
			}
			for _, not := range tc.forbidDetail {
				if strings.Contains(strings.ToLower(detail), strings.ToLower(not)) {
					t.Errorf("warning detail must not say %q:\n%s", not, detail)
				}
			}
			if !strings.Contains(strings.ToLower(detail), "could not be checked") && tc.wantLookupFail {
				t.Errorf("lookup-failed warning must say membership could not be checked:\n%s", detail)
			}

			posts, created, invalidations, memberDeletes, releaseStateReads := mock.counts()
			if posts != 0 || created != 0 || invalidations != 0 || memberDeletes != 0 {
				t.Errorf("destroy made API writes other than the lookup: posts=%d created=%d invalidations=%d deletes=%d", posts, created, invalidations, memberDeletes)
			}
			if releaseStateReads != 0 {
				t.Errorf("destroy read the release state %d times; this change must not read it", releaseStateReads)
			}
			for _, w := range mock.writeCalls() {
				t.Errorf("destroy issued an unexpected write: %s", w)
			}
		})
	}
}

// TestOrganizationUser_InvitationReadErrorsDoNotPrintInvitationID pins that an
// invitation id, which needs no permission to redeem by ID, never reaches a
// diagnostic on either the refresh path or the destroy path.
func TestOrganizationUser_InvitationReadErrorsDoNotPrintInvitationID(t *testing.T) {
	cfg := messagesMockConfig{invitationStatus: "accepted", invitationGetStatus: http.StatusInternalServerError}

	t.Run("refresh", func(t *testing.T) {
		httpServer, _ := newMessagesMockServer(t, cfg)
		r := &OrganizationUserResource{client: NewClientWithToken(httpServer.URL, "test-token")}

		_, diags := r.resolveMembership(context.Background(), messagesTestEmail, organizationUserMembership{
			Origin:       membershipOriginInvited,
			InvitationID: messagesInvitationID,
		})
		if !diags.HasError() {
			t.Fatal("expected the invitation read failure to be an error")
		}
		if text := diagsText(diags); strings.Contains(text, messagesInvitationID) {
			t.Errorf("refresh diagnostic printed the invitation id:\n%s", text)
		}
	})

	t.Run("destroy", func(t *testing.T) {
		httpServer, mock := newMessagesMockServer(t, cfg)
		r := &OrganizationUserResource{client: NewClientWithToken(httpServer.URL, "test-token")}

		diags := runOrgUserDelete(t, r, messagesUserState(), organizationUserMembership{
			Origin:       membershipOriginInvited,
			InvitationID: messagesInvitationID,
		})
		if !diags.HasError() {
			t.Fatal("expected the invitation read failure to be an error")
		}
		if text := diagsText(diags); strings.Contains(text, messagesInvitationID) {
			t.Errorf("destroy diagnostic printed the invitation id:\n%s", text)
		}
		posts, created, invalidations, memberDeletes, _ := mock.counts()
		if posts != 0 || created != 0 || invalidations != 0 || memberDeletes != 0 {
			t.Errorf("destroy made API writes: posts=%d created=%d invalidations=%d deletes=%d", posts, created, invalidations, memberDeletes)
		}
	})
}

// TestInvitationCreateDiagnostic_AlreadyMember pins the corrected 400 text: the
// person is already a member this token may not be able to see, and no
// invitation was sent. It must not promise that a re-run finds and adopts them.
func TestInvitationCreateDiagnostic_AlreadyMember(t *testing.T) {
	backendDetail := fmt.Sprintf(alreadyMemberDetailFm, messagesTestEmail)
	err := &UnexpectedStatusError{
		StatusCode: http.StatusBadRequest,
		Body:       fmt.Sprintf(`{"error":{"detail":%q}}`, backendDetail),
	}

	summary, detail := invitationCreateDiagnostic(messagesTestEmail, err)
	if summary != "Email Already Belongs to an Organization Member" {
		t.Errorf("summary = %q, want Email Already Belongs to an Organization Member", summary)
	}
	for _, want := range []string{
		backendDetail,
		"person@example.com is already a member of the organization, but this token may not be able to see them in the member list",
		"No invitation was sent.",
		"Re-running the apply adopts them only if this token can see them.",
	} {
		if !strings.Contains(detail, want) {
			t.Errorf("detail missing %q:\n%s", want, detail)
		}
	}
	for _, forbidden := range []string{
		"Re-run the apply: the membership check will find them and adopt them",
		"became a member in between",
		messagesInvitationID,
	} {
		if strings.Contains(detail, forbidden) {
			t.Errorf("detail must not say %q:\n%s", forbidden, detail)
		}
	}
}

// TestOrganizationUserCreate_HiddenMember400 covers the hidden member end to
// end through Create: the email lookup returns an empty list, the by-ID read
// 404s, the invitation POST is refused with the already-member 400, and the
// diagnostic says the token may not be able to see the member and that no
// invitation was sent. No invitation is created and the only write is the same
// POST attempt Create made before this change.
func TestOrganizationUserCreate_HiddenMember400(t *testing.T) {
	httpServer, mock := newMessagesMockServer(t, messagesMockConfig{hidden: true})
	r := &OrganizationUserResource{client: NewClientWithToken(httpServer.URL, "test-token")}

	_, diags := runOrgUserCreate(t, r, OrganizationUserResourceModel{
		Email:             types.StringValue(messagesTestEmail),
		ReinviteIfExpired: types.BoolValue(false),
	})
	if !diags.HasError() {
		t.Fatal("expected the already-member 400 to fail Create")
	}
	var detail string
	for _, d := range diags.Errors() {
		if d.Summary() == "Email Already Belongs to an Organization Member" {
			detail = d.Detail()
		}
	}
	if detail == "" {
		t.Fatalf("missing Email Already Belongs to an Organization Member summary; got:\n%s", diagsText(diags))
	}
	for _, want := range []string{
		"person@example.com is already a member of the organization, but this token may not be able to see them in the member list - for example in an organization converted to role bindings. No invitation was sent.",
		"Re-running the apply adopts them only if this token can see them.",
	} {
		if !strings.Contains(detail, want) {
			t.Errorf("diagnostic detail missing %q:\n%s", want, detail)
		}
	}
	if strings.Contains(detail, "Re-run the apply: the membership check will find them and adopt them") {
		t.Errorf("diagnostic still gives the old re-run advice:\n%s", detail)
	}
	if strings.Contains(diagsText(diags), messagesInvitationID) {
		t.Errorf("diagnostics printed the invitation id:\n%s", diagsText(diags))
	}

	posts, created, invalidations, memberDeletes, releaseStateReads := mock.counts()
	if posts != 1 {
		t.Errorf("invitation POST attempts = %d, want 1 (Create still attempts the invitation as before)", posts)
	}
	if created != 0 {
		t.Errorf("created invitations = %d, want 0: the 400 sent no invitation", created)
	}
	if invalidations != 0 || memberDeletes != 0 {
		t.Errorf("unexpected writes: invalidations=%d memberDeletes=%d", invalidations, memberDeletes)
	}
	if releaseStateReads != 0 {
		t.Errorf("Create read the release state %d times; this change must not read it", releaseStateReads)
	}
	writes := mock.writeCalls()
	if len(writes) != 1 || writes[0] != "POST /api/v2/organization_invitations/" {
		t.Errorf("write calls = %v, want only POST /api/v2/organization_invitations/", writes)
	}
}
