package provider

import (
	"errors"
	"net/http"
	"strings"
	"sync"

	"github.com/hashicorp/terraform-plugin-log/tflog"
)

// maxRedirects mirrors net/http's own default: the client stops after 10.
const maxRedirects = 10

var (
	slashRedirectMu       sync.RWMutex
	slashRedirectObserver func(method, from, to string)
)

// ObserveSlashRedirects registers fn to be told about every slash-only
// redirect the client follows. It is meant for tests: production still
// follows the redirect (that is what keeps an already-released provider
// working if a route's canonical form moves), but a test suite can treat one
// as a failure, so a non-canonical path literal is caught where it is written
// instead of costing every user a round trip. Pass nil to stop observing.
func ObserveSlashRedirects(fn func(method, from, to string)) {
	slashRedirectMu.Lock()
	defer slashRedirectMu.Unlock()
	slashRedirectObserver = fn
}

func reportSlashRedirect(method, from, to string) {
	slashRedirectMu.RLock()
	fn := slashRedirectObserver
	slashRedirectMu.RUnlock()
	if fn != nil {
		fn(method, from, to)
	}
}

// checkRedirect follows redirects exactly as net/http does by default (at
// most maxRedirects), and reports one that only toggles a trailing slash on
// the same host. A redirect to another host is followed but not reported: it
// is a proxy or routing difference, not a path we can fix at the call site.
func checkRedirect(req *http.Request, via []*http.Request) error {
	if len(via) >= maxRedirects {
		return errors.New("stopped after 10 redirects")
	}
	from := via[len(via)-1]
	if from.URL.Host != req.URL.Host {
		return nil
	}
	if from.URL.Path == req.URL.Path ||
		strings.TrimSuffix(from.URL.Path, "/") != strings.TrimSuffix(req.URL.Path, "/") {
		return nil
	}
	reportSlashRedirect(from.Method, from.URL.Path, req.URL.Path)
	tflog.Debug(req.Context(), "following a slash-only redirect to a non-canonical API path", map[string]any{
		"method": from.Method,
		"from":   from.URL.Path,
		"to":     req.URL.Path,
	})
	return nil
}
