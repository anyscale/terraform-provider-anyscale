package acctest

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/anyscale/terraform-provider-anyscale/internal/provider"
	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
)

// TestAccIAMOrganizationInvitationResource_RealAPI sends, re-plans, imports and
// revokes a real organization invitation.
//
// The invitee is a fresh plus-address on ANYSCALE_TEST_USER_EMAIL's mailbox
// (local+tfacc-inv-<rand>@domain), so the email lands in an inbox the tester
// controls and no real person is invited. It does send one email and spends
// one of the organization's 20 invitations per 24 hours. An organization that
// requires single sign-on refuses to invite; run this against one that does
// not.
//
// Every attribute but email is Computed and an email change replaces the
// invitation, so there is no in-place update. The second step changes only the
// email's letter case and asserts a no-op plan instead: the backend treats
// case variants as one invitation, so replacing would revoke and re-send for
// nothing.
//
// Destroy invalidates the invitation. The row is never deleted, so
// CheckDestroy reads it back by ID and requires it gone or expired.
//
// Run: TF_ACC=1 ANYSCALE_TEST_USER_EMAIL=<mailbox you control> ANYSCALE_TEST_ORG_NAME=<org> go test ./internal/acctest -run '^TestAccIAMOrganizationInvitationResource_RealAPI$' -v -count=1
func TestAccIAMOrganizationInvitationResource_RealAPI(t *testing.T) {
	SkipIfNotAcceptanceTest(t)
	base := strings.TrimSpace(os.Getenv("ANYSCALE_TEST_USER_EMAIL"))
	if base == "" {
		t.Skip("ANYSCALE_TEST_USER_EMAIL not set - skipping real-API invitation test. The invitee is a " +
			"plus-address derived from it, so set it to a mailbox you control.")
	}
	PreCheck(t)
	requireTestOrgName(t, "this test sends a real invitation")

	email, err := plusAddress(base, UniqueName(t, "inv"))
	if err != nil {
		t.Fatalf("ANYSCALE_TEST_USER_EMAIL: %s", err)
	}
	invitee := sweepRedactEmail(email)
	t.Logf("inviting %s", invitee)

	var invitationID string
	createdAttrs := make(map[string]string)
	// Backstop if the run dies before destroy: revoke the invitation if it is
	// still pending. Idempotent; 404 is fine.
	t.Cleanup(func() {
		if invitationID == "" {
			return
		}
		if err := checkInvitationRevoked(invitee, invitationID); err == nil {
			return
		}
		status, body, err := orgAPI("POST", "/api/v2/organization_invitations/"+invitationID+"/invalidate", nil)
		if err != nil || (status >= 300 && status != http.StatusNotFound) {
			t.Errorf("CLEANUP FAILED: invitation for %s may still be pending (HTTP %d, %v): %s. "+
				"Revoke it in the console.", invitee, status, err, truncateBody(provider.RedactInvitationIDs(string(body)), 256))
		}
	})

	const addr = "anyscale_iam_organization_invitation.test"
	config := func(e string) string {
		return realInfraProviderBlock() + fmt.Sprintf(`
resource "anyscale_iam_organization_invitation" "test" {
  email = %q
}
`, e)
	}

	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: ProtoV6ProviderFactories,
		CheckDestroy: func(*terraform.State) error {
			if invitationID == "" {
				return fmt.Errorf("no invitation ID was captured, so revocation cannot be checked")
			}
			return checkInvitationRevoked(invitee, invitationID)
		},
		Steps: []resource.TestStep{
			{
				Config: config(email),
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PostApplyPostRefresh: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()},
				},
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr(addr, "email", email),
					resource.TestCheckResourceAttr(addr, "status", "pending"),
					resource.TestCheckNoResourceAttr(addr, "accepted_at"),
					resource.TestCheckResourceAttrSet(addr, "organization_id"),
					resource.TestCheckResourceAttrSet(addr, "expires_at"),
					func(s *terraform.State) error {
						rs, ok := s.RootModule().Resources[addr]
						if !ok {
							return fmt.Errorf("%s not found in state after create", addr)
						}
						invitationID = rs.Primary.Attributes["id"]
						if invitationID == "" {
							return fmt.Errorf("created invitation has an empty id")
						}
						for _, attr := range []string{"email", "status", "organization_id", "created_at", "expires_at"} {
							createdAttrs[attr] = rs.Primary.Attributes[attr]
						}
						return nil
					},
					func(*terraform.State) error { return checkInvitationPending(invitationID, email) },
				),
			},
			{
				Config: config(strings.ToUpper(email)),
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply:             []plancheck.PlanCheck{plancheck.ExpectResourceAction(addr, plancheck.ResourceActionNoop)},
					PostApplyPostRefresh: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()},
				},
				Check: resource.ComposeAggregateTestCheckFunc(
					// State keeps the original casing and the same invitation.
					resource.TestCheckResourceAttr(addr, "email", email),
					func(s *terraform.State) error {
						rs, ok := s.RootModule().Resources[addr]
						if !ok {
							return fmt.Errorf("%s not found in state after the case-only email change", addr)
						}
						if got := rs.Primary.Attributes["id"]; got != invitationID {
							return fmt.Errorf("%s id changed after the case-only email change (expected update-in-place, not replacement)", addr)
						}
						return nil
					},
				),
			},
			{
				ResourceName: addr,
				ImportState:  true,
				ImportStateCheck: func(states []*terraform.InstanceState) error {
					if len(states) != 1 {
						return fmt.Errorf("import produced %d states, want 1", len(states))
					}
					attrs := states[0].Attributes
					if attrs["id"] != invitationID {
						return fmt.Errorf("imported invitation id differs from the created invitation")
					}
					for _, attr := range []string{"email", "status", "organization_id", "created_at", "expires_at"} {
						if attrs[attr] != createdAttrs[attr] {
							return fmt.Errorf("imported %s differs from the created invitation", attr)
						}
					}
					if v, ok := attrs["accepted_at"]; ok && v != "" {
						return fmt.Errorf("imported invitation has accepted_at set before acceptance")
					}
					return nil
				},
			},
		},
	})
}

// plusAddress returns local+tag@domain for base. An existing +tag on base is
// replaced, so the result always routes to the base mailbox. The result is
// lower-cased because the backend stores addresses lower-cased and import
// writes the API's copy.
func plusAddress(base, tag string) (string, error) {
	at := strings.LastIndex(base, "@")
	if at <= 0 || at == len(base)-1 {
		return "", fmt.Errorf("%q is not an email address", base)
	}
	local, domain := base[:at], base[at+1:]
	if plus := strings.Index(local, "+"); plus >= 0 {
		local = local[:plus]
	}
	return strings.ToLower(local + "+" + tag + "@" + domain), nil
}

type liveInvitation struct {
	Email      string  `json:"email"`
	ExpiresAt  string  `json:"expires_at"`
	AcceptedAt *string `json:"accepted_at"`
}

// readLiveInvitation fetches one invitation by ID; found=false on 404.
// invitee is the redacted invitee address used in failure messages.
func readLiveInvitation(invitee, id string) (inv liveInvitation, found bool, err error) {
	status, body, err := orgAPI("GET", "/api/v2/organization_invitations/"+id, nil)
	if err != nil {
		return inv, false, err
	}
	if status == http.StatusNotFound {
		return inv, false, nil
	}
	if status != http.StatusOK {
		return inv, false, fmt.Errorf("GET invitation for %s: HTTP %d: %s", invitee, status, truncateBody(provider.RedactInvitationIDs(string(body)), 256))
	}
	var parsed struct {
		Result liveInvitation `json:"result"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		return inv, false, fmt.Errorf("parse invitation for %s: %w", invitee, err)
	}
	return parsed.Result, true, nil
}

func checkInvitationPending(id, email string) error {
	invitee := sweepRedactEmail(email)
	inv, found, err := readLiveInvitation(invitee, id)
	if err != nil {
		return err
	}
	if !found {
		return fmt.Errorf("API has no invitation for %s after create", invitee)
	}
	if !strings.EqualFold(inv.Email, email) {
		return fmt.Errorf("API invitation for %s is for %q, want %q", invitee, sweepRedactEmail(inv.Email), invitee)
	}
	expires, err := parseInvitationTime(inv.ExpiresAt)
	if err != nil {
		return err
	}
	if inv.AcceptedAt != nil || !time.Now().Before(expires) {
		return fmt.Errorf("API invitation for %s is not pending (accepted_at=%v, expires_at=%s)", invitee, inv.AcceptedAt, inv.ExpiresAt)
	}
	return nil
}

// checkInvitationRevoked passes when the invitation is gone or its expiry is
// in the past: invalidating moves expires_at rather than deleting the row.
func checkInvitationRevoked(invitee, id string) error {
	inv, found, err := readLiveInvitation(invitee, id)
	if err != nil {
		return err
	}
	if !found {
		return nil
	}
	if inv.AcceptedAt != nil {
		return fmt.Errorf("invitation for %s was ACCEPTED (accepted_at=%s); a plus-address invitee should never accept", invitee, *inv.AcceptedAt)
	}
	expires, err := parseInvitationTime(inv.ExpiresAt)
	if err != nil {
		return err
	}
	if time.Now().Before(expires) {
		return fmt.Errorf("invitation for %s is still pending after destroy (expires_at=%s): it was not revoked", invitee, inv.ExpiresAt)
	}
	return nil
}

func parseInvitationTime(s string) (time.Time, error) {
	for _, layout := range []string{time.RFC3339Nano, "2006-01-02T15:04:05.999999", "2006-01-02T15:04:05"} {
		if ts, err := time.Parse(layout, s); err == nil {
			return ts, nil
		}
	}
	return time.Time{}, fmt.Errorf("cannot parse invitation timestamp %q", s)
}
