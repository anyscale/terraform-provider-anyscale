package main

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

const fixtureRegistry = `
_API_V2_PREFIX = "/api/v2"
PRODUCT_ROUTER_REGISTRY = (
    RouterRegistration(
        name="clouds_router",
        module_path="backend.server.api.product.routers.clouds_router",
        attr_name="router",
        prefix=f"{_API_V2_PREFIX}/clouds",
    ),
    RouterRegistration(
        name="resource_policies_router",
        module_path="backend.server.api.product.routers.resource_policies_router",
        attr_name="router",
        prefix=_API_V2_PREFIX,
    ),
    RouterRegistration(
        name="other_bare_router",
        module_path="backend.server.api.product.routers.other_bare_router",
        attr_name="router",
        prefix=_API_V2_PREFIX,
    ),
    RouterRegistration(
        name="services2_internal_router",
        module_path="backend.server.services.api.internal.services_internal_router",
        attr_name="router",
        prefix=f"{_API_V2_PREFIX}/services-v2",
    ),
)
`

var fixtureFiles = map[string]string{
	registryPath: fixtureRegistry,
	"backend/server/api/product/routers/clouds_router.py": `from backend.server.api.base.models.clouds import (
    Cloud,
)
from backend.server.api.product.models import clouds as product_clouds
router = APIRouter()
@router.get("/")
def list_clouds(): ...
`,
	"backend/server/api/base/models/clouds.py":                         "from backend.server.api.base.models.cloud_base import Base\n",
	"backend/server/api/base/models/cloud_base.py":                     "x = 1\n",
	"backend/server/api/product/models/clouds.py":                      "x = 1\n",
	"backend/server/api/product/models/__init__.py":                    "",
	"backend/server/api/product/models/unrelated.py":                   "x = 1\n",
	"backend/server/api/product/routers/resource_policies_router.py":   "router = APIRouter()\n@router.get(\n    \"/policy/{resource_type}/{resource_id}\",\n)\ndef g(): ...\n",
	"backend/server/api/product/routers/other_bare_router.py":          "from backend.server.api.product.models.unrelated import U\n@router.get(\"/other\")\ndef o(): ...\n",
	"backend/server/services/api/internal/services_internal_router.py": "router = APIRouter()\n@router.get(\"/\")\ndef s(): ...\n",
}

const fixtureProvider = `package provider

var a = "/api/v2/clouds/%s/resources"
var b = "/api/v2/policy/cloud/%s"
var c = "/api/v2/services-v2/apply"
var d = "/api/v2/clouds"
`

func sh(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=t", "-c", "user.email=t@example.com"}, args...)...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func write(t *testing.T, root, rel, body string) {
	t.Helper()
	p := filepath.Join(root, rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func setup(t *testing.T) (config, string) {
	t.Helper()
	product, prov := t.TempDir(), t.TempDir()
	sh(t, product, "init", "-q")
	for rel, body := range fixtureFiles {
		write(t, product, rel, body)
	}
	sh(t, product, "add", "-A")
	sh(t, product, "commit", "-q", "-m", "baseline")
	write(t, prov, "client.go", fixtureProvider)
	write(t, prov, "client_test.go", `package provider
var x = "/api/v2/whatever"
`)
	return config{Product: product, Provider: prov, Ref: "HEAD", State: t.TempDir(), Offline: true},
		sh(t, product, "rev-parse", "HEAD")
}

func TestMapping(t *testing.T) {
	c, _ := setup(t)
	read, err := newReader(c.Product, c.Ref)
	if err != nil {
		t.Fatal(err)
	}
	m, err := buildMapping(read, c.Provider)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := m.EndpointRouters["/api/v2/whatever"]; ok {
		t.Error("test-file literal must not count as provider surface")
	}
	want := map[string]string{
		"/api/v2/clouds/%s/resources": "clouds_router",
		// bare mount: matched by route path, and the other bare router is excluded.
		"/api/v2/policy/cloud/%s": "resource_policies_router",
		// services-v2 lives outside api/product/routers.
		"/api/v2/services-v2/apply": "services2_internal_router",
	}
	for ep, r := range want {
		if got := strings.Join(m.EndpointRouters[ep], ","); got != r {
			t.Errorf("%s -> %q, want %q", ep, got, r)
		}
	}
	files := strings.Join(m.files(), " ")
	for _, f := range []string{
		"backend/server/api/base/models/clouds.py",
		"backend/server/api/base/models/cloud_base.py", // transitive model import
		"backend/server/api/product/models/clouds.py",  // from-package import of a module
		"backend/server/services/api/internal/services_internal_router.py",
	} {
		if !strings.Contains(files, f) {
			t.Errorf("mapped files missing %s: %s", f, files)
		}
	}
	for _, f := range []string{"other_bare_router.py", "models/unrelated.py"} {
		if strings.Contains(files, f) {
			t.Errorf("unrelated file mapped: %s", f)
		}
	}
}

func TestCommitRowsAndQuietExit(t *testing.T) {
	c, base := setup(t)
	c.Since = base
	var out, errb bytes.Buffer

	// Nothing new: quiet exit.
	if code := run(c, &out, &errb); code != 0 || out.Len() != 0 {
		t.Fatalf("expected quiet exit 0, got %d %q", code, out.String())
	}

	// An unmapped file changes: still quiet.
	write(t, c.Product, "backend/server/api/product/models/unrelated.py", "x = 2\n")
	sh(t, c.Product, "commit", "-q", "-am", "unrelated")
	if code := run(c, &out, &errb); code != 0 || out.Len() != 0 {
		t.Fatalf("unmapped change must be quiet, got %d %q", code, out.String())
	}

	// A transitively imported base model changes: one row.
	write(t, c.Product, "backend/server/api/base/models/cloud_base.py", "x = 2\n")
	sh(t, c.Product, "commit", "-q", "-am", "base model change")
	if code := run(c, &out, &errb); code != 0 {
		t.Fatalf("exit %d: %s", code, errb.String())
	}
	row := out.String()
	for _, w := range []string{"commit\t", "cloud_base.py", "/api/v2/clouds", "base model change"} {
		if !strings.Contains(row, w) {
			t.Errorf("row missing %q: %q", w, row)
		}
	}
	if strings.Count(row, "\n") != 1 {
		t.Errorf("want exactly one row, got %q", row)
	}
}

func TestNativeSpecDiff(t *testing.T) {
	oldS := `{"paths":{
	  "/api/v2/clouds/{cloud_id}/resources":{"get":{"schema":{"$ref":"#/components/schemas/R"}}},
	  "/api/v2/gone/{id}":{"get":{}},
	  "/api/v2/clouds/{cloud_id}/removed_route":{"get":{}}},
	  "components":{"schemas":{"R":{"properties":{"a":{"type":"string"}}}}}}`
	newS := `{"paths":{
	  "/api/v2/clouds/{cloud_id}/resources":{"get":{"schema":{"$ref":"#/components/schemas/R"}}},
	  "/api/v2/policy/cloud/{id}":{"get":{}},
	  "/api/v2/unmapped/new":{"get":{}}},
	  "components":{"schemas":{"R":{"properties":{"a":{"type":"integer"}}}}}}`
	eps := []string{"/api/v2/clouds/%s/resources", "/api/v2/policy/cloud/%s", "/api/v2/clouds/%s/removed_route"}
	rows, err := nativeDiff([]byte(oldS), []byte(newS), &Mapping{Endpoints: eps})
	if err != nil {
		t.Fatal(err)
	}
	got := strings.Join(rows, "|")
	for _, w := range []string{
		"added\t/api/v2/policy/cloud/{id}",
		"changed\t/api/v2/clouds/{cloud_id}/resources", // model change seen through $ref
		"removed\t/api/v2/clouds/{cloud_id}/removed_route",
	} {
		if !strings.Contains(got, w) {
			t.Errorf("missing %q in %q", w, got)
		}
	}
	if strings.Contains(got, "unmapped") || strings.Contains(got, "gone") {
		t.Errorf("unmapped paths leaked: %q", got)
	}
}

func TestSharedPrefixNarrowedByRoute(t *testing.T) {
	regs := []Registration{
		{Name: "a", Prefix: "/api/v2/scheduler", Routes: []string{"/config"}},
		{Name: "b", Prefix: "/api/v2/scheduler", Routes: []string{"/events"}},
		{Name: "c", Prefix: "/api/v2/scheduler"}, // routes live in a sub-router
	}
	names := func(ep string) string {
		var n []string
		for _, i := range servingRouters(regs, ep) {
			n = append(n, regs[i].Name)
		}
		return strings.Join(n, ",")
	}
	if got := names("/api/v2/scheduler/config"); got != "a" {
		t.Errorf("config -> %q, want a", got)
	}
	// No router declares the route: keep every prefix match.
	if got := names("/api/v2/scheduler/queues"); got != "a,b,c" {
		t.Errorf("queues -> %q, want a,b,c", got)
	}
}

func commitAll(t *testing.T, dir, msg string) {
	t.Helper()
	sh(t, dir, "add", "-A")
	sh(t, dir, "commit", "-q", "-m", msg)
}

// A router added by the fetched commits must be in the inventory, and the
// checkpoint must be the SHA that was actually scanned.
func TestFetchThenPinOneSHA(t *testing.T) {
	c, base := setup(t)
	c.Since = base
	c.Fetch = func(dir string) error {
		write(t, dir, registryPath, strings.Replace(fixtureRegistry, "    RouterRegistration(\n        name=\"other_bare_router\"",
			`    RouterRegistration(
        name="projects_router",
        module_path="backend.server.api.product.routers.projects_router",
        attr_name="router",
        prefix=f"{_API_V2_PREFIX}/projects",
    ),
    RouterRegistration(
        name="other_bare_router"`, 1))
		write(t, dir, "backend/server/api/product/routers/projects_router.py", "router = APIRouter()\n")
		commitAll(t, dir, "add projects router")
		return nil
	}
	write(t, c.Provider, "projects.go", "package provider\nvar p = \"/api/v2/projects\"\n")
	var out, errb bytes.Buffer
	if code := run(c, &out, &errb); code != 0 {
		t.Fatalf("exit %d: %s", code, errb.String())
	}
	if !strings.Contains(out.String(), "projects_router.py") {
		t.Errorf("router added by the fetch missing from the scan: %q", out.String())
	}
	got, _ := os.ReadFile(filepath.Join(c.State, "last-seen"))
	if strings.TrimSpace(string(got)) != sh(t, c.Product, "rev-parse", "HEAD") {
		t.Errorf("checkpoint %q is not the scanned head", got)
	}
}

// A mount change made only in the registry, and a mapped file removed inside
// the range, must both surface.
func TestRegistryAndRemovedFilesInRange(t *testing.T) {
	c, base := setup(t)
	c.Since = base
	write(t, c.Product, registryPath, strings.Replace(fixtureRegistry, `/clouds"`, `/clouds_v3"`, 1))
	commitAll(t, c.Product, "remount clouds")
	var out, errb bytes.Buffer
	if code := run(c, &out, &errb); code != 0 {
		t.Fatalf("exit %d: %s", code, errb.String())
	}
	if !strings.Contains(out.String(), registryPath) || !strings.Contains(out.String(), "/api/v2/clouds") {
		t.Errorf("registry-only mount change not reported: %q", out.String())
	}

	// An unrelated registry edit stays quiet.
	out.Reset()
	c.Since = sh(t, c.Product, "rev-parse", "HEAD")
	cur, _ := os.ReadFile(filepath.Join(c.Product, registryPath))
	write(t, c.Product, registryPath, string(cur)+"# comment\n")
	commitAll(t, c.Product, "unrelated registry edit")
	if code := run(c, &out, &errb); code != 0 || out.Len() != 0 {
		t.Errorf("unrelated registry edit must be quiet: %d %q", code, out.String())
	}

}

// A model file deleted in the range: only the start-of-range mapping knows it.
func TestRemovedModelFileInRange(t *testing.T) {
	c, base := setup(t)
	c.Since = base
	var out, errb bytes.Buffer
	sh(t, c.Product, "rm", "-q", "backend/server/api/base/models/cloud_base.py")
	write(t, c.Product, "backend/server/api/base/models/clouds.py", "x = 1\n")
	commitAll(t, c.Product, "remove base model")
	if code := run(c, &out, &errb); code != 0 || !strings.Contains(out.String(), "cloud_base.py") {
		t.Errorf("removed model file not reported: %d %q", code, out.String())
	}
}

// The provider composes suffixes onto a base literal, so every spec path under
// a literal equal to a router mount is provider surface.
func TestComposedPathsUnderBaseLiteral(t *testing.T) {
	c, _ := setup(t)
	read, err := newReader(c.Product, "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	m, err := buildMapping(read, c.Provider)
	if err != nil {
		t.Fatal(err)
	}
	if !m.Bases["/api/v2/clouds"] {
		t.Fatalf("base literal not recorded: %v", m.Bases)
	}
	oldS := `{"paths":{"/api/v2/clouds/{id}/composed":{"get":{"a":1}},"/api/v2/other/{id}":{"get":{}}}}`
	newS := `{"paths":{"/api/v2/clouds/{id}/composed":{"get":{"a":2}},"/api/v2/other/{id}":{"get":{"a":2}}}}`
	rows, err := nativeDiff([]byte(oldS), []byte(newS), m)
	if err != nil {
		t.Fatal(err)
	}
	got := strings.Join(rows, "|")
	if !strings.Contains(got, "changed\t/api/v2/clouds/{id}/composed") || strings.Contains(got, "other") {
		t.Errorf("composed path handling wrong: %q", got)
	}
}

// End to end through run: stored snapshot as baseline, a fake live server as
// the spec, one response field removed and one path deleted from the baseline.
func TestSpecDiffAgainstStoredSnapshot(t *testing.T) {
	c, head := setup(t)
	c.Since = head
	c.Offline = false
	c.DryRun = true
	c.NativeDiff = true // the rows asserted below are the native engine's
	live := `{"paths":{
	  "/api/v2/policy/cloud/{id}":{"get":{"r":{"$ref":"#/components/schemas/P"}}},
	  "/api/v2/clouds/{id}/resources":{"get":{"r":{"$ref":"#/components/schemas/P"}}}},
	  "components":{"schemas":{"P":{"properties":{"a":{},"b":{}}}}}}`
	baseline := `{"paths":{
	  "/api/v2/clouds/{id}/resources":{"get":{"r":{"$ref":"#/components/schemas/P"}}}},
	  "components":{"schemas":{"P":{"properties":{"a":{}}}}}}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(live))
	}))
	defer srv.Close()
	c.SpecURL = srv.URL
	write(t, c.State, "openapi.json", baseline)
	var out, errb bytes.Buffer
	if code := run(c, &out, &errb); code != 0 {
		t.Fatalf("exit %d: %s", code, errb.String())
	}
	got := out.String()
	for _, w := range []string{
		"spec\tadded\t/api/v2/policy/cloud/{id}",            // path missing from the baseline
		"spec\tchanged\t/api/v2/clouds/{id}/resources\tget", // response field missing from the baseline
	} {
		if !strings.Contains(got, w) {
			t.Errorf("missing %q in %q", w, got)
		}
	}
}

// A change confined to dependencies= inside a mapped registration touches
// neither its name nor its mount, but it is an authorization change.
func TestRegistryDependenciesChangeReported(t *testing.T) {
	c, base := setup(t)
	c.Since = base
	write(t, c.Product, registryPath, strings.Replace(fixtureRegistry,
		`prefix=f"{_API_V2_PREFIX}/clouds",`,
		`prefix=f"{_API_V2_PREFIX}/clouds",
        dependencies=_SENSITIVE_DEPENDENCIES,`, 1))
	commitAll(t, c.Product, "sensitive deps on clouds")
	var out, errb bytes.Buffer
	if code := run(c, &out, &errb); code != 0 {
		t.Fatalf("exit %d: %s", code, errb.String())
	}
	if !strings.Contains(out.String(), registryPath) || !strings.Contains(out.String(), "/api/v2/clouds") {
		t.Errorf("dependencies-only registry change not reported: %q", out.String())
	}
}

// An invalid 200 body must not replace a good snapshot, and the checkpoint
// must not advance past a spec step that did not succeed.
func TestBadSpecKeepsSnapshotAndCheckpoint(t *testing.T) {
	c, head := setup(t)
	c.Since = ""
	c.Offline = false
	good := `{"paths":{"/api/v2/clouds/{id}/resources":{"get":{}}}}`
	write(t, c.State, "openapi.json", good)
	write(t, c.State, "last-seen", head+"\n")
	write(t, c.Product, "backend/server/api/base/models/cloud_base.py", "x = 9\n")
	commitAll(t, c.Product, "newer commit")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("<html>maintenance</html>"))
	}))
	defer srv.Close()
	c.SpecURL = srv.URL
	var out, errb bytes.Buffer
	if code := run(c, &out, &errb); code != 0 {
		t.Fatalf("exit %d: %s", code, errb.String())
	}
	snap, _ := os.ReadFile(filepath.Join(c.State, "openapi.json"))
	if string(snap) != good {
		t.Errorf("snapshot overwritten by an invalid body: %q", snap)
	}
	last, _ := os.ReadFile(filepath.Join(c.State, "last-seen"))
	if strings.TrimSpace(string(last)) != head {
		t.Errorf("checkpoint advanced after a failed spec step: %q", last)
	}
}

// A failed snapshot write is a visible error and must leave last-seen alone.
func TestSnapshotWriteFailureLeavesCheckpoint(t *testing.T) {
	c, head := setup(t)
	c.Offline = false
	c.NativeDiff = true
	write(t, c.State, "last-seen", head+"\n")
	write(t, c.Product, "backend/server/api/base/models/cloud_base.py", "x = 9\n")
	commitAll(t, c.Product, "newer commit")
	// A directory where the snapshot file belongs makes the rename fail.
	if err := os.MkdirAll(filepath.Join(c.State, "openapi.json"), 0o755); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"paths":{}}`))
	}))
	defer srv.Close()
	c.SpecURL = srv.URL
	var out, errb bytes.Buffer
	if code := run(c, &out, &errb); code == 0 || !strings.Contains(errb.String(), "writing snapshot") {
		t.Errorf("want a visible error, got code %d stderr %q", code, errb.String())
	}
	last, _ := os.ReadFile(filepath.Join(c.State, "last-seen"))
	if strings.TrimSpace(string(last)) != head {
		t.Errorf("checkpoint advanced after a failed snapshot write: %q", last)
	}
}
