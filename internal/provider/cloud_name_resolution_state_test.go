package provider

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// cloudListServer serves GET /api/v2/clouds with the given (id, state, created_at) rows, all
// named "shared-name", in the wire shape the backend returns (state is the CloudState enum
// value, present on every result).
func cloudListServer(t *testing.T, rows ...[3]string) *Client {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		items := make([]string, 0, len(rows))
		for _, row := range rows {
			items = append(items, fmt.Sprintf(`{"id": %q, "name": "shared-name", "state": %q, "status": "ready", "created_at": %q}`, row[0], row[1], row[2]))
		}
		w.WriteHeader(http.StatusOK)
		_, _ = fmt.Fprintf(w, `{"results": [%s], "metadata": {"total": %d, "next_paging_token": null}}`, strings.Join(items, ","), len(rows))
	}))
	t.Cleanup(server.Close)
	return NewClientWithToken(server.URL, "test-token")
}

// A DELETING cloud is going away, and it still holds its name (only DELETED frees it, and the API
// never lists DELETED rows), so a lone DELETING cloud is what a lookup can actually meet. A name
// must not resolve to it. CREATING stays resolvable: an interrupted apply leaves its cloud there
// and anyscale_cloud adopts it by name.
//
// Mutation check: making resolvableByName return true fails the "only a DELETING cloud is not
// found" subtest of every matcher.
type cloudNameMatcher struct {
	name string
	// find returns the matched id ("" for none) and the error.
	find func(t *testing.T, c *Client) (string, error)
}

func cloudNameMatchers() []cloudNameMatcher {
	return []cloudNameMatcher{
		{"ResolveCloudNameToID", func(t *testing.T, c *Client) (string, error) {
			return ResolveCloudNameToID(context.Background(), c, "shared-name")
		}},
		{"CloudDataSource.findCloudByName", func(t *testing.T, c *Client) (string, error) {
			return (&CloudDataSource{client: c}).findCloudByName(context.Background(), "shared-name")
		}},
		{"CloudResource.findCloudByName", func(t *testing.T, c *Client) (string, error) {
			return (&CloudResource{client: c}).findCloudByName(context.Background(), "shared-name")
		}},
	}
}

func TestCloudNameMatchers_SkipDeletingClouds(t *testing.T) {
	const created = "2024-06-01T00:00:00Z"
	for _, m := range cloudNameMatchers() {
		t.Run(m.name, func(t *testing.T) {
			t.Run("only a DELETING cloud is not found", func(t *testing.T) {
				got, err := m.find(t, cloudListServer(t, [3]string{"cld_deleting", "DELETING", created}))
				if got != "" {
					t.Fatalf("resolved %q, want no match", got)
				}
				// The resolver reports not-found as an error; the two finders as ("", nil).
				if m.name == "ResolveCloudNameToID" && (err == nil || !strings.Contains(err.Error(), "no cloud found")) {
					t.Fatalf("err = %v, want \"no cloud found\"", err)
				}
				if m.name != "ResolveCloudNameToID" && err != nil {
					t.Fatalf("err = %v, want nil", err)
				}
			})

			t.Run("only a DELETED cloud is not found", func(t *testing.T) {
				got, err := m.find(t, cloudListServer(t, [3]string{"cld_deleted", "DELETED", created}))
				if got != "" {
					t.Fatalf("resolved %q, want no match", got)
				}
				// The resolver reports not-found as an error; the two finders as ("", nil).
				if m.name == "ResolveCloudNameToID" && (err == nil || !strings.Contains(err.Error(), "no cloud found")) {
					t.Fatalf("err = %v, want \"no cloud found\"", err)
				}
				if m.name != "ResolveCloudNameToID" && err != nil {
					t.Fatalf("err = %v, want nil", err)
				}
			})

			t.Run("ACTIVE resolves", func(t *testing.T) {
				got, err := m.find(t, cloudListServer(t, [3]string{"cld_active", "ACTIVE", created}))
				if err != nil || got != "cld_active" {
					t.Fatalf("got (%q, %v), want (cld_active, nil)", got, err)
				}
			})

			t.Run("CREATING stays resolvable", func(t *testing.T) {
				got, err := m.find(t, cloudListServer(t, [3]string{"cld_creating", "CREATING", created}))
				if err != nil || got != "cld_creating" {
					t.Fatalf("got (%q, %v), want (cld_creating, nil)", got, err)
				}
			})
		})
	}
}

// Listings are not name resolution: listAllClouds keeps every cloud, including DELETING ones.
//
// Mutation check: moving the state filter into listAllClouds fails this test.
func TestListAllClouds_KeepsDeletingClouds(t *testing.T) {
	c := cloudListServer(t,
		[3]string{"cld_active", "ACTIVE", "2024-01-01T00:00:00Z"},
		[3]string{"cld_deleting", "DELETING", "2024-06-01T00:00:00Z"},
	)
	got, err := listAllClouds(context.Background(), c, nil)
	if err != nil || len(got) != 2 {
		t.Fatalf("listAllClouds = (%d clouds, %v), want both", len(got), err)
	}
}
