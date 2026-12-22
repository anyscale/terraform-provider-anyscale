package acctest

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

// A sweep resolves credentials once, before the sweep-target org guard, and
// every sweeper then uses exactly those credentials through GetTestClient.
// These tests cover the properties that keeps: the guard refuses a mock org
// without the fixture cloud, changing the profile or environment after
// resolution does not move the client, an unresolvable credential refuses the
// sweep before any request, and sweepers keep the fixed credentials after a
// passing guard.

const sweepGuardProfileSubprocessEnv = "ANYSCALE_TEST_SWEEP_GUARD_PROFILE_SUBPROCESS"
const sweepGuardNoCredsSubprocessEnv = "ANYSCALE_TEST_SWEEP_GUARD_NOCREDS_SUBPROCESS"
const sweepGuardEmptyFlagSubprocessEnv = "ANYSCALE_TEST_SWEEP_GUARD_EMPTY_FLAG_SUBPROCESS"
const sweepReuseSubprocessEnv = "ANYSCALE_TEST_SWEEP_REUSE_SUBPROCESS"

// sweepSubprocessEnv returns the current environment with every Anyscale
// credential and host selector removed, HOME pointed at home, and the given
// entries appended, so a developer's or CI's own credentials never decide a
// subprocess test.
func sweepSubprocessEnv(home string, extra ...string) []string {
	drop := map[string]bool{
		"ANYSCALE_CLI_TOKEN":             true,
		"ANYSCALE_PROFILE":               true,
		"ANYSCALE_HOST":                  true,
		"ANYSCALE_API_URL":               true,
		"ANYSCALE_API_HOST":              true,
		"ANYSCALE_TEST_REAL_CREDENTIALS": true,
		"HOME":                           true,
		"USERPROFILE":                    true,
	}
	env := make([]string, 0, len(os.Environ())+len(extra)+8)
	for _, entry := range os.Environ() {
		name, _, _ := strings.Cut(entry, "=")
		if drop[name] || strings.HasPrefix(name, "ANYSCALE_TOKEN__") || strings.HasPrefix(name, "ANYSCALE_SWEEP_") {
			continue
		}
		env = append(env, entry)
	}
	env = append(env,
		"HOME="+home,
		"USERPROFILE="+home,
		"ANYSCALE_TEST_REAL_CREDENTIALS=1",
		"TF_ACC=1",
		"ANYSCALE_SWEEP_DRY_RUN=1",
	)
	return append(env, extra...)
}

func runSweepSubprocess(dir string, env []string, args ...string) (string, error) {
	if len(args) == 0 {
		args = []string{"-sweep=anyscale", "-sweep-run="}
	}
	cmd := exec.Command(os.Args[0], args...)
	cmd.Dir = dir
	cmd.Env = env
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// defaultProfileConfig returns a config.yaml selecting default_profile, with
// both profiles defined as the same custom environment so each profile's host
// comes from its own token file.
func defaultProfileConfig(defaultProfile string) string {
	return fmt.Sprintf("default_profile: %s\nprofiles:\n  first:\n    environment: mock-local\n  second:\n    environment: mock-local\n", defaultProfile)
}

// TestSweepCredentialsFixedBeforeOrgGuard runs a sweep subprocess whose
// default_profile points at a mock org without the fixture cloud. The mock
// rewrites default_profile to another profile after the first request, as an
// edit during a long sweep would. The guard must refuse, and every request it
// makes must still carry the first profile's token: resolution happens once,
// before the guard, and every GetTestClient call reuses it.
func TestSweepCredentialsFixedBeforeOrgGuard(t *testing.T) {
	if os.Getenv(sweepGuardProfileSubprocessEnv) == "1" {
		t.Fatal("guard did not fire: TestMain allowed a sweep whose org lacks the fixture cloud")
		return
	}

	home := t.TempDir()
	dir := t.TempDir()
	configPath := filepath.Join(home, ".anyscale", "config.yaml")

	var mu sync.Mutex
	var auths []string
	rewritten := false

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasPrefix(r.URL.Path, "/api/v2/clouds/"):
			mu.Lock()
			auths = append(auths, r.Header.Get("Authorization"))
			if !rewritten {
				rewritten = true
				_ = os.WriteFile(configPath, []byte(defaultProfileConfig("second")), 0o600)
			}
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprint(w, `{"results":[],"metadata":{"next_paging_token":null}}`)
		case r.URL.Path == "/api/v2/userinfo/":
			mu.Lock()
			auths = append(auths, r.Header.Get("Authorization"))
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprint(w, `{"result":{"email":"nobody@example.com","organizations":[{"id":"org_x","name":"Mock Org Without Fixture"}]}}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	writeCredentialResolutionFile(t, home, ".anyscale/config.yaml", defaultProfileConfig("first"))
	writeCredentialResolutionFile(t, home, ".anyscale/tokens/first.json",
		`{"cli_token":"first-token","host":"`+srv.URL+`"}`)
	writeCredentialResolutionFile(t, home, ".anyscale/tokens/second.json",
		`{"cli_token":"second-token","host":"`+srv.URL+`"}`)

	out, err := runSweepSubprocess(dir, sweepSubprocessEnv(home, sweepGuardProfileSubprocessEnv+"=1"))
	if err == nil {
		t.Fatalf("expected the guard to refuse with a non-zero exit; got exit 0.\noutput:\n%s", out)
	}
	exitErr, ok := err.(*exec.ExitError)
	if !ok {
		t.Fatalf("expected an ExitError from the subprocess, got %T: %v\noutput:\n%s", err, err, out)
	}
	if code := exitErr.ExitCode(); code != 1 {
		t.Errorf("expected exit code 1 from the refusal, got %d\noutput:\n%s", code, out)
	}
	for _, want := range []string{"REFUSING TO SWEEP", defaultKnownGoodCloudName, "Mock Org Without Fixture"} {
		if !strings.Contains(out, want) {
			t.Errorf("refusal message missing %q; got:\n%s", want, out)
		}
	}

	mu.Lock()
	gotAuths := append([]string(nil), auths...)
	mu.Unlock()
	if len(gotAuths) < 2 {
		t.Fatalf("expected the guard to query clouds and userinfo; got %d requests", len(gotAuths))
	}
	for _, auth := range gotAuths {
		if auth != "Bearer first-token" {
			t.Errorf("guard and diagnostics used %q, want the credentials fixed before the guard (Bearer first-token)", auth)
		}
	}
}

// TestSweepCredentialsFrozenAfterResolution checks in-process that once
// resolveSweepCredentials has run, rewriting the default profile, the token
// files or the environment that selects credentials changes neither the token
// nor the host GetTestClient returns.
func TestSweepCredentialsFrozenAfterResolution(t *testing.T) {
	home := isolateCredentialResolutionEnv(t)
	t.Chdir(t.TempDir())
	t.Cleanup(func() { setFixedSweepCredentials(nil) })

	var mu sync.Mutex
	var auths []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasPrefix(r.URL.Path, "/api/v2/clouds/"):
			mu.Lock()
			auths = append(auths, r.Header.Get("Authorization"))
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprint(w, `{"results":[],"metadata":{"next_paging_token":null}}`)
		case r.URL.Path == "/api/v2/userinfo/":
			mu.Lock()
			auths = append(auths, r.Header.Get("Authorization"))
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprint(w, `{"result":{"email":"nobody@example.com","organizations":[{"id":"org_x","name":"Mock Org Without Fixture"}]}}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	writeCredentialResolutionFile(t, home, ".anyscale/config.yaml", defaultProfileConfig("first"))
	writeCredentialResolutionFile(t, home, ".anyscale/tokens/first.json",
		`{"cli_token":"sweep-token","host":"`+srv.URL+`"}`)
	writeCredentialResolutionFile(t, home, ".anyscale/tokens/second.json",
		`{"cli_token":"other-token","host":"http://127.0.0.1:9"}`)

	if err := resolveSweepCredentials(); err != nil {
		t.Fatalf("resolveSweepCredentials: %v", err)
	}
	if err := assertSweepTargetOrg(); err == nil {
		t.Fatal("assertSweepTargetOrg accepted a mock org without the fixture cloud")
	} else {
		for _, want := range []string{defaultKnownGoodCloudName, "Mock Org Without Fixture"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("refusal missing %q: %v", want, err)
			}
		}
	}

	check := func(step string) {
		t.Helper()
		client, err := GetTestClient()
		if err != nil {
			t.Fatalf("%s: GetTestClient: %v", step, err)
		}
		if client.Token != "sweep-token" {
			t.Errorf("%s: token changed to %q, want sweep-token", step, client.Token)
		}
		if client.BaseURL != srv.URL {
			t.Errorf("%s: host changed to %q, want %q", step, client.BaseURL, srv.URL)
		}
	}

	// 1. Rewrite the default_profile and the first profile's token file.
	writeCredentialResolutionFile(t, home, ".anyscale/config.yaml", defaultProfileConfig("second"))
	writeCredentialResolutionFile(t, home, ".anyscale/tokens/first.json",
		`{"cli_token":"rewritten-token","host":"http://127.0.0.1:10"}`)
	check("after rewriting default_profile and token file")

	// 2. Select another profile explicitly through the environment.
	t.Setenv("ANYSCALE_PROFILE", "second")
	check("after changing ANYSCALE_PROFILE")

	// 3. Change the token and host selected from the environment.
	t.Setenv("ANYSCALE_PROFILE", "")
	t.Setenv("ANYSCALE_CLI_TOKEN", "env-token")
	t.Setenv("ANYSCALE_API_URL", "http://127.0.0.1:11")
	check("after changing ANYSCALE_CLI_TOKEN and ANYSCALE_API_URL")

	mu.Lock()
	gotAuths := append([]string(nil), auths...)
	mu.Unlock()
	for _, auth := range gotAuths {
		if auth != "Bearer sweep-token" {
			t.Errorf("request used %q, want Bearer sweep-token", auth)
		}
	}
}

// TestSweepRefusesUnresolvableCredentialsBeforeAnyRequest runs a sweep with no
// credentials at all. It must refuse for the resolution failure, before the
// guard or a sweeper sends any request.
func TestSweepRefusesUnresolvableCredentialsBeforeAnyRequest(t *testing.T) {
	if os.Getenv(sweepGuardNoCredsSubprocessEnv) == "1" {
		t.Fatal("TestMain allowed a sweep without resolvable credentials")
		return
	}

	home := t.TempDir()
	dir := t.TempDir()

	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprint(w, `{"results":[],"metadata":{"next_paging_token":null}}`)
	}))
	defer srv.Close()

	out, err := runSweepSubprocess(dir, sweepSubprocessEnv(home,
		sweepGuardNoCredsSubprocessEnv+"=1",
		"ANYSCALE_API_URL="+srv.URL,
	))
	if err == nil {
		t.Fatalf("expected the sweep to refuse without credentials; got exit 0.\noutput:\n%s", out)
	}
	exitErr, ok := err.(*exec.ExitError)
	if !ok {
		t.Fatalf("expected an ExitError from the subprocess, got %T: %v\noutput:\n%s", err, err, out)
	}
	if code := exitErr.ExitCode(); code != 1 {
		t.Errorf("expected exit code 1, got %d\noutput:\n%s", code, out)
	}
	for _, want := range []string{"REFUSING TO SWEEP", "cannot resolve Anyscale credentials for this sweep"} {
		if !strings.Contains(out, want) {
			t.Errorf("refusal missing %q; got:\n%s", want, out)
		}
	}
	if strings.Contains(out, "cannot confirm this is the acceptance-test organization") {
		t.Errorf("sweep reached the org guard instead of refusing credential resolution:\n%s", out)
	}
	if got := requests.Load(); got != 0 {
		t.Errorf("sweep made %d HTTP requests before refusing; want 0\noutput:\n%s", got, out)
	}
}

// TestSweepRefusesEmptyParsedSweepFlagBeforeAnyRequest covers arguments that
// look like a sweep to the raw argument scan but leave the parsed -sweep flag
// empty. TestMain must refuse before resolving credentials or making a request,
// rather than letting resource.TestMain run normal tests with sweep credentials.
func TestSweepRefusesEmptyParsedSweepFlagBeforeAnyRequest(t *testing.T) {
	if os.Getenv(sweepGuardEmptyFlagSubprocessEnv) == "1" {
		t.Fatal("TestMain allowed a sweep whose parsed -sweep flag is empty")
	}

	home := t.TempDir()
	dir := t.TempDir()

	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprint(w, `{"results":[],"metadata":{"next_paging_token":null}}`)
	}))
	defer srv.Close()

	out, err := runSweepSubprocess(dir, sweepSubprocessEnv(home,
		sweepGuardEmptyFlagSubprocessEnv+"=1",
		"ANYSCALE_CLI_TOKEN=fake-token",
		"ANYSCALE_API_URL="+srv.URL,
	), "-sweep=anyscale", "-sweep=", "-sweep-run=")
	if err == nil {
		t.Fatalf("expected the empty parsed -sweep flag to be refused; got exit 0.\noutput:\n%s", out)
	}
	exitErr, ok := err.(*exec.ExitError)
	if !ok {
		t.Fatalf("expected an ExitError from the subprocess, got %T: %v\noutput:\n%s", err, err, out)
	}
	if code := exitErr.ExitCode(); code != 1 {
		t.Errorf("expected exit code 1, got %d\noutput:\n%s", code, out)
	}
	for _, want := range []string{"REFUSING TO SWEEP", "parsed -sweep flag is empty"} {
		if !strings.Contains(out, want) {
			t.Errorf("refusal missing %q; got:\n%s", want, out)
		}
	}
	if got := requests.Load(); got != 0 {
		t.Errorf("sweep made %d HTTP requests before refusing; want 0\noutput:\n%s", got, out)
	}
}

// The guard passes and a sweeper runs: its requests must carry the credentials
// fixed before the guard, even though default_profile changes mid-run.
func TestSweepersReuseGuardCredentials(t *testing.T) {
	if os.Getenv(sweepReuseSubprocessEnv) == "1" {
		return
	}
	home, dir := t.TempDir(), t.TempDir()
	configPath := filepath.Join(home, ".anyscale", "config.yaml")

	var mu sync.Mutex
	var seen []string
	var rewriteErr error
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		seen = append(seen, r.URL.Path+" "+r.Header.Get("Authorization"))
		if len(seen) == 1 {
			rewriteErr = os.WriteFile(configPath, []byte(defaultProfileConfig("second")), 0o600)
		}
		w.Header().Set("Content-Type", "application/json")
		if strings.HasPrefix(r.URL.Path, "/api/v2/clouds") {
			_, _ = fmt.Fprintf(w, `{"results":[{"id":"cld_x","name":%q}],"metadata":{"next_paging_token":null}}`, defaultKnownGoodCloudName)
			return
		}
		_, _ = fmt.Fprint(w, `{"results":[],"metadata":{"next_paging_token":null}}`)
	}))
	defer srv.Close()

	writeCredentialResolutionFile(t, home, ".anyscale/config.yaml", defaultProfileConfig("first"))
	writeCredentialResolutionFile(t, home, ".anyscale/tokens/first.json", `{"cli_token":"first-token","host":"`+srv.URL+`"}`)
	writeCredentialResolutionFile(t, home, ".anyscale/tokens/second.json", `{"cli_token":"second-token","host":"`+srv.URL+`"}`)

	out, err := runSweepSubprocess(dir, sweepSubprocessEnv(home, sweepReuseSubprocessEnv+"=1"),
		"-sweep=anyscale", "-sweep-run=anyscale_project")
	if err != nil {
		t.Fatalf("sweep failed: %v\n%s", err, out)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(seen) == 0 {
		t.Fatalf("no requests recorded\n%s", out)
	}
	if !strings.HasPrefix(seen[0], "/api/v2/clouds") {
		t.Fatalf("first request %q, want the guard's /api/v2/clouds request", seen[0])
	}
	if rewriteErr != nil {
		t.Fatalf("rewriting default_profile: %v", rewriteErr)
	}
	sweeperRequests := 0
	for _, s := range seen {
		if strings.Contains(s, "project") {
			sweeperRequests++
		}
		if !strings.HasSuffix(s, " Bearer first-token") {
			t.Errorf("request %q, want Bearer first-token", s)
		}
	}
	if sweeperRequests == 0 {
		t.Fatalf("the project sweeper made no request; saw %v\n%s", seen, out)
	}
}
