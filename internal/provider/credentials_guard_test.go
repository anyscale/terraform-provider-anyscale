package provider

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A Go test binary must not read local credential files unless it sets
// ANYSCALE_TEST_REAL_CREDENTIALS=1. Otherwise an ad-hoc `TF_ACC=1 go test`
// silently authenticates as the developer's logged-in organization. Decoy
// tokens are written into a fresh temp HOME; no real credentials are used.
func TestCredentialFilesRefusedInTestBinary(t *testing.T) {
	writeGuardFile := func(t *testing.T, home, rel, content string) string {
		t.Helper()
		path := filepath.Join(home, rel)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	clearResolutionEnv := func(t *testing.T) {
		t.Helper()
		t.Chdir(t.TempDir())
		// Clear ANYSCALE_TOKEN__<NAME> variables too: one inherited from the
		// runner would otherwise override the decoy token after opt-in.
		for _, entry := range os.Environ() {
			name, _, _ := strings.Cut(entry, "=")
			if strings.HasPrefix(name, profileTokenEnvVarPrefix) {
				t.Setenv(name, "")
			}
		}
		for _, k := range []string{
			"ANYSCALE_CLI_TOKEN", profileEnvVar, "ANYSCALE_HOST", "ANYSCALE_API_URL", "ANYSCALE_API_HOST",
			realCredentialsOptInEnv,
		} {
			t.Setenv(k, "")
		}
		home := t.TempDir()
		t.Setenv("HOME", home)
		t.Setenv("USERPROFILE", home)
	}

	t.Run("credentials file", func(t *testing.T) {
		clearResolutionEnv(t)
		home := os.Getenv("HOME")
		path := writeGuardFile(t, home, ".anyscale/credentials.json", `{"cli_token": "decoy-file-token"}`)

		_, _, err := ResolveCredentials(context.Background())
		if err == nil {
			t.Fatal("ResolveCredentials read the local credentials file without opt-in")
		}
		for _, want := range []string{"ANYSCALE_TEST_REAL_CREDENTIALS=1", "make testacc", path} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("error should mention %q, got: %s", want, err)
			}
		}
		if strings.Contains(err.Error(), "decoy-file-token") {
			t.Errorf("error must not echo the token from the file, got: %s", err)
		}
		if _, err := GetAuthToken(); err == nil {
			t.Fatal("GetAuthToken read the local credentials file without opt-in")
		}
		if res := runConfigure(t, nil, nil); len(res.resp.Diagnostics) != 1 ||
			res.resp.Diagnostics[0].Summary() != "Local Credentials Refused in Test Binary" ||
			!strings.Contains(res.resp.Diagnostics[0].Detail(), "ANYSCALE_TEST_REAL_CREDENTIALS=1") {
			t.Errorf("Configure diagnostics = %v, want the test-binary refusal", res.resp.Diagnostics)
		}

		t.Setenv(realCredentialsOptInEnv, "1")
		token, _, err := ResolveCredentials(context.Background())
		if err != nil {
			t.Fatalf("ResolveCredentials with opt-in: %v", err)
		}
		if token != "decoy-file-token" {
			t.Errorf("token length = %d, want the decoy file token once opted in", len(token))
		}
	})

	t.Run("profile token file", func(t *testing.T) {
		clearResolutionEnv(t)
		home := os.Getenv("HOME")
		writeGuardFile(t, home, ".anyscale/config.yaml", "profiles:\n  mock:\n    environment: mock-local\n")
		path := writeGuardFile(t, home, ".anyscale/tokens/mock.json",
			`{"cli_token": "decoy-profile-token", "host": "https://mock.example"}`)
		t.Setenv(profileEnvVar, "mock")

		_, _, err := ResolveCredentials(context.Background())
		if err == nil {
			t.Fatal("ResolveCredentials read the local profile token file without opt-in")
		}
		for _, want := range []string{"ANYSCALE_TEST_REAL_CREDENTIALS=1", "make testacc", path} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("error should mention %q, got: %s", want, err)
			}
		}
		if strings.Contains(err.Error(), "decoy-profile-token") {
			t.Errorf("error must not echo the token from the file, got: %s", err)
		}

		t.Setenv(realCredentialsOptInEnv, "1")
		token, _, err := ResolveCredentials(context.Background())
		if err != nil {
			t.Fatalf("ResolveCredentials with opt-in: %v", err)
		}
		if token != "decoy-profile-token" {
			t.Errorf("token length = %d, want the decoy profile token once opted in", len(token))
		}
	})

	t.Run("explicit env token still allowed", func(t *testing.T) {
		clearResolutionEnv(t)
		home := os.Getenv("HOME")
		writeGuardFile(t, home, ".anyscale/credentials.json", `{"cli_token": "decoy-file-token"}`)
		t.Setenv("ANYSCALE_CLI_TOKEN", "explicit-env-token")

		token, _, err := ResolveCredentials(context.Background())
		if err != nil {
			t.Fatalf("ResolveCredentials with explicit env token: %v", err)
		}
		if token != "explicit-env-token" {
			t.Errorf("token length = %d, want the explicit env token", len(token))
		}
	})

	t.Run("explicit profile env token still allowed", func(t *testing.T) {
		clearResolutionEnv(t)
		home := os.Getenv("HOME")
		writeGuardFile(t, home, ".anyscale/config.yaml", "profiles:\n  mock:\n    environment: aws-production\n")
		writeGuardFile(t, home, ".anyscale/tokens/mock.json",
			`{"cli_token": "decoy-profile-token", "host": "https://console.anyscale.com"}`)
		t.Setenv(profileEnvVar, "mock")
		t.Setenv(profileTokenEnvVar("mock"), "explicit-profile-env-token")

		token, _, err := ResolveCredentials(context.Background())
		if err != nil {
			t.Fatalf("ResolveCredentials with explicit profile env token: %v", err)
		}
		if token != "explicit-profile-env-token" {
			t.Errorf("token length = %d, want the explicit profile env token", len(token))
		}
	})

	t.Run("custom environment profile env token refused host file", func(t *testing.T) {
		clearResolutionEnv(t)
		home := os.Getenv("HOME")
		writeGuardFile(t, home, ".anyscale/config.yaml", "profiles:\n  mock:\n    environment: mock-local\n")
		path := writeGuardFile(t, home, ".anyscale/tokens/mock.json",
			`{"cli_token": "decoy-profile-token", "host": "https://mock.example"}`)
		t.Setenv(profileEnvVar, "mock")
		t.Setenv(profileTokenEnvVar("mock"), "explicit-profile-env-token")

		_, _, err := ResolveCredentials(context.Background())
		if err == nil {
			t.Fatal("ResolveCredentials read the local profile token file without opt-in")
		}
		for _, want := range []string{"ANYSCALE_TEST_REAL_CREDENTIALS=1", "make testacc", path} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("error should mention %q, got: %s", want, err)
			}
		}
		if strings.Contains(err.Error(), "does not exist") {
			t.Errorf("error must say the file was refused, not missing, got: %s", err)
		}
		if strings.Contains(err.Error(), "decoy-profile-token") || strings.Contains(err.Error(), "explicit-profile-env-token") {
			t.Errorf("error must not echo a token, got: %s", err)
		}

		t.Setenv(realCredentialsOptInEnv, "1")
		token, apiURL, err := ResolveCredentials(context.Background())
		if err != nil {
			t.Fatalf("ResolveCredentials with opt-in: %v", err)
		}
		if token != "explicit-profile-env-token" {
			t.Errorf("token length = %d, want the explicit profile env token", len(token))
		}
		if apiURL != "https://mock.example" {
			t.Errorf("apiURL = %q, want the token file's host", apiURL)
		}
	})

	t.Run("default profile env token refused without opt-in", func(t *testing.T) {
		clearResolutionEnv(t)
		home := os.Getenv("HOME")
		writeGuardFile(t, home, ".anyscale/config.yaml",
			"profiles:\n  mock:\n    environment: aws-production\ndefault_profile: mock\n")
		t.Setenv(profileTokenEnvVar("mock"), "explicit-profile-env-token")

		_, _, err := ResolveCredentials(context.Background())
		if err == nil {
			t.Fatal("ResolveCredentials used default_profile without opt-in")
		}
		for _, want := range []string{realCredentialsOptInEnv + "=1", "make testacc", "default_profile"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("error should mention %q, got: %s", want, err)
			}
		}
		if strings.Contains(err.Error(), "explicit-profile-env-token") {
			t.Errorf("error must not echo a token, got: %s", err)
		}

		t.Setenv(realCredentialsOptInEnv, "1")
		token, _, err := ResolveCredentials(context.Background())
		if err != nil {
			t.Fatalf("ResolveCredentials with opt-in: %v", err)
		}
		if token != "explicit-profile-env-token" {
			t.Errorf("token length = %d, want the explicit profile env token", len(token))
		}
	})

	t.Run("pin env token refused without opt-in", func(t *testing.T) {
		clearResolutionEnv(t)
		home := os.Getenv("HOME")
		writeGuardFile(t, home, ".anyscale/config.yaml", "profiles:\n  mock:\n    environment: aws-production\n")
		work, err := os.Getwd()
		if err != nil {
			t.Fatal(err)
		}
		work, err = filepath.EvalSymlinks(work)
		if err != nil {
			t.Fatal(err)
		}
		pinPath := writeGuardFile(t, work, ".anyscale/profile", "mock\n")
		t.Setenv(profileTokenEnvVar("mock"), "explicit-profile-env-token")

		_, _, err = ResolveCredentials(context.Background())
		if err == nil {
			t.Fatal("ResolveCredentials used a pin without opt-in")
		}
		for _, want := range []string{realCredentialsOptInEnv + "=1", "make testacc", "the profile pin " + pinPath} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("error should mention %q, got: %s", want, err)
			}
		}
		if strings.Contains(err.Error(), "explicit-profile-env-token") {
			t.Errorf("error must not echo a token, got: %s", err)
		}

		t.Setenv(realCredentialsOptInEnv, "1")
		token, _, err := ResolveCredentials(context.Background())
		if err != nil {
			t.Fatalf("ResolveCredentials with opt-in: %v", err)
		}
		if token != "explicit-profile-env-token" {
			t.Errorf("token length = %d, want the explicit profile env token", len(token))
		}
	})
}
