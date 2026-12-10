// Command api-intake reports backend API changes that can affect this
// provider. It derives which backend files serve the provider's /api/v2
// calls, lists commits touching them since the last run, reads override
// flags from the pull requests behind those commits, and diffs the live
// OpenAPI spec against a stored snapshot.
//
// The product repo is only read (git log/show against a ref); it is never
// checked out or built. Output is raw tab-separated rows, no summary:
//
//	commit  <sha>  <files>  <provider prefixes>  <flags>  <subject>
//	spec    <added|changed|removed|oasdiff-...>  <detail>
//
// Nothing is printed, and the exit code is 0, when nothing matches.
//
// Usage:
//
//	api-intake [-product DIR] [-provider DIR] [-ref REF] [-since SHA]
//	           [-state DIR] [-spec-url URL] [-dry-run] [-offline] [-map]
package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

type config struct {
	Product, Provider, Ref, Since, State, SpecURL string
	DryRun, Offline, MapOnly, NativeDiff          bool
	// Fetch, when set, runs before the ref is pinned. main sets it unless offline.
	Fetch func(dir string) error
}

const (
	flagNoCompat = "NO_API_COMPATIBILITY_CHECK"
	flagBreaking = "user-impact-breaking"
)

func main() {
	var c config
	fs := flag.NewFlagSet("api-intake", flag.ExitOnError)
	fs.StringVar(&c.Product, "product", defaultProduct(), "product repo checkout (read only; default $ANYSCALE_PRODUCT_REPO)")
	fs.StringVar(&c.Provider, "provider", "internal/provider", "provider source directory scanned for /api/v2 literals")
	fs.StringVar(&c.Ref, "ref", "origin/master", "product ref to read and log")
	fs.StringVar(&c.Since, "since", "", "override the stored last-seen SHA")
	fs.StringVar(&c.State, "state", "", "state directory (default .court/intake in the main checkout)")
	fs.StringVar(&c.SpecURL, "spec-url", defaultSpecURL, "live OpenAPI spec URL")
	fs.BoolVar(&c.DryRun, "dry-run", false, "do not write state")
	fs.BoolVar(&c.Offline, "offline", false, "no network: skip fetch, gh and the live spec")
	fs.BoolVar(&c.NativeDiff, "native-diff", false, "use the built-in spec diff even when oasdiff is on PATH")
	fs.BoolVar(&c.MapOnly, "map", false, "print the endpoint to router map and exit")
	_ = fs.Parse(os.Args[1:])
	if !c.Offline && !c.MapOnly {
		c.Fetch = func(dir string) error { _, err := git(dir, "fetch", "origin"); return err }
	}
	os.Exit(run(c, os.Stdout, os.Stderr))
}

func defaultProduct() string {
	if v := os.Getenv("ANYSCALE_PRODUCT_REPO"); v != "" {
		return v
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, "Projects", "Anyscale", "product")
}

func git(dir string, args ...string) (string, error) {
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(errb.String()))
	}
	return out.String(), nil
}

// defaultStateDir is .court/intake under the main checkout, found through the
// shared git dir so it is the same from any worktree.
func defaultStateDir() string {
	out, err := git(".", "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil {
		return filepath.Join(".court", "intake")
	}
	return filepath.Join(filepath.Dir(strings.TrimSpace(out)), ".court", "intake")
}

func run(c config, stdout, stderr io.Writer) int {
	if c.State == "" {
		c.State = defaultStateDir()
	}
	// Fetch first, then pin ONE immutable SHA for the inventory, reads, the
	// scanned range and the checkpoint, so a moving ref cannot skew them.
	if c.Fetch != nil {
		if err := c.Fetch(c.Product); err != nil {
			fmt.Fprintln(stderr, "warning: fetch failed, using local refs:", err)
		}
	}
	headOut, err := git(c.Product, "rev-parse", "--verify", c.Ref+"^{commit}")
	if err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return 1
	}
	head := strings.TrimSpace(headOut)
	read, err := newReader(c.Product, head)
	if err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return 1
	}
	m, err := buildMapping(read, c.Provider)
	if err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return 1
	}
	if c.MapOnly {
		printMap(stdout, m)
		return 0
	}
	last := lastSeen(c)
	// The mapping at the start of the range too: routers or models removed or
	// renamed inside the range exist only there.
	scan := m
	if last != "" && last != head {
		if oldRead, oerr := newReader(c.Product, last); oerr == nil {
			if oldM, merr := buildMapping(oldRead, c.Provider); merr == nil {
				scan = mergeMappings(m, oldM)
			}
		}
	}
	rows, err := commitRows(c, scan, last, head, stderr)
	if err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return 1
	}
	specRows, snapshot, specOK := specChanges(c, m, stderr)
	for _, r := range append(rows, specRows...) {
		fmt.Fprintln(stdout, r)
	}
	// Advance state only after a full successful run, so a bad spec response
	// never replaces a good baseline or skips a range that was not fully seen.
	if !c.DryRun && specOK {
		if snapshot != nil {
			if err := writeAtomic(filepath.Join(c.State, "openapi.json"), snapshot); err != nil {
				fmt.Fprintln(stderr, "error: writing snapshot; last-seen left unchanged:", err)
				return 1
			}
		}
		if err := writeAtomic(filepath.Join(c.State, "last-seen"), []byte(head+"\n")); err != nil {
			fmt.Fprintln(stderr, "error: writing last-seen:", err)
			return 1
		}
	}
	return 0
}

func lastSeen(c config) string {
	if c.Since != "" {
		return c.Since
	}
	if b, err := os.ReadFile(filepath.Join(c.State, "last-seen")); err == nil { //nolint:gosec // state path from flag
		return strings.TrimSpace(string(b))
	}
	return ""
}

// newReader lists the files at ref once, so probing for modules that do not
// exist costs nothing, and caches the contents it does read.
func newReader(dir, ref string) (readerFn, error) {
	out, err := git(dir, "ls-tree", "-r", "--name-only", ref)
	if err != nil {
		return nil, err
	}
	exists := map[string]bool{}
	for _, f := range strings.Split(out, "\n") {
		exists[f] = true
	}
	cache := map[string]string{}
	return func(rel string) (string, error) {
		if !exists[rel] {
			return "", fmt.Errorf("%s: not in %s", rel, ref)
		}
		if s, ok := cache[rel]; ok {
			return s, nil
		}
		s, err := git(dir, "show", ref+":"+rel)
		if err == nil {
			cache[rel] = s
		}
		return s, err
	}, nil
}

func printMap(w io.Writer, m *Mapping) {
	for _, ep := range m.Endpoints {
		r := strings.Join(m.EndpointRouters[ep], ",")
		if r == "" {
			r = "UNMAPPED"
		}
		fmt.Fprintf(w, "%s\t%s\n", ep, r)
	}
}

func commitRows(c config, m *Mapping, last, head string, stderr io.Writer) ([]string, error) {
	if last == "" {
		fmt.Fprintln(stderr, "no baseline: recording", head[:12], "as last-seen; use -since to scan history")
		return nil, nil
	}
	if last == head {
		return nil, nil
	}
	files := append(m.files(), registryPath)
	args := append([]string{"log", "--name-only", "--format=%x01%H%x09%s", last + ".." + head, "--"}, files...)
	out, err := git(c.Product, args...)
	if err != nil {
		return nil, err
	}
	var rows []string
	for _, blk := range strings.Split(out, "\x01") {
		lines := strings.Split(strings.TrimSpace(blk), "\n")
		sha, subj, ok := strings.Cut(lines[0], "\t")
		if !ok || sha == "" {
			continue
		}
		fset, pset := map[string]bool{}, map[string]bool{}
		for _, f := range lines[1:] {
			f = strings.TrimSpace(f)
			switch {
			case f == registryPath:
				if ps := registryPrefixes(c.Product, sha, m); len(ps) > 0 {
					fset[f] = true
					for _, p := range ps {
						pset[p] = true
					}
				}
			case m.FileEndpoints[f] != nil:
				fset[f] = true
				for p := range m.FileEndpoints[f] {
					pset[p] = true
				}
			}
		}
		if len(fset) == 0 {
			continue
		}
		flags := prFlags(c, sha, stderr)
		rows = append(rows, strings.Join([]string{
			"commit", sha[:12], strings.Join(sortedKeys(fset), ","),
			strings.Join(sortedKeys(pset), ","), strings.Join(flags, ","), subj,
		}, "\t"))
	}
	return rows, nil
}

// registryPrefixes returns the provider prefixes served by any registration
// whose whole block changed in the commit: added, removed or edited, including
// edits to dependencies= that touch neither the name nor the mount. A registry
// commit that only adds an unrelated router yields none.
func registryPrefixes(product, sha string, m *Mapping) []string {
	newSrc, err := git(product, "show", sha+":"+registryPath)
	if err != nil {
		return nil
	}
	oldSrc, _ := git(product, "show", sha+"^:"+registryPath) // empty for a root commit
	blocks := func(src string) map[string]Registration {
		out := map[string]Registration{}
		for _, r := range parseRegistry(src) {
			out[r.ModulePath+"|"+r.Name] = r
		}
		return out
	}
	oldB, newB := blocks(oldSrc), blocks(newSrc)
	set := map[string]bool{}
	mark := func(r Registration) {
		for _, ep := range m.Endpoints {
			served := r.Prefix != apiPrefix && hasPrefix(ep, r.Prefix)
			for _, n := range m.EndpointRouters[ep] {
				if n == r.Name {
					served = true
				}
			}
			if served {
				set[endpointPrefix(ep)] = true
			}
		}
	}
	for k, r := range newB {
		if o, ok := oldB[k]; !ok || o.Block != r.Block {
			mark(r)
			if ok {
				mark(o)
			}
		}
	}
	for k, o := range oldB {
		if _, ok := newB[k]; !ok {
			mark(o)
		}
	}
	return sortedKeys(set)
}

type pullInfo struct {
	Title string `json:"title"`
	Body  string `json:"body"`
	Head  struct {
		SHA string `json:"sha"`
	} `json:"head"`
}

func ghAPI(args ...string) ([]byte, error) {
	return exec.Command("gh", append([]string{"api"}, args...)...).Output()
}

// prFlags reads override flags from the PR title and head commit, never from
// the squash message on master (it drops them).
func prFlags(c config, sha string, stderr io.Writer) []string {
	if c.Offline {
		return nil
	}
	remote, err := git(c.Product, "remote", "get-url", "origin")
	if err != nil {
		return nil
	}
	slug := repoSlug(strings.TrimSpace(remote))
	b, err := ghAPI(fmt.Sprintf("repos/%s/commits/%s/pulls", slug, sha))
	if err != nil {
		fmt.Fprintln(stderr, "warning: gh unavailable for", sha[:12])
		return []string{"gh-unavailable"}
	}
	var prs []pullInfo
	if json.Unmarshal(b, &prs) != nil {
		return nil
	}
	set := map[string]bool{}
	for _, pr := range prs {
		if strings.Contains(pr.Title, flagNoCompat) {
			set[flagNoCompat] = true
		}
		if strings.Contains(strings.ToLower(pr.Body), "user impact: breaking") {
			set[flagBreaking] = true
		}
		if pr.Head.SHA == "" {
			continue
		}
		if msg, err := ghAPI(fmt.Sprintf("repos/%s/commits/%s", slug, pr.Head.SHA), "--jq", ".commit.message"); err == nil &&
			strings.Contains(string(msg), flagNoCompat) {
			set[flagNoCompat] = true
		}
	}
	return sortedKeys(set)
}

// repoSlug turns a git remote URL into owner/name.
func repoSlug(url string) string {
	url = strings.TrimSuffix(url, ".git")
	if i := strings.Index(url, "github.com"); i >= 0 {
		return strings.TrimLeft(url[i+len("github.com"):], ":/")
	}
	return url
}

// writeAtomic writes a temp file beside path, then renames it into place.
func writeAtomic(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil { //nolint:gosec // state dir, not secret
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".tmp-")
	if err != nil {
		return err
	}
	_, werr := tmp.Write(data)
	cerr := tmp.Close()
	if werr != nil || cerr != nil {
		_ = os.Remove(tmp.Name())
		return fmt.Errorf("writing %s: %w", path, errors.Join(werr, cerr))
	}
	if err := os.Chmod(tmp.Name(), 0o600); err != nil {
		_ = os.Remove(tmp.Name())
		return err
	}
	return os.Rename(tmp.Name(), path)
}

// specChanges returns diff rows, the validated live bytes to store as the next
// snapshot (nil when there is nothing to store), and whether the step
// succeeded. A failed fetch, an invalid body or a failed diff is not a success.
func specChanges(c config, m *Mapping, stderr io.Writer) (rows []string, snapshot []byte, ok bool) {
	if c.Offline {
		return nil, nil, true
	}
	live, err := fetchSpec(c.SpecURL)
	if err != nil {
		fmt.Fprintln(stderr, "warning: live spec:", err)
		return nil, nil, false
	}
	if d, perr := parseSpec(live); perr != nil || d.paths() == nil {
		fmt.Fprintln(stderr, "warning: live spec is not a valid OpenAPI document; keeping the previous snapshot")
		return nil, nil, false
	}
	old, err := os.ReadFile(filepath.Join(c.State, "openapi.json")) //nolint:gosec // state path from flag
	if err != nil {
		fmt.Fprintln(stderr, "no spec snapshot: storing the live spec as baseline")
		return nil, live, true
	}
	var lines []string
	if bin, lerr := exec.LookPath("oasdiff"); lerr == nil && !c.NativeDiff {
		lines, err = oasdiffRows(bin, old, live, m)
	} else {
		lines, err = nativeDiff(old, live, m)
	}
	if err != nil {
		fmt.Fprintln(stderr, "warning: spec diff:", err)
		return nil, nil, false
	}
	rows = make([]string, 0, len(lines))
	for _, l := range lines {
		rows = append(rows, "spec\t"+l)
	}
	return rows, live, true
}
