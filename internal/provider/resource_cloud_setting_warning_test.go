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

func appliedSettingWarningDetail(t *testing.T, ctx context.Context, setting string, err error) string {
	t.Helper()
	var diags diag.Diagnostics
	addAppliedSettingWarning(ctx, &diags, "cld_warning", "adopted", setting, err,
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

	detail := appliedSettingWarningDetail(t, ctx, "auto_add_user", err)
	for _, banned := range []string{
		"Try again when the conversion finishes",
		testConvertingDetail,
		err.Error(),
		"the next plan is an update of it",
		"that update fails with the same error",
	} {
		if strings.Contains(detail, banned) {
			t.Errorf("warning detail must not contain %q: %s", banned, detail)
		}
	}
	for _, want := range []string{
		"Cloud cld_warning was adopted",
		"applying auto_add_user failed: " + convertingSettingRefusalReason,
		"the cloud was left untouched, since this provider did not create it",
		"Terraform has recorded the configured value in state, so until the next refresh the state may misreport auto_add_user.",
		"Wait for the conversion to finish; " + orgConvertingStoppedAdvice + ". When it finishes, plan again.",
		"If the plan still shows auto_add_user, use the converted-organization fix. " + convertedAutoAddUserAdvice,
	} {
		if !strings.Contains(detail, want) {
			t.Errorf("warning detail %q does not contain %q", detail, want)
		}
	}
	if !strings.Contains(logs.String(), testConvertingDetail) {
		t.Errorf("the converting refusal detail was not logged instead: %s", logs.String())
	}
}

func TestAppliedSettingWarningConvertingRefusalOtherSettingDoesNotNameAutoAddUser(t *testing.T) {
	var logs bytes.Buffer
	ctx := tflogtest.RootLogger(context.Background(), &logs)
	err := apiStatusError(t, http.StatusConflict, testConvertingDetail)

	detail := appliedSettingWarningDetail(t, ctx, "lineage_tracking_enabled", err)
	if strings.Contains(detail, "auto_add_user") {
		t.Errorf("warning detail for lineage_tracking_enabled must not name auto_add_user: %s", detail)
	}
	for _, banned := range []string{"Try again when the conversion finishes", testConvertingDetail, "the next plan is an update of it"} {
		if strings.Contains(detail, banned) {
			t.Errorf("warning detail must not contain %q: %s", banned, detail)
		}
	}
	for _, want := range []string{
		"applying lineage_tracking_enabled failed: " + convertingSettingRefusalReason,
		"Terraform has recorded the configured value in state, so until the next refresh the state may misreport lineage_tracking_enabled.",
		"Wait for the conversion to finish; " + orgConvertingStoppedAdvice + ". When it finishes, plan again.",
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
		detail := appliedSettingWarningDetail(t, ctx, "auto_add_user", err)
		if !strings.Contains(detail, err.Error()) {
			t.Errorf("%s: warning detail %q does not keep the API text %q", name, detail, err.Error())
		}
		for _, want := range []string{
			"Terraform has recorded the configured value in state, so until the next refresh the state misreports auto_add_user,",
			"the next plan is an update of it; that update fails with the same error until the setting, or access to it, is fixed.",
		} {
			if !strings.Contains(detail, want) {
				t.Errorf("%s: warning detail %q does not keep the shared ending %q", name, detail, want)
			}
		}
		for _, banned := range []string{convertingSettingRefusalReason, "Wait for the conversion to finish", orgConvertingStoppedAdvice, convertedAutoAddUserAdvice} {
			if strings.Contains(detail, banned) {
				t.Errorf("%s: warning detail %q must not contain %q for another error", name, detail, banned)
			}
		}
	}
	if strings.Contains(logs.String(), "Organization is converting to role bindings") {
		t.Errorf("non-converting errors must not log the converting refusal line: %s", logs.String())
	}
}
