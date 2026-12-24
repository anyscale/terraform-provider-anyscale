package provider

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

// mockOrgUserRoleServer is a scripted stand-in for the four organization
// collaborator endpoints this resource touches, plus the member DELETE it must
// never call.
//
// The single most important fixture behavior here is deliberate and looks like
// a bug if you skim it: the LIST endpoint always reports additional_roles as an
// empty slice, no matter what deny roles the member really holds, while the
// SINGULAR per-user endpoint reports the real set. That is not mock
// convenience - it is the real API's behavior (the list formatter hardcodes the
// field), and it is the entire reason findOrgCollaboratorByEmail has to make a
// second call. A mock that served the true roles from the list would let a
// list-only Read pass, which is exactly the shape of miss that has shipped bugs
// in this repo before.
//
// Every request is recorded in an ordered callLog as "METHOD path", and the
// last request body per write endpoint is captured both decoded and raw, so
// tests can assert on what was SENT rather than only on the final state - the
// two write paths can converge on the same end state while differing on the one
// thing that matters (which endpoint carried the write).
type mockOrgUserRoleServer struct {
	mu sync.Mutex

	// members: lowercased email -> the member's current backend state.
	members map[string]*orgUserRoleMemberFixture

	callLog []string

	// Last decoded + raw bodies per write endpoint. The raw copy matters for
	// additional_roles specifically: a decoded []string cannot distinguish a
	// field that arrived as [] from one that arrived as null or was omitted,
	// and "sent an explicit empty array" is precisely what one of the tests
	// below asserts.
	lastLegacyBody    *UpdateOrganizationCollaboratorRequest
	lastLegacyRaw     string
	lastRolesBody     *SetOrganizationRolesRequest
	lastRolesRaw      string
	rolesEndpoint501  bool
	rolesEndpoint501D string

	// selfModification, when true, makes every write endpoint (legacy PUT, roles
	// PUT) answer 403 with the real backend's own self-modification detail text
	// instead of performing the write. Named after the production predicate it
	// exists to exercise: orgSelfModification matches on the substring "your own"
	// in the detail, which is exactly what the real backend sends and exactly what
	// no acceptance-test fixture had ever produced before this test existed.
	selfModification bool

	// directoryManaged, when true, makes both write endpoints answer 409 with the text a
	// directory-synced organization's backend sends for a member its identity provider
	// manages. A roles-endpoint 501 still takes precedence so the legacy fallback can be reached.
	directoryManaged bool

	// converted, when true, makes every collaborator read report the wire shape a converted
	// organization returns - no base_role, additional_roles a hardcoded empty list, and
	// permission_level the constant "collaborator" even for an owner - and every write answer
	// the converted-organization 409. See setConverted.
	converted bool
}

// setConverted flips the mock between the legacy and converted wire shapes.
func (s *mockOrgUserRoleServer) setConverted(converted bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.converted = converted
}

// orgUserRoleMemberFixture is one organization member's backend state. Named with the
// orgUserRole prefix rather than the plain orgMemberFixture to avoid a name collision with a
// fixture type in resource_cloud_user_role_test.go, since removed - kept as-is rather than
// renamed, since renaming now would touch every call site for no behavioral benefit.
type orgUserRoleMemberFixture struct {
	identityID string
	userID     string
	// email keeps the ORIGINAL casing the fixture was seeded with, while the
	// map key is lowercased - so the EqualFold match in
	// findOrgCollaboratorByEmail/resolveIdentityForEmail is genuinely
	// exercised rather than trivially satisfied.
	email           string
	baseRole        string
	additionalRoles []string
	// serviceAccount marks a service account. The list endpoint returns service accounts
	// only when asked for them (see handleList).
	serviceAccount bool
}

func newMockOrgUserRoleServer(t *testing.T) (*httptest.Server, *mockOrgUserRoleServer) {
	t.Helper()
	s := &mockOrgUserRoleServer{
		members:           map[string]*orgUserRoleMemberFixture{},
		rolesEndpoint501D: "Feature is not enabled for this organization.",
	}
	server := httptest.NewServer(http.HandlerFunc(s.handle))
	t.Cleanup(server.Close)
	return server, s
}

// seedMember registers an existing organization member. This resource manages
// the role of someone who is ALREADY a member and never adds one, so every
// test must seed its target first, exactly as reality requires.
func (s *mockOrgUserRoleServer) seedMember(email, identityID, userID, baseRole string, additionalRoles []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.members[strings.ToLower(email)] = &orgUserRoleMemberFixture{
		identityID:      identityID,
		userID:          userID,
		email:           email,
		baseRole:        baseRole,
		additionalRoles: append([]string{}, additionalRoles...),
	}
}

// seedServiceAccount registers an existing service account member.
func (s *mockOrgUserRoleServer) seedServiceAccount(email, identityID, userID, baseRole string) {
	s.seedMember(email, identityID, userID, baseRole, nil)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.members[strings.ToLower(email)].serviceAccount = true
}

func (s *mockOrgUserRoleServer) handle(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")

	// Local name is reqPath, not path: the framework's path package is imported
	// in this file for path.Root, and shadowing it here would be a trap for the
	// next reader even though the compiler allows it.
	reqPath := r.URL.Path
	s.callLog = append(s.callLog, fmt.Sprintf("%s %s", r.Method, reqPath))

	const collabBase = "/api/v2/organization_collaborators/"

	switch {
	case r.Method == http.MethodGet && reqPath == collabBase:
		s.handleList(w, r)
	case r.Method == http.MethodGet && strings.HasPrefix(reqPath, collabBase):
		s.handleSingular(w, strings.TrimPrefix(reqPath, collabBase))
	case r.Method == http.MethodPut && s.converted && strings.HasPrefix(reqPath, collabBase):
		// A converted organization refuses every legacy access write with this 409
		// (LEGACY_PERMISSION_WRITE_REFUSED in converted_organizations.py).
		w.WriteHeader(http.StatusConflict)
		_, _ = fmt.Fprint(w, `{"error":{"detail":"This organization uses role bindings. Manage access in Users & IAM or with the role bindings API."}}`)
	case r.Method == http.MethodPut && strings.HasPrefix(reqPath, collabBase) && strings.HasSuffix(reqPath, "/roles"):
		s.handleSetRoles(w, r, strings.TrimSuffix(strings.TrimPrefix(reqPath, collabBase), "/roles"))
	case r.Method == http.MethodPut && strings.HasPrefix(reqPath, collabBase):
		s.handleSetPermissionLevel(w, r, strings.TrimPrefix(reqPath, collabBase))
	case r.Method == http.MethodDelete && strings.HasPrefix(reqPath, collabBase):
		// Answered 204, deliberately. If this endpoint returned an error the
		// tests below could pass for the wrong reason - a Delete that wrongly
		// evicted the member would fail on the error rather than on the fact
		// that it called this at all. The assertion is on the call log.
		s.handleMemberDelete(w, strings.TrimPrefix(reqPath, collabBase))
	default:
		w.WriteHeader(http.StatusNotFound)
		_, _ = fmt.Fprintf(w, `{"error":{"detail":"not found: %s %s"}}`, r.Method, reqPath)
	}
}

// handleList serves GET /api/v2/organization_collaborators the way the backend filters it
// (organization_collaborators.py, confirmed against the live API 2026-11-03): email is a
// case-insensitive substring match; with no type parameter only user accounts are returned;
// is_service_account=true returns only service accounts; collaborator_type, when set, takes
// priority and an unknown value is a 422.
//
// additional_roles is hardcoded to [] here on purpose - see the type comment.
func (s *mockOrgUserRoleServer) handleList(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	emailFilter := strings.ToLower(q.Get("email"))
	wantUsers, wantServiceAccounts := true, false
	switch q.Get("collaborator_type") {
	case "all_accounts":
		wantUsers, wantServiceAccounts = true, true
	case "only_service_accounts":
		wantUsers, wantServiceAccounts = false, true
	case "only_user_accounts":
	case "":
		if q.Get("is_service_account") == "true" {
			wantUsers, wantServiceAccounts = false, true
		}
	default:
		w.WriteHeader(http.StatusUnprocessableEntity)
		_, _ = fmt.Fprint(w, `{"error":{"detail":"query.collaborator_type: value is not a valid enumeration member"}}`)
		return
	}

	results := make([]OrganizationCollaboratorResult, 0, len(s.members))
	for email, m := range s.members {
		if emailFilter != "" && !strings.Contains(email, emailFilter) {
			continue
		}
		if (m.serviceAccount && !wantServiceAccounts) || (!m.serviceAccount && !wantUsers) {
			continue
		}
		results = append(results, s.collaboratorLocked(m, false))
	}

	listResp := OrganizationCollaboratorsListResponse{Results: results}
	listResp.Metadata.Total = len(results)
	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(listResp)
}

// collaboratorLocked renders a member fixture in the wire shape the current mode
// uses. Legacy reports the fixture's own base_role and permission_level;
// converted reports what a converted organization returns for EVERY member,
// whatever the fixture holds - no base_role at all, permission_level the constant
// "collaborator", and additional_roles an empty list.
//
// withAdditionalRoles selects the singular GET's shape (the member's REAL deny
// roles) over the list's, which the real formatter hardcodes to empty - a false
// empty rather than a missing value.
//
// Caller must hold s.mu.
func (s *mockOrgUserRoleServer) collaboratorLocked(m *orgUserRoleMemberFixture, withAdditionalRoles bool) OrganizationCollaboratorResult {
	result := OrganizationCollaboratorResult{
		ID:              m.identityID,
		UserID:          &m.userID,
		Email:           m.email,
		PermissionLevel: m.baseRole,
		CreatedAt:       "2026-07-28T00:00:00.000000+00:00",
		BaseRole:        strPtr(m.baseRole),
	}
	if withAdditionalRoles {
		result.AdditionalRoles = append([]string{}, m.additionalRoles...)
	} else {
		result.AdditionalRoles = []string{}
	}
	if s.converted {
		result.PermissionLevel = "collaborator"
		result.BaseRole = nil
		result.AdditionalRoles = []string{}
	}
	return result
}

// handleSingular serves GET /api/v2/organization_collaborators/{user_id} - the
// only read path that reports a member's REAL additional_roles. Keyed by
// user_id, not identity_id.
func (s *mockOrgUserRoleServer) handleSingular(w http.ResponseWriter, userID string) {
	m := s.memberByUserIDLocked(userID)
	if m == nil {
		w.WriteHeader(http.StatusNotFound)
		_, _ = fmt.Fprintf(w, `{"error":{"detail":"No user found with id %s."}}`, userID)
		return
	}

	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(OrganizationCollaboratorSingularResponse{
		Result: s.collaboratorLocked(m, true),
	})
}

// handleSetRoles serves the GATED
// PUT /api/v2/organization_collaborators/{user_id}/roles - the only path that
// can write a base role and additional roles together, and the only one that
// can CLEAR additional roles.
func (s *mockOrgUserRoleServer) handleSetRoles(w http.ResponseWriter, r *http.Request, userID string) {
	raw, _ := io.ReadAll(r.Body)
	s.lastRolesRaw = string(raw)

	var body SetOrganizationRolesRequest
	_ = json.Unmarshal(raw, &body)
	// Captured as a detached copy: storing the decoded slice directly would
	// leave the capture aliasing the same backing array the fixture below
	// mutates, so a later write could silently rewrite what a test believes it
	// observed on the wire.
	captured := SetOrganizationRolesRequest{BaseRole: body.BaseRole}
	if body.AdditionalRoles != nil {
		captured.AdditionalRoles = append([]string{}, body.AdditionalRoles...)
	}
	s.lastRolesBody = &captured

	if s.rolesEndpoint501 {
		// The feature-gate response: the roles API is behind an organization
		// flag, surfaced as a 501.
		w.WriteHeader(http.StatusNotImplemented)
		_, _ = fmt.Fprintf(w, `{"error":{"detail":%q}}`, s.rolesEndpoint501D)
		return
	}

	if s.directoryManaged {
		writeDirectoryManagedConflict(w)
		return
	}

	if s.selfModification {
		// Real backend text, confirmed against
		// organization_collaborators_service.py's _validate_user_for_role_change
		// guard, which set_roles shares with the legacy endpoint.
		w.WriteHeader(http.StatusForbidden)
		_, _ = fmt.Fprint(w, `{"error":{"detail":"You cannot modify your own permission level."}}`)
		return
	}

	m := s.memberByUserIDLocked(userID)
	if m == nil {
		w.WriteHeader(http.StatusNotFound)
		_, _ = fmt.Fprintf(w, `{"error":{"detail":"No user found with id %s."}}`, userID)
		return
	}

	m.baseRole = body.BaseRole
	m.additionalRoles = append([]string{}, body.AdditionalRoles...)
	w.WriteHeader(http.StatusNoContent)
}

// handleSetPermissionLevel serves the LEGACY, ungated
// PUT /api/v2/organization_collaborators/{identity_id}. Its body has exactly
// one slot, so it structurally cannot express deny roles - it leaves whatever
// additional_roles the member already had untouched, which is the real
// behavior that makes it unusable for clearing them.
func (s *mockOrgUserRoleServer) handleSetPermissionLevel(w http.ResponseWriter, r *http.Request, identityID string) {
	raw, _ := io.ReadAll(r.Body)
	s.lastLegacyRaw = string(raw)

	var body UpdateOrganizationCollaboratorRequest
	_ = json.Unmarshal(raw, &body)
	captured := body
	s.lastLegacyBody = &captured

	if s.directoryManaged {
		writeDirectoryManagedConflict(w)
		return
	}

	if s.selfModification {
		w.WriteHeader(http.StatusForbidden)
		_, _ = fmt.Fprint(w, `{"error":{"detail":"You cannot modify your own permission level."}}`)
		return
	}

	m := s.memberByIdentityIDLocked(identityID)
	if m == nil {
		w.WriteHeader(http.StatusNotFound)
		_, _ = fmt.Fprintf(w, `{"error":{"detail":"No identity found with id %s."}}`, identityID)
		return
	}

	m.baseRole = body.PermissionLevel
	w.WriteHeader(http.StatusNoContent)
}

// handleMemberDelete serves DELETE /api/v2/organization_collaborators/{identity_id},
// the endpoint that removes a human from the organization entirely. This
// resource must never call it; the fixture answers successfully so that a
// regression surfaces as an unwanted call-log entry rather than as an error.
func (s *mockOrgUserRoleServer) handleMemberDelete(w http.ResponseWriter, identityID string) {
	for email, m := range s.members {
		if m.identityID == identityID {
			delete(s.members, email)
			break
		}
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *mockOrgUserRoleServer) memberByUserIDLocked(userID string) *orgUserRoleMemberFixture {
	for _, m := range s.members {
		if m.userID == userID {
			return m
		}
	}
	return nil
}

func (s *mockOrgUserRoleServer) memberByIdentityIDLocked(identityID string) *orgUserRoleMemberFixture {
	for _, m := range s.members {
		if m.identityID == identityID {
			return m
		}
	}
	return nil
}

func (s *mockOrgUserRoleServer) callLogSnapshot() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]string, len(s.callLog))
	copy(out, s.callLog)
	return out
}

func (s *mockOrgUserRoleServer) legacyBody() *UpdateOrganizationCollaboratorRequest {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.lastLegacyBody
}

func (s *mockOrgUserRoleServer) rolesBody() (*SetOrganizationRolesRequest, string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.lastRolesBody, s.lastRolesRaw
}

func (s *mockOrgUserRoleServer) memberState(t *testing.T, email string) orgUserRoleMemberFixture {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	m, ok := s.members[strings.ToLower(email)]
	if !ok {
		t.Fatalf("member %s is no longer present in the fixture", email)
	}
	return *m
}

// orgRoleCallLogHas reports whether an exact "METHOD path" call was made.
func orgRoleCallLogHas(log []string, call string) bool {
	for _, c := range log {
		if c == call {
			return true
		}
	}
	return false
}

// orgRoleCallLogHasRolesPUT reports whether ANY call hit the gated roles
// endpoint, without the test needing to know the user_id in the path.
func orgRoleCallLogHasRolesPUT(log []string) bool {
	for _, c := range log {
		if strings.HasPrefix(c, "PUT ") && strings.HasSuffix(c, "/roles") {
			return true
		}
	}
	return false
}

// orgRoleCallLogHasMemberDelete reports whether the member-eviction DELETE was
// called at all - the single call this resource must never make.
func orgRoleCallLogHasMemberDelete(log []string) bool {
	for _, c := range log {
		if strings.HasPrefix(c, "DELETE ") {
			return true
		}
	}
	return false
}

// runOrganizationUserRoleCreate drives OrganizationUserRoleResource's real
// Create() end to end, the same pattern resource_cloud_user_role_test.go
// established.
func runOrganizationUserRoleCreate(t *testing.T, r *OrganizationUserRoleResource, plan OrganizationUserRoleResourceModel) (OrganizationUserRoleResourceModel, diag.Diagnostics) {
	t.Helper()
	ctx := context.Background()

	var schemaResp resource.SchemaResponse
	r.Schema(ctx, resource.SchemaRequest{}, &schemaResp)
	if schemaResp.Diagnostics.HasError() {
		t.Fatalf("failed to build schema: %v", schemaResp.Diagnostics)
	}

	tfPlan := tfsdk.Plan{Schema: schemaResp.Schema}
	if diags := tfPlan.Set(ctx, &plan); diags.HasError() {
		t.Fatalf("failed to build plan fixture: %v", diags)
	}
	tfState := tfsdk.State{Schema: schemaResp.Schema}

	// Build the CONFIG too, because that - not the plan - is what selects the
	// write path. Rule: a plan value that is Null or Unknown means the config
	// omitted the attribute; a known value means it declared it. That mapping is
	// exact for Create, where there is no prior state for UseStateForUnknown to
	// carry forward.
	configModel := plan
	if plan.DenyRoles.IsUnknown() {
		configModel.DenyRoles = types.ListNull(types.StringType)
	}
	// tfsdk.Config has no Set method (only Plan and State do), so the value tree
	// is built through a throwaway Plan and its Raw is reused.
	configCarrier := tfsdk.Plan{Schema: schemaResp.Schema}
	if diags := configCarrier.Set(ctx, &configModel); diags.HasError() {
		t.Fatalf("failed to build config fixture: %v", diags)
	}
	tfConfig := tfsdk.Config{Schema: schemaResp.Schema, Raw: configCarrier.Raw}

	createResp := &resource.CreateResponse{State: tfState}
	r.Create(ctx, resource.CreateRequest{Plan: tfPlan, Config: tfConfig}, createResp)

	if createResp.Diagnostics.HasError() {
		return OrganizationUserRoleResourceModel{}, createResp.Diagnostics
	}

	var result OrganizationUserRoleResourceModel
	if getDiags := createResp.State.Get(ctx, &result); getDiags.HasError() {
		t.Fatalf("failed to decode result state: %v", getDiags)
	}
	return result, createResp.Diagnostics
}

// runOrganizationUserRoleRead drives the real Read() against a state model.
func runOrganizationUserRoleRead(t *testing.T, r *OrganizationUserRoleResource, state OrganizationUserRoleResourceModel) (OrganizationUserRoleResourceModel, diag.Diagnostics) {
	t.Helper()
	ctx := context.Background()

	var schemaResp resource.SchemaResponse
	r.Schema(ctx, resource.SchemaRequest{}, &schemaResp)
	if schemaResp.Diagnostics.HasError() {
		t.Fatalf("failed to build schema: %v", schemaResp.Diagnostics)
	}

	tfState := tfsdk.State{Schema: schemaResp.Schema}
	if diags := tfState.Set(ctx, &state); diags.HasError() {
		t.Fatalf("failed to build state fixture: %v", diags)
	}

	readResp := &resource.ReadResponse{State: tfState}
	r.Read(ctx, resource.ReadRequest{State: tfState}, readResp)

	if readResp.Diagnostics.HasError() {
		return OrganizationUserRoleResourceModel{}, readResp.Diagnostics
	}
	if readResp.State.Raw.IsNull() {
		t.Fatal("Read removed the resource from state; expected it to refresh an existing member")
	}

	var result OrganizationUserRoleResourceModel
	if getDiags := readResp.State.Get(ctx, &result); getDiags.HasError() {
		t.Fatalf("failed to decode result state: %v", getDiags)
	}
	return result, readResp.Diagnostics
}

// runOrganizationUserRoleDelete drives the real Delete() against a state model.
// runOrganizationUserRoleDelete drives Delete's real body.
//
// denyRolesDeclared is passed EXPLICITLY rather than derived from state, because
// that is how the resource itself works: authority over deny_roles is recorded
// in provider private state at Create/Update time and read back here. State
// cannot answer it - deny_roles is Optional+Computed, so a refresh populates it
// for every member whether or not the config ever declared it, which is exactly
// the bug this seam exists to prevent regressing. The private-state type is
// internal to the framework and cannot be constructed in a unit test, so Delete
// reads it and delegates to this testable core.
func runOrganizationUserRoleDelete(t *testing.T, r *OrganizationUserRoleResource, state OrganizationUserRoleResourceModel, denyRolesDeclared bool) diag.Diagnostics {
	t.Helper()
	return r.deleteOrganizationRole(context.Background(), state, denyRolesDeclared)
}

// orgDenyRolesList builds a known deny_roles list fixture. types.ListValueMust
// (rather than ListValueFrom) is used deliberately for the empty case, so the
// fixture is unambiguously an EMPTY LIST and can never be mistaken for null.
func orgDenyRolesList(values ...string) types.List {
	elems := make([]attr.Value, 0, len(values))
	for _, v := range values {
		elems = append(elems, types.StringValue(v))
	}
	return types.ListValueMust(types.StringType, elems)
}

func orgDenyRolesStrings(t *testing.T, l types.List) []string {
	t.Helper()
	if l.IsNull() || l.IsUnknown() {
		t.Fatalf("expected a known, non-null deny_roles list, got %v", l)
	}
	var out []string
	if diags := l.ElementsAs(context.Background(), &out, false); diags.HasError() {
		t.Fatalf("failed to decode deny_roles: %v", diags)
	}
	return out
}

// TestOrganizationUserRoleCreate_DenyRolesOmittedWritesBaseRoleThroughRolesAPI:
// with deny_roles omitted, the base role is written through the roles API (so
// SpiceDB, which the console and permission checks read, moves with it) and the
// member's CURRENT deny roles are sent back unchanged. The legacy endpoint is
// Postgres-only and must not be used while the roles API is available.
//
// The member is seeded with a NON-empty deny set, because an empty one cannot
// tell "sent back unchanged" from "sent []".
func TestOrganizationUserRoleCreate_DenyRolesOmittedWritesBaseRoleThroughRolesAPI(t *testing.T) {
	for _, tc := range []struct {
		name      string
		denyRoles types.List
	}{
		{"null (never declared)", types.ListNull(types.StringType)},
		{"unknown (omitted on Create, as the framework presents it)", types.ListUnknown(types.StringType)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			httpServer, mock := newMockOrgUserRoleServer(t)
			r := &OrganizationUserRoleResource{client: NewClientWithToken(httpServer.URL, "test-token")}
			mock.seedMember("Omitted@Example.com", "ide_omitted", "usr_omitted", "collaborator", []string{"image_reader_no_base_images"})

			plan := OrganizationUserRoleResourceModel{
				Email:     types.StringValue("omitted@example.com"),
				BaseRole:  types.StringValue("owner"),
				DenyRoles: tc.denyRoles,
			}

			result, diags := runOrganizationUserRoleCreate(t, r, plan)
			if diags.HasError() {
				t.Fatalf("unexpected error: %v", diags)
			}

			log := mock.callLogSnapshot()
			if orgRoleCallLogHas(log, "PUT /api/v2/organization_collaborators/ide_omitted") {
				t.Fatalf("the legacy Postgres-only endpoint must not be used while the roles API is available - call log: %v", log)
			}
			body, raw := mock.rolesBody()
			if body == nil {
				t.Fatalf("expected the roles endpoint to be called, got call log: %v", log)
			}
			if body.BaseRole != "owner" {
				t.Errorf("roles body base_role = %q, want %q", body.BaseRole, "owner")
			}
			if len(body.AdditionalRoles) != 1 || body.AdditionalRoles[0] != "image_reader_no_base_images" {
				t.Errorf("roles body additional_roles = %v (raw %s), want the member's current deny roles sent back unchanged", body.AdditionalRoles, raw)
			}

			got := mock.memberState(t, "omitted@example.com")
			if got.baseRole != "owner" {
				t.Errorf("member base role = %q, want %q", got.baseRole, "owner")
			}
			if len(got.additionalRoles) != 1 || got.additionalRoles[0] != "image_reader_no_base_images" {
				t.Errorf("member deny roles = %v, want unchanged", got.additionalRoles)
			}
			if result.BaseRole.ValueString() != "owner" {
				t.Errorf("state base_role = %q, want %q", result.BaseRole.ValueString(), "owner")
			}
			if result.IdentityID.ValueString() != "ide_omitted" || result.UserID.ValueString() != "usr_omitted" {
				t.Errorf("got identity_id=%q user_id=%q, want ide_omitted/usr_omitted resolved from email",
					result.IdentityID.ValueString(), result.UserID.ValueString())
			}
		})
	}
}

// With the roles API not enabled (501), a base_role-only write falls back to the
// legacy endpoint, which is the only write path in such an organization, and
// leaves deny roles untouched.
func TestOrganizationUserRoleCreate_DenyRolesOmittedFallsBackToLegacyOn501(t *testing.T) {
	httpServer, mock := newMockOrgUserRoleServer(t)
	mock.rolesEndpoint501 = true
	r := &OrganizationUserRoleResource{client: NewClientWithToken(httpServer.URL, "test-token")}
	mock.seedMember("Omitted@Example.com", "ide_omitted", "usr_omitted", "collaborator", []string{"image_reader"})

	result, diags := runOrganizationUserRoleCreate(t, r, OrganizationUserRoleResourceModel{
		Email:     types.StringValue("omitted@example.com"),
		BaseRole:  types.StringValue("owner"),
		DenyRoles: types.ListNull(types.StringType),
	})
	if diags.HasError() {
		t.Fatalf("a 501 from the roles API must fall back, not fail: %v", diags)
	}
	log := mock.callLogSnapshot()
	if !orgRoleCallLogHas(log, "PUT /api/v2/organization_collaborators/ide_omitted") {
		t.Fatalf("expected the legacy fallback PUT, got call log: %v", log)
	}
	if body := mock.legacyBody(); body == nil || body.PermissionLevel != "owner" {
		t.Errorf("legacy body = %+v, want permission_level owner", body)
	}
	if got := mock.memberState(t, "omitted@example.com"); got.baseRole != "owner" || len(got.additionalRoles) != 1 {
		t.Errorf("member = %+v, want base owner with deny roles untouched", got)
	}
	if result.BaseRole.ValueString() != "owner" {
		t.Errorf("state base_role = %q", result.BaseRole.ValueString())
	}
}

// Any other failure of the roles write is an error: falling back to the legacy
// endpoint would write Postgres only and report success.
func TestOrganizationUserRoleCreate_DenyRolesOmittedDoesNotFallBackOnOtherErrors(t *testing.T) {
	httpServer, mock := newMockOrgUserRoleServer(t)
	mock.selfModification = true // roles PUT answers 403
	r := &OrganizationUserRoleResource{client: NewClientWithToken(httpServer.URL, "test-token")}
	mock.seedMember("Omitted@Example.com", "ide_omitted", "usr_omitted", "collaborator", nil)

	_, diags := runOrganizationUserRoleCreate(t, r, OrganizationUserRoleResourceModel{
		Email:     types.StringValue("omitted@example.com"),
		BaseRole:  types.StringValue("owner"),
		DenyRoles: types.ListNull(types.StringType),
	})
	if !diags.HasError() {
		t.Fatal("a 403 from the roles API must be reported")
	}
	if orgRoleCallLogHas(mock.callLogSnapshot(), "PUT /api/v2/organization_collaborators/ide_omitted") {
		t.Fatalf("a non-501 failure must not fall back to the legacy endpoint: %v", mock.callLogSnapshot())
	}
}

// TestOrganizationUserRoleCreate_DenyRolesEmptyListDeclaredUsesRolesPath is the
// other half of the split, and it closes a hole that fails SILENTLY under
// apply: an explicit empty list means "clear this member's deny roles", and the
// legacy endpoint structurally cannot do that - it has one slot, carries only
// permission_level, and leaves additional_roles exactly as it found them. A
// declared-check that tested len(elements) > 0 would route an explicit [] to
// the legacy path, report success, and leave the deny roles in place.
//
// So an explicit [] must reach the gated roles endpoint AND arrive there as a
// real empty JSON array, which is asserted against the raw wire body - a
// decoded []string cannot tell [] apart from null or an omitted field.
func TestOrganizationUserRoleCreate_DenyRolesEmptyListDeclaredUsesRolesPath(t *testing.T) {
	for _, tc := range []struct {
		name      string
		denyRoles types.List
		wantWire  string
		wantRoles []string
	}{
		{
			name:      "explicit empty list clears deny roles",
			denyRoles: orgDenyRolesList(),
			wantWire:  `"additional_roles":[]`,
			wantRoles: []string{},
		},
		{
			name:      "non-empty list sets deny roles",
			denyRoles: orgDenyRolesList("image_reader"),
			wantWire:  `"additional_roles":["image_reader"]`,
			wantRoles: []string{"image_reader"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			httpServer, mock := newMockOrgUserRoleServer(t)
			r := &OrganizationUserRoleResource{client: NewClientWithToken(httpServer.URL, "test-token")}
			// Seeded WITH a deny role already present, so "clear it" is an
			// observable state change rather than a no-op that any path passes.
			mock.seedMember("declared@example.com", "ide_declared", "usr_declared", "collaborator", []string{"image_reader_no_base_images"})

			plan := OrganizationUserRoleResourceModel{
				Email:     types.StringValue("declared@example.com"),
				BaseRole:  types.StringValue("collaborator"),
				DenyRoles: tc.denyRoles,
			}

			result, diags := runOrganizationUserRoleCreate(t, r, plan)
			if diags.HasError() {
				t.Fatalf("unexpected error: %v", diags)
			}

			log := mock.callLogSnapshot()
			if !orgRoleCallLogHas(log, "PUT /api/v2/organization_collaborators/usr_declared/roles") {
				t.Fatalf("declared deny_roles must route to the gated roles endpoint keyed by user_id, got call log: %v", log)
			}
			if orgRoleCallLogHas(log, "PUT /api/v2/organization_collaborators/ide_declared") {
				t.Fatalf("declared deny_roles must NOT be written through the legacy endpoint, which cannot express them at all - call log: %v", log)
			}

			body, raw := mock.rolesBody()
			if body == nil {
				t.Fatal("expected a decoded roles request body, got none")
			}
			if body.BaseRole != "collaborator" {
				t.Errorf("roles body base_role = %q, want %q", body.BaseRole, "collaborator")
			}
			if body.AdditionalRoles == nil {
				t.Error("roles body additional_roles decoded as nil; the API requires the field and rejects null")
			}
			if !strings.Contains(strings.ReplaceAll(raw, " ", ""), tc.wantWire) {
				t.Errorf("roles request body on the wire = %s, want it to contain %s", raw, tc.wantWire)
			}

			gotMember := mock.memberState(t, "declared@example.com")
			if strings.Join(gotMember.additionalRoles, ",") != strings.Join(tc.wantRoles, ",") {
				t.Errorf("member additional_roles = %v, want %v", gotMember.additionalRoles, tc.wantRoles)
			}
			if got := orgDenyRolesStrings(t, result.DenyRoles); strings.Join(got, ",") != strings.Join(tc.wantRoles, ",") {
				t.Errorf("state deny_roles = %v, want %v", got, tc.wantRoles)
			}
		})
	}
}

// TestOrganizationUserRoleRead_UsesSingularEndpointNotListForDenyRoles is the
// false-empty regression test. The list endpoint reports additional_roles as []
// for EVERY member regardless of their real roles, so a Read that sources deny
// roles from the list returns a confident, wrong answer - not an obviously
// missing one. The bug it produces is a permanent phantom diff (or, worse,
// state that says a restriction was lifted when it was not).
//
// The fixture below is exactly that trap: the member really holds
// ["image_reader"], the list says [], and only the singular per-user GET tells
// the truth.
func TestOrganizationUserRoleRead_UsesSingularEndpointNotListForDenyRoles(t *testing.T) {
	httpServer, mock := newMockOrgUserRoleServer(t)
	r := &OrganizationUserRoleResource{client: NewClientWithToken(httpServer.URL, "test-token")}
	mock.seedMember("hydrated@example.com", "ide_hydrated", "usr_hydrated", "collaborator", []string{"image_reader"})

	// PLACEBO GUARD, not a redundant check: this test only proves anything
	// while the list endpoint is genuinely lying. If the fixture ever drifted
	// to serve real additional_roles from the list, a list-only Read would
	// satisfy every assertion below and this test would quietly stop
	// protecting the two-step read.
	listOnly, err := listAllOrganizationCollaborators(context.Background(), r.client, nil)
	if err != nil {
		t.Fatalf("precondition query failed: %v", err)
	}
	if len(listOnly) != 1 || len(listOnly[0].AdditionalRoles) != 0 {
		t.Fatalf("precondition failed: the list endpoint must report a FALSE EMPTY additional_roles (real API behavior) for this test to prove anything, got %+v", listOnly)
	}

	state := OrganizationUserRoleResourceModel{
		ID:         types.StringValue("hydrated@example.com"),
		Email:      types.StringValue("hydrated@example.com"),
		UserID:     types.StringValue("usr_hydrated"),
		IdentityID: types.StringValue("ide_hydrated"),
		BaseRole:   types.StringValue("collaborator"),
		DenyRoles:  orgDenyRolesList("image_reader"),
	}

	result, diags := runOrganizationUserRoleRead(t, r, state)
	if diags.HasError() {
		t.Fatalf("unexpected error: %v", diags)
	}

	got := orgDenyRolesStrings(t, result.DenyRoles)
	if len(got) != 1 || got[0] != "image_reader" {
		t.Errorf("deny_roles = %v, want [image_reader] - reading them off the list endpoint yields a false empty", got)
	}

	log := mock.callLogSnapshot()
	if !orgRoleCallLogHas(log, "GET /api/v2/organization_collaborators/usr_hydrated") {
		t.Errorf("expected the singular per-user GET (the only read path that reports real additional_roles), got call log: %v", log)
	}
}

// TestOrganizationUserRoleDelete_ClearsDenyRolesAndNeverEvictsMember guards the
// resource's most consequential boundary: destroying a ROLE must never remove a
// HUMAN from the organization.
//
// There is no DELETE endpoint for organization roles at all - the only DELETE
// under /api/v2/organization_collaborators removes the person entirely, which
// would make this resource authoritative over membership, which it deliberately
// is not. So that call must appear nowhere in the call log for ANY variant, and
// that is the assertion both subtests share.
//
// What destroy DOES do splits by whether this resource ever took authority over
// deny_roles - "remove what this resource granted, leave what it merely
// changed":
//
//   - declared: the deny roles are cleared through the gated roles endpoint,
//     with the member's CURRENT base_role sent back unchanged (that endpoint is
//     a SET over the pair, so omitting it would rewrite the base role as a side
//     effect of clearing).
//   - omitted: nothing is written at all.
//
// base_role is left in place either way, deliberately: it has no absent state,
// and demoting an organization owner on destroy could strip their access across
// every cloud in the organization. Because that makes destroy a partial or
// total no-op, it must WARN rather than pass silently - an undisclosed no-op
// after "destroy 1 resource" is its own bug, so both subtests assert the
// warning too.
func TestOrganizationUserRoleDelete_ClearsDenyRolesAndNeverEvictsMember(t *testing.T) {
	// NOTE both cases carry the SAME populated state.DenyRoles. That is the
	// regression guard: deny_roles is Optional+Computed, so a refresh - which a
	// destroy always performs first - populates it for every member regardless of
	// whether the config ever declared it. A Delete that decides authority from
	// state therefore clears deny roles for everyone. Only denyRolesDeclared,
	// which comes from private state recorded at Create/Update from CONFIG,
	// distinguishes these two cases. If the two rows differed in state as well,
	// this test would pass against the buggy state-based implementation.
	for _, tc := range []struct {
		name              string
		denyRoles         types.List
		denyRolesDeclared bool
		wantWrite         bool
		wantWarning       string
	}{
		{
			name:              "deny_roles never managed writes nothing and says so",
			denyRoles:         orgDenyRolesList("image_reader"),
			denyRolesDeclared: false,
			wantWrite:         false,
			wantWarning:       "Organization Role Left In Place",
		},
		{
			name:              "deny_roles managed clears them via the gated roles endpoint",
			denyRoles:         orgDenyRolesList("image_reader"),
			denyRolesDeclared: true,
			wantWrite:         true,
			wantWarning:       "Organization Base Role Left In Place",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			httpServer, mock := newMockOrgUserRoleServer(t)
			r := &OrganizationUserRoleResource{client: NewClientWithToken(httpServer.URL, "test-token")}
			mock.seedMember("leaving@example.com", "ide_leaving", "usr_leaving", "owner", []string{"image_reader"})

			state := OrganizationUserRoleResourceModel{
				ID:         types.StringValue("leaving@example.com"),
				Email:      types.StringValue("leaving@example.com"),
				UserID:     types.StringValue("usr_leaving"),
				IdentityID: types.StringValue("ide_leaving"),
				BaseRole:   types.StringValue("owner"),
				DenyRoles:  tc.denyRoles,
			}

			diags := runOrganizationUserRoleDelete(t, r, state, tc.denyRolesDeclared)
			if diags.HasError() {
				t.Fatalf("unexpected error: %v", diags)
			}

			log := mock.callLogSnapshot()
			if orgRoleCallLogHasMemberDelete(log) {
				t.Fatalf("destroying a role must NEVER call the member-eviction DELETE - that endpoint removes the human from the organization. Call log: %v", log)
			}
			if _, stillThere := mock.members[strings.ToLower("leaving@example.com")]; !stillThere {
				t.Fatal("the member was removed from the organization by a role destroy")
			}

			foundWarning := false
			for _, d := range diags {
				if d.Severity() == diag.SeverityWarning && strings.Contains(d.Summary(), tc.wantWarning) {
					foundWarning = true
					if !strings.Contains(d.Detail(), "owner") {
						t.Errorf("expected the warning to name the base_role left behind, got: %s", d.Detail())
					}
				}
			}
			if !foundWarning {
				t.Errorf("expected a %q warning - a destroy that leaves a privilege in place must say so, got: %v", tc.wantWarning, diags)
			}

			member := mock.memberState(t, "leaving@example.com")
			if member.baseRole != "owner" {
				t.Errorf("base role after destroy = %q, want it left at %q untouched", member.baseRole, "owner")
			}

			if !tc.wantWrite {
				if orgRoleCallLogHasRolesPUT(log) || orgRoleCallLogHas(log, "PUT /api/v2/organization_collaborators/ide_leaving") {
					t.Fatalf("deny_roles were never managed, so destroy must write nothing at all - call log: %v", log)
				}
				if len(member.additionalRoles) != 1 || member.additionalRoles[0] != "image_reader" {
					t.Errorf("additional_roles = %v, want them left untouched - this resource never took authority over them", member.additionalRoles)
				}
				return
			}

			if !orgRoleCallLogHas(log, "PUT /api/v2/organization_collaborators/usr_leaving/roles") {
				t.Fatalf("expected deny_roles to be cleared through the gated roles endpoint, got call log: %v", log)
			}
			if orgRoleCallLogHas(log, "PUT /api/v2/organization_collaborators/ide_leaving") {
				t.Fatalf("the legacy endpoint cannot clear deny roles and must not be used here - call log: %v", log)
			}

			body, raw := mock.rolesBody()
			if body == nil {
				t.Fatal("expected a decoded roles request body, got none")
			}
			if body.BaseRole != "owner" {
				t.Errorf("roles clear body base_role = %q, want the current %q sent back unchanged - this endpoint is a SET over the pair", body.BaseRole, "owner")
			}
			if !strings.Contains(strings.ReplaceAll(raw, " ", ""), `"additional_roles":[]`) {
				t.Errorf("roles clear body on the wire = %s, want additional_roles cleared to []", raw)
			}
			if len(member.additionalRoles) != 0 {
				t.Errorf("additional_roles after destroy = %v, want them cleared", member.additionalRoles)
			}
		})
	}
}

// TestOrganizationUserRoleWrite_501ProducesActionableDiagnostic covers the one
// failure a practitioner is most likely to hit and least able to diagnose: the
// roles endpoint is gated behind an organization feature flag, surfaced as a
// bare 501.
//
// The trigger is never obvious from the plan - it is the presence of
// deny_roles, not base_role, that forces this resource onto the gated endpoint
// at all. So the diagnostic must be attribute-scoped to deny_roles AND must say
// that managing base_role alone works, rather than passing through
// "unexpected status 501".
func TestOrganizationUserRoleWrite_501ProducesActionableDiagnostic(t *testing.T) {
	httpServer, mock := newMockOrgUserRoleServer(t)
	r := &OrganizationUserRoleResource{client: NewClientWithToken(httpServer.URL, "test-token")}
	mock.seedMember("gated@example.com", "ide_gated", "usr_gated", "collaborator", nil)
	mock.rolesEndpoint501 = true

	// PLACEBO GUARD: the assertions below check that the diagnostic CONTAINS
	// the explanatory wording, which says nothing about whether the backend's
	// own 501 text already contained it. If this fixture's detail ever drifted
	// to mention deny_roles or base_role, a regressed raw-passthrough
	// implementation would satisfy those assertions by accident.
	if strings.Contains(mock.rolesEndpoint501D, "deny_roles") || strings.Contains(mock.rolesEndpoint501D, "base_role") {
		t.Fatal("precondition failed: this fixture's raw 501 text already contains wording only the real explanatory diagnostic should add - the assertions below would no longer prove anything")
	}

	model := OrganizationUserRoleResourceModel{
		Email:     types.StringValue("gated@example.com"),
		BaseRole:  types.StringValue("collaborator"),
		DenyRoles: orgDenyRolesList("image_reader"),
	}

	// true = the configuration declared deny_roles, which is what routes this to
	// the gated endpoint. The flag is passed explicitly rather than derived from
	// the model: routing is decided from CONFIG, and neither the plan nor state
	// can answer that question once UseStateForUnknown is in play.
	_, diags := r.writeOrganizationRole(context.Background(), &model, "ide_gated", "usr_gated", true)
	if !diags.HasError() {
		t.Fatal("expected an error when the gated roles endpoint returns 501, got none")
	}

	for _, d := range diags {
		withPath, ok := d.(diag.DiagnosticWithPath)
		if !ok {
			continue
		}
		if !withPath.Path().Equal(path.Root("deny_roles")) {
			continue
		}
		detail := withPath.Detail()
		if strings.Contains(detail, "unexpected status 501") {
			t.Errorf("expected an explanation, not a raw status passthrough, got: %s", detail)
		}
		if !strings.Contains(detail, "base_role on its own") {
			t.Errorf("expected the detail to say that managing base_role alone uses an ungated endpoint and works everywhere, got: %s", detail)
		}
		return
	}
	t.Errorf("expected an error scoped to the deny_roles attribute (the attribute whose presence forces the gated endpoint), got: %v", diags)
}

// TestResolveIdentityForEmail_ResolvesBothIDs confirms the org-wide, email-keyed
// resolution this resource depends on for everything (Create, Update via state, Import)
// returns both identity_id and user_id from one call, case-insensitively. Relocated from
// resource_cloud_user_role_test.go along with the function it tests.
func TestResolveIdentityForEmail_ResolvesBothIDs(t *testing.T) {
	httpServer, mock := newMockOrgUserRoleServer(t)
	client := NewClientWithToken(httpServer.URL, "test-token")
	mock.seedMember("Mixed.Case@Example.com", "ide_mixed", "usr_mixed", "collaborator", nil)

	identityID, userID, err := resolveIdentityForEmail(context.Background(), client, "mixed.case@example.com")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if identityID != "ide_mixed" || userID != "usr_mixed" {
		t.Errorf("got identityID=%q userID=%q, want identityID=%q userID=%q", identityID, userID, "ide_mixed", "usr_mixed")
	}
}

// A service account is an organization member too: it resolves by email instead of being
// reported missing, so anyscale_cloud_access does not list it in ungranted_members.
func TestResolveIdentityForEmail_ResolvesServiceAccount(t *testing.T) {
	httpServer, mock := newMockOrgUserRoleServer(t)
	client := NewClientWithToken(httpServer.URL, "test-token")
	mock.seedServiceAccount("Deploy-Bot@Example.com", "ide_sa", "usr_sa", "collaborator")

	identityID, userID, err := resolveIdentityForEmail(context.Background(), client, "deploy-bot@example.com")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if identityID != "ide_sa" || userID != "usr_sa" {
		t.Errorf("got identityID=%q userID=%q, want ide_sa/usr_sa", identityID, userID)
	}
}

// TestOrganizationUserRoleCreate_ResolvesServiceAccountByEmail: the role of a
// service account is managed by email like any other member's.
func TestOrganizationUserRoleCreate_ResolvesServiceAccountByEmail(t *testing.T) {
	httpServer, mock := newMockOrgUserRoleServer(t)
	r := &OrganizationUserRoleResource{client: NewClientWithToken(httpServer.URL, "test-token")}
	mock.seedServiceAccount("robot@example.com", "ide_robot", "usr_robot", "collaborator")

	out, diags := runOrganizationUserRoleCreate(t, r, OrganizationUserRoleResourceModel{
		Email:     types.StringValue("robot@example.com"),
		BaseRole:  types.StringValue("collaborator"),
		DenyRoles: types.ListNull(types.StringType),
	})
	if diags.HasError() {
		t.Fatalf("a service account must resolve by email: %v", diags)
	}
	if out.IdentityID.ValueString() != "ide_robot" || out.UserID.ValueString() != "usr_robot" {
		t.Errorf("got identity_id %q user_id %q, want ide_robot usr_robot", out.IdentityID.ValueString(), out.UserID.ValueString())
	}
}

// The email filter is a substring match, so another member whose email contains the one looked
// up must not be mistaken for it: here a service account, which a lookup that includes service
// accounts sees.
func TestResolveIdentityForEmail_SubstringNeighbourIgnored(t *testing.T) {
	httpServer, mock := newMockOrgUserRoleServer(t)
	client := NewClientWithToken(httpServer.URL, "test-token")
	mock.seedMember("ana@example.com", "ide_user", "usr_user", "collaborator", nil)
	mock.seedServiceAccount("bot-ana@example.com", "ide_sa", "usr_sa", "collaborator")

	identityID, _, err := resolveIdentityForEmail(context.Background(), client, "ana@example.com")
	if err != nil || identityID != "ide_user" {
		t.Fatalf("got identityID=%q err=%v, want ide_user", identityID, err)
	}
}

// TestResolveIdentityForEmail_NotFoundErrors confirms a clean error (not a panic or a
// silently empty result) for an email with no matching org member. Relocated from
// resource_cloud_user_role_test.go along with the function it tests.
func TestResolveIdentityForEmail_NotFoundErrors(t *testing.T) {
	httpServer, _ := newMockOrgUserRoleServer(t)
	client := NewClientWithToken(httpServer.URL, "test-token")

	_, _, err := resolveIdentityForEmail(context.Background(), client, "nobody@example.com")
	if err == nil {
		t.Fatal("expected an error for an email with no matching org member, got nil")
	}
	if !errors.Is(err, errNoOrgMember) {
		t.Errorf("missing-member error must wrap errNoOrgMember, got: %v", err)
	}
	if errors.Is(err, ErrNotFound) {
		t.Errorf("missing-member error must not satisfy errors.Is(ErrNotFound): %v", err)
	}
}

// TestOrganizationUserRoleWrite_SelfModification_LegacyPath confirms the
// orgSelfModification guard actually fires on the ungated legacy write path
// (denyRolesDeclared=false) and produces the explanatory diagnostic rather than
// a raw 403 passthrough. Before this test, orgSelfModification and its two
// AddError call sites in writeOrganizationRole had zero coverage - the function
// comment even argues the underlying guard "can only ever be discovered against
// the real API," which is true of the BACKEND's decision but not of this
// provider's own error classification: given a 403 with the real detail text,
// nothing here needs to know "who am I" to verify the diagnostic is right.
func TestOrganizationUserRoleWrite_SelfModification_LegacyPath(t *testing.T) {
	httpServer, mock := newMockOrgUserRoleServer(t)
	r := &OrganizationUserRoleResource{client: NewClientWithToken(httpServer.URL, "test-token")}
	mock.seedMember("self@example.com", "ide_self", "usr_self", "collaborator", nil)
	mock.selfModification = true

	model := OrganizationUserRoleResourceModel{
		Email:    types.StringValue("self@example.com"),
		BaseRole: types.StringValue("owner"),
	}

	_, diags := r.writeOrganizationRole(context.Background(), &model, "ide_self", "usr_self", false)
	assertSelfModificationDiagnostic(t, diags)
}

// TestOrganizationUserRoleWrite_SelfModification_RolesPath is the same guard on
// the gated roles path (denyRolesDeclared=true), which is a structurally
// different call (setOrganizationRoles, not setOrganizationPermissionLevel) and
// so is not exercised by the legacy-path test above.
func TestOrganizationUserRoleWrite_SelfModification_RolesPath(t *testing.T) {
	httpServer, mock := newMockOrgUserRoleServer(t)
	r := &OrganizationUserRoleResource{client: NewClientWithToken(httpServer.URL, "test-token")}
	mock.seedMember("self@example.com", "ide_self", "usr_self", "collaborator", nil)
	mock.selfModification = true

	model := OrganizationUserRoleResourceModel{
		Email:     types.StringValue("self@example.com"),
		BaseRole:  types.StringValue("owner"),
		DenyRoles: orgDenyRolesList("image_reader"),
	}

	_, diags := r.writeOrganizationRole(context.Background(), &model, "ide_self", "usr_self", true)
	assertSelfModificationDiagnostic(t, diags)
}

// TestOrganizationUserRoleDelete_SelfModification_ClearingDenyRoles covers the
// guard on Destroy's own write - clearing deny_roles is itself a call to the
// gated roles endpoint, and the resource's own comment on
// orgSelfModificationDetail claims this case explicitly ("this also applies on
// destroy when deny_roles were declared"). That claim had no test.
func TestOrganizationUserRoleDelete_SelfModification_ClearingDenyRoles(t *testing.T) {
	httpServer, mock := newMockOrgUserRoleServer(t)
	r := &OrganizationUserRoleResource{client: NewClientWithToken(httpServer.URL, "test-token")}
	mock.seedMember("self@example.com", "ide_self", "usr_self", "owner", []string{"image_reader"})
	mock.selfModification = true

	state := OrganizationUserRoleResourceModel{
		Email:    types.StringValue("self@example.com"),
		UserID:   types.StringValue("usr_self"),
		BaseRole: types.StringValue("owner"),
	}

	diags := r.deleteOrganizationRole(context.Background(), state, true)
	assertSelfModificationDiagnostic(t, diags)
}

// assertSelfModificationDiagnostic is shared by the three tests above: each
// exercises a different call site, but all three must produce the exact same
// summary and detail text, since orgSelfModificationDetail is a single shared
// constant precisely so the explanation is worded consistently regardless of
// which write path triggered it.
func assertSelfModificationDiagnostic(t *testing.T, diags diag.Diagnostics) {
	t.Helper()
	if !diags.HasError() {
		t.Fatal("expected an error when the backend refuses a self-modification, got none")
	}
	for _, d := range diags {
		if d.Summary() == "Cannot Modify Your Own Organization Role" {
			if d.Detail() != orgSelfModificationDetail {
				t.Errorf("got detail %q, want the exact orgSelfModificationDetail constant", d.Detail())
			}
			return
		}
	}
	t.Errorf("expected a diagnostic summarized \"Cannot Modify Your Own Organization Role\", got: %v", diags)
}

// TestOrgSelfModification_DoesNotMisclassifyAnUnrelatedForbidden is the negative
// case for the same guard: a 403 that is NOT the self-modification refusal (the
// real backend also 403s for a support-user target and several other reasons,
// per this function's own comment) must fall through to the generic diagnostic,
// not be mislabeled as "cannot modify your own role." A guard that matched on
// bare status code instead of the real detail text would pass every test above
// while failing this one.
func TestOrgSelfModification_DoesNotMisclassifyAnUnrelatedForbidden(t *testing.T) {
	err := &UnexpectedStatusError{
		StatusCode: http.StatusForbidden,
		Body:       `{"error":{"detail":"You cannot modify a support user's permission level."}}`,
	}
	if orgSelfModification(err) {
		t.Error("an unrelated 403 (support-user guard) was misclassified as self-modification")
	}
}

// TestOrganizationUserRoleImportState_RecoversFromSingularEndpoint calls
// ImportState directly, bypassing resource.Test/terraform import entirely.
// That is deliberate, not a style choice: real Terraform always performs an
// automatic Read immediately after import, and since Read hydrates
// deny_roles from the exact same singular-endpoint call ImportState uses,
// an ImportState-only regression (e.g. reading roles off the list response
// instead) would be silently overwritten by that follow-up Read before an
// acceptance test's ImportStateCheck ever saw it - confirmed empirically
// while writing TestAccOrganizationUserRoleResource_ImportRecoversBaseRoleAndDenyRoles
// in internal/acctest. This test is the one place that actually isolates
// ImportState's own hydration.
func TestOrganizationUserRoleImportState_RecoversFromSingularEndpoint(t *testing.T) {
	httpServer, mock := newMockOrgUserRoleServer(t)
	r := &OrganizationUserRoleResource{client: NewClientWithToken(httpServer.URL, "test-token")}
	mock.seedMember("import@example.com", "ide_import", "usr_import", "owner", []string{"image_reader"})

	req := resource.ImportStateRequest{ID: "import@example.com"}
	resp := newImportStateResponse(t, r)

	r.ImportState(context.Background(), req, resp)
	if resp.Diagnostics.HasError() {
		t.Fatalf("unexpected diagnostics: %v", resp.Diagnostics)
	}

	var state OrganizationUserRoleResourceModel
	resp.Diagnostics.Append(resp.State.Get(context.Background(), &state)...)
	if resp.Diagnostics.HasError() {
		t.Fatalf("unexpected error reading back state: %v", resp.Diagnostics)
	}

	if state.IdentityID.ValueString() != "ide_import" || state.UserID.ValueString() != "usr_import" {
		t.Errorf("got identity_id=%q user_id=%q, want ide_import/usr_import", state.IdentityID.ValueString(), state.UserID.ValueString())
	}
	if state.BaseRole.ValueString() != "owner" {
		t.Errorf("got base_role=%q, want owner", state.BaseRole.ValueString())
	}
	denyRoles, diags := stringListToSlice(context.Background(), state.DenyRoles)
	if diags.HasError() {
		t.Fatalf("unexpected error reading deny_roles: %v", diags)
	}
	if len(denyRoles) != 1 || denyRoles[0] != "image_reader" {
		t.Errorf("got deny_roles=%v, want [image_reader] (from the singular endpoint, not the list's hardcoded empty)", denyRoles)
	}
}

// The 501 fallback keys on the HTTP status, not on text: a 403 whose BODY happens
// to mention "unexpected status 501" is not the feature gate.
func TestOrgRolesFeatureDisabled_MatchesStatusNotText(t *testing.T) {
	if !orgRolesFeatureDisabled(fmt.Errorf("wrapped: %w", &UnexpectedStatusError{StatusCode: http.StatusNotImplemented, Body: "x"})) {
		t.Error("a 501 status error must be the feature gate")
	}
	if orgRolesFeatureDisabled(&UnexpectedStatusError{StatusCode: http.StatusForbidden, Body: "unexpected status 501"}) {
		t.Error("a 403 whose body mentions 501 must not be treated as the feature gate")
	}
	if orgRolesFeatureDisabled(errors.New("unexpected status 501: plain text, not a status error")) {
		t.Error("an error that is not an UnexpectedStatusError must not match on text")
	}
	if orgRolesFeatureDisabled(nil) {
		t.Error("nil is not the feature gate")
	}
}

func TestSameStringSet_CountsMultiplicity(t *testing.T) {
	ctx := context.Background()
	list := func(v ...string) types.List { return orgDenyRolesList(v...) }
	for _, tc := range []struct {
		name string
		have types.List
		want []string
		same bool
	}{
		{"same set, different order", list("b", "a"), []string{"a", "b"}, true},
		{"empty and empty", list(), []string{}, true},
		{"duplicate in have is not the same", list("a", "a"), []string{"a"}, false},
		{"duplicate in want is not the same", list("a"), []string{"a", "a"}, false},
		{"different member", list("a"), []string{"b"}, false},
		{"null have", types.ListNull(types.StringType), []string{"a"}, false},
		{"undetermined want", list("a"), nil, false},
	} {
		if got := sameStringSet(ctx, tc.have, tc.want); got != tc.same {
			t.Errorf("%s: sameStringSet = %v, want %v", tc.name, got, tc.same)
		}
	}
}

func writeDirectoryManagedConflict(w http.ResponseWriter) {
	w.WriteHeader(http.StatusConflict)
	_, _ = fmt.Fprint(w, directoryManagedUser409)
}

// A member the organization's identity provider manages cannot be changed through the API: both
// write endpoints answer 409 "This user is managed by your identity provider...". Each Create
// write path - the roles endpoint for declared deny_roles, the roles endpoint for a base_role
// alone, and the legacy endpoint it falls back to on a 501 - must route that 409 through
// collaboratorErrorDiagnosticDetail so the practitioner is told where the change has to be made.
//
// Mutation check: replacing collaboratorErrorDiagnosticDetail(err) with extractAPIErrorDetail(err)
// at any one of the three call sites fails the matching subtest.
func TestOrganizationUserRoleCreate_DirectoryManagedMemberPointsAtIdentityProvider(t *testing.T) {
	tests := []struct {
		name        string
		denyRoles   types.List
		roles501    bool
		wantSummary string
	}{
		{"deny_roles declared (roles endpoint)", orgDenyRolesList("image_reader"), false, "Could Not Set Organization Roles"},
		{"base_role only (roles endpoint)", types.ListUnknown(types.StringType), false, "Could Not Set Organization Roles"},
		{"base_role only, roles API off (legacy endpoint)", types.ListUnknown(types.StringType), true, "Could Not Set Organization Base Role"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			httpServer, mock := newMockOrgUserRoleServer(t)
			r := &OrganizationUserRoleResource{client: NewClientWithToken(httpServer.URL, "test-token")}
			mock.seedMember("synced@example.com", "ide_synced", "usr_synced", "collaborator", nil)
			mock.directoryManaged = true
			mock.rolesEndpoint501 = tc.roles501

			_, diags := runOrganizationUserRoleCreate(t, r, OrganizationUserRoleResourceModel{
				Email:      types.StringValue("synced@example.com"),
				BaseRole:   types.StringValue("owner"),
				DenyRoles:  tc.denyRoles,
				IdentityID: types.StringUnknown(),
				UserID:     types.StringUnknown(),
			})
			assertDirectoryManagedDiagnostic(t, diags, tc.wantSummary)
		})
	}
}

func assertDirectoryManagedDiagnostic(t *testing.T, diags diag.Diagnostics, wantSummary string) {
	t.Helper()
	if !diags.HasError() {
		t.Fatal("expected an error when the backend refuses a directory-managed member, got none")
	}
	for _, d := range diags.Errors() {
		if d.Summary() != wantSummary {
			continue
		}
		for _, want := range []string{
			"This user is managed by your identity provider. Change or remove them there.",
			"make the change in your identity provider",
		} {
			if !strings.Contains(d.Detail(), want) {
				t.Errorf("detail missing %q:\n%s", want, d.Detail())
			}
		}
		return
	}
	t.Fatalf("no error with summary %q in: %v", wantSummary, diags)
}

// Update reaches the same write through writeOrganizationRole, so a directory-managed member
// gets the same pointer on an in-place role change.
//
// Mutation check: as above, at the roles-endpoint call site.
func TestOrganizationUserRoleUpdate_DirectoryManagedMemberPointsAtIdentityProvider(t *testing.T) {
	httpServer, mock := newMockOrgUserRoleServer(t)
	ctx := context.Background()
	r := &OrganizationUserRoleResource{client: NewClientWithToken(httpServer.URL, "test-token")}
	mock.seedMember("synced@example.com", "ide_synced", "usr_synced", "collaborator", nil)
	mock.directoryManaged = true

	var schemaResp resource.SchemaResponse
	r.Schema(ctx, resource.SchemaRequest{}, &schemaResp)

	model := OrganizationUserRoleResourceModel{
		Email:      types.StringValue("synced@example.com"),
		BaseRole:   types.StringValue("owner"),
		DenyRoles:  orgDenyRolesList("image_reader"),
		IdentityID: types.StringValue("ide_synced"),
		UserID:     types.StringValue("usr_synced"),
	}
	plan := tfsdk.Plan{Schema: schemaResp.Schema}
	state := tfsdk.State{Schema: schemaResp.Schema}
	config := tfsdk.Plan{Schema: schemaResp.Schema}
	if d := plan.Set(ctx, &model); d.HasError() {
		t.Fatalf("plan fixture: %v", d)
	}
	prior := model
	prior.BaseRole = types.StringValue("collaborator")
	if d := state.Set(ctx, &prior); d.HasError() {
		t.Fatalf("state fixture: %v", d)
	}
	if d := config.Set(ctx, &model); d.HasError() {
		t.Fatalf("config fixture: %v", d)
	}

	resp := &resource.UpdateResponse{State: state}
	r.Update(ctx, resource.UpdateRequest{
		Plan:   plan,
		State:  state,
		Config: tfsdk.Config{Schema: schemaResp.Schema, Raw: config.Raw},
	}, resp)

	assertDirectoryManagedDiagnostic(t, resp.Diagnostics, "Could Not Set Organization Roles")
}

// Destroy clears declared deny_roles through the same roles endpoint, so it gets the same
// pointer for a directory-managed member.
//
// Mutation check: replacing collaboratorErrorDiagnosticDetail(err) with extractAPIErrorDetail(err)
// in deleteOrganizationRole fails this test.
func TestOrganizationUserRoleDelete_DirectoryManagedMemberPointsAtIdentityProvider(t *testing.T) {
	httpServer, mock := newMockOrgUserRoleServer(t)
	r := &OrganizationUserRoleResource{client: NewClientWithToken(httpServer.URL, "test-token")}
	mock.seedMember("synced@example.com", "ide_synced", "usr_synced", "owner", []string{"image_reader"})
	mock.directoryManaged = true

	state := OrganizationUserRoleResourceModel{
		Email:    types.StringValue("synced@example.com"),
		UserID:   types.StringValue("usr_synced"),
		BaseRole: types.StringValue("owner"),
	}

	diags := r.deleteOrganizationRole(context.Background(), state, true)
	assertDirectoryManagedDiagnostic(t, diags, "Could Not Clear Organization Deny Roles")
}

// A converted organization reports no base_role for anyone, with
// additional_roles a hardcoded empty list. applyCollaboratorToModel must keep
// what state already holds and warn, rather than writing "" and [] - which plan a
// diff on every refresh and turn destroy into a write the API refuses.
func TestApplyCollaboratorToModel_ConvertedOrganizationKeepsRecordedRoles(t *testing.T) {
	ctx := context.Background()
	model := OrganizationUserRoleResourceModel{
		Email:     types.StringValue("member@example.com"),
		ID:        types.StringValue("member@example.com"),
		BaseRole:  types.StringValue("owner"),
		DenyRoles: types.ListValueMust(types.StringType, []attr.Value{types.StringValue("image_reader")}),
	}
	// The converted wire shape, byte for byte what the formatter returns.
	collaborator := &OrganizationCollaboratorResult{
		ID:              "identity-1",
		UserID:          strPtr("usr_1"),
		Email:           "member@example.com",
		PermissionLevel: "collaborator",
		BaseRole:        nil,
		AdditionalRoles: []string{},
	}

	diags := applyCollaboratorToModel(ctx, &model, collaborator, nil)
	if diags.HasError() {
		t.Fatalf("unexpected error diagnostics: %v", diags)
	}

	if got := model.BaseRole.ValueString(); got != "owner" {
		t.Errorf("base_role = %q, want owner kept: an absent base_role must not overwrite the recorded one", got)
	}
	denyRoles, listDiags := stringListToSlice(ctx, model.DenyRoles)
	if listDiags.HasError() {
		t.Fatalf("unexpected error reading deny_roles: %v", listDiags)
	}
	if len(denyRoles) != 1 || denyRoles[0] != "image_reader" {
		t.Errorf("deny_roles = %v, want [image_reader] kept: the converted shape's empty additional_roles is not drift", denyRoles)
	}

	var warned bool
	for _, d := range diags {
		if d.Severity() != diag.SeverityWarning || d.Summary() != orgConvertedSummary {
			continue
		}
		warned = true
		if !strings.Contains(d.Detail(), "member@example.com") || !strings.Contains(d.Detail(), "owner") {
			t.Errorf("warning should name the member and the kept base_role; got: %s", d.Detail())
		}
	}
	if !warned {
		t.Errorf("no %q warning; diagnostics: %v", orgConvertedSummary, diags)
	}
}

// The other half of the same function, and the control that keeps the test above
// honest: a real base_role and a real deny-role change still land, with no
// warning. A fix that always kept prior state would pass the converted test and
// fail here.
func TestApplyCollaboratorToModel_LegacyOrganizationTakesReportedRoles(t *testing.T) {
	ctx := context.Background()
	model := OrganizationUserRoleResourceModel{
		Email:     types.StringValue("member@example.com"),
		BaseRole:  types.StringValue("owner"),
		DenyRoles: types.ListValueMust(types.StringType, []attr.Value{types.StringValue("image_reader")}),
	}
	collaborator := &OrganizationCollaboratorResult{
		ID:              "identity-1",
		UserID:          strPtr("usr_1"),
		Email:           "member@example.com",
		PermissionLevel: "collaborator",
		BaseRole:        strPtr("collaborator"),
		AdditionalRoles: []string{},
	}

	diags := applyCollaboratorToModel(ctx, &model, collaborator, nil)
	if diags.HasError() {
		t.Fatalf("unexpected error diagnostics: %v", diags)
	}
	if len(diags) != 0 {
		t.Errorf("expected no diagnostics for an ordinary legacy read, got: %v", diags)
	}

	if got := model.BaseRole.ValueString(); got != "collaborator" {
		t.Errorf("base_role = %q, want the reported collaborator (real drift must land)", got)
	}
	denyRoles, listDiags := stringListToSlice(ctx, model.DenyRoles)
	if listDiags.HasError() {
		t.Fatalf("unexpected error reading deny_roles: %v", listDiags)
	}
	if len(denyRoles) != 0 {
		t.Errorf("deny_roles = %v, want [] (real drift must land)", denyRoles)
	}
}

// ImportState cannot produce a usable resource when no base role is reported:
// base_role is Required, so the alternative is a null in a Required attribute and
// a plan that writes something the API refuses.
func TestOrganizationUserRoleImportState_ConvertedOrganizationRefuses(t *testing.T) {
	httpServer, mock := newMockOrgUserRoleServer(t)
	mock.seedMember("import@example.com", "ide_import", "usr_import", "owner", []string{"image_reader"})
	mock.setConverted(true)
	r := &OrganizationUserRoleResource{client: NewClientWithToken(httpServer.URL, "test-token")}

	resp := newImportStateResponse(t, r)
	r.ImportState(context.Background(), resource.ImportStateRequest{ID: "import@example.com"}, resp)

	if !resp.Diagnostics.HasError() {
		t.Fatal("import must fail when the organization reports no base role, got success")
	}
	if got := resp.Diagnostics[0].Summary(); got != orgConvertedSummary {
		t.Errorf("diagnostic summary = %q, want %q", got, orgConvertedSummary)
	}
	if !strings.Contains(resp.Diagnostics[0].Detail(), "import@example.com") {
		t.Errorf("diagnostic should name the member; got: %s", resp.Diagnostics[0].Detail())
	}
}

// A create with deny_roles omitted has it unknown in the plan, and the converted
// read back cannot report it either. Unknown after apply is rejected outright, so
// the pair the write applied has to resolve it - and the warning must be the
// apply-time one, not the refresh one.
func TestApplyCollaboratorToModel_ConversionDuringApplyResolvesUnknownFromApplied(t *testing.T) {
	ctx := context.Background()
	model := OrganizationUserRoleResourceModel{
		Email:     types.StringValue("member@example.com"),
		BaseRole:  types.StringValue("owner"),
		DenyRoles: types.ListUnknown(types.StringType),
	}
	collaborator := &OrganizationCollaboratorResult{
		ID:              "identity-1",
		UserID:          strPtr("usr_1"),
		Email:           "member@example.com",
		PermissionLevel: "collaborator",
		BaseRole:        nil,
		AdditionalRoles: []string{},
	}
	applied := &appliedOrgRolePair{baseRole: "owner", denyRoles: []string{}}

	diags := applyCollaboratorToModel(ctx, &model, collaborator, applied)
	if diags.HasError() {
		t.Fatalf("unexpected error diagnostics: %v", diags)
	}

	if model.DenyRoles.IsUnknown() {
		t.Fatal("deny_roles is still unknown after apply, which Core rejects")
	}
	denyRoles, listDiags := stringListToSlice(ctx, model.DenyRoles)
	if listDiags.HasError() {
		t.Fatalf("unexpected error reading deny_roles: %v", listDiags)
	}
	if len(denyRoles) != 0 {
		t.Errorf("deny_roles = %v, want [] - the roles write sent the member's current set back unchanged", denyRoles)
	}
	if got := model.BaseRole.ValueString(); got != "owner" {
		t.Errorf("base_role = %q, want owner (what the write applied)", got)
	}

	var warned bool
	for _, d := range diags {
		if d.Severity() != diag.SeverityWarning || d.Summary() != orgConvertedSummary {
			continue
		}
		warned = true
		if !strings.Contains(d.Detail(), "was written") {
			t.Errorf("warning should say the role was written and then could not be read back; got: %s", d.Detail())
		}
	}
	if !warned {
		t.Errorf("no %q warning; diagnostics: %v", orgConvertedSummary, diags)
	}
}

// The legacy write for a member with no user_id cannot establish their deny
// roles, so applied.denyRoles is nil. That must keep a known value in the model
// rather than blanking it.
func TestApplyCollaboratorToModel_UnestablishedDenyRolesKeepsKnownValue(t *testing.T) {
	ctx := context.Background()
	model := OrganizationUserRoleResourceModel{
		Email:     types.StringValue("member@example.com"),
		BaseRole:  types.StringValue("owner"),
		DenyRoles: types.ListValueMust(types.StringType, []attr.Value{types.StringValue("image_reader")}),
	}
	collaborator := &OrganizationCollaboratorResult{
		ID: "identity-1", Email: "member@example.com", PermissionLevel: "collaborator",
		AdditionalRoles: []string{},
	}

	diags := applyCollaboratorToModel(ctx, &model, collaborator, &appliedOrgRolePair{baseRole: "owner"})
	if diags.HasError() {
		t.Fatalf("unexpected error diagnostics: %v", diags)
	}

	denyRoles, listDiags := stringListToSlice(ctx, model.DenyRoles)
	if listDiags.HasError() {
		t.Fatalf("unexpected error reading deny_roles: %v", listDiags)
	}
	if len(denyRoles) != 1 || denyRoles[0] != "image_reader" {
		t.Errorf("deny_roles = %v, want [image_reader] kept: a write that cannot establish them must not blank a known value", denyRoles)
	}
}
