package main

import (
	"bytes"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func TestGitCmdEnvAndAllowlist(t *testing.T) {
	cmd, err := gitCmd(".", "show", "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	env := strings.Join(cmd.Env, "\n")
	for _, want := range []string{"GIT_NO_LAZY_FETCH=1", "GIT_TERMINAL_PROMPT=0"} {
		if !strings.Contains(env, want) {
			t.Errorf("git env missing %s", want)
		}
	}
	if len(cmd.Args) < 2 || cmd.Args[1] != "--no-lazy-fetch" {
		t.Errorf("git args %v must start with the global --no-lazy-fetch option", cmd.Args)
	}
	for _, a := range [][]string{{"submodule", "update", "--remote"}, {"fetch"}, {"clone", "x"}, {}} {
		if _, err := gitCmd(".", a...); err == nil {
			t.Errorf("git %v must be rejected", a)
		}
		if _, err := gitExec(".", a...); err == nil {
			t.Errorf("gitExec %v must be rejected", a)
		}
	}
}

func TestGitVersionFloor(t *testing.T) {
	for v, wantErr := range map[string]bool{
		"git version 2.44.0":                 true,
		"git version 2.44.9\n":               true,
		"git version 1.99.0":                 true,
		"git version 2.45.0":                 false,
		"git version 2.50.1 (Apple Git-155)": false,
		"git version 3.0.0":                  false,
	} {
		if err := checkGitVersionString(v); (err != nil) != wantErr {
			t.Errorf("%q: err=%v, wantErr=%v", v, err, wantErr)
		}
	}
	if err := checkGitVersionString("nonsense"); err == nil {
		t.Error("unparseable version must be rejected")
	}
}

// The package may not reach the network or spawn anything but git, and only
// gitCmd may touch os/exec.
func TestNoNetworkImportsAndExecOnlyInGitCmd(t *testing.T) {
	fset := token.NewFileSet()
	paths, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range paths {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		{
			execName := ""
			for _, imp := range f.Imports {
				p, _ := strconv.Unquote(imp.Path.Value)
				if p == "net" || strings.HasPrefix(p, "net/") {
					t.Errorf("%s imports %s", name, p)
				}
				if p == "os/exec" {
					execName = "exec"
					if imp.Name != nil {
						execName = imp.Name.Name
					}
				}
			}
			if execName == "" {
				continue
			}
			for _, d := range f.Decls {
				fd, ok := d.(*ast.FuncDecl)
				if ok && fd.Name.Name == "gitCmd" {
					continue
				}
				ast.Inspect(d, func(n ast.Node) bool {
					if sel, ok := n.(*ast.SelectorExpr); ok {
						if id, ok := sel.X.(*ast.Ident); ok && id.Name == execName {
							t.Errorf("%s: %s.%s used outside gitCmd", name, execName, sel.Sel.Name)
						}
					}
					return true
				})
			}
		}
	}
}

// A partial clone would lazily fetch missing blobs from its promisor remote.
// The tool must surface that as an error, never a fetch.
func TestPartialCloneNeverFetches(t *testing.T) {
	c, _ := setup(t)
	sh(t, c.Product, "config", "uploadpack.allowFilter", "true")
	sh(t, c.Product, "config", "uploadpack.allowAnySHA1InWant", "true")
	clone := filepath.Join(t.TempDir(), "clone")
	sh(t, ".", "clone", "-q", "--no-checkout", "--filter=blob:none", "file://"+c.Product, clone)

	trace := filepath.Join(t.TempDir(), "trace")
	t.Setenv("GIT_TRACE", trace)

	// Control: a plain git show does lazy-fetch, so the trace can see it.
	ctl := exec.Command("git", "-C", clone, "show", "HEAD:"+registryPath)
	if out, err := ctl.CombinedOutput(); err != nil {
		t.Fatalf("control show: %v\n%s", err, out)
	}
	b, _ := os.ReadFile(trace)
	if !strings.Contains(string(b), "fetch") {
		t.Skip("this git does not lazy-fetch in a partial clone; nothing to guard")
	}
	// Fresh partial clone (the control hydrated the first one).
	clone2 := filepath.Join(t.TempDir(), "clone2")
	sh(t, ".", "clone", "-q", "--no-checkout", "--filter=blob:none", "file://"+c.Product, clone2)
	if err := os.Remove(trace); err != nil {
		t.Fatal(err)
	}
	c.Product, c.Ref = clone2, "HEAD"
	var out, errb bytes.Buffer
	if code := run(c, &out, &errb); code == 0 {
		t.Fatalf("missing blobs must be an error, got exit 0: %s", out.String())
	}
	b, _ = os.ReadFile(trace)
	for _, l := range strings.Split(string(b), "\n") {
		if strings.Contains(l, "fetch") {
			t.Errorf("tool triggered a fetch: %s", l)
		}
	}
}

// pendingChange returns a config whose stored checkpoint is the baseline and
// whose product has a new commit touching a mapped model file.
func pendingChange(t *testing.T) (c config, base string) {
	t.Helper()
	c, base = setup(t)
	write(t, c.State, "last-seen", base+"\n")
	write(t, c.Product, "backend/server/api/base/models/cloud_base.py", "x = 2\n")
	commitAll(t, c.Product, "base model change")
	return c, base
}

func checkpoint(t *testing.T, c config) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(c.State, "last-seen"))
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(b))
}

func withGit(t *testing.T, f func(orig func(string, ...string) (string, error), dir string, args ...string) (string, error)) {
	t.Helper()
	orig := git
	git = func(dir string, args ...string) (string, error) { return f(orig, dir, args...) }
	t.Cleanup(func() { git = orig })
}

func TestTrackedFileReadFailureStopsAndKeepsCheckpoint(t *testing.T) {
	c, base := pendingChange(t)
	withGit(t, func(orig func(string, ...string) (string, error), dir string, args ...string) (string, error) {
		if args[0] == "show" && strings.HasSuffix(args[len(args)-1], "models/cloud_base.py") {
			return "", errors.New("unable to read blob")
		}
		return orig(dir, args...)
	})
	var out, errb bytes.Buffer
	if code := run(c, &out, &errb); code == 0 {
		t.Fatalf("tracked-file read failure must fail: %s", out.String())
	}
	if got := checkpoint(t, c); got != base {
		t.Errorf("checkpoint advanced to %s", got)
	}
}

func TestBaselineReadFailureStopsAndKeepsCheckpoint(t *testing.T) {
	c, base := pendingChange(t)
	withGit(t, func(orig func(string, ...string) (string, error), dir string, args ...string) (string, error) {
		if args[0] == "ls-tree" && args[len(args)-1] == base {
			return "", errors.New("baseline unreadable")
		}
		return orig(dir, args...)
	})
	var out, errb bytes.Buffer
	if code := run(c, &out, &errb); code == 0 {
		t.Fatalf("baseline read failure must fail: %s", out.String())
	}
	if got := checkpoint(t, c); got != base {
		t.Errorf("checkpoint advanced to %s", got)
	}
}

// A candidate module that simply is not in the tree is not an error.
func TestAbsentCandidateIsSkipped(t *testing.T) {
	c, _ := setup(t)
	var out, errb bytes.Buffer
	if code := run(c, &out, &errb); code != 0 {
		t.Fatalf("exit %d: %s", code, errb.String())
	}
}

type failWriter struct{}

func (failWriter) Write([]byte) (int, error) { return 0, errors.New("disk full") }

type flushFail struct{ bytes.Buffer }

func (*flushFail) Flush() error { return errors.New("flush failed") }

func TestOutputWriteFailureKeepsCheckpoint(t *testing.T) {
	for name, w := range map[string]interface {
		Write([]byte) (int, error)
	}{"write": failWriter{}, "flush": &flushFail{}} {
		t.Run(name, func(t *testing.T) {
			c, base := pendingChange(t)
			var errb bytes.Buffer
			if code := run(c, w, &errb); code == 0 {
				t.Fatal("output failure must fail the run")
			}
			if got := checkpoint(t, c); got != base {
				t.Errorf("checkpoint advanced to %s", got)
			}
		})
	}
}

// A tracked file that cannot be read at the baseline ref stops the run too.
func TestBaselineFileReadFailureStopsAndKeepsCheckpoint(t *testing.T) {
	c, base := pendingChange(t)
	withGit(t, func(orig func(string, ...string) (string, error), dir string, args ...string) (string, error) {
		if args[0] == "show" && strings.HasPrefix(args[len(args)-1], base+":") &&
			strings.HasSuffix(args[len(args)-1], "models/cloud_base.py") {
			return "", errors.New("unable to read blob")
		}
		return orig(dir, args...)
	})
	var out, errb bytes.Buffer
	if code := run(c, &out, &errb); code == 0 {
		t.Fatalf("baseline file read failure must fail: %s", out.String())
	}
	if got := checkpoint(t, c); got != base {
		t.Errorf("checkpoint advanced to %s", got)
	}
}

// fakeGitVersion installs a git seam that answers `git version` with v and
// fails every other command, recording each invocation.
func fakeGitVersion(t *testing.T, v string) *[][]string {
	t.Helper()
	var calls [][]string
	orig := git
	git = func(dir string, args ...string) (string, error) {
		calls = append(calls, args)
		if args[0] == "version" {
			return v, nil
		}
		return "", errors.New("stop: fake git")
	}
	t.Cleanup(func() { git = orig })
	return &calls
}

// run() must enforce the git floor before any other git command: below 2.45
// the no-lazy-fetch env var and option are ignored, so a lazy fetch could
// happen.
func TestRunRejectsOldGitBeforeAnyOtherCommand(t *testing.T) {
	calls := fakeGitVersion(t, "git version 2.44.9\n")
	var out, errb bytes.Buffer
	if code := run(config{Product: t.TempDir(), Provider: t.TempDir(), Ref: "HEAD", State: t.TempDir()}, &out, &errb); code != 1 {
		t.Fatalf("exit %d, want 1", code)
	}
	if !strings.Contains(errb.String(), "too old") {
		t.Errorf("stderr %q lacks the too-old error", errb.String())
	}
	for _, a := range *calls {
		if a[0] != "version" {
			t.Errorf("git %v ran despite an old git", a)
		}
	}
	if len(*calls) == 0 {
		t.Error("run never asked for the git version")
	}
}

func TestRunProceedsPastGitFloor(t *testing.T) {
	calls := fakeGitVersion(t, "git version 2.45.0\n")
	var out, errb bytes.Buffer
	if code := run(config{Product: t.TempDir(), Provider: t.TempDir(), Ref: "HEAD", State: t.TempDir()}, &out, &errb); code != 1 {
		t.Fatalf("exit %d, want 1 from the fake failing the next git step", code)
	}
	if strings.Contains(errb.String(), "too old") {
		t.Errorf("2.45.0 rejected: %s", errb.String())
	}
	if len(*calls) < 2 || (*calls)[0][0] != "version" || (*calls)[1][0] == "version" {
		t.Errorf("run did not reach a git step after the version check: %v", *calls)
	}
}
