package acctest

import (
	"context"
	"fmt"
	"sync"

	"github.com/anyscale/terraform-provider-anyscale/internal/provider"
)

// sweepCredentials is the token and API URL a sweep process resolved once at
// startup. A sweep can run for tens of minutes, so the guard and every sweeper
// must act on exactly the credentials the guard checked: an edit to the
// environment or a profile file during the run must not move later sweepers to
// another organization.
type sweepCredentials struct {
	token  string
	apiURL string
}

var (
	fixedSweepCredentialsMu sync.RWMutex
	fixedSweepCredentials   *sweepCredentials
)

// resolveSweepCredentials resolves credentials once and fixes them for the rest
// of this sweep process. It runs in TestMain before the sweep-target org guard,
// so the guard and every sweeper share one identity and host. A resolution
// failure refuses the sweep before any request is made.
func resolveSweepCredentials() error {
	token, apiURL, err := provider.ResolveCredentials(context.Background())
	if err != nil {
		return fmt.Errorf("cannot resolve Anyscale credentials for this sweep: %w", err)
	}
	if token == "" {
		return fmt.Errorf("cannot resolve Anyscale credentials for this sweep: resolved token is empty")
	}
	setFixedSweepCredentials(&sweepCredentials{token: token, apiURL: apiURL})
	return nil
}

// setFixedSweepCredentials pins credentials for GetTestClient, or clears them
// when nil. Only TestMain's sweep branch and this package's tests call it.
func setFixedSweepCredentials(c *sweepCredentials) {
	fixedSweepCredentialsMu.Lock()
	fixedSweepCredentials = c
	fixedSweepCredentialsMu.Unlock()
}

func fixedSweepCredentialsNow() *sweepCredentials {
	fixedSweepCredentialsMu.RLock()
	defer fixedSweepCredentialsMu.RUnlock()
	return fixedSweepCredentials
}
