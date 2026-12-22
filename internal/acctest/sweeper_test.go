package acctest

import (
	"flag"
	"fmt"
	"net/http"
	"os"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/anyscale/terraform-provider-anyscale/internal/provider"
	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
)

func TestMain(m *testing.M) {
	// First statement, before the sweep-target org guard below: the guard makes
	// its own API calls, and they must be labelled too.
	labelTestTraffic(sweepRequested())
	// Sweep-target org guard. Deliberately here rather than inside each
	// sweeper's F: there are seven registered sweepers, and one added later
	// would silently miss a per-sweeper check. The dry-run flag is the cautionary
	// precedent - it was documented as safe while nothing read it, because the
	// check lived where each sweeper had to remember it (see isSweepDryRun
	// below). One choke point cannot be forgotten.
	sweep := sweepRequested()
	if sweep {
		flag.Parse()
		// sweepRequested() scans raw arguments, so "-sweep=anyscale -sweep=" gets
		// here while the parsed flag is empty. resource.TestMain would then run
		// the normal tests with sweep credentials fixed over their mocks.
		if lookupSweepFlag() == "" {
			fmt.Fprintf(os.Stderr, "\n[sweep] REFUSING TO SWEEP: the parsed -sweep flag is empty even though the arguments request a sweep\n\n")
			os.Exit(1)
		}
		if err := checkNameFilterScope(os.Getenv(sweepNameContainsEnv), lookupSweepRun()); err != nil {
			fmt.Fprintf(os.Stderr, "\n[sweep] REFUSING TO SWEEP: %v\n\n", err)
			os.Exit(1)
		}
		// Credentials are resolved once, before the guard, and every sweeper
		// then uses these same credentials through GetTestClient. A failed
		// resolution refuses the sweep before any request.
		if err := resolveSweepCredentials(); err != nil {
			fmt.Fprintf(os.Stderr, "\n[sweep] REFUSING TO SWEEP: %v\n\n", err)
			os.Exit(1)
		}
		if err := assertSweepTargetOrg(); err != nil {
			fmt.Fprintf(os.Stderr, "\n[sweep] REFUSING TO SWEEP: %v\n\n", err)
			os.Exit(1)
		}
		// resource.TestMain runs the sweepers here and exits with their status,
		// so there is nothing left to check afterwards.
		resource.TestMain(m)
		return
	}

	// A real-API run that followed a slash-only redirect was sent to a
	// non-canonical path: the backend redirected it to the route's registered
	// form, costing a round trip and, behind a Host-rewriting proxy, losing the
	// Authorization header. Fail the run so the literal gets fixed instead.
	var mu sync.Mutex
	var redirects []string
	provider.ObserveSlashRedirects(func(method, from, to string) {
		mu.Lock()
		defer mu.Unlock()
		redirects = append(redirects, method+" "+from+" -> "+to)
	})

	// The rest of resource.TestMain for a normal run, which it cannot do here
	// because it exits before the check below can run.
	flag.Parse()
	exitCode := m.Run()

	mu.Lock()
	recorded := append([]string(nil), redirects...)
	mu.Unlock()
	if realAPIRun() && len(recorded) > 0 {
		fmt.Fprintln(os.Stderr, "\n[acctest] NON-CANONICAL API PATH: the provider followed a slash-only redirect; send the registered form instead:")
		for _, r := range recorded {
			fmt.Fprintln(os.Stderr, "  "+r)
		}
		os.Exit(1)
	}
	os.Exit(exitCode)
}

// realAPIRun reports whether this is a real-API acceptance run: TF_ACC is set
// and credentials resolve. A mock-only run is excluded: its loopback mocks can
// legitimately answer with a redirect, and failing the package after every
// test passed would misreport the run.
func realAPIRun() bool {
	return os.Getenv("TF_ACC") != "" && credentialsAvailable()
}

// labelTestTraffic puts acctest or sweeper at the front of TF_APPEND_USER_AGENT.
// The in-process provider and GetTestClient both read that variable when
// building their User-Agent, so every request this process makes is
// identifiable as test traffic. It goes first, not last: the provider caps the
// appended text, so a long inherited value truncated from the end would
// otherwise cut the label off and make this traffic anonymous again.
func labelTestTraffic(sweep bool) {
	label := "acctest"
	if sweep {
		label = "sweeper"
	}
	_ = os.Setenv("TF_APPEND_USER_AGENT", strings.TrimSpace(label+" "+os.Getenv("TF_APPEND_USER_AGENT")))
}

// isSweepDryRun reports whether ANYSCALE_SWEEP_DRY_RUN is set. Every sweeper's
// delete/archive helper MUST check this immediately before its mutating
// DoRequest call and log-and-return instead of sending it. `make
// sweep-dry-run` is documented as a safe preview; a sweeper that skips this
// check turns that preview into a full-strength sweep (a "dry run" once
// archived 96 real container images that way).
func isSweepDryRun() bool {
	return os.Getenv("ANYSCALE_SWEEP_DRY_RUN") != ""
}

// sweepDeleteStatusOK reports whether a sweeper's delete/archive/invalidate
// response means the resource is gone: accepted, or already absent (404).
func sweepDeleteStatusOK(status int) bool {
	switch status {
	case http.StatusOK, http.StatusAccepted, http.StatusNoContent, http.StatusNotFound:
		return true
	}
	return false
}

// sweepableResourcePrefixes are the only name prefixes any sweeper will ever
// delete - a safety invariant shared across every resource type (cloud,
// compute_config, container_image, project, ...).
// Ephemeral clouds are named "tfacc-ephemeral-<nanos>" (see
// createEphemeralTestCloud), which already starts with "tfacc-", so no
// resource type needs a separate prefix list of its own.
var sweepableResourcePrefixes = []string{"tfacc-", "tf-test-", "tfprovider-"}

// hasAnyPrefix reports whether s starts with any of prefixes. Shared by every
// sweeper's name-matching guard.
func hasAnyPrefix(s string, prefixes []string) bool {
	for _, p := range prefixes {
		if strings.HasPrefix(s, p) {
			return true
		}
	}
	return false
}

// defaultSweepMinAge is the default minimum resource age every sweeper
// requires before it will delete a match, fed through resolveSweepMinAge
// below (overridable via ANYSCALE_SWEEP_MIN_AGE). Shared by every sweeper -
// there is no actual per-resource-type variation today.
const defaultSweepMinAge = 2 * time.Hour

// resolveSweepMinAge returns defaultMinAge, or the ANYSCALE_SWEEP_MIN_AGE
// override if set (time.ParseDuration syntax). Every sweeper uses this same
// age guard to avoid racing live tests.
func resolveSweepMinAge(defaultMinAge time.Duration) (time.Duration, error) {
	raw := os.Getenv("ANYSCALE_SWEEP_MIN_AGE")
	if raw == "" {
		return defaultMinAge, nil
	}
	parsed, err := time.ParseDuration(raw)
	if err != nil {
		return 0, fmt.Errorf("invalid ANYSCALE_SWEEP_MIN_AGE %q: %w", raw, err)
	}
	return parsed, nil
}

// sweepNameContainsEnv narrows the services sweeper to names containing this
// text. CI's per-run cleanup sets it to the run's tag so the sweep touches
// only that run's services and can safely use a zero minimum age.
const sweepNameContainsEnv = "ANYSCALE_SWEEP_NAME_CONTAINS"

// runTagFilterPattern is the only name filter a zero min age accepts: one
// run's tag with both delimiters, as CI builds it ("-r<run id>a<attempt>-").
// Anything looser, such as "-" or "tfacc-", would select every active test
// service.
var runTagFilterPattern = regexp.MustCompile(`^-r[0-9]+a[0-9]+-$`)

// requireFilterForZeroAge refuses a negative min age outright, and a zero min
// age unless the name filter is exactly one run's tag: with no age floor the
// filter is the only thing keeping a sweep off services a live test is using.
func requireFilterForZeroAge(minAge time.Duration, nameContains string) error {
	if minAge < 0 {
		return fmt.Errorf("ANYSCALE_SWEEP_MIN_AGE=%s is negative", minAge)
	}
	if minAge == 0 && !runTagFilterPattern.MatchString(nameContains) {
		return fmt.Errorf("ANYSCALE_SWEEP_MIN_AGE=0 needs %s set to one run's tag, like -r123a1- (got %q): with no age floor a broader filter would delete live test resources", sweepNameContainsEnv, nameContains)
	}
	return nil
}

// checkNameFilterScope refuses a name filter unless the sweep is limited to the
// services sweeper, the only one that honors it. Any other sweeper would ignore
// the filter and delete every matching resource at the (possibly zero) min age.
func checkNameFilterScope(nameContains, sweepRun string) error {
	if nameContains != "" && sweepRun != "anyscale_service" {
		return fmt.Errorf("%s is only honored by the anyscale_service sweeper; run with -sweep-run=anyscale_service (got %q)", sweepNameContainsEnv, sweepRun)
	}
	return nil
}

func lookupSweepRun() string {
	if f := flag.Lookup("sweep-run"); f != nil {
		return f.Value.String()
	}
	return ""
}

func lookupSweepFlag() string {
	if f := flag.Lookup("sweep"); f != nil {
		return f.Value.String()
	}
	return ""
}

// sweepNow is the clock sharedSweepCutoff reads; tests inject a fake.
var sweepNow = time.Now

var (
	sweepCutoffOnce    sync.Once
	sweepCutoffValue   time.Time
	sweepCutoffMinAge  time.Duration
	sweepCutoffInitErr error
)

// sharedSweepCutoff returns the age cutoff (resources created after it are
// too young to delete) and the minimum age it was derived from. It is
// computed once per sweep process, so every sweeper uses the same instant.
// Sweepers run parent-after-child and a long child sweep must not push a
// parent's cutoff later than the child's: a parent that crosses the age line
// mid-sweep would then be deleted while its young child survives.
func sharedSweepCutoff() (time.Time, time.Duration, error) {
	sweepCutoffOnce.Do(func() {
		sweepCutoffMinAge, sweepCutoffInitErr = resolveSweepMinAge(defaultSweepMinAge)
		if sweepCutoffInitErr == nil {
			sweepCutoffInitErr = requireFilterForZeroAge(sweepCutoffMinAge, os.Getenv(sweepNameContainsEnv))
		}
		sweepCutoffValue = sweepNow().Add(-sweepCutoffMinAge)
	})
	return sweepCutoffValue, sweepCutoffMinAge, sweepCutoffInitErr
}

func TestSweepDeleteStatusOK(t *testing.T) {
	for status, want := range map[int]bool{
		200: true, 202: true, 204: true, 404: true,
		201: false, 400: false, 403: false, 409: false, 500: false, 503: false,
	} {
		if got := sweepDeleteStatusOK(status); got != want {
			t.Errorf("sweepDeleteStatusOK(%d) = %v, want %v", status, got, want)
		}
	}
}
