package provider

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"sort"
	"sync"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

// TestCloudResourceDelete_DetachesMachinePoolFromEveryCloudResource proves
// Delete detaches a pool from each cloud resource it is attached through, not
// only the primary one. The mock follows the backend: a detach request without
// cloud_resource_id removes the cloud's primary (first) resource only, and the
// pool list reports attachments as cloud_resource_ids, a map of cloud ID to
// resource IDs. Another cloud's attachment on the same pool must survive.
func TestCloudResourceDelete_DetachesMachinePoolFromEveryCloudResource(t *testing.T) {
	const cloudID = "cld_pool_multi"
	const otherCloudID = "cld_pool_other"

	var mu sync.Mutex
	// pool name -> cloud ID -> attached cloud resource IDs, primary first.
	attached := map[string]map[string][]string{
		"pool-two-resources": {
			cloudID:      {"cldrsrc_primary", "cldrsrc_secondary"},
			otherCloudID: {"cldrsrc_other"},
		},
		"pool-one-resource": {cloudID: {"cldrsrc_primary"}},
		"pool-elsewhere":    {otherCloudID: {"cldrsrc_other"}},
	}
	var detachBodies []string

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v2/machine_pools/":
			type pool struct {
				Name      string              `json:"machine_pool_name"`
				ID        string              `json:"machine_pool_id"`
				OrgID     string              `json:"organization_id"`
				CloudIDs  []string            `json:"cloud_ids"`
				Resources map[string][]string `json:"cloud_resource_ids"`
				Spec      map[string]any      `json:"spec"`
			}
			var pools []pool
			for name, byCloud := range attached {
				p := pool{Name: name, ID: "mp_" + name, OrgID: "org_x", CloudIDs: []string{}, Resources: map[string][]string{}, Spec: map[string]any{}}
				for c, ids := range byCloud {
					if len(ids) > 0 {
						p.CloudIDs = append(p.CloudIDs, c)
						p.Resources[c] = slices.Clone(ids)
					}
				}
				sort.Strings(p.CloudIDs)
				pools = append(pools, p)
			}
			sort.Slice(pools, func(i, j int) bool { return pools[i].Name < pools[j].Name })
			_ = json.NewEncoder(w).Encode(map[string]any{"result": map[string]any{"machine_pools": pools}})
		case r.Method == http.MethodPost && r.URL.Path == "/api/v2/machine_pools/detach":
			var body struct {
				Name            string  `json:"machine_pool_name"`
				CloudID         string  `json:"cloud_id"`
				CloudResourceID *string `json:"cloud_resource_id"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Errorf("decode detach body: %v", err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			detachBodies = append(detachBodies, fmt.Sprintf("%s/%s/%v", body.Name, body.CloudID, deref(body.CloudResourceID)))
			ids := attached[body.Name][body.CloudID]
			target := ""
			if body.CloudResourceID != nil {
				target = *body.CloudResourceID
			} else if len(ids) > 0 {
				target = ids[0] // backend default: the primary cloud resource
			}
			attached[body.Name][body.CloudID] = slices.DeleteFunc(slices.Clone(ids), func(id string) bool { return id == target })
			_, _ = fmt.Fprint(w, `{"result": {}}`)
		case r.Method == http.MethodGet && r.URL.Path == "/api/v2/clouds/"+cloudID+"/resources":
			_, _ = fmt.Fprint(w, `{"results": [], "metadata": {"next_paging_token": null}}`)
		case r.Method == http.MethodDelete && r.URL.Path == "/api/v2/clouds/"+cloudID:
			for name, byCloud := range attached {
				if len(byCloud[cloudID]) > 0 {
					w.WriteHeader(http.StatusBadRequest)
					_, _ = fmt.Fprintf(w, `{"error": {"detail": "cloud still attached to machine pool %s"}}`, name)
					return
				}
			}
			w.WriteHeader(http.StatusNoContent)
		default:
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()

	r := &CloudResource{client: NewClientWithToken(server.URL, "test-token")}
	var schemaResp resource.SchemaResponse
	r.Schema(context.Background(), resource.SchemaRequest{}, &schemaResp)
	state := tfsdk.State{Schema: schemaResp.Schema}
	model := preflightPlan(t, "tfacc-detach-multi", "AWS", "VM", "us-east-1")
	model.ID = types.StringValue(cloudID)
	model.IsEmptyCloud = types.BoolValue(false)
	model.CloudResourceID = types.StringNull()
	if d := state.Set(context.Background(), &model); d.HasError() {
		t.Fatalf("state fixture: %v", d)
	}

	resp := &resource.DeleteResponse{}
	r.Delete(context.Background(), resource.DeleteRequest{State: state}, resp)
	if resp.Diagnostics.HasError() || resp.Diagnostics.WarningsCount() != 0 {
		t.Fatalf("delete should finish clean once every attachment is detached: %v", resp.Diagnostics)
	}

	mu.Lock()
	defer mu.Unlock()
	want := []string{
		"pool-one-resource/cld_pool_multi/cldrsrc_primary",
		"pool-two-resources/cld_pool_multi/cldrsrc_primary",
		"pool-two-resources/cld_pool_multi/cldrsrc_secondary",
	}
	sort.Strings(detachBodies)
	if !slices.Equal(detachBodies, want) {
		t.Errorf("detach requests = %v, want one per attached cloud resource: %v", detachBodies, want)
	}
	if got := attached["pool-two-resources"][otherCloudID]; !slices.Equal(got, []string{"cldrsrc_other"}) {
		t.Errorf("another cloud's attachment was touched: %v", got)
	}
}

func deref(s *string) string {
	if s == nil {
		return "<primary>"
	}
	return *s
}

// TestCloudResourceDelete_DetachFallsBackToPrimaryWhenNoResourceIDs covers a
// pool that lists the cloud in cloud_ids but reports no resource IDs for it:
// the live list returns "cloud_resource_ids": {} for such a pool, and omits or
// nulls it on older responses. Delete must still detach once, in the
// primary-resource form (no cloud_resource_id).
func TestCloudResourceDelete_DetachFallsBackToPrimaryWhenNoResourceIDs(t *testing.T) {
	const cloudID = "cld_pool_noids"

	for name, resourceIDs := range map[string]string{
		"empty map": `{}`,
		"null":      `null`,
		"absent":    ``,
	} {
		t.Run(name, func(t *testing.T) {
			var mu sync.Mutex
			var detaches []map[string]any
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				defer mu.Unlock()
				w.Header().Set("Content-Type", "application/json")
				switch {
				case r.Method == http.MethodGet && r.URL.Path == "/api/v2/machine_pools/":
					field := ""
					if resourceIDs != "" {
						field = `"cloud_resource_ids": ` + resourceIDs + `,`
					}
					_, _ = fmt.Fprintf(w, `{"result": {"machine_pools": [{"machine_pool_name": "pool-x", "machine_pool_id": "mp_x", "organization_id": "org_x", "cloud_ids": [%q], %s "spec": {}}]}}`, cloudID, field)
				case r.Method == http.MethodPost && r.URL.Path == "/api/v2/machine_pools/detach":
					var body map[string]any
					_ = json.NewDecoder(r.Body).Decode(&body)
					detaches = append(detaches, body)
					_, _ = fmt.Fprint(w, `{"result": {}}`)
				case r.Method == http.MethodGet && r.URL.Path == "/api/v2/clouds/"+cloudID+"/resources":
					_, _ = fmt.Fprint(w, `{"results": [], "metadata": {"next_paging_token": null}}`)
				case r.Method == http.MethodDelete && r.URL.Path == "/api/v2/clouds/"+cloudID:
					w.WriteHeader(http.StatusNoContent)
				default:
					t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			defer server.Close()

			r := &CloudResource{client: NewClientWithToken(server.URL, "test-token")}
			var schemaResp resource.SchemaResponse
			r.Schema(context.Background(), resource.SchemaRequest{}, &schemaResp)
			state := tfsdk.State{Schema: schemaResp.Schema}
			model := preflightPlan(t, "tfacc-detach-noids", "AWS", "VM", "us-east-2")
			model.ID = types.StringValue(cloudID)
			model.IsEmptyCloud = types.BoolValue(false)
			model.CloudResourceID = types.StringNull()
			if d := state.Set(context.Background(), &model); d.HasError() {
				t.Fatalf("state fixture: %v", d)
			}
			resp := &resource.DeleteResponse{}
			r.Delete(context.Background(), resource.DeleteRequest{State: state}, resp)
			if resp.Diagnostics.HasError() || resp.Diagnostics.WarningsCount() != 0 {
				t.Fatalf("delete: %v", resp.Diagnostics)
			}
			mu.Lock()
			defer mu.Unlock()
			if len(detaches) != 1 {
				t.Fatalf("want one primary-form detach, got %d: %v", len(detaches), detaches)
			}
			if _, has := detaches[0]["cloud_resource_id"]; has {
				t.Errorf("primary-form detach must omit cloud_resource_id: %v", detaches[0])
			}
		})
	}
}
