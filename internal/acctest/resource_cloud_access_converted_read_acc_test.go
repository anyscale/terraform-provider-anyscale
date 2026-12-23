package acctest

import (
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"testing"
)

// anyscale_cloud_access in an organization converted to role bindings: a
// refresh warns and keeps the last recorded members instead of failing every
// plan. These tests drive the real terraform CLI because resource.Test's
// reattach path does not surface warning-level diagnostics.

const cloudAccessConvertedKeptWarning = "Anyscale no longer reports this cloud's members here, because the organization uses role bindings. " +
	"Terraform kept the list it last recorded; it does not show who has access now. Any change to this resource fails at " +
	"apply. Replace the block with a `removed` block (`destroy = false`)."

func caNormalize(s string) string { return strings.Join(strings.Fields(s), " ") }

// caConvertedWorkspace opens a CLI workspace against the converted-org mock and
// returns a runner plus a function to replace the configuration while keeping
// the provider block.
func caConvertedWorkspace(t *testing.T, m *cloudAccessConvertedMock, hcl string) (func(args ...string) ([]tfApplyJSONLine, string, error), func(string)) {
	t.Helper()
	providerBlock := fmt.Sprintf("provider \"anyscale\" {\n  api_url = %q\n  token   = \"converted-org-fake-token\"\n}\n", m.server.URL)
	run, rewrite := cliDevWorkspaceEditable(t, providerBlock+hcl)
	return run, func(next string) { rewrite(providerBlock + next) }
}

// caExpectKeptWarning requires a warning whose detail is exactly the
// converted-org kept-list wording, modulo whitespace folding.
func caExpectKeptWarning(t *testing.T, lines []tfApplyJSONLine) {
	t.Helper()
	want := caNormalize(cloudAccessConvertedKeptWarning)
	var saw []string
	for _, l := range lines {
		if l.Type != "diagnostic" || l.Diagnostic.Severity != "warning" || l.Diagnostic.Summary != "Organization Uses Role Bindings" {
			continue
		}
		got := caNormalize(l.Diagnostic.Detail)
		if got == want {
			return
		}
		saw = append(saw, got)
	}
	if len(saw) == 0 {
		t.Errorf("no Organization Uses Role Bindings warning; diagnostics: %v", cliDiagnostics(lines, ""))
		return
	}
	t.Errorf("kept-list warning detail:\n  got: %s\n want: %s", saw[0], want)
}

// caExpectWarningContaining requires at least one warning with the summary and
// every one of want anywhere in its detail.
func caExpectWarningContaining(t *testing.T, lines []tfApplyJSONLine, summary string, want ...string) {
	t.Helper()
	for _, l := range lines {
		if l.Type != "diagnostic" || l.Diagnostic.Severity != "warning" || l.Diagnostic.Summary != summary {
			continue
		}
		detail := caNormalize(l.Diagnostic.Detail)
		ok := true
		for _, w := range want {
			if !strings.Contains(detail, caNormalize(w)) {
				ok = false
				break
			}
		}
		if ok {
			return
		}
	}
	t.Errorf("no warning %q containing %q; diagnostics: %v", summary, want, cliDiagnostics(lines, ""))
}

// caExpectError requires an error with this summary whose detail contains every
// one of want.
func caExpectError(t *testing.T, lines []tfApplyJSONLine, summary string, want ...string) {
	t.Helper()
	for _, l := range lines {
		if l.Type != "diagnostic" || l.Diagnostic.Severity != "error" || l.Diagnostic.Summary != summary {
			continue
		}
		detail := caNormalize(l.Diagnostic.Detail)
		for _, w := range want {
			if !strings.Contains(detail, caNormalize(w)) {
				t.Errorf("error %q detail lacks %q: %s", summary, w, l.Diagnostic.Detail)
			}
		}
		return
	}
	t.Errorf("no error %q; diagnostics: %v", summary, cliDiagnostics(lines, ""))
}

// caPlannedChanges returns planned_change lines as "addr:action".
func caPlannedChanges(lines []tfApplyJSONLine) []string {
	var out []string
	for _, l := range lines {
		if l.Type == "planned_change" {
			out = append(out, l.Change.Resource.Addr+":"+l.Change.Action)
		}
	}
	return out
}

// TestAccCloudAccessResource_ConvertedOrgRefreshWarnsAndKeepsState: in a
// converted organization an unchanged plan is empty and exits 0, with the
// warning naming the list as last recorded rather than current access; a
// changed plan still plans an update for the existing resource.
func TestAccCloudAccessResource_ConvertedOrgRefreshWarnsAndKeepsState(t *testing.T) {
	t.Parallel()
	SkipIfNotAcceptanceTest(t)

	m := newCloudAccessConvertedMock(t)
	run, setConfig := caConvertedWorkspace(t, m, cloudAccessConvertedHCL(false, "alice@example.com", "bob@example.com", "carol@example.com"))
	pmRunOK(t, run, "apply", "-auto-approve", "-json")
	m.takeWrites()
	m.setConverted(true)

	lines := pmRunOK(t, run, "plan", "-detailed-exitcode", "-json")
	caExpectKeptWarning(t, lines)
	if changes := pmChangeLines(lines); len(changes) != 0 {
		t.Errorf("unchanged plan against a converted organization reported %v, want no changes", changes)
	}
	if writes := m.takeWrites(); len(writes) != 0 {
		t.Errorf("plan in a converted org must not write, got %v", writes)
	}

	setConfig(cloudAccessConvertedHCL(true, "alice@example.com", "bob@example.com"))
	lines = pmRunOK(t, run, "plan", "-json")
	caExpectKeptWarning(t, lines)
	if got := caPlannedChanges(lines); len(got) != 1 || got[0] != "anyscale_cloud_access.test:update" {
		t.Errorf("changed plan = %v, want [anyscale_cloud_access.test:update]", got)
	}
	if writes := m.takeWrites(); len(writes) != 0 {
		t.Errorf("changed plan in a converted org must not write, got %v", writes)
	}
}

// TestAccCloudAccessResource_ConvertedOrgChangedApplyRefusedKeepsPriorState: an
// apply of a changed declaration fails with the converted-org error, writes
// nothing, and keeps the state recorded before conversion.
func TestAccCloudAccessResource_ConvertedOrgChangedApplyRefusedKeepsPriorState(t *testing.T) {
	t.Parallel()
	SkipIfNotAcceptanceTest(t)

	m := newCloudAccessConvertedMock(t)
	original := cloudAccessConvertedHCL(false, "alice@example.com", "bob@example.com", "carol@example.com")
	run, setConfig := caConvertedWorkspace(t, m, original)
	pmRunOK(t, run, "apply", "-auto-approve", "-json")
	m.takeWrites()
	m.setConverted(true)

	setConfig(cloudAccessConvertedHCL(true, "alice@example.com", "bob@example.com"))
	lines, out, err := run("apply", "-auto-approve", "-json")
	if err == nil {
		t.Fatalf("apply of a change in a converted org must fail:\n%s", out)
	}
	caExpectKeptWarning(t, lines)
	caExpectError(t, lines, "Organization Uses Role Bindings",
		"Replace the anyscale_cloud_access resource with a `removed` block (`destroy = false`)",
		"No changes were made.")
	if writes := m.takeWrites(); len(writes) != 0 {
		t.Errorf("refused apply in a converted org must write nothing, got %v", writes)
	}
	if got := len(m.memberEmails()); got != 3 {
		t.Errorf("refused apply changed the backend: %d members remain, want 3", got)
	}

	setConfig(original)
	lines = pmRunOK(t, run, "plan", "-json")
	caExpectKeptWarning(t, lines)
	if changes := pmChangeLines(lines); len(changes) != 0 {
		t.Errorf("plan after refused apply reported %v, want no changes: state must keep the old members", changes)
	}
}

// TestAccCloudAccessResource_ConvertedOrgImportRefused: import stays an error
// because there is no recorded list to keep, and its wording says to delete
// the import and resource blocks (nothing is in state to replace).
func TestAccCloudAccessResource_ConvertedOrgImportRefused(t *testing.T) {
	t.Parallel()
	SkipIfNotAcceptanceTest(t)

	m := newCloudAccessConvertedMock(t)
	m.setConverted(true)
	config := "import {\n  to = anyscale_cloud_access.test\n  id = \"" + cloudAccessConvertedCloud + "\"\n}\n" +
		cloudAccessConvertedHCL(false, "alice@example.com", "bob@example.com", "carol@example.com")
	run, _ := caConvertedWorkspace(t, m, config)

	lines, out, err := run("plan", "-json")
	if err == nil {
		t.Fatalf("import into a converted organization must fail:\n%s", out)
	}
	caExpectError(t, lines, "Organization Uses Role Bindings",
		"Nothing was imported.",
		"Delete the import block, if there is one, and the anyscale_cloud_access resource block from the configuration",
		"use anyscale_iam_role_grant")
	for _, l := range lines {
		if l.Type == "diagnostic" && l.Diagnostic.Severity == "error" && l.Diagnostic.Summary == "Organization Uses Role Bindings" &&
			regexp.MustCompile("`removed`\\s+block").MatchString(l.Diagnostic.Detail) {
			t.Errorf("refused import must not suggest a removed block, since nothing is in state: %s", l.Diagnostic.Detail)
		}
	}
	if writes := m.takeWrites(); len(writes) != 0 {
		t.Errorf("import in a converted org must not write, got %v", writes)
	}
	if _, listed, _ := run("state", "list"); strings.Contains(listed, "anyscale_cloud_access.test") {
		t.Errorf("a refused import must leave nothing in state:\n%s", listed)
	}
}

// TestAccCloudAccessResource_ConvertedOrgProjectReadWarnsAndBlockDeleteDrops:
// a project-role read refused partway through a refresh warns and keeps the
// whole prior state; deleting the block in a converted organization warns and
// drops the resource with no write and no revoke.
func TestAccCloudAccessResource_ConvertedOrgProjectReadWarnsAndBlockDeleteDrops(t *testing.T) {
	t.Parallel()
	SkipIfNotAcceptanceTest(t)

	m := newCloudAccessConvertedMock(t)
	run, setConfig := caConvertedWorkspace(t, m, cloudAccessConvertedHCL(false, "alice@example.com", "carol@example.com"))
	pmRunOK(t, run, "apply", "-auto-approve", "-json")
	m.takeWrites()
	m.setRefuseProjectReads(true)

	lines := pmRunOK(t, run, "plan", "-json")
	caExpectKeptWarning(t, lines)
	if changes := pmChangeLines(lines); len(changes) != 0 {
		t.Errorf("refresh with a refused project-role read reported %v, want no changes", changes)
	}
	if writes := m.takeWrites(); len(writes) != 0 {
		t.Errorf("refused project-role read must not write, got %v", writes)
	}

	m.setConverted(true)
	setConfig("")
	lines = pmRunOK(t, run, "apply", "-auto-approve", "-json")
	caExpectKeptWarning(t, lines)
	caExpectWarningContaining(t, lines, "Organization Uses Role Bindings",
		"member list could not be read and nothing was revoked",
		"The resource was removed from Terraform state.")
	if writes := m.takeWrites(); len(writes) != 0 {
		t.Errorf("block delete in a converted org must not write, got %v", writes)
	}
	if _, listed, _ := run("state", "list"); strings.Contains(listed, "anyscale_cloud_access.test") {
		t.Errorf("resource still in state after block delete in a converted org:\n%s", listed)
	}
	if got := len(m.memberEmails()); got != 2 {
		t.Errorf("block delete in a converted org must revoke nobody: %d members remain, want 2", got)
	}
}

// TestAccCloudAccessResource_ConvertedOrgUnrelatedResourceStillApplies: the
// warning keeps the plan working, so an unrelated resource in the same
// configuration still creates and updates while anyscale_cloud_access stays put.
func TestAccCloudAccessResource_ConvertedOrgUnrelatedResourceStillApplies(t *testing.T) {
	t.Parallel()
	SkipIfNotAcceptanceTest(t)

	m := newCloudAccessConvertedMock(t)
	base := cloudAccessConvertedHCL(false, "alice@example.com", "bob@example.com")
	run, setConfig := caConvertedWorkspace(t, m, base)
	pmRunOK(t, run, "apply", "-auto-approve", "-json")
	m.takeWrites()
	m.setConverted(true)

	withUnrelated := func(input string) string {
		return base + fmt.Sprintf("resource \"terraform_data\" \"unrelated\" {\n  input = %q\n}\n", input)
	}
	setConfig(withUnrelated("first"))
	lines := pmRunOK(t, run, "apply", "-auto-approve", "-json")
	caExpectKeptWarning(t, lines)
	if writes := m.takeWrites(); len(writes) != 0 {
		t.Errorf("apply updating an unrelated resource must make no legacy write, got %v", writes)
	}
	if _, listed, err := run("state", "list"); err != nil {
		t.Fatalf("terraform state list: %v\n%s", err, listed)
	} else if !strings.Contains(listed, "terraform_data.unrelated") || !strings.Contains(listed, "anyscale_cloud_access.test") {
		t.Errorf("state after apply should hold both resources:\n%s", listed)
	}

	setConfig(withUnrelated("second"))
	lines = pmRunOK(t, run, "apply", "-auto-approve", "-json")
	caExpectKeptWarning(t, lines)
	if writes := m.takeWrites(); len(writes) != 0 {
		t.Errorf("update of an unrelated resource must make no legacy write, got %v", writes)
	}
	values := pmStateValues(t, run, "terraform_data.unrelated")
	if got := values["input"]; got != "second" {
		t.Errorf("terraform_data.unrelated input = %v, want \"second\"", got)
	}
	if got := len(m.memberEmails()); got != 2 {
		t.Errorf("unrelated apply changed cloud members: %d remain, want 2", got)
	}
}

// TestAccCloudAccessResource_ConvertedOrgOtherReadFailuresStayErrors: only the
// recognized converted-organization refusal warns. A 500 or a 409 with other
// wording stays an error, with state kept.
func TestAccCloudAccessResource_ConvertedOrgOtherReadFailuresStayErrors(t *testing.T) {
	t.Parallel()
	SkipIfNotAcceptanceTest(t)

	m := newCloudAccessConvertedMock(t)
	run, _ := caConvertedWorkspace(t, m, cloudAccessConvertedHCL(false, "alice@example.com", "carol@example.com"))
	pmRunOK(t, run, "apply", "-auto-approve", "-json")
	m.takeWrites()

	checkFailsThenKeepsState := func(t *testing.T, wantSummary string) {
		t.Helper()
		lines, out, err := run("plan", "-json")
		if err == nil {
			t.Fatalf("plan must fail:\n%s", out)
		}
		caExpectError(t, lines, wantSummary)
		for _, l := range lines {
			if l.Type == "diagnostic" && l.Diagnostic.Severity == "warning" &&
				l.Diagnostic.Summary == "Organization Uses Role Bindings" &&
				caNormalize(l.Diagnostic.Detail) == caNormalize(cloudAccessConvertedKeptWarning) {
				t.Errorf("a non-converted org failure must not emit the kept-list warning: %s", l.Diagnostic.Detail)
			}
		}
		if writes := m.takeWrites(); len(writes) != 0 {
			t.Errorf("failed refresh must not write, got %v", writes)
		}
	}

	m.setMemberReadFailure(http.StatusInternalServerError, "member search exploded")
	checkFailsThenKeepsState(t, "Could Not Read Cloud Access")
	m.setMemberReadFailure(http.StatusConflict, "Some other conflict")
	checkFailsThenKeepsState(t, "Could Not Read Cloud Access")
	m.setMemberReadFailure(0, "")

	m.setProjectReadFailure(http.StatusInternalServerError, "project read exploded")
	checkFailsThenKeepsState(t, "Could Not Read Project Roles")
	m.setProjectReadFailure(http.StatusConflict, "Some other conflict")
	checkFailsThenKeepsState(t, "Could Not Read Project Roles")
	m.setProjectReadFailure(0, "")

	lines := pmRunOK(t, run, "plan", "-json")
	if changes := pmChangeLines(lines); len(changes) != 0 {
		t.Errorf("plan after clearing the failures reported %v, want no changes", changes)
	}
	for _, l := range lines {
		if l.Type == "diagnostic" && l.Diagnostic.Severity == "warning" &&
			l.Diagnostic.Summary == "Organization Uses Role Bindings" {
			t.Errorf("an unconverted organization must not emit the converted-org warning: %s", l.Diagnostic.Detail)
		}
	}
}
