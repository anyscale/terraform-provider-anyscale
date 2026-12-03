package provider

import (
	"context"
	"errors"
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

// A DELETING cloud is going away. A name must not resolve to it - least of all when it is newer
// than a live cloud of the same name, which is the one the "most recent wins" rule would pick.
// CREATING stays resolvable: an interrupted apply leaves its cloud there and anyscale_cloud adopts
// it by name.
//
// Mutation checks, one per matcher: removing the resolvableByName condition from
// ResolveCloudNameToID, CloudDataSource.findCloudByName or CloudResource.findCloudByName fails the
// "newer DELETING duplicate" and "only DELETING" subtests of that matcher (and of the resource
// matcher also the multiple-match error it would raise). Making resolvableByName return true fails
// all three.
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
	const older, newer = "2024-01-01T00:00:00Z", "2024-06-01T00:00:00Z"
	for _, m := range cloudNameMatchers() {
		t.Run(m.name, func(t *testing.T) {
			t.Run("newer DELETING duplicate loses to the older ACTIVE cloud", func(t *testing.T) {
				got, err := m.find(t, cloudListServer(t,
					[3]string{"cld_active", "ACTIVE", older},
					[3]string{"cld_deleting", "DELETING", newer},
				))
				if err != nil || got != "cld_active" {
					t.Fatalf("got (%q, %v), want (cld_active, nil)", got, err)
				}
			})

			t.Run("newer DELETED duplicate loses to the older ACTIVE cloud", func(t *testing.T) {
				got, err := m.find(t, cloudListServer(t,
					[3]string{"cld_active", "ACTIVE", older},
					[3]string{"cld_deleted", "DELETED", newer},
				))
				if err != nil || got != "cld_active" {
					t.Fatalf("got (%q, %v), want (cld_active, nil)", got, err)
				}
			})

			t.Run("only a DELETING cloud is not found", func(t *testing.T) {
				got, err := m.find(t, cloudListServer(t, [3]string{"cld_deleting", "DELETING", newer}))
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

			t.Run("CREATING stays resolvable", func(t *testing.T) {
				got, err := m.find(t, cloudListServer(t, [3]string{"cld_creating", "CREATING", newer}))
				if err != nil || got != "cld_creating" {
					t.Fatalf("got (%q, %v), want (cld_creating, nil)", got, err)
				}
			})
		})
	}
}

// The adopting finder still refuses an ambiguous name between live clouds; only DELETING and
// DELETED ones are ignored.
func TestCloudResourceFindCloudByName_StillRefusesTwoLiveClouds(t *testing.T) {
	c := cloudListServer(t,
		[3]string{"cld_a", "ACTIVE", "2024-01-01T00:00:00Z"},
		[3]string{"cld_b", "CREATING", "2024-02-01T00:00:00Z"},
		[3]string{"cld_gone", "DELETING", "2024-03-01T00:00:00Z"},
	)
	_, err := (&CloudResource{client: c}).findCloudByName(context.Background(), "shared-name")
	var multi *multipleCloudsWithNameError
	if !errors.As(err, &multi) || len(multi.ids) != 2 {
		t.Fatalf("err = %v, want a multipleCloudsWithNameError over the two live clouds", err)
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
