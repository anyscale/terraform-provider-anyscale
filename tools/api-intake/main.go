// Command api-intake reports backend API changes that can affect this
// provider. It derives which backend files serve the provider's /api/v2
// calls, lists commits touching them since the last run, reads override
// commits touching them since the last run. Commits that touch none of those
// files but do change non-test, non-generated code under the CLI or the
// services and DAO layers are reported as unmapped, so a change the mapping
// cannot attribute is still visible.
//
// It is offline by design: it never runs git fetch or git pull and makes no
// network calls. It reads whatever is already checked out at the product repo
// (git log/show against a ref); update that checkout separately, before a run.
// The product repo is never checked out or built.
//
// The first line of output says which product commit was read, so a reader can
// tell how fresh the data is. Rows are raw tab-separated, no summary:
//
//	product  <sha>  <committer date, ISO 8601>  <ref>
//	commit   <sha>  <files>  <provider prefixes>  <subject>
//	unmapped <sha>  <files>  -                    <subject>
//
// A commit gets at most one row, in git log order: a commit row if a mapped
// file affects the provider, otherwise an unmapped row listing the watched
// files that survive the exclusions in watchedFile.
//
// Exit code is 0 whether or not any commit rows follow.
//
// Usage:
//
//	api-intake [-product DIR] [-provider DIR] [-ref REF] [-since SHA]
//	           [-state DIR] [-dry-run] [-map] [-spec FILE]
//
// With -spec, no commit scan runs: the saved OpenAPI document is projected onto the provider's
// endpoints and diffed against the previous projection (see spec.go).
package main

import (
	"bytes"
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
	Product, Provider, Ref, Since, State string
	Spec                                 string
	DryRun, MapOnly                      bool
}

func main() {
	var c config
	fs := flag.NewFlagSet("api-intake", flag.ExitOnError)
	fs.StringVar(&c.Product, "product", defaultProduct(), "product repo checkout (read only; default $ANYSCALE_PRODUCT_REPO)")
	fs.StringVar(&c.Provider, "provider", "internal/provider", "provider source directory scanned for /api/v2 literals")
	fs.StringVar(&c.Ref, "ref", "origin/master", "product ref to read and log")
	fs.StringVar(&c.Since, "since", "", "override the stored last-seen SHA")
	fs.StringVar(&c.State, "state", "", "state directory (default .court/intake in the main checkout)")
	fs.BoolVar(&c.DryRun, "dry-run", false, "do not write state")
	fs.StringVar(&c.Spec, "spec", "", "saved live OpenAPI document (curl https://console.anyscale.com/api/v2/openapi.json); reports field-level changes since the previous run")
	fs.BoolVar(&c.MapOnly, "map", false, "print the endpoint to router map and exit")
	_ = fs.Parse(os.Args[1:])
	os.Exit(run(c, os.Stdout, os.Stderr))
}

func defaultProduct() string {
	if v := os.Getenv("ANYSCALE_PRODUCT_REPO"); v != "" {
		return v
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, "projects", "anyscale", "product")
}

// git runs a read-only git command against dir. It is a variable so a test can
// record every invocation.
var git = gitExec

func gitExec(dir string, args ...string) (string, error) {
	cmd, err := gitCmd(dir, args...)
	if err != nil {
		return "", err
	}
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(errb.String()))
	}
	return out.String(), nil
}

// allowedGit is every git subcommand this tool runs, all read-only and local.
// Anything else fails closed.
var allowedGit = map[string]bool{
	"version": true, "rev-parse": true, "rev-list": true,
	"show": true, "log": true, "ls-tree": true,
}

// gitCmd builds the only git subprocess this package runs. It is the sole use
// of os/exec (a test enforces that).
func gitCmd(dir string, args ...string) (*exec.Cmd, error) {
	if len(args) == 0 || !allowedGit[args[0]] {
		return nil, fmt.Errorf("git subcommand %v is not on the read-only allowlist", args)
	}
	// A partial clone lazily fetches missing blobs from its promisor remote on
	// any object read. GIT_NO_LAZY_FETCH makes that a read error instead, so
	// no git call here can touch the network. The global --no-lazy-fetch option
	// says the same thing, and a git that predates it fails with "unknown
	// option" rather than silently ignoring the env var.
	cmd := exec.Command("git", append([]string{"--no-lazy-fetch", "-C", dir}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_NO_LAZY_FETCH=1", "GIT_TERMINAL_PROMPT=0")
	return cmd, nil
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

// minGit is the first git release that honors GIT_NO_LAZY_FETCH and accepts
// --no-lazy-fetch (2.45.0). An older git would ignore the env var and silently
// allow lazy fetches.
const minGitMajor, minGitMinor = 2, 45

func checkGitVersion() error {
	out, err := git(".", "version")
	if err != nil {
		return err
	}
	return checkGitVersionString(out)
}

// checkGitVersionString applies the version floor to `git version` output.
func checkGitVersionString(out string) error {
	var maj, min int
	if _, err := fmt.Sscanf(strings.TrimSpace(out), "git version %d.%d", &maj, &min); err != nil {
		return fmt.Errorf("cannot parse git version %q", strings.TrimSpace(out))
	}
	if maj < minGitMajor || (maj == minGitMajor && min < minGitMinor) {
		return fmt.Errorf("git %d.%d is too old: need >= %d.%d for GIT_NO_LAZY_FETCH, which keeps a partial clone offline",
			maj, min, minGitMajor, minGitMinor)
	}
	return nil
}

// errWriter remembers the first write error so output failures cannot be
// ignored, and flushes the underlying writer when it can.
type errWriter struct {
	w   io.Writer
	err error
}

func (e *errWriter) Write(p []byte) (int, error) {
	if e.err != nil {
		return 0, e.err
	}
	n, err := e.w.Write(p)
	if err != nil {
		e.err = err
	}
	return n, err
}

func (e *errWriter) finish() error {
	if f, ok := e.w.(interface{ Flush() error }); ok && e.err == nil {
		e.err = f.Flush()
	}
	return e.err
}

func run(c config, stdout, stderr io.Writer) int {
	if err := checkGitVersion(); err != nil {
		_, _ = fmt.Fprintln(stderr, "error:", err)
		return 1
	}
	out := &errWriter{w: stdout}
	code := runScan(c, out, stderr)
	if code == 0 {
		if err := out.finish(); err != nil {
			_, _ = fmt.Fprintln(stderr, "error: writing output:", err)
			return 1
		}
	}
	return code
}

func runScan(c config, stdout *errWriter, stderr io.Writer) int {
	if c.State == "" {
		c.State = defaultStateDir()
	}
	// Pin ONE immutable SHA for the inventory, reads, the scanned range and
	// the checkpoint, so a moving ref cannot skew them.
	headOut, err := git(c.Product, "rev-parse", "--verify", c.Ref+"^{commit}")
	if err != nil {
		_, _ = fmt.Fprintln(stderr, "error:", err)
		return 1
	}
	head := strings.TrimSpace(headOut)
	dateOut, err := git(c.Product, "show", "-s", "--format=%cI", head)
	if err != nil {
		_, _ = fmt.Fprintln(stderr, "error:", err)
		return 1
	}
	_, _ = fmt.Fprintf(stdout, "product\t%s\t%s\t%s\n", head[:12], strings.TrimSpace(dateOut), c.Ref)
	read, err := newReader(c.Product, head)
	if err != nil {
		_, _ = fmt.Fprintln(stderr, "error:", err)
		return 1
	}
	m, err := buildMapping(read, c.Provider)
	if err != nil {
		_, _ = fmt.Fprintln(stderr, "error:", err)
		return 1
	}
	if c.MapOnly {
		printMap(stdout, m)
		return 0 // run() reports any write or flush error
	}
	if c.Spec != "" {
		return runSpec(c, m, stdout, stderr)
	}
	last := lastSeen(c)
	// The mapping at the start of the range too: routers or models removed or
	// renamed inside the range exist only there.
	scan := m
	if last != "" && last != head {
		oldRead, oerr := newReader(c.Product, last)
		if oerr != nil {
			_, _ = fmt.Fprintln(stderr, "error: reading baseline:", oerr)
			return 1
		}
		oldM, merr := buildMapping(oldRead, c.Provider)
		switch {
		case merr == nil:
			scan = mergeMappings(m, oldM)
		case errors.Is(merr, errNotInRef):
			// The registry did not exist at the baseline: nothing to merge.
		default:
			_, _ = fmt.Fprintln(stderr, "error: reading baseline:", merr)
			return 1
		}
	}
	rows, err := commitRows(c, scan, last, head, stderr)
	if err != nil {
		_, _ = fmt.Fprintln(stderr, "error:", err)
		return 1
	}
	for _, r := range rows {
		_, _ = fmt.Fprintln(stdout, r)
	}
	// Advance state only after every row was written and flushed.
	if err := stdout.finish(); err != nil {
		_, _ = fmt.Fprintln(stderr, "error: writing output:", err)
		return 1
	}
	if !c.DryRun {
		if err := writeAtomic(filepath.Join(c.State, "last-seen"), []byte(head+"\n")); err != nil {
			_, _ = fmt.Fprintln(stderr, "error: writing last-seen:", err)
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
			return "", fmt.Errorf("%s at %s: %w", rel, ref, errNotInRef)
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
		_, _ = fmt.Fprintf(w, "%s\t%s\n", ep, r)
	}
}

func commitRows(c config, m *Mapping, last, head string, stderr io.Writer) ([]string, error) {
	if last == "" {
		_, _ = fmt.Fprintln(stderr, "no baseline: recording", head[:12], "as last-seen; use -since to scan history")
		return nil, nil
	}
	if last == head {
		return nil, nil
	}
	files := append(m.files(), registryPath)
	files = append(files, watchedTrees...)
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
		fset, pset, wset := map[string]bool{}, map[string]bool{}, map[string]bool{}
		for _, f := range lines[1:] {
			f = strings.TrimSpace(f)
			if f != registryPath && m.FileEndpoints[f] == nil && watchedFile(f) {
				wset[f] = true
			}
			switch {
			case f == registryPath:
				ps, perr := registryPrefixes(c.Product, sha, m)
				if perr != nil {
					return nil, perr
				}
				if len(ps) > 0 {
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
			// A registry edit that serves no provider prefix leaves fset empty, so
			// the commit still earns an unmapped row for its watched files.
			if len(wset) > 0 {
				rows = append(rows, strings.Join([]string{
					"unmapped", sha[:12], strings.Join(sortedKeys(wset), ","), "-", subj,
				}, "\t"))
			}
			continue
		}
		rows = append(rows, strings.Join([]string{
			"commit", sha[:12], strings.Join(sortedKeys(fset), ","),
			strings.Join(sortedKeys(pset), ","), subj,
		}, "\t"))
	}
	return rows, nil
}

// watchedTrees are product directories whose changes can alter API behavior
// without touching a mapped router or model file.
var watchedTrees = []string{
	"frontend/cli/anyscale/",
	"backend/server/services/",
	"backend/server/database/daos/",
}

// watchedFile reports whether f lies under a watched tree and is neither a
// test, generated client or docs code, nor a build file.
func watchedFile(f string) bool {
	in := false
	for _, t := range watchedTrees {
		if strings.HasPrefix(f, t) {
			in = true
		}
	}
	if !in || strings.HasPrefix(f, "frontend/cli/anyscale/client/") || strings.Contains(f, "/_private/docgen/") {
		return false
	}
	segs := strings.Split(f, "/")
	for _, s := range segs[:len(segs)-1] {
		if s == "tests" || s == "test" {
			return false
		}
	}
	base := segs[len(segs)-1]
	return base != "BUILD.bazel" && base != "conftest.py" && (!strings.HasPrefix(base, "test_") || !strings.HasSuffix(base, ".py")) && !strings.HasSuffix(base, "_test.py") && !strings.HasSuffix(base, "_test.go")
}

// registryPrefixes returns the provider prefixes served by any registration
// whose whole block changed in the commit: added, removed or edited, including
// edits to dependencies= that touch neither the name nor the mount. A registry
// commit that only adds an unrelated router yields none.
func registryPrefixes(product, sha string, m *Mapping) ([]string, error) {
	newSrc, err := git(product, "show", sha+":"+registryPath)
	if err != nil {
		return nil, err
	}
	oldSrc, err := parentRegistry(product, sha)
	if err != nil {
		return nil, err
	}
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
	return sortedKeys(set), nil
}

// parentRegistry returns the registry as of sha's first parent. A root commit
// or a parent without the registry is empty; a failed read is an error.
func parentRegistry(product, sha string) (string, error) {
	out, err := git(product, "rev-list", "--parents", "-n", "1", sha)
	if err != nil {
		return "", err
	}
	if len(strings.Fields(out)) < 2 {
		return "", nil
	}
	listed, err := git(product, "ls-tree", "--name-only", sha+"^", "--", registryPath)
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(listed) == "" {
		return "", nil
	}
	return git(product, "show", sha+"^:"+registryPath)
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
