package acctest

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// exampleCredentialConsumer is the published example's consumption shape: the token and the service
// URL reach a command only through a provisioner's environment. Two additions exist so this test can
// see what the command received, and neither moves the token: a short retry with a bounded timeout,
// because the request is not the point here, and a scratch file holding the response status and the
// token.
const exampleCredentialConsumer = `
ephemeral "anyscale_service_credentials" "test" {
  service_id = anyscale_service.test.id
}

resource "terraform_data" "call_service" {
  provisioner "local-exec" {
    command = <<-EOT
      status=000
      i=0
      while [ "$i" -lt 6 ]; do
        status=$(printf 'header = "Authorization: Bearer %s"\n' \
          "$SERVICE_TOKEN" |
          curl --config - --silent --output /dev/null \
            --write-out '%%{http_code}' --connect-timeout 5 \
            --max-time 20 "$SERVICE_URL/") || status=000
        [ "$status" = "200" ] && break
        i=$((i+1))
        sleep 10
      done
      umask 077
      echo "$status" > "$RESULT_FILE"
      echo "$SERVICE_TOKEN" >> "$RESULT_FILE"
    EOT

    environment = {
      SERVICE_TOKEN = (
        ephemeral.anyscale_service_credentials.test.auth_token
      )
      SERVICE_URL = (
        ephemeral.anyscale_service_credentials.test.base_url
      )
      RESULT_FILE = "${path.root}/credentials-smoke.out"
    }
  }
}
`

// TestAccServiceCredentialsEphemeralResource_ExampleConsumption runs the consumption the published
// example shows against a real running service, through the terraform CLI in a scratch workspace so
// the resulting state file and plan output can be read. It proves three things the resource.Test form
// cannot see:
//
//   - the token arrives in the provisioner's environment non-empty, and authenticates a request to
//     the service wherever the runner has a network path to it
//   - neither the token's value nor an auth_token field reaches the state file or a re-plan
//   - the service, its compute config and the throwaway project are gone afterwards
//
// Run it with:
//
//	TF_ACC=1 ANYSCALE_TEST_REAL_INFRA=1 go test ./internal/acctest/ \
//	  -run '^TestAccServiceCredentialsEphemeralResource_ExampleConsumption$' -v -timeout 90m
//
// It creates one compute config and one service on the pinned fixture cloud, inside a throwaway
// project, and destroys all of them.
func TestAccServiceCredentialsEphemeralResource_ExampleConsumption(t *testing.T) {
	SkipIfNotAcceptanceTest(t)
	SkipIfNoRealInfra(t)
	PreCheck(t)
	for _, tool := range []string{"terraform", "curl"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("SKIP(no-%s): %s is not in PATH", tool, tool)
		}
	}

	f := newCanaryRealInfraFixture(t, RunTaggedSlug(t, "svc-creds-example"))
	workDir, cliConfigPath := writeCLIWorkspace(t, buildProviderBinaryForCLICheck(t),
		f.config("main:app", "", "")+exampleCredentialConsumer)
	run := func(args ...string) (string, error) {
		out, err := runTerraformCLI(workDir, cliConfigPath, args...)
		return string(out), err
	}

	// Registered before the apply, so a failed apply that already created the service still gets
	// destroyed. The id is read from whatever state exists when this runs.
	statePath := filepath.Join(workDir, "terraform.tfstate")
	serviceID := ""
	t.Cleanup(func() {
		if serviceID == "" {
			if state, err := os.ReadFile(statePath); err == nil {
				serviceID, _ = serviceIDFromState(state)
			}
		}
		out, err := run("destroy", "-auto-approve", "-input=false", "-no-color")
		if err != nil {
			t.Errorf("terraform destroy failed, so service %q may be left behind (make sweep is the backstop): %v\n%s", serviceID, err, out)
			return
		}
		remaining, err := run("state", "list")
		if err != nil || strings.Contains(remaining, "anyscale_") {
			t.Errorf("terraform state still holds resources after destroy (err %v):\n%s", err, remaining)
		}
		if serviceID != "" {
			requireServiceGone(t, serviceID)
		}
	})

	if out, err := run("apply", "-auto-approve", "-input=false", "-no-color"); err != nil {
		t.Fatalf("terraform apply failed, so nothing below was proved: %v\n%s", err, out)
	}

	// The consumer's proof: the token it received was non-empty. What the service said to the request
	// it made with that token is reported below. The token is never printed; the file holding it is
	// removed here.
	resultPath := filepath.Join(workDir, "credentials-smoke.out")
	defer func() { _ = os.Remove(resultPath) }()
	result, err := os.ReadFile(resultPath)
	if err != nil {
		t.Fatalf("the provisioner left no result file, so the credentials never reached it: %v", err)
	}
	lines := strings.Split(strings.TrimSuffix(string(result), "\n"), "\n")
	if len(lines) != 2 {
		t.Fatalf("result file holds %d lines, want the response status and the token", len(lines))
	}
	token := lines[1]
	if token == "" {
		t.Fatal("the provisioner's environment held an empty token")
	}
	// A request path to the service exists only from some runners, so the token's usability is
	// reported rather than required - except that the service refusing the token always fails. The
	// credential itself is never printed.
	switch status := lines[0]; status {
	case "200":
		t.Logf("the service answered 200 to a request the provisioner made with a %d-character token", len(token))
	case "000":
		t.Logf("the service was not reachable from this runner; the provisioner's environment still held a %d-character token", len(token))
	case "401", "403":
		t.Fatalf("the service refused the token the provisioner received (status %s)", status)
	default:
		t.Logf("the service answered %s; the provisioner's environment held a %d-character token", status, len(token))
	}

	// No token anywhere Terraform keeps or prints.
	state, err := os.ReadFile(statePath)
	if err != nil {
		t.Fatalf("read state file: %v", err)
	}
	var found bool
	if serviceID, found = serviceIDFromState(state); !found {
		t.Fatal("the state file records no anyscale_service.test id")
	}
	if strings.Contains(string(state), token) {
		t.Error("the state file contains the token's value")
	}
	plan, err := run("plan", "-input=false", "-no-color", "-json")
	if err != nil {
		t.Fatalf("the plan after apply failed: %v\n%s", err, plan)
	}
	if strings.Contains(plan, token) {
		t.Error("the plan output contains the token's value")
	}
	// The service's own query_auth_token_enabled setting is recorded, so the search is for the
	// credential's key, whose leading quote rules out that longer name, and for the value itself.
	for name, document := range map[string]string{"state file": string(state), "plan output": plan} {
		for _, key := range []string{`"auth_token":`, `"secondary_auth_token":`} {
			if strings.Contains(document, key) {
				t.Errorf("the %s records %s", name, key)
			}
		}
	}
}

// serviceIDFromState returns the id the state file records for anyscale_service.test, and whether
// it found one.
func serviceIDFromState(state []byte) (string, bool) {
	var parsed struct {
		Resources []struct {
			Type      string `json:"type"`
			Name      string `json:"name"`
			Instances []struct {
				Attributes map[string]any `json:"attributes"`
			} `json:"instances"`
		} `json:"resources"`
	}
	if err := json.Unmarshal(state, &parsed); err != nil {
		return "", false
	}
	for _, r := range parsed.Resources {
		if r.Type != "anyscale_service" || r.Name != "test" || len(r.Instances) == 0 {
			continue
		}
		if id, ok := r.Instances[0].Attributes["id"].(string); ok && id != "" {
			return id, true
		}
	}
	return "", false
}

// requireServiceGone polls the API until the service's id answers 404, so a destroy that returned
// before the record disappeared cannot pass as a complete teardown.
func requireServiceGone(t *testing.T, serviceID string) {
	t.Helper()
	client, err := GetTestClient()
	if err != nil {
		t.Errorf("verify teardown: %v", err)
		return
	}
	path := "/api/v2/services-v2/" + serviceID
	deadline := time.Now().Add(5 * time.Minute)
	for {
		resp, err := client.DoRequest(context.Background(), http.MethodGet, path, nil)
		if err != nil {
			t.Errorf("verify teardown of %s: %v", serviceID, err)
			return
		}
		status := resp.StatusCode
		_ = resp.Body.Close()
		if status == http.StatusNotFound {
			return
		}
		if time.Now().After(deadline) {
			t.Errorf("service %s still answers GET %s with status %d after destroy", serviceID, path, status)
			return
		}
		t.Logf("waiting for service %s to disappear (status %d)", serviceID, status)
		time.Sleep(10 * time.Second)
	}
}
