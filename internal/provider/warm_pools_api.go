package provider

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
)

func warmPoolsPath(cloudID string) string {
	return fmt.Sprintf("/api/v2/clouds/%s/warm_pools", url.PathEscape(cloudID))
}

func warmPoolPath(cloudID, name string) string {
	return warmPoolsPath(cloudID) + "/" + url.PathEscape(name)
}

// warmPoolAPI is the WarmPool the API returns.
type warmPoolAPI struct {
	ID                     string         `json:"id"`
	Name                   string         `json:"name"`
	CloudID                string         `json:"cloud_id"`
	CloudResourceID        string         `json:"cloud_resource_id"`
	CloudResourceName      *string        `json:"cloud_resource_name"`
	InstanceType           string         `json:"instance_type"`
	Market                 string         `json:"market"`
	Zones                  []string       `json:"zones"`
	AdvancedInstanceConfig map[string]any `json:"advanced_instance_config"`
	IdleTimeoutSeconds     int64          `json:"idle_timeout_seconds"`
	MaxHostAgeSeconds      *int64         `json:"max_host_age_seconds"`
}

type warmPoolResponse struct {
	Result warmPoolAPI `json:"result"`
}

// warmPoolSettingsRequest is the body of both create (CreateWarmPool, which
// adds name) and apply (WarmPoolSettings). The pointer fields are omitted when
// unset, so the backend applies its defaults.
type warmPoolSettingsRequest struct {
	Name                   string         `json:"name,omitempty"`
	CloudResource          *string        `json:"cloud_resource,omitempty"`
	InstanceType           string         `json:"instance_type"`
	Market                 string         `json:"market"`
	Zones                  []string       `json:"zones"`
	AdvancedInstanceConfig map[string]any `json:"advanced_instance_config,omitempty"`
	IdleTimeoutSeconds     int64          `json:"idle_timeout_seconds"`
	MaxHostAgeSeconds      *int64         `json:"max_host_age_seconds,omitempty"`
}

func createWarmPool(ctx context.Context, client *Client, cloudID string, req warmPoolSettingsRequest) (*warmPoolAPI, error) {
	return warmPoolRequest(ctx, client, "POST", warmPoolsPath(cloudID), req, http.StatusCreated, http.StatusOK)
}

// applyWarmPool is PUT: it changes the idle timeout and max host age of an
// existing pool, and 409s when any other setting differs.
func applyWarmPool(ctx context.Context, client *Client, cloudID, name string, req warmPoolSettingsRequest) (*warmPoolAPI, error) {
	return warmPoolRequest(ctx, client, "PUT", warmPoolPath(cloudID, name), req, http.StatusOK)
}

func getWarmPool(ctx context.Context, client *Client, cloudID, name string) (*warmPoolAPI, error) {
	resp, err := DoRequestAndParse[warmPoolResponse](ctx, client, "GET", warmPoolPath(cloudID, name), nil, http.StatusOK)
	if err != nil {
		return nil, err
	}
	return &resp.Result, nil
}

func deleteWarmPool(ctx context.Context, client *Client, cloudID, name string) error {
	_, err := DoRequestRaw(ctx, client, "DELETE", warmPoolPath(cloudID, name), nil, http.StatusNoContent, http.StatusOK)
	return err
}

func warmPoolRequest(ctx context.Context, client *Client, method, path string, req warmPoolSettingsRequest, statuses ...int) (*warmPoolAPI, error) {
	body, err := MarshalRequestBody(req)
	if err != nil {
		return nil, err
	}
	resp, err := DoRequestAndParse[warmPoolResponse](ctx, client, method, path, body, statuses...)
	if err != nil {
		return nil, err
	}
	return &resp.Result, nil
}

// warmPoolAdvancedConfigJSON renders the API's advanced_instance_config for
// state; null when the pool has none.
func warmPoolAdvancedConfigJSON(cfg map[string]any) (*string, error) {
	if len(cfg) == 0 {
		return nil, nil
	}
	b, err := json.Marshal(cfg)
	if err != nil {
		return nil, err
	}
	s := string(b)
	return &s, nil
}

type warmPoolCloudResourceAPI struct {
	ID   string  `json:"id"`
	Name *string `json:"name"`
}

// listWarmPoolCloudResources lists the cloud's cloud resources with their
// names (GET .../warm_pool_cloud_resources).
func listWarmPoolCloudResources(ctx context.Context, client *Client, cloudID string) ([]warmPoolCloudResourceAPI, error) {
	resp, err := DoRequestAndParse[struct {
		Results []warmPoolCloudResourceAPI `json:"results"`
	}](ctx, client, "GET", fmt.Sprintf("/api/v2/clouds/%s/warm_pool_cloud_resources", url.PathEscape(cloudID)), nil, http.StatusOK)
	if err != nil {
		return nil, err
	}
	return resp.Results, nil
}
