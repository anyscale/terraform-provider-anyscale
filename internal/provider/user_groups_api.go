package provider

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"unicode"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"golang.org/x/text/cases"
)

// userGroupsBetaBanner opens the MarkdownDescription of every user group
// resource and data source. The policy it links to is written once, in the
// RBAC guide, rather than repeated per attribute.
const userGroupsBetaBanner = "~> **Beta.** User groups are a Beta feature. Beta resources may change incompatibly; every breaking change is listed in the changelog. See the [RBAC guide](../guides/rbac.md#user-groups-beta).\n\n"

const userGroupsBasePath = "/api/v2/user_groups"

// userGroupSourceSCIM marks a group synced from an identity provider
// directory. The backend owns its name and membership: PATCH, the member
// routes and DELETE all reject it with 409 (DELETE previously deleted a
// synced group silently), so the provider refuses
// to manage such a group at all rather than relying on the backend to stop it.
const (
	userGroupSourceUser = "user"
	userGroupSourceSCIM = "scim"
)

// userGroupNotFoundDetail is the prefix of the backend's 404 detail for a
// missing group ("User group with id '...' not found..."). The member routes
// also answer 404 when a user_id is not an org member ("User IDs not
// found: ..."), so a bare 404 does not mean the group is gone. Only this
// detail does.
const userGroupNotFoundDetail = "User group with id"

// userGroupResult is the UserGroup model returned by the user_groups routes.
// organization_permissions is populated only by GET /{id}; the list, create
// and rename responses leave it null.
type userGroupResult struct {
	ID                      string                         `json:"id"`
	Name                    string                         `json:"name"`
	OrgID                   string                         `json:"org_id"`
	CreatedAt               string                         `json:"created_at"`
	UpdatedAt               string                         `json:"updated_at"`
	DeletedAt               *string                        `json:"deleted_at"`
	Source                  *string                        `json:"source"`
	OrganizationPermissions *userGroupOrganizationPermsAPI `json:"organization_permissions"`
}

type userGroupOrganizationPermsAPI struct {
	BaseRole        *string  `json:"base_role"`
	AdditionalRoles []string `json:"additional_roles"`
}

type userGroupResponse struct {
	Result userGroupResult `json:"result"`
}

type userGroupListResponse struct {
	Results  []userGroupResult `json:"results"`
	Metadata struct {
		NextPagingToken *string `json:"next_paging_token"`
	} `json:"metadata"`
}

type userGroupMemberAPI struct {
	UserID    string `json:"user_id"`
	UserEmail string `json:"user_email"`
	UserName  string `json:"user_name"`
}

type userGroupWithMembersAPI struct {
	GroupID   string               `json:"group_id"`
	GroupName string               `json:"group_name"`
	Members   []userGroupMemberAPI `json:"members"`
}

type userGroupMembershipsResponse struct {
	Result struct {
		Groups []userGroupWithMembersAPI `json:"groups"`
	} `json:"result"`
}

type userGroupNameRequest struct {
	Name string `json:"name"`
}

type userGroupMembersRequest struct {
	UserIDs []string `json:"user_ids"`
}

// isUserGroupSCIM reports whether the group is directory-synced. The backend
// reports "scim" for a group holding either identity-provider ID
// (resolve_user_group_source). A null source is a built-in group no one
// created, such as All Users; an older backend also reports null for a group
// with no recorded creator. Neither is directory-synced.
func isUserGroupSCIM(g *userGroupResult) bool {
	return g.Source != nil && *g.Source == userGroupSourceSCIM
}

// userGroupSCIMDetail is the error detail for an attempt to manage a
// directory-synced group.
func userGroupSCIMDetail(groupID string) string {
	return fmt.Sprintf("User group %q is synced from your identity provider, which owns its name and membership. "+
		"Directory-synced groups cannot be managed by Terraform; read them with the anyscale_iam_user_group data source instead.", groupID)
}

// isUserGroupNotFound reports whether err is a 404 whose detail says the
// group itself does not exist, as opposed to any other 404 (an unknown member
// user ID, or a route the API does not serve).
func isUserGroupNotFound(err error) bool {
	if !errors.Is(err, ErrNotFound) {
		return false
	}
	return strings.HasPrefix(extractAPIErrorDetail(err), userGroupNotFoundDetail)
}

func userGroupPath(groupID string) string {
	return userGroupsBasePath + "/" + url.PathEscape(groupID)
}

// getUserGroup fetches one group. A missing group is returned as an error
// for which isUserGroupNotFound is true.
func getUserGroup(ctx context.Context, client *Client, groupID string) (*userGroupResult, error) {
	resp, err := DoRequestAndParse[userGroupResponse](ctx, client, "GET", userGroupPath(groupID), nil, http.StatusOK)
	if err != nil {
		return nil, err
	}
	return &resp.Result, nil
}

// classifyUserGroupWriteNotFound decides what a 404 on a user-group WRITE
// means, by reading the group back. The group write routes answer "User group
// with id '...' not found." both when the group is deleted and when it
// merely reaches resources the caller does not manage IAM on: the write
// path's _get_user_group_record_or_404(group_id, access) (backend
// user_groups_service.py) refuses those callers with the same detail,
// while the GET path still shows every group. Treating that refusal as
// "gone" would drop state while the group lives, so the write handler must
// either confirm the read agrees (gone) or report it.
//
// Returns gone=true when the read-back also 404s with the group detail: the
// group really is deleted. Returns gone=false and a nil readBackErr when the
// group reads back fine - the write was a permission-led refusal, and the
// caller reports it with addUserGroupUnmanageableError. Any other read-back
// failure returns gone=false with readBackErr set; the caller reports that
// and keeps state.
func classifyUserGroupWriteNotFound(ctx context.Context, client *Client, groupID string) (gone bool, readBackErr error) {
	_, err := getUserGroup(ctx, client, groupID)
	switch {
	case err == nil:
		return false, nil
	case isUserGroupNotFound(err):
		return true, nil
	default:
		return false, err
	}
}

// addUserGroupUnmanageableError reports a user-group write refused with a
// not-found detail while the group itself still reads fine: the caller can
// see the group but cannot change it. writeErr is the refused write's own
// error, whose detail is included for the record.
func addUserGroupUnmanageableError(diags *diag.Diagnostics, groupID string, writeErr error) {
	diags.AddError("Cannot Manage User Group", fmt.Sprintf(
		"The API rejected a change to user group %s as not found, but the group still exists and this token can read it - "+
			"this token does not manage IAM on every resource the group's role bindings reach, and such writes are refused as not found. "+
			"State is unchanged and the group was not modified. The refused write said: %s\n\n"+
			"Manage the group with a token that holds IAM management on its scope (an organization admin token), or outside Terraform.",
		groupID, extractAPIErrorDetail(writeErr)))
}

// listUserGroups returns every live group in the token's organization.
//
// The backend pages by offset over created_at desc, so a group created
// between two page requests shifts later rows forward and one can appear on
// two pages. Results are de-duplicated by ID.
func listUserGroups(ctx context.Context, client *Client) ([]userGroupResult, error) {
	groups, err := PaginatedRequest(
		ctx, client, userGroupsBasePath+"/", url.Values{"count": []string{"50"}},
		func(body []byte) ([]userGroupResult, *string, error) {
			var listResp userGroupListResponse
			if err := json.Unmarshal(body, &listResp); err != nil {
				return nil, nil, fmt.Errorf("error parsing response: %w", err)
			}
			return listResp.Results, listResp.Metadata.NextPagingToken, nil
		},
	)
	if err != nil {
		return nil, err
	}

	seen := make(map[string]struct{}, len(groups))
	unique := make([]userGroupResult, 0, len(groups))
	for _, g := range groups {
		if _, ok := seen[g.ID]; ok {
			continue
		}
		seen[g.ID] = struct{}{}
		unique = append(unique, g)
	}
	return unique, nil
}

// normalizeUserGroupName mirrors the uniqueness normalization the backend
// applies to group names: runs of whitespace collapse
// to single spaces, and case folds away - "All Users", "all  users" and
// "ALL USERS" are one name as far as uniqueness goes. Groups this identity
// cannot list count too, so "Anyscale support" is never free.
func normalizeUserGroupName(name string) string {
	return cases.Fold().String(strings.Join(strings.Fields(name), " "))
}

// ambiguousUserGroupNameError reports that more than one live group holds
// exactly the requested name. A directory (SCIM) group keeps the name its
// identity provider sends even when a platform, built-in or other directory
// group already holds it, so a name no longer identifies one group.
type ambiguousUserGroupNameError struct {
	name    string
	matches []userGroupResult
}

func (e *ambiguousUserGroupNameError) Error() string {
	parts := make([]string, 0, len(e.matches))
	for _, g := range e.matches {
		source := "unknown"
		if g.Source != nil {
			source = *g.Source
		}
		parts = append(parts, fmt.Sprintf("%s (source: %s)", g.ID, source))
	}
	return fmt.Sprintf("%d user groups are named %q: %s. Select the group by its `id` instead of its name.",
		len(e.matches), e.name, strings.Join(parts, ", "))
}

// findUserGroupByName returns the live group with exactly this name, or nil
// when none has it. More than one exact match is an
// *ambiguousUserGroupNameError rather than a guess: resolving to the wrong
// group would hand the caller the wrong principal. The data sources' name
// argument is matched exactly, which is also the safe lookup: the backend
// lets pre-existing look-alike groups (names that differ only by case or
// spacing) coexist, so a normalized match could be the wrong group.
func findUserGroupByName(ctx context.Context, client *Client, name string) (*userGroupResult, error) {
	groups, err := listUserGroups(ctx, client)
	if err != nil {
		return nil, err
	}
	var matches []userGroupResult
	for _, g := range groups {
		if g.Name == name {
			matches = append(matches, g)
		}
	}
	switch len(matches) {
	case 0:
		return nil, nil
	case 1:
		return &matches[0], nil
	default:
		// The list is newest-first; sort so the message is stable.
		sort.Slice(matches, func(i, j int) bool { return matches[i].ID < matches[j].ID })
		return nil, &ambiguousUserGroupNameError{name: name, matches: matches}
	}
}

// findUserGroupByNormalizedName looks the group up the way the backend
// adjudicates name collisions: names are unique ignoring case and spacing,
// so a differently spelled create collides with it. An exact-name hit wins
// over a merely normalized one, so an import hint names the right group
// when look-alike names coexist. No match means the collision is with a
// group this identity cannot list - nil, not an error.
func findUserGroupByNormalizedName(ctx context.Context, client *Client, name string) (*userGroupResult, error) {
	groups, err := listUserGroups(ctx, client)
	if err != nil {
		return nil, err
	}
	want := normalizeUserGroupName(name)
	var normalized *userGroupResult
	for i := range groups {
		if groups[i].Name == name {
			return &groups[i], nil
		}
		if normalized == nil && normalizeUserGroupName(groups[i].Name) == want {
			normalized = &groups[i]
		}
	}
	return normalized, nil
}

func createUserGroup(ctx context.Context, client *Client, name string) (*userGroupResult, error) {
	body, err := MarshalRequestBody(userGroupNameRequest{Name: name})
	if err != nil {
		return nil, err
	}
	resp, err := DoRequestAndParse[userGroupResponse](ctx, client, "POST", userGroupsBasePath+"/", body, http.StatusCreated, http.StatusOK)
	if err != nil {
		return nil, err
	}
	return &resp.Result, nil
}

func renameUserGroup(ctx context.Context, client *Client, groupID, name string) (*userGroupResult, error) {
	body, err := MarshalRequestBody(userGroupNameRequest{Name: name})
	if err != nil {
		return nil, err
	}
	resp, err := DoRequestAndParse[userGroupResponse](ctx, client, "PATCH", userGroupPath(groupID), body, http.StatusOK)
	if err != nil {
		return nil, err
	}
	return &resp.Result, nil
}

func deleteUserGroup(ctx context.Context, client *Client, groupID string) error {
	_, err := DoRequestRaw(ctx, client, "DELETE", userGroupPath(groupID), nil, http.StatusNoContent, http.StatusOK)
	return err
}

// addUserGroupMembers and removeUserGroupMembers are idempotent server-side:
// only the delta against current membership is written, so re-sending after
// a partial failure is safe. Both reject an empty user_ids list, so callers
// skip the request when there is nothing to change.
func addUserGroupMembers(ctx context.Context, client *Client, groupID string, userIDs []string) error {
	return writeUserGroupMembers(ctx, client, "POST", groupID, userIDs)
}

func removeUserGroupMembers(ctx context.Context, client *Client, groupID string, userIDs []string) error {
	return writeUserGroupMembers(ctx, client, "DELETE", groupID, userIDs)
}

func writeUserGroupMembers(ctx context.Context, client *Client, method, groupID string, userIDs []string) error {
	if len(userIDs) == 0 {
		return nil
	}
	body, err := MarshalRequestBody(userGroupMembersRequest{UserIDs: userIDs})
	if err != nil {
		return err
	}
	_, err = DoRequestRaw(ctx, client, method, userGroupPath(groupID)+"/members", body, http.StatusNoContent, http.StatusOK)
	return err
}

// getUserGroupMembers returns the group's members from the org-wide
// memberships listing, which is the only route that returns members. The
// listing joins members against active org users, so a member who has left
// the organization is not returned. found is false when the group is absent
// from the listing.
func getUserGroupMembers(ctx context.Context, client *Client, groupID string) (members []userGroupMemberAPI, found bool, err error) {
	resp, err := DoRequestAndParse[userGroupMembershipsResponse](ctx, client, "GET", userGroupsBasePath+"/memberships/list", nil, http.StatusOK)
	if err != nil {
		return nil, false, err
	}
	for _, g := range resp.Result.Groups {
		if g.GroupID == groupID {
			return g.Members, true, nil
		}
	}
	return nil, false, nil
}

// removeAllUserGroupMembers empties a group. The group resource calls it
// before deleting the group and the members resource calls it on destroy.
// Deleting a group retires the role bindings it holds, so the access the group
// grants ends with the delete.
//
// A member who leaves the organization between the listing and the removal
// makes the backend reject the whole request with 404 "User IDs not found".
// The listing excludes departed users, so one re-list and retry settles it;
// the retry is bounded to that single attempt.
func removeAllUserGroupMembers(ctx context.Context, client *Client, groupID string) error {
	for attempt := 0; ; attempt++ {
		members, _, err := getUserGroupMembers(ctx, client, groupID)
		if err != nil {
			return fmt.Errorf("list members of user group %s: %w", groupID, err)
		}
		ids := make([]string, 0, len(members))
		for _, m := range members {
			ids = append(ids, m.UserID)
		}
		sort.Strings(ids)

		err = removeUserGroupMembers(ctx, client, groupID, ids)
		if err == nil {
			return nil
		}
		if attempt == 0 && errors.Is(err, ErrNotFound) && !isUserGroupNotFound(err) {
			continue
		}
		return err
	}
}

// resolveOrgUserIDsByEmail maps each email to the org member's user_id
// (usr_...), the ID the member routes take. One org-wide listing serves every
// email, rather than one lookup per member. Emails are matched
// case-insensitively; the result is keyed by the email as given.
//
// The listing asks for every account type, so a service account resolves like
// a user. An email that matches more than one record (a user and a service
// account sharing the address) is reported rather than resolved to either.
//
// Every email that cannot be resolved is reported together, so one apply
// names all of them.
func resolveOrgUserIDsByEmail(ctx context.Context, client *Client, emails []string) (map[string]string, error) {
	collaborators, err := listAllOrganizationCollaborators(ctx, client, url.Values{
		orgCollaboratorTypeParam: []string{orgCollaboratorTypeAllAccounts},
	})
	if err != nil {
		return nil, fmt.Errorf("list organization members: %w", err)
	}
	byFolded := make(map[string][]OrganizationCollaboratorResult, len(collaborators))
	for _, c := range collaborators {
		key := strings.ToLower(c.Email)
		duplicate := false
		for _, existing := range byFolded[key] {
			if existing.ID == c.ID {
				duplicate = true
				break
			}
		}
		if !duplicate {
			byFolded[key] = append(byFolded[key], c)
		}
	}

	resolved := make(map[string]string, len(emails))
	var missing, noUserID, ambiguous []string
	for _, email := range emails {
		records := byFolded[strings.ToLower(email)]
		switch {
		case len(records) == 0:
			missing = append(missing, email)
		case len(records) > 1:
			ambiguous = append(ambiguous, ambiguousOrgCollaboratorEmailError(email, records).Error())
		case records[0].UserID == nil || *records[0].UserID == "":
			noUserID = append(noUserID, email)
		default:
			resolved[email] = *records[0].UserID
		}
	}

	var problems []string
	if len(missing) > 0 {
		sort.Strings(missing)
		problems = append(problems, fmt.Sprintf(
			"not members of the organization: %s. Invite them first, for example with anyscale_iam_organization_invitation, and add them once they have accepted",
			strings.Join(missing, ", ")))
	}
	if len(noUserID) > 0 {
		sort.Strings(noUserID)
		problems = append(problems, fmt.Sprintf(
			"organization members with no user ID, which cannot belong to a user group: %s", strings.Join(noUserID, ", ")))
	}
	if len(ambiguous) > 0 {
		sort.Strings(ambiguous)
		problems = append(problems, ambiguous...)
	}
	if len(problems) > 0 {
		return nil, errors.New(strings.Join(problems, "; "))
	}
	return resolved, nil
}

// isPythonStripSpace reports whether the backend's str.strip() removes r. Go's
// unicode.IsSpace misses U+001C..U+001F, which Python treats as whitespace.
func isPythonStripSpace(r rune) bool {
	return unicode.IsSpace(r) || (r >= 0x1c && r <= 0x1f)
}

// trimUserGroupName mirrors the backend's name normalization (str.strip()).
func trimUserGroupName(name string) string {
	return strings.TrimFunc(name, isPythonStripSpace)
}
