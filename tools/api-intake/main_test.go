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
	return config{Product: product, Provider: prov, Ref: "HEAD", State: t.TempDir()},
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

	// Nothing new: only the freshness line.
	if code := run(c, &out, &errb); code != 0 || commitRowsOf(out.String()) != "" {
		t.Fatalf("expected no commit rows, exit 0, got %d %q", code, out.String())
	}
	out.Reset()

	// An unmapped file changes: still quiet.
	write(t, c.Product, "backend/server/api/product/models/unrelated.py", "x = 2\n")
	sh(t, c.Product, "commit", "-q", "-am", "unrelated")
	if code := run(c, &out, &errb); code != 0 || commitRowsOf(out.String()) != "" {
		t.Fatalf("unmapped change must produce no rows, got %d %q", code, out.String())
	}
	out.Reset()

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
	if n := strings.Count(commitRowsOf(row), "commit\t"); n != 1 {
		t.Errorf("want exactly one commit row, got %q", row)
	}
}

// commitRowsOf drops the leading freshness line.
func commitRowsOf(out string) string {
	var keep []string
	for _, l := range strings.Split(out, "\n") {
		if l != "" && !strings.HasPrefix(l, "product\t") {
			keep = append(keep, l)
		}
	}
	return strings.Join(keep, "\n")
}

// The first output line names the product commit that was read and its
// committer date, so a reader can judge how fresh the data is.
func TestFreshnessLine(t *testing.T) {
	c, _ := setup(t)
	var out, errb bytes.Buffer
	if code := run(c, &out, &errb); code != 0 {
		t.Fatalf("exit %d: %s", code, errb.String())
	}
	first, _, _ := strings.Cut(out.String(), "\n")
	f := strings.Split(first, "\t")
	sha := sh(t, c.Product, "rev-parse", "HEAD")
	date := sh(t, c.Product, "show", "-s", "--format=%cI", "HEAD")
	if len(f) != 4 || f[0] != "product" || f[1] != sha[:12] || f[2] != date || f[3] != "HEAD" {
		t.Errorf("freshness line = %q, want product\t%s\t%s\tHEAD", first, sha[:12], date)
	}
}

// The tool is offline: no run mode may invoke git fetch, pull or any other
// network subcommand.
func TestNeverFetchesOrPulls(t *testing.T) {
	c, base := setup(t)
	c.Since = base
	write(t, c.Product, "backend/server/api/base/models/cloud_base.py", "x = 2\n")
	commitAll(t, c.Product, "base model change")
	var calls [][]string
	orig := git
	git = func(dir string, args ...string) (string, error) {
		calls = append(calls, args)
		return orig(dir, args...)
	}
	defer func() { git = orig }()
	for _, mapOnly := range []bool{false, true} {
		c.MapOnly = mapOnly
		var out, errb bytes.Buffer
		if code := run(c, &out, &errb); code != 0 {
			t.Fatalf("exit %d: %s", code, errb.String())
		}
	}
	if len(calls) == 0 {
		t.Fatal("seam recorded no git calls")
	}
	for _, a := range calls {
		switch a[0] {
		case "fetch", "pull", "clone", "remote", "ls-remote", "push":
			t.Errorf("network git subcommand invoked: git %v", a)
		}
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
	if code := run(c, &out, &errb); code != 0 || commitRowsOf(out.String()) != "" {
		t.Errorf("unrelated registry edit must produce no rows: %d %q", code, out.String())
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

// Commits that change watched code no mapped file covers get one unmapped
// row; tests, generated code and build files get none; a commit that also
// touches a mapped file keeps only its commit row. Order follows git log.
func TestUnmappedRows(t *testing.T) {
	c, base := setup(t)
	c.Since = base
	step := func(msg string, files map[string]string) {
		for rel, body := range files {
			write(t, c.Product, rel, body)
		}
		commitAll(t, c.Product, msg)
	}
	step("cli only", map[string]string{"frontend/cli/anyscale/commands/cloud.py": "x = 1\n"})
	step("test only", map[string]string{
		"backend/server/services/tests/test_a.py": "x = 1\n",
		"backend/server/services/foo_test.py":     "x = 1\n",
		"backend/server/services/conftest.py":     "x = 1\n",
	})
	step("generated only", map[string]string{
		"frontend/cli/anyscale/client/api.py":             "x = 1\n",
		"frontend/cli/anyscale/_private/docgen/gen.py":    "x = 1\n",
		"frontend/cli/anyscale/_private/docgen/x/gen2.py": "x = 1\n",
	})
	step("build only", map[string]string{"backend/server/services/BUILD.bazel": "x\n"})
	step("dao only", map[string]string{"backend/server/database/daos/asyncio/cloud_dao.py": "x = 1\n"})
	step("mapped plus service", map[string]string{
		"backend/server/api/product/routers/clouds_router.py": fixtureFiles["backend/server/api/product/routers/clouds_router.py"] + "# edit\n",
		"backend/server/services/helper.py":                   "x = 1\n",
	})
	step("cli and excluded", map[string]string{
		"frontend/cli/anyscale/util.py":    "x = 1\n",
		"frontend/cli/anyscale/tests/t.py": "x = 1\n",
	})

	// A registry edit that serves no provider prefix, beside a CLI change.
	step("registry comment and cli", map[string]string{
		registryPath:                     fixtureRegistry + "# comment\n",
		"frontend/cli/anyscale/util2.py": "x = 1\n",
	})

	var out, errb bytes.Buffer
	if code := run(c, &out, &errb); code != 0 {
		t.Fatalf("exit %d: %s", code, errb.String())
	}
	var got []string
	for _, l := range strings.Split(commitRowsOf(out.String()), "\n") {
		f := strings.Split(l, "\t")
		if len(f) != 5 {
			t.Fatalf("row %q does not have 5 columns", l)
		}
		got = append(got, f[0]+"|"+f[2]+"|"+f[3]+"|"+f[4])
	}
	// git log is newest first.
	want := []string{
		"unmapped|frontend/cli/anyscale/util2.py|-|registry comment and cli",
		"unmapped|frontend/cli/anyscale/util.py|-|cli and excluded",
		"commit|backend/server/api/product/routers/clouds_router.py|/api/v2/clouds|mapped plus service",
		"unmapped|backend/server/database/daos/asyncio/cloud_dao.py|-|dao only",
		"unmapped|frontend/cli/anyscale/commands/cloud.py|-|cli only",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("rows:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}
