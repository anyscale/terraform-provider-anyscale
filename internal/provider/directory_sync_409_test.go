package provider

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

// The 409 bodies below are what a directory-synced (SCIM) organization's backend sends:
// AnyscaleHTTPException wrapped in the {"error":{"detail":...}} envelope, with the message
// constants DIRECTORY_SYNC_INVITATION_ERROR_MESSAGE and DIRECTORY_MANAGED_USER_ERROR_MESSAGE.
// Before this diagnostic existed an invitation 409 fell through to the generic "Could Not Invite
// Organization Member" and a collaborator-write 409 surfaced the backend sentence with no
// pointer to where the change has to be made.
const (
	directorySyncedInvitation409 = `{"error":{"detail":"This organization syncs its users from your identity provider. Add them there instead of inviting them."}}`
	directoryManagedUser409      = `{"error":{"detail":"This user is managed by your identity provider. Change or remove them there."}}`
)

// Mutation check: deleting the directorySyncedInvitationFragment case in
// invitationCreateDiagnostic sends the body to the generic fallback and fails this test.
func TestInvitationCreateDiagnostic_DirectorySyncedOrganization(t *testing.T) {
	err := &UnexpectedStatusError{StatusCode: 409, Body: directorySyncedInvitation409}

	summary, detail := invitationCreateDiagnostic("new.hire@example.com", err)

	if summary != "Organization Membership Is Managed By Directory Sync" {
		t.Errorf("summary = %q, want the directory-sync summary", summary)
	}
	for _, want := range []string{
		"This organization syncs its users from your identity provider.", // backend sentence kept
		"new.hire@example.com",
		"no invitation was sent",
		"identity provider",
		"anyscale_iam_organization_user",
	} {
		if !strings.Contains(detail, want) {
			t.Errorf("detail missing %q:\n%s", want, detail)
		}
	}
	if strings.Contains(detail, `{"error"`) {
		t.Errorf("detail leaks the raw JSON body:\n%s", detail)
	}
}

// Mutation check: deleting the directoryManagedUserFragment branch in
// collaboratorErrorDiagnosticDetail returns the bare backend sentence and fails the hint assertions.
func TestCollaboratorErrorDiagnosticDetail_DirectoryManagedUser(t *testing.T) {
	err := &UnexpectedStatusError{StatusCode: 409, Body: directoryManagedUser409}

	detail := collaboratorErrorDiagnosticDetail(err)

	for _, want := range []string{
		"This user is managed by your identity provider. Change or remove them there.",
		"directory sync",
		"Terraform cannot change or remove them",
		"make the change in your identity provider",
	} {
		if !strings.Contains(detail, want) {
			t.Errorf("detail missing %q:\n%s", want, detail)
		}
	}
	if strings.Contains(detail, "anyscale policy set") {
		t.Errorf("detail points at the Policy API tool for a directory-managed user:\n%s", detail)
	}
}

// The Policy API refusal keeps its own pointer, and an unrelated 409 stays untouched, so neither
// new branch swallows the existing ones.
func TestCollaboratorErrorDiagnosticDetail_OtherConflictsUnchanged(t *testing.T) {
	policy := collaboratorErrorDiagnosticDetail(&UnexpectedStatusError{StatusCode: 409, Body: `{"error":{"detail":"This organization manages permissions via the Policy API. Per-user membership and role modifications are disabled; use ` + "`anyscale policy set`" + ` instead."}}`})
	if !strings.Contains(policy, "anyscale policy set' to manage this member") {
		t.Errorf("Policy API refusal lost its hint:\n%s", policy)
	}

	other := collaboratorErrorDiagnosticDetail(&UnexpectedStatusError{StatusCode: 403, Body: `{"error":{"detail":"You cannot modify your own permission level."}}`})
	if other != "You cannot modify your own permission level." {
		t.Errorf("unrelated error was altered: %q", other)
	}
}

// Drives OrganizationInvitationResource.Create end to end against a backend that answers the
// invitation POST with the directory-sync 409, so the diagnostic is proven at its call site and
// not only in the shared helper.
//
// Mutation check: removing the directorySyncedInvitationFragment branch in Create falls through
// to AddAPIError, whose summary is "API Request Failed", and fails this test.
func TestOrganizationInvitationCreate_DirectorySyncedOrganization(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v2/userinfo/":
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"result":{"organizations":[{"sso_mode":"off"}]}}`))
		case "/api/v2/organization_invitations/":
			w.WriteHeader(http.StatusConflict)
			_, _ = w.Write([]byte(directorySyncedInvitation409))
		default:
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(server.Close)

	ctx := context.Background()
	r := &OrganizationInvitationResource{client: NewClientWithToken(server.URL, "test-token")}
	var schemaResp resource.SchemaResponse
	r.Schema(ctx, resource.SchemaRequest{}, &schemaResp)

	plan := tfsdk.Plan{Schema: schemaResp.Schema}
	if diags := plan.Set(ctx, &OrganizationInvitationResourceModel{
		ID:             types.StringUnknown(),
		Email:          types.StringValue("new.hire@example.com"),
		OrganizationID: types.StringUnknown(),
		CreatedAt:      types.StringUnknown(),
		ExpiresAt:      types.StringUnknown(),
		AcceptedAt:     types.StringUnknown(),
		Status:         types.StringUnknown(),
	}); diags.HasError() {
		t.Fatalf("failed to build plan: %v", diags)
	}

	resp := &resource.CreateResponse{State: tfsdk.State{Schema: schemaResp.Schema}}
	r.Create(ctx, resource.CreateRequest{Plan: plan}, resp)

	if !resp.Diagnostics.HasError() || len(resp.Diagnostics.Errors()) != 1 {
		t.Fatalf("diagnostics = %v, want exactly one error", resp.Diagnostics)
	}
	got := resp.Diagnostics.Errors()[0]
	if got.Summary() != "Organization Membership Is Managed By Directory Sync" {
		t.Errorf("summary = %q, want the directory-sync summary", got.Summary())
	}
	for _, want := range []string{"syncs its users from your identity provider", "new.hire@example.com", "identity provider instead"} {
		if !strings.Contains(got.Detail(), want) {
			t.Errorf("detail missing %q:\n%s", want, got.Detail())
		}
	}
}
