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
	"github.com/hashicorp/terraform-plugin-testing/terraform"
)

// awsExternalIDMock models an AWS cloud whose control-plane role trusts the
// cloud ID (or trustExternalID when a test overrides it). Like the real
// control plane, add_resource and the in-place resources PUT reject a lookup
// when aws_config.external_id is not that trusted value: the API returns a
// JSON 500 body {"error":{"detail":"Internal Server Error"}}, the same body
// the provider surfaces as "Internal Server Error". A lookup is needed
// for a MemoryDB cluster name without an endpoint, subnets without zones, or
// file_storage_id without mount_targets.
//
// The add_resource response echoes the request's external_id (the backend
// stores the deployment as sent); the list response blanks external_id when it
// equals the cloud ID, and omits the derived MemoryDB ARN and endpoint. Both
// resources' lifecycle tests share this server.
type awsExternalIDMock struct {
	cloudID      string
	resourceID   string
	resourceName string
	cloudName    string
	trustID      string
	// listExternalIDShape selects how a blanked external_id appears in the
	// list JSON: "null" (default, as the live API returns), "missing", or "empty".
	listExternalIDShape string
	isK8S               bool
	computeStack        string

	mu           sync.Mutex
	stored       map[string]any
	addBodies    []map[string]any
	updateBodies []map[string]any
	cloudCreated bool
}

func newAWSExternalIDMock(t *testing.T, cloudID, resourceName string) (*httptest.Server, *awsExternalIDMock) {
	t.Helper()
	m := &awsExternalIDMock{
		cloudID:             cloudID,
		resourceID:          "cldrsrc_extid_mock",
		resourceName:        resourceName,
		cloudName:           "extid-cloud",
		trustID:             cloudID,
		listExternalIDShape: "null",
		computeStack:        "VM",
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/api/v2/clouds/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v2/clouds/" {
			http.NotFound(w, r)
			return
		}
		m.mu.Lock()
		defer m.mu.Unlock()
		switch r.Method {
		case http.MethodGet:
			_, _ = fmt.Fprint(w, `{"results": [], "metadata": {"total": 0, "next_paging_token": null}}`)
		case http.MethodPost:
			var body map[string]any
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			if name, _ := body["name"].(string); name != "" {
				m.cloudName = name
			}
			if isK8s, ok := body["is_k8s"].(bool); ok {
				m.isK8S = isK8s
			}
			if stack, _ := body["compute_stack"].(string); stack != "" {
				m.computeStack = stack
			}
			m.cloudCreated = true
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprintf(w, `{"result": %s}`, m.cloudJSONLocked())
		default:
			http.Error(w, "unexpected method", http.StatusMethodNotAllowed)
		}
	})

	mux.HandleFunc("/api/v2/clouds/"+cloudID, func(w http.ResponseWriter, r *http.Request) {
		m.mu.Lock()
		defer m.mu.Unlock()
		switch r.Method {
		case http.MethodGet:
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprintf(w, `{"result": %s}`, m.cloudJSONLocked())
		case http.MethodDelete:
			m.cloudCreated = false
			w.WriteHeader(http.StatusNoContent)
		default:
			http.Error(w, "unexpected method", http.StatusMethodNotAllowed)
		}
	})

	mux.HandleFunc("/api/v2/clouds/"+cloudID+"/resources", func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet:
			m.mu.Lock()
			body := m.listJSONLocked()
			m.mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(body)
		case http.MethodPut:
			m.handleUpdate(w, r)
		default:
			http.Error(w, "unexpected method", http.StatusMethodNotAllowed)
		}
	})

	mux.HandleFunc("/api/v2/clouds/"+cloudID+"/add_resource", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPut {
			http.Error(w, "unexpected method", http.StatusMethodNotAllowed)
			return
		}
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		m.mu.Lock()
		defer m.mu.Unlock()
		m.addBodies = append(m.addBodies, extIDCopyMap(body))
		// add_resource performs the lookup only for VM stacks.
		isVM := false
		if stack, _ := body["compute_stack"].(string); strings.EqualFold(stack, "VM") {
			isVM = true
		}
		if !isVM && extIDK8SMemoryDBIncomplete(body) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			_, _ = fmt.Fprint(w, `{"error":{"detail":"missing MemoryDB cluster ARN and endpoint"}}`)
			return
		}
		if isVM && !m.lookupAllowedLocked(body) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = fmt.Fprint(w, `{"error":{"detail":"Internal Server Error"}}`)
			return
		}
		stored := extIDCopyMap(body)
		stored["cloud_resource_id"] = m.resourceID
		stored["cloud_deployment_id"] = m.resourceID
		stored["is_default"] = true
		if isVM {
			m.fillDerivedMemoryDB(stored)
		}
		m.stored = stored
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"result": stored})
	})

	mux.HandleFunc("/api/v2/clouds/"+cloudID+"/remove_resource", func(w http.ResponseWriter, _ *http.Request) {
		m.mu.Lock()
		m.stored = nil
		m.mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("/api/v2/clouds/"+cloudID+"/state", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("/api/v2/clouds/"+cloudID+"/get_lb_resource", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = fmt.Fprint(w, `{"result":{"is_terminated":true}}`)
	})
	mux.HandleFunc("/api/v2/clouds/"+cloudID+"/machine_pools", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = fmt.Fprint(w, `{"results": [], "metadata": {"total": 0, "next_paging_token": null}}`)
	})
	mux.HandleFunc("/api/v2/machine_pools/", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = fmt.Fprint(w, `{"result": {"machine_pools": []}}`)
	})

	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	return server, m
}

func (m *awsExternalIDMock) cloudJSONLocked() string {
	return fmt.Sprintf(`{"id": %q, "name": %q, "provider": "AWS", "region": "us-west-2",
		"status": "ready", "state": "ACTIVE", "compute_stack": %q, "is_default": false, "is_k8s": %t,
		"is_private_cloud": false, "auto_add_user": false, "lineage_tracking_enabled": false,
		"is_aggregated_logs_enabled": false}`,
		m.cloudID, m.cloudName, m.computeStack, m.isK8S)
}

func (m *awsExternalIDMock) trustedIDLocked() string {
	if m.trustID != "" {
		return m.trustID
	}
	return m.cloudID
}

func (m *awsExternalIDMock) lookupAllowedLocked(body map[string]any) bool {
	if !extIDNeedsLookup(body) {
		return true
	}
	awsConfig, _ := body["aws_config"].(map[string]any)
	ext, _ := awsConfig["external_id"].(string)
	return ext == m.trustedIDLocked()
}

// extIDNeedsLookup reports whether the backend would look up data through the
// customer role for this deployment: zones, EFS mount targets, or the MemoryDB
// cluster's ARN and endpoint.
// extIDK8SMemoryDBIncomplete reports a Kubernetes create that names a MemoryDB
// cluster without its ARN and endpoint; the live API refuses that with 400.
func extIDK8SMemoryDBIncomplete(body map[string]any) bool {
	awsConfig, ok := body["aws_config"].(map[string]any)
	if !ok {
		return false
	}
	name, _ := awsConfig["memorydb_cluster_name"].(string)
	if name == "" {
		return false
	}
	arn, _ := awsConfig["memorydb_cluster_arn"].(string)
	endpoint, _ := awsConfig["memorydb_cluster_endpoint"].(string)
	return arn == "" || endpoint == ""
}

func extIDNeedsLookup(body map[string]any) bool {
	if awsConfig, ok := body["aws_config"].(map[string]any); ok {
		if name, _ := awsConfig["memorydb_cluster_name"].(string); name != "" {
			if endpoint, _ := awsConfig["memorydb_cluster_endpoint"].(string); endpoint == "" {
				return true
			}
		}
		if ids, ok := awsConfig["subnet_ids"].([]any); ok && len(ids) > 0 {
			if zones, ok := awsConfig["zones"].([]any); !ok || len(zones) == 0 {
				return true
			}
		}
	}
	if fs, ok := body["file_storage"].(map[string]any); ok {
		if id, _ := fs["file_storage_id"].(string); id != "" {
			if targets, ok := fs["mount_targets"].([]any); !ok || len(targets) == 0 {
				return true
			}
		}
	}
	return false
}

func (m *awsExternalIDMock) fillDerivedMemoryDB(stored map[string]any) {
	awsConfig, ok := stored["aws_config"].(map[string]any)
	if !ok {
		return
	}
	name, _ := awsConfig["memorydb_cluster_name"].(string)
	if name == "" {
		return
	}
	if existing, _ := awsConfig["memorydb_cluster_arn"].(string); existing == "" {
		awsConfig["memorydb_cluster_arn"] = "arn:aws:memorydb:us-west-2:123456789012:cluster/" + name
	}
	if existing, _ := awsConfig["memorydb_cluster_endpoint"].(string); existing == "" {
		awsConfig["memorydb_cluster_endpoint"] = "rediss://" + name + ".x.amazonaws.com:6379"
	}
}

func (m *awsExternalIDMock) listJSONLocked() []byte {
	results := []any{}
	if m.stored != nil {
		listed := extIDCopyMap(m.stored)
		if awsConfig, ok := listed["aws_config"].(map[string]any); ok {
			delete(awsConfig, "memorydb_cluster_arn")
			delete(awsConfig, "memorydb_cluster_endpoint")
			ext, _ := awsConfig["external_id"].(string)
			if ext == "" || ext == m.cloudID {
				switch m.listExternalIDShape {
				case "null":
					awsConfig["external_id"] = nil
				case "empty":
					awsConfig["external_id"] = ""
				default:
					delete(awsConfig, "external_id")
				}
			}
		}
		if objectStorage, ok := listed["object_storage"].(map[string]any); ok {
			if bucket, _ := objectStorage["bucket_name"].(string); bucket != "" && !strings.HasPrefix(bucket, "s3://") {
				objectStorage["bucket_name"] = "s3://" + bucket
			}
		}
		results = append(results, listed)
	}
	body, _ := json.Marshal(map[string]any{
		"results":  results,
		"metadata": map[string]any{"total": len(results), "next_paging_token": nil},
	})
	return body
}

func (m *awsExternalIDMock) handleUpdate(w http.ResponseWriter, r *http.Request) {
	var sent []map[string]any
	if err := json.NewDecoder(r.Body).Decode(&sent); err != nil || len(sent) != 1 {
		http.Error(w, "expected a one-element JSON array", http.StatusBadRequest)
		return
	}
	body := sent[0]
	m.mu.Lock()
	defer m.mu.Unlock()
	m.updateBodies = append(m.updateBodies, extIDCopyMap(body))
	if !m.lookupAllowedLocked(body) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = fmt.Fprint(w, `{"error":{"detail":"Internal Server Error"}}`)
		return
	}
	stored := map[string]any{}
	if m.stored != nil {
		stored = extIDCopyMap(m.stored)
	}
	for k, v := range body {
		stored[k] = v
	}
	if name, _ := stored["name"].(string); name == "" {
		stored["name"] = m.resourceName
	}
	if id, _ := stored["cloud_resource_id"].(string); id == "" {
		stored["cloud_resource_id"] = m.resourceID
	}
	stored["is_default"] = true
	m.fillDerivedMemoryDB(stored)
	m.stored = stored
	// The live PUT /resources answers a null body.
	w.Header().Set("Content-Type", "application/json")
	_, _ = fmt.Fprint(w, `null`)
}

func (m *awsExternalIDMock) addBodiesSnapshot() []map[string]any {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]map[string]any, len(m.addBodies))
	for i := range m.addBodies {
		out[i] = extIDCopyMap(m.addBodies[i])
	}
	return out
}

func (m *awsExternalIDMock) updateBodiesSnapshot() []map[string]any {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]map[string]any, len(m.updateBodies))
	for i := range m.updateBodies {
		out[i] = extIDCopyMap(m.updateBodies[i])
	}
	return out
}

func extIDCopyMap(in map[string]any) map[string]any {
	raw, _ := json.Marshal(in)
	var out map[string]any
	_ = json.Unmarshal(raw, &out)
	if out == nil {
		return map[string]any{}
	}
	return out
}

func awsConfigExternalID(body map[string]any) (string, bool) {
	awsConfig, ok := body["aws_config"].(map[string]any)
	if !ok {
		return "", false
	}
	value, present := awsConfig["external_id"]
	if !present {
		return "", false
	}
	s, _ := value.(string)
	return s, true
}

func checkAWSExternalIDUnset(resourceName string) resource.TestCheckFunc {
	return func(s *terraform.State) error {
		rs, ok := s.RootModule().Resources[resourceName]
		if !ok {
			return fmt.Errorf("resource %s not found in state", resourceName)
		}
		if v, ok := rs.Primary.Attributes["aws_config.external_id"]; ok && v != "" {
			return fmt.Errorf("%s aws_config.external_id = %q, want unset", resourceName, v)
		}
		return nil
	}
}

func vmAWSConfigBlock(sg, externalID string) string {
	external := ""
	if externalID != "" {
		external = fmt.Sprintf("\n    external_id = %q", externalID)
	}
	return fmt.Sprintf(`
    vpc_id = "vpc-1"
    subnet_ids_to_az = {
      "subnet-a" = "us-west-2a"
      "subnet-b" = "us-west-2b"
    }
    security_group_ids        = [%q]
    controlplane_iam_role_arn = "arn:aws:iam::123456789012:role/cp"
    dataplane_iam_role_arn    = "arn:aws:iam::123456789012:role/dp"%s
    memorydb_cluster_name     = "mdb"`, sg, external)
}

func externalIDCloudResourceConfig(apiURL, cloudID, resourceName, sg, externalID string) string {
	return testAccProviderBlock(apiURL) + fmt.Sprintf(`
resource "anyscale_cloud_resource" "test" {
  cloud_id      = %q
  name          = %q
  compute_stack = "VM"
  region        = "us-west-2"

  aws_config {%s
  }

  object_storage {
    bucket_name = "b"
  }

  file_storage {
    file_storage_id = "fs-1"
    mount_targets   = [{ address = "10.0.0.1" }]
  }
}
`, cloudID, resourceName, vmAWSConfigBlock(sg, externalID))
}

func externalIDCloudConfig(apiURL, cloudName, sg, externalID string) string {
	return testAccProviderBlock(apiURL) + fmt.Sprintf(`
resource "anyscale_cloud" "test" {
  name           = %q
  cloud_provider = "AWS"
  compute_stack  = "VM"
  region         = "us-west-2"

  aws_config {%s
  }

  object_storage {
    bucket_name = "b"
  }

  file_storage {
    file_storage_id = "fs-1"
    mount_targets   = [{ address = "10.0.0.1" }]
  }
}
`, cloudName, vmAWSConfigBlock(sg, externalID))
}

func k8sAWSConfigBlock(sg, memorydb, memorydbARN, memorydbEndpoint string) string {
	extra := ""
	if sg != "" {
		extra += fmt.Sprintf("\n    security_group_ids        = [%q]", sg)
	}
	if memorydb != "" {
		extra += fmt.Sprintf("\n    memorydb_cluster_name     = %q", memorydb)
	}
	if memorydbARN != "" {
		extra += fmt.Sprintf("\n    memorydb_cluster_arn      = %q", memorydbARN)
	}
	if memorydbEndpoint != "" {
		extra += fmt.Sprintf("\n    memorydb_cluster_endpoint = %q", memorydbEndpoint)
	}
	return fmt.Sprintf(`
    controlplane_iam_role_arn = "arn:aws:iam::123456789012:role/cp"
    dataplane_iam_role_arn    = "arn:aws:iam::123456789012:role/dp"%s`, extra)
}

func k8sAWSConfigSection(sg, memorydb, memorydbARN, memorydbEndpoint string, withAWS bool) string {
	if !withAWS {
		return ""
	}
	return fmt.Sprintf("\n  aws_config {%s\n  }\n", k8sAWSConfigBlock(sg, memorydb, memorydbARN, memorydbEndpoint))
}

func externalIDK8SCloudResourceConfig(apiURL, cloudID, resourceName, sg, memorydb, memorydbARN, memorydbEndpoint string, withAWS bool) string {
	return testAccProviderBlock(apiURL) + fmt.Sprintf(`
resource "anyscale_cloud_resource" "test" {
  cloud_id       = %q
  name           = %q
  cloud_provider = "AWS"
  compute_stack  = "K8S"
  region         = "us-west-2"

  kubernetes_config {
    anyscale_operator_iam_identity = "arn:aws:iam::123456789012:role/operator"
  }

  object_storage {
    bucket_name = "b"
  }
%s}
`, cloudID, resourceName, k8sAWSConfigSection(sg, memorydb, memorydbARN, memorydbEndpoint, withAWS))
}

func externalIDK8SCloudConfig(apiURL, cloudName, sg, memorydb, memorydbARN, memorydbEndpoint string, withAWS bool) string {
	return testAccProviderBlock(apiURL) + fmt.Sprintf(`
resource "anyscale_cloud" "test" {
  name           = %q
  cloud_provider = "AWS"
  compute_stack  = "K8S"
  region         = "us-west-2"

  kubernetes_config {
    anyscale_operator_iam_identity = "arn:aws:iam::123456789012:role/operator"
  }

  object_storage {
    bucket_name = "b"
  }
%s}
`, cloudName, k8sAWSConfigSection(sg, memorydb, memorydbARN, memorydbEndpoint, withAWS))
}

// TestAccCloudResource_ExternalIDDefaultedOnCreateImportAndUpdate_MockServer
// covers the AWS VM default on both resources: create with the MemoryDB name
// only (the mock answers 500 without external_id = cloud ID), import back to
// an empty plan, then an in-place security-group change whose PUT body must
// carry the cloud ID too. State keeps external_id unset.
func TestAccCloudResource_ExternalIDDefaultedOnCreateImportAndUpdate_MockServer(t *testing.T) {
	t.Parallel()
	SkipIfNotAcceptanceTest(t)

	for _, tc := range []struct {
		name string
		// cloudResource is true for anyscale_cloud_resource, false for anyscale_cloud.
		cloudResource bool
	}{
		{"anyscale_cloud_resource", true},
		{"anyscale_cloud", false},
	} {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			const (
				cloudID      = "cld_extid_default"
				resourceName = "extid-resource"
			)
			server, mock := newAWSExternalIDMock(t, cloudID, resourceName)
			if tc.cloudResource {
				cfg := externalIDCloudResourceConfig(server.URL, cloudID, resourceName, "sg-1", "")
				updated := externalIDCloudResourceConfig(server.URL, cloudID, resourceName, "sg-2", "")
				resource.Test(t, resource.TestCase{
					ProtoV6ProviderFactories: ProtoV6ProviderFactories,
					Steps: []resource.TestStep{
						{
							Config: cfg,
							Check: resource.ComposeAggregateTestCheckFunc(
								resource.TestCheckResourceAttr("anyscale_cloud_resource.test", "aws_config.security_group_ids.0", "sg-1"),
								checkAWSExternalIDUnset("anyscale_cloud_resource.test"),
							),
						},
						{
							Config:          cfg,
							ResourceName:    "anyscale_cloud_resource.test",
							ImportState:     true,
							ImportStateKind: resource.ImportBlockWithID,
							ImportStateId:   cloudID + ":" + resourceName,
						},
						{
							Config: updated,
							Check: resource.ComposeAggregateTestCheckFunc(
								resource.TestCheckResourceAttr("anyscale_cloud_resource.test", "aws_config.security_group_ids.0", "sg-2"),
								checkAWSExternalIDUnset("anyscale_cloud_resource.test"),
							),
						},
					},
				})
			} else {
				cfg := externalIDCloudConfig(server.URL, "extid-cloud", "sg-1", "")
				updated := externalIDCloudConfig(server.URL, "extid-cloud", "sg-2", "")
				resource.Test(t, resource.TestCase{
					ProtoV6ProviderFactories: ProtoV6ProviderFactories,
					Steps: []resource.TestStep{
						{
							Config: cfg,
							Check: resource.ComposeAggregateTestCheckFunc(
								resource.TestCheckResourceAttr("anyscale_cloud.test", "aws_config.security_group_ids.0", "sg-1"),
								checkAWSExternalIDUnset("anyscale_cloud.test"),
							),
						},
						{
							Config:          cfg,
							ResourceName:    "anyscale_cloud.test",
							ImportState:     true,
							ImportStateKind: resource.ImportBlockWithID,
							ImportStateId:   cloudID,
						},
						{
							Config: updated,
							Check: resource.ComposeAggregateTestCheckFunc(
								resource.TestCheckResourceAttr("anyscale_cloud.test", "aws_config.security_group_ids.0", "sg-2"),
								checkAWSExternalIDUnset("anyscale_cloud.test"),
							),
						},
					},
				})
			}

			adds := mock.addBodiesSnapshot()
			if len(adds) != 1 {
				t.Fatalf("add_resource calls = %d, want 1", len(adds))
			}
			if ext, present := awsConfigExternalID(adds[0]); !present || ext != cloudID {
				t.Errorf("add_resource aws_config.external_id = %q (present=%v), want %q", ext, present, cloudID)
			}
			updates := mock.updateBodiesSnapshot()
			if len(updates) != 1 {
				t.Fatalf("resources PUT calls = %d, want 1", len(updates))
			}
			if ext, present := awsConfigExternalID(updates[0]); !present || ext != cloudID {
				t.Errorf("resources PUT aws_config.external_id = %q (present=%v), want %q", ext, present, cloudID)
			}
		})
	}
}

// TestAccCloudResource_ExternalIDBlankShapes_MockServer proves the update body
// treats a live aws_config whose external_id is missing, null, or "" the same
// way: each gets the cloud ID defaulted, so the lookup the PUT needs succeeds.
func TestAccCloudResource_ExternalIDBlankShapes_MockServer(t *testing.T) {
	t.Parallel()
	SkipIfNotAcceptanceTest(t)

	for _, shape := range []string{"missing", "null", "empty"} {
		shape := shape
		t.Run("anyscale_cloud_resource_"+shape, func(t *testing.T) {
			t.Parallel()
			const (
				cloudID      = "cld_extid_shape"
				resourceName = "extid-resource"
			)
			server, mock := newAWSExternalIDMock(t, cloudID, resourceName)
			mock.listExternalIDShape = shape
			resource.Test(t, resource.TestCase{
				ProtoV6ProviderFactories: ProtoV6ProviderFactories,
				Steps: []resource.TestStep{
					{
						Config: externalIDCloudResourceConfig(server.URL, cloudID, resourceName, "sg-1", ""),
					},
					{
						Config: externalIDCloudResourceConfig(server.URL, cloudID, resourceName, "sg-2", ""),
						Check:  resource.TestCheckResourceAttr("anyscale_cloud_resource.test", "aws_config.security_group_ids.0", "sg-2"),
					},
				},
			})
			updates := mock.updateBodiesSnapshot()
			if len(updates) != 1 {
				t.Fatalf("resources PUT calls = %d, want 1", len(updates))
			}
			if ext, present := awsConfigExternalID(updates[0]); !present || ext != cloudID {
				t.Errorf("resources PUT aws_config.external_id = %q (present=%v), want %q", ext, present, cloudID)
			}
		})
	}
}

// TestAccCloudResource_ExternalIDExplicitUnchanged_MockServer proves an
// explicit external ID is sent unchanged on create and update for both
// resources, even when the mock trusts only that value.
func TestAccCloudResource_ExternalIDExplicitUnchanged_MockServer(t *testing.T) {
	t.Parallel()
	SkipIfNotAcceptanceTest(t)

	const explicit = "org_extid123-explicit"
	for _, tc := range []struct {
		name          string
		cloudResource bool
	}{
		{"anyscale_cloud_resource", true},
		{"anyscale_cloud", false},
	} {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			const (
				cloudID      = "cld_extid_explicit"
				resourceName = "extid-resource"
			)
			server, mock := newAWSExternalIDMock(t, cloudID, resourceName)
			mock.trustID = explicit
			if tc.cloudResource {
				cfg := externalIDCloudResourceConfig(server.URL, cloudID, resourceName, "sg-1", explicit)
				resource.Test(t, resource.TestCase{
					ProtoV6ProviderFactories: ProtoV6ProviderFactories,
					Steps: []resource.TestStep{
						{Config: cfg},
						{
							Config: externalIDCloudResourceConfig(server.URL, cloudID, resourceName, "sg-2", explicit),
							Check:  resource.TestCheckResourceAttr("anyscale_cloud_resource.test", "aws_config.external_id", explicit),
						},
					},
				})
			} else {
				cfg := externalIDCloudConfig(server.URL, "extid-cloud", "sg-1", explicit)
				resource.Test(t, resource.TestCase{
					ProtoV6ProviderFactories: ProtoV6ProviderFactories,
					Steps: []resource.TestStep{
						{Config: cfg},
						{
							Config: externalIDCloudConfig(server.URL, "extid-cloud", "sg-2", explicit),
							Check:  resource.TestCheckResourceAttr("anyscale_cloud.test", "aws_config.external_id", explicit),
						},
					},
				})
			}
			adds := mock.addBodiesSnapshot()
			if len(adds) != 1 {
				t.Fatalf("add_resource calls = %d, want 1", len(adds))
			}
			if ext, present := awsConfigExternalID(adds[0]); !present || ext != explicit {
				t.Errorf("add_resource aws_config.external_id = %q (present=%v), want %q", ext, present, explicit)
			}
			updates := mock.updateBodiesSnapshot()
			if len(updates) != 1 {
				t.Fatalf("resources PUT calls = %d, want 1", len(updates))
			}
			if ext, present := awsConfigExternalID(updates[0]); !present || ext != explicit {
				t.Errorf("resources PUT aws_config.external_id = %q (present=%v), want %q", ext, present, explicit)
			}
		})
	}
}

// TestAccCloudResource_ExternalIDK8SCreateSendsCloudID_MockServer proves an
// AWS K8S create sends the cloud ID as aws_config.external_id on both
// resources and keeps the attribute unset in state.
func TestAccCloudResource_ExternalIDK8SCreateSendsCloudID_MockServer(t *testing.T) {
	t.Parallel()
	SkipIfNotAcceptanceTest(t)

	for _, tc := range []struct {
		name          string
		cloudResource bool
	}{
		{"anyscale_cloud_resource", true},
		{"anyscale_cloud", false},
	} {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			const (
				cloudID      = "cld_extid_k8s"
				resourceName = "extid-k8s"
			)
			server, mock := newAWSExternalIDMock(t, cloudID, resourceName)
			mock.isK8S = true
			mock.computeStack = "K8S"
			if tc.cloudResource {
				cfg := externalIDK8SCloudResourceConfig(server.URL, cloudID, resourceName, "", "", "", "", true)
				resource.Test(t, resource.TestCase{
					ProtoV6ProviderFactories: ProtoV6ProviderFactories,
					Steps: []resource.TestStep{
						{
							Config: cfg,
							Check:  checkAWSExternalIDUnset("anyscale_cloud_resource.test"),
						},
					},
				})
			} else {
				cfg := externalIDK8SCloudConfig(server.URL, "extid-k8s-cloud", "", "", "", "", true)
				resource.Test(t, resource.TestCase{
					ProtoV6ProviderFactories: ProtoV6ProviderFactories,
					Steps: []resource.TestStep{
						{
							Config: cfg,
							Check:  checkAWSExternalIDUnset("anyscale_cloud.test"),
						},
					},
				})
			}
			adds := mock.addBodiesSnapshot()
			if len(adds) != 1 {
				t.Fatalf("add_resource calls = %d, want 1", len(adds))
			}
			if ext, present := awsConfigExternalID(adds[0]); !present || ext != cloudID {
				t.Errorf("K8S add_resource aws_config.external_id = %q (present=%v), want %q", ext, present, cloudID)
			}
		})
	}
}

// TestAccCloudResource_ExternalIDK8SUpdateWithMemoryDB_MockServer proves an
// AWS K8S in-place aws_config change sends the cloud ID too. The update PUT
// looks up MemoryDB for every stack, so this fails with HTTP 500 without the
// default.
func TestAccCloudResource_ExternalIDK8SUpdateWithMemoryDB_MockServer(t *testing.T) {
	t.Parallel()
	SkipIfNotAcceptanceTest(t)

	for _, tc := range []struct {
		name          string
		cloudResource bool
	}{
		{"anyscale_cloud_resource", true},
		{"anyscale_cloud", false},
	} {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			const (
				cloudID      = "cld_extid_k8s_update"
				resourceName = "extid-k8s"
				cloudName    = "extid-k8s-cloud"
			)
			server, mock := newAWSExternalIDMock(t, cloudID, resourceName)
			mock.isK8S = true
			mock.computeStack = "K8S"
			if tc.cloudResource {
				resource.Test(t, resource.TestCase{
					ProtoV6ProviderFactories: ProtoV6ProviderFactories,
					Steps: []resource.TestStep{
						{Config: externalIDK8SCloudResourceConfig(server.URL, cloudID, resourceName, "sg-1", "mdb", "arn:aws:memorydb:us-west-2:123456789012:cluster/mdb", "rediss://mdb.x.amazonaws.com:6379", true)},
						{
							Config: externalIDK8SCloudResourceConfig(server.URL, cloudID, resourceName, "sg-2", "mdb", "arn:aws:memorydb:us-west-2:123456789012:cluster/mdb", "rediss://mdb.x.amazonaws.com:6379", true),
							Check: resource.ComposeAggregateTestCheckFunc(
								resource.TestCheckResourceAttr("anyscale_cloud_resource.test", "aws_config.security_group_ids.0", "sg-2"),
								checkAWSExternalIDUnset("anyscale_cloud_resource.test"),
							),
						},
					},
				})
			} else {
				resource.Test(t, resource.TestCase{
					ProtoV6ProviderFactories: ProtoV6ProviderFactories,
					Steps: []resource.TestStep{
						{Config: externalIDK8SCloudConfig(server.URL, cloudName, "sg-1", "mdb", "arn:aws:memorydb:us-west-2:123456789012:cluster/mdb", "rediss://mdb.x.amazonaws.com:6379", true)},
						{
							Config: externalIDK8SCloudConfig(server.URL, cloudName, "sg-2", "mdb", "arn:aws:memorydb:us-west-2:123456789012:cluster/mdb", "rediss://mdb.x.amazonaws.com:6379", true),
							Check: resource.ComposeAggregateTestCheckFunc(
								resource.TestCheckResourceAttr("anyscale_cloud.test", "aws_config.security_group_ids.0", "sg-2"),
								checkAWSExternalIDUnset("anyscale_cloud.test"),
							),
						},
					},
				})
			}
			updates := mock.updateBodiesSnapshot()
			if len(updates) != 1 {
				t.Fatalf("resources PUT calls = %d, want 1", len(updates))
			}
			if ext, present := awsConfigExternalID(updates[0]); !present || ext != cloudID {
				t.Errorf("K8S resources PUT aws_config.external_id = %q (present=%v), want %q", ext, present, cloudID)
			}
		})
	}
}

// TestAccCloudResource_ExternalIDK8SImportNoop_MockServer proves a K8S
// resource with no aws_config still imports back to an empty plan. aws_config
// itself is never recovered at import for a K8S cloud or resource, so a K8S
// config that sets aws_config cannot import as a no-op.
func TestAccCloudResource_ExternalIDK8SImportNoop_MockServer(t *testing.T) {
	t.Parallel()
	SkipIfNotAcceptanceTest(t)

	for _, tc := range []struct {
		name          string
		cloudResource bool
	}{
		{"anyscale_cloud_resource", true},
		{"anyscale_cloud", false},
	} {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			const (
				cloudID      = "cld_extid_k8s_import"
				resourceName = "extid-k8s"
			)
			server, mock := newAWSExternalIDMock(t, cloudID, resourceName)
			mock.isK8S = true
			mock.computeStack = "K8S"
			if tc.cloudResource {
				cfg := externalIDK8SCloudResourceConfig(server.URL, cloudID, resourceName, "", "", "", "", false)
				resource.Test(t, resource.TestCase{
					ProtoV6ProviderFactories: ProtoV6ProviderFactories,
					Steps: []resource.TestStep{
						{Config: cfg},
						{
							Config:          cfg,
							ResourceName:    "anyscale_cloud_resource.test",
							ImportState:     true,
							ImportStateKind: resource.ImportBlockWithID,
							ImportStateId:   cloudID + ":" + resourceName,
						},
					},
				})
			} else {
				cfg := externalIDK8SCloudConfig(server.URL, "extid-k8s-import-cloud", "", "", "", "", false)
				resource.Test(t, resource.TestCase{
					ProtoV6ProviderFactories: ProtoV6ProviderFactories,
					Steps: []resource.TestStep{
						{Config: cfg},
						{
							Config:          cfg,
							ResourceName:    "anyscale_cloud.test",
							ImportState:     true,
							ImportStateKind: resource.ImportBlockWithID,
							ImportStateId:   cloudID,
						},
					},
				})
			}
			if adds := mock.addBodiesSnapshot(); len(adds) != 1 {
				t.Fatalf("add_resource calls = %d, want 1", len(adds))
			}
		})
	}
}
