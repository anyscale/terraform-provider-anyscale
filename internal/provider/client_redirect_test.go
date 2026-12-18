package provider

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// recordSlashRedirects registers a collecting observer for the duration of one
// test and returns a function that reads what it collected.
func recordSlashRedirects(t *testing.T) func() []string {
	t.Helper()
	var mu sync.Mutex
	var got []string
	ObserveSlashRedirects(func(method, from, to string) {
		mu.Lock()
		defer mu.Unlock()
		got = append(got, method+" "+from+" -> "+to)
	})
	t.Cleanup(func() { ObserveSlashRedirects(nil) })
	return func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), got...)
	}
}

// slashRedirectServer emulates the API's redirect_slashes default for one
// collection route, and records what reaches the registered form.
func slashRedirectServer(t *testing.T) (*httptest.Server, func() (runs int, bodies, queries []string)) {
	t.Helper()
	var mu sync.Mutex
	var bodies, queries []string
	runs := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v2/projects" {
			target := "/api/v2/projects/"
			if r.URL.RawQuery != "" {
				target += "?" + r.URL.RawQuery
			}
			http.Redirect(w, r, target, http.StatusTemporaryRedirect)
			return
		}
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		runs++
		bodies = append(bodies, string(body))
		queries = append(queries, r.URL.RawQuery)
		mu.Unlock()
		w.WriteHeader(http.StatusCreated)
		_, _ = io.WriteString(w, `{}`)
	}))
	t.Cleanup(srv.Close)
	return srv, func() (int, []string, []string) {
		mu.Lock()
		defer mu.Unlock()
		return runs, append([]string(nil), bodies...), append([]string(nil), queries...)
	}
}

// A GET to the older no-slash form is redirected and still succeeded: the
// redirect is followed, and the test observer is told about it.
func TestSlashRedirect_ReportedAndFollowed(t *testing.T) {
	redirects := recordSlashRedirects(t)
	srv, handler := slashRedirectServer(t)

	client := NewClientWithToken(srv.URL, "test-token")
	resp, err := client.DoRequest(context.Background(), http.MethodGet, "/api/v2/projects", nil)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()

	if got := redirects(); len(got) != 1 || got[0] != "GET /api/v2/projects -> /api/v2/projects/" {
		t.Fatalf("reported redirects = %v, want exactly the slash-only one", got)
	}
	if runs, _, _ := handler(); runs != 1 {
		t.Fatalf("handler ran %d times, want 1", runs)
	}
}

// A 307 replays the method and body, so the write reaches the handler once
// with its body and query intact.
func TestSlashRedirect_WriteBodyAndQueryPreserved(t *testing.T) {
	redirects := recordSlashRedirects(t)
	srv, handler := slashRedirectServer(t)

	client := NewClientWithToken(srv.URL, "test-token")
	resp, err := client.DoRequest(context.Background(), http.MethodPost,
		"/api/v2/projects?parent_cloud_id=cld_x", strings.NewReader(`{"name":"tfacc-x"}`))
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()

	runs, bodies, queries := handler()
	if runs != 1 {
		t.Fatalf("handler ran %d times, want 1", runs)
	}
	if len(bodies) != 1 || bodies[0] != `{"name":"tfacc-x"}` {
		t.Errorf("body at the handler = %v, want the original body once", bodies)
	}
	if len(queries) != 1 || queries[0] != "parent_cloud_id=cld_x" {
		t.Errorf("query at the handler = %v, want the original query once", queries)
	}
	if got := redirects(); len(got) != 1 || got[0] != "POST /api/v2/projects -> /api/v2/projects/" {
		t.Fatalf("reported redirects = %v, want the slash-only one", got)
	}
}

// A redirect to another host is a proxy or routing difference, not a path
// literal this provider can fix, so it is followed but not reported.
func TestSlashRedirect_CrossHostNotReported(t *testing.T) {
	redirects := recordSlashRedirects(t)

	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{}`)
	}))
	defer target.Close()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL+"/api/v2/projects/", http.StatusTemporaryRedirect)
	}))
	defer srv.Close()

	client := NewClientWithToken(srv.URL, "test-token")
	resp, err := client.DoRequest(context.Background(), http.MethodGet, "/api/v2/projects", nil)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()

	if got := redirects(); len(got) != 0 {
		t.Fatalf("reported redirects = %v, want none for a cross-host redirect", got)
	}
}

// Setting the observer must not change the client's redirect limit: a chain
// that is not slash-only still stops after the stdlib default of 10.
func TestSlashRedirect_StopsAfterTenRedirects(t *testing.T) {
	redirects := recordSlashRedirects(t)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, r.URL.Path+"x", http.StatusFound)
	}))
	defer srv.Close()

	client := NewClientWithToken(srv.URL, "test-token")
	_, err := client.DoRequest(context.Background(), http.MethodGet, "/loop", nil)
	if err == nil || !strings.Contains(err.Error(), "stopped after 10 redirects") {
		t.Fatalf("got %v, want the stdlib redirect limit", err)
	}
	if got := redirects(); len(got) != 0 {
		t.Fatalf("reported redirects = %v, want none for a non-slash chain", got)
	}
}
