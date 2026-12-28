package provider

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
)

// isolateProfileEnv clears everything profile resolution reads, points HOME at
// an empty temp directory and moves to an isolated working directory, so a
// developer's own profiles, credentials and a pin above the checkout never
// leak into a test.
func isolateProfileEnv(t *testing.T) string {
	t.Helper()
	t.Chdir(t.TempDir())
	for _, entry := range os.Environ() {
		name, _, _ := strings.Cut(entry, "=")
		if name == "ANYSCALE_CLI_TOKEN" || name == profileEnvVar || strings.HasPrefix(name, profileTokenEnvVarPrefix) {
			t.Setenv(name, "")
		}
	}
	for _, name := range []string{
		"ANYSCALE_CLI_TOKEN", profileEnvVar,
		"ANYSCALE_HOST", "ANYSCALE_API_URL", "ANYSCALE_API_HOST",
	} {
		t.Setenv(name, "")
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	// The tests write decoy credential/profile files into this temp HOME; opt
	// in to the test-binary guard so they can exercise file resolution.
	t.Setenv(realCredentialsOptInEnv, "1")
	return home
}

// writeProfileFileUnder writes content at relPath under dir, creating parents.
func writeProfileFileUnder(t *testing.T, dir, relPath, content string) {
	t.Helper()
	path := filepath.Join(dir, relPath)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

// profileCase is one row of the resolver table. A nil *string means the file
// does not exist; a non-nil one is written byte for byte, the way the CLI
// writes it.
type profileCase struct {
	name            string
	configYAML      *string
	credentialsJSON *string
	tokenFiles      map[string]string
	env             map[string]string
	explicit        string
	explicitSource  string

	// wantName == "" means no profile applies (nil selection).
	wantName                string
	wantToken               string
	wantHost                string
	wantTokenSourceContains string
	wantErr                 []string
	notWantErr              []string
}

// profileConfigYAML is the layout the CLI's save_profile writes for a single
// profile: `profiles` first, then `default_profile`.
func profileConfigYAML(name, environment string, makeDefault bool) string {
	config := "profiles:\n  " + name + ":\n    environment: " + environment + "\n"
	if makeDefault {
		config += "default_profile: " + name + "\n"
	}
	return config
}

func prodTokenFileJSON(token, host string) string {
	return `{"cli_token": "` + token + `", "host": "` + host + `"}`
}

func TestResolveProfile(t *testing.T) {
	cases := []profileCase{
		{
			name:     "no config file leaves the legacy sources alone",
			wantName: "",
		},
		{
			name:       "block profile supplies token and host",
			configYAML: strPtr(profileConfigYAML("prod", "aws-production", false)),
			tokenFiles: map[string]string{"prod": prodTokenFileJSON("prod-token", "https://console.anyscale.com")},
			explicit:   "prod", explicitSource: "the `profile` argument",
			wantName: "prod", wantToken: "prod-token", wantHost: "https://console.anyscale.com",
			wantTokenSourceContains: "profile \"prod\"",
		},
		{
			name:       "ANYSCALE_PROFILE selects the profile",
			configYAML: strPtr(profileConfigYAML("prod", "aws-production", false)),
			tokenFiles: map[string]string{"prod": prodTokenFileJSON("prod-token", "https://console.anyscale.com")},
			env:        map[string]string{profileEnvVar: "prod"},
			wantName:   "prod", wantToken: "prod-token", wantHost: "https://console.anyscale.com",
			wantTokenSourceContains: "profile \"prod\"",
		},
		{
			name: "block profile beats ANYSCALE_PROFILE",
			configYAML: strPtr("profiles:\n" +
				"  prod:\n    environment: aws-production\n" +
				"  staging:\n    environment: aws-production\n"),
			tokenFiles: map[string]string{
				"prod":    prodTokenFileJSON("prod-token", "https://console.anyscale.com"),
				"staging": prodTokenFileJSON("staging-token", "https://console.anyscale.com"),
			},
			env:      map[string]string{profileEnvVar: "staging"},
			explicit: "prod", explicitSource: "the `profile` argument",
			wantName: "prod", wantToken: "prod-token", wantHost: "https://console.anyscale.com",
		},
		{
			name:       "explicit profile with ANYSCALE_CLI_TOKEN is an error",
			configYAML: strPtr(profileConfigYAML("prod", "aws-production", false)),
			tokenFiles: map[string]string{"prod": prodTokenFileJSON("prod-token", "https://console.anyscale.com")},
			env:        map[string]string{"ANYSCALE_CLI_TOKEN": "env-token"},
			explicit:   "prod", explicitSource: "the `profile` argument",
			wantErr:    []string{"ANYSCALE_CLI_TOKEN is also set", "selected by the `profile` argument"},
			notWantErr: []string{"prod-token", "env-token"},
		},
		{
			name:       "ANYSCALE_CLI_TOKEN wins over a default profile",
			configYAML: strPtr(profileConfigYAML("prod", "aws-production", true)),
			tokenFiles: map[string]string{"prod": prodTokenFileJSON("prod-token", "https://console.anyscale.com")},
			env:        map[string]string{"ANYSCALE_CLI_TOKEN": "env-token"},
			wantName:   "",
		},
		{
			name:       "ANYSCALE_CLI_TOKEN applies when the file defines no default_profile",
			configYAML: strPtr(profileConfigYAML("prod", "aws-production", false)),
			tokenFiles: map[string]string{"prod": prodTokenFileJSON("prod-token", "https://console.anyscale.com")},
			env:        map[string]string{"ANYSCALE_CLI_TOKEN": "env-token"},
			wantName:   "",
		},
		{
			name:     "ANYSCALE_CLI_TOKEN applies when there is no config file",
			env:      map[string]string{"ANYSCALE_CLI_TOKEN": "env-token"},
			wantName: "",
		},
		{
			name:       "ANYSCALE_CLI_TOKEN wins without reading a malformed config",
			configYAML: strPtr("profiles: [}\n"),
			env:        map[string]string{"ANYSCALE_CLI_TOKEN": "env-token"},
			wantName:   "",
		},
		{
			name:            "default profile is used instead of credentials.json",
			configYAML:      strPtr(profileConfigYAML("prod", "aws-production", true)),
			credentialsJSON: strPtr(`{"cli_token": "file-token"}`),
			tokenFiles:      map[string]string{"prod": prodTokenFileJSON("prod-token", "https://console.anyscale.com")},
			wantName:        "prod", wantToken: "prod-token", wantHost: "https://console.anyscale.com",
			wantTokenSourceContains: "profile \"prod\"",
		},
		{
			name:            "empty environment variables count as unset",
			configYAML:      strPtr(profileConfigYAML("prod", "aws-production", true)),
			credentialsJSON: strPtr(`{"cli_token": "file-token"}`),
			tokenFiles:      map[string]string{"prod": prodTokenFileJSON("prod-token", "https://console.anyscale.com")},
			env:             map[string]string{"ANYSCALE_CLI_TOKEN": "", profileEnvVar: ""},
			wantName:        "prod", wantToken: "prod-token", wantHost: "https://console.anyscale.com",
		},
		{
			name:       "undefined explicit profile names the file",
			configYAML: strPtr(profileConfigYAML("prod", "aws-production", true)),
			tokenFiles: map[string]string{"prod": prodTokenFileJSON("prod-token", "https://console.anyscale.com")},
			explicit:   "staging", explicitSource: "the `profile` argument",
			wantErr: []string{`profile "staging"`, "does not define it", filepath.Join(".anyscale", "config.yaml")},
		},
		{
			name:     "undefined explicit profile with no config file",
			explicit: "prod", explicitSource: "the `profile` argument",
			wantErr: []string{`profile "prod"`, "does not exist", filepath.Join(".anyscale", "config.yaml")},
		},
		{
			name:           "invalid explicit name is not echoed",
			configYAML:     strPtr(profileConfigYAML("prod", "aws-production", true)),
			explicit:       "Prod-Looks-Like-A-Token",
			explicitSource: "the `profile` argument",
			wantErr:        []string{"not a valid profile name", "the `profile` argument", profileNameRule},
			notWantErr:     []string{"Prod-Looks-Like-A-Token"},
		},
		{
			name:       "invalid ANYSCALE_PROFILE is not echoed",
			configYAML: strPtr(profileConfigYAML("prod", "aws-production", true)),
			env:        map[string]string{profileEnvVar: "eyJhbGciOiJIUzI1NiJ9.payload.signature"},
			wantErr:    []string{"ANYSCALE_PROFILE", "not a valid profile name"},
			notWantErr: []string{"eyJhbGciOiJIUzI1NiJ9.payload.signature"},
		},
		{
			name:       "ANYSCALE_TOKEN__ variable beats the token file",
			configYAML: strPtr(profileConfigYAML("prod", "aws-production", false)),
			tokenFiles: map[string]string{"prod": prodTokenFileJSON("file-token", "https://console.anyscale.com")},
			env:        map[string]string{"ANYSCALE_TOKEN__PROD": "env-token"},
			explicit:   "prod", explicitSource: "the `profile` argument",
			wantName: "prod", wantToken: "env-token", wantHost: "https://console.anyscale.com",
			wantTokenSourceContains: "ANYSCALE_TOKEN__PROD",
		},
		{
			name:       "profile names that collide on one variable are an error",
			configYAML: strPtr("profiles:\n  a-b:\n    environment: aws-production\n  a_b:\n    environment: aws-production\n"),
			tokenFiles: map[string]string{"a-b": prodTokenFileJSON("file-token", "https://console.anyscale.com")},
			env:        map[string]string{"ANYSCALE_TOKEN__A_B": "env-token"},
			explicit:   "a-b", explicitSource: "the `profile` argument",
			wantErr: []string{`"a-b" and "a_b"`, "ANYSCALE_TOKEN__A_B"},
		},
		{
			name:       "without a token source the profile has no token",
			configYAML: strPtr(profileConfigYAML("prod", "aws-production", false)),
			explicit:   "prod", explicitSource: "the `profile` argument",
			wantErr: []string{`profile "prod" has no token`, "ANYSCALE_TOKEN__PROD", filepath.Join(".anyscale", "tokens", "prod.json")},
		},
		{
			// An empty cli_token is not a token: it must not authenticate as a
			// blank string, and must not fall through to another identity.
			name:            "an empty cli_token counts as no token",
			configYAML:      strPtr(profileConfigYAML("prod", "aws-production", false)),
			credentialsJSON: strPtr(`{"cli_token": "file-token"}`),
			tokenFiles:      map[string]string{"prod": prodTokenFileJSON("", "https://console.anyscale.com")},
			explicit:        "prod", explicitSource: "the `profile` argument",
			wantErr:    []string{`profile "prod" has no token`, `"cli_token"`, filepath.Join(".anyscale", "tokens", "prod.json")},
			notWantErr: []string{"file-token"},
		},
		{
			name:       "custom environment takes the host from the token file",
			configYAML: strPtr(profileConfigYAML("local", "staging", false)),
			tokenFiles: map[string]string{"local": prodTokenFileJSON("local-token", "http://localhost:8080")},
			explicit:   "local", explicitSource: "the `profile` argument",
			wantName: "local", wantToken: "local-token", wantHost: "http://localhost:8080",
		},
		{
			// The file's host is a value read from a file, so it is not repeated;
			// the built-in environment's name and host are fixed strings.
			name:       "built-in environment with a different host in the token file is an error",
			configYAML: strPtr(profileConfigYAML("prod", "aws-production", false)),
			tokenFiles: map[string]string{"prod": prodTokenFileJSON("prod-token", "https://console.azure.anyscale.com")},
			explicit:   "prod", explicitSource: "the `profile` argument",
			wantErr:    []string{"aws-production", "https://console.anyscale.com", filepath.Join(".anyscale", "tokens", "prod.json")},
			notWantErr: []string{"console.azure.anyscale.com"},
		},
		{
			name:       "a host with a path is not an origin, and is not echoed",
			configYAML: strPtr(profileConfigYAML("local", "staging", false)),
			tokenFiles: map[string]string{"local": prodTokenFileJSON("local-token", "https://example.invalid/api")},
			explicit:   "local", explicitSource: "the `profile` argument",
			wantErr:    []string{"is not a valid API host", filepath.Join(".anyscale", "tokens", "local.json")},
			notWantErr: []string{"example.invalid"},
		},
		{
			name:       "plain http is only allowed for a loopback host, and is not echoed",
			configYAML: strPtr(profileConfigYAML("local", "staging", false)),
			tokenFiles: map[string]string{"local": prodTokenFileJSON("local-token", "http://example.invalid")},
			explicit:   "local", explicitSource: "the `profile` argument",
			wantErr:    []string{"is not a valid API host"},
			notWantErr: []string{"example.invalid"},
		},
		{
			name:       "a host carrying credentials is not an origin, and is not echoed",
			configYAML: strPtr(profileConfigYAML("local", "staging", false)),
			tokenFiles: map[string]string{"local": prodTokenFileJSON("local-token", "https://user:sk_live_secret@example.invalid")},
			explicit:   "local", explicitSource: "the `profile` argument",
			wantErr:    []string{"is not a valid API host", filepath.Join(".anyscale", "tokens", "local.json")},
			notWantErr: []string{"sk_live_secret", "user:"},
		},
		{
			name:       "malformed YAML",
			configYAML: strPtr("profiles: [}\n"),
			explicit:   "prod", explicitSource: "the `profile` argument",
			wantErr: []string{"not valid", filepath.Join(".anyscale", "config.yaml")},
		},
		{
			// yaml.v3 quotes the duplicated key in its error, and a key pasted
			// into this file can be a token, so only the problem is named.
			name: "duplicate key is named but not echoed",
			configYAML: strPtr("profiles:\n" +
				"  prod:\n    environment: aws-production\n" +
				"  sk_live_secret_key:\n    environment: aws-production\n" +
				"  sk_live_secret_key:\n    environment: aws-production\n"),
			explicit: "prod", explicitSource: "the `profile` argument",
			wantErr:    []string{"duplicate key", filepath.Join(".anyscale", "config.yaml")},
			notWantErr: []string{"sk_live_secret_key"},
		},
		{
			name:       "config that is not a mapping",
			configYAML: strPtr("- a list\n"),
			wantErr:    []string{"must be a mapping"},
		},
		{
			name:       "profile without an environment",
			configYAML: strPtr("profiles:\n  prod:\n    org: example\n"),
			explicit:   "prod", explicitSource: "the `profile` argument",
			wantErr: []string{`profile "prod" has no 'environment'`},
		},
		{
			name:       "malformed token JSON",
			configYAML: strPtr(profileConfigYAML("prod", "aws-production", false)),
			tokenFiles: map[string]string{"prod": `{"cli_token": "prod-token",`},
			explicit:   "prod", explicitSource: "the `profile` argument",
			wantErr:    []string{"not valid JSON", filepath.Join(".anyscale", "tokens", "prod.json")},
			notWantErr: []string{"prod-token"},
		},
		{
			name:       "token file with non-string fields",
			configYAML: strPtr(profileConfigYAML("prod", "aws-production", false)),
			tokenFiles: map[string]string{"prod": `{"cli_token": 123, "host": "https://console.anyscale.com"}`},
			explicit:   "prod", explicitSource: "the `profile` argument",
			wantErr: []string{"must hold the strings 'cli_token' and 'host'"},
		},
		{
			// The CLI's save_profile preserves anchors, aliases and unknown keys;
			// a file carrying them must still resolve.
			name: "anchors, aliases and unknown keys are accepted",
			configYAML: strPtr("profiles:\n" +
				"  base: &base\n    environment: aws-production\n    future_key: kept\n" +
				"  prod: *base\n" +
				"default_profile: prod\n"),
			tokenFiles: map[string]string{"prod": prodTokenFileJSON("prod-token", "https://console.anyscale.com")},
			wantName:   "prod", wantToken: "prod-token", wantHost: "https://console.anyscale.com",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			home := isolateProfileEnv(t)
			for key, value := range tc.env {
				t.Setenv(key, value)
			}
			if tc.configYAML != nil {
				writeProfileFileUnder(t, home, ".anyscale/config.yaml", *tc.configYAML)
			}
			if tc.credentialsJSON != nil {
				writeProfileFileUnder(t, home, ".anyscale/credentials.json", *tc.credentialsJSON)
			}
			for name, content := range tc.tokenFiles {
				writeProfileFileUnder(t, home, ".anyscale/tokens/"+name+".json", content)
			}

			selection, err := resolveProfile(context.Background(), tc.explicit, tc.explicitSource)

			if len(tc.wantErr) > 0 {
				if err == nil {
					t.Fatalf("want an error mentioning %v, got selection %+v", tc.wantErr, selection)
				}
				for _, want := range tc.wantErr {
					if !strings.Contains(err.Error(), want) {
						t.Errorf("error should mention %q, got: %s", want, err)
					}
				}
				for _, unwanted := range tc.notWantErr {
					if strings.Contains(err.Error(), unwanted) {
						t.Errorf("error must not echo %q, got: %s", unwanted, err)
					}
				}
				return
			}

			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if tc.wantName == "" {
				if selection != nil {
					t.Fatalf("want no profile selection, got %+v", selection)
				}
				return
			}
			if selection == nil {
				t.Fatal("want a profile selection, got nil")
			}
			if selection.Name != tc.wantName || selection.Token != tc.wantToken || selection.Host != tc.wantHost {
				t.Errorf("selection = %+v, want name %q token %q host %q", selection, tc.wantName, tc.wantToken, tc.wantHost)
			}
			if tc.wantTokenSourceContains != "" && !strings.Contains(selection.TokenSource, tc.wantTokenSourceContains) {
				t.Errorf("token source = %q, want it to mention %q", selection.TokenSource, tc.wantTokenSourceContains)
			}
		})
	}
}

// setupPinTestProfiles writes a config.yaml whose default profile is b, with
// a and b defined, and their token files under home.
func setupPinTestProfiles(t *testing.T, home string) {
	t.Helper()
	writeProfileFileUnder(t, home, ".anyscale/config.yaml", "profiles:\n"+
		"  a:\n    environment: aws-production\n"+
		"  b:\n    environment: aws-production\n"+
		"default_profile: b\n")
	writeProfileFileUnder(t, home, ".anyscale/tokens/a.json", prodTokenFileJSON("a-token", "https://console.anyscale.com"))
	writeProfileFileUnder(t, home, ".anyscale/tokens/b.json", prodTokenFileJSON("b-token", "https://console.anyscale.com"))
}

// A valid pin selects its profile, ahead of default_profile, and a pin the
// provider cannot accept is an error rather than "no pin". With default_profile
// set to b, no row may silently authenticate as b: valid pins and rows that
// reach a valid ancestor pin select profile a, and every other row errors with
// a path, a problem and a fix, never echoing the pin's content.
func TestResolveProfile_BadPinsDoNotFallBackToDefault(t *testing.T) {
	const (
		defaultToken = "b-token"
		// Token-like, and not a valid profile name: a bad pin may hold a pasted
		// token, so no error may repeat it.
		pinToken = "eyJhbGciOiJIUzI1NiJ9.payload.signature"
	)

	type pinCase struct {
		name                  string
		setup                 func(t *testing.T, root string) (chdirTo, pinPath string, afterChdir func(*testing.T))
		wantErr               []string
		notWantErr            []string
		wantProfile           string
		needsPermissionDenial bool
		needsSymlinks         bool
	}

	mkWork := func(t *testing.T, root string) string {
		t.Helper()
		dir := filepath.Join(root, "work")
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		return dir
	}
	// ancestorPin writes a valid pin above workdir and returns its path; a
	// skipped entry in workdir must let the walk reach it.
	ancestorPin := func(t *testing.T, root string) string {
		t.Helper()
		writeProfileFileUnder(t, root, ".anyscale/profile", "a\n")
		return filepath.Join(root, ".anyscale", "profile")
	}

	cases := []pinCase{
		{
			name: "a plain valid pin selects profile a",
			setup: func(t *testing.T, root string) (string, string, func(*testing.T)) {
				work := mkWork(t, root)
				writeProfileFileUnder(t, work, ".anyscale/profile", "a\n")
				return work, filepath.Join(work, ".anyscale", "profile"), nil
			},
			wantProfile: "a",
		},
		{
			name: "a valid pin with a leading UTF-8 BOM selects profile a",
			setup: func(t *testing.T, root string) (string, string, func(*testing.T)) {
				work := mkWork(t, root)
				writeProfileFileUnder(t, work, ".anyscale/profile", "\xef\xbb\xbfa\n")
				return work, filepath.Join(work, ".anyscale", "profile"), nil
			},
			wantProfile: "a",
		},
		{
			name: "a valid pin of exactly 256 bytes selects profile a",
			setup: func(t *testing.T, root string) (string, string, func(*testing.T)) {
				work := mkWork(t, root)
				writeProfileFileUnder(t, work, ".anyscale/profile", "a"+strings.Repeat(" ", 255))
				return work, filepath.Join(work, ".anyscale", "profile"), nil
			},
			wantProfile: "a",
		},
		{
			name: "a pin larger than 256 bytes is an error and is not echoed",
			setup: func(t *testing.T, root string) (string, string, func(*testing.T)) {
				work := mkWork(t, root)
				writeProfileFileUnder(t, work, ".anyscale/profile", pinToken+strings.Repeat(" ", 300))
				return work, filepath.Join(work, ".anyscale", "profile"), nil
			},
			wantErr:    []string{"is larger than 256 bytes"},
			notWantErr: []string{pinToken},
		},
		{
			name: "a 257-byte pin with valid content is larger than 256 bytes",
			setup: func(t *testing.T, root string) (string, string, func(*testing.T)) {
				work := mkWork(t, root)
				writeProfileFileUnder(t, work, ".anyscale/profile", "a"+strings.Repeat(" ", 256))
				return work, filepath.Join(work, ".anyscale", "profile"), nil
			},
			wantErr: []string{"is larger than 256 bytes"},
		},
		{
			name: "a symlinked pin is an error",
			setup: func(t *testing.T, root string) (string, string, func(*testing.T)) {
				work := mkWork(t, root)
				target := filepath.Join(work, "pin-target")
				if err := os.WriteFile(target, []byte("a\n"), 0o600); err != nil {
					t.Fatal(err)
				}
				if err := os.MkdirAll(filepath.Join(work, ".anyscale"), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(target, filepath.Join(work, ".anyscale", "profile")); err != nil {
					t.Skipf("symlinks unavailable: %v", err)
				}
				return work, filepath.Join(work, ".anyscale", "profile"), nil
			},
			wantErr:       []string{"is a symbolic link"},
			needsSymlinks: true,
		},
		{
			name: "a symlinked .anyscale folder is an error",
			setup: func(t *testing.T, root string) (string, string, func(*testing.T)) {
				work := mkWork(t, root)
				realDir := filepath.Join(work, "real-anyscale")
				writeProfileFileUnder(t, realDir, "profile", "a\n")
				if err := os.Symlink(realDir, filepath.Join(work, ".anyscale")); err != nil {
					t.Skipf("symlinks unavailable: %v", err)
				}
				return work, filepath.Join(work, ".anyscale", "profile"), nil
			},
			wantErr:       []string{"is a symbolic link"},
			needsSymlinks: true,
		},
		{
			name: "a symlinked .anyscale folder with another user's pin is an error",
			setup: func(t *testing.T, root string) (string, string, func(*testing.T)) {
				work := mkWork(t, root)
				realDir := filepath.Join(work, "real-anyscale")
				writeProfileFileUnder(t, realDir, "profile", "a\n")
				if err := os.Symlink(realDir, filepath.Join(work, ".anyscale")); err != nil {
					t.Skipf("symlinks unavailable: %v", err)
				}
				pinPath := filepath.Join(work, ".anyscale", "profile")
				orig := pinOwnedByUser
				t.Cleanup(func() { pinOwnedByUser = orig })
				pinOwnedByUser = func(path string, info os.FileInfo) bool {
					if path == pinPath {
						return false
					}
					return orig(path, info)
				}
				return work, pinPath, nil
			},
			wantErr:       []string{"is a symbolic link"},
			needsSymlinks: true,
		},
		{
			name: "a symlinked .anyscale folder owned by another user with a pin and no other pin above it is an error",
			setup: func(t *testing.T, root string) (string, string, func(*testing.T)) {
				work := mkWork(t, root)
				realDir := filepath.Join(work, "real-anyscale")
				writeProfileFileUnder(t, realDir, "profile", pinToken+"\n")
				if err := os.Symlink(realDir, filepath.Join(work, ".anyscale")); err != nil {
					t.Skipf("symlinks unavailable: %v", err)
				}
				foreignFolder := filepath.Join(work, ".anyscale")
				orig := pinOwnedByUser
				t.Cleanup(func() { pinOwnedByUser = orig })
				pinOwnedByUser = func(path string, info os.FileInfo) bool {
					if path == foreignFolder {
						return false
					}
					return orig(path, info)
				}
				return work, filepath.Join(foreignFolder, "profile"), nil
			},
			wantErr:       []string{"is a symbolic link"},
			notWantErr:    []string{pinToken},
			needsSymlinks: true,
		},
		{
			name: "a symlinked .anyscale folder owned by another user with no pin is skipped and profile a is selected from the ancestor pin",
			setup: func(t *testing.T, root string) (string, string, func(*testing.T)) {
				pin := ancestorPin(t, root)
				work := mkWork(t, root)
				realDir := filepath.Join(work, "real-anyscale")
				if err := os.MkdirAll(realDir, 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(realDir, filepath.Join(work, ".anyscale")); err != nil {
					t.Skipf("symlinks unavailable: %v", err)
				}
				foreignFolder := filepath.Join(work, ".anyscale")
				orig := pinOwnedByUser
				t.Cleanup(func() { pinOwnedByUser = orig })
				pinOwnedByUser = func(path string, info os.FileInfo) bool {
					if path == foreignFolder {
						return false
					}
					return orig(path, info)
				}
				return work, pin, nil
			},
			wantProfile:   "a",
			needsSymlinks: true,
		},
		{
			name: "a pin that is not a regular file is an error",
			setup: func(t *testing.T, root string) (string, string, func(*testing.T)) {
				work := mkWork(t, root)
				if err := os.MkdirAll(filepath.Join(work, ".anyscale", "profile"), 0o700); err != nil {
					t.Fatal(err)
				}
				return work, filepath.Join(work, ".anyscale", "profile"), nil
			},
			wantErr: []string{"is not a regular file"},
		},
		{
			name: "a pin that is not UTF-8 is an error and is not echoed",
			setup: func(t *testing.T, root string) (string, string, func(*testing.T)) {
				work := mkWork(t, root)
				writeProfileFileUnder(t, work, ".anyscale/profile", string([]byte{0xff, 0xfe})+pinToken)
				return work, filepath.Join(work, ".anyscale", "profile"), nil
			},
			wantErr:    []string{"is not UTF-8 text"},
			notWantErr: []string{pinToken},
		},
		{
			name: "a pin that is not one valid profile name is an error and is not echoed",
			setup: func(t *testing.T, root string) (string, string, func(*testing.T)) {
				work := mkWork(t, root)
				writeProfileFileUnder(t, work, ".anyscale/profile", "  "+pinToken+"\n")
				return work, filepath.Join(work, ".anyscale", "profile"), nil
			},
			wantErr:    []string{"does not hold one profile name"},
			notWantErr: []string{pinToken},
		},
		{
			name: "only one leading BOM is stripped",
			setup: func(t *testing.T, root string) (string, string, func(*testing.T)) {
				work := mkWork(t, root)
				writeProfileFileUnder(t, work, ".anyscale/profile", "\xef\xbb\xbf\xef\xbb\xbfa\n")
				return work, filepath.Join(work, ".anyscale", "profile"), nil
			},
			wantErr: []string{"does not hold one profile name"},
		},
		{
			name: "an lstat failure other than missing or not-a-directory is an error",
			setup: func(t *testing.T, root string) (string, string, func(*testing.T)) {
				work := mkWork(t, root)
				// A self-referencing .anyscale symlink makes the pin's lstat fail
				// with ELOOP, which is not one of the skipped conditions.
				if err := os.Symlink(".anyscale", filepath.Join(work, ".anyscale")); err != nil {
					t.Skipf("symlinks unavailable: %v", err)
				}
				return work, filepath.Join(work, ".anyscale", "profile"), nil
			},
			wantErr:       []string{"could not be read"},
			needsSymlinks: true,
		},
		{
			name: "an unsearchable .anyscale folder on the pin's lstat is an error",
			setup: func(t *testing.T, root string) (string, string, func(*testing.T)) {
				work := mkWork(t, root)
				writeProfileFileUnder(t, work, ".anyscale/profile", "a\n")
				folder := filepath.Join(work, ".anyscale")
				if err := os.Chmod(folder, 0); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = os.Chmod(folder, 0o700) })
				return work, filepath.Join(work, ".anyscale", "profile"), nil
			},
			wantErr:               []string{"could not be read"},
			needsPermissionDenial: true,
		},
		{
			name: "permission denied on the .anyscale folder is skipped and profile a is selected from the ancestor pin",
			setup: func(t *testing.T, root string) (string, string, func(*testing.T)) {
				pin := ancestorPin(t, root)
				work := mkWork(t, root)
				child := filepath.Join(work, "child")
				if err := os.MkdirAll(child, 0o700); err != nil {
					t.Fatal(err)
				}
				return child, pin, func(t *testing.T) {
					t.Helper()
					if err := os.Chmod(work, 0); err != nil {
						t.Fatal(err)
					}
					t.Cleanup(func() { _ = os.Chmod(work, 0o700) })
				}
			},
			wantProfile:           "a",
			needsPermissionDenial: true,
		},
		{
			name: ".anyscale that is not a directory is skipped and profile a is selected from the ancestor pin",
			setup: func(t *testing.T, root string) (string, string, func(*testing.T)) {
				pin := ancestorPin(t, root)
				work := mkWork(t, root)
				if err := os.WriteFile(filepath.Join(work, ".anyscale"), []byte("not a directory\n"), 0o600); err != nil {
					t.Fatal(err)
				}
				return work, pin, nil
			},
			wantProfile: "a",
		},
		{
			name: "an .anyscale folder owned by another user with a visible pin is an error",
			setup: func(t *testing.T, root string) (string, string, func(*testing.T)) {
				ancestorPin(t, root)
				work := mkWork(t, root)
				writeProfileFileUnder(t, work, ".anyscale/profile", pinToken+"\n")
				foreignFolder := filepath.Join(work, ".anyscale")
				foreignPin := filepath.Join(foreignFolder, "profile")
				orig := pinOwnedByUser
				t.Cleanup(func() { pinOwnedByUser = orig })
				pinOwnedByUser = func(path string, info os.FileInfo) bool {
					if path == foreignFolder {
						return false
					}
					return orig(path, info)
				}
				return work, foreignPin, nil
			},
			wantErr:    []string{"owned by another user", "Change its owner"},
			notWantErr: []string{pinToken},
		},
		{
			name: "an .anyscale folder owned by another user with no pin is skipped and profile a is selected from the ancestor pin",
			setup: func(t *testing.T, root string) (string, string, func(*testing.T)) {
				pin := ancestorPin(t, root)
				work := mkWork(t, root)
				if err := os.MkdirAll(filepath.Join(work, ".anyscale"), 0o700); err != nil {
					t.Fatal(err)
				}
				foreignFolder := filepath.Join(work, ".anyscale")
				orig := pinOwnedByUser
				t.Cleanup(func() { pinOwnedByUser = orig })
				pinOwnedByUser = func(path string, info os.FileInfo) bool {
					if path == foreignFolder {
						return false
					}
					return orig(path, info)
				}
				return work, pin, nil
			},
			wantProfile: "a",
		},
		{
			name: "an .anyscale folder owned by another user that cannot be searched is skipped and profile a is selected from the ancestor pin",
			setup: func(t *testing.T, root string) (string, string, func(*testing.T)) {
				pin := ancestorPin(t, root)
				work := mkWork(t, root)
				foreignFolder := filepath.Join(work, ".anyscale")
				if err := os.MkdirAll(foreignFolder, 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.Chmod(foreignFolder, 0); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = os.Chmod(foreignFolder, 0o700) })
				orig := pinOwnedByUser
				t.Cleanup(func() { pinOwnedByUser = orig })
				pinOwnedByUser = func(path string, info os.FileInfo) bool {
					if path == foreignFolder {
						return false
					}
					return orig(path, info)
				}
				return work, pin, nil
			},
			wantProfile:           "a",
			needsPermissionDenial: true,
		},
		{
			name: "a pin owned by another user is an error",
			setup: func(t *testing.T, root string) (string, string, func(*testing.T)) {
				ancestorPin(t, root)
				work := mkWork(t, root)
				writeProfileFileUnder(t, work, ".anyscale/profile", pinToken+"\n")
				foreignPin := filepath.Join(work, ".anyscale", "profile")
				orig := pinOwnedByUser
				t.Cleanup(func() { pinOwnedByUser = orig })
				pinOwnedByUser = func(path string, info os.FileInfo) bool {
					if path == foreignPin {
						return false
					}
					return orig(path, info)
				}
				return work, foreignPin, nil
			},
			wantErr:    []string{"owned by another user", "Change its owner"},
			notWantErr: []string{pinToken, "does not read profile pins yet"},
		},
		{
			name: "a pin owned by another user with no other pin above it is an error",
			setup: func(t *testing.T, root string) (string, string, func(*testing.T)) {
				work := mkWork(t, root)
				writeProfileFileUnder(t, work, ".anyscale/profile", pinToken+"\n")
				foreignPin := filepath.Join(work, ".anyscale", "profile")
				orig := pinOwnedByUser
				t.Cleanup(func() { pinOwnedByUser = orig })
				pinOwnedByUser = func(path string, info os.FileInfo) bool {
					if path == foreignPin {
						return false
					}
					return orig(path, info)
				}
				return work, foreignPin, nil
			},
			wantErr:    []string{"owned by another user", "Change its owner"},
			notWantErr: []string{pinToken},
		},
		{
			name: "a pin owned by another user is never opened",
			setup: func(t *testing.T, root string) (string, string, func(*testing.T)) {
				work := mkWork(t, root)
				writeProfileFileUnder(t, work, ".anyscale/profile", "a\n")
				pinPath := filepath.Join(work, ".anyscale", "profile")
				if err := os.Chmod(pinPath, 0); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = os.Chmod(pinPath, 0o600) })
				orig := pinOwnedByUser
				t.Cleanup(func() { pinOwnedByUser = orig })
				pinOwnedByUser = func(path string, info os.FileInfo) bool {
					if path == pinPath {
						return false
					}
					return orig(path, info)
				}
				return work, pinPath, nil
			},
			wantErr:               []string{"owned by another user", "Change its owner"},
			notWantErr:            []string{"could not be read", "permission denied"},
			needsPermissionDenial: true,
		},
		{
			name: "a symlinked pin owned by another user is an error",
			setup: func(t *testing.T, root string) (string, string, func(*testing.T)) {
				ancestorPin(t, root)
				work := mkWork(t, root)
				target := filepath.Join(work, "pin-target")
				if err := os.WriteFile(target, []byte(pinToken+"\n"), 0o600); err != nil {
					t.Fatal(err)
				}
				if err := os.MkdirAll(filepath.Join(work, ".anyscale"), 0o700); err != nil {
					t.Fatal(err)
				}
				foreignPin := filepath.Join(work, ".anyscale", "profile")
				if err := os.Symlink(target, foreignPin); err != nil {
					t.Skipf("symlinks unavailable: %v", err)
				}
				orig := pinOwnedByUser
				t.Cleanup(func() { pinOwnedByUser = orig })
				pinOwnedByUser = func(path string, info os.FileInfo) bool {
					if path == foreignPin {
						return false
					}
					return orig(path, info)
				}
				return work, foreignPin, nil
			},
			wantErr:       []string{"owned by another user", "Change its owner"},
			notWantErr:    []string{pinToken, "does not read profile pins yet", "is a symbolic link"},
			needsSymlinks: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if tc.needsPermissionDenial && !permissionBitsDenyAccess() {
				t.Skip("permission bits cannot deny access here")
			}
			if tc.needsSymlinks && runtime.GOOS == "windows" {
				t.Skip("creating symlinks needs a privilege on Windows")
			}
			home := isolateProfileEnv(t)
			setupPinTestProfiles(t, home)

			root := t.TempDir()
			physicalRoot, err := filepath.EvalSymlinks(root)
			if err != nil {
				t.Fatal(err)
			}
			chdirTo, pinPath, afterChdir := tc.setup(t, physicalRoot)
			t.Chdir(chdirTo)
			if afterChdir != nil {
				afterChdir(t)
			}

			selection, err := resolveProfile(context.Background(), "", "")
			if selection != nil && selection.Token == defaultToken {
				t.Fatalf("resolved the default profile %q; a pin case must never silently use it", defaultToken)
			}
			if tc.wantProfile != "" {
				if err != nil {
					t.Fatalf("want profile %q selected, got error: %v", tc.wantProfile, err)
				}
				if selection == nil || selection.Name != tc.wantProfile {
					t.Fatalf("selection = %+v, want profile %q", selection, tc.wantProfile)
				}
				if selection.Token != tc.wantProfile+"-token" {
					t.Fatalf("token = %q, want profile %q's token", selection.Token, tc.wantProfile)
				}
				if selection.SelectedBy != "the profile pin "+pinPath {
					t.Errorf("SelectedBy = %q, want the profile pin %s", selection.SelectedBy, pinPath)
				}
				return
			}
			if err == nil {
				t.Fatalf("want an error naming %s, got selection %+v", pinPath, selection)
			}
			if selection != nil {
				t.Fatalf("want no profile selection alongside an error, got %+v", selection)
			}
			// Every error names the path and the fix.
			wants := append([]string{pinPath, "ANYSCALE_PROFILE", "ANYSCALE_CLI_TOKEN"}, tc.wantErr...)
			for _, want := range wants {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("error should mention %q, got: %s", want, err)
				}
			}
			for _, unwanted := range append([]string{pinToken, defaultToken}, tc.notWantErr...) {
				if strings.Contains(err.Error(), unwanted) {
					t.Errorf("error must not echo %q, got: %s", unwanted, err)
				}
			}
		})
	}
}

// A working directory reached through a symlinked directory has $PWD naming
// the alias. The walk must start from the physical directory, as the CLI's
// os.getcwd does, so a pin above the physical directory is found.
func TestResolveProfile_PinAboveSymlinkedWorkingDirectory(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("creating symlinks needs a privilege on Windows")
	}
	home := isolateProfileEnv(t)
	setupPinTestProfiles(t, home)

	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	physical := filepath.Join(root, "target", "sub")
	if err := os.MkdirAll(physical, 0o700); err != nil {
		t.Fatal(err)
	}
	pinPath := filepath.Join(root, "target", ".anyscale", "profile")
	writeProfileFileUnder(t, filepath.Join(root, "target"), ".anyscale/profile", "a\n")
	alias := filepath.Join(root, "alias")
	if err := os.Symlink(physical, alias); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}

	t.Chdir(alias)
	// Make sure $PWD names the alias, so os.Getwd would have returned it.
	t.Setenv("PWD", alias)

	selection, err := resolveProfile(context.Background(), "", "")
	if err != nil {
		t.Fatalf("want profile a from the pin at %s, got error: %v", pinPath, err)
	}
	if selection == nil || selection.Name != "a" || selection.Token != "a-token" || selection.Host != "https://console.anyscale.com" {
		t.Fatalf("selection = %+v, want profile a with its token and host", selection)
	}
	if selection.SelectedBy != "the profile pin "+pinPath {
		t.Errorf("SelectedBy = %q, want the profile pin %s", selection.SelectedBy, pinPath)
	}
}

// $HOME may itself be a symlink while the working directory is physically
// under the real home. The home folder's own .anyscale/profile is the CLI's
// config folder, not a project pin, so it must be skipped via the resolved
// home path.
func TestResolveProfile_SkipsProfileInSymlinkedHome(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("creating symlinks needs a privilege on Windows")
	}
	home := isolateProfileEnv(t)
	setupPinTestProfiles(t, home)
	writeProfileFileUnder(t, home, ".anyscale/profile", "a\n")

	alias := filepath.Join(t.TempDir(), "home-alias")
	if err := os.Symlink(home, alias); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	t.Setenv("HOME", alias)
	t.Setenv("USERPROFILE", alias)
	realHome, err := filepath.EvalSymlinks(home)
	if err != nil {
		t.Fatal(err)
	}
	workdir := filepath.Join(realHome, "project")
	if err := os.MkdirAll(workdir, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Chdir(workdir)

	selection, err := resolveProfile(context.Background(), "", "")
	if err != nil {
		t.Fatalf("the profile file in the real home must be skipped, got: %v", err)
	}
	if selection == nil || selection.Name != "b" || selection.Token != "b-token" {
		t.Fatalf("selection = %+v, want the default profile b with token b-token", selection)
	}
}

// A relative HOME is anchored to the physical working directory, so the home
// folder's own .anyscale/profile is skipped just like an absolute HOME.
func TestResolveProfile_RelativeHomeIsSkipped(t *testing.T) {
	t.Run("HOME=. from the home folder", func(t *testing.T) {
		isolateProfileEnv(t)
		home, err := filepath.EvalSymlinks(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		setupPinTestProfiles(t, home)
		writePinAt(t, home, "a")
		t.Chdir(home)
		t.Setenv("HOME", ".")
		t.Setenv("USERPROFILE", ".")

		selection, err := resolveProfile(context.Background(), "", "")
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if selection == nil || selection.Name != "b" || selection.Token != "b-token" {
			t.Fatalf("selection = %+v, want the default profile b", selection)
		}
	})

	t.Run("HOME=.. from a subfolder", func(t *testing.T) {
		isolateProfileEnv(t)
		home, err := filepath.EvalSymlinks(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		setupPinTestProfiles(t, home)
		writePinAt(t, home, "a")
		sub := filepath.Join(home, "sub")
		if err := os.MkdirAll(sub, 0o700); err != nil {
			t.Fatal(err)
		}
		t.Chdir(sub)
		t.Setenv("HOME", "..")
		t.Setenv("USERPROFILE", "..")

		selection, err := resolveProfile(context.Background(), "", "")
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if selection == nil || selection.Name != "b" || selection.Token != "b-token" {
			t.Fatalf("selection = %+v, want the default profile b", selection)
		}
	})
}

// Token-file errors name what selected the profile and give advice that
// matches the profile's environment.
func TestResolveProfile_TokenFileErrorsNameSelectedBy(t *testing.T) {
	setup := func(t *testing.T, configYAML string, tokenFiles map[string]string) (home, pinPath string) {
		t.Helper()
		home = isolateProfileEnv(t)
		writeProfileFileUnder(t, home, ".anyscale/config.yaml", configYAML)
		for name, content := range tokenFiles {
			writeProfileFileUnder(t, home, ".anyscale/tokens/"+name+".json", content)
		}
		root, err := filepath.EvalSymlinks(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		return home, writePinAt(t, root, "prod")
	}

	t.Run("malformed token file with a pin", func(t *testing.T) {
		_, pinPath := setup(t, profileConfigYAML("prod", "aws-production", false),
			map[string]string{"prod": `{"cli_token": "sk_live_token_value"`})
		t.Chdir(filepath.Dir(filepath.Dir(pinPath)))

		_, err := resolveProfile(context.Background(), "", "")
		if err == nil {
			t.Fatal("want an error for a malformed token file")
		}
		for _, want := range []string{"not valid JSON", "selected by the profile pin " + pinPath, "ANYSCALE_TOKEN__PROD", "remove it and set"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("error should mention %q, got: %s", want, err)
			}
		}
		if strings.Contains(err.Error(), "sk_live_token_value") {
			t.Errorf("error must not echo token-file content, got: %s", err)
		}
	})

	t.Run("unreadable token file with a pin", func(t *testing.T) {
		if !permissionBitsDenyAccess() {
			t.Skip("permission bits cannot deny access here")
		}
		home, pinPath := setup(t, profileConfigYAML("prod", "aws-production", false),
			map[string]string{"prod": prodTokenFileJSON("secret-token", "https://console.anyscale.com")})
		tokenFile := filepath.Join(home, ".anyscale/tokens/prod.json")
		if err := os.Chmod(tokenFile, 0); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(tokenFile, 0o600) })
		t.Chdir(filepath.Dir(filepath.Dir(pinPath)))

		_, err := resolveProfile(context.Background(), "", "")
		if err == nil {
			t.Fatal("want an error for an unreadable token file")
		}
		for _, want := range []string{"could not be read", "selected by the profile pin " + pinPath, "ANYSCALE_TOKEN__PROD", "remove it and set"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("error should mention %q, got: %s", want, err)
			}
		}
		if strings.Contains(err.Error(), "secret-token") {
			t.Errorf("error must not echo the token, got: %s", err)
		}
	})

	t.Run("custom environment invalid host does not offer the token variable", func(t *testing.T) {
		_, pinPath := setup(t, profileConfigYAML("prod", "staging", false),
			map[string]string{"prod": prodTokenFileJSON("prod-token", "https://example.invalid/api")})
		t.Chdir(filepath.Dir(filepath.Dir(pinPath)))

		_, err := resolveProfile(context.Background(), "", "")
		if err == nil {
			t.Fatal("want an invalid-host error")
		}
		for _, want := range []string{"is not a valid API host", "selected by the profile pin " + pinPath, "Fix that file."} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("error should mention %q, got: %s", want, err)
			}
		}
		if strings.Contains(err.Error(), "ANYSCALE_TOKEN__") {
			t.Errorf("custom environment must not be offered the token variable, got: %s", err)
		}
		if strings.Contains(err.Error(), "example.invalid") {
			t.Errorf("error must not echo the host, got: %s", err)
		}
	})

	t.Run("custom environment missing file does not offer the token variable", func(t *testing.T) {
		_, pinPath := setup(t, profileConfigYAML("prod", "staging", false), nil)
		t.Chdir(filepath.Dir(filepath.Dir(pinPath)))
		t.Setenv(profileTokenEnvVar("prod"), "prod-token")

		_, err := resolveProfile(context.Background(), "", "")
		if err == nil {
			t.Fatal("want a missing-token-file error")
		}
		for _, want := range []string{"does not exist", "selected by the profile pin " + pinPath, "Create it"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("error should mention %q, got: %s", want, err)
			}
		}
		if strings.Contains(err.Error(), "ANYSCALE_TOKEN__") {
			t.Errorf("custom environment must not be offered the token variable, got: %s", err)
		}
	})

	t.Run("built-in environment invalid host offers its token variable", func(t *testing.T) {
		_, pinPath := setup(t, profileConfigYAML("prod", "aws-production", false),
			map[string]string{"prod": prodTokenFileJSON("prod-token", "https://example.invalid/api")})
		t.Chdir(filepath.Dir(filepath.Dir(pinPath)))

		_, err := resolveProfile(context.Background(), "", "")
		if err == nil {
			t.Fatal("want an invalid-host error")
		}
		for _, want := range []string{"is not a valid API host", "selected by the profile pin " + pinPath, "ANYSCALE_TOKEN__PROD", "remove it and set"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("error should mention %q, got: %s", want, err)
			}
		}
		if strings.Contains(err.Error(), "example.invalid") {
			t.Errorf("error must not echo the host, got: %s", err)
		}
	})
}

// ANYSCALE_TOKEN__<NAME> cannot bypass a broken token file, and removing a
// built-in environment's token file and setting the variable does work.
func TestResolveProfile_TokenEnvAndTokenFileAdvice(t *testing.T) {
	home := isolateProfileEnv(t)
	writeProfileFileUnder(t, home, ".anyscale/config.yaml", profileConfigYAML("prod", "aws-production", true))
	tokenPath := filepath.Join(home, ".anyscale/tokens/prod.json")
	writeProfileFileUnder(t, home, ".anyscale/tokens/prod.json", `{"cli_token": "sk_live_token_value"`)
	t.Setenv(profileTokenEnvVar("prod"), "env-token")

	_, err := resolveProfile(context.Background(), "", "")
	if err == nil {
		t.Fatal("want an error for a malformed token file even with the token variable set")
	}
	for _, want := range []string{"not valid JSON", "selected by the default_profile", "ANYSCALE_TOKEN__PROD"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error should mention %q, got: %s", want, err)
		}
	}
	if strings.Contains(err.Error(), "sk_live_token_value") {
		t.Errorf("error must not echo token-file content, got: %s", err)
	}

	if err := os.Remove(tokenPath); err != nil {
		t.Fatal(err)
	}
	selection, err := resolveProfile(context.Background(), "", "")
	if err != nil {
		t.Fatalf("removing the token file and setting the variable should work: %v", err)
	}
	if selection == nil || selection.Token != "env-token" || selection.Host != "https://console.anyscale.com" {
		t.Fatalf("selection = %+v, want the variable's token on the built-in host", selection)
	}
}

// Profile errors name what selected the profile, and custom environments are
// never offered ANYSCALE_TOKEN__<NAME> to bypass a token-file problem.
func TestResolveProfile_ProfileErrorsNameSourceAndTokenAdvice(t *testing.T) {
	const host = "https://console.anyscale.com"
	twoProfiles := "profiles:\n  my-prof:\n    environment: aws-production\n  my_prof:\n    environment: aws-production\n"
	cases := []struct {
		name       string
		config     string
		profile    string
		file       *string
		env        map[string]string
		noOptIn    bool
		unreadable bool
		builtin    bool
		want       []string
	}{
		{name: "undefined profile with no config file", profile: "prod", want: []string{"does not exist"}},
		{name: "two profiles sharing a token variable", config: twoProfiles, profile: "my-prof", env: map[string]string{"ANYSCALE_TOKEN__MY_PROF": "t"}, builtin: true, want: []string{"both map to", "ANYSCALE_TOKEN__MY_PROF"}},
		{name: "empty cli_token in a token file", config: profileConfigYAML("prod", "aws-production", false), profile: "prod", file: strPtr(prodTokenFileJSON("", host)), builtin: true, want: []string{"is empty", "ANYSCALE_TOKEN__PROD"}},
		{name: "token file refused for a built-in environment", config: profileConfigYAML("prod", "aws-production", false), profile: "prod", noOptIn: true, builtin: true, want: []string{"refusing to read"}},
		{name: "token file refused for a custom environment", config: profileConfigYAML("prod", "staging", false), profile: "prod", env: map[string]string{"ANYSCALE_TOKEN__PROD": "t"}, noOptIn: true, want: []string{"refusing to read"}},
		{name: "unreadable token file in a custom environment", config: profileConfigYAML("prod", "staging", false), profile: "prod", file: strPtr("{}"), unreadable: true, want: []string{"could not be read"}},
		{name: "malformed token JSON in a custom environment", config: profileConfigYAML("prod", "staging", false), profile: "prod", file: strPtr("{"), want: []string{"not valid JSON"}},
		{name: "token file is not an object in a built-in environment", config: profileConfigYAML("prod", "aws-production", false), profile: "prod", file: strPtr("[]"), builtin: true, want: []string{"must hold the strings", "ANYSCALE_TOKEN__PROD"}},
		{name: "token file is not an object in a custom environment", config: profileConfigYAML("prod", "staging", false), profile: "prod", file: strPtr("[]"), want: []string{"must hold the strings"}},
		{name: "token file fields have wrong types in a built-in environment", config: profileConfigYAML("prod", "aws-production", false), profile: "prod", file: strPtr(`{"cli_token": 1}`), builtin: true, want: []string{"must hold the strings", "ANYSCALE_TOKEN__PROD"}},
		{name: "token file fields have wrong types in a custom environment", config: profileConfigYAML("prod", "staging", false), profile: "prod", file: strPtr(`{"cli_token": 1}`), want: []string{"must hold the strings"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if tc.unreadable && !permissionBitsDenyAccess() {
				t.Skip("permission bits cannot deny access here")
			}
			home := isolateProfileEnv(t)
			if tc.config != "" {
				writeProfileFileUnder(t, home, ".anyscale/config.yaml", tc.config)
			}
			if tc.file != nil {
				writeProfileFileUnder(t, home, ".anyscale/tokens/"+tc.profile+".json", *tc.file)
			}
			if tc.unreadable {
				path := filepath.Join(home, ".anyscale", "tokens", tc.profile+".json")
				if err := os.Chmod(path, 0); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = os.Chmod(path, 0o600) })
			}
			for k, v := range tc.env {
				t.Setenv(k, v)
			}
			if tc.noOptIn {
				t.Setenv(realCredentialsOptInEnv, "")
			}

			_, err := resolveProfile(context.Background(), tc.profile, "the `profile` argument")
			if err == nil {
				t.Fatal("want an error")
			}
			wants := append([]string{"selected by the `profile` argument"}, tc.want...)
			for _, want := range wants {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("error should mention %q, got: %s", want, err)
				}
			}
			if !tc.builtin && strings.Contains(err.Error(), "ANYSCALE_TOKEN__") {
				t.Errorf("custom environment error must not offer ANYSCALE_TOKEN__<NAME>, got: %s", err)
			}
		})
	}
}

// With no token variable and no token file, the advice to set
// ANYSCALE_TOKEN__<NAME> is given only for a built-in environment; a custom
// environment needs its file for the host.
func TestResolveProfile_MissingTokenAdviceMatchesEnvironment(t *testing.T) {
	t.Run("custom environment does not offer the token variable", func(t *testing.T) {
		home := isolateProfileEnv(t)
		writeProfileFileUnder(t, home, ".anyscale/config.yaml", profileConfigYAML("local", "staging", false))
		root, err := filepath.EvalSymlinks(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		pinPath := writePinAt(t, root, "local")
		t.Chdir(root)

		_, err = resolveProfile(context.Background(), "", "")
		if err == nil {
			t.Fatal("want a missing-token error")
		}
		for _, want := range []string{`profile "local" has no token`, "selected by the profile pin " + pinPath, filepath.Join(home, ".anyscale", "tokens", "local.json"), "Create it"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("error should mention %q, got: %s", want, err)
			}
		}
		if strings.Contains(err.Error(), "ANYSCALE_TOKEN__") {
			t.Errorf("custom environment must not be offered the token variable, got: %s", err)
		}
	})

	t.Run("built-in environment still offers the token variable", func(t *testing.T) {
		home := isolateProfileEnv(t)
		writeProfileFileUnder(t, home, ".anyscale/config.yaml", profileConfigYAML("prod", "aws-production", false))
		root, err := filepath.EvalSymlinks(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		pinPath := writePinAt(t, root, "prod")
		t.Chdir(root)

		_, err = resolveProfile(context.Background(), "", "")
		if err == nil {
			t.Fatal("want a missing-token error")
		}
		for _, want := range []string{`profile "prod" has no token`, "selected by the profile pin " + pinPath, filepath.Join(home, ".anyscale", "tokens", "prod.json"), "Set ANYSCALE_TOKEN__PROD"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("error should mention %q, got: %s", want, err)
			}
		}
	})
}

// writePinAt writes a `.anyscale/profile` under dir and returns its path.
func writePinAt(t *testing.T, dir, name string) string {
	t.Helper()
	writeProfileFileUnder(t, dir, ".anyscale/profile", name+"\n")
	return filepath.Join(dir, ".anyscale", "profile")
}

// A valid pin selects its profile ahead of default_profile, and the nearest of
// two pins wins.
func TestResolveProfile_PinBeatsDefaultAndNearestWins(t *testing.T) {
	t.Run("a pin beats default_profile", func(t *testing.T) {
		home := isolateProfileEnv(t)
		setupPinTestProfiles(t, home)
		root, err := filepath.EvalSymlinks(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		pinPath := writePinAt(t, root, "a")
		t.Chdir(root)

		selection, err := resolveProfile(context.Background(), "", "")
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if selection == nil || selection.Name != "a" || selection.Token != "a-token" {
			t.Fatalf("selection = %+v, want profile a with token a-token", selection)
		}
		if selection.SelectedBy != "the profile pin "+pinPath {
			t.Errorf("SelectedBy = %q, want the profile pin %s", selection.SelectedBy, pinPath)
		}
	})

	t.Run("the nearest of two pins wins", func(t *testing.T) {
		home := isolateProfileEnv(t)
		setupPinTestProfiles(t, home)
		root, err := filepath.EvalSymlinks(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		writePinAt(t, root, "b")
		child := filepath.Join(root, "child")
		if err := os.MkdirAll(child, 0o700); err != nil {
			t.Fatal(err)
		}
		pinPath := writePinAt(t, child, "a")
		t.Chdir(child)

		selection, err := resolveProfile(context.Background(), "", "")
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if selection == nil || selection.Name != "a" || selection.Token != "a-token" {
			t.Fatalf("selection = %+v, want the nearest pin's profile a", selection)
		}
		if selection.SelectedBy != "the profile pin "+pinPath {
			t.Errorf("SelectedBy = %q, want the nearest pin %s", selection.SelectedBy, pinPath)
		}
	})
}

// An undefined pin is an error naming the pin, never a fallback to default_profile.
func TestResolveProfile_UndefinedPinIsAnError(t *testing.T) {
	home := isolateProfileEnv(t)
	setupPinTestProfiles(t, home)
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	pinPath := writePinAt(t, root, "missing")
	t.Chdir(root)

	selection, err := resolveProfile(context.Background(), "", "")
	if err == nil {
		t.Fatalf("want an error for an undefined pin, got selection %+v", selection)
	}
	if selection != nil {
		t.Fatalf("want no profile selection, got %+v", selection)
	}
	for _, want := range []string{`profile "missing"`, "selected by the profile pin " + pinPath, "does not define it"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error should mention %q, got: %s", want, err)
		}
	}
	for _, secret := range []string{"a-token", "b-token"} {
		if strings.Contains(err.Error(), secret) {
			t.Errorf("error must not echo a token, got: %s", err)
		}
	}
}

// Errors about a selected profile say what selected it.
func TestResolveProfile_PinErrorsNameSelectedBy(t *testing.T) {
	t.Run("missing token", func(t *testing.T) {
		home := isolateProfileEnv(t)
		setupPinTestProfiles(t, home)
		if err := os.Remove(filepath.Join(home, ".anyscale/tokens/a.json")); err != nil {
			t.Fatal(err)
		}
		root, err := filepath.EvalSymlinks(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		pinPath := writePinAt(t, root, "a")
		t.Chdir(root)

		_, err = resolveProfile(context.Background(), "", "")
		if err == nil {
			t.Fatal("want a missing-token error")
		}
		for _, want := range []string{`profile "a" has no token`, "selected by the profile pin " + pinPath, "ANYSCALE_TOKEN__A"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("error should mention %q, got: %s", want, err)
			}
		}
	})

	t.Run("built-in host mismatch", func(t *testing.T) {
		home := isolateProfileEnv(t)
		writeProfileFileUnder(t, home, ".anyscale/config.yaml", profileConfigYAML("a", "aws-production", false))
		writeProfileFileUnder(t, home, ".anyscale/tokens/a.json", prodTokenFileJSON("a-token", "https://console.azure.anyscale.com"))
		root, err := filepath.EvalSymlinks(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		pinPath := writePinAt(t, root, "a")
		t.Chdir(root)

		_, err = resolveProfile(context.Background(), "", "")
		if err == nil {
			t.Fatal("want a host-mismatch error")
		}
		for _, want := range []string{"selected by the profile pin " + pinPath, "aws-production", "records a different host"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("error should mention %q, got: %s", want, err)
			}
		}
	})
}

// token, the profile argument and ANYSCALE_PROFILE each resolve without reading
// a malformed pin.
func TestResolveProfile_ExplicitSourcesIgnoreMalformedPin(t *testing.T) {
	setup := func(t *testing.T) {
		t.Helper()
		home := isolateProfileEnv(t)
		writeProfileFileUnder(t, home, ".anyscale/config.yaml", profileConfigYAML("prod", "aws-production", false))
		writeProfileFileUnder(t, home, ".anyscale/tokens/prod.json", prodTokenFileJSON("prod-token", "https://console.anyscale.com"))
		root, err := filepath.EvalSymlinks(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		writePinAt(t, root, "sk_live.malformed")
		t.Chdir(root)
	}

	t.Run("token argument", func(t *testing.T) {
		setup(t)
		res, err := resolveCredentials(context.Background(), "cfg-token", "", "")
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if res.Token != "cfg-token" {
			t.Errorf("token = %q, want the configured token", res.Token)
		}
	})
	t.Run("profile argument", func(t *testing.T) {
		setup(t)
		res, err := resolveCredentials(context.Background(), "", "prod", "")
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if res.Token != "prod-token" {
			t.Errorf("token = %q, want the profile's token", res.Token)
		}
	})
	t.Run("ANYSCALE_PROFILE", func(t *testing.T) {
		setup(t)
		t.Setenv(profileEnvVar, "prod")
		res, err := resolveCredentials(context.Background(), "", "", "")
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if res.Token != "prod-token" {
			t.Errorf("token = %q, want the profile's token", res.Token)
		}
	})
}

// ANYSCALE_CLI_TOKEN wins over a pin and over default_profile, checked before
// config.yaml or any pin is read, and keeps the default host.
func TestResolveProfile_EnvTokenWinsOverPinsAndConfig(t *testing.T) {
	const envToken = "env-token"

	t.Run("with a valid pin", func(t *testing.T) {
		home := isolateProfileEnv(t)
		setupPinTestProfiles(t, home)
		root, err := filepath.EvalSymlinks(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		writePinAt(t, root, "a")
		t.Chdir(root)
		t.Setenv("ANYSCALE_CLI_TOKEN", envToken)

		res, err := resolveCredentials(context.Background(), "", "", "")
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if res.Token != envToken || res.APIURL != "https://console.anyscale.com" {
			t.Errorf("resolution = %+v, want env token on the default host", res)
		}
	})

	t.Run("with a malformed pin", func(t *testing.T) {
		home := isolateProfileEnv(t)
		setupPinTestProfiles(t, home)
		root, err := filepath.EvalSymlinks(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		writePinAt(t, root, "sk_live.malformed")
		t.Chdir(root)
		t.Setenv("ANYSCALE_CLI_TOKEN", envToken)

		res, err := resolveCredentials(context.Background(), "", "", "")
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if res.Token != envToken {
			t.Errorf("token = %q, want the environment token", res.Token)
		}
	})

	t.Run("with a malformed config", func(t *testing.T) {
		home := isolateProfileEnv(t)
		writeProfileFileUnder(t, home, ".anyscale/config.yaml", "profiles: [}\n")
		t.Setenv("ANYSCALE_CLI_TOKEN", envToken)

		res, err := resolveCredentials(context.Background(), "", "", "")
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if res.Token != envToken {
			t.Errorf("token = %q, want the environment token", res.Token)
		}
	})

	t.Run("keeps the default host when the ignored profile is azure-production", func(t *testing.T) {
		home := isolateProfileEnv(t)
		writeProfileFileUnder(t, home, ".anyscale/config.yaml",
			"profiles:\n  az:\n    environment: azure-production\ndefault_profile: az\n")
		writeProfileFileUnder(t, home, ".anyscale/tokens/az.json",
			prodTokenFileJSON("az-token", "https://console.azure.anyscale.com"))
		root, err := filepath.EvalSymlinks(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		writePinAt(t, root, "az")
		t.Chdir(root)
		t.Setenv("ANYSCALE_CLI_TOKEN", envToken)

		res, err := resolveCredentials(context.Background(), "", "", "")
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if res.Token != envToken || res.APIURL != "https://console.anyscale.com" {
			t.Errorf("resolution = %+v, want env token on the default AWS host", res)
		}
	})
}

// A pin is ignored when config.yaml is missing or defines no profile, so the
// credentials file applies.
func TestResolveProfile_PinIgnoredWithoutProfiles(t *testing.T) {
	cases := []struct {
		name       string
		configYAML *string
		pin        string
	}{
		{name: "config file missing with a valid pin", configYAML: nil, pin: "a"},
		{name: "config file missing with a bad pin", configYAML: nil, pin: "not a name!"},
		{name: "config defines no profiles with a valid pin", configYAML: strPtr("profiles: {}\n"), pin: "a"},
		{name: "config defines no profiles with a bad pin", configYAML: strPtr("profiles: {}\n"), pin: "not a name!"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			home := isolateProfileEnv(t)
			if tc.configYAML != nil {
				writeProfileFileUnder(t, home, ".anyscale/config.yaml", *tc.configYAML)
			}
			writeProfileFileUnder(t, home, ".anyscale/credentials.json", `{"cli_token": "file-token"}`)
			root, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			writePinAt(t, root, tc.pin)
			t.Chdir(root)

			res, err := resolveCredentials(context.Background(), "", "", "")
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if res.Token != "file-token" || res.TokenSource != tokenSourceFile {
				t.Errorf("resolution = %+v, want the credentials file token", res)
			}
		})
	}
}

// A pinned profile whose host disagrees with any of the four host settings is
// an error naming the pin and never repeating either host value.
func TestResolveProfile_PinnedProfileHostConflictNamesPin(t *testing.T) {
	const (
		fileHost  = "https://sk_live_file_host.example.invalid"
		otherHost = "https://other.example.invalid"
	)
	settings := []struct {
		name        string
		envVar      string
		configured  string
		wantSetting string
	}{
		{"profile api_url argument", "", otherHost, "`api_url` argument"},
		{"ANYSCALE_API_URL", "ANYSCALE_API_URL", "", "ANYSCALE_API_URL"},
		{"ANYSCALE_API_HOST", "ANYSCALE_API_HOST", "", "ANYSCALE_API_HOST"},
		{"ANYSCALE_HOST", "ANYSCALE_HOST", "", "ANYSCALE_HOST"},
	}
	for _, tc := range settings {
		t.Run(tc.name, func(t *testing.T) {
			home := isolateProfileEnv(t)
			writeProfileFileUnder(t, home, ".anyscale/config.yaml", "profiles:\n  local:\n    environment: staging\n")
			writeProfileFileUnder(t, home, ".anyscale/tokens/local.json", prodTokenFileJSON("local-token", fileHost))
			root, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			pinPath := writePinAt(t, root, "local")
			t.Chdir(root)
			if tc.envVar != "" {
				t.Setenv(tc.envVar, otherHost)
			}

			_, err = resolveCredentials(context.Background(), "", "", tc.configured)
			if err == nil {
				t.Fatal("want a host-conflict error")
			}
			for _, want := range []string{"selected by the profile pin " + pinPath, tc.wantSetting, "token file", "a different address"} {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("error should mention %q, got: %s", want, err)
				}
			}
			for _, unwanted := range []string{"sk_live_file_host", "other.example.invalid"} {
				if strings.Contains(err.Error(), unwanted) {
					t.Errorf("error must not echo %q, got: %s", unwanted, err)
				}
			}
		})
	}
}

// A token-file host with no host name is rejected and never echoed.
func TestProfileOriginRejectsHostWithoutHostname(t *testing.T) {
	for _, raw := range []string{"https://:443", "http://:80"} {
		if isProfileOrigin(raw) {
			t.Errorf("%q must not be a valid profile origin", raw)
		}
	}
	home := isolateProfileEnv(t)
	writeProfileFileUnder(t, home, ".anyscale/config.yaml", profileConfigYAML("local", "staging", false))
	writeProfileFileUnder(t, home, ".anyscale/tokens/local.json", prodTokenFileJSON("local-token", "https://:443"))
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	pinPath := writePinAt(t, root, "local")
	t.Chdir(root)

	_, err = resolveProfile(context.Background(), "", "")
	if err == nil {
		t.Fatal("want an invalid-host error")
	}
	for _, want := range []string{"is not a valid API host", "selected by the profile pin " + pinPath} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error should mention %q, got: %s", want, err)
		}
	}
	if strings.Contains(err.Error(), ":443") {
		t.Errorf("error must not echo the host, got: %s", err)
	}
}

// Any loopback address is allowed over plain http for a token-file host.
func TestProfileOriginAcceptsLoopbackAddresses(t *testing.T) {
	for _, raw := range []string{"http://127.0.0.2:8080", "http://127.0.0.1:8080", "http://localhost:8080", "http://[::1]:8080"} {
		if !isProfileOrigin(raw) {
			t.Errorf("%q should be a valid profile origin", raw)
		}
	}
}

// ANYSCALE_API_URL takes precedence over ANYSCALE_API_HOST and ANYSCALE_HOST.
func TestResolveAPIURLPrecedence(t *testing.T) {
	isolateProfileEnv(t)
	t.Setenv("ANYSCALE_API_URL", "https://a.example.invalid")
	t.Setenv("ANYSCALE_API_HOST", "https://b.example.invalid")
	t.Setenv("ANYSCALE_HOST", "https://c.example.invalid")
	apiURL, source := resolveAPIURL("")
	if apiURL != "https://a.example.invalid" || source != "ANYSCALE_API_URL" {
		t.Fatalf("resolveAPIURL = (%q, %q), want ANYSCALE_API_URL first", apiURL, source)
	}
}

// When the working directory cannot be determined, pin lookup reports the
// error rather than silently using default_profile.
func TestResolveProfile_WorkingDirectoryUnknownIsAnError(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows refuses to remove the current directory")
	}
	home := isolateProfileEnv(t)
	setupPinTestProfiles(t, home)
	dir := t.TempDir()
	t.Chdir(dir)
	if err := os.Remove(dir); err != nil {
		t.Fatal(err)
	}
	if _, err := syscall.Getwd(); err == nil {
		t.Skip("syscall.Getwd still succeeds in a removed working directory on this platform")
	}
	_, err := resolveProfile(context.Background(), "", "")
	if err == nil {
		t.Fatal("want an error when the working directory cannot be determined")
	}
	for _, want := range []string{"working directory could not be determined", "could not check for an .anyscale/profile pin"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error should mention %q, got: %s", want, err)
		}
	}
}

// resolveAuthToken is the resolution acceptance tests use; it must agree with
// the provider, and must never fall through to credentials.json once a profile
// was selected.
func TestResolveAuthToken_Profiles(t *testing.T) {
	cases := []struct {
		name            string
		configYAML      *string
		credentialsJSON *string
		tokenFiles      map[string]string
		env             map[string]string
		wantToken       string
		wantSource      string
		wantErr         []string
		notWantErr      []string
	}{
		{
			name:            "credentials file unchanged when no profile is selected",
			credentialsJSON: strPtr(`{"cli_token": "file-token"}`),
			wantToken:       "file-token", wantSource: tokenSourceFile,
		},
		{
			name:            "token key in credentials.json is accepted",
			credentialsJSON: strPtr(`{"token": "legacy-file-token"}`),
			wantToken:       "legacy-file-token", wantSource: tokenSourceFile,
		},
		{
			name:            "ANYSCALE_CLI_TOKEN wins over a default profile",
			configYAML:      strPtr(profileConfigYAML("prod", "aws-production", true)),
			credentialsJSON: strPtr(`{"cli_token": "file-token"}`),
			tokenFiles:      map[string]string{"prod": prodTokenFileJSON("prod-token", "https://console.anyscale.com")},
			env:             map[string]string{"ANYSCALE_CLI_TOKEN": "env-token"},
			wantToken:       "env-token", wantSource: tokenSourceEnv,
		},
		{
			name:            "ANYSCALE_CLI_TOKEN applies when the file defines no default_profile",
			configYAML:      strPtr(profileConfigYAML("prod", "aws-production", false)),
			credentialsJSON: strPtr(`{"cli_token": "file-token"}`),
			tokenFiles:      map[string]string{"prod": prodTokenFileJSON("prod-token", "https://console.anyscale.com")},
			env:             map[string]string{"ANYSCALE_CLI_TOKEN": "env-token"},
			wantToken:       "env-token", wantSource: tokenSourceEnv,
		},
		{
			name:            "the default profile wins over credentials.json",
			configYAML:      strPtr(profileConfigYAML("prod", "aws-production", true)),
			credentialsJSON: strPtr(`{"cli_token": "file-token"}`),
			tokenFiles:      map[string]string{"prod": prodTokenFileJSON("prod-token", "https://console.anyscale.com")},
			wantToken:       "prod-token", wantSource: `profile "prod"`,
		},
		{
			name:       "ANYSCALE_PROFILE selects the profile",
			configYAML: strPtr(profileConfigYAML("prod", "aws-production", false)),
			tokenFiles: map[string]string{"prod": prodTokenFileJSON("prod-token", "https://console.anyscale.com")},
			env:        map[string]string{profileEnvVar: "prod"},
			wantToken:  "prod-token", wantSource: `profile "prod"`,
		},
		{
			name:            "a broken profile does not fall through to credentials.json",
			configYAML:      strPtr("profiles: [}\n"),
			credentialsJSON: strPtr(`{"cli_token": "file-token"}`),
			wantErr:         []string{"not valid"},
			notWantErr:      []string{"file-token"},
		},
		{
			name:            "a profile without a token does not fall through to credentials.json",
			configYAML:      strPtr(profileConfigYAML("prod", "aws-production", true)),
			credentialsJSON: strPtr(`{"cli_token": "file-token"}`),
			wantErr:         []string{"has no token"},
			notWantErr:      []string{"file-token"},
		},
		{
			name:            "an empty cli_token does not fall through to credentials.json",
			configYAML:      strPtr(profileConfigYAML("prod", "aws-production", true)),
			credentialsJSON: strPtr(`{"cli_token": "file-token"}`),
			tokenFiles:      map[string]string{"prod": prodTokenFileJSON("", "https://console.anyscale.com")},
			wantErr:         []string{"has no token", filepath.Join(".anyscale", "tokens", "prod.json")},
			notWantErr:      []string{"file-token"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			home := isolateProfileEnv(t)
			for key, value := range tc.env {
				t.Setenv(key, value)
			}
			if tc.configYAML != nil {
				writeProfileFileUnder(t, home, ".anyscale/config.yaml", *tc.configYAML)
			}
			if tc.credentialsJSON != nil {
				writeProfileFileUnder(t, home, ".anyscale/credentials.json", *tc.credentialsJSON)
			}
			for name, content := range tc.tokenFiles {
				writeProfileFileUnder(t, home, ".anyscale/tokens/"+name+".json", content)
			}

			token, source, err := resolveAuthToken(context.Background())
			if len(tc.wantErr) > 0 {
				if err == nil {
					t.Fatalf("want an error mentioning %v, got token %q", tc.wantErr, token)
				}
				for _, want := range tc.wantErr {
					if !strings.Contains(err.Error(), want) {
						t.Errorf("error should mention %q, got: %s", want, err)
					}
				}
				for _, unwanted := range tc.notWantErr {
					if strings.Contains(err.Error(), unwanted) {
						t.Errorf("error must not echo %q, got: %s", unwanted, err)
					}
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if token != tc.wantToken || !strings.Contains(source, tc.wantSource) {
				t.Errorf("got token %q from %q, want token %q from a source mentioning %q", token, source, tc.wantToken, tc.wantSource)
			}
		})
	}
}

// A profile's host wins when no host setting is set, tolerates other spellings
// of the same host, and refuses a different one.
func TestProfileAPIURL(t *testing.T) {
	selection := &profileSelection{Name: "prod", Token: "prod-token", Host: "https://console.anyscale.com", SelectedBy: "the `profile` argument"}

	url, source, err := profileAPIURL(selection, "https://console.anyscale.com", "default")
	if err != nil || url != "https://console.anyscale.com" || source != "profile prod" {
		t.Fatalf("unset host setting: got (%q, %q, %v), want the profile host and its source", url, source, err)
	}

	// Trailing slash and case are not a difference, for every host setting.
	for _, tc := range []struct{ setting, source string }{
		{"https://Console.Anyscale.com/", "provider configuration"},
		{"https://console.anyscale.com/", "ANYSCALE_API_URL"},
		{"https://CONSOLE.anyscale.com", "ANYSCALE_API_HOST"},
		{"https://console.anyscale.com/", "ANYSCALE_HOST"},
	} {
		if _, _, err := profileAPIURL(selection, tc.setting, tc.source); err != nil {
			t.Errorf("%s = %q: want no error, got %v", tc.source, tc.setting, err)
		}
	}

	// A different host is an error naming the setting and, for a built-in
	// environment, the profile's host — both fixed strings. The setting's own
	// value is never repeated: it comes from the provider block or an
	// environment variable, and a diagnostic outlives both.
	builtin := &profileSelection{Name: "prod", Token: "prod-token", Host: "https://console.anyscale.com", SelectedBy: "the `profile` argument", HostIsBuiltin: true}

	_, _, err = profileAPIURL(builtin, "https://console.azure.anyscale.com", "ANYSCALE_HOST")
	if err == nil {
		t.Fatal("want an error for a host setting that disagrees with the profile")
	}
	for _, want := range []string{"ANYSCALE_HOST", "https://console.anyscale.com", "a different address", "selected by the `profile` argument"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error should mention %q, got: %s", want, err)
		}
	}
	if strings.Contains(err.Error(), "console.azure.anyscale.com") {
		t.Errorf("error must not repeat the setting's value, got: %s", err)
	}

	_, _, err = profileAPIURL(builtin, "https://console.azure.anyscale.com", "provider configuration")
	if err == nil || !strings.Contains(err.Error(), "`api_url` argument") {
		t.Errorf("api_url conflict should name the argument, got: %v", err)
	}
	if err != nil && strings.Contains(err.Error(), "console.azure.anyscale.com") {
		t.Errorf("api_url conflict must not repeat the argument's value, got: %s", err)
	}

	// A profile whose host came from its token file: neither address is
	// repeated, because both are values read from configuration.
	fromFile := &profileSelection{Name: "local", Host: "https://sk_live_file_host.example.invalid", SelectedBy: "the profile pin /work/.anyscale/profile"}
	_, _, err = profileAPIURL(fromFile, "https://other.example.invalid", "ANYSCALE_API_URL")
	if err == nil {
		t.Fatal("want an error for a host setting that disagrees with a profile's token-file host")
	}
	for _, want := range []string{"ANYSCALE_API_URL", "token file", "a different address", "selected by the profile pin /work/.anyscale/profile"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error should mention %q, got: %s", want, err)
		}
	}
	for _, unwanted := range []string{"sk_live_file_host", "other.example.invalid"} {
		if strings.Contains(err.Error(), unwanted) {
			t.Errorf("error must not echo %q, got: %s", unwanted, err)
		}
	}

	// A setting that carries credentials, a query string or a path is described
	// rather than quoted: a diagnostic outlives the configuration it came from.
	for _, secret := range []struct{ setting, marker string }{
		{"https://user:sk_live_secret@example.invalid", "sk_live_secret"},
		{"https://example.invalid/sk_live_secret", "sk_live_secret"},
		{"https://example.invalid?token=sk_live_secret", "sk_live_secret"},
	} {
		_, _, err := profileAPIURL(builtin, secret.setting, "ANYSCALE_API_URL")
		if err == nil {
			t.Fatalf("%q: want a conflict error", secret.setting)
		}
		if !strings.Contains(err.Error(), "a different address") {
			t.Errorf("%q: want the setting described, not quoted, got: %s", secret.setting, err)
		}
		if strings.Contains(err.Error(), secret.marker) {
			t.Errorf("%q: error echoed the setting's secret: %s", secret.setting, err)
		}
	}
}
