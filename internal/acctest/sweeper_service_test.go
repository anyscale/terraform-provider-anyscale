package acctest

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/anyscale/terraform-provider-anyscale/internal/provider"
	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
)

func init() {
	resource.AddTestSweepers("anyscale_service", &resource.Sweeper{
		Name: "anyscale_service",
		F:    sweepServices,
	})
}

// sweepServiceMaxTerminateWait/sweepServiceTerminatePollTick bound the sweeper's own
// terminate-then-wait loop: DELETE /{id} 400s unless current_state is already TERMINATED (the
// resource's own Delete handles the same constraint), so a bare terminate-then-immediate-delete would
// fail here too. Self-contained rather than reusing service_helpers.go's waitForServiceState:
// that helper is unexported (package provider, this file is package acctest), and a sweeper has
// no need for the millisecond-injectable timing that helper's unit tests rely on - a real,
// several-minute bound is the right shape for a background cleanup job.
//
// sweepServiceMaxTerminateWait bounds the whole batch, not each service: every terminate is sent
// first and one poll loop then waits for all of them, so a slow service cannot starve the rest
// (a CI cleanup step after a cancel has only a short window). Variables so tests can shorten them.
//
// sweepServiceRelistDelay is how long a run-scoped sweep waits before listing again: a create the
// cancelled test already sent can finish server-side after the first list, and its service would
// otherwise be missed.
var (
	sweepServiceMaxTerminateWait  = 5 * time.Minute
	sweepServiceTerminatePollTick = 10 * time.Second
	sweepServiceRelistDelay       = 60 * time.Second
	// sweepServiceRequestTimeout caps one terminate, poll or delete request, so a hung connection
	// cannot hold the sweep past its deadlines.
	sweepServiceRequestTimeout = 30 * time.Second
)

type sweepServiceResult struct {
	ID           string `json:"id"`
	Name         string `json:"name"`
	CreatedAt    string `json:"created_at"`
	CurrentState string `json:"current_state"`
}

type sweepServiceListResponse struct {
	Results  []sweepServiceResult `json:"results"`
	Metadata struct {
		NextPagingToken *string `json:"next_paging_token"`
	} `json:"metadata"`
}

// sweepServices deletes test services whose names start with a sweepable prefix and whose age
// exceeds the minimum threshold - mirrors sweepProjects/sweepClouds' shape (list all, filter
// client-side by prefix+age, since this endpoint has no name_contains-style server-side filter
// this sweeper needs to rely on).
func sweepServices(_ string) error {
	client, err := GetTestClient()
	if err != nil {
		if os.Getenv(sweepNameContainsEnv) != "" {
			// A scoped cleanup exists to terminate live services; skipping it
			// quietly would leave them running.
			return fmt.Errorf("scoped service sweep cannot run: %w", err)
		}
		log.Printf("[sweep:anyscale_service] skipping: %v", err)
		return nil
	}

	cutoff, minAge, err := sharedSweepCutoff()
	if err != nil {
		return err
	}
	return sweepServicesWithClient(context.Background(), client, cutoff, minAge, os.Getenv(sweepNameContainsEnv))
}

func sweepServicesWithClient(ctx context.Context, client *provider.Client, cutoff time.Time, minAge time.Duration, nameContains string) error {
	if err := requireFilterForZeroAge(minAge, nameContains); err != nil {
		// Defense in depth: sharedSweepCutoff already refuses this, but a caller that passes a zero
		// age with a broad filter would otherwise select every test service with no age gate.
		return err
	}

	services, err := listAllServicesForSweep(ctx, client)
	if err != nil {
		return err
	}

	log.Printf("[sweep:anyscale_service] listed %d service(s); min-age=%s name-contains=%q", len(services), minAge, nameContains)

	// A zero min age only exists for a run-scoped sweep (the guard in sharedSweepCutoff requires
	// the run tag), and there the tag is the authority: a missing or future created_at must not
	// hide a service that is live and counting against the quota.
	runScoped := minAge <= 0
	seen := map[string]bool{}
	selectFrom := func(all []sweepServiceResult) []sweepServiceResult {
		var out []sweepServiceResult
		for _, s := range all {
			if seen[s.ID] || !serviceSweepSelects(s.Name, nameContains) {
				continue
			}
			if !runScoped {
				createdAt, perr := time.Parse(time.RFC3339, s.CreatedAt)
				if perr != nil {
					log.Printf("[sweep:anyscale_service] skip %s (%s): unparseable created_at %q: %v", s.ID, s.Name, s.CreatedAt, perr)
					continue
				}
				if createdAt.After(cutoff) {
					log.Printf("[sweep:anyscale_service] skip %s (%s): too young (created %s)", s.ID, s.Name, s.CreatedAt)
					continue
				}
			}
			seen[s.ID] = true
			out = append(out, s)
		}
		return out
	}
	selected := selectFrom(services)

	var relist func() ([]sweepServiceResult, error)
	// The re-list costs a minute, and the late-create race exists only after a cancel or failure,
	// so CI turns it off for a run that succeeded (ANYSCALE_SWEEP_RELIST=false).
	if runScoped && os.Getenv("ANYSCALE_SWEEP_RELIST") != "false" {
		relist = func() ([]sweepServiceResult, error) {
			again, err := listAllServicesForSweep(ctx, client)
			if err != nil {
				return nil, err
			}
			return selectFrom(again), nil
		}
	}
	swept, failures := sweepDeleteServices(ctx, client, selected, relist)

	log.Printf("[sweep:anyscale_service] swept=%d failed=%d", swept, len(failures))
	if len(failures) > 0 {
		return fmt.Errorf("service sweep had %d failure(s): %s", len(failures), strings.Join(failures, "; "))
	}
	return nil
}

// serviceSweepSelects reports whether the sweeper may delete a service by name:
// it needs a sweepable prefix and, when a filter is set, to contain it.
func serviceSweepSelects(name, nameContains string) bool {
	if !hasAnyPrefix(name, sweepableResourcePrefixes) {
		return false
	}
	return nameContains == "" || strings.Contains(name, nameContains)
}

func listAllServicesForSweep(ctx context.Context, client *provider.Client) ([]sweepServiceResult, error) {
	return provider.PaginatedRequest(ctx, client, "/api/v2/services-v2/", url.Values{},
		func(body []byte) ([]sweepServiceResult, *string, error) {
			var page sweepServiceListResponse
			if err := json.Unmarshal(body, &page); err != nil {
				return nil, nil, fmt.Errorf("parse services response: %w", err)
			}
			return page.Results, page.Metadata.NextPagingToken, nil
		},
	)
}

// TestListAllServicesForSweep_MultiPage proves listAllServicesForSweep actually follows
// next_paging_token across pages instead of silently truncating to page one - mirrors
// TestListAllProjectsForSweep_MultiPage's guard for the identical class of bug.
func TestListAllServicesForSweep_MultiPage(t *testing.T) {
	var requestCount atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		call := requestCount.Add(1)
		if call == 1 {
			if got := r.URL.Query().Get("paging_token"); got != "" {
				t.Errorf("first request should not carry a paging_token, got %q", got)
			}
			w.WriteHeader(http.StatusOK)
			_, _ = fmt.Fprint(w, `{"results":[{"id":"svc1","name":"tfacc-one","current_state":"RUNNING","created_at":"2020-01-01T00:00:00Z"}],"metadata":{"next_paging_token":"page2"}}`)
			return
		}
		if got := r.URL.Query().Get("paging_token"); got != "page2" {
			t.Errorf("second request should carry paging_token=page2 as a query param, got %q", got)
		}
		w.WriteHeader(http.StatusOK)
		_, _ = fmt.Fprint(w, `{"results":[{"id":"svc2","name":"tfacc-two","current_state":"RUNNING","created_at":"2020-01-01T00:00:00Z"}],"metadata":{"next_paging_token":null}}`)
	}))
	defer server.Close()

	client := provider.NewClientWithToken(server.URL, "test-token")
	services, err := listAllServicesForSweep(context.Background(), client)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if requestCount.Load() != 2 {
		t.Fatalf("expected 2 requests (one per page), got %d", requestCount.Load())
	}
	if len(services) != 2 {
		t.Fatalf("expected 2 services across both pages, got %d (silent truncation would show up as a short result here)", len(services))
	}
	if services[0].ID != "svc1" || services[1].ID != "svc2" {
		t.Fatalf("expected [svc1, svc2] in page order, got %+v", services)
	}
}

// sweepDeleteServices terminates leaked test services, waits for them to reach TERMINATED (DELETE
// 400s otherwise), then deletes the records. Mirrors the resource's own Delete lifecycle, in three
// phases so the wait is shared: send every terminate, poll all of them against one deadline, then
// delete. It returns how many were removed and one message per failure.
func sweepDeleteServices(ctx context.Context, client *provider.Client, selected []sweepServiceResult, relist func() ([]sweepServiceResult, error)) (int, []string) {
	var failures []string
	if isSweepDryRun() {
		for _, s := range selected {
			log.Printf("[sweep:anyscale_service] DRY-RUN would TERMINATE+DELETE %s (%s)", s.ID, s.Name)
		}
		return len(selected), nil
	}

	pending, ready, failures := terminateServicesForSweep(ctx, client, selected)

	// Late-create race: after a cancel, a create that was already sent can finish after the first
	// list. Wait, list again by the same filter, and terminate whatever is new.
	if relist != nil {
		select {
		case <-ctx.Done():
		case <-time.After(sweepServiceRelistDelay):
		}
		more, err := relist()
		if err != nil {
			failures = append(failures, fmt.Sprintf("second list: %v", err))
		} else if len(more) > 0 {
			log.Printf("[sweep:anyscale_service] second list found %d more matching service(s)", len(more))
			p2, r2, f2 := terminateServicesForSweep(ctx, client, more)
			pending, ready, failures = append(pending, p2...), append(ready, r2...), append(failures, f2...)
		}
	}

	terminated, stuck := waitForServicesTerminatedForSweep(ctx, client, pending)
	ready = append(ready, terminated...)
	for id, msg := range stuck {
		failures = append(failures, fmt.Sprintf("%s: %s", id, msg))
	}

	swept := 0
	for _, s := range ready {
		if err := sweepDeleteServiceRecord(ctx, client, s); err != nil {
			failures = append(failures, fmt.Sprintf("%s (%s): %v", s.ID, s.Name, err))
			continue
		}
		swept++
	}
	return swept, failures
}

// terminateServicesForSweep sends a terminate for every service not already TERMINATED, without
// waiting. pending are the accepted ones, ready the already terminated, failures the rest.
func terminateServicesForSweep(ctx context.Context, client *provider.Client, selected []sweepServiceResult) (pending, ready []sweepServiceResult, failures []string) {
	for _, s := range selected {
		if s.CurrentState == "TERMINATED" {
			ready = append(ready, s)
			continue
		}
		reqCtx, cancel := context.WithTimeout(ctx, sweepServiceRequestTimeout)
		resp, err := client.DoRequest(reqCtx, "POST", fmt.Sprintf("/api/v2/services-v2/%s/terminate", s.ID), nil)
		if err != nil {
			cancel()
			failures = append(failures, fmt.Sprintf("%s (%s): terminate: %v", s.ID, s.Name, err))
			continue
		}
		_ = resp.Body.Close()
		cancel()
		switch resp.StatusCode {
		case http.StatusAccepted:
			pending = append(pending, s)
		case http.StatusNotFound:
			// Already gone (terminated+deleted out-of-band) - nothing left to wait for or delete.
			log.Printf("[sweep:anyscale_service] %s (%s) already gone at terminate", s.ID, s.Name)
		default:
			failures = append(failures, fmt.Sprintf("%s (%s): terminate: unexpected status %d", s.ID, s.Name, resp.StatusCode))
		}
	}
	return pending, ready, failures
}

func sweepDeleteServiceRecord(ctx context.Context, client *provider.Client, s sweepServiceResult) error {
	reqCtx, cancel := context.WithTimeout(ctx, sweepServiceRequestTimeout)
	defer cancel()
	resp, err := client.DoRequest(reqCtx, "DELETE", fmt.Sprintf("/api/v2/services-v2/%s", s.ID), nil)
	if err != nil {
		return fmt.Errorf("delete: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	if sweepDeleteStatusOK(resp.StatusCode) {
		log.Printf("[sweep:anyscale_service] DELETE OK %s (%s): status=%d", s.ID, s.Name, resp.StatusCode)
		return nil
	}
	body, _ := io.ReadAll(resp.Body)
	return fmt.Errorf("delete: unexpected status %d: %s", resp.StatusCode, truncateBody(string(body), 256))
}

// waitForServicesTerminatedForSweep polls every service in pending until each reaches TERMINATED
// (returned, ready to delete), answers 404 or 403 (gone, dropped), or the one shared
// sweepServiceMaxTerminateWait deadline passes. Services still not terminated by then, and any
// whose poll errors, come back in stuck keyed by ID with the reason.
func waitForServicesTerminatedForSweep(ctx context.Context, client *provider.Client, pending []sweepServiceResult) ([]sweepServiceResult, map[string]string) {
	deadline := time.Now().Add(sweepServiceMaxTerminateWait)
	// Every poll runs under this deadline, so a slow request is cut off at it instead of
	// finishing a whole sequential pass first.
	ctx, cancelAll := context.WithDeadline(ctx, deadline)
	defer cancelAll()
	var terminated []sweepServiceResult
	stuck := map[string]string{}
	lastState := map[string]string{}
	for len(pending) > 0 {
		var still []sweepServiceResult
		for _, s := range pending {
			state, gone, err := pollServiceStateForSweep(ctx, client, s.ID)
			switch {
			case err != nil:
				stuck[s.ID] = fmt.Sprintf("(%s) poll for termination: %v", s.Name, err)
			case gone:
				log.Printf("[sweep:anyscale_service] %s (%s) gone while terminating", s.ID, s.Name)
			case state == "TERMINATED":
				terminated = append(terminated, s)
			default:
				lastState[s.ID] = state
				still = append(still, s)
			}
		}
		pending = still
		if len(pending) == 0 {
			break
		}
		if time.Now().After(deadline) {
			for _, s := range pending {
				stuck[s.ID] = fmt.Sprintf("(%s) timed out after %s waiting to terminate (currently %s)", s.Name, sweepServiceMaxTerminateWait, lastState[s.ID])
			}
			break
		}
		select {
		case <-ctx.Done():
			for _, s := range pending {
				stuck[s.ID] = fmt.Sprintf("(%s) %v", s.Name, ctx.Err())
			}
			return terminated, stuck
		case <-time.After(sweepServiceTerminatePollTick):
		}
	}
	return terminated, stuck
}

func pollServiceStateForSweep(ctx context.Context, client *provider.Client, serviceID string) (state string, gone bool, err error) {
	reqCtx, cancel := context.WithTimeout(ctx, sweepServiceRequestTimeout)
	defer cancel()
	resp, err := client.DoRequest(reqCtx, "GET", fmt.Sprintf("/api/v2/services-v2/%s", serviceID), nil)
	if err != nil {
		return "", false, err
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	// 404, or 403 under the newer access model: the backend removes a service that was still
	// starting when it is terminated, and then answers a GET with "permission denied" (the
	// service resource's own Delete treats it the same way). The terminate that came first was
	// accepted with the same token, so a 403 here means gone, not a permission problem.
	if resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusForbidden {
		return "", true, nil
	}
	if resp.StatusCode != http.StatusOK {
		return "", false, fmt.Errorf("unexpected status %d", resp.StatusCode)
	}
	var page struct {
		Result struct {
			CurrentState string `json:"current_state"`
		} `json:"result"`
	}
	if err := json.Unmarshal(body, &page); err != nil {
		return "", false, fmt.Errorf("parse response: %w", err)
	}
	return page.Result.CurrentState, false, nil
}
