package main

import (
	"bytes"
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
	rows, err := nativeDiff([]byte(oldS), []byte(newS), eps)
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
