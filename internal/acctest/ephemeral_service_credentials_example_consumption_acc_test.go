package acctest

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// exampleCredentialConsumer is the published example's consumption shape, including its guard against
// a line break in the token becoming a second header: the token and the service URL reach a command
// only through a provisioner's environment. Two additions exist so this test can see what the command
// received, and neither moves the token: a short retry with a bounded timeout, because the request is
// not the point here, and a scratch file holding the response status and the token.
const exampleCredentialConsumer = `
ephemeral "anyscale_service_credentials" "test" {
  service_id = anyscale_service.test.id
}

resource "terraform_data" "call_service" {
  provisioner "local-exec" {
    command = <<-EOT
      clean=$(printf '%s' "$SERVICE_TOKEN" | tr -d '\r\n')
      if [ "$clean" != "$SERVICE_TOKEN" ]; then
        echo "SERVICE_TOKEN holds a line break" >&2
        exit 1
      fi
      status=000
      i=0
      while [ "$i" -lt 6 ]; do
        status=$(printf 'Authorization: Bearer %s\n' "$SERVICE_TOKEN" |
          curl --header @- --silent --output /dev/null \
            --write-out '%%{http_code}' --connect-timeout 5 \
            --max-time 20 "$SERVICE_URL/") || status=000
        [ "$status" = "200" ] && break
        i=$((i+1))
        sleep 10
      done
      umask 077
      printf '%s\n' "$status" > "$RESULT_FILE"
      printf '%s\n' "$SERVICE_TOKEN" >> "$RESULT_FILE"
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
//   - neither the token's value nor a credential field appears in the decoded state or plan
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

	// No token anywhere Terraform keeps. Both documents are decoded: a JSON-escaped or re-encoded
	// copy of the value, or of the field, would slip past a search for raw bytes. The plan is
	// written to a file and read back because `plan -json` streams UI events, not the plan.
	state, err := os.ReadFile(statePath)
	if err != nil {
		t.Fatalf("read state file: %v", err)
	}
	var found bool
	if serviceID, found = serviceIDFromState(state); !found {
		t.Fatal("the state file records no anyscale_service.test id")
	}
	planPath := filepath.Join(workDir, "tfplan")
	if out, err := run("plan", "-input=false", "-out="+planPath); err != nil {
		t.Fatalf("the plan after apply failed: %v\n%s", err, out)
	}
	planJSON, err := run("show", "-json", planPath)
	if err != nil {
		t.Fatalf("terraform show -json on the plan failed: %v\n%s", err, planJSON)
	}
	for name, document := range map[string][]byte{"state file": state, "plan file": []byte(planJSON)} {
		var decoded any
		if err := json.Unmarshal(document, &decoded); err != nil {
			t.Fatalf("decode %s: %v", name, err)
		}
		if containsString(decoded, token) {
			t.Errorf("the %s holds the token's value", name)
		}
		if paths := credentialValues(decoded, name); len(paths) != 0 {
			t.Errorf("the %s holds a credential value at %v", name, paths)
		}
	}
}

// TestCredentialSearchFindsPlantedValues proves the searches above can fail: a token and a credential
// field planted in a nested document are both found, and the service's own query_auth_token_enabled
// setting is not mistaken for one.
func TestCredentialSearchFindsPlantedValues(t *testing.T) {
	var doc any
	planted := `{"resources":[{"instances":[{"attributes":{
		"auth_token":"planted-token",
		"query_auth_token_enabled":true,
		"nested":{"list":["planted-token"]}}}]}]}`
	if err := json.Unmarshal([]byte(planted), &doc); err != nil {
		t.Fatalf("decode planted document: %v", err)
	}
	if !containsString(doc, "planted-token") {
		t.Error("the value search missed a planted token")
	}
	if paths := credentialValues(doc, "state"); len(paths) == 0 {
		t.Error("the credential search missed a planted auth_token")
	}
	clean := map[string]any{"attributes": map[string]any{"query_auth_token_enabled": true}}
	if paths := credentialValues(clean, "state"); len(paths) != 0 {
		t.Errorf("the credential search treated query_auth_token_enabled as a credential: %v", paths)
	}
}

// containsString reports whether any string in a decoded JSON document equals want, so an escaped or
// re-encoded copy of a value cannot slip past the search.
func containsString(v any, want string) bool {
	switch node := v.(type) {
	case string:
		return node == want
	case map[string]any:
		for _, value := range node {
			if containsString(value, want) {
				return true
			}
		}
	case []any:
		for _, value := range node {
			if containsString(value, want) {
				return true
			}
		}
	}
	return false
}

// credentialValues returns the paths at which a credential's own field holds a string in a decoded
// JSON document. The service's query_auth_token_enabled setting is a different key and does not
// count.
func credentialValues(v any, path string) []string {
	var paths []string
	switch node := v.(type) {
	case map[string]any:
		for key, value := range node {
			here := path + "." + key
			if key == "auth_token" || key == "secondary_auth_token" {
				if s, ok := value.(string); ok && s != "" {
					paths = append(paths, here)
				}
			}
			paths = append(paths, credentialValues(value, here)...)
		}
	case []any:
		for i, value := range node {
			paths = append(paths, credentialValues(value, fmt.Sprintf("%s[%d]", path, i))...)
		}
	}
	return paths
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
