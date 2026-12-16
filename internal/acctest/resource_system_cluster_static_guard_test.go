package acctest

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// staticResolvingIdentifiers are the helpers and names through which a test ends up on the
// shared STATIC fixture cloud: the pinned default, the resolver, and the discovery helpers that
// can return it.
var staticResolvingIdentifiers = []string{
	"GetTestCloudID", "GetTestCloudName", "GetAnyCloudID", "GetAllConfiguredClouds",
	"GetAllVMClouds", "GetComputeConfigCloudID", "resolveDefaultKnownGoodCloudID",
	"defaultKnownGoodCloudName", "ANYSCALE_TEST_CLOUD_ID", "ANYSCALE_TEST_CLOUD_NAME",
}

// TestSystemClusterTestsNeverTouchStaticCloud fails if a test file that declares an
// anyscale_system_cluster resource can resolve the STATIC fixture. A default destroy now turns
// the cloud's System Cluster off for good, which would switch off the fixture's dashboards for
// everyone. Mock tests use their own httptest cloud; the one real-API test must name its cloud
// through ANYSCALE_TEST_SYSTEM_CLUSTER_CLOUD_ID and go through requireSystemClusterTestCloud,
// which refuses STATIC by name and by ID. It is a plain test (not TestAcc...) so it runs
// everywhere, including where credentials are withheld.
func TestSystemClusterTestsNeverTouchStaticCloud(t *testing.T) {
	files, err := filepath.Glob("*_test.go")
	if err != nil {
		t.Fatal(err)
	}
	declares := regexp.MustCompile(`resource\s+"anyscale_system_cluster"`)
	self := "resource_system_cluster_static_guard_test.go"
	checked := 0
	for _, f := range files {
		if f == self {
			continue
		}
		src, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		text := string(src)
		if !declares.MatchString(text) {
			continue
		}
		checked++
		if strings.Contains(text, systemClusterTestCloudEnv) {
			// The real-API test: it must refuse STATIC before using the cloud.
			if !strings.Contains(text, "requireSystemClusterTestCloud(t)") {
				t.Errorf("%s names %s but never calls requireSystemClusterTestCloud, which refuses the STATIC fixture", f, systemClusterTestCloudEnv)
			}
			continue
		}
		for _, id := range staticResolvingIdentifiers {
			if strings.Contains(text, id) {
				t.Errorf("%s declares an anyscale_system_cluster resource and uses %s, which can resolve the STATIC fixture; destroying it would turn off the fixture's System Cluster", f, id)
			}
		}
	}
	if checked == 0 {
		t.Fatal("found no test file declaring an anyscale_system_cluster resource; the guard is scanning the wrong place")
	}
}
