package acctest

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/anyscale/terraform-provider-anyscale/internal/provider"
	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
)

func init() {
	resource.AddTestSweepers("anyscale_warm_pool", &resource.Sweeper{
		Name: "anyscale_warm_pool",
		F:    sweepWarmPools,
	})
}

type sweepWarmPoolResult struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	CloudID   string `json:"cloud_id"`
	CreatedAt string `json:"created_at"`
}

// warmPoolSweepCandidates keeps the pools the sweeper may delete: a sweepable
// name prefix and older than cutoff.
func warmPoolSweepCandidates(pools []sweepWarmPoolResult, cutoff time.Time) []sweepWarmPoolResult {
	var out []sweepWarmPoolResult
	for _, p := range pools {
		if !hasAnyPrefix(p.Name, sweepableResourcePrefixes) {
			continue
		}
		createdAt, err := time.Parse(time.RFC3339, p.CreatedAt)
		if err != nil {
			log.Printf("[sweep:anyscale_warm_pool] skip %s (%s): unparseable created_at %q: %v", p.ID, p.Name, p.CreatedAt, err)
			continue
		}
		if createdAt.After(cutoff) {
			log.Printf("[sweep:anyscale_warm_pool] skip %s (%s): too young (created %s)", p.ID, p.Name, p.CreatedAt)
			continue
		}
		out = append(out, p)
	}
	return out
}

func sweepWarmPools(_ string) error {
	client, err := GetTestClient()
	if err != nil {
		log.Printf("[sweep:anyscale_warm_pool] skipping: %v", err)
		return nil
	}
	minAge, err := resolveSweepMinAge(defaultSweepMinAge)
	if err != nil {
		return err
	}
	return sweepWarmPoolsWithClient(context.Background(), client, time.Now().Add(-minAge))
}

func sweepWarmPoolsWithClient(ctx context.Context, client *provider.Client, cutoff time.Time) error {
	// GET /api/v2/warm_pools lists the pools of every cloud the caller can read.
	list, err := provider.DoRequestAndParse[struct {
		Results []sweepWarmPoolResult `json:"results"`
	}](ctx, client, "GET", "/api/v2/warm_pools", nil, http.StatusOK)
	if err != nil {
		return fmt.Errorf("list warm pools: %w", err)
	}
	candidates := warmPoolSweepCandidates(list.Results, cutoff)
	log.Printf("[sweep:anyscale_warm_pool] listed %d pool(s), %d candidate(s)", len(list.Results), len(candidates))

	var failures []string
	for _, p := range candidates {
		path := fmt.Sprintf("/api/v2/clouds/%s/warm_pools/%s", url.PathEscape(p.CloudID), url.PathEscape(p.Name))
		// The delete is by name, so re-read the pool first: one replaced under
		// the same name since the list is newer than the age check allowed for.
		current, err := provider.DoRequestAndParse[struct {
			Result sweepWarmPoolResult `json:"result"`
		}](ctx, client, "GET", path, nil, http.StatusOK)
		if errors.Is(err, provider.ErrNotFound) {
			continue
		}
		if err != nil {
			failures = append(failures, fmt.Sprintf("%s (%s): re-read before delete: %v", p.ID, p.Name, err))
			continue
		}
		if current.Result.ID != p.ID {
			log.Printf("[sweep:anyscale_warm_pool] skip %s (%s): replaced by %s since listing", p.ID, p.Name, current.Result.ID)
			continue
		}
		if _, err := provider.DoRequestRaw(ctx, client, "DELETE", path, nil, http.StatusNoContent, http.StatusOK); err != nil {
			failures = append(failures, fmt.Sprintf("%s (%s): %v", p.ID, p.Name, err))
		}
	}
	if len(failures) > 0 {
		return fmt.Errorf("warm pool sweep had %d failure(s): %s", len(failures), strings.Join(failures, "; "))
	}
	return nil
}
