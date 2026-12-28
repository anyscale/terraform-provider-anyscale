package acctest

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"
	"sync"
	"testing"
)

// These tests drive the real Terraform CLI against a stateful mock. They cover
// a configuration that lowers a cloud's live owner and names another owner: the
// replacement is written first, and while no declared owner holds the role the
// demotion is held and reported instead of leaving the cloud without an owner.
//
// The mock accepts lowering the last owner, as reading the backend says the API
// does; no live run has confirmed it.

const (
	caLastOwnerBot     = "ci-bot@org-mock.serviceaccount.com"
	caLastOwnerZoe     = "zoe@example.com"
	caLastOwnerCaller  = "caller@example.com"
	caLastOwnerProject = "prj_converted_mock"
	caLastOwnerPath    = "/collaborators/users"

	caLastOwnerHeldWarning    = "Some Owners Were Not Lowered"
	caLastOwnerRevokedWarning = "Some Members Could Not Be Revoked"

	// The API's own wording for a write to a person in an organization with
	// directory sync and a Policy API binding. Service accounts are exempt.
	caLastOwnerPolicyDetail = "This organization manages permissions via the Policy API. Per-user membership and role modifications are disabled; use `anyscale policy set` instead."
	// The API's own wording for one person whose role cannot be written.
	caLastOwnerSupportDetail = "You cannot modify a support user's role."
)

// caLastOwnerIntercept answers a request instead of the mock when it returns
// true. body is the write's body, empty for a read.
type caLastOwnerIntercept func(w http.ResponseWriter, r *http.Request, body string) bool

// caLastOwnerTrace records each legacy write with its body and the live roles
// just before it, so a moment with no owner is visible even when the final
// state is fine.
type caLastOwnerTrace struct {
	mu    sync.Mutex
	m     *cloudAccessConvertedMock
	steps []string
	// ownerless counts writes that started while the cloud had no owner.
	ownerless int
}

func (m *cloudAccessConvertedMock) liveRoles() map[string]string {
	m.inner.mu.Lock()
	defer m.inner.mu.Unlock()
	out := make(map[string]string, len(m.inner.members))
	for email, mem := range m.inner.members {
		out[email] = fmt.Sprint(mem["permission_level"])
	}
	return out
}

func caLastOwnerCount(roles map[string]string) int {
	n := 0
	for _, role := range roles {
		if role == "owner" {
			n++
		}
	}
	return n
}

func caLastOwnerFormat(roles map[string]string) string {
	out := make([]string, 0, len(roles))
	for email, role := range roles {
		out = append(out, email+"="+role)
	}
	sort.Strings(out)
	return "{" + strings.Join(out, " ") + "}"
}

// intercept records every legacy write, then lets answer handle the request.
func (tr *caLastOwnerTrace) intercept(t *testing.T, answer caLastOwnerIntercept) func(http.ResponseWriter, *http.Request) bool {
	return func(w http.ResponseWriter, r *http.Request) bool {
		body := ""
		if isLegacyWrite(r) {
			raw, err := io.ReadAll(r.Body)
			if err != nil {
				t.Errorf("reading a write body: %v", err)
			}
			r.Body = io.NopCloser(bytes.NewReader(raw))
			body = strings.TrimSpace(string(raw))
			before := tr.m.liveRoles()
			tr.mu.Lock()
			if caLastOwnerCount(before) == 0 {
				tr.ownerless++
			}
			tr.steps = append(tr.steps, fmt.Sprintf("%s %s %s | live before: %s", r.Method, r.URL.Path, body, caLastOwnerFormat(before)))
			tr.mu.Unlock()
		}
		return answer != nil && answer(w, r, body)
	}
}

func caLastOwnerIsRoleWrite(r *http.Request, userID string) bool {
	return r.Method == http.MethodPut && strings.HasSuffix(r.URL.Path, caLastOwnerPath+"/"+userID+"/roles")
}

// caLastOwnerRefuseRole refuses only the roles write for one user.
func caLastOwnerRefuseRole(userID string, status int, detail string) caLastOwnerIntercept {
	return func(w http.ResponseWriter, r *http.Request, _ string) bool {
		if !caLastOwnerIsRoleWrite(r, userID) {
			return false
		}
		writeMockFail(w, status, detail)
		return true
	}
}

// caLastOwnerRefuseDave refuses the usual replacement owner.
func caLastOwnerRefuseDave() caLastOwnerIntercept {
	return caLastOwnerRefuseRole("usr_mock_dave", http.StatusForbidden, caLastOwnerSupportDetail)
}

func caLastOwnerWorkspace(t *testing.T) *caDepWorkspace {
	t.Helper()
	w := newCADepWorkspace(t, "")
	// The mock's revoke matches "ide_mock_" + user ID, so these identity IDs let
	// a failed grant's rollback really remove the membership it created.
	for email, userID := range map[string]string{
		caDepAlice: "usr_mock_alice", caDepBob: "usr_mock_bob", caDepCarol: "usr_mock_carol",
		caDepDave: "usr_mock_dave", caLastOwnerBot: "usr_mock_bot",
	} {
		caDepAddOrgMember(w.m, email, "ide_mock_"+userID, userID)
	}
	w.m.inner.mu.Lock()
	w.m.inner.serviceAccounts = map[string]bool{caLastOwnerBot: true}
	w.m.inner.mu.Unlock()
	return w
}

// caLastOwnerSeed puts a live owner on the cloud outside Terraform.
func caLastOwnerSeed(m *cloudAccessConvertedMock, email, userID string) {
	m.inner.mu.Lock()
	defer m.inner.mu.Unlock()
	m.inner.members[email] = map[string]any{
		"email": email, "user_id": userID, "permission_level": "owner", "deny_roles": []string{},
	}
}

// caLastOwnerApply applies members and logs what the cloud is left with. The
// cloud must start with wantOwners live owners.
func caLastOwnerApply(
	t *testing.T, w *caDepWorkspace, wantOwners int, members map[string]caDepMemberDecl, answer caLastOwnerIntercept,
) (caDepResult, *caLastOwnerTrace) {
	t.Helper()
	before := w.m.liveRoles()
	if n := caLastOwnerCount(before); n != wantOwners {
		t.Fatalf("precondition: want %d live owner(s), got %s", wantOwners, caLastOwnerFormat(before))
	}
	tr := &caLastOwnerTrace{m: w.m}
	w.rec.setIntercept(tr.intercept(t, answer))
	w.config(caDepResourceHCL(false, members))
	r := w.do("apply under test", "apply", "-auto-approve")
	w.rec.setIntercept(nil)

	after := w.m.liveRoles()
	t.Logf("LIVE BEFORE APPLY: %s", caLastOwnerFormat(before))
	for i, s := range tr.steps {
		t.Logf("WRITE %d: %s", i+1, s)
	}
	t.Logf("LIVE AFTER APPLY: %s (owners: %d; writes begun with no owner: %d)", caLastOwnerFormat(after), caLastOwnerCount(after), tr.ownerless)
	return r, tr
}

// caLastOwnerAssertHeld checks everything a held demotion promises. held maps
// each held member's email to their user ID.
func caLastOwnerAssertHeld(
	t *testing.T, w *caDepWorkspace, r caDepResult, members map[string]caDepMemberDecl, held map[string]string,
) {
	t.Helper()
	w.want(r.ok, "the apply exits 0")
	if roles := w.m.liveRoles(); caLastOwnerCount(roles) == 0 {
		t.Errorf("the cloud has no owner after the apply: %s", caLastOwnerFormat(roles))
	}
	w.want(r.has(r.warns, caLastOwnerHeldWarning), "the held-owner warning")

	unmanaged, ungranted := w.unmanaged(), w.ungranted()
	for email, userID := range held {
		if r.has(r.writes, caLastOwnerPath+"/"+userID+"/roles") {
			t.Errorf("the role of held member %s was written: %v", email, r.writes)
		}
		n := 0
		for _, u := range unmanaged {
			if u["email"] != email {
				continue
			}
			n++
			reason := fmt.Sprint(u["reason"])
			w.want(u["project_id"] == nil, "a held role is recorded at cloud scope")
			w.want(strings.Contains(reason, "no owner this configuration declares holds the role yet") &&
				strings.Contains(reason, fmt.Sprintf("their role was not changed to %q", members[email].BaseRole)),
				"the held reason, got: "+reason)
		}
		w.want(n == 1, fmt.Sprintf("one unmanaged_grants entry for %s, got %d", email, n))
		for _, u := range ungranted {
			w.want(u["email"] != email, email+" is not in ungranted_members")
		}
		w.want(caDepRecordedUserIDs(t, w.workDir)[email] == userID, "the user ID of held member "+email+" is recorded")
	}
	// Held members do not count as failed revokes.
	w.want(r.has(r.warns, caLastOwnerRevokedWarning) == (len(unmanaged) > len(held)), "the failed-revoke warning only for entries that are not holds")

	// State keeps the planned roles, whatever is live.
	inState, _ := pmStateValues(t, w.run, "anyscale_cloud_access.test")["member"].(map[string]any)
	w.want(len(inState) == len(members), "state lists exactly the declared members")
	for email, decl := range members {
		got, _ := inState[email].(map[string]any)
		w.want(got["base_role"] == decl.BaseRole, fmt.Sprintf("state shows %s as %s, got %v", email, decl.BaseRole, got["base_role"]))
	}
	next := w.do("next plan", "plan")
	w.want(next.ok && next.has(next.actions, "anyscale_cloud_access.test:update"), "the next plan proposes the change again")
}

func caLastOwnerAssertNothingHeld(t *testing.T, w *caDepWorkspace, r caDepResult) {
	t.Helper()
	w.want(r.ok, "the apply exits 0")
	w.want(!r.has(r.warns, caLastOwnerHeldWarning), "no held-owner warning")
	w.want(len(w.unmanaged()) == 0, "no unmanaged grants")
}

func caLastOwnerPair(oldOwner, replacement string) map[string]caDepMemberDecl {
	return map[string]caDepMemberDecl{oldOwner: {BaseRole: "writer"}, replacement: {BaseRole: "owner"}}
}

// The API refuses the replacement owner's grant. Both email orders are covered,
// so the outcome cannot depend on which address sorts first. Where retry is
// set, the refusal is then lifted and the same configuration converges.
func TestAccCloudAccessResource_LastOwnerDemotedReplacementRefused(t *testing.T) {
	t.Parallel()
	SkipIfNotAcceptanceTest(t)
	policyRefusal := func(w http.ResponseWriter, r *http.Request, body string) bool {
		if (r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, caLastOwnerPath) && strings.Contains(body, caDepAlice)) ||
			caLastOwnerIsRoleWrite(r, "usr_mock_alice") {
			writeMockFail(w, http.StatusConflict, caLastOwnerPolicyDetail)
			return true
		}
		return false
	}
	for name, tc := range map[string]struct {
		oldOwner, oldOwnerID, replacement string
		create, retry                     bool
		refuse                            caLastOwnerIntercept
	}{
		"update_replacement_email_sorts_after_old_owner": {
			oldOwner: caDepBob, oldOwnerID: "usr_mock_bob", replacement: caDepDave, retry: true,
			refuse: caLastOwnerRefuseRole("usr_mock_dave", http.StatusServiceUnavailable, "upstream unavailable"),
		},
		"update_replacement_email_sorts_before_old_owner": {
			oldOwner: caDepBob, oldOwnerID: "usr_mock_bob", replacement: caDepAlice,
			refuse: caLastOwnerRefuseRole("usr_mock_alice", http.StatusForbidden, caLastOwnerSupportDetail),
		},
		"update_directory_sync_refuses_person_not_service_account": {
			oldOwner: caLastOwnerBot, oldOwnerID: "usr_mock_bot", replacement: caDepAlice, refuse: policyRefusal,
		},
		"create_over_existing_owner": {
			oldOwner: caDepBob, oldOwnerID: "usr_mock_bob", replacement: caDepAlice, create: true, retry: true,
			refuse: caLastOwnerRefuseRole("usr_mock_alice", http.StatusForbidden, caLastOwnerSupportDetail),
		},
	} {
		t.Run(name, func(t *testing.T) {
			w := caLastOwnerWorkspace(t)
			if tc.create {
				caLastOwnerSeed(w.m, tc.oldOwner, tc.oldOwnerID)
			} else {
				w.setup(caDepResourceHCL(false, map[string]caDepMemberDecl{tc.oldOwner: {BaseRole: "owner"}}))
			}
			members := caLastOwnerPair(tc.oldOwner, tc.replacement)
			r, _ := caLastOwnerApply(t, w, 1, members, tc.refuse)
			_, ok := w.ungrantedReason(tc.replacement)
			w.want(ok, "the replacement is recorded in ungranted_members")
			caLastOwnerAssertHeld(t, w, r, members, map[string]string{tc.oldOwner: tc.oldOwnerID})
			if !tc.retry {
				return
			}

			r, tr := caLastOwnerApply(t, w, 1, members, nil)
			caLastOwnerAssertNothingHeld(t, w, r)
			w.want(tr.ownerless == 0, "no write begins while the cloud has no owner")
			w.want(len(w.ungranted()) == 0, "no ungranted members")
			roles := w.m.liveRoles()
			w.want(roles[tc.replacement] == "owner" && roles[tc.oldOwner] == "writer", "the swap completes once the refusal is lifted")
			next := w.do("plan after the swap", "plan")
			w.want(next.ok && len(next.actions) == 0, "a clean plan after the swap")
		})
	}
}

// The replacement owner left the organization, or cannot be resolved.
func TestAccCloudAccessResource_LastOwnerDemotedReplacementUnresolved(t *testing.T) {
	t.Parallel()
	SkipIfNotAcceptanceTest(t)
	held := map[string]string{caDepBob: "usr_mock_bob"}

	t.Run("proven_departed", func(t *testing.T) {
		w := caLastOwnerWorkspace(t)
		w.setup(caDepResourceHCL(false, map[string]caDepMemberDecl{
			caDepAlice: {BaseRole: "writer"}, caDepBob: {BaseRole: "owner"},
		}))
		caDepLeave(w.m, caDepAlice)
		members := caLastOwnerPair(caDepBob, caDepAlice)
		r, _ := caLastOwnerApply(t, w, 1, members, nil)
		reason, _ := w.ungrantedReason(caDepAlice)
		w.want(strings.Contains(reason, "no longer a member of the organization"), "alice recorded as departed")
		caLastOwnerAssertHeld(t, w, r, members, held)
	})

	t.Run("never_an_organization_member", func(t *testing.T) {
		w := caLastOwnerWorkspace(t)
		w.setup(caDepResourceHCL(false, map[string]caDepMemberDecl{caDepBob: {BaseRole: "owner"}}))
		members := caLastOwnerPair(caDepBob, caLastOwnerZoe)
		r, _ := caLastOwnerApply(t, w, 1, members, nil)
		w.want(r.has(r.warns, "Declare another owner before you delete an owner's entry."), "advice not to delete the owner's entry first")
		caLastOwnerAssertHeld(t, w, r, members, held)
	})

	t.Run("organization_lookup_forbidden", func(t *testing.T) {
		w := caLastOwnerWorkspace(t)
		w.setup(caDepResourceHCL(false, map[string]caDepMemberDecl{caDepBob: {BaseRole: "owner"}}))
		lookup := caDepInterceptEmailLookupFor("alice", http.StatusForbidden)
		members := caLastOwnerPair(caDepBob, caDepAlice)
		r, _ := caLastOwnerApply(t, w, 1, members, func(w http.ResponseWriter, r *http.Request, _ string) bool { return lookup(w, r) })
		caLastOwnerAssertHeld(t, w, r, members, held)
	})
}

// Control: the replacement's grant succeeds, so the demotion is correct, and it
// is written only once the replacement is an owner, whichever email sorts first.
func TestAccCloudAccessResource_LastOwnerDemotedReplacementGranted(t *testing.T) {
	t.Parallel()
	SkipIfNotAcceptanceTest(t)
	for name, replacement := range map[string]string{
		"replacement_email_sorts_before_old_owner": caDepAlice,
		"replacement_email_sorts_after_old_owner":  caDepDave,
	} {
		t.Run(name, func(t *testing.T) {
			w := caLastOwnerWorkspace(t)
			w.setup(caDepResourceHCL(false, map[string]caDepMemberDecl{caDepBob: {BaseRole: "owner"}}))
			r, tr := caLastOwnerApply(t, w, 1, caLastOwnerPair(caDepBob, replacement), nil)
			if tr.ownerless != 0 {
				t.Errorf("%d write(s) began while the cloud had no owner: the replacement must be written before the demotion", tr.ownerless)
			}
			caLastOwnerAssertNothingHeld(t, w, r)
			w.want(len(w.ungranted()) == 0, "no ungranted members")
			roles := w.m.liveRoles()
			w.want(roles[replacement] == "owner" && roles[caDepBob] == "writer", "the replacement is owner and bob is writer")
		})
	}
}

// Alice is declared an owner and already is one. Rewriting her role fails, but
// a fresh read shows she still holds it, so bob's demotion goes through. When
// that read fails too, nobody is confirmed and bob is held.
func TestAccCloudAccessResource_LastOwnerDeclaredOwnerAlreadyLive(t *testing.T) {
	t.Parallel()
	SkipIfNotAcceptanceTest(t)
	setup := func(t *testing.T) *caDepWorkspace {
		w := caLastOwnerWorkspace(t)
		w.setup(caDepResourceHCL(false, map[string]caDepMemberDecl{caDepAlice: {BaseRole: "owner"}, caDepBob: {BaseRole: "owner"}}))
		return w
	}
	members := caLastOwnerPair(caDepBob, caDepAlice)
	refuseAlice := caLastOwnerRefuseRole("usr_mock_alice", http.StatusForbidden, caLastOwnerSupportDetail)

	t.Run("confirmed_by_fresh_read", func(t *testing.T) {
		w := setup(t)
		r, _ := caLastOwnerApply(t, w, 2, members, refuseAlice)
		_, failed := w.ungrantedReason(caDepAlice)
		w.want(failed, "alice's rewrite is recorded as failed")
		caLastOwnerAssertNothingHeld(t, w, r)
		roles := w.m.liveRoles()
		w.want(roles[caDepAlice] == "owner" && roles[caDepBob] == "writer", "bob is lowered and alice stays owner")
	})

	t.Run("fresh_read_fails", func(t *testing.T) {
		w := setup(t)
		var mu sync.Mutex
		refused, failedReads := false, 0
		r, _ := caLastOwnerApply(t, w, 2, members, func(w http.ResponseWriter, r *http.Request, body string) bool {
			mu.Lock()
			defer mu.Unlock()
			if refuseAlice(w, r, body) {
				refused = true
				return true
			}
			if refused && isLegacyMemberRead(r) {
				failedReads++
				writeMockFail(w, http.StatusForbidden, "member read refused")
				return true
			}
			return false
		})
		w.want(failedReads > 0, "the fresh member read was attempted")
		caLastOwnerAssertHeld(t, w, r, members, map[string]string{caDepBob: "usr_mock_bob"})
	})
}

// Every pending demotion is held, not all but one.
func TestAccCloudAccessResource_LastOwnerTwoOwnersLoweredBothHeld(t *testing.T) {
	t.Parallel()
	SkipIfNotAcceptanceTest(t)
	w := caLastOwnerWorkspace(t)
	w.setup(caDepResourceHCL(false, map[string]caDepMemberDecl{caDepBob: {BaseRole: "owner"}, caDepCarol: {BaseRole: "owner"}}))
	members := map[string]caDepMemberDecl{
		caDepBob: {BaseRole: "writer"}, caDepCarol: {BaseRole: "collaborator"}, caDepDave: {BaseRole: "owner"},
	}
	r, _ := caLastOwnerApply(t, w, 2, members, caLastOwnerRefuseDave())
	caLastOwnerAssertHeld(t, w, r, members, map[string]string{caDepBob: "usr_mock_bob", caDepCarol: "usr_mock_carol"})
}

// Only owners the configuration declares count as remaining: not one it wants
// gone, and not the identity Terraform runs as.
func TestAccCloudAccessResource_LastOwnerOtherLiveOwnersDoNotCount(t *testing.T) {
	t.Parallel()
	SkipIfNotAcceptanceTest(t)
	for name, other := range map[string]struct{ email, userID string }{
		"undeclared_owner": {caDepCarol, "usr_mock_carol"},
		"calling_identity": {caLastOwnerCaller, "usr_mock_caller"},
	} {
		t.Run(name, func(t *testing.T) {
			w := caLastOwnerWorkspace(t)
			w.setup(caDepResourceHCL(false, map[string]caDepMemberDecl{caDepBob: {BaseRole: "owner"}}))
			caLastOwnerSeed(w.m, other.email, other.userID)
			members := caLastOwnerPair(caDepBob, caDepDave)
			r, _ := caLastOwnerApply(t, w, 2, members, caLastOwnerRefuseDave())
			caLastOwnerAssertHeld(t, w, r, members, map[string]string{caDepBob: "usr_mock_bob"})
			w.want(w.m.liveRoles()[other.email] == "owner", other.email+" is untouched")
		})
	}
}

// A live member whose role could not be read may be the owner, and here is.
func TestAccCloudAccessResource_LastOwnerUnreadableRoleHeld(t *testing.T) {
	t.Parallel()
	SkipIfNotAcceptanceTest(t)
	w := caLastOwnerWorkspace(t)
	w.setup(caDepResourceHCL(false, map[string]caDepMemberDecl{caDepBob: {BaseRole: "owner"}}))
	noRole := caDepInterceptRolesWithdrawingBaseRoles(w.m, map[string]bool{caDepBob: true})
	refuse := caLastOwnerRefuseDave()
	members := caLastOwnerPair(caDepBob, caDepDave)
	r, _ := caLastOwnerApply(t, w, 1, members, func(w http.ResponseWriter, r *http.Request, body string) bool {
		return noRole(w, r) || refuse(w, r, body)
	})
	caLastOwnerAssertHeld(t, w, r, members, map[string]string{caDepBob: "usr_mock_bob"})
}

// A configuration that declares no owner is applied as written.
func TestAccCloudAccessResource_LastOwnerNoOwnerDeclaredIsApplied(t *testing.T) {
	t.Parallel()
	SkipIfNotAcceptanceTest(t)
	w := caLastOwnerWorkspace(t)
	w.setup(caDepResourceHCL(false, map[string]caDepMemberDecl{caDepBob: {BaseRole: "owner"}}))
	r, _ := caLastOwnerApply(t, w, 1, map[string]caDepMemberDecl{caDepBob: {BaseRole: "writer"}}, nil)
	caLastOwnerAssertNothingHeld(t, w, r)
	w.want(w.m.liveRoles()[caDepBob] == "writer", "bob is lowered as declared")
}

// The replacement left the organization, which does not stop revokes: an
// undeclared writer goes while the owner is held. The advice must not say to
// delete the departed owner's entry for a clean plan, which would lift the hold.
func TestAccCloudAccessResource_LastOwnerHeldWhileRevokesRun(t *testing.T) {
	t.Parallel()
	SkipIfNotAcceptanceTest(t)
	w := caLastOwnerWorkspace(t)
	w.setup(caDepResourceHCL(false, map[string]caDepMemberDecl{
		caDepAlice: {BaseRole: "writer"}, caDepBob: {BaseRole: "owner"}, caDepCarol: {BaseRole: "writer"},
	}))
	caDepLeave(w.m, caDepAlice)
	members := caLastOwnerPair(caDepBob, caDepAlice)
	r, _ := caLastOwnerApply(t, w, 1, members, nil)
	w.want(r.revoked() && !w.m.hasMember(caDepCarol), "the undeclared writer is revoked")
	w.want(!r.has(r.warns, "Delete their entries from member so the next plan"), "no advice to delete the departed owner's entry for a clean plan")
	w.want(!r.has(r.warns, "ran its revokes as configured"), "no claim that everything ran as configured")
	w.want(r.has(r.warns, "This apply ran its revokes, but some owners kept their role; see the next warning. First declare another owner"), "the corrected advice")
	caLastOwnerAssertHeld(t, w, r, members, map[string]string{caDepBob: "usr_mock_bob"})
}

// Holding a member's cloud role does not hold the project roles they gain.
func TestAccCloudAccessResource_LastOwnerHeldStillGetsProjectRole(t *testing.T) {
	t.Parallel()
	SkipIfNotAcceptanceTest(t)
	w := caLastOwnerWorkspace(t)
	w.setup(caDepResourceHCL(false, map[string]caDepMemberDecl{caDepBob: {BaseRole: "owner"}}))
	members := map[string]caDepMemberDecl{
		caDepBob:  {BaseRole: "writer", Projects: map[string]string{caLastOwnerProject: "readonly"}},
		caDepDave: {BaseRole: "owner"},
	}
	r, _ := caLastOwnerApply(t, w, 1, members, caLastOwnerRefuseDave())
	w.m.inner.mu.Lock()
	got := w.m.inner.projectCollaborators[caLastOwnerProject][caDepBob].permissionLevel
	w.m.inner.mu.Unlock()
	w.want(got == "readonly", "bob's project role is granted, got "+got)
	caLastOwnerAssertHeld(t, w, r, members, map[string]string{caDepBob: "usr_mock_bob"})
}

// The owner's email changed between the member-list read and the organization
// lookup, so only the user ID still ties the declared member to the live owner.
func TestAccCloudAccessResource_LastOwnerEmailChangedStillHeld(t *testing.T) {
	t.Parallel()
	SkipIfNotAcceptanceTest(t)
	const renamed = "bob.new@example.com"
	w := caLastOwnerWorkspace(t)
	w.setup(caDepResourceHCL(false, map[string]caDepMemberDecl{caDepBob: {BaseRole: "owner"}}))
	caDepRemoveOrgMemberOnly(w.m, caDepBob)
	caDepAddOrgMember(w.m, renamed, "ide_mock_usr_mock_bob", "usr_mock_bob")
	members := caLastOwnerPair(renamed, caDepDave)
	r, _ := caLastOwnerApply(t, w, 1, members, caLastOwnerRefuseDave())
	caLastOwnerAssertHeld(t, w, r, members, map[string]string{renamed: "usr_mock_bob"})
}

// The sole owner is the calling identity: declaring it lower is refused.
func TestAccCloudAccessResource_LastOwnerIsCallerCannotBeDemoted(t *testing.T) {
	t.Parallel()
	SkipIfNotAcceptanceTest(t)
	w := caLastOwnerWorkspace(t)
	caDepAddOrgMember(w.m, caLastOwnerCaller, "ide_mock_usr_mock_caller", "usr_mock_caller")
	caLastOwnerSeed(w.m, caLastOwnerCaller, "usr_mock_caller")
	r, _ := caLastOwnerApply(t, w, 1, caLastOwnerPair(caLastOwnerCaller, caDepAlice), nil)
	w.want(!r.ok && r.has(r.errs, "Cannot Manage Your Own Cloud Access Here"), "the plan refuses to declare the caller")
	w.want(len(r.writes) == 0, "nothing is written")
	w.want(w.m.liveRoles()[caLastOwnerCaller] == "owner", "the caller is still an owner")
}
