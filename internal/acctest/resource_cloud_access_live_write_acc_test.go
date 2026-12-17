package acctest

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/anyscale/terraform-provider-anyscale/internal/provider"
	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
)

// Live write-path verification for anyscale_cloud_access - the behaviors
// that cannot be proven by a mock, since each asks what the real backend
// does with an authoritative write, not what the provider sends.
//
// The write path is unconditional; these run against the real resource on any
// build.
//
// Hard rule, stricter here than anywhere else: every test below creates
// its OWN fresh ephemeral cloud and destroys it afterward. NEVER the static
// tfp-test-aws-useast1-STATIC fixture - an authoritative Create/Delete
// against it would revoke real people's real access.
//
// The test SUBJECT is ANYSCALE_TEST_USER_EMAIL, the designated no-cloud
// member fixture (requireRealInfraTestUser) - never a freshly-created
// service account, since a leak-on-panic there is still a leak.

// cloudAccessLiveOOBMember performs an out-of-band grant on a cloud, bypassing
// Terraform entirely - the legacy bootstrap-plus-permission-level path, which
// is what a real console/CLI administrator would use. Returns the identity_id
// the cloud-scope collaborator endpoints key on.
func cloudAccessLiveOOBMember(t *testing.T, client *provider.Client, cloudID, email, permissionLevel string) string {
	t.Helper()
	ctx := context.Background()

	body, _ := json.Marshal(map[string]string{"email": email, "permission_level": permissionLevel})
	resp, err := client.DoRequest(ctx, http.MethodPost,
		fmt.Sprintf("/api/v2/clouds/%s/collaborators/users", cloudID), bytes.NewReader(body))
	if err != nil {
		t.Fatalf("out-of-band add of %s to cloud %s failed: %v", email, cloudID, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusNoContent {
		raw, _ := io.ReadAll(resp.Body)
		failOnOrgModeMismatch(t, string(raw))
		t.Fatalf("out-of-band add of %s to cloud %s: status %d: %s", email, cloudID, resp.StatusCode, raw)
	}

	return cloudAccessLiveIdentityID(t, client, cloudID, email)
}

// cloudAccessLiveIdentityID resolves an email to its cloud-scope identity_id
// via the same search endpoint the resource reads.
func cloudAccessLiveIdentityID(t *testing.T, client *provider.Client, cloudID, email string) string {
	t.Helper()
	ctx := context.Background()

	resp, err := client.DoRequest(ctx, http.MethodPost,
		fmt.Sprintf("/api/v2/clouds/%s/collaborators/users/search", cloudID), strings.NewReader(`{}`))
	if err != nil {
		t.Fatalf("member search on cloud %s failed: %v", cloudID, err)
	}
	defer func() { _ = resp.Body.Close() }()
	var page struct {
		Results []struct {
			ID    string `json:"id"`
			Value struct {
				Email string `json:"email"`
			} `json:"value"`
		} `json:"results"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&page); err != nil {
		t.Fatalf("decoding member search response failed: %v", err)
	}
	for _, r := range page.Results {
		if strings.EqualFold(r.Value.Email, email) {
			return r.ID
		}
	}
	t.Fatalf("email %s not found in cloud %s's member search: %+v", email, cloudID, page.Results)
	return ""
}

// cloudAccessLiveUserID resolves an email to its Anyscale user_id via the
// cloud-scope search, needed for the roles PUT (which is user_id-keyed, not
// identity_id-keyed).
func cloudAccessLiveUserID(t *testing.T, client *provider.Client, cloudID, email string) string {
	t.Helper()
	ctx := context.Background()

	resp, err := client.DoRequest(ctx, http.MethodPost,
		fmt.Sprintf("/api/v2/clouds/%s/collaborators/users/search", cloudID), strings.NewReader(`{}`))
	if err != nil {
		t.Fatalf("member search on cloud %s failed: %v", cloudID, err)
	}
	defer func() { _ = resp.Body.Close() }()
	var page struct {
		Results []struct {
			Value struct {
				ID    string `json:"id"`
				Email string `json:"email"`
			} `json:"value"`
		} `json:"results"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&page); err != nil {
		t.Fatalf("decoding member search response failed: %v", err)
	}
	for _, r := range page.Results {
		if strings.EqualFold(r.Value.Email, email) {
			return r.Value.ID
		}
	}
	t.Fatalf("email %s not found in cloud %s's member search: %+v", email, cloudID, page.Results)
	return ""
}

// cloudAccessLiveSetRole grants an RBAC role out-of-band via the same roles
// PUT the reconcile itself uses - simulating a change made through a channel
// other than THIS Terraform resource (e.g. a second practitioner, or a script).
func cloudAccessLiveSetRole(t *testing.T, client *provider.Client, cloudID, userID, baseRole string, denyRoles []string) {
	t.Helper()
	ctx := context.Background()

	if denyRoles == nil {
		denyRoles = []string{}
	}
	body, _ := json.Marshal(map[string]interface{}{"base_role": baseRole, "deny_roles": denyRoles})
	resp, err := client.DoRequest(ctx, http.MethodPut,
		fmt.Sprintf("/api/v2/clouds/%s/collaborators/users/%s/roles", cloudID, userID), bytes.NewReader(body))
	if err != nil {
		t.Fatalf("out-of-band roles PUT for user %s on cloud %s failed: %v", userID, cloudID, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusNoContent {
		raw, _ := io.ReadAll(resp.Body)
		failOnOrgModeMismatch(t, string(raw))
		t.Fatalf("out-of-band roles PUT for user %s on cloud %s: status %d: %s", userID, cloudID, resp.StatusCode, raw)
	}
}

// cloudAccessLiveMemberEmails reads the real, current cloud-scope member list
// straight from the backend - the assertion every test below actually cares
// about, since state can lie but the backend cannot.
func cloudAccessLiveMemberEmails(t *testing.T, client *provider.Client, cloudID string) map[string]bool {
	t.Helper()
	emails, err := fetchCollaboratorEmails(context.Background(), client, http.MethodPost,
		fmt.Sprintf("/api/v2/clouds/%s/collaborators/users/search", cloudID), strings.NewReader(`{}`))
	if err != nil {
		t.Fatalf("member search on cloud %s failed: %v", cloudID, err)
	}
	return emails
}

// cloudAccessLiveProjectMemberEmails reads a project's real, current
// collaborator list straight from the backend.
func cloudAccessLiveProjectMemberEmails(t *testing.T, client *provider.Client, projectID string) map[string]bool {
	t.Helper()
	emails, err := fetchCollaboratorEmails(context.Background(), client, http.MethodGet,
		fmt.Sprintf("/api/v2/projects/%s/collaborators/users", projectID), nil)
	if err != nil {
		t.Fatalf("project collaborator list for %s failed: %v", projectID, err)
	}
	return emails
}

// fetchCollaboratorEmails returns the lowercased emails in one collaborator
// list response. Any status other than 200 is an error: callers assert that
// an email is ABSENT, and an error body decoded as an empty list would make
// that assertion pass without the backend ever answering.
func fetchCollaboratorEmails(ctx context.Context, client *provider.Client, method, path string, body io.Reader) (map[string]bool, error) {
	page, err := provider.DoRequestAndParse[struct {
		Results []struct {
			Value struct {
				Email string `json:"email"`
			} `json:"value"`
		} `json:"results"`
	}](ctx, client, method, path, body, http.StatusOK)
	if err != nil {
		return nil, err
	}
	emails := make(map[string]bool, len(page.Results))
	for _, r := range page.Results {
		emails[strings.ToLower(r.Value.Email)] = true
	}
	return emails, nil
}

// cloudAccessLiveConfig is the shared HCL shape for these tests: the real
// "anyscale" provider (no mock URL override - it authenticates exactly as
// the ambient environment does, per CLAUDE.md's resolution order), one
// anyscale_cloud_access resource, and whatever member map the caller passes
// raw. Kept as a single string builder so every test constructs its config
// the same way, rather than five slightly different HCL templates.
func cloudAccessLiveConfig(cloudID, memberHCL string, allowEmpty bool) string {
	return realInfraProviderBlock() + fmt.Sprintf(`
resource "anyscale_cloud_access" "live" {
  cloud_id               = %[1]q
  allow_empty_member_set = %[2]t
  member = {
%[3]s
  }
}
`, cloudID, allowEmpty, memberHCL)
}

// TestAccCloudAccessResource_LiveColdImportAndDelete covers two behaviors
// on the SAME ephemeral cloud, since one lifecycle naturally produces
// both: a cold import populates member with exactly the real member set
// minus the caller, and Delete revokes every managed member. Seed a
// member out-of-band, import, then let the test's own automatic destroy
// (asserted via CheckDestroy) prove the revoke.
//
// Run: TF_ACC=1 ANYSCALE_TEST_USER_EMAIL=<disposable member> ANYSCALE_TEST_ORG_NAME=<org> go test ./internal/acctest -run '^TestAccCloudAccessResource_LiveColdImportAndDelete$' -v -count=1
func TestAccCloudAccessResource_LiveColdImportAndDelete(t *testing.T) {
	email := requireRealInfraTestUser(t)
	skipUnlessTestOrgMode(t, testOrgModeLegacy, "anyscale_cloud_access writes answer 409 in a converted organization")
	PreCheck(t)

	client, err := GetTestClient()
	if err != nil {
		t.Fatalf("failed to get test client: %v", err)
	}

	cloudID, _, err := createEphemeralTestCloud(t)
	if err != nil {
		t.Fatalf("failed to create ephemeral test cloud: %v", err)
	}

	// Seeded OUT OF BAND, before Terraform ever sees this cloud - the real
	// member set a cold import must recover exactly.
	cloudAccessLiveOOBMember(t, client, cloudID, email, "write")

	resourceName := "anyscale_cloud_access.live"
	config := cloudAccessLiveConfig(cloudID, fmt.Sprintf(`    %[1]q = { base_role = "writer" }`, email), false)

	resource.Test(t, resource.TestCase{
		ErrorCheck:               orgModeErrorCheck(t),
		ProtoV6ProviderFactories: ProtoV6ProviderFactories,
		// The test's own automatic destroy at the end of this test IS
		// the revoke under test. Assert against the real backend, not state.
		CheckDestroy: func(*terraform.State) error {
			live := cloudAccessLiveMemberEmails(t, client, cloudID)
			if live[strings.ToLower(email)] {
				return fmt.Errorf("revoke check FAILED: %s still has real cloud access after Delete - the backend reports %v",
					email, live)
			}
			return nil
		},
		Steps: []resource.TestStep{
			{
				// Import must recover EXACTLY the real member set the
				// out-of-band seed created, minus the caller (who was never
				// added here, so there is nothing to exclude, but the
				// resource must still not error resolving/excluding them).
				//
				// No ImportStateVerify: this is a COLD import (no preceding
				// Create in this test), so there is no prior state to verify
				// against - .agents/skills/acceptance-tests/SKILL.md's documented guidance on this
				// exact shape. Config is required by terraform-plugin-testing
				// even for an import-only step, to know which provider
				// configuration to import through.
				Config:        config,
				ResourceName:  resourceName,
				ImportState:   true,
				ImportStateId: cloudID,
				ImportStateCheck: func(states []*terraform.InstanceState) error {
					if len(states) != 1 {
						return fmt.Errorf("expected 1 imported instance state, got %d", len(states))
					}
					attrs := states[0].Attributes
					if got := attrs["member.%"]; got != "1" {
						return fmt.Errorf("import check FAILED: imported member.%% = %q, want \"1\" (exactly the seeded member): %+v",
							got, attrs)
					}
					if _, ok := attrs["member."+email+".base_role"]; !ok {
						return fmt.Errorf("import check FAILED: import did not recover the seeded member %s: %+v", email, attrs)
					}
					return nil
				},
			},
			{
				// A config declaring exactly the recovered member, so this
				// test's own end-of-run destroy has a real resource to
				// destroy rather than relying on import's throwaway state
				// (which terraform-plugin-testing discards at the end of
				// the step that verifies import).
				//
				// This step itself is a real apply (Create runs again since
				// import's state didn't persist into this step -
				// .agents/skills/acceptance-tests/SKILL.md's
				// own documented gotcha), not a no-op - it does NOT prove
				// the no-op property on its own. The no-op proof is step 3, below.
				Config: config,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr(resourceName, "member.%", "1"),
					resource.TestCheckResourceAttr(resourceName, "member."+email+".base_role", "writer"),
				),
			},
			{
				// A config declaring exactly the recovered members
				// plans EMPTY. This is the "Test B" shape
				// .agents/skills/acceptance-tests/SKILL.md
				// prescribes for import-recovery coverage - two sequential
				// Config-only steps, no import involved, so state actually
				// carries forward between them (unlike the discarded
				// throwaway ImportState step above). Step 2 just applied
				// this exact config for real; re-planning the SAME config
				// here must show no changes.
				Config:             config,
				PlanOnly:           true,
				ExpectNonEmptyPlan: false,
			},
		},
	})
}

// TestAccCloudAccessResource_LiveCreateRevokesUndeclaredMembers proves that an
// authoritative Create against a cloud already holding an undeclared member
// revokes them. The fixture is added out-of-band BEFORE Terraform ever runs,
// then Create declares an EMPTY member set - the starkest form of "the
// configuration does not declare this person."
//
// Run: TF_ACC=1 ANYSCALE_TEST_USER_EMAIL=<disposable member> ANYSCALE_TEST_ORG_NAME=<org> go test ./internal/acctest -run '^TestAccCloudAccessResource_LiveCreateRevokesUndeclaredMembers$' -v -count=1
func TestAccCloudAccessResource_LiveCreateRevokesUndeclaredMembers(t *testing.T) {
	email := requireRealInfraTestUser(t)
	skipUnlessTestOrgMode(t, testOrgModeLegacy, "anyscale_cloud_access writes answer 409 in a converted organization")
	PreCheck(t)

	client, err := GetTestClient()
	if err != nil {
		t.Fatalf("failed to get test client: %v", err)
	}

	cloudID, _, err := createEphemeralTestCloud(t)
	if err != nil {
		t.Fatalf("failed to create ephemeral test cloud: %v", err)
	}

	// UNDECLARED and out of band - the fixture has real cloud access before
	// this resource is ever created, and the config below never names them.
	cloudAccessLiveOOBMember(t, client, cloudID, email, "write")
	if live := cloudAccessLiveMemberEmails(t, client, cloudID); !live[strings.ToLower(email)] {
		t.Fatalf("precondition failed: the out-of-band seed did not land: %v", live)
	}

	resourceName := "anyscale_cloud_access.live"
	// allow_empty_member_set=true: an empty member map on a cloud that
	// currently has members is otherwise a plan-time refusal, and
	// this test's whole point is authoritative Create against exactly that
	// starting condition.
	config := cloudAccessLiveConfig(cloudID, "", true)

	resource.Test(t, resource.TestCase{
		ErrorCheck:               orgModeErrorCheck(t),
		ProtoV6ProviderFactories: ProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				Config: config,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr(resourceName, "member.%", "0"),
					// Assert against the BACKEND, not state, that
					// Create actually revoked the undeclared member.
					func(*terraform.State) error {
						live := cloudAccessLiveMemberEmails(t, client, cloudID)
						if live[strings.ToLower(email)] {
							return fmt.Errorf("revoke check FAILED: Create did not revoke the undeclared member %s - backend still reports %v",
								email, live)
						}
						return nil
					},
				),
			},
		},
	})
}

// freshResourceRetryWindow bounds the propagation retries below.
const freshResourceRetryWindow = 90 * time.Second

// createProjectOnFreshCloud creates an ephemeral project under a cloud this test
// created moments earlier. Creating a project on a just-created cloud 403s until
// the owner grant on the new cloud propagates (measured on the real API: 403
// immediately, 201 after about 10s), so a 403 is retried every 5s until
// freshResourceRetryWindow after cloudCreatedAt. Any other error, or a 403 after
// the window, is returned as is. A failed attempt creates nothing and registers
// no cleanup; only the attempt that succeeds registers one, inside
// CreateEphemeralTestProjectForCloud.
func createProjectOnFreshCloud(t *testing.T, cloudID string, cloudCreatedAt time.Time) (string, error) {
	t.Helper()
	for {
		projectID, _, err := CreateEphemeralTestProjectForCloud(t, cloudID)
		if err == nil {
			return projectID, nil
		}
		// CreateEphemeralTestProjectForCloud reports a non-2xx as "(status N)".
		if !strings.Contains(err.Error(), "(status 403)") || time.Since(cloudCreatedAt) >= freshResourceRetryWindow {
			return "", err
		}
		t.Logf("project create on fresh cloud %s returned 403 (owner grant not yet propagated); retrying in 5s", cloudID)
		time.Sleep(5 * time.Second)
	}
}

// waitForProjectGrantable blocks until the caller may grant roles on a project
// this test just created. The creator's permission to manage a new project's
// collaborators propagates separately from the project itself: batch_create
// 403s for roughly 8-23s after creation (measured on the real API), and the
// provider records that 403 in ungranted_members rather than failing the apply,
// so the test's first step would otherwise check for a grant that was never
// made. An empty batch_create passes the same permission check and writes
// nothing (204 once ready, 403 before), so it is used as the probe.
func waitForProjectGrantable(t *testing.T, client *provider.Client, projectID string) {
	t.Helper()
	deadline := time.Now().Add(freshResourceRetryWindow)
	path := fmt.Sprintf("/api/v2/projects/%s/collaborators/users/batch_create", projectID)
	for {
		_, err := provider.DoRequestRaw(context.Background(), client, http.MethodPost, path,
			strings.NewReader("[]"), http.StatusOK, http.StatusNoContent)
		if err == nil {
			return
		}
		var statusErr *provider.UnexpectedStatusError
		if !errors.As(err, &statusErr) || statusErr.StatusCode != http.StatusForbidden || time.Now().After(deadline) {
			t.Fatalf("project %s never accepted collaborator writes: %v", projectID, err)
		}
		t.Logf("project %s not yet grantable (403); retrying in 5s", projectID)
		time.Sleep(5 * time.Second)
	}
}

// TestAccCloudAccessResource_LiveProjectRoleDropRevokes proves that dropping
// a project entry from a member's config revokes that project role on the
// real backend.
func TestAccCloudAccessResource_LiveProjectRoleDropRevokes(t *testing.T) {
	email := requireRealInfraTestUser(t)
	skipUnlessTestOrgMode(t, testOrgModeLegacy, "anyscale_cloud_access writes answer 409 in a converted organization")
	PreCheck(t)

	client, err := GetTestClient()
	if err != nil {
		t.Fatalf("failed to get test client: %v", err)
	}

	cloudCreatedAt := time.Now()
	cloudID, _, err := createEphemeralTestCloud(t)
	if err != nil {
		t.Fatalf("failed to create ephemeral test cloud: %v", err)
	}
	projectID, err := createProjectOnFreshCloud(t, cloudID, cloudCreatedAt)
	if err != nil {
		t.Fatalf("failed to create ephemeral test project: %v", err)
	}
	waitForProjectGrantable(t, client, projectID)

	resourceName := "anyscale_cloud_access.live"
	withProjectRole := cloudAccessLiveConfig(cloudID, fmt.Sprintf(`    %[1]q = {
      base_role = "writer"
      projects  = { %[2]q = "readonly" }
    }`, email, projectID), false)
	withoutProjectRole := cloudAccessLiveConfig(cloudID, fmt.Sprintf(`    %[1]q = { base_role = "writer" }`, email), false)

	resource.Test(t, resource.TestCase{
		ErrorCheck:               orgModeErrorCheck(t),
		ProtoV6ProviderFactories: ProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				Config: withProjectRole,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr(resourceName, "member."+email+".projects."+projectID, "readonly"),
					func(*terraform.State) error {
						live := cloudAccessLiveProjectMemberEmails(t, client, projectID)
						if !live[strings.ToLower(email)] {
							return fmt.Errorf("precondition failed: the project grant did not land on the backend: %v", live)
						}
						return nil
					},
				),
			},
			{
				// The project entry is dropped, not just changed - the
				// exact shape that must revoke.
				Config: withoutProjectRole,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckNoResourceAttr(resourceName, "member."+email+".projects."+projectID),
					// Assert against the BACKEND that the
					// project role was actually revoked, not merely absent
					// from config.
					func(*terraform.State) error {
						live := cloudAccessLiveProjectMemberEmails(t, client, projectID)
						if live[strings.ToLower(email)] {
							return fmt.Errorf("revoke check FAILED: dropping the project entry did not revoke %s's real project role - backend still reports %v",
								email, live)
						}
						return nil
					},
				),
			},
		},
	})
}

// TestAccCloudAccessResource_LiveOutOfBandRoleChangeDetectedAndCorrected
// proves that an out-of-band change made through the RBAC roles path (the
// same path this resource itself writes through) is detected on refresh and
// corrected on the next apply.
//
// Uses a ROLE CHANGE on the already-managed fixture, rather than a brand
// new grant to a second identity, because no second safe non-admin,
// non-caller identity exists to use for this (creating one was ruled out).
// The mechanism under test - an RBAC-path write this
// resource did not make, read back on refresh, corrected on apply - is
// identical either way: the property under test is the ROUTE the drift
// arrives through (roles path vs legacy path), not grant vs. role-change.
//
// Run: TF_ACC=1 ANYSCALE_TEST_USER_EMAIL=<disposable member> ANYSCALE_TEST_ORG_NAME=<org> go test ./internal/acctest -run '^TestAccCloudAccessResource_LiveOutOfBandRoleChangeDetectedAndCorrected$' -v -count=1
func TestAccCloudAccessResource_LiveOutOfBandRoleChangeDetectedAndCorrected(t *testing.T) {
	email := requireRealInfraTestUser(t)
	skipUnlessTestOrgMode(t, testOrgModeLegacy, "anyscale_cloud_access writes answer 409 in a converted organization")
	PreCheck(t)

	client, err := GetTestClient()
	if err != nil {
		t.Fatalf("failed to get test client: %v", err)
	}

	cloudID, _, err := createEphemeralTestCloud(t)
	if err != nil {
		t.Fatalf("failed to create ephemeral test cloud: %v", err)
	}

	resourceName := "anyscale_cloud_access.live"
	config := cloudAccessLiveConfig(cloudID, fmt.Sprintf(`    %[1]q = { base_role = "writer" }`, email), false)

	resource.Test(t, resource.TestCase{
		ErrorCheck:               orgModeErrorCheck(t),
		ProtoV6ProviderFactories: ProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				Config: config,
				Check:  resource.TestCheckResourceAttr(resourceName, "member."+email+".base_role", "writer"),
			},
			{
				// Between steps: an out-of-band RBAC write this resource did
				// not make, changing writer -> owner.
				//
				// PlanOnly + ExpectNonEmptyPlan, NOT RefreshState: RefreshState
				// asserts a subsequent plan against the SAME config is EMPTY -
				// it exists to prove a refresh causes no drift, the opposite of
				// what this step needs to prove. The detection half is that the
				// drift IS visible: the plan (which refreshes first) must show a
				// change, because state now reports "owner" from the real
				// backend while the unchanged config still declares "writer".
				PreConfig: func() {
					userID := cloudAccessLiveUserID(t, client, cloudID, email)
					cloudAccessLiveSetRole(t, client, cloudID, userID, "owner", nil)
				},
				Config:             config,
				PlanOnly:           true,
				ExpectNonEmptyPlan: true,
			},
			{
				// Re-apply the ORIGINAL config (writer). The correction
				// half: the next apply must set the real role back to what
				// the configuration declares.
				Config: config,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr(resourceName, "member."+email+".base_role", "writer"),
					func(*terraform.State) error {
						live := cloudAccessLiveMemberEmails(t, client, cloudID) // presence check only
						if !live[strings.ToLower(email)] {
							return fmt.Errorf("precondition broke: %s is no longer a member at all: %v", email, live)
						}
						userID := cloudAccessLiveUserID(t, client, cloudID, email)
						roles := cloudAccessLiveReadRoles(t, client, cloudID)
						got, ok := roles[userID]
						if !ok || len(got) == 0 || !strings.EqualFold(got[0], "writer") {
							return fmt.Errorf("correction check FAILED: the out-of-band owner grant was not corrected - backend reports base_roles=%v for %s, want [writer]",
								got, email)
						}
						return nil
					},
				),
			},
		},
	})
}

// cloudAccessLiveReadRoles reads the real per-user RBAC role listing for a
// cloud - the surface the out-of-band role-change test is actually about,
// distinct from the coarse
// permission_level the plain member search reports.
func cloudAccessLiveReadRoles(t *testing.T, client *provider.Client, cloudID string) map[string][]string {
	t.Helper()
	ctx := context.Background()

	resp, err := client.DoRequest(ctx, http.MethodGet, fmt.Sprintf("/api/v2/clouds/%s/collaborators/roles", cloudID), nil)
	if err != nil {
		t.Fatalf("roles read for cloud %s failed: %v", cloudID, err)
	}
	defer func() { _ = resp.Body.Close() }()
	var page struct {
		Results []struct {
			UserID    string   `json:"user_id"`
			BaseRoles []string `json:"base_roles"`
		} `json:"results"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&page); err != nil {
		t.Fatalf("decoding roles response failed: %v", err)
	}
	out := make(map[string][]string, len(page.Results))
	for _, r := range page.Results {
		out[r.UserID] = r.BaseRoles
	}
	return out
}
