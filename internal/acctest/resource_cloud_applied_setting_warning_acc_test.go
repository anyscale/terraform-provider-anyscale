package acctest

import (
	"net/http"
	"regexp"
	"strings"
	"testing"
)

// "Cloud Setting Not Applied" is the exit-(b) warning when a cloud-level
// setting could not be applied but the create still succeeds. On an adopted
// cloud or a create whose rollback DELETE failed, a converting-organization
// 409 must not show the API's "Try again when the conversion finishes"
// sentence beside our own advice; every other error keeps its API text.
// Warnings are not surfaced by resource.Test's reattach path, so these run
// through the terraform CLI against mock servers.

// cloudSettingWarningDetail returns the detail of the single "Cloud Setting
// Not Applied" warning in lines.
func cloudSettingWarningDetail(t *testing.T, lines []tfApplyJSONLine) string {
	t.Helper()
	var details []string
	for _, l := range lines {
		if l.Type == "diagnostic" && l.Diagnostic.Severity == "warning" &&
			l.Diagnostic.Summary == "Cloud Setting Not Applied" {
			details = append(details, l.Diagnostic.Detail)
		}
	}
	if len(details) != 1 {
		t.Fatalf("Cloud Setting Not Applied warnings = %d, want 1; diagnostics: %v",
			len(details), cliDiagnostics(lines, ""))
	}
	return details[0]
}

var (
	warnConvertingAPIForbidden = regexp.MustCompile(`Try\s+again\s+when\s+the\s+conversion\s+finishes`)
	warnRawStatusForbidden     = regexp.MustCompile(`unexpected\s+status\s+409`)
	warnConvertingReason       = regexp.MustCompile(`Anyscale\s+refuses\s+the\s+write\s+while\s+the\s+organization\s+is\s+converting\s+to\s+role\s+bindings`)
	// The shared ending promises a refused update; the converting refusal gets
	// its own ending and must not carry it.
	warnSharedUpdateEnding = regexp.MustCompile(`the\s+next\s+plan\s+is\s+an\s+update\s+of\s+it`)
	warnConvertingStopped  = regexp.MustCompile(`if\s+it\s+stopped,\s+retry\s+the\s+conversion\s+in\s+the\s+migration\s+wizard`)
	warnConvertingEnding   = regexp.MustCompile(`Wait\s+for\s+the\s+conversion\s+to\s+finish;\s+if\s+it\s+stopped,\s+retry\s+the\s+conversion\s+in\s+the\s+migration\s+wizard\.\s+When\s+it\s+finishes,\s+plan\s+again\.`)
	warnConvertedFix       = regexp.MustCompile(`If\s+the\s+plan\s+still\s+shows\s+auto_add_user,\s+use\s+the\s+converted-organization\s+fix\.\s+Set\s+auto_add_user\s+=\s+false\s+or\s+remove\s+it\s+from\s+the\s+configuration,\s+then\s+apply\s+again\.`)
)

// Adopting a cloud while the organization converts and auto_add_user is
// refused: the warning keeps our advice but drops the API's try-again
// sentence and the raw status text.
func TestAccCloudResource_AdoptedSettingConvertingRefusalWarningOmitsAPIText(t *testing.T) {
	t.Parallel()
	SkipIfNotAcceptanceTest(t)
	server, mock := newCloudSettingsGateServer(t)
	mock.setAdoptList(true)
	mock.setAutoStatus(http.StatusConflict, convOrgConvertingDetail)

	run := cliDevWorkspace(t, convOrgCloudConfig(server.URL, true))
	lines, out, err := run("apply", "-auto-approve", "-json")
	if err != nil {
		t.Fatalf("apply must succeed with a warning: %v\n%s", err, out)
	}
	detail := cloudSettingWarningDetail(t, lines)
	for _, banned := range []*regexp.Regexp{warnConvertingAPIForbidden, warnRawStatusForbidden, warnSharedUpdateEnding} {
		if banned.MatchString(detail) {
			t.Errorf("warning detail must not match %s: %s", banned, detail)
		}
	}
	for _, want := range []*regexp.Regexp{
		regexp.MustCompile(`was\s+adopted`),
		regexp.MustCompile(`applying\s+auto_add_user\s+failed`),
		warnConvertingReason,
		regexp.MustCompile(`the\s+cloud\s+was\s+left\s+untouched,\s+since\s+this\s+provider\s+did\s+not\s+create\s+it`),
		regexp.MustCompile(`Terraform\s+has\s+recorded\s+the\s+configured\s+value\s+in\s+state,\s+so\s+until\s+the\s+next\s+refresh\s+the\s+state\s+may\s+misreport\s+auto_add_user\.`),
		warnConvertingStopped,
		warnConvertingEnding,
		warnConvertedFix,
	} {
		if !want.MatchString(detail) {
			t.Errorf("warning detail %q is missing %s", detail, want)
		}
	}
	if got := mock.requestCount("PUT /api/v2/clouds/" + mock.cloudID + "/auto_add_user"); got != 1 {
		t.Errorf("auto_add_user PUTs = %d, want 1", got)
	}
	if deletes, _ := mock.snapshot(); deletes != 0 {
		t.Errorf("cloud DELETEs during the adoption = %d, want 0: an adopted cloud is never deleted", deletes)
	}
}

// A create refused on auto_add_user while the organization converts, whose
// rollback DELETE also fails, finishes as a warning; that warning drops the
// API's try-again sentence and raw status text like the adoption path does.
func TestAccCloudResource_CreateRollbackFailedConvertingRefusalWarningOmitsAPIText(t *testing.T) {
	t.Parallel()
	SkipIfNotAcceptanceTest(t)
	server, mock := newCloudSettingsGateServer(t)
	mock.setAutoStatus(http.StatusConflict, convOrgConvertingDetail)
	mock.setDeleteStatus(http.StatusBadRequest)

	run := cliDevWorkspace(t, convOrgCloudConfig(server.URL, true))
	lines, out, err := run("apply", "-auto-approve", "-json")
	if err != nil {
		t.Fatalf("apply must succeed with a warning: %v\n%s", err, out)
	}
	detail := cloudSettingWarningDetail(t, lines)
	for _, banned := range []*regexp.Regexp{warnConvertingAPIForbidden, warnRawStatusForbidden, warnSharedUpdateEnding} {
		if banned.MatchString(detail) {
			t.Errorf("warning detail must not match %s: %s", banned, detail)
		}
	}
	for _, want := range []*regexp.Regexp{
		regexp.MustCompile(`was\s+created`),
		regexp.MustCompile(`applying\s+auto_add_user\s+failed`),
		warnConvertingReason,
		regexp.MustCompile(`rolling\s+the\s+create\s+back\s+by\s+deleting\s+the\s+cloud\s+also\s+failed`),
		regexp.MustCompile(`Terraform\s+has\s+recorded\s+the\s+configured\s+value\s+in\s+state,\s+so\s+until\s+the\s+next\s+refresh\s+the\s+state\s+may\s+misreport\s+auto_add_user\.`),
		warnConvertingStopped,
		warnConvertingEnding,
		warnConvertedFix,
	} {
		if !want.MatchString(detail) {
			t.Errorf("warning detail %q is missing %s", detail, want)
		}
	}
	if deletes, _ := mock.snapshot(); deletes != 1 {
		t.Errorf("cloud DELETE attempts during the create = %d, want 1 (the failed rollback)", deletes)
	}
}

// Control: a 409 on the same auto_add_user write that is NOT the converting
// refusal keeps its API text in the warning.
func TestAccCloudResource_NonConvertingSettingRefusalWarningKeepsAPIText(t *testing.T) {
	t.Parallel()
	SkipIfNotAcceptanceTest(t)
	server, mock := newCloudSettingsGateServer(t)
	mock.setAdoptList(true)
	mock.setAutoStatus(http.StatusConflict, cloudAccessConvertedDetail)

	run := cliDevWorkspace(t, convOrgCloudConfig(server.URL, true))
	lines, out, err := run("apply", "-auto-approve", "-json")
	if err != nil {
		t.Fatalf("apply must succeed with a warning: %v\n%s", err, out)
	}
	detail := cloudSettingWarningDetail(t, lines)
	for _, want := range []*regexp.Regexp{
		regexp.MustCompile(`This\s+organization\s+uses\s+role\s+bindings`),
		warnRawStatusForbidden,
		// The confirmation of what was refused, not the converting wording.
		regexp.MustCompile(`applying\s+auto_add_user\s+failed`),
		// Every other error keeps the shared refused-update ending.
		warnSharedUpdateEnding,
		regexp.MustCompile(`that\s+update\s+fails\s+with\s+the\s+same\s+error`),
	} {
		if !want.MatchString(detail) {
			t.Errorf("warning detail %q is missing %s", detail, want)
		}
	}
	for _, banned := range []*regexp.Regexp{warnConvertingReason, warnConvertingStopped, warnConvertingEnding, warnConvertedFix} {
		if banned.MatchString(detail) {
			t.Errorf("warning detail %q must not carry the converting wording matching %s", detail, banned)
		}
	}
	if got := strings.Count(detail, "This organization uses role bindings"); got != 1 {
		t.Errorf("warning detail %q names the API detail %d times, want 1", detail, got)
	}
}
