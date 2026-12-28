package acctest

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
)

// newMemoryDBNameOnlyImportMockServer serves one primary AWS VM cloud resource
// whose responses have the real wire shapes for the MemoryDB and EFS fields:
//   - add_resource answers with the stored deployment, including the MemoryDB
//     ARN and endpoint derived from the cluster name;
//   - the cloud-resource listing rebuilds memorydb_cluster_name from the ARN
//     but omits memorydb_cluster_arn and memorydb_cluster_endpoint;
//   - file_storage has one mount target, without a zone.
func newMemoryDBNameOnlyImportMockServer(t *testing.T, cloudID string) *httptest.Server {
	t.Helper()

	var mu sync.Mutex
	var stored map[string]any
	mux := http.NewServeMux()

	mux.HandleFunc("/api/v2/clouds/"+cloudID, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			http.Error(w, "unexpected method", http.StatusMethodNotAllowed)
			return
		}
		_, _ = fmt.Fprintf(w, `{"result":{"id":%q,"name":"p","provider":"AWS","region":"us-west-2","status":"ready","state":"ACTIVE","compute_stack":"VM","is_default":false}}`, cloudID)
	})

	mux.HandleFunc("/api/v2/clouds/"+cloudID+"/resources", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			http.Error(w, "unexpected method", http.StatusMethodNotAllowed)
			return
		}
		mu.Lock()
		results := []any{}
		if stored != nil {
			raw, _ := json.Marshal(stored)
			var listed map[string]any
			if err := json.Unmarshal(raw, &listed); err == nil {
				if awsConfig, ok := listed["aws_config"].(map[string]any); ok {
					delete(awsConfig, "memorydb_cluster_arn")
					delete(awsConfig, "memorydb_cluster_endpoint")
				}
				if objectStorage, ok := listed["object_storage"].(map[string]any); ok {
					if bucket, _ := objectStorage["bucket_name"].(string); bucket != "" && !strings.HasPrefix(bucket, "s3://") {
						objectStorage["bucket_name"] = "s3://" + bucket
					}
				}
				results = append(results, listed)
			}
		}
		mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]any{
			"results":  results,
			"metadata": map[string]any{"total": len(results), "next_paging_token": nil},
		})
	})

	mux.HandleFunc("/api/v2/clouds/"+cloudID+"/add_resource", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPut {
			http.Error(w, "unexpected method", http.StatusMethodNotAllowed)
			return
		}
		var added map[string]any
		if err := json.NewDecoder(r.Body).Decode(&added); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		added["cloud_resource_id"] = "cldrsrc_memorydb_name_only"
		added["cloud_deployment_id"] = "cldrsrc_memorydb_name_only"
		added["is_default"] = true
		if awsConfig, ok := added["aws_config"].(map[string]any); ok {
			if awsConfig["memorydb_cluster_arn"] == nil {
				awsConfig["memorydb_cluster_arn"] = "arn:aws:memorydb:us-west-2:123456789012:cluster/mdb"
			}
			if awsConfig["memorydb_cluster_endpoint"] == nil {
				awsConfig["memorydb_cluster_endpoint"] = "rediss://mdb.x.amazonaws.com:6379"
			}
		}
		mu.Lock()
		stored = added
		mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]any{"result": added})
	})

	// Destroy of a primary cloud resource tears down the cloud's service load
	// balancers before the cloud goes away.
	mux.HandleFunc("/api/v2/clouds/"+cloudID+"/state", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("/api/v2/clouds/"+cloudID+"/get_lb_resource", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = fmt.Fprint(w, `{"result":{"is_terminated":true}}`)
	})
	mux.HandleFunc("/api/v2/clouds/"+cloudID+"/remove_resource", func(w http.ResponseWriter, _ *http.Request) {
		mu.Lock()
		stored = nil
		mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	})

	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	return server
}

// TestAccCloudResourceResource_MemoryDBNameOnlyImportIsNoOp proves that an
// AWS VM cloud resource configured with memorydb_cluster_name alone imports
// with a no-op plan when the cloud-resource listing omits the MemoryDB ARN
// and endpoint, as the real API does. Setting either attribute in the config
// instead makes the import plan want to replace the primary resource and the
// import is refused. EFS is present alongside it (one zoneless mount target).
func TestAccCloudResourceResource_MemoryDBNameOnlyImportIsNoOp(t *testing.T) {
	t.Parallel()
	SkipIfNotAcceptanceTest(t)

	const cloudID = "cld_memorydb_name_only_import"
	server := newMemoryDBNameOnlyImportMockServer(t, cloudID)
	config := testAccProviderBlock(server.URL) + fmt.Sprintf(`
resource "anyscale_cloud_resource" "test" {
  cloud_id      = %q
  name          = "p"
  compute_stack = "VM"
  region        = "us-west-2"

  aws_config {
    vpc_id = "vpc-1"
    subnet_ids_to_az = {
      "subnet-a" = "us-west-2a"
      "subnet-b" = "us-west-2b"
    }
    security_group_ids        = ["sg-1"]
    controlplane_iam_role_arn = "arn:aws:iam::123456789012:role/cp"
    dataplane_iam_role_arn    = "arn:aws:iam::123456789012:role/dp"
    external_id               = "ext-1"
    memorydb_cluster_name     = "mdb"
  }

  object_storage {
    bucket_name = "b"
  }

  file_storage {
    file_storage_id = "fs-1"
    mount_targets   = [{ address = "10.0.0.1" }]
  }
}
`, cloudID)

	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: ProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{Config: config},
			{
				Config:          config,
				ResourceName:    "anyscale_cloud_resource.test",
				ImportState:     true,
				ImportStateKind: resource.ImportBlockWithID,
				ImportStateId:   cloudID + ":p",
			},
		},
	})
}
