package provider

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-log/tflog"
)

// The cloud-scope reconcile for anyscale_cloud_access: it makes a cloud's
// collaborator list match the configuration, adding and updating members and
// revoking anyone undeclared.
//
// PROJECT ROLES ARE NOT WRITTEN HERE. The reconcile is deliberately split at
// cloud scope, because the project half depends on two decisions that the cloud
// half does not - whether dropping a project entry revokes that role, and
// whether project roles are refreshed at all. Building the cloud half first
// closes cloud-scope access management without pre-empting either.
//
// THREE PROPERTIES ARE LOAD-BEARING, in the sense that changing any of them
// changes who ends up with access:
//
//  1. Grants run BEFORE revokes, and within the grants a write that lowers a
//     live owner runs LAST (see cloudAccessGrantOrder). A configuration that
//     replaces one owner with another, by dropping the old one or by declaring
//     them with a lower role, must not pass through a moment where the cloud
//     has no owner, and an apply that dies partway through should leave too
//     much access rather than too little - too much is visible in the next
//     plan, while too little is an outage for a real person. When the
//     configuration declares an owner but none of the owners it declares can be
//     confirmed as holding the role, the lowering write is held: not sent, and
//     recorded.
//  2. A failed revoke does not fail the apply. It is recorded in
//     unmanaged_grants and the reconcile continues, because one unrevokable
//     member would otherwise block the entire set forever. A held demotion is
//     recorded there too: it is also access left in place. The attribute is the
//     alarm; see the schema's note on alerting on its length.
//  3. The calling identity is never revoked. The token running Terraform is
//     usually a collaborator on the cloud it manages and frequently its owner,
//     so without this the first apply can lock the operator out of the thing
//     they are managing.

// cloudAccessRetryInitialBackoff and cloudAccessRetryMaxBackoff are vars
// rather than consts purely so tests can override them to milliseconds for
// the duration of a test (save, set, defer-restore) instead of a unit test
// actually waiting out real seconds - production code never changes them.
// Same shape as resource_cloud.go's autoAddUserRetryInitialBackoff.
var (
	cloudAccessRetryInitialBackoff = 1 * time.Second
	cloudAccessRetryMaxBackoff     = 8 * time.Second
)

const (
	// cloudAccessRetryMaxAttempts bounds writes: at most three attempts per
	// write, never unbounded.
	cloudAccessRetryMaxAttempts   = 3
	cloudAccessRetryBackoffFactor = 2.0
)

const (
	cloudAccessGrantFailedSkipReason = "skipped: a grant this apply attempted failed, so no revokes were attempted " +
		"this apply - see ungranted_members for what failed"
	cloudAccessOwnerGuardSkipReason = "skipped: every revoke was skipped because no declared owner could be granted " +
		"(each one left the organization) and a pending revoke could leave the cloud without an owner"
	// cloudAccessSamePersonReason is recorded for a declared member who resolved
	// to a person already declared under another email.
	cloudAccessSamePersonReason = "not granted: this email resolves to the same person as %s, which this configuration " +
		"also declares - declare that person only once, under their current email and with the role they should have"
	// cloudAccessHeldDemotionReason takes the declared role that was not written.
	cloudAccessHeldDemotionReason = "skipped: this member is, or may be, an owner of the cloud, and no owner this " +
		"configuration declares could be confirmed as holding the role, so their role was not changed to %q - see " +
		"ungranted_members for the owner that could not be granted"
)

// cloudAccessRetryableError reports whether err is a genuinely transient
// condition worth retrying: 429, 502, 503, 504, or a connection-level
// failure. Deliberately narrow - every other 4xx is a terminal decision, and
// retrying is safe here only because the roles write has SET semantics
// (live-confirmed as V8, so a repeat write is idempotent) and the bootstrap
// already absorbs its own conflict response; neither holds for a batch
// endpoint, which is why those stay unused here.
func cloudAccessRetryableError(err error) bool {
	return transientWriteError(err,
		http.StatusTooManyRequests, http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout)
}

// cloudAccessDoWriteRetry wraps DoRequestRaw with the bounded retry
// policy. A budget exhausted mid-reconcile converges and records (Ungranted
// or Unmanaged, plus a warning) rather than erroring - the
// never-error-after-a-successful-write rule admits no exemption here.
func cloudAccessDoWriteRetry(
	ctx context.Context, client *Client, method, path string, body io.Reader, expectedStatuses ...int,
) ([]byte, error) {
	return doWriteWithRetry(ctx, client, writeRetryPolicy{
		initialBackoff: cloudAccessRetryInitialBackoff,
		maxBackoff:     cloudAccessRetryMaxBackoff,
		maxAttempts:    cloudAccessRetryMaxAttempts,
		backoffFactor:  cloudAccessRetryBackoffFactor,
		retryable:      cloudAccessRetryableError,
		warnMessage:    "Transient failure on cloud_access write, retrying",
	}, method, path, body, expectedStatuses...)
}

// cloudAccessBridgePermissionLevel is the legacy permission_level used to
// establish membership before a role can be written.
//
// Deliberately the most restrictive real legacy value: if the role write that
// follows it fails and this is what is left behind, the blast radius of an
// unintended grant is as small as the legacy vocabulary allows.
const cloudAccessBridgePermissionLevel = "readonly"

// cloudAccessAlreadyHasPermissionsSubstring is the detail substring of the
// bootstrap POST's 409 when the target already has a permissions row for the
// cloud. Treated as an expected, non-fatal outcome rather than a failure - the
// bootstrap runs unconditionally and this is what "they were already a member"
// looks like on the wire.
//
// Because the bootstrap 409s in exactly that case, it cannot downgrade an
// existing member to the bridge permission level: the write does not happen at
// all. That is what makes running it unconditionally safe as well as necessary.
const cloudAccessAlreadyHasPermissionsSubstring = "already has permissions for this cloud"

// cloudAccessAutoAddUserSubstring is the detail substring the backend returns
// when a cloud's auto_add_user setting blocks removing a collaborator. The full
// detail is "Users cannot be removed from clouds which have auto add users
// enabled." and the status is 409.
//
// LIVE-CONFIRMED against a real cloud, byte-for-byte identical to the backend
// source trace it was first taken from. The substring is
// the stable part of that sentence; matching the whole thing would break on a
// reworded message, and matching less would risk a false positive.
const cloudAccessAutoAddUserSubstring = "auto add users enabled"

// cloudAccessPolicyAPISubstring identifies the OTHER structural revoke blocker:
// an organization with directory sync enabled AND at least one Policy API role
// binding refuses to remove any non-service-account member. Unlike
// auto_add_user this is organization-wide rather than per-cloud, there is no
// endpoint to preflight it against, and it returns the SAME 409 status - so the
// two are only distinguishable by their detail text.
//
// anyscale_iam_organization_invitation documents the identical condition on the
// invite path; SCIM alone does not trigger it.
const cloudAccessPolicyAPISubstring = "Policy API"

// cloudAccessDesiredMember is one member as the configuration declares them.
type cloudAccessDesiredMember struct {
	// Email as written in the configuration. Used for diagnostics and for the
	// bootstrap call, which takes an email rather than an id.
	Email     string
	BaseRole  string
	DenyRoles []string
	// Projects maps project ID to the role declared on it. Empty when the
	// configuration declares none, which under this resource's scope means "no
	// project roles are managed for this member", not "this member has none".
	Projects map[string]string
}

// cloudAccessDesiredMembers reads the plan's member map into a map keyed by
// FOLDED email, so it can be compared against the API's own spelling.
//
// deny_roles is sent to the API as [] when the configuration omits it. The roles
// write is a SET, so an omitted attribute means "this member has no
// restrictions", which is the contract the schema documents at cloud scope. This
// is deliberately not the organization-scope contract, where omitting the
// attribute leaves the existing value alone.
func cloudAccessDesiredMembers(ctx context.Context, member types.Map) (map[string]cloudAccessDesiredMember, diag.Diagnostics) {
	var diags diag.Diagnostics
	out := make(map[string]cloudAccessDesiredMember)
	if member.IsNull() || member.IsUnknown() {
		return out, diags
	}

	entries := make(map[string]CloudAccessMemberModel, len(member.Elements()))
	diags.Append(member.ElementsAs(ctx, &entries, false)...)
	if diags.HasError() {
		return out, diags
	}

	for email, m := range entries {
		denyRoles := []string{}
		if !m.DenyRoles.IsNull() && !m.DenyRoles.IsUnknown() {
			var declared []string
			diags.Append(m.DenyRoles.ElementsAs(ctx, &declared, false)...)
			if declared != nil {
				denyRoles = declared
			}
		}
		// Nil when undeclared, as in cloudAccessPriorProjectDeclarations.
		var projects map[string]string
		if !m.Projects.IsNull() && !m.Projects.IsUnknown() {
			diags.Append(m.Projects.ElementsAs(ctx, &projects, false)...)
			if diags.HasError() {
				return out, diags
			}
		}
		out[cloudAccessFoldEmail(email)] = cloudAccessDesiredMember{
			Email:     email,
			BaseRole:  m.BaseRole.ValueString(),
			DenyRoles: denyRoles,
			Projects:  projects,
		}
	}
	return out, diags
}

// cloudAccessFoldEmail is the single definition of "the same person" for this
// resource. Anyscale treats email identity as case-insensitive, so every
// comparison between a configured email and an API-reported one goes through
// here rather than comparing raw strings.
func cloudAccessFoldEmail(email string) string {
	return strings.ToLower(strings.TrimSpace(email))
}

// cloudAccessCallerIdentity is who the provider's token authenticates as.
type cloudAccessCallerIdentity struct {
	UserID string
	Email  string
}

// matches reports whether a member is the caller. Both the user id and the
// folded email are checked because either alone can be absent: the search
// endpoint's user_id is not guaranteed populated for every identity type, and a
// directory-managed address can be reported in a different case than the token
// owner's own record.
func (c cloudAccessCallerIdentity) matches(m cloudAccessRemoteMember) bool {
	if c.UserID != "" && m.UserID == c.UserID {
		return true
	}
	return c.Email != "" && cloudAccessFoldEmail(c.Email) == cloudAccessFoldEmail(m.Email)
}

// fetchCloudAccessCallerIdentity resolves the calling token's own identity.
//
// A failure here is fatal to the reconcile rather than tolerated, and that is
// the whole point: if the caller cannot be identified, the revoke pass cannot
// know to skip them, and the failure mode of guessing is locking the operator
// out of the cloud they are managing. A guard that cannot answer must not fail
// open.
//
// The same holds for a 200 with no user ID. The userinfo model requires both id
// and email, so an empty ID means the body was not a userinfo response at all
// ({"result": null}, {}, a proxy page), and the identity it yields cannot be
// trusted to match anyone. An empty email alone is not rejected: matches()
// works by user ID first, and a missing email is not something to bet on.
func fetchCloudAccessCallerIdentity(ctx context.Context, client *Client) (cloudAccessCallerIdentity, error) {
	userResp, err := DoRequestAndParse[userInfoResponse](ctx, client, "GET", "/api/v2/userinfo/", nil, http.StatusOK)
	if err != nil {
		return cloudAccessCallerIdentity{}, err
	}
	if userResp.Result.ID == "" {
		return cloudAccessCallerIdentity{}, errors.New("the response carried no user ID")
	}
	return cloudAccessCallerIdentity{UserID: userResp.Result.ID, Email: userResp.Result.Email}, nil
}

// cloudAccessReconcileResult is what a reconcile pass produced.
type cloudAccessReconcileResult struct {
	// Unmanaged is one entry per piece of access left in place: first the held
	// demotions, then the grants that could not be revoked, each in the order
	// they were reached.
	Unmanaged []CloudAccessUnmanagedGrantModel

	// Ungranted is one entry per member the configuration declared but this
	// reconcile could not grant, in the order the grants were attempted.
	//
	// This is deliberately its OWN channel, never folded into Unmanaged:
	// Unmanaged means "someone still has access this configuration says they
	// should not have" (an unfinished revoke), while Ungranted means "someone
	// lacks access this configuration says they should have" (an unfinished
	// grant) - opposite problems that would make length(unmanaged_grants) > 0
	// ambiguous between them if merged into one attribute.
	Ungranted []CloudAccessUnmanagedGrantModel

	// OrgConverted is the refusal the API answers every legacy write with once
	// the organization has converted to role bindings. The refusal is per
	// organization, so the first one means every later write would be refused
	// too: the reconcile stops there, with nothing written, and leaves the
	// diagnostic to the caller (an apply errors, a destroy warns).
	OrgConverted error

	// OrgConvertedRead is the same refusal answered to the member-list READ,
	// which a converted organization also refuses. It is kept distinct from
	// OrgConverted because the guidance differs: a refused write points at
	// the replacement surface, while a refused read means this resource can
	// no longer be reconciled at all - an apply errors on it, and a destroy
	// warns and removes the resource from state.
	OrgConvertedRead error

	// Resolved maps the folded email of every declared member this reconcile
	// resolved to the person's user ID. The caller records these in provider
	// private state so a later departure can be proven by ID.
	Resolved map[string]string
}

// grantModelsList converts grants into the Computed attribute value. Always
// a list, never null and never unknown - a Computed list-of-objects left
// unknown has crashed this provider before, so an empty result renders as an
// empty list, never null.
func grantModelsList(grants []CloudAccessUnmanagedGrantModel) (types.List, diag.Diagnostics) {
	elements := make([]attr.Value, 0, len(grants))
	var diags diag.Diagnostics
	for _, g := range grants {
		obj, objDiags := types.ObjectValue(
			map[string]attr.Type{
				"email":      types.StringType,
				"project_id": types.StringType,
				"reason":     types.StringType,
			},
			map[string]attr.Value{
				"email":      g.Email,
				"project_id": g.ProjectID,
				"reason":     g.Reason,
			},
		)
		diags.Append(objDiags...)
		if diags.HasError() {
			return types.ListNull(cloudAccessUnmanagedGrantType()), diags
		}
		elements = append(elements, obj)
	}
	list, listDiags := types.ListValue(cloudAccessUnmanagedGrantType(), elements)
	diags.Append(listDiags...)
	return list, diags
}

// cloudAccessReconcileOptions makes the two decisions that differ between an
// apply and a destroy explicit at each call site, rather than implicit in which
// function did the calling.
type cloudAccessReconcileOptions struct {
	// RevokeUndeclared removes members the configuration does not declare.
	RevokeUndeclared bool

	// RefuseWhenAutoAddUserEnabled aborts before any write when the cloud
	// auto-enrols every organization member, because Terraform cannot be
	// authoritative over such a cloud's member list at all.
	//
	// TRUE for an apply and FALSE for a destroy, and the asymmetry is deliberate.
	// Refusing a destroy would strand the resource in state with no exit but
	// 'terraform state rm', which is a worse position than a destroy that tries,
	// fails on each member and says exactly what to do about it. An apply has
	// somewhere to go back to; a destroy does not.
	RefuseWhenAutoAddUserEnabled bool

	// RefuseWhenGroupPolicyBound aborts before any write when the cloud carries
	// a group policy binding: an asynchronous reconciler flattens group
	// membership into the same collaborator rows with no origin marker, so this
	// resource can't tell a group-derived member from a manual one and would
	// revoke it only to lose to a later silent re-grant, forever out of
	// convergence. Same apply/destroy asymmetry and reason as
	// RefuseWhenAutoAddUserEnabled.
	RefuseWhenGroupPolicyBound bool

	// PriorProjects is what state previously declared, keyed by folded email then
	// project ID. The reconcile moves an entry to the person's current email. It
	// is the ONLY source of project revokes: a pair that was declared and is now
	// dropped gets removed, while a role merely observed on an in-scope project is
	// left alone. Nil on a create, which has no prior declarations and therefore no
	// project revokes.
	PriorProjects map[string]map[string]string

	// Known maps folded email to the user ID recorded in provider private state.
	// A declared email whose lookup finds nobody is only treated as a departure
	// when it has an entry here and every check in departedPerson passes. It also
	// tells whose project roles a prior email held after that email changed. Nil or
	// empty on a create, which has no prior private state, so a create always
	// fails closed.
	Known map[string]string
}

// reconcileCloudAccess makes cloudID's collaborator list match desired.
func reconcileCloudAccess(
	ctx context.Context,
	client *Client,
	cloudID string,
	desired map[string]cloudAccessDesiredMember,
	opts cloudAccessReconcileOptions,
) (cloudAccessReconcileResult, diag.Diagnostics) {
	var diags diag.Diagnostics
	var result cloudAccessReconcileResult
	result.Resolved = map[string]string{}

	caller, err := fetchCloudAccessCallerIdentity(ctx, client)
	if err != nil {
		diags.AddError(
			"Could Not Identify The Calling Identity",
			fmt.Sprintf("This resource must know which identity Terraform is authenticated as before it changes a "+
				"cloud's member list, so that it never revokes your own access to the cloud you are managing. Reading "+
				"/api/v2/userinfo failed: %s\n\nNo changes were made.", extractAPIErrorDetail(err)),
		)
		return result, diags
	}

	remote, err := listCloudAccessMembers(ctx, client, cloudID)
	if err != nil {
		if cloudRolesFeatureDisabled(err) {
			diags.AddError(cloudRolesDisabledSummary, cloudRolesDisabledDetail+"\n\nNo changes were made.")
			return result, diags
		}
		if isOrgConvertedConflict(err) {
			result.OrgConvertedRead = err
			return result, diags
		}
		diags.AddError(
			"Could Not Read The Cloud's Current Members",
			fmt.Sprintf("The current member list of cloud %s could not be read, so this apply cannot tell who needs to "+
				"be added or removed: %s\n\nNo changes were made.", cloudID, extractAPIErrorDetail(err)),
		)
		return result, diags
	}

	// Work out the revoke set BEFORE touching anything, so the auto_add_user
	// preflight below can be skipped entirely when there is nothing to revoke.
	var toRevoke []cloudAccessRemoteMember
	if opts.RevokeUndeclared {
		for _, m := range remote {
			if _, declared := desired[cloudAccessFoldEmail(m.Email)]; declared {
				continue
			}
			if caller.matches(m) {
				tflog.Info(ctx, "Skipping revoke of the calling identity", map[string]interface{}{"cloud_id": cloudID})
				continue
			}
			toRevoke = append(toRevoke, m)
		}
	}

	// The auto_add_user preflight runs on EVERY apply that would revoke, and is
	// never cached from an earlier one: anyscale_cloud in the same configuration
	// can flip the flag, so a check made at create time can be invalidated by a
	// sibling resource before the next apply. It is also not in ModifyPlan, which
	// must stay cheap and side-effect-free.
	if len(toRevoke) > 0 && opts.RefuseWhenAutoAddUserEnabled {
		enabled, err := cloudAutoAddUserEnabled(ctx, client, cloudID)
		if err != nil {
			diags.AddError(
				"Could Not Check This Cloud's auto_add_user Setting",
				fmt.Sprintf("While auto_add_user is enabled, Anyscale refuses to remove a cloud's collaborators, so this "+
					"resource checks the setting before revoking anyone. That check failed for cloud %s: %s\n\nNo changes "+
					"were made. This is deliberately not treated as 'probably fine' - proceeding would attempt %d revoke(s) "+
					"that may all fail partway through.", cloudID, extractAPIErrorDetail(err), len(toRevoke)),
			)
			return result, diags
		}
		if enabled {
			diags.AddError(
				"Cloud Has auto_add_user Enabled",
				fmt.Sprintf("Cloud %s has auto_add_user enabled, and this apply would revoke %d member(s) that the "+
					"configuration does not declare.\n\nThat count is high for a reason worth understanding: enabling "+
					"auto_add_user adds every organization member as a collaborator on this cloud - retroactively, not "+
					"just members added afterwards - and the same setting then refuses every attempt to remove one. So "+
					"this resource would try to revoke your whole organization on every apply, fail on all of them, and "+
					"record one unmanaged grant per person. It cannot converge on such a cloud: this is not a degraded "+
					"mode, it is a permanently broken one, which is why the apply is refused up front rather than "+
					"attempted.\n\nThe remedy is to set auto_add_user = false on the cloud - anyscale_cloud exposes it - "+
					"before managing its members here. Note that doing so does not itself remove the collaborators the "+
					"flag already added; it only stops the additions and unblocks removal, after which this resource "+
					"revokes whoever the configuration does not declare. Review that plan carefully.\n\nNo changes were "+
					"made.", cloudID, len(toRevoke)),
			)
			return result, diags
		}
	}

	// The group-policy preflight runs ONLY when a revoke is pending, same entry
	// point as auto_add_user above: an apply that revokes nobody cannot clobber a
	// group-derived grant, so the check would be irrelevant noise on the common
	// case of a cloud with no pending revokes. Unlike auto_add_user, an
	// inconclusive answer here does NOT abort - see cloudAccessGroupPolicyBinding
	// for why 403 is the expected, common failure on this BETA endpoint rather
	// than a rare one - see docs/decisions/rbac-surface-consolidation for
	// the full rationale.
	if len(toRevoke) > 0 && opts.RefuseWhenGroupPolicyBound {
		switch status, err := cloudAccessGroupPolicyBinding(ctx, client, cloudID); status {
		case cloudAccessGroupPolicyPresent:
			diags.AddError(
				"Cloud Has A Group Policy Binding",
				fmt.Sprintf("Cloud %s has at least one group policy binding, and this apply would revoke %d member(s) "+
					"the configuration does not declare.\n\nA group binding is reconciled into this cloud's ordinary "+
					"member list by a separate, asynchronous system - the same rows this resource reads, with nothing "+
					"marking their origin. Revoking a group-derived member here does not remove the binding, so that "+
					"system may silently re-grant it later, on its own schedule, entirely outside this configuration. "+
					"This resource cannot express or repair the actual authority - the group binding itself - so it "+
					"refuses rather than fight another controller indefinitely.\n\nRemove the group's policy binding on "+
					"this cloud first, then retry.\n\nNo changes were made.", cloudID, len(toRevoke)),
			)
			return result, diags
		case cloudAccessGroupPolicyUndetermined:
			// A converted organization refuses this read with the same 409 as
			// the collaborator reads: not an inconclusive check, the
			// converted-organization outcome. A backend without that refusal
			// never sends it and falls through to the warning as before.
			if isOrgConvertedConflict(err) {
				result.OrgConvertedRead = err
				return result, diags
			}
			diags.AddWarning(
				"Could Not Confirm This Cloud Has No Group Policy Binding",
				fmt.Sprintf("This resource could not determine whether cloud %s carries a group policy binding before "+
					"revoking %d member(s): %s\n\nIf a group binding exists, the asynchronous system that applies it may "+
					"silently re-grant a member this apply revokes, outside Terraform's model entirely. Proceeding "+
					"anyway: this endpoint is BETA and commonly returns 403 for a token that is not an organization "+
					"admin, which on its own is not evidence a binding exists.", cloudID, len(toRevoke),
					extractAPIErrorDetail(err)),
			)
		}
	}

	// GRANTS FIRST, and every declared member is attempted regardless of an
	// earlier failure in this loop - a failed grant records into Ungranted and
	// continues, never aborts. It must not be fatal: erroring after this
	// reconcile has already written real state taints the resource in Core, so
	// the next apply becomes a destroy-then-recreate that revokes every member
	// this apply DID manage to grant. A grant failure suppresses only the
	// DESTRUCTIVE half (project drops and cloud revokes below, and lowering a
	// possible owner in this loop), never the additive half.
	//
	// Written in cloudAccessGrantOrder: new owners first, demotions last. By the
	// first possible demotion every declared owner has been attempted, so
	// whether to hold is decided once, there, and reused.
	departed := map[string]bool{}
	var departedEmails, noRecord []string
	var unproven []cloudAccessUnprovenDeparture
	var heldEmails []string
	declaredAs := map[string]string{} // user ID to the declared email it resolved for
	ownerGranted, departedOwner, grantFailed := false, false, false
	holdDemotions := sync.OnceValue(func() bool {
		return cloudAccessDeclaresOwner(desired) && !ownerGranted &&
			!cloudAccessDeclaredOwnerIsLive(ctx, client, cloudID, desired, result.Resolved)
	})
	for _, folded := range cloudAccessGrantOrder(desired, remote) {
		m := desired[folded]
		identityID, userID, resolveErr := resolveIdentityForEmail(ctx, client, m.Email)
		if resolveErr != nil {
			// A departure is accepted only when the email lookup completed and
			// matched nobody, and departedPerson proves the rest. Every other
			// failure fails closed: the grant is recorded in ungranted_members
			// and every revoke below is skipped, exactly as before.
			if errors.Is(resolveErr, errNoOrgMember) {
				if knownID := opts.Known[folded]; knownID == "" {
					noRecord = append(noRecord, m.Email)
				} else if proved, reason, suggestEmailChange := departedPerson(ctx, client, folded, knownID, remote); proved {
					departed[folded] = true
					departedOwner = departedOwner || m.BaseRole == cloudAccessCloudOwnerRole
					departedEmails = append(departedEmails, m.Email)
					result.Ungranted = append(result.Ungranted, CloudAccessUnmanagedGrantModel{
						Email:     types.StringValue(m.Email),
						ProjectID: types.StringNull(),
						Reason:    types.StringValue("no longer a member of the organization; no grant was attempted"),
					})
					continue
				} else {
					unproven = append(unproven, cloudAccessUnprovenDeparture{
						Email: m.Email, Reason: reason, SuggestEmailChange: suggestEmailChange,
					})
				}
			}
			grantFailed = true
			resolveDiags := cloudAccessResolveFailureDiags(m.Email, resolveErr)
			result.Ungranted = append(result.Ungranted, CloudAccessUnmanagedGrantModel{
				Email:     types.StringValue(m.Email),
				ProjectID: types.StringNull(),
				Reason:    types.StringValue(cloudAccessDiagsReason(resolveDiags)),
			})
			continue
		}
		// An email that changes between two lookups can make two declared addresses
		// resolve to one person. Writing both would let the second undo the first,
		// lowering an owner just granted. Owners are written first, so the owner
		// entry wins; the other is left out of Resolved, so that each user ID maps
		// to one declared address.
		if first, duplicate := declaredAs[userID]; duplicate && userID != "" {
			grantFailed = true
			result.Ungranted = append(result.Ungranted, CloudAccessUnmanagedGrantModel{
				Email:     types.StringValue(m.Email),
				ProjectID: types.StringNull(),
				Reason:    types.StringValue(fmt.Sprintf(cloudAccessSamePersonReason, first)),
			})
			continue
		}
		declaredAs[userID] = m.Email
		result.Resolved[folded] = userID
		// Matched here rather than relying on the order alone: the user ID is known
		// only now, and it still finds an owner whose email changed since the
		// member list was read. A hold is not a failed grant, so it does not set
		// grantFailed: the held owner keeps the cloud owned while revokes run.
		if current, isLive := cloudAccessFindMember(remote, userID, folded); isLive &&
			cloudAccessMayLowerOwner(m, current) && holdDemotions() {
			heldEmails = append(heldEmails, m.Email)
			result.Unmanaged = append(result.Unmanaged, CloudAccessUnmanagedGrantModel{
				Email:     types.StringValue(m.Email),
				ProjectID: types.StringNull(),
				Reason:    types.StringValue(fmt.Sprintf(cloudAccessHeldDemotionReason, m.BaseRole)),
			})
			continue
		}
		grantDiags, convertedErr := grantCloudAccessMember(ctx, client, cloudID, m, identityID, userID)
		if convertedErr != nil {
			result.OrgConverted = convertedErr
			return result, diags
		}
		if grantDiags.HasError() {
			grantFailed = true
			result.Ungranted = append(result.Ungranted, CloudAccessUnmanagedGrantModel{
				Email:     types.StringValue(m.Email),
				ProjectID: types.StringNull(),
				Reason:    types.StringValue(cloudAccessDiagsReason(grantDiags)),
			})
			continue
		}
		ownerGranted = ownerGranted || m.BaseRole == cloudAccessCloudOwnerRole
	}

	// The revoke set was built by email before anyone was resolved. Someone whose
	// email changed in between was just written under their declared address and
	// still appears here under the old one; revoking that entry would remove the
	// same person, possibly the cloud's new owner. The user ID settles it: someone
	// declared is never undeclared.
	toRevoke = cloudAccessDropDeclared(toRevoke, result.Resolved)
	priorProjects := cloudAccessRekeyPriorProjects(opts.PriorProjects, opts.Known, remote, result.Resolved)
	// Until a declared owner is granted, deleting a failed or departed owner's
	// entry can lift every owner guard on the next apply, whether or not one
	// acted in this one.
	noOwnerGranted := cloudAccessDeclaresOwner(desired) && !ownerGranted

	// A grant failure anywhere in this apply (cloud-scope above, or
	// project-scope below) suppresses every destructive action for the rest of
	// this reconcile: a revoke outside an apply that never reached its
	// intended end state could leave the cloud with less access than
	// intended, in the worst case without an owner.
	//
	// The owner rule applies here too. If a departed person was a declared
	// owner and no other declared owner was granted, a revoke that removes an
	// owner - or someone whose roles could not be read, who may be one - could
	// leave the cloud with no owner. Every revoke is skipped in that case.
	ownerGuardSkipped := false
	if departedOwner && !ownerGranted {
		for _, m := range toRevoke {
			if cloudAccessMayBeOwner(m) {
				ownerGuardSkipped = true
				break
			}
		}
	}
	suppressRevokes := grantFailed || ownerGuardSkipped
	priorSkipReason := cloudAccessGrantFailedSkipReason
	if ownerGuardSkipped && !grantFailed {
		priorSkipReason = cloudAccessOwnerGuardSkipReason
	}

	// PROJECT PASS, between the cloud grants and the cloud revokes. Before,
	// because the backend refuses a project grant to someone with no role on the
	// parent cloud. Before the cloud revokes, because those cascade: removing a
	// cloud collaborator recursively revokes their project permissions, so a member
	// being dropped needs no per-project revokes and attempting them would produce
	// 404s this resource would have to report as failures.
	cascaded := make(map[string]bool, len(toRevoke))
	for _, m := range toRevoke {
		cascaded[cloudAccessFoldEmail(m.Email)] = true
	}
	// A departed person gets no project grants, and their project roles are
	// treated as already cascaded from their cloud removal: attempting either
	// would fail and suppress every revoke again.
	present := make(map[string]cloudAccessDesiredMember, len(desired))
	for folded, m := range desired {
		if departed[folded] {
			cascaded[folded] = true
			continue
		}
		present[folded] = m
	}

	projectUnmanaged, projectUngranted, projectDiags := reconcileProjectRoles(
		ctx, client, cloudID, present, priorProjects, cascaded, suppressRevokes, priorSkipReason,
	)
	result.Unmanaged = append(result.Unmanaged, projectUnmanaged...)
	result.Ungranted = append(result.Ungranted, projectUngranted...)
	diags.Append(projectDiags...)
	if diags.HasError() {
		// reconcileProjectRoles records both of its read failures (the cloud-member
		// and project-role reads planning needs) as an unplanned shortfall rather
		// than an error, and a project GRANT failure goes to Ungranted, so it does
		// not return error diagnostics today. Kept as a guard: a future error path
		// there must stop the reconcile rather than continue with state that
		// claims project grants nothing applied.
		return result, diags
	}
	grantFailed = grantFailed || len(projectUngranted) > 0
	suppressRevokes = suppressRevokes || grantFailed

	if suppressRevokes {
		// The destructive half is suppressed, but silence would be worse than the
		// grant problem alone: an operator reading only Ungranted would reasonably
		// conclude the rest of the apply completed, when in fact every undeclared
		// member this apply would otherwise have revoked still has access. Record
		// each one, distinguishably, rather than leaving it unmentioned.
		skipReason := cloudAccessGrantFailedSkipReason
		if ownerGuardSkipped && !grantFailed {
			skipReason = cloudAccessOwnerGuardSkipReason
		}
		for _, m := range toRevoke {
			result.Unmanaged = append(result.Unmanaged, CloudAccessUnmanagedGrantModel{
				Email:     types.StringValue(m.Email),
				ProjectID: types.StringNull(),
				Reason:    types.StringValue(skipReason),
			})
		}
	} else {
		for _, m := range toRevoke {
			if err := revokeCloudAccessMember(ctx, client, cloudID, m.IdentityID); err != nil {
				// A converting refusal aborts like a converted one: while the
				// conversion runs every legacy write answers with it, so recording
				// one member as unmanaged would only be the first of many. The
				// caller reports it with the retry guidance.
				if isOrgConvertedConflict(err) || isOrgConvertingConflict(err) {
					result.OrgConverted = err
					return result, diags
				}
				// Recorded, not fatal. One unrevokable member must not block the whole
				// set forever - see property 2 on this file.
				result.Unmanaged = append(result.Unmanaged, CloudAccessUnmanagedGrantModel{
					Email: types.StringValue(m.Email),
					// Null rather than empty: this is the cloud-level grant, not a grant on
					// some project, and the attribute's documented meaning for null is
					// exactly that.
					ProjectID: types.StringNull(),
					Reason:    types.StringValue(cloudAccessRevokeFailureReason(err)),
				})
				continue
			}
			tflog.Info(ctx, "Revoked undeclared cloud member", map[string]interface{}{"cloud_id": cloudID})
		}
	}

	if len(result.Ungranted) > 0 {
		if grantFailed {
			detail := fmt.Sprintf("%d member(s) of cloud %s could not be granted the role this configuration declares. They "+
				"are recorded in ungranted_members with the reason for each, and they may still hold an earlier role on this "+
				"cloud.\n\nBecause a grant did "+
				"not complete, this apply also skipped every revoke it would otherwise have attempted - see "+
				"unmanaged_grants for who that affects. The apply converged rather than failing: erroring here after "+
				"other members were already successfully granted would leave this resource's state tainted, and the "+
				"next apply would then revoke everyone this one DID manage to grant. The next refresh will show the "+
				"true state, and the next plan will retry what is still missing.", len(result.Ungranted), cloudID)
			if len(noRecord) > 0 {
				beforeDeleting := ""
				if noOwnerGranted {
					beforeDeleting = " Declare another owner before you delete an owner's entry."
				}
				detail += fmt.Sprintf("\n\nTerraform recorded no user ID for these members, so it cannot tell whether they "+
					"left the organization: %s. If they left before you upgraded, delete their entry in member so revokes "+
					"can run.%s If they have a pending invitation, revokes stay skipped until they accept.",
					strings.Join(noRecord, ", "), beforeDeleting)
			}
			var stillMember, checkFailed []string
			for _, u := range unproven {
				entry := fmt.Sprintf("%s (%s)", u.Email, u.Reason)
				if u.SuggestEmailChange {
					stillMember = append(stillMember, entry)
				} else {
					checkFailed = append(checkFailed, entry)
				}
			}
			if len(stillMember) > 0 {
				detail += fmt.Sprintf("\n\nTerraform could not confirm that these members left the organization: %s. "+
					"If their email changed, update it in member. Revokes stay skipped until this is resolved.",
					strings.Join(stillMember, ", "))
			}
			if len(checkFailed) > 0 {
				detail += fmt.Sprintf("\n\nTerraform could not check whether these members left the organization: %s. "+
					"Revokes stay skipped until this is resolved.", strings.Join(checkFailed, ", "))
			}
			diags.AddWarning("Some Members Could Not Be Granted", detail)
		} else {
			ran := "This apply ran its revokes as configured."
			advice := "Delete their entries from member so the next plan shows no changes."
			if noOwnerGranted {
				advice = "First declare another owner who is a member of the organization, then delete the departed entries from member."
			}
			switch {
			case ownerGuardSkipped:
				ran = "Every revoke this apply would have attempted was skipped: no declared owner could be granted " +
					"because each one left the organization, and removing someone who is or may be an owner could " +
					"leave the cloud without an owner."
			case len(heldEmails) > 0:
				ran = "This apply ran its revokes, but some owners kept their role; see the next warning."
			}
			detail := fmt.Sprintf("%d member(s) of cloud %s could not be granted the declared role because they are no "+
				"longer members of the organization: %s. No grant was attempted for them, and they are recorded in "+
				"ungranted_members. %s %s",
				len(result.Ungranted), cloudID, strings.Join(departedEmails, ", "), ran, advice)
			detail += " The apply converged rather than failing: erroring here after other members were already successfully " +
				"granted would leave this resource's state tainted, and the next apply would then revoke everyone this one DID manage to grant."
			diags.AddWarning("Some Members Could Not Be Granted", detail)
		}
	}

	if len(heldEmails) > 0 {
		diags.AddWarning(
			"Some Owners Were Not Lowered",
			fmt.Sprintf("%d member(s) of cloud %s keep their current role instead of the one this configuration declares: "+
				"%s. Each one is an owner, or their role could not be read, and no owner this configuration declares could be "+
				"confirmed as an owner of the cloud. Changing them could have left the cloud without an owner. They are "+
				"recorded in unmanaged_grants.\n\nFix the declared owner listed in ungranted_members, or declare another owner "+
				"who is a member of the organization, then apply again. Do not delete the failed owner's entry first: a "+
				"configuration that declares no owner is applied as written. State shows the declared role until the next "+
				"refresh; the next plan then shows the change again.",
				len(heldEmails), cloudID, strings.Join(heldEmails, ", ")),
		)
	}

	// Held members have their own warning above.
	if notRevoked := len(result.Unmanaged) - len(heldEmails); notRevoked > 0 {
		diags.AddWarning(
			"Some Members Could Not Be Revoked",
			fmt.Sprintf("%d member(s) of cloud %s could not be removed and still have access this configuration says they "+
				"should not have. They are recorded in unmanaged_grants with the reason for each.\n\nThe apply converged "+
				"rather than failing, because one unrevokable member would otherwise block every other change to this "+
				"cloud's members indefinitely. Alert on unmanaged_grants having a non-zero length.", notRevoked, cloudID),
		)
	}

	return result, diags
}

// cloudAccessGrantOrder is the order the declared members are written in:
//
//  1. members declared as owner,
//  2. everyone else,
//  3. members whose write may lower a live owner (cloudAccessMayLowerOwner).
//
// A replacement owner is therefore written before the owner they replace is
// lowered. Within each group the order is by folded email, because Go map order
// is random: when a grant fails partway through, which members were already
// written must be a property of the configuration and the cloud rather than of
// chance.
func cloudAccessGrantOrder(desired map[string]cloudAccessDesiredMember, remote []cloudAccessRemoteMember) []string {
	live := make(map[string]cloudAccessRemoteMember, len(remote))
	for _, m := range remote {
		live[cloudAccessFoldEmail(m.Email)] = m
	}

	var owners, others, demotions []string
	for _, folded := range slices.Sorted(maps.Keys(desired)) {
		current, isLive := live[folded]
		switch {
		case desired[folded].BaseRole == cloudAccessCloudOwnerRole:
			owners = append(owners, folded)
		case isLive && cloudAccessMayLowerOwner(desired[folded], current):
			demotions = append(demotions, folded)
		default:
			others = append(others, folded)
		}
	}
	return slices.Concat(owners, others, demotions)
}

// cloudAccessMayLowerOwner reports whether writing desired over the live member
// current could take ownership away: they are declared with a lower role and are
// an owner now, or their live roles could not be read, so they may be one.
func cloudAccessMayLowerOwner(desired cloudAccessDesiredMember, current cloudAccessRemoteMember) bool {
	return desired.BaseRole != cloudAccessCloudOwnerRole && cloudAccessMayBeOwner(current)
}

// cloudAccessMayBeOwner reports whether a live member is an owner, or has no
// readable role and so may be one.
func cloudAccessMayBeOwner(m cloudAccessRemoteMember) bool {
	return len(m.BaseRoles) == 0 || slices.Contains(m.BaseRoles, cloudAccessCloudOwnerRole)
}

// cloudAccessFindMember finds a person in a member list by user ID, and by
// folded email when no entry carries that ID.
func cloudAccessFindMember(members []cloudAccessRemoteMember, userID, folded string) (cloudAccessRemoteMember, bool) {
	if userID != "" {
		for _, m := range members {
			if m.UserID == userID {
				return m, true
			}
		}
	}
	for _, m := range members {
		if cloudAccessFoldEmail(m.Email) == folded {
			return m, true
		}
	}
	return cloudAccessRemoteMember{}, false
}

// cloudAccessDropDeclared drops from toRevoke everyone whose user ID was
// resolved for a declared member, whatever address the member list has for them.
func cloudAccessDropDeclared(toRevoke []cloudAccessRemoteMember, resolved map[string]string) []cloudAccessRemoteMember {
	declared := make(map[string]bool, len(resolved))
	for _, userID := range resolved {
		declared[userID] = true
	}
	kept := make([]cloudAccessRemoteMember, 0, len(toRevoke))
	for _, m := range toRevoke {
		if m.UserID == "" || !declared[m.UserID] {
			kept = append(kept, m)
		}
	}
	return kept
}

// cloudAccessRekeyPriorProjects moves the project roles state declared for a
// person to the address they have now, by the rule of cloudAccessPriorAddresses.
// Where two addresses are one person their projects are joined, and the current
// address wins a conflict. prior is not modified.
func cloudAccessRekeyPriorProjects(
	prior map[string]map[string]string, known map[string]string, remote []cloudAccessRemoteMember, resolved map[string]string,
) map[string]map[string]string {
	out := make(map[string]map[string]string, len(prior))
	for current, addresses := range cloudAccessPriorAddresses(slices.Collect(maps.Keys(prior)), known, remote, resolved) {
		joined := map[string]string{}
		for _, address := range addresses {
			maps.Copy(joined, prior[address])
		}
		out[current] = joined
	}
	return out
}

// cloudAccessPriorAddresses groups the folded emails of prior entries by the
// address each person has now: the declared address that resolved to them, or
// else the one in the member list.
//
//   - An entry follows its recorded user ID. With none recorded it uses the ID the
//     member list shows for its address, which covers an email that changed after
//     that list was read.
//   - If the address that gives belongs to someone else, the entry is in no group:
//     the new holder's own roles must not be revoked from it. That happens when the
//     person left the cloud and their address was reused, or when the address
//     changed hands after the member list was read. A lookup is newer than the
//     list, so it decides who has an address.
//   - If there is no ID, or nobody to compare it with, the entry stays under its
//     own email.
//
// Each group is sorted, with the current address last so that it wins when the
// entries are joined in order.
func cloudAccessPriorAddresses(
	prior []string, known map[string]string, remote []cloudAccessRemoteMember, resolved map[string]string,
) map[string][]string {
	holder := make(map[string]string, len(remote)+len(resolved)) // address to the user ID it belongs to
	addressByID := make(map[string]string, len(remote)+len(resolved))
	for _, m := range remote {
		if m.UserID != "" {
			holder[cloudAccessFoldEmail(m.Email)] = m.UserID
			addressByID[m.UserID] = cloudAccessFoldEmail(m.Email)
		}
	}
	listed := maps.Clone(holder)
	for folded, userID := range resolved {
		if userID != "" {
			holder[folded] = userID
			addressByID[userID] = folded
		}
	}

	groups := make(map[string][]string, len(prior))
	for _, address := range slices.Sorted(slices.Values(prior)) {
		userID := known[address]
		if userID == "" {
			userID = listed[address]
		}
		current := address
		if now, ok := addressByID[userID]; ok {
			current = now
		}
		if owner := holder[current]; userID != "" && owner != "" && owner != userID {
			continue
		}
		groups[current] = append(groups[current], address)
	}
	for current, addresses := range groups {
		if i := slices.Index(addresses, current); i >= 0 {
			groups[current] = append(slices.Delete(addresses, i, i+1), current)
		}
	}
	return groups
}

// cloudAccessDeclaresOwner reports whether the configuration declares an owner.
// One that declares none is applied as written: the caller can never be
// declared, so a cloud owned only by the Terraform identity looks like this,
// and holding its demotions could never clear.
func cloudAccessDeclaresOwner(desired map[string]cloudAccessDesiredMember) bool {
	for _, m := range desired {
		if m.BaseRole == cloudAccessCloudOwnerRole {
			return true
		}
	}
	return false
}

// cloudAccessDeclaredOwnerIsLive re-reads the member list and reports whether
// any owner the configuration declares is an owner now, although no owner's
// grant succeeded in this apply. The read is fresh because a failed grant can
// roll back a membership it created, so the earlier list can be wrong. A read
// that fails confirms nobody.
//
// Only declared owners count. An undeclared one is on their way out, and
// counting the calling identity would make the outcome depend on whose token
// runs the apply.
func cloudAccessDeclaredOwnerIsLive(
	ctx context.Context, client *Client, cloudID string, desired map[string]cloudAccessDesiredMember, resolved map[string]string,
) bool {
	members, err := listCloudAccessMembers(ctx, client, cloudID)
	if err != nil {
		tflog.Warn(ctx, "Could not re-read the cloud's members to confirm an owner; holding demotions", map[string]interface{}{
			"cloud_id": cloudID, "error": extractAPIErrorDetail(err),
		})
		return false
	}
	for folded, m := range desired {
		if m.BaseRole != cloudAccessCloudOwnerRole {
			continue
		}
		if live, ok := cloudAccessFindMember(members, resolved[folded], folded); ok &&
			slices.Contains(live.BaseRoles, cloudAccessCloudOwnerRole) {
			return true
		}
	}
	return false
}

// grantCloudAccessMember establishes membership and then writes the role.
// A refusal because the organization has converted to role bindings is
// returned as the error, with no diagnostic, so the reconcile can stop
// before any other write.
//
// The bootstrap POST runs UNCONDITIONALLY and first, and both halves of that
// matter. Unconditionally, because a conditional skip is what produces an
// unrepairable resource - a role row with no membership edge, where the
// bootstrap then 409s forever and the revoke 404s forever, and no read can
// detect the state ahead of time. First, because the legacy call is itself a SET
// over permission_level and would clobber the role if it ran second.
//
// THAT PREMISE IS NOW IN DOUBT, and the doubt is recorded here rather than acted
// on. A live check found the roles PUT alone, against a user with no prior cloud
// relationship at all, returns 204 and leaves the user visible in BOTH the roles
// list and the membership search - which would mean the no-membership-edge state
// is unreachable through this endpoint pair, and this two-step bootstrap is
// redundant rather than mandatory.
//
// Not changed yet, for a specific reason: the original hazard was never "the user
// is invisible", it was "the revoke 404s forever and the only exit is terraform
// state rm". Search visibility is strong evidence an edge exists but it is not
// that measurement. What settles it is a DELETE against the identity the search
// returns for such a user - if that succeeds the bootstrap is redundant and
// should come out; if it 404s, membership visibility is a red herring and the
// bootstrap stays exactly as it is. Until then, running one extra call and
// swallowing an expected 409 is the cheap side of the trade.
func grantCloudAccessMember(
	ctx context.Context, client *Client, cloudID string, m cloudAccessDesiredMember, identityID, userID string,
) (diag.Diagnostics, error) {
	var diags diag.Diagnostics

	weCreatedMembership := false
	reqBody, err := MarshalRequestBody(CreateCloudCollaboratorRequest{
		Email:           m.Email,
		PermissionLevel: cloudAccessBridgePermissionLevel,
	})
	if err != nil {
		diags.AddError("Error Marshaling Request", err.Error())
		return diags, nil
	}
	if _, err := cloudAccessDoWriteRetry(
		ctx, client, "POST", fmt.Sprintf("/api/v2/clouds/%s/collaborators/users", cloudID), reqBody,
		http.StatusOK, http.StatusNoContent,
	); err != nil {
		if isOrgConvertedConflict(err) || isOrgConvertingConflict(err) {
			return diags, err
		}
		detail := extractAPIErrorDetail(err)
		if !strings.Contains(detail, cloudAccessAlreadyHasPermissionsSubstring) {
			diags.AddError(
				"Could Not Establish Cloud Membership",
				fmt.Sprintf("Adding %s to cloud %s failed: %s", m.Email, cloudID, detail),
			)
			return diags, nil
		}
		// They were already a member. Nothing was written, so nothing needs rolling
		// back if the role write below fails.
		tflog.Info(ctx, "Member already had cloud membership", map[string]interface{}{"cloud_id": cloudID})
	} else {
		weCreatedMembership = true
	}

	roleErr := setCloudAccessRole(ctx, client, cloudID, userID, m.BaseRole, m.DenyRoles)
	if roleErr == nil {
		return diags, nil
	}
	if (isOrgConvertedConflict(roleErr) || isOrgConvertingConflict(roleErr)) && !weCreatedMembership {
		// Nothing was written; a membership this call created is rolled back
		// below like any other failed role write.
		return diags, roleErr
	}

	{
		detail := extractAPIErrorDetail(roleErr)
		// The role WRITE is gated by the other half of the same two-flag pair
		// cloudRolesFeatureDisabled/cloudRolesDisabledDetail already names for the
		// read side (cloudRolesFeatureDisabled matches on status text alone, so it
		// is agnostic to which flag tripped). Every branch below still names its
		// own consequence (pre-existing access untouched, or rollback outcome) so
		// that information is not lost - only the summary/cause text changes.
		featureGated := cloudRolesFeatureDisabled(roleErr)

		if !weCreatedMembership {
			if featureGated {
				diags.AddError(cloudRolesDisabledSummary, cloudRolesDisabledDetail+fmt.Sprintf(
					"\n\nThey were already a collaborator on cloud %s before this apply, and that pre-existing access was "+
						"NOT modified or removed.", cloudID))
				return diags, nil
			}
			diags.AddError(
				"Could Not Set Cloud Role",
				fmt.Sprintf("Setting %s's role on cloud %s failed: %s\n\nThey were already a collaborator on this cloud "+
					"before this apply, and that pre-existing access was NOT modified or removed.", m.Email, cloudID, detail),
			)
			return diags, nil
		}

		// Membership was created moments ago by this very call and the role write
		// that was supposed to follow it failed. Roll back, rather than leave the
		// bridge permission level in place as access nobody asked for. This runs
		// regardless of featureGated: whether the write-flag is off or the write
		// failed for any other reason, the bootstrap grant this call just made is
		// still unintended access that must not be left behind.
		if _, delErr := cloudAccessDoWriteRetry(
			ctx, client, "DELETE", fmt.Sprintf("/api/v2/clouds/%s/collaborators/%s", cloudID, identityID), nil,
			http.StatusOK, http.StatusNoContent, http.StatusNotFound,
		); delErr != nil {
			if featureGated {
				diags.AddError(cloudRolesDisabledSummary, cloudRolesDisabledDetail+fmt.Sprintf(
					"\n\nThis resource also tried to remove the cloud membership it had just created as a rollback, and "+
						"that failed too: %s\n\nAs a result %s now holds an unintended %q permission level on cloud %s that "+
						"Terraform did not manage to remove. Remove it manually (for example DELETE "+
						"/api/v2/clouds/%s/collaborators/%s, or the equivalent console action) and retry.",
					extractAPIErrorDetail(delErr), m.Email, cloudAccessBridgePermissionLevel, cloudID, cloudID, identityID))
				return diags, nil
			}
			diags.AddError(
				"Could Not Set Cloud Role, And Rollback Also Failed",
				fmt.Sprintf("Setting %s's role on cloud %s failed: %s\n\nThis resource then tried to remove the cloud "+
					"membership it had just created, and that also failed: %s\n\nAs a result %s now holds an unintended %q "+
					"permission level on cloud %s that Terraform did not manage to remove. Remove it manually (for example "+
					"DELETE /api/v2/clouds/%s/collaborators/%s, or the equivalent console action) and retry.",
					m.Email, cloudID, detail, extractAPIErrorDetail(delErr), m.Email,
					cloudAccessBridgePermissionLevel, cloudID, cloudID, identityID),
			)
			return diags, nil
		}

		if featureGated {
			diags.AddError(cloudRolesDisabledSummary, cloudRolesDisabledDetail+
				"\n\nThe cloud membership this resource had just created was rolled back successfully - no unintended "+
				"access was left behind.")
			return diags, nil
		}
		diags.AddError(
			"Could Not Set Cloud Role",
			fmt.Sprintf("Setting %s's role on cloud %s failed: %s\n\nThe cloud membership this resource had just created "+
				"was rolled back successfully - no unintended access was left behind.", m.Email, cloudID, detail),
		)
		return diags, nil
	}
}

// setCloudAccessRole writes a member's role. The call is an authoritative SET
// over the (base_role, deny_roles) pair, never additive, so deny_roles is always
// sent even when empty.
func setCloudAccessRole(ctx context.Context, client *Client, cloudID, userID, baseRole string, denyRoles []string) error {
	if denyRoles == nil {
		denyRoles = []string{}
	}
	reqBody, err := MarshalRequestBody(SetCloudRolesRequest{BaseRole: baseRole, DenyRoles: denyRoles})
	if err != nil {
		return fmt.Errorf("failed to marshal set cloud role request: %w", err)
	}
	_, err = cloudAccessDoWriteRetry(
		ctx, client, "PUT", fmt.Sprintf("/api/v2/clouds/%s/collaborators/users/%s/roles", cloudID, userID), reqBody,
		http.StatusOK, http.StatusNoContent,
	)
	return err
}

// revokeCloudAccessMember removes a collaborator from the cloud. It takes the
// IDENTITY id, not the user id - the two are different ids on the same person
// and this endpoint takes the identity one.
//
// A 404 counts as success: the member is not there, which is the requested end
// state, and treating it as a failure would put a permanent entry in
// unmanaged_grants for access that does not exist.
func revokeCloudAccessMember(ctx context.Context, client *Client, cloudID, identityID string) error {
	_, err := cloudAccessDoWriteRetry(
		ctx, client, "DELETE", fmt.Sprintf("/api/v2/clouds/%s/collaborators/%s", cloudID, identityID), nil,
		http.StatusOK, http.StatusNoContent, http.StatusNotFound,
	)
	return err
}

// cloudAccessDiagsReason extracts one human-readable reason from diagnostics
// returned by an internal helper (grantCloudAccessMember), for recording into
// Ungranted. Uses the first error's summary and detail; a single grant
// attempt is not expected to produce more than one error diagnostic today.
func cloudAccessDiagsReason(diags diag.Diagnostics) string {
	for _, d := range diags {
		if d.Severity() == diag.SeverityError {
			return fmt.Sprintf("%s: %s", d.Summary(), d.Detail())
		}
	}
	return "the grant failed for an unrecorded reason"
}

// cloudAccessResolveFailureDiags is the diagnostic a declared member gets when
// their email cannot be resolved to an organization member.
func cloudAccessResolveFailureDiags(email string, err error) diag.Diagnostics {
	var diags diag.Diagnostics
	diags.AddError(
		"Could Not Resolve Organization Member",
		fmt.Sprintf("No organization member could be resolved for %q: %s\n\nA cloud role can only be granted to "+
			"someone who is already a member of the organization. Add them first - anyscale_iam_organization_user manages "+
			"membership, and anyscale_iam_organization_invitation invites someone who has no account yet.", email, err.Error()),
	)
	return diags
}

// cloudAccessUnprovenDeparture is one declared member whose email lookup found
// nobody but whose departure was not proven.
type cloudAccessUnprovenDeparture struct {
	Email              string
	Reason             string
	SuggestEmailChange bool
}

// departedPerson reports whether every check proves that the person at folded
// email has left the organization. The caller has already seen the email lookup
// complete and match nobody (errNoOrgMember) and confirmed a recorded user ID
// exists for that email. This adds the other checks: neither that ID nor that
// email is in the cloud's current member list, and
// GET /api/v2/organization_collaborators/{user_id} answers 404. Any other
// result - 200, 403, a 5xx, a timeout, or no recorded ID - fails closed. The
// returned reason distinguishes a member still present from a check that could
// not answer.
//
// Not found is proof only because this resource works solely in organizations
// that have not converted to role bindings. A converted organization can hide
// a member from a token in both lookups: the backend's people filter
// (organization_people_scoped in people_scope.py) applies only to converted
// organizations, which refuse this resource's writes and member-list read, so
// the reconcile stops before any revoke. An organization that has not converted
// is never filtered, and lists everyone to a token allowed to list members (and
// answers 403 to one that is not).
//
// Do not reuse this check in a resource that runs in converted organizations.
func departedPerson(
	ctx context.Context, client *Client, folded, userID string, remote []cloudAccessRemoteMember,
) (proved bool, reason string, suggestEmailChange bool) {
	if userID == "" {
		return false, "", false
	}
	for _, m := range remote {
		if m.UserID == userID || cloudAccessFoldEmail(m.Email) == folded {
			return false, "still in the cloud's member list", true
		}
	}
	_, err := DoRequestAndParse[OrganizationCollaboratorSingularResponse](
		ctx, client, "GET", fmt.Sprintf("/api/v2/organization_collaborators/%s", userID), nil, http.StatusOK,
	)
	switch {
	case errors.Is(err, ErrNotFound):
		return true, "", false
	case err != nil:
		return false, fmt.Sprintf("the organization member lookup failed: %s", extractAPIErrorDetail(err)), false
	default:
		return false, "still an organization member", true
	}
}

// cloudAccessRevokeFailureReason turns a failed revoke into the text that lands
// in unmanaged_grants. The three recognized cases are all situations a reader
// cannot act on from the raw API detail alone.
//
// The unrecognized case names BOTH structural blockers rather than returning the
// raw detail alone, because they return the same 409 status and differ only in
// wording - so a reworded message on either side would otherwise leave an
// operator with a bare conflict and no idea which of the two they hit. Naming
// both is honest about the ambiguity; guessing one would not be.
func cloudAccessRevokeFailureReason(err error) string {
	detail := extractAPIErrorDetail(err)
	switch {
	case isOrgConvertedConflict(err):
		return fmt.Sprintf("%s (this organization has converted to role bindings, so Anyscale refuses writes through the deprecated access resources; "+
			"manage access with anyscale_iam_role_grant)", detail)
	case strings.Contains(detail, cloudAccessAutoAddUserSubstring):
		return fmt.Sprintf("%s (this cloud's auto_add_user setting blocks removing collaborators; it must be turned off "+
			"before Terraform can be authoritative over this cloud's members)", detail)
	case strings.Contains(detail, "cannot remove yourself"):
		return fmt.Sprintf("%s (Anyscale does not allow removing your own cloud access; another cloud owner must apply "+
			"this change)", detail)
	case strings.Contains(detail, cloudAccessPolicyAPISubstring):
		return fmt.Sprintf("%s (this organization's cloud permissions are managed outside Terraform via 'anyscale policy "+
			"set'; see https://docs.anyscale.com/reference/cli/policy#policy-cli)", detail)
	default:
		return fmt.Sprintf("%s (two settings are known to block collaborator removal outright and both report a conflict: "+
			"the cloud's auto_add_user setting, and an organization that has directory sync enabled together with at least "+
			"one Policy API role binding. Check both before treating this as a transient failure)", detail)
	}
}

// reconcileProjectRoles is the project-scope pass, run after the cloud grants so
// that every grantee already holds a role on the parent cloud.
//
// The member list is re-read here rather than reused from before the grants,
// because a member added moments ago is not in that earlier snapshot and their
// identity is needed to remove a project role. One extra list request buys
// correctness for exactly the case a stale snapshot gets wrong.
//
// priorGrantsFailed is true when a CLOUD-scope grant already failed earlier in
// this same reconcile. It is threaded through so that a project-scope revoke
// is skipped for the same reason a cloud-scope one is: a grant failure
// anywhere suppresses every destructive action in the apply, not only the
// ones downstream of the specific failure. See reconcileCloudAccess.
//
// A READ failure inside this function - the cloud-member or project-role read that
// planning needs - is not fatal: it is recorded as an unplanned shortfall (see
// cloudAccessUnplannedProjectShortfall), so the apply converges and the next
// plan shows what was not reconciled. The returned diagnostics stay empty for
// those paths.
func reconcileProjectRoles(
	ctx context.Context,
	client *Client,
	cloudID string,
	desired map[string]cloudAccessDesiredMember,
	priorProjects map[string]map[string]string,
	cascaded map[string]bool,
	priorGrantsFailed bool,
	priorSkipReason string,
) (unmanaged []CloudAccessUnmanagedGrantModel, ungranted []CloudAccessUnmanagedGrantModel, diags diag.Diagnostics) {
	inScope := cloudAccessInScopeProjectIDs(desired, priorProjects)
	if len(inScope) == 0 {
		return nil, nil, diags
	}

	members, err := listCloudAccessMembers(ctx, client, cloudID)
	if err != nil {
		// NOT fatal, deliberately - see cloudAccessUnplannedProjectShortfall. A read
		// failure this late (cloud-scope grants above may already have succeeded)
		// erroring here would taint the resource exactly like an unrecovered grant
		// failure would - most likely cause in practice is the reconcile's own
		// context deadline firing while this read was in flight or retrying,
		// which is a timeout, not a decision, and must converge the same way any
		// other mid-reconcile shortfall does.
		reason := "could not re-read the cloud's member list to plan project roles"
		if cloudRolesFeatureDisabled(err) {
			reason = cloudRolesDisabledDetail
		} else {
			reason = fmt.Sprintf("%s: %s", reason, extractAPIErrorDetail(err))
		}
		unmanaged, ungranted := cloudAccessUnplannedProjectShortfall(desired, priorProjects, cascaded, reason)
		return unmanaged, ungranted, diags
	}
	identityByFoldedEmail := make(map[string]cloudAccessRemoteMember, len(members))
	for _, m := range members {
		identityByFoldedEmail[cloudAccessFoldEmail(m.Email)] = m
	}

	current, err := cloudAccessProjectRoles(ctx, client, inScope)
	if err != nil {
		// Same non-fatal treatment, same reason. The comment this replaced argued
		// fatal over "assume nothing is granted", but that was never the choice -
		// cloudAccessUnplannedProjectShortfall assumes NEITHER granted nor absent,
		// it records every declared project role as not-yet-confirmed and lets the
		// next apply re-attempt it, which is harmless for whatever already
		// succeeded.
		reason := fmt.Sprintf("could not read the projects this configuration manages: %s", extractAPIErrorDetail(err))
		unmanaged, ungranted := cloudAccessUnplannedProjectShortfall(desired, priorProjects, cascaded, reason)
		return unmanaged, ungranted, diags
	}

	plan := planProjectRoles(desired, priorProjects, current, identityByFoldedEmail, cascaded)
	return applyProjectRoles(ctx, client, plan, identityByFoldedEmail, priorGrantsFailed, priorSkipReason)
}

// cloudAccessInScopeProjectIDs is the union of the projects the configuration
// names and those state previously named, sorted.
//
// Prior-state projects are in scope even when no longer declared, which is the
// whole mechanism by which a dropped project role becomes observable and therefore
// removable. Config alone would make a drop unobservable.
func cloudAccessInScopeProjectIDs(
	desired map[string]cloudAccessDesiredMember,
	priorProjects map[string]map[string]string,
) []string {
	seen := make(map[string]bool)
	for _, m := range desired {
		for projectID := range m.Projects {
			seen[projectID] = true
		}
	}
	for _, projects := range priorProjects {
		for projectID := range projects {
			seen[projectID] = true
		}
	}
	out := make([]string, 0, len(seen))
	for projectID := range seen {
		out = append(out, projectID)
	}
	sort.Strings(out)
	return out
}

// cloudAccessPriorProjectDeclarations reads what state previously declared, keyed
// by folded email then project ID.
func cloudAccessPriorProjectDeclarations(ctx context.Context, member types.Map) (map[string]map[string]string, diag.Diagnostics) {
	var diags diag.Diagnostics
	if member.IsNull() || member.IsUnknown() {
		return nil, diags
	}
	entries := make(map[string]CloudAccessMemberModel, len(member.Elements()))
	diags.Append(member.ElementsAs(ctx, &entries, false)...)
	if diags.HasError() {
		return nil, diags
	}
	out := make(map[string]map[string]string)
	for email, m := range entries {
		if m.Projects.IsNull() || m.Projects.IsUnknown() || len(m.Projects.Elements()) == 0 {
			continue
		}
		var projects map[string]string
		diags.Append(m.Projects.ElementsAs(ctx, &projects, false)...)
		if diags.HasError() {
			return nil, diags
		}
		out[cloudAccessFoldEmail(email)] = projects
	}
	return out, diags
}
