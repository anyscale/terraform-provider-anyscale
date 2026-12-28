package provider

import (
	"bytes"
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-log/tflogtest"
)

func appliedSettingWarningDetail(t *testing.T, ctx context.Context, err error) string {
	t.Helper()
	var diags diag.Diagnostics
	addAppliedSettingWarning(ctx, &diags, "cld_warning", "adopted", "auto_add_user", err,
		"the cloud was left untouched, since this provider did not create it")
	if diags.WarningsCount() != 1 {
		t.Fatalf("warnings = %d, want 1: %v", diags.WarningsCount(), diags.Warnings())
	}
	w := diags.Warnings()[0]
	if w.Summary() != "Cloud Setting Not Applied" {
		t.Fatalf("summary = %q, want %q", w.Summary(), "Cloud Setting Not Applied")
	}
	return w.Detail()
}

func TestAppliedSettingWarningConvertingRefusalOmitsAPIText(t *testing.T) {
	var logs bytes.Buffer
	ctx := tflogtest.RootLogger(context.Background(), &logs)
	err := apiStatusError(t, http.StatusConflict, testConvertingDetail)

	detail := appliedSettingWarningDetail(t, ctx, err)
	for _, banned := range []string{"Try again when the conversion finishes", testConvertingDetail, err.Error()} {
		if strings.Contains(detail, banned) {
			t.Errorf("warning detail must not contain API text %q: %s", banned, detail)
		}
	}
	for _, want := range []string{
		"Cloud cld_warning was adopted",
		"applying auto_add_user failed: " + convertingSettingRefusalReason,
		"the cloud was left untouched, since this provider did not create it",
		"Terraform has recorded the configured value in state",
		"the next plan is an update of it",
	} {
		if !strings.Contains(detail, want) {
			t.Errorf("warning detail %q does not contain %q", detail, want)
		}
	}
	if !strings.Contains(logs.String(), testConvertingDetail) {
		t.Errorf("the converting refusal detail was not logged instead: %s", logs.String())
	}
}

func TestAppliedSettingWarningOtherErrorsKeepAPIText(t *testing.T) {
	var logs bytes.Buffer
	ctx := tflogtest.RootLogger(context.Background(), &logs)
	cases := map[string]error{
		"403":                apiStatusError(t, http.StatusForbidden, "Lineage tracking is not enabled for your organization."),
		"non-converting 409": apiStatusError(t, http.StatusConflict, "The setting could not be changed."),
		"converted-org 409":  apiStatusError(t, http.StatusConflict, testConvertedDetail),
	}
	for name, err := range cases {
		detail := appliedSettingWarningDetail(t, ctx, err)
		if !strings.Contains(detail, err.Error()) {
			t.Errorf("%s: warning detail %q does not keep the API text %q", name, detail, err.Error())
		}
		if strings.Contains(detail, convertingSettingRefusalReason) {
			t.Errorf("%s: warning detail %q must not carry the converting wording for another error", name, detail)
		}
	}
	if strings.Contains(logs.String(), "Organization is converting to role bindings") {
		t.Errorf("non-converting errors must not log the converting refusal line: %s", logs.String())
	}
}
