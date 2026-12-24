package provider

import (
	"context"
	"fmt"
	"net/http"

	"github.com/hashicorp/terraform-plugin-log/tflog"
)

type releaseStateKind int

const (
	releaseStateUnknown releaseStateKind = iota
	releaseStateLegacy
	releaseStateMigrated
)

// organizationReleaseState reads GET /api/v2/iam_migration/release_state,
// which any member can read. "migrated" is converted; "legacy" and
// "migrating" are not. A failed lookup or any other state is unknown, with an error.
func organizationReleaseState(ctx context.Context, client *Client) (releaseStateKind, error) {
	resp, err := DoRequestAndParse[iamReleaseStateResponse](ctx, client, "GET",
		"/api/v2/iam_migration/release_state", nil, http.StatusOK)
	if err != nil {
		tflog.Debug(ctx, "Could not read the organization release state",
			map[string]any{"error": err.Error()})
		return releaseStateUnknown, err
	}
	switch resp.Result.State {
	case "migrated":
		return releaseStateMigrated, nil
	case "legacy", "migrating":
		return releaseStateLegacy, nil
	}
	return releaseStateUnknown, fmt.Errorf("unexpected release state %q", resp.Result.State)
}

type iamReleaseStateResponse struct {
	Result struct {
		State string `json:"state"`
	} `json:"result"`
}
