package acctest

import (
	"strings"
	"testing"
)

// GetTestClient resolves through the provider's credential resolver, which
// refuses local credential files in a Go test binary unless the run opts in.
// Without this, an ad-hoc `TF_ACC=1 go test ./internal/acctest` picks up
// ~/.anyscale/credentials.json and runs real-API tests against that account.
func TestGetTestClientRefusesLocalCredentialsWithoutOptIn(t *testing.T) {
	home := isolateCredentialResolutionEnv(t)
	t.Setenv("ANYSCALE_TEST_REAL_CREDENTIALS", "")
	writeCredentialResolutionFile(t, home, ".anyscale/credentials.json", `{"cli_token": "decoy-file-token"}`)

	_, err := GetTestClient()
	if err == nil {
		t.Fatal("GetTestClient read the local credentials file without opt-in")
	}
	for _, want := range []string{"ANYSCALE_TEST_REAL_CREDENTIALS=1", "make testacc", "credentials.json"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error should mention %q, got: %s", want, err)
		}
	}
	if strings.Contains(err.Error(), "decoy-file-token") {
		t.Errorf("error must not echo the token from the file, got: %s", err)
	}

	t.Setenv("ANYSCALE_TEST_REAL_CREDENTIALS", "1")
	client, err := GetTestClient()
	if err != nil {
		t.Fatalf("GetTestClient with opt-in: %v", err)
	}
	if client.Token != "decoy-file-token" {
		t.Errorf("token length = %d, want the decoy file token once opted in", len(client.Token))
	}
}
