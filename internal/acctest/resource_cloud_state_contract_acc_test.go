package acctest

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"testing"

	"github.com/anyscale/terraform-provider-anyscale/internal/provider"
)

// cloudStateEnum is the value set of GET /api/v2/clouds `state` (CloudState in the backend's
// database models: CREATING, ACTIVE, VERIFICATION_FAILED, DELETING, DELETED, CLAIMED).
// resolveCloudNameToID skips DELETING and DELETED clouds, so it relies on every list row carrying
// one of these strings.
var cloudStateEnum = map[string]bool{
	"CREATING":            true,
	"ACTIVE":              true,
	"VERIFICATION_FAILED": true,
	"DELETING":            true,
	"DELETED":             true,
	"CLAIMED":             true,
}

// TestAccCloudResource_ListRowsCarryEnumState is a read-only contract test against the real API:
// every cloud the token can list has a non-empty `state` drawn from the CloudState enum. The
// sandbox need not hold a DELETING or DELETED cloud; the contract is that `state` is present and
// enum-valued. It logs the distinct values seen, never IDs or names.
func TestAccCloudResource_ListRowsCarryEnumState(t *testing.T) {
	SkipIfNotAcceptanceTest(t)
	skipIfCredentialsWithheld(t)

	client, err := GetTestClient()
	if err != nil {
		t.Fatalf("test client: %v", err)
	}
	type row struct {
		State *string `json:"state"`
	}
	rows, err := provider.PaginatedRequest(context.Background(), client, "/api/v2/clouds", nil,
		func(body []byte) ([]row, *string, error) {
			var page struct {
				Results  *[]row `json:"results"`
				Metadata struct {
					NextPagingToken *string `json:"next_paging_token"`
				} `json:"metadata"`
			}
			if err := json.Unmarshal(body, &page); err != nil {
				return nil, nil, fmt.Errorf("parse clouds page: %w", err)
			}
			if page.Results == nil {
				return nil, nil, fmt.Errorf("clouds page has no results key")
			}
			return *page.Results, page.Metadata.NextPagingToken, nil
		})
	if err != nil {
		t.Fatalf("list clouds: %v", err)
	}

	if len(rows) == 0 {
		t.Skip("SKIP(no-evidence): the token lists no clouds, so there is no `state` to check")
	}

	seen := map[string]int{}
	for i, r := range rows {
		if r.State == nil || *r.State == "" {
			t.Errorf("cloud row %d has no state", i)
			continue
		}
		seen[*r.State]++
		if !cloudStateEnum[*r.State] {
			t.Errorf("cloud row %d: state %q is not in the CloudState enum", i, *r.State)
		}
	}
	var values []string
	for v, n := range seen {
		values = append(values, fmt.Sprintf("%s=%d", v, n))
	}
	sort.Strings(values)
	t.Logf("cloud list: %d rows; distinct state values: %v", len(rows), values)
}
