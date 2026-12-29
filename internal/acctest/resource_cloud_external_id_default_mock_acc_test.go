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

// extIDResource is one of the two resources under test. They differ only in
// how their configuration names them and in their import ID; the external_id
// defaulting is the same code on both.
type extIDResource struct {
	subtest string
	address string
	name    string
	isCloud bool // anyscale_cloud, rather than anyscale_cloud_resource
}

var extIDResources = []extIDResource{
	{subtest: "anyscale_cloud_resource", address: "anyscale_cloud_resource.test", name: "extid-resource"},
	{subtest: "anyscale_cloud", address: "anyscale_cloud.test", name: "extid-cloud", isCloud: true},
}

func (r extIDResource) typeName() string {
	if r.isCloud {
		return "anyscale_cloud"
	}
	return "anyscale_cloud_resource"
}

// identity is the HCL naming the resource: both take name, and
// anyscale_cloud_resource also takes the parent cloud_id.
func (r extIDResource) identity(cloudID string) string {
	if r.isCloud {
		return fmt.Sprintf("name = %q", r.name)
	}
	return fmt.Sprintf("cloud_id = %q\n  name = %q", cloudID, r.name)
}

func (r extIDResource) importID(cloudID string) string {
	if r.isCloud {
		return cloudID
	}
	return cloudID + ":" + r.name
}

// vmConfig renders the AWS VM configuration; externalID "" leaves
// aws_config.external_id unset.
func (r extIDResource) vmConfig(apiURL, cloudID, sg, externalID string) string {
	provider := ""
	if r.isCloud {
		provider = "\n  cloud_provider = \"AWS\""
	}
	return testAccProviderBlock(apiURL) + fmt.Sprintf(`
resource %q "test" {
  %s%s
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
`, r.typeName(), r.identity(cloudID), provider, vmAWSConfigBlock(sg, externalID))
}

// k8sConfig renders the AWS K8S configuration; awsConfig "" omits aws_config.
func (r extIDResource) k8sConfig(apiURL, cloudID, awsConfig string) string {
	return testAccProviderBlock(apiURL) + fmt.Sprintf(`
resource %q "test" {
  %s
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
`, r.typeName(), r.identity(cloudID), awsConfig)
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

func k8sAWSSection(sg, memorydb, memorydbARN, memorydbEndpoint string) string {
	return fmt.Sprintf("\n  aws_config {%s\n  }\n", k8sAWSConfigBlock(sg, memorydb, memorydbARN, memorydbEndpoint))
}

// assertExternalIDBody fails unless the mock recorded exactly one <call> and
// its aws_config.external_id is want (and present).
func assertExternalIDBody(t *testing.T, call string, bodies []map[string]any, want string) {
	t.Helper()
	if len(bodies) != 1 {
		t.Fatalf("%s calls = %d, want 1", call, len(bodies))
	}
	if ext, present := awsConfigExternalID(bodies[0]); !present || ext != want {
		t.Errorf("%s aws_config.external_id = %q (present=%v), want %q", call, ext, present, want)
	}
}

// TestAccCloudResource_ExternalIDSentOnCreateImportAndUpdate_MockServer covers
// the AWS VM default on both resources: create with the MemoryDB name only (the
// mock answers 500 without external_id = cloud ID), import back to an empty
// plan, then an in-place security-group change whose PUT body must carry the
// same value. The unset case sends the cloud ID and keeps state unset; the
// explicit case sends its configured value unchanged.
//
// Naming the MemoryDB cluster by name only is what makes the import a no-op:
// the listing rebuilds the name from the ARN and omits the ARN and endpoint, so
// those stay null and the Computed fields plan no change. Setting
// memorydb_cluster_arn or memorydb_cluster_endpoint in the config instead makes
// the import plan want to replace the primary resource, and the import is
// refused.
func TestAccCloudResource_ExternalIDSentOnCreateImportAndUpdate_MockServer(t *testing.T) {
	t.Parallel()
	SkipIfNotAcceptanceTest(t)

	const cloudID = "cld_extid_default"
	for _, sent := range []struct {
		name       string
		configured string // "" leaves aws_config.external_id unset
		// cloudResourceOnly keeps the case off anyscale_cloud, where a value
		// without the org_ prefix is the cloud-level external ID and behaves
		// differently.
		cloudResourceOnly bool
	}{
		{"default", "", false},
		{"explicit", "org_extid123-explicit", false},
		// A primary resource's external ID need not start with org_;
		// import must recover it verbatim rather than dropping it.
		{"non_org_primary", "ext-1", true},
	} {
		for _, res := range extIDResources {
			if sent.cloudResourceOnly && res.isCloud {
				continue
			}
			sent, res := sent, res
			t.Run(sent.name+"_"+res.subtest, func(t *testing.T) {
				t.Parallel()
				server, mock := newAWSExternalIDMock(t, cloudID, res.name)
				want := cloudID
				if sent.configured != "" {
					mock.trustID = sent.configured
					want = sent.configured
				}
				checkState := func() resource.TestCheckFunc {
					if sent.configured == "" {
						return checkAWSExternalIDUnset(res.address)
					}
					return resource.TestCheckResourceAttr(res.address, "aws_config.external_id", sent.configured)
				}
				cfg := res.vmConfig(server.URL, cloudID, "sg-1", sent.configured)
				updated := res.vmConfig(server.URL, cloudID, "sg-2", sent.configured)
				resource.Test(t, resource.TestCase{
					ProtoV6ProviderFactories: ProtoV6ProviderFactories,
					Steps: []resource.TestStep{
						{
							Config: cfg,
							Check: resource.ComposeAggregateTestCheckFunc(
								resource.TestCheckResourceAttr(res.address, "aws_config.security_group_ids.0", "sg-1"),
								checkState(),
							),
						},
						{
							Config:          cfg,
							ResourceName:    res.address,
							ImportState:     true,
							ImportStateKind: resource.ImportBlockWithID,
							ImportStateId:   res.importID(cloudID),
						},
						{
							Config: updated,
							Check: resource.ComposeAggregateTestCheckFunc(
								resource.TestCheckResourceAttr(res.address, "aws_config.security_group_ids.0", "sg-2"),
								checkState(),
							),
						},
					},
				})
				assertExternalIDBody(t, "add_resource", mock.addBodiesSnapshot(), want)
				assertExternalIDBody(t, "resources PUT", mock.updateBodiesSnapshot(), want)
			})
		}
	}
}

// TestAccCloudResource_ExternalIDBlankShapes_MockServer proves the update body
// treats a live aws_config whose external_id is missing, null, or "" the same
// way: each gets the cloud ID defaulted, so the lookup the PUT needs succeeds.
func TestAccCloudResource_ExternalIDBlankShapes_MockServer(t *testing.T) {
	t.Parallel()
	SkipIfNotAcceptanceTest(t)

	const cloudID = "cld_extid_shape"
	res := extIDResources[0]
	for _, shape := range []string{"missing", "null", "empty"} {
		shape := shape
		t.Run(res.subtest+"_"+shape, func(t *testing.T) {
			t.Parallel()
			server, mock := newAWSExternalIDMock(t, cloudID, res.name)
			mock.listExternalIDShape = shape
			resource.Test(t, resource.TestCase{
				ProtoV6ProviderFactories: ProtoV6ProviderFactories,
				Steps: []resource.TestStep{
					{Config: res.vmConfig(server.URL, cloudID, "sg-1", "")},
					{
						Config: res.vmConfig(server.URL, cloudID, "sg-2", ""),
						Check:  resource.TestCheckResourceAttr(res.address, "aws_config.security_group_ids.0", "sg-2"),
					},
				},
			})
			assertExternalIDBody(t, "resources PUT", mock.updateBodiesSnapshot(), cloudID)
		})
	}
}

// TestAccCloudResource_ExternalIDK8SCreateSendsCloudID_MockServer proves an
// AWS K8S create sends the cloud ID as aws_config.external_id on both
// resources, even when aws_config carries only the IAM roles, and keeps the
// attribute unset in state. This bare block is the case a MemoryDB-conditional
// default would miss.
func TestAccCloudResource_ExternalIDK8SCreateSendsCloudID_MockServer(t *testing.T) {
	t.Parallel()
	SkipIfNotAcceptanceTest(t)

	const cloudID = "cld_extid_k8s"
	for _, res := range extIDResources {
		res := res
		t.Run(res.subtest, func(t *testing.T) {
			t.Parallel()
			server, mock := newAWSExternalIDMock(t, cloudID, res.name)
			mock.isK8S = true
			mock.computeStack = "K8S"
			resource.Test(t, resource.TestCase{
				ProtoV6ProviderFactories: ProtoV6ProviderFactories,
				Steps: []resource.TestStep{
					{
						Config: res.k8sConfig(server.URL, cloudID, k8sAWSSection("", "", "", "")),
						Check:  checkAWSExternalIDUnset(res.address),
					},
				},
			})
			assertExternalIDBody(t, "K8S add_resource", mock.addBodiesSnapshot(), cloudID)
		})
	}
}

// TestAccCloudResource_ExternalIDK8SUpdateWithMemoryDB_MockServer proves an
// AWS K8S in-place aws_config change sends the cloud ID in the PUT body on
// both resources, and keeps the attribute unset in state.
func TestAccCloudResource_ExternalIDK8SUpdateWithMemoryDB_MockServer(t *testing.T) {
	t.Parallel()
	SkipIfNotAcceptanceTest(t)

	const cloudID = "cld_extid_k8s_update"
	k8sBlock := func(sg string) string {
		return k8sAWSSection(sg, "mdb",
			"arn:aws:memorydb:us-west-2:123456789012:cluster/mdb",
			"rediss://mdb.x.amazonaws.com:6379")
	}
	for _, res := range extIDResources {
		res := res
		t.Run(res.subtest, func(t *testing.T) {
			t.Parallel()
			server, mock := newAWSExternalIDMock(t, cloudID, res.name)
			mock.isK8S = true
			mock.computeStack = "K8S"
			resource.Test(t, resource.TestCase{
				ProtoV6ProviderFactories: ProtoV6ProviderFactories,
				Steps: []resource.TestStep{
					{Config: res.k8sConfig(server.URL, cloudID, k8sBlock("sg-1"))},
					{
						Config: res.k8sConfig(server.URL, cloudID, k8sBlock("sg-2")),
						Check: resource.ComposeAggregateTestCheckFunc(
							resource.TestCheckResourceAttr(res.address, "aws_config.security_group_ids.0", "sg-2"),
							checkAWSExternalIDUnset(res.address),
						),
					},
				},
			})
			assertExternalIDBody(t, "K8S resources PUT", mock.updateBodiesSnapshot(), cloudID)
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

	const cloudID = "cld_extid_k8s_import"
	for _, res := range extIDResources {
		res := res
		t.Run(res.subtest, func(t *testing.T) {
			t.Parallel()
			server, mock := newAWSExternalIDMock(t, cloudID, res.name)
			mock.isK8S = true
			mock.computeStack = "K8S"
			cfg := res.k8sConfig(server.URL, cloudID, "")
			resource.Test(t, resource.TestCase{
				ProtoV6ProviderFactories: ProtoV6ProviderFactories,
				Steps: []resource.TestStep{
					{Config: cfg},
					{
						Config:          cfg,
						ResourceName:    res.address,
						ImportState:     true,
						ImportStateKind: resource.ImportBlockWithID,
						ImportStateId:   res.importID(cloudID),
					},
				},
			})
			if adds := mock.addBodiesSnapshot(); len(adds) != 1 {
				t.Fatalf("add_resource calls = %d, want 1", len(adds))
			}
		})
	}
}
