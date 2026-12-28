package provider

import (
	"context"
	"net/http"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-log/tflog"
)

// An organization manages access through one of two stores at a time: the
// legacy permission system (cloud and project collaborators, organization
// roles) or role bindings. Conversion moves it from the first to the second,
// one way. The API enforces the boundary with a 409 on every write to the
// store the organization is not on, and while a conversion is running it
// answers the legacy writes with a third refusal: retry, do not migrate -
// and once converted it also answers the legacy collaborator reads with the
// same 409 (`refuse_legacy_permission_writes` and `refuse_legacy_permission_reads` in converted_organizations.py). All three refusals are
// classified by the stable part of their detail.

// orgConvertedSubstring is the detail substring of every 409 the legacy
// permission system answers in a converted organization: the writes, and the
// project and cloud collaborator reads. The full detail is
// "This organization uses role bindings. Manage access in Users & IAM, with
// 'anyscale role-binding policy apply', or with the role bindings API. / See
// who has access in Users & IAM, with 'anyscale role-binding policy generate',
// or with the role bindings API." (`LEGACY_PERMISSION_WRITE_REFUSED` and `LEGACY_PERMISSION_READ_REFUSED` in converted_organizations.py). It covers
// the cloud and project collaborator writes and reads, the organization role
// writes and PUT /clouds/{id}/auto_add_user.
const orgConvertedSubstring = "This organization uses role bindings"

// orgNotConvertedSubstring is the detail substring of the 409 every role
// binding write answers in an organization that has not converted. The full
// detail is "Switch this organization to role bindings to change role
// bindings." (ROLE_BINDING_WRITE_REFUSED in the backend's
// converted_organizations.py).
const orgNotConvertedSubstring = "Switch this organization to role bindings"

// orgAccessModeGuide names where the two modes are explained. Diagnostics are
// read in a terminal, so it is spelled out rather than linked.
const orgAccessModeGuide = "See \"Organization access mode\" in the provider's RBAC migration guide (guides/rbac-migration.md#organization-access-mode)."

// isStatusWithSubstring reports whether err is an HTTP response with this
// status whose API detail contains substring.
func isStatusWithSubstring(err error, statusCode int, substring string) bool {
	return isHTTPStatus(err, statusCode) && strings.Contains(extractAPIErrorDetail(err), substring)
}

// isOrgConvertedConflict reports a legacy permission call refused because the
// organization has converted to role bindings: a legacy write, or one of the
// legacy collaborator reads.
func isOrgConvertedConflict(err error) bool {
	return isStatusWithSubstring(err, http.StatusConflict, orgConvertedSubstring)
}

// isOrgNotConvertedConflict reports a role binding write refused because the
// organization still uses legacy access management.
func isOrgNotConvertedConflict(err error) bool {
	return isStatusWithSubstring(err, http.StatusConflict, orgNotConvertedSubstring)
}

// orgConvertingSubstring is the detail substring of the 409 every legacy
// permission write answers while a conversion to role bindings is running -
// or stalled; conversions of large organizations run in the background, and a
// failed one refuses until retried. The full detail is "This organization is
// converting to role bindings. Try again when the conversion finishes, or
// retry it in the migration wizard if it stopped." (converted_organizations.
// py:86-118). Legacy reads still answer normally while the conversion runs,
// because until it commits the legacy rows are still the truth.
const orgConvertingSubstring = "This organization is converting to role bindings"

// isOrgConvertingConflict reports a legacy permission write refused because a
// conversion to role bindings is in progress.
func isOrgConvertingConflict(err error) bool {
	return isStatusWithSubstring(err, http.StatusConflict, orgConvertingSubstring)
}

// orgConvertedDetail explains a legacy write refused in a converted
// organization, after the API's own detail. It names the replacement without
// promising a one-to-one mapping: legacy roles and role binding roles are
// different catalogs.
func orgConvertedDetail(err error) string {
	return extractAPIErrorDetail(err) + "\n\nThis organization has converted to role bindings, so Anyscale refuses writes through the deprecated access resources. " +
		"Manage access with anyscale_iam_role_grant, on a user group (user_group_id) or on a user (user_id). " + orgAccessModeGuide
}

// orgConvertedSummary is the summary of every diagnostic that says the
// organization is converted to role bindings: an error for a refused write, a
// warning where a read reports converted values instead or a destroy removes
// the resource unchanged.
const orgConvertedSummary = "Organization Uses Role Bindings"

// addOrgConvertedError reports a legacy write refused in a converted
// organization. outcome, when set, says what that means for the operation.
func addOrgConvertedError(diags *diag.Diagnostics, err error, outcome string) {
	detail := orgConvertedDetail(err)
	if outcome != "" {
		detail += "\n\n" + outcome
	}
	diags.AddError(orgConvertedSummary, detail)
}

// orgConvertedReadDetail explains a legacy read refused in a converted
// organization, after the API's own detail. It is read-worded and says what
// to do: the readers this resource depends on no longer describe anyone's
// access, so the resource cannot be written - only retired with a removed
// block and replaced.
func orgConvertedReadDetail(err error) string {
	return extractAPIErrorDetail(err) + "\n\nThis organization has converted to role bindings, so Anyscale refuses the " +
		"collaborator reads this resource depends on. Replace the anyscale_cloud_access resource with a `removed` block " +
		"(`destroy = false`), and manage access with anyscale_iam_role_grant. " + orgAccessModeGuide
}

// orgConvertedCreateReadDetail is orgConvertedReadDetail for a create refused
// in a converted organization: there is no state to keep or replace, so the
// block is deleted from the configuration instead.
func orgConvertedCreateReadDetail(err error) string {
	return extractAPIErrorDetail(err) + "\n\nThis organization has converted to role bindings, so Anyscale refuses the " +
		"collaborator reads this resource depends on. Delete the anyscale_cloud_access block from the configuration, " +
		"and manage access with anyscale_iam_role_grant. " + orgAccessModeGuide
}

// orgConvertedCloudAccessImportDetail is orgConvertedReadDetail for a refused
// import: there is nothing in state to replace with a removed block, so it
// says to delete the import and resource blocks instead.
func orgConvertedCloudAccessImportDetail(err error) string {
	return extractAPIErrorDetail(err) + "\n\nThis organization has converted to role bindings, so Anyscale refuses the " +
		"collaborator reads this resource depends on. Delete the import block, if there is one, and the anyscale_cloud_access " +
		"resource block from the configuration, and use anyscale_iam_role_grant. " + orgAccessModeGuide
}

// orgConvertedDeleteReadDetail is the converted-organization read refusal in
// the destroy warning. The destroy has just dropped the resource from state, so
// it says how to manage access rather than naming an exit for a block that is
// already gone.
func orgConvertedDeleteReadDetail(err error) string {
	return extractAPIErrorDetail(err) + "\n\nThis organization has converted to role bindings, so Anyscale refuses the " +
		"collaborator reads this resource depends on. Manage access with anyscale_iam_role_grant. " + orgAccessModeGuide
}

// addOrgConvertedReadError reports a legacy read refused in a converted
// organization. outcome, when set, says what that means for the operation.
func addOrgConvertedReadError(diags *diag.Diagnostics, err error, outcome string) {
	detail := orgConvertedReadDetail(err)
	if outcome != "" {
		detail += "\n\n" + outcome
	}
	diags.AddError(orgConvertedSummary, detail)
}

// addOrgConvertedCreateReadError is addOrgConvertedReadError for a create.
func addOrgConvertedCreateReadError(diags *diag.Diagnostics, err error, outcome string) {
	detail := orgConvertedCreateReadDetail(err)
	if outcome != "" {
		detail += "\n\n" + outcome
	}
	diags.AddError(orgConvertedSummary, detail)
}

// orgConvertedCloudAccessKeptDetail is the warning when a legacy collaborator read is
// refused in a converted organization and the resource already holds a member
// list. It says the list is the last recorded one, not current access: an
// unchanged plan exits 0 even with -detailed-exitcode, so the warning is the
// only place that says the list does not show who has access now.
const orgConvertedCloudAccessKeptDetail = "Anyscale no longer reports this cloud's members here, because the organization uses role bindings. " +
	"Terraform kept the list it last recorded; it does not show who has access now. Any change to this resource fails at " +
	"apply. Replace the block with a `removed` block (`destroy = false`)."

// addOrgConvertedReadKept reports a legacy collaborator read refused in a
// converted organization. With a member list in state, it warns and leaves
// state unchanged; during an import member is null (it is Required and set
// only by an apply), so there is no list to keep and it stays an error.
func addOrgConvertedReadKept(diags *diag.Diagnostics, member types.Map, err error) {
	if member.IsNull() {
		diags.AddError(orgConvertedSummary, orgConvertedCloudAccessImportDetail(err)+"\n\nNothing was imported.")
		return
	}
	diags.AddWarning(orgConvertedSummary, orgConvertedCloudAccessKeptDetail)
}

// orgConvertingSummary is the summary of every diagnostic for a legacy write
// refused while a conversion to role bindings is running.
const orgConvertingSummary = "Organization Is Converting to Role Bindings"

// orgConvertingStoppedAdvice is what to do when the conversion refusing the
// write has stopped rather than still running: waiting never clears it, so it
// is retried in the migration wizard.
const orgConvertingStoppedAdvice = "if it stopped, retry the conversion in the migration wizard"

// orgConvertingDetail explains a legacy write refused while the conversion is
// running: access is not migrated to role bindings yet, and retrying the same
// plan while the conversion runs is refused again. When the conversion
// finishes, the plan has the deprecated access to retire; if the conversion
// stopped, it is retried in the migration wizard.
//
// The API's own detail is deliberately left out: it says "Try again when the
// conversion finishes", which contradicts the do-not-retry guidance here. The
// detail is recorded in the provider log by logOrgConvertingRefusal instead.
func orgConvertingDetail(_ error) string {
	return "A conversion of this organization to role bindings is running, so Anyscale refuses writes through the " +
		"deprecated access resources until it finishes. Do not retry this plan before the conversion finishes. When " +
		"the conversion finishes, plan again and retire the deprecated access it uses; " + orgConvertingStoppedAdvice +
		". Until then, do not change the access this configuration declares - " +
		"nothing needs migrating by hand. " + orgAccessModeGuide
}

// logOrgConvertingRefusal records the API's converting-organization refusal
// detail without showing it in the diagnostic.
func logOrgConvertingRefusal(ctx context.Context, err error) {
	tflog.Info(ctx, "Organization is converting to role bindings; legacy permission write refused",
		map[string]any{"detail": extractAPIErrorDetail(err)})
}

// addOrgConvertingError reports a legacy write refused while the conversion is
// running. outcome, when set, says what that means for the operation.
func addOrgConvertingError(diags *diag.Diagnostics, err error, outcome string) {
	detail := orgConvertingDetail(err)
	if outcome != "" {
		detail += "\n\n" + outcome
	}
	diags.AddError(orgConvertingSummary, detail)
}

// addOrgNotConvertedError reports a role binding write refused because the
// organization still uses legacy access management. outcome, when set, says
// what that means for the operation.
func addOrgNotConvertedError(diags *diag.Diagnostics, err error, outcome string) {
	detail := extractAPIErrorDetail(err) + "\n\nThis organization has not been converted to role bindings, so Anyscale refuses role binding writes " +
		"until an organization admin converts it to role bindings in Users & IAM. Until then, manage access with " +
		"anyscale_cloud_access and anyscale_organization_user_role. " + orgAccessModeGuide
	if outcome != "" {
		detail += "\n\n" + outcome
	}
	diags.AddError("Organization Not Converted to Role Bindings", detail)
}
