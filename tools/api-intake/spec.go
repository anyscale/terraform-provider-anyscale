package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"time"
)

const defaultSpecURL = "https://console.anyscale.com/api/v2/openapi.json"

func fetchSpec(url string) ([]byte, error) {
	client := &http.Client{Timeout: 60 * time.Second}
	resp, err := client.Get(url)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("GET %s: %s", url, resp.Status)
	}
	return io.ReadAll(resp.Body)
}

type specDoc map[string]any

func parseSpec(b []byte) (specDoc, error) {
	var d specDoc
	if err := json.Unmarshal(b, &d); err != nil {
		return nil, err
	}
	return d, nil
}

func (d specDoc) paths() map[string]any {
	p, _ := d["paths"].(map[string]any)
	return p
}

// mappedPath reports whether a spec path is one the provider calls.
func mappedPath(specPath string, endpoints []string) bool {
	sp := normalizeEndpoint(specPath)
	for _, e := range endpoints {
		if pathsMatch(sp, e) {
			return true
		}
	}
	return false
}

// deref inlines local $ref targets so a change to a model shows up on every
// path that uses it. Cycles are cut at the repeated reference.
func deref(root map[string]any, v any, stack map[string]bool) any {
	switch t := v.(type) {
	case map[string]any:
		if ref, ok := t["$ref"].(string); ok && strings.HasPrefix(ref, "#/") {
			if stack[ref] {
				return map[string]any{"$ref": ref}
			}
			var cur any = root
			for _, part := range strings.Split(strings.TrimPrefix(ref, "#/"), "/") {
				m, ok := cur.(map[string]any)
				if !ok {
					return t
				}
				cur = m[part]
			}
			stack[ref] = true
			out := deref(root, cur, stack)
			delete(stack, ref)
			return out
		}
		out := make(map[string]any, len(t))
		for k, x := range t {
			out[k] = deref(root, x, stack)
		}
		return out
	case []any:
		out := make([]any, len(t))
		for i, x := range t {
			out[i] = deref(root, x, stack)
		}
		return out
	}
	return v
}

// filterSpec keeps only mapped paths, with their components, as JSON.
func filterSpec(d specDoc, endpoints []string) []byte {
	kept := map[string]any{}
	for p, item := range d.paths() {
		if mappedPath(p, endpoints) {
			kept[p] = item
		}
	}
	out := map[string]any{"openapi": d["openapi"], "info": d["info"], "paths": kept}
	if c, ok := d["components"]; ok {
		out["components"] = c
	}
	b, _ := json.Marshal(out)
	return b
}

// nativeDiff compares mapped paths between two specs with $refs inlined.
func nativeDiff(oldB, newB []byte, endpoints []string) ([]string, error) {
	oldD, err := parseSpec(oldB)
	if err != nil {
		return nil, fmt.Errorf("snapshot: %w", err)
	}
	newD, err := parseSpec(newB)
	if err != nil {
		return nil, fmt.Errorf("live spec: %w", err)
	}
	var rows []string
	oldP, newP := oldD.paths(), newD.paths()
	for p, item := range newP {
		if !mappedPath(p, endpoints) {
			continue
		}
		prev, ok := oldP[p]
		switch {
		case !ok:
			rows = append(rows, "added\t"+p)
		case !reflect.DeepEqual(deref(oldD, prev, map[string]bool{}), deref(newD, item, map[string]bool{})):
			rows = append(rows, "changed\t"+p+"\t"+changedOps(deref(oldD, prev, map[string]bool{}), deref(newD, item, map[string]bool{})))
		}
	}
	for p := range oldP {
		if _, ok := newP[p]; !ok && mappedPath(p, endpoints) {
			rows = append(rows, "removed\t"+p)
		}
	}
	sort.Strings(rows)
	return rows, nil
}

func changedOps(a, b any) string {
	am, _ := a.(map[string]any)
	bm, _ := b.(map[string]any)
	var ops []string
	for k := range am {
		if !reflect.DeepEqual(am[k], bm[k]) {
			ops = append(ops, k)
		}
	}
	for k := range bm {
		if _, ok := am[k]; !ok {
			ops = append(ops, k)
		}
	}
	sort.Strings(ops)
	return strings.Join(ops, ",")
}

// oasdiffRows runs oasdiff changelog and breaking over filtered specs.
func oasdiffRows(bin string, oldB, newB []byte, endpoints []string) ([]string, error) {
	dir, err := os.MkdirTemp("", "api-intake-")
	if err != nil {
		return nil, err
	}
	defer func() { _ = os.RemoveAll(dir) }()
	oldD, err := parseSpec(oldB)
	if err != nil {
		return nil, err
	}
	newD, err := parseSpec(newB)
	if err != nil {
		return nil, err
	}
	oldF, newF := filepath.Join(dir, "old.json"), filepath.Join(dir, "new.json")
	if err := os.WriteFile(oldF, filterSpec(oldD, endpoints), 0o600); err != nil {
		return nil, err
	}
	if err := os.WriteFile(newF, filterSpec(newD, endpoints), 0o600); err != nil {
		return nil, err
	}
	var rows []string
	for _, sub := range []string{"changelog", "breaking"} {
		var out bytes.Buffer
		cmd := exec.Command(bin, sub, oldF, newF) //nolint:gosec // bin comes from PATH lookup
		cmd.Stdout = &out
		if err := cmd.Run(); err != nil {
			return nil, fmt.Errorf("oasdiff %s: %w", sub, err)
		}
		for _, l := range strings.Split(out.String(), "\n") {
			if l = strings.TrimSpace(l); l != "" {
				rows = append(rows, "oasdiff-"+sub+"\t"+l)
			}
		}
	}
	return rows, nil
}
