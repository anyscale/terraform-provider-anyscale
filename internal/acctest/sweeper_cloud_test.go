package acctest

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/anyscale/terraform-provider-anyscale/internal/provider"
	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
)

func init() {
	resource.AddTestSweepers("anyscale_cloud", &resource.Sweeper{
		Name:         "anyscale_cloud",
		Dependencies: []string{"anyscale_project", "anyscale_compute_config", "anyscale_warm_pool"},
		F:            sweepClouds,
	})
}

// sweepableCloudResult mirrors only the fields the sweeper needs from
// GET /api/v2/clouds.
type sweepableCloudResult struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	CreatedAt string `json:"created_at"`
}

type sweepableCloudsListResponse struct {
	Results  []sweepableCloudResult `json:"results"`
	Metadata struct {
		NextPagingToken *string `json:"next_paging_token"`
	} `json:"metadata"`
}

// listAllCloudsForSweep pages through every cloud in the org. GET /api/v2/clouds
// paginates the same way every other collection endpoint this provider calls
// does (paging_token in, next_paging_token out) - a single unpaginated GET
// here silently truncated the sweep to page 1, so anything matching a
// sweepable prefix beyond it was invisible to `make sweep` even though it was
// never protected from anything else finding and deleting it.
func listAllCloudsForSweep(ctx context.Context, client *provider.Client) ([]sweepableCloudResult, error) {
	return listCloudsMasked(ctx, client, func(c sweepableCloudResult) string { return c.ID },
		func(body []byte) ([]sweepableCloudResult, *string, error) {
			var page sweepableCloudsListResponse
			if err := json.Unmarshal(body, &page); err != nil {
				return nil, nil, fmt.Errorf("parse clouds response: %w", err)
			}
			return page.Results, page.Metadata.NextPagingToken, nil
		},
	)
}

// cloudSweepVerdict is what the sweeper decides about one listed cloud before
// any delete is attempted.
type cloudSweepVerdict int

const (
	cloudKeepProtected cloudSweepVerdict = iota // the static fixture cloud
	cloudKeepUnmatched                          // name matches no sweepable prefix
	cloudKeepYoung                              // younger than the minimum age, or created_at unparseable
	cloudCandidate                              // would be deleted
)

// classifyCloudForSweep applies the sweeper's keep rules in order. An
// unparseable created_at is kept and counted with the young clouds; the
// caller logs the parse error.
func classifyCloudForSweep(cloud sweepableCloudResult, now time.Time, minAge time.Duration) (cloudSweepVerdict, time.Duration, error) {
	if cloud.Name == defaultKnownGoodCloudName {
		return cloudKeepProtected, 0, nil
	}
	if !hasAnyPrefix(cloud.Name, sweepableResourcePrefixes) {
		return cloudKeepUnmatched, 0, nil
	}
	createdAt, err := time.Parse(time.RFC3339, cloud.CreatedAt)
	if err != nil {
		return cloudKeepYoung, 0, err
	}
	age := now.Sub(createdAt.UTC())
	if age < minAge {
		return cloudKeepYoung, age, nil
	}
	return cloudCandidate, age, nil
}

// cloudSweepTally counts one sweep's outcomes so a leak that is not swept
// (young, or outside every prefix) is visible in the log.
type cloudSweepTally struct {
	listed, prefixMatched, keptYoung, keptProtected, deleted, failed int
	// unmatchedPrefixes counts clouds matching no sweepable prefix, by the
	// part of the name before its first '-'. No IDs.
	unmatchedPrefixes map[string]int
}

func (t *cloudSweepTally) record(cloud sweepableCloudResult, verdict cloudSweepVerdict) {
	t.listed++
	switch verdict {
	case cloudKeepProtected:
		t.keptProtected++
	case cloudKeepUnmatched:
		if t.unmatchedPrefixes == nil {
			t.unmatchedPrefixes = map[string]int{}
		}
		t.unmatchedPrefixes[cloudNamePrefix(cloud.Name)]++
	case cloudKeepYoung:
		t.prefixMatched++
		t.keptYoung++
	case cloudCandidate:
		t.prefixMatched++
	}
}

// cloudNamePrefix is the name up to its first '-'; "(none)" when it has none.
func cloudNamePrefix(name string) string {
	if i := strings.Index(name, "-"); i > 0 {
		return name[:i]
	}
	return "(none)"
}

func (t *cloudSweepTally) summary() string {
	return fmt.Sprintf("listed %d, prefix-matched %d, kept-young %d, kept-protected %d, deleted %d, failed %d",
		t.listed, t.prefixMatched, t.keptYoung, t.keptProtected, t.deleted, t.failed)
}

// unmatchedSummary lists the unmatched name prefixes and their counts, sorted;
// empty when every cloud matched a prefix or was protected.
func (t *cloudSweepTally) unmatchedSummary() string {
	if len(t.unmatchedPrefixes) == 0 {
		return ""
	}
	keys := make([]string, 0, len(t.unmatchedPrefixes))
	for k := range t.unmatchedPrefixes {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, fmt.Sprintf("%s=%d", k, t.unmatchedPrefixes[k]))
	}
	return strings.Join(parts, ", ")
}

// sweepClouds deletes test clouds whose names start with one of the sweepable
// prefixes (sweepableResourcePrefixes: "tfacc-", "tf-test-", "tfprovider-" -
// this also covers ephemeral clouds, named "tfacc-ephemeral-<nanos>") and
// whose age exceeds the minimum threshold (default 2h, override via
// ANYSCALE_SWEEP_MIN_AGE using time.ParseDuration syntax). The age threshold
// avoids racing live tests; the prefix filter ensures we never touch
// production clouds.
func sweepClouds(region string) error {
	client, err := GetTestClient()
	if err != nil {
		log.Printf("[sweepClouds] SKIP: no credentials available: %v", err)
		return nil
	}

	cutoff, minAge, err := sharedSweepCutoff()
	if err != nil {
		return err
	}
	return sweepCloudsWithClient(context.Background(), client, cutoff, minAge)
}

func sweepCloudsWithClient(ctx context.Context, client *provider.Client, cutoff time.Time, minAge time.Duration) error {
	clouds, err := listAllCloudsForSweep(ctx, client)
	if err != nil {
		return fmt.Errorf("list clouds: %w", err)
	}

	// Age is measured from the shared sweep instant (cutoff + minAge), not
	// from now: the cloud sweep runs after its children's sweeps, and a later
	// clock would delete a cloud whose young child was skipped.
	now := cutoff.Add(minAge).UTC()
	var failures []string
	var tally cloudSweepTally

	for _, cloud := range clouds {
		// Never sweep the designated static fixture cloud (single source of
		// truth: defaultKnownGoodCloudName). Its current name is outside the
		// sweepable prefixes, but this explicit guard protects it even if it is
		// ever renamed under one, so CI never deletes its own known-good cloud.
		verdict, age, parseErr := classifyCloudForSweep(cloud, now, minAge)
		tally.record(cloud, verdict)
		switch verdict {
		case cloudKeepProtected:
			log.Printf("[sweepClouds] KEEP %s (%s): protected static test fixture", cloud.Name, cloud.ID)
			continue
		case cloudKeepUnmatched:
			continue
		case cloudKeepYoung:
			if parseErr != nil {
				log.Printf("[sweepClouds] KEEP %s (%s): unparseable created_at %q: %v", cloud.Name, cloud.ID, cloud.CreatedAt, parseErr)
			} else {
				log.Printf("[sweepClouds] KEEP %s (%s): age %s younger than threshold %s", cloud.Name, cloud.ID, age.Round(time.Second), minAge)
			}
			continue
		}

		if isSweepDryRun() {
			log.Printf("[sweepClouds] DRY-RUN would DELETE %s (%s), age %s", cloud.Name, cloud.ID, age.Round(time.Second))
			continue
		}

		delResp, err := client.DoRequest(ctx, "DELETE", fmt.Sprintf("/api/v2/clouds/%s", cloud.ID), nil)
		if err != nil {
			log.Printf("[sweepClouds] DELETE FAILED %s (%s): request error: %v", cloud.Name, cloud.ID, err)
			failures = append(failures, fmt.Sprintf("%s (%s): %v", cloud.Name, cloud.ID, err))
			tally.failed++
			continue
		}

		status := delResp.StatusCode
		switch status {
		case http.StatusOK, http.StatusAccepted, http.StatusNoContent, http.StatusNotFound:
			log.Printf("[sweepClouds] DELETE OK %s (%s): status %d", cloud.Name, cloud.ID, status)
			tally.deleted++
		default:
			delBody, _ := io.ReadAll(delResp.Body)
			log.Printf("[sweepClouds] DELETE FAILED %s (%s): status %d body %s", cloud.Name, cloud.ID, status, truncateBody(string(delBody), 512))
			failures = append(failures, fmt.Sprintf("%s (%s): status %d", cloud.Name, cloud.ID, status))
			tally.failed++
		}
		_ = delResp.Body.Close()
	}

	log.Printf("[sweepClouds] %s", tally.summary())
	if u := tally.unmatchedSummary(); u != "" {
		log.Printf("[sweepClouds] clouds matching no sweepable prefix, by name prefix: %s", u)
	}
	if len(failures) > 0 {
		return fmt.Errorf("sweepClouds: %d failure(s): %s", len(failures), strings.Join(failures, "; "))
	}
	return nil
}
