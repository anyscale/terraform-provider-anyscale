// Command api-intake reports backend API changes that can affect this
// provider. It derives which backend files serve the provider's /api/v2
// calls, lists commits touching them since the last run, reads override
// commits touching them since the last run.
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
//
// Exit code is 0 whether or not any commit rows follow.
//
// Usage:
//
//	api-intake [-product DIR] [-provider DIR] [-ref REF] [-since SHA]
//	           [-state DIR] [-dry-run] [-map]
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
	fs.BoolVar(&c.MapOnly, "map", false, "print the endpoint to router map and exit")
	_ = fs.Parse(os.Args[1:])
	os.Exit(run(c, os.Stdout, os.Stderr))
}

func defaultProduct() string {
	if v := os.Getenv("ANYSCALE_PRODUCT_REPO"); v != "" {
		return v
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, "Projects", "Anyscale", "product")
}

// git runs a read-only git command against dir. It is a variable so a test can
// record every invocation.
var git = gitExec

func gitExec(dir string, args ...string) (string, error) {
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
	// Pin ONE immutable SHA for the inventory, reads, the scanned range and
	// the checkpoint, so a moving ref cannot skew them.
	headOut, err := git(c.Product, "rev-parse", "--verify", c.Ref+"^{commit}")
	if err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return 1
	}
	head := strings.TrimSpace(headOut)
	dateOut, err := git(c.Product, "show", "-s", "--format=%cI", head)
	if err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return 1
	}
	fmt.Fprintf(stdout, "product\t%s\t%s\t%s\n", head[:12], strings.TrimSpace(dateOut), c.Ref)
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
	for _, r := range rows {
		fmt.Fprintln(stdout, r)
	}
	// Advance state only after the rows were produced.
	if !c.DryRun {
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
		rows = append(rows, strings.Join([]string{
			"commit", sha[:12], strings.Join(sortedKeys(fset), ","),
			strings.Join(sortedKeys(pset), ","), subj,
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
