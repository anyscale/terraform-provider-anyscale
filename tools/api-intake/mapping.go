package main

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

const apiPrefix = "/api/v2"

// registryPath is where the backend mounts every router on the API.
const registryPath = "backend/server/api/product/router_registry.py"

// Registration is one router mounted by the backend registry.
type Registration struct {
	Name       string
	ModulePath string // dotted python module
	Prefix     string // resolved mount prefix, e.g. /api/v2/clouds
	File       string // repo-relative .py file for ModulePath
	Routes     []string
	Block      string // the whole RouterRegistration(...) text
}

// Mapping ties provider endpoints to backend files.
type Mapping struct {
	// Endpoints is the provider's normalized /api/v2 literals.
	Endpoints []string
	// FileEndpoints maps a backend file to the provider prefixes it can affect.
	FileEndpoints map[string]map[string]bool
	// Bases are provider literals equal to a router mount (for example
	// /api/v2/role_bindings). The provider composes suffixes onto these, so
	// every spec path beneath one is treated as provider surface.
	Bases map[string]bool
	// EndpointRouters lists, per provider endpoint, the routers that serve it.
	EndpointRouters map[string][]string
}

var (
	registrationRe = regexp.MustCompile(`(?s)RouterRegistration\((.*?)\n\s*\),`)
	moduleRe       = regexp.MustCompile(`module_path="([^"]+)"`)
	nameRe         = regexp.MustCompile(`\bname="([^"]+)"`)
	prefixRe       = regexp.MustCompile(`prefix=(?:f"\{_API_V2_PREFIX\}([^"]*)"|_API_V2_PREFIX|"([^"]*)")`)
	routeRe        = regexp.MustCompile(`@\w+\.(?:get|post|put|delete|patch|api_route)\(\s*f?"([^"]*)"`)
	fromImportRe   = regexp.MustCompile(`(?m)^from\s+(backend[\w.]*)\s+import\s+(\([^)]*\)|[^\n(]+)`)
	plainImportRe  = regexp.MustCompile(`(?m)^import\s+(backend[\w.]*)`)
	literalRe      = regexp.MustCompile(`"(/api/v2[A-Za-z0-9_\-/%.{}?=&]*)"`)
)

// parseRegistry extracts registrations from router_registry.py text.
func parseRegistry(src string) []Registration {
	var out []Registration
	for _, m := range registrationRe.FindAllStringSubmatch(src, -1) {
		body := m[1]
		mod := moduleRe.FindStringSubmatch(body)
		pre := prefixRe.FindStringSubmatch(body)
		if mod == nil || pre == nil {
			continue
		}
		r := Registration{ModulePath: mod[1], File: moduleFile(mod[1]), Block: body}
		if n := nameRe.FindStringSubmatch(body); n != nil {
			r.Name = n[1]
		} else {
			r.Name = path.Base(r.File)
		}
		// Group 1 is the f-string suffix, group 2 a plain literal, neither
		// matched means the bare prefix.
		switch {
		case pre[1] != "":
			r.Prefix = apiPrefix + pre[1]
		case pre[2] != "":
			r.Prefix = pre[2]
		default:
			r.Prefix = apiPrefix
		}
		out = append(out, r)
	}
	return out
}

func moduleFile(mod string) string { return strings.ReplaceAll(mod, ".", "/") + ".py" }

// errNotInRef marks a file that does not exist at the ref. Every other reader
// error means a tracked file could not be read and must stop the run.
var errNotInRef = errors.New("not in ref")

// readerFn returns the content of a repo-relative file, or an error.
type readerFn func(rel string) (string, error)

// resolveModule resolves a dotted module to a file the reader can read. A
// candidate absent at the ref is skipped; any other read error is returned.
func resolveModule(read readerFn, mod string) (string, string, bool, error) {
	for _, cand := range []string{moduleFile(mod), strings.ReplaceAll(mod, ".", "/") + "/__init__.py"} {
		s, err := read(cand)
		if err == nil {
			return cand, s, true, nil
		}
		if !errors.Is(err, errNotInRef) {
			return "", "", false, err
		}
	}
	return "", "", false, nil
}

// pyImports lists backend modules a python source imports, including
// "from pkg import mod" where pkg.mod is itself a module.
func pyImports(read readerFn, src string) ([]string, error) {
	seen := map[string]bool{}
	var out []string
	add := func(m string) {
		if !seen[m] {
			seen[m] = true
			out = append(out, m)
		}
	}
	for _, m := range plainImportRe.FindAllStringSubmatch(src, -1) {
		add(m[1])
	}
	for _, m := range fromImportRe.FindAllStringSubmatch(src, -1) {
		add(m[1])
		list := strings.NewReplacer("(", " ", ")", " ", "\n", " ").Replace(m[2])
		for _, item := range strings.Split(list, ",") {
			f := strings.Fields(strings.SplitN(strings.TrimSpace(item), "#", 2)[0])
			if len(f) == 0 {
				continue
			}
			sub := m[1] + "." + f[0]
			_, _, ok, err := resolveModule(read, sub)
			if err != nil {
				return nil, err
			}
			if ok {
				add(sub)
			}
		}
	}
	return out, nil
}

// isModelFile limits the import walk to API-layer model modules; database and
// shared-utils models are storage detail, imported by nearly everything.
func isModelFile(rel string) bool {
	return strings.Contains(rel, "/api/") && strings.Contains(rel, "/models/")
}

// routerFiles returns a router's own file plus the model modules it reaches,
// following imports from model modules into further model modules.
func routerFiles(read readerFn, reg *Registration) ([]string, error) {
	src, err := read(reg.File)
	if errors.Is(err, errNotInRef) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	for _, m := range routeRe.FindAllStringSubmatch(src, -1) {
		reg.Routes = append(reg.Routes, m[1])
	}
	files := []string{reg.File}
	visited := map[string]bool{reg.File: true}
	queue := []string{src}
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		mods, err := pyImports(read, cur)
		if err != nil {
			return nil, err
		}
		for _, mod := range mods {
			rel, body, ok, err := resolveModule(read, mod)
			if err != nil {
				return nil, err
			}
			if !ok || visited[rel] || !isModelFile(rel) {
				continue
			}
			visited[rel] = true
			files = append(files, rel)
			queue = append(queue, body)
		}
	}
	return files, nil
}

// providerEndpoints scans non-test Go files for /api/v2 string literals.
func providerEndpoints(dir string) ([]string, error) {
	set := map[string]bool{}
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") {
			return nil
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		for _, m := range literalRe.FindAllStringSubmatch(string(b), -1) {
			set[normalizeEndpoint(m[1])] = true
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(set))
	for e := range set {
		out = append(out, e)
	}
	sort.Strings(out)
	return out, nil
}

// normalizeEndpoint drops the query string and any trailing slash.
func normalizeEndpoint(p string) string {
	if i := strings.IndexByte(p, '?'); i >= 0 {
		p = p[:i]
	}
	return strings.TrimRight(p, "/")
}

func segments(p string) []string { return strings.Split(strings.Trim(p, "/"), "/") }

func isWild(s string) bool { return strings.Contains(s, "%") || strings.HasPrefix(s, "{") }

// pathsMatch compares two paths segment by segment; %s and {x} match anything.
func pathsMatch(a, b string) bool {
	as, bs := segments(a), segments(b)
	if len(as) != len(bs) {
		return false
	}
	for i := range as {
		if as[i] != bs[i] && !isWild(as[i]) && !isWild(bs[i]) {
			return false
		}
	}
	return true
}

func hasPrefix(endpoint, prefix string) bool {
	return endpoint == prefix || strings.HasPrefix(endpoint, prefix+"/")
}

// endpointPrefix is the "prefix" shown in output: /api/v2/<first segment>.
func endpointPrefix(e string) string {
	s := segments(strings.TrimPrefix(e, apiPrefix))
	return apiPrefix + "/" + s[0]
}

// routerServes reports whether reg serves endpoint. A router mounted at a
// non-root prefix matches on prefix alone (it may nest sub-routers); one
// mounted at the bare API prefix must match on prefix plus a route path.
func routerServes(reg *Registration, endpoint string) bool {
	if !hasPrefix(endpoint, reg.Prefix) {
		return false
	}
	if reg.Prefix != apiPrefix {
		return true
	}
	for _, r := range reg.Routes {
		if pathsMatch(endpoint, normalizeEndpoint(reg.Prefix+r)) {
			return true
		}
	}
	return false
}

// servingRouters returns the registrations that serve endpoint. When several
// routers share a mount prefix, routes narrow them to the ones declaring a
// matching path. If none declares one (the route may sit in a nested
// sub-router), all prefix matches are kept: over-matching is the safe error.
func servingRouters(regs []Registration, endpoint string) []int {
	var byPrefix, byRoute []int
	for i := range regs {
		r := &regs[i]
		if !hasPrefix(endpoint, r.Prefix) {
			continue
		}
		if r.Prefix == apiPrefix && !routerServes(r, endpoint) {
			continue
		}
		byPrefix = append(byPrefix, i)
		for _, rt := range r.Routes {
			if pathsMatch(endpoint, normalizeEndpoint(r.Prefix+rt)) {
				byRoute = append(byRoute, i)
				break
			}
		}
	}
	if len(byPrefix) > 1 && len(byRoute) > 0 {
		return byRoute
	}
	return byPrefix
}

// buildMapping derives the endpoint to router to file map from the registry
// at ref in the product repo and the provider source tree.
func buildMapping(read readerFn, providerDir string) (*Mapping, error) {
	regSrc, err := read(registryPath)
	if err != nil {
		return nil, fmt.Errorf("reading router registry: %w", err)
	}
	regs := parseRegistry(regSrc)
	if len(regs) == 0 {
		return nil, fmt.Errorf("no router registrations found in %s", registryPath)
	}
	eps, err := providerEndpoints(providerDir)
	if err != nil {
		return nil, err
	}
	m := &Mapping{Endpoints: eps, FileEndpoints: map[string]map[string]bool{}, EndpointRouters: map[string][]string{}, Bases: map[string]bool{}}
	filesOf := make([][]string, len(regs))
	for i := range regs {
		if filesOf[i], err = routerFiles(read, &regs[i]); err != nil {
			return nil, fmt.Errorf("reading %s: %w", regs[i].File, err)
		}
	}
	for _, ep := range eps {
		for _, i := range servingRouters(regs, ep) {
			m.EndpointRouters[ep] = append(m.EndpointRouters[ep], regs[i].Name)
			if regs[i].Prefix != apiPrefix && ep == regs[i].Prefix {
				m.Bases[ep] = true
			}
			for _, f := range filesOf[i] {
				if m.FileEndpoints[f] == nil {
					m.FileEndpoints[f] = map[string]bool{}
				}
				m.FileEndpoints[f][endpointPrefix(ep)] = true
			}
		}
	}
	return m, nil
}

// files returns the sorted mapped file list.
func (m *Mapping) files() []string {
	out := make([]string, 0, len(m.FileEndpoints))
	for f := range m.FileEndpoints {
		out = append(out, f)
	}
	sort.Strings(out)
	return out
}

func sortedKeys(s map[string]bool) []string {
	out := make([]string, 0, len(s))
	for k := range s {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// mergeMappings unions two mappings, used to scan both ends of a range.
func mergeMappings(a, b *Mapping) *Mapping {
	out := &Mapping{Endpoints: a.Endpoints, EndpointRouters: a.EndpointRouters, Bases: a.Bases,
		FileEndpoints: map[string]map[string]bool{}}
	for _, src := range []*Mapping{a, b} {
		for f, ps := range src.FileEndpoints {
			if out.FileEndpoints[f] == nil {
				out.FileEndpoints[f] = map[string]bool{}
			}
			for p := range ps {
				out.FileEndpoints[f][p] = true
			}
		}
	}
	return out
}
