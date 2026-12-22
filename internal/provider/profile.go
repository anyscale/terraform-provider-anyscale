package provider

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"syscall"
	"unicode/utf8"

	"github.com/hashicorp/terraform-plugin-log/tflog"
	"gopkg.in/yaml.v3"
)

// Named Anyscale CLI profiles: a profile in ~/.anyscale/config.yaml names an
// environment, and its token lives in ~/.anyscale/tokens/<name>.json (or in
// ANYSCALE_TOKEN__<NAME>). Selecting a profile supplies both the token and the
// API host it belongs to, so a token never travels to a host it was not issued
// for.
//
// This mirrors the Anyscale CLI's profile resolution (profile_resolver.resolve,
// _select and _profile_host in the CLI's _private/profile_resolver.py, and the
// store in _private/profiles.py) so the provider authenticates as the CLI does.
// Where it differs on purpose, it errs instead of silently choosing another
// identity; comments below note those cases.

const (
	// profileEnvVar names a profile explicitly, like the CLI's PROFILE_ENV_VAR.
	profileEnvVar = "ANYSCALE_PROFILE"

	// profileTokenEnvVarPrefix prefixes the per-profile token variable,
	// ANYSCALE_TOKEN__<NAME>.
	profileTokenEnvVarPrefix = "ANYSCALE_TOKEN__"
)

// builtinEnvironmentHosts mirrors the CLI's BUILTIN_ENVIRONMENT_HOSTS: the
// environments whose API host is known without reading a token file.
var builtinEnvironmentHosts = map[string]string{
	"aws-production":   "https://console.anyscale.com",
	"azure-production": "https://console.azure.anyscale.com",
}

// builtinEnvironmentNames lists the built-in environments for a message, which
// may name them because they are fixed strings here.
func builtinEnvironmentNames() string {
	names := make([]string, 0, len(builtinEnvironmentHosts))
	for name := range builtinEnvironmentHosts {
		names = append(names, name)
	}
	sort.Strings(names)
	return strings.Join(names, ", ")
}

// profileNameRE is the CLI's profile name rule (_PROFILE_NAME). Lowercase only,
// because a profile name is also a file name and macOS and Windows file systems
// ignore case.
var profileNameRE = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)

const profileNameRule = "1 to 64 lowercase letters, digits, '-' or '_', starting with a letter or a digit"

// profileSelection is a resolved profile: the token to authenticate with and
// the host that token belongs to.
type profileSelection struct {
	Name        string
	Token       string
	Host        string
	TokenSource string

	// SelectedBy describes what selected the profile, for errors and logs,
	// such as "the profile pin /work/.anyscale/profile".
	SelectedBy string

	// HostIsBuiltin reports that Host is a built-in environment's host, a fixed
	// string in this package, rather than the token file's own. Diagnostics may
	// repeat the former and never the latter.
	HostIsBuiltin bool
}

// profileError is an error whose message is written for the practitioner: it
// names the file and the fix, so Configure shows it in the diagnostic unchanged.
// It is a type rather than fmt.Errorf because these messages are sentences.
type profileError struct {
	message string
}

func (e *profileError) Error() string { return e.message }

func newProfileError(format string, args ...any) error {
	return &profileError{message: fmt.Sprintf(format, args...)}
}

// profileDefinition is one profile of config.yaml. Only environment is read;
// org, cloud and project do not affect authentication.
type profileDefinition struct {
	environment string
}

// profileConfig is a parsed ~/.anyscale/config.yaml.
type profileConfig struct {
	path           string
	exists         bool
	profiles       map[string]profileDefinition
	defaultProfile string
}

// profileTokenFile is one profile's ~/.anyscale/tokens/<name>.json.
type profileTokenFile struct {
	Path   string
	Exists bool
	Token  string
	Host   string
	// Refused reports that the file was not read because the test-binary
	// guard refused it (see localCredentialFilesAllowed), so a missing-host
	// error can name the opt-in instead of claiming the file does not exist.
	Refused bool
}

// anyscaleHomePath returns a path under ~/.anyscale.
func anyscaleHomePath(elem ...string) (string, error) {
	homeDir, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("failed to get user home directory: %w", err)
	}
	return filepath.Join(append([]string{homeDir, ".anyscale"}, elem...)...), nil
}

func profileConfigPath() (string, error) {
	return anyscaleHomePath("config.yaml")
}

func profileTokenPath(name string) (string, error) {
	return anyscaleHomePath("tokens", name+".json")
}

// validProfileName reports whether name is a valid profile name.
func validProfileName(name string) bool {
	return profileNameRE.MatchString(name)
}

// profileTokenEnvVar is the environment variable that can hold a profile's
// token: the profile name upper-cased, with '-' replaced by '_'.
func profileTokenEnvVar(name string) string {
	return profileTokenEnvVarPrefix + strings.ToUpper(strings.ReplaceAll(name, "-", "_"))
}

// resolveProfile resolves the profile selected for this provider configuration,
// or nil when no profile applies and the legacy sources (ANYSCALE_CLI_TOKEN,
// then credentials.json) should be used instead.
//
// explicitName is the provider block's `profile` argument and explicitSource
// names that argument in errors. Precedence:
//
//  1. an explicit profile (the argument, else ANYSCALE_PROFILE), which is an
//     error when ANYSCALE_CLI_TOKEN is also set;
//  2. ANYSCALE_CLI_TOKEN, checked before config.yaml or a pin is read, so a
//     malformed config file or an unusable pin cannot fail that run;
//  3. an implicit profile, only when config.yaml defines at least one: the
//     nearest `.anyscale/profile` pin, then the default_profile. A pin that
//     cannot be used is an error, and a pin naming an undefined profile is an
//     error, never a fallback to the default;
//  4. no profile.
func resolveProfile(ctx context.Context, explicitName, explicitSource string) (*profileSelection, error) {
	name, selectedBy, err := selectProfileName(explicitName, explicitSource)
	if err != nil {
		return nil, err
	}

	if name != "" {
		// Mirror the CLI: an explicit profile plus a token in the environment is
		// ambiguous about which identity to use, so it is an error.
		if os.Getenv("ANYSCALE_CLI_TOKEN") != "" {
			return nil, newProfileError(
				"A profile is selected by %s, and ANYSCALE_CLI_TOKEN is also set. "+
					"Use one or the other: unset ANYSCALE_CLI_TOKEN to use the profile, or remove the profile selection to use the environment token.",
				selectedBy)
		}
		config, err := loadProfileConfig()
		if err != nil {
			return nil, err
		}
		return selectProfile(ctx, name, selectedBy, config)
	}

	// ANYSCALE_CLI_TOKEN wins over a pin and over default_profile. Check it
	// before reading config.yaml or looking for a pin, so a malformed config
	// file cannot fail a run that uses the environment token.
	if os.Getenv("ANYSCALE_CLI_TOKEN") != "" {
		return nil, nil
	}

	config, err := loadProfileConfig()
	if err != nil {
		return nil, err
	}
	// No file, or no profiles, means nothing selects a profile, so the legacy
	// sources apply and any pin is ignored. An unreadable or malformed file is
	// an error even when the credentials file could be used: a file the
	// provider cannot understand may be holding a selection someone expects to
	// be honored.
	if !config.exists || len(config.profiles) == 0 {
		return nil, nil
	}

	pinName, pinPath, err := findProfilePin()
	if err != nil {
		return nil, err
	}
	if pinName != "" {
		name = pinName
		selectedBy = "the profile pin " + pinPath
	} else {
		if config.defaultProfile == "" {
			return nil, nil
		}
		if !validProfileName(config.defaultProfile) {
			// Never echo it: a name that does not follow the rule is often a pasted
			// token.
			return nil, newProfileError(
				"The default_profile in %s is not a valid profile name. Profile names are %s. "+
					"Fix that entry, or set `profile` or the ANYSCALE_PROFILE environment variable.",
				config.path, profileNameRule)
		}
		name = config.defaultProfile
		selectedBy = "the default_profile in " + config.path
	}

	// An implicit pin or default_profile is a local file selection. In a Go
	// test binary, refuse it unless the test opts in, even when an
	// ANYSCALE_TOKEN__<NAME> variable supplies the token.
	if !localCredentialFilesAllowed() {
		return nil, newProfileError(
			"%v: refusing to select profile %q by %s; set %s=1 to opt in, or run the acceptance suite through `make testacc` (which supplies its token explicitly)",
			errLocalCredentialsRefused, name, selectedBy, realCredentialsOptInEnv)
	}
	return selectProfile(ctx, name, selectedBy, config)
}

// selectProfileName returns the explicitly selected profile and a description
// of what selected it, or an empty name when nothing was selected explicitly.
func selectProfileName(explicitName, explicitSource string) (name, selectedBy string, err error) {
	if explicitName != "" {
		if !validProfileName(explicitName) {
			// Never echo the value: an invalid name is often a pasted token.
			return "", "", newProfileError(
				"The value of %s is not a valid profile name. Profile names are %s. "+
					"Set it to the name of a profile in ~/.anyscale/config.yaml, or remove it and set `token` instead.",
				explicitSource, profileNameRule)
		}
		return explicitName, explicitSource, nil
	}
	if envName := os.Getenv(profileEnvVar); envName != "" {
		if !validProfileName(envName) {
			return "", "", newProfileError(
				"The value of %s is not a valid profile name. Profile names are %s. "+
					"Set it to the name of a profile in ~/.anyscale/config.yaml, or unset it and use `token` instead.",
				profileEnvVar, profileNameRule)
		}
		return envName, profileEnvVar, nil
	}
	return "", "", nil
}

// profileNotDefinedError reports a selected profile that config.yaml does not
// define, naming the file and what to do about it.
func profileNotDefinedError(name, selectedBy string, config *profileConfig) error {
	if !config.exists {
		return newProfileError(
			"The profile %q is selected by %s, but %s does not exist. "+
				"Create it with that profile, choose a defined profile, or set `token` or ANYSCALE_CLI_TOKEN instead.",
			name, selectedBy, config.path)
	}
	return newProfileError(
		"The profile %q is selected by %s, but %s does not define it. "+
			"Add it to that file, choose a defined profile, or set `token` or ANYSCALE_CLI_TOKEN instead.",
		name, selectedBy, config.path)
}

// selectProfile resolves a defined profile's token and host.
func selectProfile(ctx context.Context, name, selectedBy string, config *profileConfig) (*profileSelection, error) {
	definition, ok := config.profiles[name]
	if !ok {
		return nil, profileNotDefinedError(name, selectedBy, config)
	}

	tokenFile, err := readProfileTokenFile(name, selectedBy, definition.environment)
	if err != nil {
		return nil, err
	}

	token, tokenSource, err := profileToken(name, selectedBy, definition.environment, config, tokenFile)
	if err != nil {
		return nil, err
	}

	host, err := profileHost(name, selectedBy, definition.environment, tokenFile)
	if err != nil {
		return nil, err
	}

	_, hostIsBuiltin := builtinEnvironmentHosts[definition.environment]

	// A custom environment's host is a value read from the token file, and a
	// debug log outlives that file: it is kept in CI logs and pasted into
	// tickets. So the host is written only when it is a built-in environment's
	// fixed string; otherwise only its source is named.
	profileLog := map[string]any{
		"profile":      name,
		"selected_by":  selectedBy,
		"token_source": tokenSource,
	}
	if hostIsBuiltin {
		profileLog["host"] = host
	} else {
		profileLog["host_source"] = "token file"
	}
	tflog.Debug(ctx, "resolved Anyscale profile", profileLog)

	return &profileSelection{Name: name, Token: token, Host: host, TokenSource: tokenSource, SelectedBy: selectedBy, HostIsBuiltin: hostIsBuiltin}, nil
}

// profileToken returns the profile's token: ANYSCALE_TOKEN__<NAME> when set,
// else the token file.
func profileToken(name, selectedBy, environment string, config *profileConfig, file profileTokenFile) (token, source string, err error) {
	envVar := profileTokenEnvVar(name)
	if env := os.Getenv(envVar); env != "" {
		// Two profile names can map to one variable ("my-prof" and "my_prof"
		// both map to ANYSCALE_TOKEN__MY_PROF). While it is set, that is
		// ambiguous, so refuse rather than pick one.
		for other := range config.profiles {
			if other != name && profileTokenEnvVar(other) == envVar {
				return "", "", newProfileError(
					"Two profiles in %s, %q and %q, both map to %s, which is set, and %q is selected by %s. "+
						"Rename one of them, or unset %s.",
					config.path, name, other, envVar, name, selectedBy, envVar)
			}
		}
		return env, fmt.Sprintf("profile %q (%s)", name, envVar), nil
	}

	if file.Exists {
		// An empty value is not a token: treat it as missing rather than
		// authenticating with a blank string, and never fall through to another
		// source, which would silently use a different identity.
		if file.Token == "" {
			return "", "", newProfileError(
				"The profile %q has no token (selected by %s): the \"cli_token\" in %s is empty. "+
					"Put a token in that file, or set %s.",
				name, selectedBy, file.Path, envVar)
		}
		return file.Token, fmt.Sprintf("profile %q (%s)", name, file.Path), nil
	}

	if _, builtin := builtinEnvironmentHosts[environment]; builtin {
		return "", "", newProfileError(
			"The profile %q has no token (selected by %s): %s is not set and %s does not exist. "+
				"Set %s, or create %s holding a \"cli_token\" and the \"host\" it belongs to.",
			name, selectedBy, envVar, file.Path, envVar, file.Path)
	}
	return "", "", newProfileError(
		"The profile %q has no token (selected by %s): %s does not exist. "+
			"Create it holding a \"cli_token\" and the \"host\" it belongs to.",
		name, selectedBy, file.Path)
}

// profileHost returns the API host a profile's token belongs to: the known host
// of a built-in environment, else the token file's host.
func profileHost(name, selectedBy, environment string, file profileTokenFile) (string, error) {
	if builtin, ok := builtinEnvironmentHosts[environment]; ok {
		if file.Exists {
			if !isProfileOrigin(file.Host) {
				return "", newProfileError(
					"The host in %s is not a valid API host (profile %q selected by %s). It must be an https:// address with no path, query or credentials. "+
						"Fix that file, or remove it and set %s instead.",
					file.Path, name, selectedBy, profileTokenEnvVar(name))
			}
			if !sameHost(file.Host, builtin) {
				// The environment name and the host are fixed strings here: the
				// environment matched a built-in one. The file's host is not
				// repeated, like every other value read from a file.
				return "", newProfileError(
					"The profile %q (selected by %s) uses environment %q, whose API host is %s, but %s records a different host. "+
						"Change the profile's environment, or fix that file.",
					name, selectedBy, environment, builtin, file.Path)
			}
		}
		return builtin, nil
	}

	// Any other environment's host comes from the token file, so the file must
	// exist even when the token itself came from the environment.
	if !file.Exists {
		if file.Refused {
			return "", newProfileError("%v: refusing to read %s for profile %q (selected by %s); set %s=1 to opt in, or run the acceptance suite through `make testacc` (which supplies its token explicitly)", errLocalCredentialsRefused, file.Path, name, selectedBy, realCredentialsOptInEnv)
		}
		// The environment's own value is not repeated: it is free text from
		// config.yaml, and a pasted token lands in that slot too. The built-in
		// names are fixed strings, so they stand in for it.
		return "", newProfileError(
			"The profile %q (selected by %s) sets an environment that is not one of Anyscale's built-in environments (%s), so its API host must come from %s, and that file does not exist. "+
				"Create it holding a \"cli_token\" and the \"host\" it belongs to.",
			name, selectedBy, builtinEnvironmentNames(), file.Path)
	}
	if !isProfileOrigin(file.Host) {
		return "", newProfileError(
			"The host in %s is not a valid API host (profile %q selected by %s). It must be an https:// address with no path, query or credentials. "+
				"Fix that file.",
			file.Path, name, selectedBy)
	}
	return file.Host, nil
}

// profileAPIURL returns the API URL to use when a profile supplies the token.
// apiURLSource is resolveAPIURL's source: "default" means no host setting is
// set, so the profile's host wins. A setting that names a different host is an
// error, because sending the profile's token there is the failure profiles
// exist to prevent.
func profileAPIURL(selection *profileSelection, apiURL, apiURLSource string) (string, string, error) {
	if apiURLSource == "default" {
		return selection.Host, "profile " + selection.Name, nil
	}
	if sameHost(apiURL, selection.Host) {
		return apiURL, apiURLSource, nil
	}
	// Neither address is repeated. The setting's value comes from the provider
	// block or an environment variable, and a token file's host is a value read
	// from a file; a diagnostic outlives both, and lands in CI logs. Only a
	// built-in environment's host is a fixed string here.
	if selection.HostIsBuiltin {
		return "", "", newProfileError(
			"The profile %q (selected by %s) uses the API host %s, but %s sets a different address. "+
				"Remove that setting to use the profile's host, or set it to %s.",
			selection.Name, selection.SelectedBy, selection.Host, apiURLSettingName(apiURLSource), selection.Host)
	}
	return "", "", newProfileError(
		"The profile %q (selected by %s) takes its API host from its token file, but %s sets a different address. "+
			"Remove that setting to use the profile's host, or set it to the host that file records.",
		selection.Name, selection.SelectedBy, apiURLSettingName(apiURLSource))
}

// isBareOrigin reports whether raw is an http(s) origin with no credentials,
// path, query or fragment, so repeating it in a message cannot disclose one.
func isBareOrigin(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return false
	}
	if u.Path != "" && u.Path != "/" {
		return false
	}
	return u.Scheme == "https" || u.Scheme == "http"
}

// apiURLSettingName names the host setting that resolveAPIURL found.
func apiURLSettingName(source string) string {
	if source == "provider configuration" {
		return "the `api_url` argument"
	}
	return source
}

// sameHost compares two API hosts the way the CLI's same_host does: case
// insensitive, ignoring trailing slashes.
func sameHost(a, b string) bool {
	return strings.EqualFold(strings.TrimRight(a, "/"), strings.TrimRight(b, "/"))
}

// isProfileOrigin reports whether raw is a bare API origin: https, or http for
// a loopback host, with no path, query, fragment or userinfo.
func isProfileOrigin(raw string) bool {
	if !isBareOrigin(raw) {
		return false
	}
	u, err := url.Parse(raw)
	if err != nil {
		return false
	}
	switch u.Scheme {
	case "https":
		return true
	case "http":
		host := u.Hostname()
		if host == "localhost" {
			return true
		}
		if ip := net.ParseIP(host); ip != nil && ip.IsLoopback() {
			return true
		}
	}
	return false
}

// yamlProblem describes a YAML parse failure without the parser's detail, which
// quotes the offending key. A duplicate key is worth naming because the rest of
// the file is well-formed and the fix is precise; anything else is just "could
// not be parsed".
func yamlProblem(err error) string {
	var typeErr *yaml.TypeError
	if errors.As(err, &typeErr) {
		for _, detail := range typeErr.Errors {
			if strings.Contains(detail, "already defined") {
				return "it contains a duplicate key"
			}
		}
	}
	return "the YAML could not be parsed"
}

// loadProfileConfig reads and validates ~/.anyscale/config.yaml. A missing file
// is not an error; exists reports whether there was one.
func loadProfileConfig() (*profileConfig, error) {
	path, err := profileConfigPath()
	if err != nil {
		return nil, err
	}
	config := &profileConfig{path: path, profiles: map[string]profileDefinition{}}

	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return config, nil
	}
	if err != nil {
		return nil, newProfileError("The profile file %s could not be read: %v. Fix its permissions, or remove it.", path, err)
	}
	config.exists = true

	profiles, defaultProfile, err := parseProfileConfig(data)
	if err != nil {
		return nil, newProfileError("%s is not valid: %v. Fix or remove the file.", path, err)
	}
	config.profiles = profiles
	config.defaultProfile = defaultProfile
	return config, nil
}

// parseProfileConfig validates a parsed config.yaml the way the CLI's
// _config_problem does. Problems never quote a profile name that failed the
// name rule, because such a value is often a pasted token.
func parseProfileConfig(data []byte) (profiles map[string]profileDefinition, defaultProfile string, err error) {
	var raw any
	if unmarshalErr := yaml.Unmarshal(data, &raw); unmarshalErr != nil {
		// The parser's own message is not included: yaml.v3 quotes the offending
		// key, and a key pasted into this file can be a token.
		return nil, "", newProfileError("%s", yamlProblem(unmarshalErr))
	}
	if raw == nil {
		return map[string]profileDefinition{}, "", nil
	}
	root, ok := raw.(map[string]any)
	if !ok {
		return nil, "", errors.New("the file must be a mapping")
	}

	if value, present := root["default_profile"]; present && value != nil {
		name, ok := value.(string)
		if !ok {
			return nil, "", errors.New("'default_profile' must be a string")
		}
		defaultProfile = name
	}

	profiles = map[string]profileDefinition{}
	value, present := root["profiles"]
	if !present {
		return profiles, defaultProfile, nil
	}
	entries, ok := value.(map[string]any)
	if !ok {
		return nil, "", errors.New("'profiles' must be a mapping")
	}
	for name, rawProfile := range entries {
		if !validProfileName(name) {
			return nil, "", newProfileError("a profile name is not valid; profile names are %s", profileNameRule)
		}
		profile, ok := rawProfile.(map[string]any)
		if !ok {
			return nil, "", newProfileError("profile %q must be a mapping", name)
		}
		environment, present := profile["environment"]
		if !present {
			return nil, "", newProfileError("profile %q has no 'environment'", name)
		}
		environmentName, ok := environment.(string)
		if !ok {
			return nil, "", newProfileError("'environment' of profile %q must be a string", name)
		}
		for _, field := range []string{"org", "cloud", "project"} {
			if value, present := profile[field]; present {
				if _, ok := value.(string); !ok {
					return nil, "", newProfileError("%q of profile %q must be a string", field, name)
				}
			}
		}
		profiles[name] = profileDefinition{environment: environmentName}
	}
	return profiles, defaultProfile, nil
}

// readProfileTokenFile reads and validates ~/.anyscale/tokens/<name>.json. A
// missing file is not an error; exists reports whether there was one. Neither
// error message quotes a value from the file. The profile's token variable
// cannot bypass a broken file: the file is read first, and only a built-in
// environment can drop it and use the variable (a custom environment still
// needs the file for its host).
func readProfileTokenFile(name, selectedBy, environment string) (profileTokenFile, error) {
	path, err := profileTokenPath(name)
	if err != nil {
		return profileTokenFile{}, err
	}
	_, builtin := builtinEnvironmentHosts[environment]
	envVar := profileTokenEnvVar(name)
	if !localCredentialFilesAllowed() {
		if os.Getenv(envVar) != "" {
			// An explicit env token needs no local file (and for a built-in
			// environment, neither does the host); report it refused without
			// reading it, so a custom environment can name the opt-in.
			return profileTokenFile{Path: path, Refused: true}, nil
		}
		return profileTokenFile{}, newProfileError("%v: refusing to read %s for profile %q (selected by %s); set %s=1 to opt in, or run the acceptance suite through `make testacc` (which supplies its token explicitly)", errLocalCredentialsRefused, path, name, selectedBy, realCredentialsOptInEnv)
	}
	file := profileTokenFile{Path: path}

	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return file, nil
	}
	if err != nil {
		if builtin {
			return file, newProfileError("The token file %s (selected by %s) could not be read: %v. Fix its permissions, or remove it and set %s.", path, selectedBy, err, envVar)
		}
		return file, newProfileError("The token file %s (selected by %s) could not be read: %v. Fix its permissions.", path, selectedBy, err)
	}
	file.Exists = true

	var raw any
	if unmarshalErr := json.Unmarshal(data, &raw); unmarshalErr != nil {
		// No parser detail: the message is written for the reader, and a parse
		// error is not worth risking a fragment of the file's content for.
		if builtin {
			return file, newProfileError("The token file %s (selected by %s) is not valid JSON. Fix it, or remove it and set %s.", path, selectedBy, envVar)
		}
		return file, newProfileError("The token file %s (selected by %s) is not valid JSON. Fix it.", path, selectedBy)
	}
	fields, ok := raw.(map[string]any)
	if !ok {
		if builtin {
			return file, newProfileError("The token file %s (selected by %s) must hold the strings 'cli_token' and 'host'. Fix it, or remove it and set %s.", path, selectedBy, envVar)
		}
		return file, newProfileError("The token file %s (selected by %s) must hold the strings 'cli_token' and 'host'. Fix it.", path, selectedBy)
	}
	token, tokenOK := fields["cli_token"].(string)
	host, hostOK := fields["host"].(string)
	if !tokenOK || !hostOK {
		if builtin {
			return file, newProfileError("The token file %s (selected by %s) must hold the strings 'cli_token' and 'host'. Fix it, or remove it and set %s.", path, selectedBy, envVar)
		}
		return file, newProfileError("The token file %s (selected by %s) must hold the strings 'cli_token' and 'host'. Fix it.", path, selectedBy)
	}
	file.Token = token
	file.Host = host
	return file, nil
}

// findProfilePin returns the profile name and path of the `.anyscale/profile`
// pin that the CLI would honor walking up from the physical working directory,
// or empty strings when there is none. Because the walk starts from the real
// path, a directory reached through a symlink to another location does not see
// a pin above the symlink, as the CLI does not. $HOME itself is skipped, both
// as given and symlink-resolved, as the CLI skips it. A pin the provider
// cannot accept is an error rather than "no pin": treating it as absent would
// let the default profile silently authenticate as a different identity. A pin
// owned by another user, or under another user's .anyscale folder with a
// visible profile entry, is also an error. The CLI skips those; this provider
// errors on purpose, because skipping could silently select another
// organization, and an error can be relaxed later. A missing folder, a
// non-directory, and another user's folder with no visible profile entry or
// that cannot be searched are skipped; only an .anyscale folder with no
// visible pin is ignored.
func findProfilePin() (name, path string, err error) {
	// syscall.Getwd ignores $PWD, as the CLI's os.getcwd does; os.Getwd would
	// follow a shell alias instead of the physical directory.
	dir, err := syscall.Getwd()
	if err != nil {
		return "", "", newProfileError("The working directory could not be determined, so the provider could not check for an .anyscale/profile pin: %v", err)
	}
	// ~/.anyscale is the CLI's own folder, not a project pin. Skip both the
	// logical home and its symlink-resolved path, as the CLI's _find_pin does.
	// Resolve the original value first, then anchor any relative result to the
	// physical working directory; filepath.Abs would follow $PWD.
	homePath := func(path string) string {
		path = filepath.Clean(path)
		if !filepath.IsAbs(path) {
			path = filepath.Join(dir, path)
		}
		return filepath.Clean(path)
	}
	homes := map[string]struct{}{}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		homes[homePath(home)] = struct{}{}
		if resolved, err := filepath.EvalSymlinks(home); err == nil {
			homes[homePath(resolved)] = struct{}{}
		}
	}

	for {
		if _, isHome := homes[filepath.Clean(dir)]; !isHome {
			candidate := filepath.Join(dir, ".anyscale", "profile")
			pinName, isPin, err := readProfilePin(candidate)
			if err != nil {
				return "", "", err
			}
			if isPin {
				return pinName, candidate, nil
			}
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", "", nil
		}
		dir = parent
	}
}

// readProfilePin reports whether path is a pin the CLI would honor and returns
// its profile name: a regular file that is not a symlink, at most 256 bytes,
// holding one valid profile name after an optional leading UTF-8 byte order
// mark.
//
// It returns "", false, nil when there is no pin at path, or when the
// .anyscale folder belongs to another user and has no visible profile entry or
// cannot be searched. A pin owned by another user, or under another user's
// .anyscale folder with a visible profile entry, is an error and is never
// opened or followed. The CLI skips those; this provider errors on purpose
// because skipping could silently select another organization, and an error
// can be relaxed later. Any other unusable pin is an error rather than "no
// pin": treating it as absent would let the default profile silently
// authenticate as a different identity. An error names the path, the problem
// and the fix, and never repeats the file's content, which may be a pasted
// token.
func readProfilePin(path string) (pinName string, isPin bool, err error) {
	folder := filepath.Dir(path)

	folderInfo, err := os.Lstat(folder)
	if err != nil {
		// A missing .anyscale folder, a non-directory in its place, or a folder
		// that cannot be searched is not a pin.
		if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) || errors.Is(err, fs.ErrPermission) {
			return "", false, nil
		}
		return "", false, profilePinReadError(path, err)
	}
	folderOwned := pinOwnedByUser(folder, folderInfo)

	info, err := os.Lstat(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) {
			return "", false, nil
		}
		// Another user's .anyscale folder can live in a shared folder such as
		// /tmp and be unsearchable; skip it and keep walking up.
		if !folderOwned && errors.Is(err, fs.ErrPermission) {
			return "", false, nil
		}
		return "", false, profilePinReadError(path, err)
	}

	if isSymlink(folderInfo) {
		return "", false, profilePinProblemError(path, "is a symbolic link")
	}
	// Never open or follow a pin owned by another user, or a pin under another
	// user's .anyscale folder with a visible profile entry. The CLI skips
	// these; this provider errors on purpose because skipping could silently
	// select another organization, and an error can be relaxed later.
	if !folderOwned || !pinOwnedByUser(path, info) {
		return "", false, profilePinOwnershipError(path)
	}
	if isSymlink(info) {
		return "", false, profilePinProblemError(path, "is a symbolic link")
	}
	if !info.Mode().IsRegular() {
		return "", false, profilePinProblemError(path, "is not a regular file")
	}

	file, err := os.Open(path)
	if err != nil {
		return "", false, profilePinReadError(path, err)
	}
	defer func() { _ = file.Close() }()

	// Read one byte past the limit so an oversized file is detected without
	// reading all of it.
	data, err := io.ReadAll(io.LimitReader(file, profilePinMaxBytes+1))
	if err != nil {
		return "", false, profilePinReadError(path, err)
	}
	if len(data) > profilePinMaxBytes {
		return "", false, profilePinProblemError(path, fmt.Sprintf("is larger than %d bytes", profilePinMaxBytes))
	}
	// Some Windows editors start a UTF-8 file with a byte order mark; strip
	// one, as the CLI's UTF-8-sig decoding does.
	data = bytes.TrimPrefix(data, utf8BOM)
	if !utf8.Valid(data) {
		return "", false, profilePinProblemError(path, "is not UTF-8 text")
	}
	pinName = strings.TrimSpace(string(data))
	if !validProfileName(pinName) {
		return "", false, profilePinProblemError(path, "does not hold one profile name")
	}
	return pinName, true, nil
}

const (
	// profilePinMaxBytes is the largest file that can be a profile pin.
	profilePinMaxBytes = 256

	// profilePinFix is the fix every profile pin error names.
	profilePinFix = "Fix or delete it, or set `profile`, ANYSCALE_PROFILE or ANYSCALE_CLI_TOKEN instead."
)

var utf8BOM = []byte{0xEF, 0xBB, 0xBF}

// pinOwnedByUser reports whether the current user owns path. It is a variable
// so tests can simulate a file owned by another user without root; the default
// mirrors the CLI's _owned_by_user through fileOwnedByUser.
var pinOwnedByUser = func(_ string, info fs.FileInfo) bool {
	return fileOwnedByUser(info)
}

// isSymlink reports whether info describes a symbolic link without following
// it, so a linked .anyscale folder or pin is refused before the file is opened.
func isSymlink(info fs.FileInfo) bool {
	return info.Mode()&fs.ModeSymlink != 0
}

// profilePinProblemError reports a profile pin that is present but not usable.
// It names the path, the problem and the fix, and never repeats the file's
// content, which may be a pasted token.
func profilePinProblemError(path, problem string) error {
	return newProfileError(
		"The profile pin %s %s. A profile pin must be a regular file that holds one profile name. %s",
		path, problem, profilePinFix)
}

// profilePinOwnershipError reports a profile pin owned by another user, or
// under an .anyscale folder owned by another user. Its content is never read,
// so it is never repeated.
func profilePinOwnershipError(path string) error {
	return newProfileError(
		"The profile pin %s or its .anyscale folder is owned by another user. "+
			"Change its owner to yourself, or set `profile`, ANYSCALE_PROFILE or ANYSCALE_CLI_TOKEN instead.",
		path)
}

// profilePinReadError reports a profile pin that could not be inspected or
// read. The underlying error names the path and the OS problem, never the
// file's content.
func profilePinReadError(path string, err error) error {
	return newProfileError("The profile pin %s could not be read: %v. %s", path, err, profilePinFix)
}
