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

func TestHydrateCollaboratorRoles_TriStates(t *testing.T) {
	userID := "usr_test123"

	t.Run("populated - singular GET returns real additional roles", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodGet && r.URL.Path == "/api/v2/organization_collaborators/"+userID {
				w.WriteHeader(http.StatusOK)
				_, _ = fmt.Fprint(w, `{"result":{"id":"identity-1","email":"a@example.com","permission_level":"owner","base_role":"owner","additional_roles":["image_reader"],"user_id":"usr_test123"}}`)
				return
			}
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.String())
			w.WriteHeader(http.StatusNotFound)
		}))
		defer server.Close()

		fromList := OrganizationCollaboratorResult{ID: "identity-1", UserID: &userID, BaseRole: strPtr("owner")}
		got, err := hydrateCollaboratorRoles(context.Background(), NewClientWithToken(server.URL, "test-token"), fromList)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}

		if got.AdditionalRoles == nil {
			t.Fatal("AdditionalRoles = nil, want a populated, non-nil slice")
		}
		if len(got.AdditionalRoles) != 1 || got.AdditionalRoles[0] != "image_reader" {
			t.Errorf("AdditionalRoles = %v, want [image_reader]", got.AdditionalRoles)
		}
	})

	// list-vs-singular disagree on base_role - a mutation-proof catch
	// (2026-07-15): the sub-case above uses base_role "owner" on BOTH the list
	// input and the mocked singular response, so it cannot distinguish correct
	// (list wins) from the original bug (singular overwrites list) - reverting
	// the fix and rerunning the suite left every sub-case green. This is the
	// scenario that actually proves it: list says one thing, the singular GET
	// (live-proven to be a real, permanently stale SpiceDB source - see the
	// hydrateCollaboratorRoles doc comment) says another, and the result must
	// report the LIST value, since that is the one guaranteed to agree with
	// permission_level. Confirmed this sub-case alone fails if the old
	// fromList.BaseRole = singular.Result.BaseRole line is restored, and passes
	// with it removed - the mutation-proof discipline applied to the
	// suite as a whole, now applied to this specific fix.
	t.Run("list and singular disagree on base_role - list wins", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodGet && r.URL.Path == "/api/v2/organization_collaborators/"+userID {
				w.WriteHeader(http.StatusOK)
				_, _ = fmt.Fprint(w, `{"result":{"id":"identity-1","email":"a@example.com","permission_level":"owner","base_role":"owner","additional_roles":[],"user_id":"usr_test123"}}`)
				return
			}
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.String())
			w.WriteHeader(http.StatusNotFound)
		}))
		defer server.Close()

		fromList := OrganizationCollaboratorResult{ID: "identity-1", UserID: &userID, BaseRole: strPtr("collaborator")}
		got, err := hydrateCollaboratorRoles(context.Background(), NewClientWithToken(server.URL, "test-token"), fromList)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}

		if got.BaseRole == nil || *got.BaseRole != "collaborator" {
			t.Errorf("BaseRole = %v, want the list-derived \"collaborator\" preserved even though the singular GET (a real, permanently stale SpiceDB source) says \"owner\" - list is the one guaranteed to agree with permission_level", got.BaseRole)
		}
	})

	t.Run("empty - singular GET queried and genuinely reports none", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodGet && r.URL.Path == "/api/v2/organization_collaborators/"+userID {
				w.WriteHeader(http.StatusOK)
				_, _ = fmt.Fprint(w, `{"result":{"id":"identity-1","email":"a@example.com","permission_level":"owner","base_role":"owner","additional_roles":[],"user_id":"usr_test123"}}`)
				return
			}
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.String())
			w.WriteHeader(http.StatusNotFound)
		}))
		defer server.Close()

		fromList := OrganizationCollaboratorResult{ID: "identity-1", UserID: &userID, BaseRole: strPtr("owner")}
		got, err := hydrateCollaboratorRoles(context.Background(), NewClientWithToken(server.URL, "test-token"), fromList)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}

		if got.AdditionalRoles == nil {
			t.Fatal("AdditionalRoles = nil, want a non-nil empty slice (queried and genuinely none is not the same as undetermined)")
		}
		if len(got.AdditionalRoles) != 0 {
			t.Errorf("AdditionalRoles = %v, want empty", got.AdditionalRoles)
		}
	})

	t.Run("null - no user_id, singular GET never even called", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			t.Errorf("unexpected request for a null user_id collaborator: %s %s - the singular GET is user_id-keyed and must never be attempted", r.Method, r.URL.String())
			w.WriteHeader(http.StatusNotFound)
		}))
		defer server.Close()

		fromList := OrganizationCollaboratorResult{ID: "identity-2", UserID: nil, BaseRole: strPtr("collaborator")}
		got, err := hydrateCollaboratorRoles(context.Background(), NewClientWithToken(server.URL, "test-token"), fromList)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}

		if got.AdditionalRoles != nil {
			t.Errorf("AdditionalRoles = %v, want nil (undetermined) for a collaborator with no user_id", got.AdditionalRoles)
		}
		if got.BaseRole == nil || *got.BaseRole != "collaborator" {
			t.Errorf("BaseRole = %v, want the list-derived value \"collaborator\" preserved (base_role is always derivable from the list alone)", got.BaseRole)
		}
	})

	// A 404 from the per-user GET must not read as "not a member": callers treat
	// ErrNotFound as that (org_user Create would invite, the role resource would
	// drop itself from state), and the list just returned this member.
	t.Run("singular GET 404 is an error that is not ErrNotFound", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusNotFound)
			_, _ = fmt.Fprint(w, `{"error":{"detail":"No user found"}}`)
		}))
		defer server.Close()
		fromList := OrganizationCollaboratorResult{ID: "identity-1", UserID: &userID, Email: "member@example.com"}
		_, err := hydrateCollaboratorRoles(context.Background(), NewClientWithToken(server.URL, "test-token"), fromList)
		if err == nil {
			t.Fatal("a failed lookup must be an error")
		}
		if errors.Is(err, ErrNotFound) {
			t.Errorf("a per-user lookup failure must not satisfy errors.Is(ErrNotFound): %v", err)
		}
	})

	t.Run("singular GET fails - an error, not a silent null", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = fmt.Fprint(w, `{"error":{"detail":"internal error"}}`)
		}))
		defer server.Close()

		fromList := OrganizationCollaboratorResult{ID: "identity-1", UserID: &userID, Email: "member@example.com", BaseRole: strPtr("owner")}
		_, err := hydrateCollaboratorRoles(context.Background(), NewClientWithToken(server.URL, "test-token"), fromList)
		if err == nil {
			t.Fatal("a failed per-user lookup returned no error: a real deny-role list would silently read as null")
		}
		if !strings.Contains(err.Error(), "500") {
			t.Errorf("error should carry the 500, got: %v", err)
		}
		if !strings.Contains(err.Error(), "member@example.com") {
			t.Errorf("error should name the member, got: %v", err)
		}
	})
}
