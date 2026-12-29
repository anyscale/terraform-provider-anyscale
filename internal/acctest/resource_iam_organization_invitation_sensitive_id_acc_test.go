package acctest

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"
)

// `id` on anyscale_iam_organization_invitation is Sensitive. These run
// through the terraform CLI because resource.Test cannot see rendered plan or
// `terraform show` output. They cover the plan/show rendering, the root output
// requirement, and that import and moved state from the old type name still
// plan no resource changes with the new schema.

const sensitiveInvitationEmail = "sensitive-id@example.com"

var (
	sensitiveValuePattern = regexp.MustCompile(`\bid\s+=\s+\(sensitive value\)`)
	ansiEscapePattern     = regexp.MustCompile(`\x1b\[[0-9;]*m`)
)

// stripANSI removes the CLI's color escape codes so assertions match the
// rendered text.
func stripANSI(s string) string {
	return ansiEscapePattern.ReplaceAllString(s, "")
}

func sensitiveInvitationConfig(apiURL, email string, sensitiveOutput bool) string {
	output := ""
	if sensitiveOutput {
		output = `
output "invitation_id" {
  value     = anyscale_iam_organization_invitation.test.id
  sensitive = true
}
`
	} else {
		output = `
output "invitation_id" {
  value = anyscale_iam_organization_invitation.test.id
}
`
	}
	return testAccProviderBlock(apiURL) + fmt.Sprintf(`
resource "anyscale_iam_organization_invitation" "test" {
  email = %q
}
`, email) + output
}

// A create plan and `terraform show` both render the invitation id as
// `(sensitive value)`, and show hides the output that uses it too.
func TestAccIAMOrganizationInvitationResource_SensitiveIDPlanAndShow(t *testing.T) {
	t.Parallel()
	SkipIfNotAcceptanceTest(t)

	httpServer, _ := newMockInvitationServer(t, false)
	run := cliDevWorkspace(t, sensitiveInvitationConfig(httpServer.URL, sensitiveInvitationEmail, true))

	_, planOut, err := run("plan")
	if err != nil {
		t.Fatalf("plan failed: %v\n%s", err, planOut)
	}
	planOut = stripANSI(planOut)
	if !sensitiveValuePattern.MatchString(planOut) {
		t.Errorf("plan output does not render the invitation id as (sensitive value):\n%s", planOut)
	}
	if !strings.Contains(planOut, `invitation_id = (sensitive value)`) {
		t.Errorf("plan output does not render the sensitive output as (sensitive value):\n%s", planOut)
	}

	if _, out, err := run("apply", "-auto-approve"); err != nil {
		t.Fatalf("apply failed: %v\n%s", err, out)
	}
	_, showOut, err := run("show")
	if err != nil {
		t.Fatalf("show failed: %v\n%s", err, showOut)
	}
	showOut = stripANSI(showOut)
	if !sensitiveValuePattern.MatchString(showOut) {
		t.Errorf("terraform show does not render the invitation id as (sensitive value):\n%s", showOut)
	}
	if !strings.Contains(showOut, `invitation_id = (sensitive value)`) {
		t.Errorf("terraform show does not render the sensitive output as (sensitive value):\n%s", showOut)
	}
	if strings.Contains(showOut, "invite_mock_1") {
		t.Errorf("terraform show printed the invitation id:\n%s", showOut)
	}
}

// A root output that uses id without `sensitive = true` fails the plan with
// Terraform's "Output refers to sensitive values" error; adding the one line
// makes the same configuration apply.
func TestAccIAMOrganizationInvitationResource_SensitiveIDRootOutputNeedsSensitive(t *testing.T) {
	t.Parallel()
	SkipIfNotAcceptanceTest(t)

	httpServer, _ := newMockInvitationServer(t, false)
	run, rewrite := cliDevWorkspaceEditable(t, sensitiveInvitationConfig(httpServer.URL, sensitiveInvitationEmail, false))

	_, out, err := run("plan")
	if err == nil {
		t.Fatalf("plan with a root output using id without sensitive = true succeeded:\n%s", out)
	}
	if !strings.Contains(stripANSI(out), "Output refers to sensitive values") {
		t.Errorf("plan error does not name the sensitive-output requirement: %v\n%s", err, out)
	}

	rewrite(sensitiveInvitationConfig(httpServer.URL, sensitiveInvitationEmail, true))
	_, out, err = run("apply", "-auto-approve")
	if err != nil {
		t.Fatalf("apply with sensitive = true on the output failed: %v\n%s", err, out)
	}
}

// Importing an invitation by id still plans no changes with id Sensitive.
func TestAccIAMOrganizationInvitationResource_SensitiveIDImportPlansNoChanges(t *testing.T) {
	t.Parallel()
	SkipIfNotAcceptanceTest(t)

	httpServer, mock := newMockInvitationServer(t, false)
	const addr = "anyscale_iam_organization_invitation.test"
	run := cliDevWorkspace(t, sensitiveInvitationConfig(httpServer.URL, sensitiveInvitationEmail, true))

	if _, out, err := run("apply", "-auto-approve"); err != nil {
		t.Fatalf("setup apply failed: %v\n%s", err, out)
	}
	id := onlyMockInvitationID(t, mock)
	if _, out, err := run("state", "rm", addr); err != nil {
		t.Fatalf("state rm failed: %v\n%s", err, out)
	}
	if _, out, err := run("import", addr, id); err != nil {
		t.Fatalf("import failed: %v\n%s", err, out)
	}
	lines, out, err := run("plan", "-detailed-exitcode", "-json")
	if err != nil {
		t.Fatalf("plan after import reported changes or failed: %v\n%v\n%s", err, cliDiagnostics(lines, "error"), out)
	}
	if errs := cliDiagnostics(lines, "error"); len(errs) != 0 {
		t.Errorf("plan after import reported errors: %v", errs)
	}
}

// A state written under the old type name moved with a `moved` block plans no
// resource changes, keeps the same invitation (no recreate), and lands on the
// new type name.
func TestAccIAMOrganizationInvitationResource_SensitiveIDMovedFromOldNamePlansNoChanges(t *testing.T) {
	t.Parallel()
	SkipIfNotAcceptanceTest(t)

	httpServer, mock := newMockInvitationServer(t, false)
	baseConfig := testAccProviderBlock(httpServer.URL) + fmt.Sprintf(`
resource "anyscale_iam_organization_invitation" "test" {
  email = %q
}
`, sensitiveInvitationEmail)
	workDir, cliConfigPath := writeCLIWorkspace(t, buildProviderBinaryForCLICheck(t), baseConfig)
	run := func(args ...string) ([]tfApplyJSONLine, string, error) {
		out, err := runTerraformCLI(workDir, cliConfigPath, args...)
		return parseTFJSONLines(out), string(out), err
	}

	if _, out, err := run("apply", "-auto-approve"); err != nil {
		t.Fatalf("setup apply failed: %v\n%s", err, out)
	}
	id := onlyMockInvitationID(t, mock)
	rewriteInvitationStateType(t, workDir, "anyscale_iam_organization_invitation", "anyscale_organization_invitation")

	movedConfig := baseConfig + `
moved {
  from = anyscale_organization_invitation.test
  to   = anyscale_iam_organization_invitation.test
}
`
	if err := os.WriteFile(filepath.Join(workDir, "main.tf"), []byte(cliWorkspacePreamble+movedConfig), 0o600); err != nil {
		t.Fatalf("rewriting main.tf: %v", err)
	}

	_, planOut, err := run("plan")
	if err != nil {
		t.Fatalf("plan with moved block failed: %v\n%s", err, planOut)
	}
	planOut = stripANSI(planOut)
	if !strings.Contains(planOut, "has moved to anyscale_iam_organization_invitation.test") {
		t.Errorf("plan does not report the move from the old type name:\n%s", planOut)
	}
	if !strings.Contains(planOut, "0 to add, 0 to change, 0 to destroy") {
		t.Errorf("moved state plans resource changes:\n%s", planOut)
	}
	if !sensitiveValuePattern.MatchString(planOut) {
		t.Errorf("moved plan does not render id as (sensitive value):\n%s", planOut)
	}

	if _, out, err := run("apply", "-auto-approve"); err != nil {
		t.Fatalf("apply with moved block failed: %v\n%s", err, out)
	}
	_, listed, err := run("state", "list")
	if err != nil {
		t.Fatalf("state list failed: %v\n%s", err, listed)
	}
	if strings.TrimSpace(listed) != "anyscale_iam_organization_invitation.test" {
		t.Errorf("state after move lists %q, want only the new type name", strings.TrimSpace(listed))
	}
	// No replacement happened: the same invitation is the only one in the mock.
	if got := onlyMockInvitationID(t, mock); got != id {
		t.Errorf("invitation id after move = %q, want the original %q", got, id)
	}
	lines, out, err := run("plan", "-detailed-exitcode", "-json")
	if err != nil {
		t.Fatalf("plan after move reported changes or failed: %v\n%v\n%s", err, cliDiagnostics(lines, "error"), out)
	}
}

func onlyMockInvitationID(t *testing.T, mock *mockInvitationServer) string {
	t.Helper()
	mock.mu.Lock()
	defer mock.mu.Unlock()
	if len(mock.invitations) != 1 {
		t.Fatalf("mock holds %d invitations, want 1", len(mock.invitations))
	}
	for id := range mock.invitations {
		return id
	}
	return ""
}

func rewriteInvitationStateType(t *testing.T, workDir, fromType, toType string) {
	t.Helper()
	statePath := filepath.Join(workDir, "terraform.tfstate")
	raw, err := os.ReadFile(statePath)
	if err != nil {
		t.Fatalf("reading state: %v", err)
	}
	var state map[string]any
	if err := json.Unmarshal(raw, &state); err != nil {
		t.Fatalf("parsing state: %v", err)
	}
	resources, _ := state["resources"].([]any)
	found := false
	for _, r := range resources {
		rm, _ := r.(map[string]any)
		if rm["type"] == fromType && rm["name"] == "test" {
			rm["type"] = toType
			found = true
		}
	}
	if !found {
		t.Fatalf("no %s.test in state", fromType)
	}
	serial, _ := state["serial"].(float64)
	state["serial"] = serial + 1
	out, err := json.Marshal(state)
	if err != nil {
		t.Fatalf("encoding state: %v", err)
	}
	if err := os.WriteFile(statePath, out, 0o600); err != nil {
		t.Fatalf("writing state: %v", err)
	}
}

// Step 1 of the organization_user_workflow example applies unchanged against
// the mock with the Sensitive id schema, and its team_invitations output
// stays non-sensitive and shows each invitation's status: it does not output
// the id, so the status is not hidden at apply.
func TestAccIAMOrganizationInvitationResource_WorkflowExampleStep1ShowsStatus(t *testing.T) {
	t.Parallel()
	SkipIfNotAcceptanceTest(t)

	_, thisFile, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("cannot locate test file to find the example")
	}
	examplePath := filepath.Join(filepath.Dir(thisFile), "..", "..", "examples", "resources", "organization_user_workflow", "main.tf")
	example, err := os.ReadFile(examplePath)
	if err != nil {
		t.Fatalf("reading example: %v", err)
	}

	httpServer, mock := newMockInvitationServer(t, false)
	workDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(workDir, "main.tf"), example, 0o600); err != nil {
		t.Fatalf("writing example: %v", err)
	}
	if err := os.WriteFile(filepath.Join(workDir, "provider.tf"), []byte(testAccProviderBlock(httpServer.URL)), 0o600); err != nil {
		t.Fatalf("writing provider override: %v", err)
	}
	cliConfigPath := filepath.Join(workDir, "dev.tfrc")
	devOverrides := fmt.Sprintf(`
provider_installation {
  dev_overrides {
    "anyscale/anyscale" = %q
  }
  direct {}
}
`, buildProviderBinaryForCLICheck(t))
	if err := os.WriteFile(cliConfigPath, []byte(devOverrides), 0o600); err != nil {
		t.Fatalf("writing CLI config: %v", err)
	}

	out, err := runTerraformCLI(workDir, cliConfigPath, "apply", "-auto-approve")
	if err != nil {
		t.Fatalf("example step 1 apply failed: %v\n%s", err, stripANSI(string(out)))
	}
	applyText := stripANSI(string(out))
	if !strings.Contains(applyText, "team_invitations = {") {
		t.Errorf("apply output does not show team_invitations:\n%s", applyText)
	}
	if got := strings.Count(applyText, `"status" = "pending"`); got != 3 {
		t.Errorf("apply output shows %d pending statuses, want 3:\n%s", got, applyText)
	}

	out, err = runTerraformCLI(workDir, cliConfigPath, "output", "-json")
	if err != nil {
		t.Fatalf("terraform output -json failed: %v\n%s", err, stripANSI(string(out)))
	}
	var outputs map[string]struct {
		Sensitive bool                      `json:"sensitive"`
		Value     map[string]map[string]any `json:"value"`
	}
	if err := json.Unmarshal(out, &outputs); err != nil {
		t.Fatalf("parsing terraform output -json: %v\n%s", err, out)
	}
	team, ok := outputs["team_invitations"]
	if !ok {
		t.Fatalf("team_invitations output missing from %s", out)
	}
	if team.Sensitive {
		t.Errorf("team_invitations output is still sensitive")
	}
	if len(team.Value) != 3 {
		t.Errorf("team_invitations has %d entries, want 3: %v", len(team.Value), team.Value)
	}
	for email, fields := range team.Value {
		if fields["status"] != "pending" {
			t.Errorf("%s status = %v, want pending", email, fields["status"])
		}
		if _, ok := fields["expires_at"]; !ok {
			t.Errorf("%s has no expires_at: %v", email, fields)
		}
		if _, ok := fields["id"]; ok {
			t.Errorf("%s still outputs the invitation id: %v", email, fields)
		}
	}

	mock.mu.Lock()
	defer mock.mu.Unlock()
	if len(mock.invitations) != 3 {
		t.Errorf("mock received %d invitations, want 3", len(mock.invitations))
	}
}
