package provider

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
)

// apiStatusError builds the error DoRequestRaw returns for a backend
// AnyscaleHTTPException: {"error": {"detail": ...}}.
func apiStatusError(t *testing.T, status int, detail string) error {
	t.Helper()
	body, err := json.Marshal(map[string]any{"error": map[string]any{"detail": detail}})
	if err != nil {
		t.Fatal(err)
	}
	return &UnexpectedStatusError{StatusCode: status, Body: string(body)}
}

// The details below are the backend's own refusal strings; each
// classifier must match exactly one of them.
const (
	testConvertedDetail    = "This organization uses role bindings. Manage access in Users & IAM, with 'anyscale role-binding policy apply', or with the role bindings API."
	testNotConvertedDetail = "Switch this organization to role bindings to change role bindings."
	testDuplicateDetail    = "The principal already holds this role on this resource."
	testArchivedDetail     = "This role is archived and cannot be newly assigned."
	// The two admin-group role-binding 409s, verbatim, plus two other
	// admin-group refusals that are NOT role-binding writes and must not
	// classify as them (admin-group refusals elsewhere in the backend:
	// converted_organizations.py, role_bindings_service.py and
	// iam_migration_service.py). The two real texts also start with
	// "The organization admin group", but classification matches the exact
	// substrings, not the shared prefix, so the other two stay outside.
	testAdminGroupRemovalDetail    = "The organization admin group's role bindings cannot be removed."
	testAdminGroupRolesDetail      = "The organization admin group holds only the roles the platform binds it to."
	testAdminGroupMemberKeepDetail = "The organization admin group must keep at least one member."
	testAdminGroupRenameDetail     = "The organization admin group protects your organization against lockout and cannot be renamed."
	testConcurrentDetail           = "A role binding was revoked concurrently. Retry the request."
	testAutoAddUserDetail          = "Users cannot be removed from clouds which have auto add users enabled."
	testConvertingDetail           = "This organization is converting to role bindings. Try again when the conversion finishes, or retry it in the migration wizard if it stopped."
)

func TestOrgAccessModeClassifiers(t *testing.T) {
	classifiers := map[string]func(error) bool{
		"converted":     isOrgConvertedConflict,
		"not_converted": isOrgNotConvertedConflict,
		"converting":    isOrgConvertingConflict,
		"duplicate": func(err error) bool {
			return isStatusWithSubstring(err, http.StatusConflict, roleBindingDuplicateSubstring)
		},
		"archived_role": func(err error) bool {
			return isStatusWithSubstring(err, http.StatusConflict, roleBindingArchivedRoleSubstring)
		},
		"admin_group_removal": isRoleBindingAdminGroupRemovalRefusal,
		"admin_group_extra_role": func(err error) bool {
			return isStatusWithSubstring(err, http.StatusConflict, roleBindingAdminGroupExtraRoleSubstring)
		},
	}
	cases := []struct {
		name   string
		status int
		detail string
		want   string // the one classifier that must match; "" for none
	}{
		{"converted", http.StatusConflict, testConvertedDetail, "converted"},
		{"not converted", http.StatusConflict, testNotConvertedDetail, "not_converted"},
		{"duplicate", http.StatusConflict, testDuplicateDetail, "duplicate"},
		{"archived role", http.StatusConflict, testArchivedDetail, "archived_role"},
		{"admin group removal", http.StatusConflict, testAdminGroupRemovalDetail, "admin_group_removal"},
		{"admin group extra role", http.StatusConflict, testAdminGroupRolesDetail, "admin_group_extra_role"},
		{"admin group member guard", http.StatusConflict, testAdminGroupMemberKeepDetail, ""},
		{"admin group rename refusal", http.StatusConflict, testAdminGroupRenameDetail, ""},
		{"concurrent revoke", http.StatusConflict, testConcurrentDetail, ""},
		{"auto add user", http.StatusConflict, testAutoAddUserDetail, ""},
		// The status must match as well as the text.
		{"converted text on a 403", http.StatusForbidden, testConvertedDetail, ""},
		{"duplicate text on a 400", http.StatusBadRequest, testDuplicateDetail, ""},
		// A conversion in flight refuses the legacy writes until it commits; the
		// converted and converting details must never cross-match.
		{"converting", http.StatusConflict, testConvertingDetail, "converting"},
		{"converting text on a 500", http.StatusInternalServerError, testConvertingDetail, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := apiStatusError(t, tc.status, tc.detail)
			for name, classify := range classifiers {
				if got, want := classify(err), name == tc.want; got != want {
					t.Errorf("%s classifier = %v, want %v", name, got, want)
				}
			}
		})
	}
}

func TestOrgAccessModeClassifiersIgnoreNonStatusErrors(t *testing.T) {
	err := fmt.Errorf("transport: %s", testConvertedDetail)
	if isOrgConvertedConflict(err) {
		t.Error("a non-HTTP error carrying the converted text must not classify as converted")
	}
}

func TestOrgConvertingDetailSaysDoNotRetryNotMigration(t *testing.T) {
	detail := orgConvertingDetail(apiStatusError(t, http.StatusConflict, testConvertingDetail))
	want := "A conversion of this organization to role bindings is running, so Anyscale refuses writes through the " +
		"deprecated access resources until it finishes. Do not retry this plan before the conversion finishes. When " +
		"the conversion finishes, plan again and retire the deprecated access it uses; if it stopped, retry the " +
		"conversion in the migration wizard. Until then, do not change the access this configuration declares - " +
		"nothing needs migrating by hand. " + orgAccessModeGuide
	if detail != want {
		t.Errorf("detail =\n%q\nwant\n%q", detail, want)
	}
	for _, phrase := range []string{"Do not retry this plan", "When the conversion finishes, plan again and retire", "migration wizard", "#organization-access-mode"} {
		if !strings.Contains(detail, phrase) {
			t.Errorf("detail %q does not contain %q", detail, phrase)
		}
	}
	// The API's own detail says "Try again when the conversion finishes",
	// which contradicts the no-retry guidance, so it must not be shown.
	for _, banned := range []string{"Try again when the conversion finishes", testConvertingDetail} {
		if strings.Contains(detail, banned) {
			t.Errorf("converting guidance %q must not contain %q", detail, banned)
		}
	}
	// The one thing the converting guidance must not do is route to the
	// converted-org replacement surface: the conversion has not happened yet.
	for _, banned := range []string{"anyscale_iam_role_grant"} {
		if strings.Contains(detail, banned) {
			t.Errorf("converting guidance %q must not migrate to the replacement surface yet: contains %q", detail, banned)
		}
	}
}

func TestOrgConvertedReadDetailRoutesToRemovedBlock(t *testing.T) {
	detail := orgConvertedReadDetail(apiStatusError(t, http.StatusConflict, testConvertedDetail))
	for _, want := range []string{"`removed` block", "`destroy = false`", "anyscale_iam_role_grant", "#organization-access-mode"} {
		if !strings.Contains(detail, want) {
			t.Errorf("read detail %q does not contain %q", detail, want)
		}
	}
	if strings.Contains(detail, "terraform state rm") {
		t.Errorf("read detail %q must not tell the reader to run terraform state rm", detail)
	}
	if strings.Contains(detail, "refuses writes through the deprecated access resources") {
		t.Errorf("read detail %q must not reuse the write wording", detail)
	}
}

func TestOrgConvertedCreateReadDetailSaysDeleteTheBlock(t *testing.T) {
	detail := orgConvertedCreateReadDetail(apiStatusError(t, http.StatusConflict, testConvertedDetail))
	for _, want := range []string{"Delete the anyscale_cloud_access block", "anyscale_iam_role_grant", "#organization-access-mode"} {
		if !strings.Contains(detail, want) {
			t.Errorf("create read detail %q does not contain %q", detail, want)
		}
	}
	if strings.Contains(detail, "terraform state rm") || strings.Contains(detail, "`removed` block") {
		t.Errorf("create read detail %q must not suggest state removal or a removed block", detail)
	}
}

func TestOrgConvertedImportDetailSaysDeleteImportAndResourceBlocks(t *testing.T) {
	detail := orgConvertedCloudAccessImportDetail(apiStatusError(t, http.StatusConflict, testConvertedDetail))
	for _, want := range []string{
		"Delete the import block, if there is one, and the anyscale_cloud_access resource block from the configuration",
		"use anyscale_iam_role_grant",
		"#organization-access-mode",
	} {
		if !strings.Contains(detail, want) {
			t.Errorf("import detail %q does not contain %q", detail, want)
		}
	}
	if strings.Contains(detail, "terraform state rm") || strings.Contains(detail, "`removed` block") {
		t.Errorf("import detail %q must not suggest state removal or a removed block", detail)
	}
}

func TestOrgConvertedDeleteReadDetailDoesNotSuggestRemovedBlock(t *testing.T) {
	detail := orgConvertedDeleteReadDetail(apiStatusError(t, http.StatusConflict, testConvertedDetail))
	for _, want := range []string{"anyscale_iam_role_grant", "#organization-access-mode"} {
		if !strings.Contains(detail, want) {
			t.Errorf("delete read detail %q does not contain %q", detail, want)
		}
	}
	if strings.Contains(detail, "`removed` block") || strings.Contains(detail, "Replace the anyscale_cloud_access resource") {
		t.Errorf("delete read detail %q must not tell the reader to replace a resource the destroy just removed", detail)
	}
}

func TestOrgConvertedReadKeptDetailSaysListIsNotCurrent(t *testing.T) {
	for _, want := range []string{
		"Anyscale no longer reports this cloud's members here, because the organization uses role bindings.",
		"Terraform kept the list it last recorded; it does not show who has access now.",
		"Any change to this resource fails at apply.",
		"Replace the block with a `removed` block (`destroy = false`).",
	} {
		if !strings.Contains(orgConvertedCloudAccessKeptDetail, want) {
			t.Errorf("warning detail %q does not contain %q", orgConvertedCloudAccessKeptDetail, want)
		}
	}
}

func TestOrgConvertedDetailNamesReplacement(t *testing.T) {
	detail := orgConvertedDetail(apiStatusError(t, http.StatusConflict, testConvertedDetail))
	for _, want := range []string{testConvertedDetail, "anyscale_iam_role_grant", "user_group_id", "user_id", "#organization-access-mode"} {
		if !strings.Contains(detail, want) {
			t.Errorf("detail %q does not contain %q", detail, want)
		}
	}
}
