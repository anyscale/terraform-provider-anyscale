package acctest

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The acceptance tests must resolve credentials exactly as the provider does
// (CLAUDE.md, Authentication). These are plain unit tests with no API call: they
// drive GetTestClient, the helper every acceptance test and sweeper uses, and
// check that it takes a profile's token and host together and refuses the same
// conflicts Configure refuses.

// isolateCredentialResolutionEnv clears everything credential resolution reads,
// points HOME at an empty temp directory and moves to an isolated working
// directory, so a developer's own profiles, credentials and a pin above the
// checkout never decide these outcomes.
func isolateCredentialResolutionEnv(t *testing.T) string {
	t.Helper()
	t.Chdir(t.TempDir())
	for _, entry := range os.Environ() {
		name, _, _ := strings.Cut(entry, "=")
		if name == "ANYSCALE_CLI_TOKEN" || name == "ANYSCALE_PROFILE" || strings.HasPrefix(name, "ANYSCALE_TOKEN__") {
			t.Setenv(name, "")
		}
	}
	for _, name := range []string{
		"ANYSCALE_CLI_TOKEN", "ANYSCALE_PROFILE",
		"ANYSCALE_HOST", "ANYSCALE_API_URL", "ANYSCALE_API_HOST",
	} {
		t.Setenv(name, "")
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	// These tests write decoy credential/profile files into a fresh temp HOME;
	// opt in to the test-binary guard so they can exercise file resolution.
	t.Setenv("ANYSCALE_TEST_REAL_CREDENTIALS", "1")
	return home
}

// writeCredentialResolutionFile writes content at relPath under dir, the way the
// CLI writes a private file.
func writeCredentialResolutionFile(t *testing.T, dir, relPath, content string) {
	t.Helper()
	path := filepath.Join(dir, relPath)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

// writeMockProfile writes a profile named mock whose host is host, and selects
// it with ANYSCALE_PROFILE.
func writeMockProfile(t *testing.T, home, host string) {
	t.Helper()
	writeCredentialResolutionFile(t, home, ".anyscale/config.yaml", "profiles:\n  mock:\n    environment: mock-local\n")
	writeCredentialResolutionFile(t, home, ".anyscale/tokens/mock.json",
		`{"cli_token": "profile-token", "host": "`+host+`"}`)
	t.Setenv("ANYSCALE_PROFILE", "mock")
}

// A profile supplies the host as well as the token, so the client the
// acceptance tests use reaches the profile's host rather than ANYSCALE_API_URL
// or the AWS default.
func TestGetTestClientUsesProfileHost(t *testing.T) {
	home := isolateCredentialResolutionEnv(t)
	writeMockProfile(t, home, "http://127.0.0.1:9")

	client, err := GetTestClient()
	if err != nil {
		t.Fatalf("GetTestClient: %v", err)
	}
	if client.Token != "profile-token" {
		t.Errorf("token = %q, want the profile's token", client.Token)
	}
	if client.BaseURL != "http://127.0.0.1:9" {
		t.Errorf("BaseURL = %q, want the profile's host", client.BaseURL)
	}
}

// An environment token plus a default profile names two identities; the helper
// path refuses the pair instead of silently choosing one.
func TestGetTestClientRefusesEnvTokenAndDefaultProfile(t *testing.T) {
	home := isolateCredentialResolutionEnv(t)
	writeCredentialResolutionFile(t, home, ".anyscale/config.yaml",
		"profiles:\n  prod:\n    environment: aws-production\ndefault_profile: prod\n")
	writeCredentialResolutionFile(t, home, ".anyscale/tokens/prod.json",
		`{"cli_token": "prod-token", "host": "https://console.anyscale.com"}`)
	t.Setenv("ANYSCALE_CLI_TOKEN", "env-token")

	_, err := GetTestClient()
	if err == nil {
		t.Fatal("want an error for ANYSCALE_CLI_TOKEN together with a default profile")
	}
	for _, want := range []string{"ANYSCALE_CLI_TOKEN", "default_profile", ".anyscale/config.yaml"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error should mention %q, got: %s", want, err)
		}
	}
	for _, secret := range []string{"env-token", "prod-token"} {
		if strings.Contains(err.Error(), secret) {
			t.Errorf("error must not echo %q, got: %s", secret, err)
		}
	}
}

// A host setting that disagrees with the profile's host is an error, so a test
// never sends a profile's token to a host the profile does not name.
func TestGetTestClientRefusesDisagreeingHostSetting(t *testing.T) {
	home := isolateCredentialResolutionEnv(t)
	writeMockProfile(t, home, "http://127.0.0.1:9")
	t.Setenv("ANYSCALE_API_URL", "http://127.0.0.1:10")

	_, err := GetTestClient()
	if err == nil {
		t.Fatal("want an error when ANYSCALE_API_URL disagrees with the profile's host")
	}
	for _, want := range []string{"ANYSCALE_API_URL", "token file", "a different address"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error should mention %q, got: %s", want, err)
		}
	}
	// Neither address is repeated: one is a value read from the token file, the
	// other from an environment variable.
	for _, unwanted := range []string{"http://127.0.0.1:9", "http://127.0.0.1:10"} {
		if strings.Contains(err.Error(), unwanted) {
			t.Errorf("error must not echo %q, got: %s", unwanted, err)
		}
	}
}
