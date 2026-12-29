package provider

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/provider"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
	"github.com/hashicorp/terraform-plugin-log/tflogtest"
)

// configureHarness runs AnyscaleProvider.Configure with a hand-built provider
// config. token and apiURL are tftypes values so a test can pass null, a
// string, or tftypes.UnknownValue.
type configureResult struct {
	resp   *provider.ConfigureResponse
	client *Client
	logs   string
}

func runConfigure(t *testing.T, token, apiURL any) configureResult {
	t.Helper()
	return runConfigureWith(t, token, apiURL, nil)
}

// runConfigureWith is runConfigure plus the profile argument. profile is a
// tftypes value so a test can pass null, a string, or tftypes.UnknownValue.
func runConfigureWith(t *testing.T, token, apiURL, profile any) configureResult {
	t.Helper()

	p := &AnyscaleProvider{version: "test"}
	schemaResp := &provider.SchemaResponse{}
	p.Schema(context.Background(), provider.SchemaRequest{}, schemaResp)

	raw := tftypes.NewValue(
		tftypes.Object{AttributeTypes: map[string]tftypes.Type{
			"api_url": tftypes.String,
			"token":   tftypes.String,
			"profile": tftypes.String,
		}},
		map[string]tftypes.Value{
			"api_url": tftypes.NewValue(tftypes.String, apiURL),
			"token":   tftypes.NewValue(tftypes.String, token),
			"profile": tftypes.NewValue(tftypes.String, profile),
		},
	)

	var buf bytes.Buffer
	ctx := tflogtest.RootLogger(context.Background(), &buf)

	resp := &provider.ConfigureResponse{}
	p.Configure(ctx, provider.ConfigureRequest{
		TerraformVersion: "1.17.3",
		Config:           tfsdk.Config{Schema: schemaResp.Schema, Raw: raw},
	}, resp)

	res := configureResult{resp: resp, logs: buf.String()}
	if c, ok := resp.ResourceData.(*Client); ok {
		res.client = c
	}
	return res
}

// isolateCredentials clears every env var Configure reads, points HOME at an
// empty temp dir and moves to an isolated working directory, so a developer's
// real credentials and pins never leak into a test. It returns the
// credentials.json path Configure will look at.
func isolateCredentials(t *testing.T) string {
	t.Helper()
	t.Chdir(t.TempDir())
	for _, k := range []string{"ANYSCALE_CLI_TOKEN", "ANYSCALE_API_URL", "ANYSCALE_API_HOST", "ANYSCALE_HOST"} {
		t.Setenv(k, "")
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	// The tests write decoy credential/profile files into this temp HOME; opt
	// in to the test-binary guard so they can exercise file resolution.
	t.Setenv(realCredentialsOptInEnv, "1")
	return filepath.Join(home, ".anyscale", "credentials.json")
}

func writeCredentialsFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func requireOneError(t *testing.T, res configureResult, summary string) string {
	t.Helper()
	if len(res.resp.Diagnostics) != 1 || !res.resp.Diagnostics.HasError() {
		t.Fatalf("want exactly one error diagnostic, got %v", res.resp.Diagnostics)
	}
	d := res.resp.Diagnostics[0]
	if d.Summary() != summary {
		t.Fatalf("summary = %q, want %q (detail: %s)", d.Summary(), summary, d.Detail())
	}
	return d.Detail()
}

func requireContainsAll(t *testing.T, detail string, wants ...string) {
	t.Helper()
	for _, w := range wants {
		if !strings.Contains(detail, w) {
			t.Errorf("detail should mention %q, got: %s", w, detail)
		}
	}
}

// Positive controls: the sources that resolve today keep resolving.
func TestConfigure_TokenSources(t *testing.T) {
	t.Run("explicit token wins over env", func(t *testing.T) {
		creds := isolateCredentials(t)
		t.Setenv("ANYSCALE_CLI_TOKEN", "env-token")
		writeCredentialsFile(t, creds, `{"cli_token":"file-token"}`)
		res := runConfigure(t, "cfg-token", nil)
		if res.resp.Diagnostics.HasError() || res.client == nil || res.client.Token != "cfg-token" {
			t.Fatalf("diags=%v client=%+v", res.resp.Diagnostics, res.client)
		}
	})
	t.Run("env wins over file", func(t *testing.T) {
		creds := isolateCredentials(t)
		t.Setenv("ANYSCALE_CLI_TOKEN", "env-token")
		writeCredentialsFile(t, creds, `{"cli_token":"file-token"}`)
		res := runConfigure(t, nil, nil)
		if res.resp.Diagnostics.HasError() || res.client == nil || res.client.Token != "env-token" {
			t.Fatalf("diags=%v client=%+v", res.resp.Diagnostics, res.client)
		}
	})
	t.Run("credentials file", func(t *testing.T) {
		creds := isolateCredentials(t)
		writeCredentialsFile(t, creds, `{"cli_token":"file-token"}`)
		res := runConfigure(t, nil, nil)
		if res.resp.Diagnostics.HasError() || res.client == nil || res.client.Token != "file-token" {
			t.Fatalf("diags=%v client=%+v", res.resp.Diagnostics, res.client)
		}
	})
}

// Core reports its own version in ConfigureRequest; Configure puts it in the
// headers a configured client actually sends, so the API sees the whole stack.
// Asserted on the wire, not on the client field: a header that never reaches a
// request would still leave the field correct.
func TestConfigure_UserAgentCarriesTerraformVersion(t *testing.T) {
	isolateCredentials(t)
	t.Setenv("ANYSCALE_CLI_TOKEN", "env-token")
	t.Setenv(appendUserAgentEnvVar, "")

	var gotUA, gotClient string
	var gotVersion []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotUA = r.Header.Get("User-Agent")
		gotClient = r.Header.Get("X-Anyscale-Client")
		gotVersion = r.Header.Values("X-Anyscale-Client-Version")
		_, _ = io.WriteString(w, `{}`)
	}))
	defer srv.Close()
	t.Setenv("ANYSCALE_API_URL", srv.URL)

	res := runConfigure(t, nil, nil)
	if res.resp.Diagnostics.HasError() || res.client == nil {
		t.Fatalf("diags=%v client=%v", res.resp.Diagnostics, res.client)
	}
	resp, err := res.client.DoRequest(context.Background(), http.MethodGet, "/api/v2/userinfo", nil)
	if err != nil {
		t.Fatalf("request: %v", err)
	}
	_ = resp.Body.Close()

	wantUA := "Terraform/1.17.3 terraform-provider-anyscale/test (terraform-plugin-framework/" + frameworkVersion() + "; terraform/1.17.3)"
	if gotUA != wantUA {
		t.Errorf("wire User-Agent = %q, want %q", gotUA, wantUA)
	}
	if gotClient != "Terraform" {
		t.Errorf("wire X-Anyscale-Client = %q, want %q", gotClient, "Terraform")
	}
	if len(gotVersion) != 0 {
		t.Errorf("wire X-Anyscale-Client-Version = %q, want it absent", gotVersion)
	}
}

// An explicit `token = ""` is treated as unset, matching api_url, so a module
// that passes through an empty variable falls back to the environment.
func TestConfigure_EmptyTokenFallsBack(t *testing.T) {
	isolateCredentials(t)
	t.Setenv("ANYSCALE_CLI_TOKEN", "env-token")
	res := runConfigure(t, "", nil)
	if res.resp.Diagnostics.HasError() {
		t.Fatalf("empty token should fall back to ANYSCALE_CLI_TOKEN, got %v", res.resp.Diagnostics)
	}
	if res.client == nil || res.client.Token != "env-token" {
		t.Fatalf("client = %+v, want token from ANYSCALE_CLI_TOKEN", res.client)
	}
}

// An explicit `profile = ""` is treated as unset, matching token and api_url.
func TestConfigure_EmptyProfileArgumentCountsAsUnset(t *testing.T) {
	isolateCredentials(t)
	t.Setenv(profileEnvVar, "")
	t.Setenv("ANYSCALE_CLI_TOKEN", "env-token")
	res := runConfigureWith(t, nil, nil, "")
	if res.resp.Diagnostics.HasError() {
		t.Fatalf("empty profile should count as unset, got %v", res.resp.Diagnostics)
	}
	if res.client == nil || res.client.Token != "env-token" {
		t.Fatalf("client = %+v, want token from ANYSCALE_CLI_TOKEN", res.client)
	}
}

func TestConfigure_UnknownToken(t *testing.T) {
	isolateCredentials(t)
	t.Setenv("ANYSCALE_CLI_TOKEN", "env-token")
	res := runConfigure(t, tftypes.UnknownValue, nil)
	detail := requireOneError(t, res, "Unknown Anyscale API Token")
	requireContainsAll(t, detail, "ANYSCALE_CLI_TOKEN")
	if res.client != nil {
		t.Error("no client should be built from an unknown token")
	}
}

func TestConfigure_UnknownAPIURL(t *testing.T) {
	isolateCredentials(t)
	res := runConfigure(t, "cfg-token", tftypes.UnknownValue)
	detail := requireOneError(t, res, "Unknown Anyscale API URL")
	requireContainsAll(t, detail, "ANYSCALE_API_URL")
	if res.client != nil {
		t.Error("an unknown api_url must not silently fall back to the default host")
	}
}

func TestConfigure_NoCredentialsNamesEverySource(t *testing.T) {
	creds := isolateCredentials(t)
	res := runConfigure(t, nil, nil)
	detail := requireOneError(t, res, "No Anyscale API Token Found")
	requireContainsAll(t, detail, "`token`", "ANYSCALE_CLI_TOKEN", creds, "anyscale login")
}

func TestConfigure_InvalidCredentialsFileIsDistinct(t *testing.T) {
	creds := isolateCredentials(t)
	writeCredentialsFile(t, creds, `{not json`)
	detail := requireOneError(t, runConfigure(t, nil, nil), "Invalid Anyscale Credentials File")
	requireContainsAll(t, detail, creds)

	writeCredentialsFile(t, creds, `{"cli_token":""}`)
	detail = requireOneError(t, runConfigure(t, nil, nil), "Invalid Anyscale Credentials File")
	requireContainsAll(t, detail, creds)
}

// The winning token and URL sources are logged, never the token itself.
func TestConfigure_LogsSourceNotSecret(t *testing.T) {
	isolateCredentials(t)
	t.Setenv("ANYSCALE_HOST", "https://example.invalid")
	const secret = "super-secret-token-value"
	t.Setenv("ANYSCALE_CLI_TOKEN", secret)
	res := runConfigure(t, nil, nil)
	if res.resp.Diagnostics.HasError() {
		t.Fatalf("unexpected diagnostics: %v", res.resp.Diagnostics)
	}
	requireContainsAll(t, res.logs, "ANYSCALE_CLI_TOKEN", "ANYSCALE_HOST")
	if strings.Contains(res.logs, secret) {
		t.Fatalf("token value leaked into the log: %s", res.logs)
	}
}

// A debug log is another place a configuration value escapes to: TF_LOG=debug
// output is pasted into issues and kept in CI logs. Two values can reach it — a
// custom environment's token-file host, and an `api_url` carrying userinfo — so
// each is planted as a sentinel and required to stay out, on the success path and
// on a resolution that fails part-way through.
func TestConfigure_LogsNeverCarryConfigValues(t *testing.T) {
	const (
		hostSecret     = "sk_live_token_file_host"
		passwordSecret = "sk_live_url_password"
	)

	cases := []struct {
		name        string
		setup       func(t *testing.T, home string)
		apiURL      any
		profile     any
		secret      string
		wantErr     string
		wantLog     string
		wantLogAlso string
		wantBaseURL string
	}{
		{
			// The host is used (the client is built with it) but never written.
			name: "custom token-file host on success",
			setup: func(t *testing.T, home string) {
				writeProfileFileUnder(t, home, ".anyscale/config.yaml", profileConfigYAML("local", "staging", false))
				writeProfileFileUnder(t, home, ".anyscale/tokens/local.json",
					prodTokenFileJSON("local-token", "https://"+hostSecret+".example.invalid"))
			},
			profile:     "local",
			secret:      hostSecret,
			wantLog:     "resolved Anyscale profile",
			wantBaseURL: "https://" + hostSecret + ".example.invalid",
		},
		{
			// The profile log is written before the conflict is detected, which is
			// why this path needed its own row.
			name: "custom token-file host on host conflict",
			setup: func(t *testing.T, home string) {
				writeProfileFileUnder(t, home, ".anyscale/config.yaml", profileConfigYAML("local", "staging", false))
				writeProfileFileUnder(t, home, ".anyscale/tokens/local.json",
					prodTokenFileJSON("local-token", "https://"+hostSecret+".example.invalid"))
			},
			apiURL:  "https://other.example.invalid",
			profile: "local",
			secret:  hostSecret,
			wantErr: "Invalid Anyscale Profile",
			wantLog: "resolved Anyscale profile",
		},
		{
			// ANYSCALE_API_URL is the documented way to point the provider at a
			// proxy, and a proxy URL can carry a password.
			name: "api_url userinfo on success",
			setup: func(t *testing.T, home string) {
				t.Setenv("ANYSCALE_CLI_TOKEN", "env-token")
				t.Setenv("ANYSCALE_API_URL", "https://user:"+passwordSecret+"@api.example.invalid")
			},
			secret:      passwordSecret,
			wantLog:     "resolved Anyscale API credentials",
			wantLogAlso: "configured host",
			wantBaseURL: "https://user:" + passwordSecret + "@api.example.invalid",
		},
		{
			// The counterpart of the row above: the default host is a constant in
			// this package, so it is still written and the fix did not just drop
			// the field.
			name: "built-in default host is logged",
			setup: func(t *testing.T, home string) {
				t.Setenv("ANYSCALE_CLI_TOKEN", "env-token")
			},
			wantLog:     "resolved Anyscale API credentials",
			wantLogAlso: "https://console.anyscale.com",
			wantBaseURL: "https://console.anyscale.com",
		},
		{
			name: "api_url userinfo on host conflict",
			setup: func(t *testing.T, home string) {
				writeProfileFileUnder(t, home, ".anyscale/config.yaml", profileConfigYAML("prod", "aws-production", false))
				writeProfileFileUnder(t, home, ".anyscale/tokens/prod.json",
					prodTokenFileJSON("prod-token", "https://console.anyscale.com"))
			},
			apiURL:  "https://user:" + passwordSecret + "@other.example.invalid",
			profile: "prod",
			secret:  passwordSecret,
			wantErr: "Invalid Anyscale Profile",
			wantLog: "resolved Anyscale profile",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			home := isolateProfileEnv(t)
			if tc.setup != nil {
				tc.setup(t, home)
			}

			res := runConfigureWith(t, nil, tc.apiURL, tc.profile)

			// Positive controls: the run reached the path that plants the value,
			// and a log line was captured, so the absence check below is not
			// passing against an empty capture.
			if tc.wantErr != "" {
				requireOneError(t, res, tc.wantErr)
			} else if res.resp.Diagnostics.HasError() {
				t.Fatalf("unexpected diagnostics: %v", res.resp.Diagnostics)
			}
			requireContainsAll(t, res.logs, tc.wantLog)
			if tc.wantLogAlso != "" {
				requireContainsAll(t, res.logs, tc.wantLogAlso)
			}
			if tc.wantBaseURL != "" {
				if res.client == nil || res.client.BaseURL != tc.wantBaseURL {
					t.Fatalf("client = %+v, want BaseURL %q: the value under test never reached the client", res.client, tc.wantBaseURL)
				}
			}

			if tc.secret != "" && strings.Contains(res.logs, tc.secret) {
				t.Errorf("the log repeated the configured value %q:\n%s", tc.secret, res.logs)
			}
		})
	}
}

// A profile and `token` name two identities, so Configure refuses the pair
// instead of silently picking one.
func TestConfigure_ProfileAndTokenConflict(t *testing.T) {
	t.Run("block profile", func(t *testing.T) {
		isolateProfileEnv(t)
		res := runConfigureWith(t, "cfg-token", nil, "prod")
		detail := requireOneError(t, res, "Conflicting Anyscale Credentials")
		requireContainsAll(t, detail, "`token`", "`profile` argument")
	})

	t.Run("environment profile", func(t *testing.T) {
		isolateProfileEnv(t)
		// An invalid value must not be echoed, even in the conflict message.
		t.Setenv(profileEnvVar, "tkn_from_the_environment")
		res := runConfigureWith(t, "cfg-token", nil, nil)
		detail := requireOneError(t, res, "Conflicting Anyscale Credentials")
		requireContainsAll(t, detail, "`token`", profileEnvVar)
		if strings.Contains(detail, "tkn_from_the_environment") {
			t.Errorf("conflict detail echoed the profile value: %s", detail)
		}
	})
}

// A profile value that is not known until apply must not fall through to
// another source; it is reported the way token and api_url are.
func TestConfigure_UnknownProfile(t *testing.T) {
	isolateProfileEnv(t)
	t.Setenv("ANYSCALE_CLI_TOKEN", "env-token")
	res := runConfigureWith(t, nil, nil, tftypes.UnknownValue)
	detail := requireOneError(t, res, "Unknown Anyscale Profile")
	requireContainsAll(t, detail, profileEnvVar)
	if res.client != nil {
		t.Error("no client should be built from an unknown profile")
	}
}

// A profile supplies the token and, when no host setting is set, the API URL.
func TestConfigure_ProfileSuppliesTokenAndHost(t *testing.T) {
	home := isolateProfileEnv(t)
	writeProfileFileUnder(t, home, ".anyscale/config.yaml", profileConfigYAML("prod", "aws-production", false))
	writeProfileFileUnder(t, home, ".anyscale/tokens/prod.json", prodTokenFileJSON("prod-token", "https://console.anyscale.com"))

	res := runConfigureWith(t, nil, nil, "prod")
	if res.resp.Diagnostics.HasError() {
		t.Fatalf("unexpected diagnostics: %v", res.resp.Diagnostics)
	}
	if res.client == nil || res.client.Token != "prod-token" {
		t.Fatalf("client = %+v, want the profile's token", res.client)
	}
	if res.client.BaseURL != "https://console.anyscale.com" {
		t.Fatalf("BaseURL = %q, want the profile's host", res.client.BaseURL)
	}
	requireContainsAll(t, res.logs, "resolved Anyscale profile", "profile prod")
	if strings.Contains(res.logs, "prod-token") {
		t.Fatalf("token value leaked into the log: %s", res.logs)
	}
}

// A host setting that disagrees with the profile's host is an error, so a
// profile's token is never sent to another control plane.
func TestConfigure_ProfileHostConflict(t *testing.T) {
	home := isolateProfileEnv(t)
	writeProfileFileUnder(t, home, ".anyscale/config.yaml", profileConfigYAML("prod", "aws-production", false))
	writeProfileFileUnder(t, home, ".anyscale/tokens/prod.json", prodTokenFileJSON("prod-token", "https://console.anyscale.com"))

	res := runConfigureWith(t, nil, "https://console.azure.anyscale.com", "prod")
	detail := requireOneError(t, res, "Invalid Anyscale Profile")
	// The profile's built-in host is a fixed string, so it may be named; the
	// api_url value is configuration, so it may not.
	requireContainsAll(t, detail, "`api_url` argument", "https://console.anyscale.com", "a different address")
	if strings.Contains(detail, "console.azure.anyscale.com") {
		t.Errorf("diagnostic echoed the api_url value: %s", detail)
	}
	if res.client != nil {
		t.Error("no client should be built from a conflicting host")
	}
}

// A host setting that carries credentials is described, never quoted: a
// diagnostic outlives the configuration it came from.
func TestConfigure_ProfileHostConflictDoesNotEchoSecret(t *testing.T) {
	home := isolateProfileEnv(t)
	writeProfileFileUnder(t, home, ".anyscale/config.yaml", profileConfigYAML("prod", "aws-production", false))
	writeProfileFileUnder(t, home, ".anyscale/tokens/prod.json", prodTokenFileJSON("prod-token", "https://console.anyscale.com"))

	res := runConfigureWith(t, nil, "https://user:sk_live_secret@example.invalid", "prod")
	detail := requireOneError(t, res, "Invalid Anyscale Profile")
	requireContainsAll(t, detail, "`api_url` argument", "a different address", "https://console.anyscale.com")
	if strings.Contains(detail, "sk_live_secret") {
		t.Fatalf("diagnostic echoed the api_url credentials: %s", detail)
	}
}

// A malformed profile file is named and its problem described, without the
// parser detail that quotes the offending key: a config.yaml key can be a
// pasted token.
func TestConfigure_ProfileFileParseDetailNotEchoed(t *testing.T) {
	home := isolateProfileEnv(t)
	writeProfileFileUnder(t, home, ".anyscale/config.yaml", "profiles:\n"+
		"  prod:\n    environment: aws-production\n"+
		"  sk_live_secret_key:\n    environment: aws-production\n"+
		"  sk_live_secret_key:\n    environment: aws-production\n")

	res := runConfigureWith(t, nil, nil, "prod")
	detail := requireOneError(t, res, "Invalid Anyscale Profile")
	requireContainsAll(t, detail, "duplicate key", filepath.Join(".anyscale", "config.yaml"))
	if strings.Contains(detail, "sk_live_secret") {
		t.Fatalf("diagnostic echoed a key from the file: %s", detail)
	}
}

// A diagnostic outlives the configuration it came from: it is printed to the
// terminal, pasted into a ticket and kept in CI logs. So no diagnostic in the
// credential path may repeat a value read from config.yaml, a token file or an
// environment variable. Only the profile NAME after it passes the name rule,
// the built-in environment names and hosts, the fixed setting names and file
// paths may appear. Each row plants a secret-looking value in one input and
// requires that no diagnostic repeat it.
func TestConfigure_DiagnosticsNeverEchoConfigValues(t *testing.T) {
	cases := []struct {
		name          string
		configYAML    *string
		tokenFiles    map[string]string
		credentials   *string
		env           map[string]string
		profile       any
		apiURL        any
		secret        string
		wantSummary   string
		wantDetail    []string
		notWantDetail []string
	}{
		{
			// The environment's value is free text from config.yaml, and a token
			// pasted into that slot is the case this guards.
			name:        "environment value",
			configYAML:  strPtr("profiles:\n  prod:\n    environment: sk_live_env_value\n"),
			env:         map[string]string{"ANYSCALE_TOKEN__PROD": "env-token"},
			profile:     "prod",
			secret:      "sk_live_env_value",
			wantSummary: "Invalid Anyscale Profile",
			wantDetail:  []string{"not one of Anyscale's built-in environments", "aws-production", filepath.Join(".anyscale", "tokens", "prod.json")},
		},
		{
			name:        "token-file host behind a built-in environment",
			configYAML:  strPtr(profileConfigYAML("prod", "aws-production", false)),
			tokenFiles:  map[string]string{"prod": prodTokenFileJSON("prod-token", "https://sk_live_host_value.example.invalid")},
			profile:     "prod",
			secret:      "sk_live_host_value",
			wantSummary: "Invalid Anyscale Profile",
			wantDetail:  []string{"aws-production", "records a different host"},
		},
		{
			name:          "token-file host in a host conflict",
			configYAML:    strPtr(profileConfigYAML("local", "staging", false)),
			tokenFiles:    map[string]string{"local": prodTokenFileJSON("local-token", "https://sk_live_file_host.example.invalid")},
			apiURL:        "https://other.example.invalid",
			profile:       "local",
			secret:        "sk_live_file_host",
			wantSummary:   "Invalid Anyscale Profile",
			wantDetail:    []string{"`api_url` argument", "token file", "a different address"},
			notWantDetail: []string{"other.example.invalid"},
		},
		{
			// The setting's value is an environment variable's, so it is never
			// repeated even when it is a bare origin.
			name:        "host setting from an environment variable",
			configYAML:  strPtr(profileConfigYAML("prod", "aws-production", false)),
			tokenFiles:  map[string]string{"prod": prodTokenFileJSON("prod-token", "https://console.anyscale.com")},
			env:         map[string]string{"ANYSCALE_HOST": "https://sk_live_api_host.example.invalid"},
			profile:     "prod",
			secret:      "sk_live_api_host",
			wantSummary: "Invalid Anyscale Profile",
			wantDetail:  []string{"ANYSCALE_HOST", "a different address"},
		},
		{
			name:        "token-file cli_token",
			configYAML:  strPtr(profileConfigYAML("local", "staging", false)),
			tokenFiles:  map[string]string{"local": prodTokenFileJSON("sk_live_token_value", "http://localhost:8080")},
			apiURL:      "https://other.example.invalid",
			profile:     "local",
			secret:      "sk_live_token_value",
			wantSummary: "Invalid Anyscale Profile",
			wantDetail:  []string{"a different address"},
		},
		{
			name:        "malformed token file",
			configYAML:  strPtr(profileConfigYAML("prod", "aws-production", false)),
			tokenFiles:  map[string]string{"prod": `{"cli_token": "sk_live_token_json"`},
			profile:     "prod",
			secret:      "sk_live_token_json",
			wantSummary: "Invalid Anyscale Profile",
			wantDetail:  []string{"not valid JSON", filepath.Join(".anyscale", "tokens", "prod.json")},
		},
		{
			// An invalid name fails the rule, so it is never echoed; the planted
			// value carries a dot so that it fails.
			name:        "default_profile value",
			configYAML:  strPtr("profiles:\n  prod:\n    environment: aws-production\ndefault_profile: sk_live.default_profile\n"),
			secret:      "sk_live.default_profile",
			wantSummary: "Invalid Anyscale Profile",
			wantDetail:  []string{"default_profile", "not a valid profile name"},
		},
		{
			name:        "profile argument value",
			profile:     "sk_live.profile_argument",
			secret:      "sk_live.profile_argument",
			wantSummary: "Invalid Anyscale Profile",
			wantDetail:  []string{"the `profile` argument", "not a valid profile name"},
		},
		{
			// A credentials file is a token file too: encoding/json quotes a
			// character out of it, so its parser detail is left out.
			name:          "credentials file",
			credentials:   strPtr(`{"cli_token": sk_live_credentials_value}`),
			secret:        "sk_live_credentials_value",
			wantSummary:   "Invalid Anyscale Credentials File",
			wantDetail:    []string{"could not be used", "not valid JSON"},
			notWantDetail: []string{"invalid character"},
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
			if tc.credentials != nil {
				writeProfileFileUnder(t, home, ".anyscale/credentials.json", *tc.credentials)
			}
			for name, content := range tc.tokenFiles {
				writeProfileFileUnder(t, home, ".anyscale/tokens/"+name+".json", content)
			}

			res := runConfigureWith(t, nil, tc.apiURL, tc.profile)
			// The positive control: the intended path is the one that failed, so
			// a silently different error cannot pass this row.
			detail := requireOneError(t, res, tc.wantSummary)
			requireContainsAll(t, detail, tc.wantDetail...)

			var all strings.Builder
			for _, d := range res.resp.Diagnostics {
				all.WriteString(d.Summary())
				all.WriteString("\n")
				all.WriteString(d.Detail())
				all.WriteString("\n")
			}
			if strings.Contains(all.String(), tc.secret) {
				t.Errorf("a diagnostic repeated the value %q:\n%s", tc.secret, all.String())
			}
			for _, unwanted := range tc.notWantDetail {
				if strings.Contains(all.String(), unwanted) {
					t.Errorf("a diagnostic repeated %q:\n%s", unwanted, all.String())
				}
			}
		})
	}
}

// A failure of the implicit default profile belongs on `token`: that is where a
// reader looks when no token was given.
func TestConfigure_ImplicitProfileErrorOnToken(t *testing.T) {
	home := isolateProfileEnv(t)
	writeProfileFileUnder(t, home, ".anyscale/config.yaml", profileConfigYAML("prod", "aws-production", true))

	res := runConfigureWith(t, nil, nil, nil)
	if len(res.resp.Diagnostics) != 1 || !res.resp.Diagnostics.HasError() {
		t.Fatalf("want exactly one error diagnostic, got %v", res.resp.Diagnostics)
	}
	withPath, ok := res.resp.Diagnostics[0].(diag.DiagnosticWithPath)
	if !ok {
		t.Fatalf("diagnostic carries no path: %v", res.resp.Diagnostics[0])
	}
	if got := withPath.Path(); !got.Equal(path.Root("token")) {
		t.Errorf("diagnostic path = %v, want token", got)
	}
	requireContainsAll(t, res.resp.Diagnostics[0].Detail(), `profile "prod" has no token`)
}

// ANYSCALE_CLI_TOKEN wins over a default profile, so the implicit path uses
// the environment token and the default host.
func TestConfigure_EnvTokenWinsOverDefaultProfile(t *testing.T) {
	home := isolateProfileEnv(t)
	writeProfileFileUnder(t, home, ".anyscale/config.yaml", profileConfigYAML("prod", "aws-production", true))
	writeProfileFileUnder(t, home, ".anyscale/tokens/prod.json", prodTokenFileJSON("prod-token", "https://console.anyscale.com"))
	t.Setenv("ANYSCALE_CLI_TOKEN", "env-token")

	res := runConfigureWith(t, nil, nil, nil)
	if res.resp.Diagnostics.HasError() {
		t.Fatalf("unexpected diagnostics: %v", res.resp.Diagnostics)
	}
	if res.client == nil || res.client.Token != "env-token" {
		t.Fatalf("client = %+v, want token from ANYSCALE_CLI_TOKEN", res.client)
	}
	if res.client.BaseURL != "https://console.anyscale.com" {
		t.Errorf("BaseURL = %q, want the default host", res.client.BaseURL)
	}
	if strings.Contains(res.logs, "env-token") || strings.Contains(res.logs, "prod-token") {
		t.Errorf("logs echoed a token value: %s", res.logs)
	}
}

// A trailing slash on api_url must not produce `//api/v2/...` request paths.
func TestClient_TrimsTrailingSlashFromBaseURL(t *testing.T) {
	var gotPath string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	c := NewClientWithToken(srv.URL+"/", "tok")
	resp, err := c.DoRequest(context.Background(), http.MethodGet, "/api/v2/userinfo/", nil)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if gotPath != "/api/v2/userinfo/" {
		t.Fatalf("request path = %q, want /api/v2/userinfo", gotPath)
	}

	// Positive control: a URL without a trailing slash is untouched.
	if got := NewClientWithToken("https://example.invalid", "tok").BaseURL; got != "https://example.invalid" {
		t.Fatalf("BaseURL = %q", got)
	}
}
