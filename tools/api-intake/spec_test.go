package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

var specMapping = &Mapping{
	Endpoints: []string{"/api/v2/things/%s"},
	Bases:     map[string]bool{"/api/v2/widgets": true},
}

// specDoc builds an OpenAPI document with POST /api/v2/things/{thing_id}: reqSchema is its request
// body and respSchema its 200 response, both raw JSON schemas; components is the raw "schemas"
// object (or "").
func specDoc(t *testing.T, reqSchema, respSchema, components string) map[string]any {
	t.Helper()
	if components == "" {
		components = "{}"
	}
	return parseDoc(t, `{"paths":{"/api/v2/things/{thing_id}":{"post":{
	  "requestBody":{"content":{"application/json":{"schema":`+reqSchema+`}}},
	  "responses":{"200":{"content":{"application/json":{"schema":`+respSchema+`}}},
	               "422":{"content":{"application/json":{"schema":{"type":"object","properties":{"detail":{"type":"string"}}}}}}}}}},
	  "components":{"schemas":`+components+`}}`)
}

func parseDoc(t *testing.T, s string) map[string]any {
	t.Helper()
	var d map[string]any
	if err := json.Unmarshal([]byte(s), &d); err != nil {
		t.Fatalf("bad fixture: %v\n%s", err, s)
	}
	return d
}

func obj(props string, required ...string) string {
	req := "[]"
	if len(required) > 0 {
		req = `["` + strings.Join(required, `","`) + `"]`
	}
	return `{"type":"object","properties":{` + props + `},"required":` + req + `}`
}

func diffDocs(t *testing.T, old, cur map[string]any) []string {
	t.Helper()
	return diffProjections(projectSpec(old, specMapping), projectSpec(cur, specMapping))
}

func wantRows(t *testing.T, got []string, want ...string) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("got %d rows, want %d:\ngot:  %q\nwant: %q", len(got), len(want), got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("row %d = %q, want %q", i, got[i], want[i])
		}
	}
}

const thingsPath = "/api/v2/things/{thing_id}"

func row(kind, field, detail string) string {
	return strings.Join([]string{"spec", thingsPath, "POST", kind, field, detail}, "\t")
}

// One fixture pair per kind. Each pair differs in exactly one way, so exactly one row is expected;
// dropping that kind's detection makes its case fail.
func TestSpecKinds(t *testing.T) {
	str := `{"type":"string"}`
	cases := []struct {
		name     string
		old, cur map[string]any
		want     []string
	}{
		{
			name: "removed-field",
			old:  specDoc(t, `{}`, obj(`"a":`+str+`,"b":`+str), ""),
			cur:  specDoc(t, `{}`, obj(`"a":`+str), ""),
			want: []string{row("removed-field", "out:b", "string")},
		},
		{
			name: "type-changed",
			old:  specDoc(t, `{}`, obj(`"a":`+str), ""),
			cur:  specDoc(t, `{}`, obj(`"a":{"type":"integer"}`), ""),
			want: []string{row("type-changed", "out:a", "string -> integer")},
		},
		{
			name: "became-required",
			old:  specDoc(t, obj(`"a":`+str), `{}`, ""),
			cur:  specDoc(t, obj(`"a":`+str, "a"), `{}`, ""),
			want: []string{row("became-required", "in:a", "optional -> required")},
		},
		{
			name: "enum-value-removed",
			old:  specDoc(t, obj(`"a":{"type":"string","enum":["x","y"]}`), `{}`, ""),
			cur:  specDoc(t, obj(`"a":{"type":"string","enum":["x"]}`), `{}`, ""),
			want: []string{row("enum-value-removed", "in:a", "y")},
		},
		{
			name: "nullable-changed",
			old:  specDoc(t, `{}`, obj(`"a":`+str), ""),
			cur:  specDoc(t, `{}`, obj(`"a":{"anyOf":[`+str+`,{"type":"null"}]}`), ""),
			want: []string{row("nullable-changed", "out:a", "nullable false -> true")},
		},
		{
			name: "path-removed",
			old:  specDoc(t, `{}`, obj(`"a":`+str), ""),
			cur:  parseDoc(t, `{"paths":{}}`),
			want: []string{strings.Join([]string{"spec", thingsPath, "POST", "path-removed", "-", "-"}, "\t")},
		},
		{
			name: "new-field",
			old:  specDoc(t, `{}`, obj(`"a":`+str), ""),
			cur:  specDoc(t, `{}`, obj(`"a":`+str+`,"b":`+str), ""),
			want: []string{row("new-field", "out:b", "string")},
		},
		{
			name: "new-required-request-field-is-became-required",
			old:  specDoc(t, obj(`"a":`+str), `{}`, ""),
			cur:  specDoc(t, obj(`"a":`+str+`,"b":`+str, "b"), `{}`, ""),
			want: []string{row("became-required", "in:b", "absent -> required")},
		},
		{
			name: "enum-value-added",
			old:  specDoc(t, `{}`, obj(`"a":{"type":"string","enum":["x"]}`), ""),
			cur:  specDoc(t, `{}`, obj(`"a":{"type":"string","enum":["x","y"]}`), ""),
			want: []string{row("enum-value-added", "out:a", "y")},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			wantRows(t, diffDocs(t, tc.old, tc.cur), tc.want...)
		})
	}
}

// Changes the projection must not report.
func TestSpecIgnores(t *testing.T) {
	str := `{"type":"string"}`
	t.Run("descriptions and titles", func(t *testing.T) {
		old := specDoc(t, `{}`, obj(`"a":`+str), "")
		cur := specDoc(t, `{}`, obj(`"a":{"type":"string","description":"new words","title":"A"}`), "")
		wantRows(t, diffDocs(t, old, cur))
	})
	t.Run("required out field and nullable in field", func(t *testing.T) {
		// became-required is a request-side break and nullable-changed a response-side one.
		old := specDoc(t, obj(`"a":`+str), obj(`"a":`+str), "")
		cur := specDoc(t, obj(`"a":{"anyOf":[`+str+`,{"type":"null"}]}`), obj(`"a":`+str, "a"), "")
		wantRows(t, diffDocs(t, old, cur))
	})
	t.Run("paths outside the provider's surface", func(t *testing.T) {
		d := parseDoc(t, `{"paths":{"/api/v2/unrelated/{id}":{"get":{"responses":{"200":{"content":{"application/json":{"schema":{"type":"object","properties":{"x":{"type":"string"}}}}}}}}}}}`)
		if p := projectSpec(d, specMapping); len(p.Ops) != 0 || len(p.Fields) != 0 {
			t.Errorf("out-of-scope path projected: %+v", p)
		}
	})
	t.Run("a path under a base is in scope", func(t *testing.T) {
		d := parseDoc(t, `{"paths":{"/api/v2/widgets/deep/{id}":{"get":{"responses":{"200":{"content":{"application/json":{"schema":{"type":"object","properties":{"x":{"type":"string"}}}}}}}}}}}`)
		if p := projectSpec(d, specMapping); len(p.Ops) != 1 {
			t.Errorf("path under a base must be in scope: %+v", p)
		}
	})
	t.Run("a new operation is not a field change", func(t *testing.T) {
		old := parseDoc(t, `{"paths":{}}`)
		wantRows(t, diffDocs(t, old, specDoc(t, `{}`, obj(`"a":`+str), "")))
	})
	t.Run("error responses are not projected", func(t *testing.T) {
		p := projectSpec(specDoc(t, `{}`, obj(`"a":`+str), ""), specMapping)
		for k := range p.Fields {
			if strings.Contains(k, "detail") {
				t.Errorf("422 body leaked into projection: %s", k)
			}
		}
	})
}

// Rows are ranked by kind, most severe first, whatever order the changes were found in.
func TestSpecRowOrder(t *testing.T) {
	str := `{"type":"string"}`
	old := specDoc(t, obj(`"a":{"type":"string","enum":["x"]}`), obj(`"gone":`+str+`,"t":`+str), "")
	cur := specDoc(t, obj(`"a":{"type":"string","enum":["x","y"]},"n":`+str), obj(`"t":{"type":"integer"},"fresh":`+str), "")
	got := diffDocs(t, old, cur)
	wantRows(t, got,
		row("removed-field", "out:gone", "string"),
		row("type-changed", "out:t", "string -> integer"),
		row("new-field", "in:n", "string"),
		row("new-field", "out:fresh", "string"),
		row("enum-value-added", "in:a", "y"),
	)
}

// $ref is followed transitively, and a cycle terminates.
func TestSpecRefs(t *testing.T) {
	components := `{
	  "Outer":{"type":"object","properties":{"inner":{"$ref":"#/components/schemas/Inner"}}},
	  "Inner":{"type":"object","properties":{"leaf":{"type":"string"}}},
	  "Node":{"type":"object","properties":{"name":{"type":"string"},"child":{"$ref":"#/components/schemas/Node"}}}
	}`
	t.Run("transitive", func(t *testing.T) {
		p := projectSpec(specDoc(t, `{}`, `{"$ref":"#/components/schemas/Outer"}`, components), specMapping)
		if _, ok := p.Fields[thingsPath+" POST out inner.leaf"]; !ok {
			t.Errorf("leaf behind two refs missing: %v", p.Fields)
		}
	})
	t.Run("cycle terminates", func(t *testing.T) {
		done := make(chan specProjection)
		go func() {
			done <- projectSpec(specDoc(t, `{"$ref":"#/components/schemas/Node"}`, `{"$ref":"#/components/schemas/Node"}`, components), specMapping)
		}()
		p := <-done
		if _, ok := p.Fields[thingsPath+" POST out name"]; !ok {
			t.Errorf("fields before the cycle missing: %v", p.Fields)
		}
		if f, ok := p.Fields[thingsPath+" POST out child"]; !ok || !strings.HasPrefix(f.Type, "ref:") {
			t.Errorf("cycle edge should be recorded as a ref, got %+v (present=%v)", f, ok)
		}
	})
	t.Run("a change behind a ref is seen", func(t *testing.T) {
		withLeaf := func(typ string) map[string]any {
			c := strings.Replace(components, `"leaf":{"type":"string"}`, `"leaf":{"type":"`+typ+`"}`, 1)
			return specDoc(t, `{}`, `{"$ref":"#/components/schemas/Outer"}`, c)
		}
		wantRows(t, diffDocs(t, withLeaf("string"), withLeaf("integer")),
			row("type-changed", "out:inner.leaf", "string -> integer"))
	})
}

func writeSpec(t *testing.T, dir string, doc map[string]any) string {
	t.Helper()
	b, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, "openapi.json")
	if err := os.WriteFile(p, b, 0o644); err != nil { //nolint:gosec // test file
		t.Fatal(err)
	}
	return p
}

// First run writes only the baseline; the next prints the diff and stores the new projection;
// -dry-run stores nothing.
func TestRunSpecBaselineThenDiff(t *testing.T) {
	str := `{"type":"string"}`
	state := t.TempDir()
	c := config{State: state}
	var out, errb bytes.Buffer

	c.Spec = writeSpec(t, t.TempDir(), specDoc(t, `{}`, obj(`"a":`+str+`,"b":`+str), ""))
	if code := runSpec(c, specMapping, &out, &errb); code != 0 {
		t.Fatalf("first run exit %d: %s", code, errb.String())
	}
	header, rows := splitSpecOutput(out.String())
	if len(rows) != 0 || !strings.HasPrefix(header, "specfile\topenapi.json\t") || !strings.HasSuffix(header, "\t-") {
		t.Errorf("first run must print only a header with no baseline, got header %q rows %q", header, rows)
	}
	firstSHA := strings.Split(header, "\t")[2]
	if _, err := os.Stat(filepath.Join(state, "spec-projection.json")); err != nil {
		t.Fatalf("baseline not written: %v", err)
	}
	if !strings.Contains(errb.String(), "no baseline") {
		t.Errorf("first run should say it recorded a baseline, got %q", errb.String())
	}

	c.Spec = writeSpec(t, t.TempDir(), specDoc(t, `{}`, obj(`"a":`+str), ""))
	c.DryRun = true
	out.Reset()
	errb.Reset()
	if code := runSpec(c, specMapping, &out, &errb); code != 0 {
		t.Fatalf("dry run exit %d: %s", code, errb.String())
	}
	header, rows = splitSpecOutput(out.String())
	wantRows(t, rows, row("removed-field", "out:b", "string"))
	if got := strings.Split(header, "\t"); len(got) != 4 || got[2] == firstSHA || got[3] != firstSHA {
		t.Errorf("header must name the new spec and the baseline it was compared with, got %q (baseline run sha %s)", header, firstSHA)
	}

	// The dry run stored nothing, so the same change is reported again.
	c.DryRun = false
	out.Reset()
	if code := runSpec(c, specMapping, &out, &errb); code != 0 {
		t.Fatalf("second run exit %d", code)
	}
	_, rows = splitSpecOutput(out.String())
	wantRows(t, rows, row("removed-field", "out:b", "string"))

	// Now the baseline is current: nothing to report.
	out.Reset()
	if code := runSpec(c, specMapping, &out, &errb); code != 0 {
		t.Fatalf("third run exit %d", code)
	}
	if _, rows = splitSpecOutput(out.String()); len(rows) != 0 {
		t.Errorf("unchanged spec must print no rows, got %q", rows)
	}
}

func TestRunSpecErrors(t *testing.T) {
	var out, errb bytes.Buffer
	if code := runSpec(config{State: t.TempDir(), Spec: filepath.Join(t.TempDir(), "missing.json")}, specMapping, &out, &errb); code == 0 {
		t.Error("a missing spec file must fail")
	}
	bad := filepath.Join(t.TempDir(), "bad.json")
	if err := os.WriteFile(bad, []byte("not json"), 0o644); err != nil { //nolint:gosec // test file
		t.Fatal(err)
	}
	if code := runSpec(config{State: t.TempDir(), Spec: bad}, specMapping, &out, &errb); code == 0 {
		t.Error("an unparseable spec must fail")
	}
}

// End to end through run(): the product line comes first, spec rows follow, and no commit scan or
// last-seen write happens.
func TestRunWithSpecFlag(t *testing.T) {
	c, _ := setup(t)
	str := `{"type":"string"}`
	m, err := func() (*Mapping, error) {
		read, err := newReader(c.Product, c.Ref)
		if err != nil {
			return nil, err
		}
		return buildMapping(read, c.Provider)
	}()
	if err != nil {
		t.Fatal(err)
	}
	if len(m.Endpoints) == 0 {
		t.Fatal("fixture has no provider endpoints")
	}
	// A path that matches the first fixture endpoint.
	ep := strings.NewReplacer("%s", "{x}").Replace(m.Endpoints[0])
	mk := func(fields string) map[string]any {
		return parseDoc(t, `{"paths":{"`+ep+`":{"get":{"responses":{"200":{"content":{"application/json":{"schema":`+obj(fields)+`}}}}}}}}`)
	}
	run1 := func(doc map[string]any) (string, string) {
		c.Spec = writeSpec(t, t.TempDir(), doc)
		var out, errb bytes.Buffer
		if code := run(c, &out, &errb); code != 0 {
			t.Fatalf("exit %d: %s", code, errb.String())
		}
		return out.String(), errb.String()
	}
	out, _ := run1(mk(`"a":` + str + `,"b":` + str))
	if !strings.HasPrefix(out, "product\t") || !strings.Contains(out, "\nspecfile\t") || strings.Count(out, "\n") != 2 {
		t.Errorf("baseline run should print only the product and specfile lines, got %q", out)
	}
	out, _ = run1(mk(`"a":` + str))
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if len(lines) != 3 || !strings.HasPrefix(lines[1], "specfile\t") || !strings.Contains(lines[2], "\tremoved-field\tout:b\t") {
		t.Errorf("want product line, specfile line, then one removed-field row, got %q", lines)
	}
	if _, err := os.Stat(filepath.Join(c.State, "last-seen")); err == nil {
		t.Error("spec mode must not advance last-seen")
	}
}

// A spec that is valid JSON but cannot be the API document must fail without touching the stored
// baseline, otherwise every field would be reported as removed and the baseline lost.
func TestRunSpecFailsClosedAndKeepsBaseline(t *testing.T) {
	str := `{"type":"string"}`
	state := t.TempDir()
	var out, errb bytes.Buffer
	good := specDoc(t, `{}`, obj(`"a":`+str), "")
	if code := runSpec(config{State: state, Spec: writeSpec(t, t.TempDir(), good)}, specMapping, &out, &errb); code != 0 {
		t.Fatalf("baseline run exit %d: %s", code, errb.String())
	}
	statePath := filepath.Join(state, "spec-projection.json")
	before, err := os.ReadFile(statePath)
	if err != nil {
		t.Fatal(err)
	}

	bad := map[string]map[string]any{
		"no paths key":           parseDoc(t, `{"openapi":"3.1.0"}`),
		"paths not an object":    parseDoc(t, `{"paths":[]}`),
		"empty paths":            parseDoc(t, `{"paths":{}}`),
		"all paths out of scope": parseDoc(t, `{"paths":{"/api/v2/unrelated/{id}":{"get":{"responses":{"200":{"content":{"application/json":{"schema":{"type":"object","properties":{"x":{"type":"string"}}}}}}}}}}}`),
	}
	for name, doc := range bad {
		t.Run(name, func(t *testing.T) {
			var o, e bytes.Buffer
			if code := runSpec(config{State: state, Spec: writeSpec(t, t.TempDir(), doc)}, specMapping, &o, &e); code == 0 {
				t.Errorf("must fail, got exit 0 with output %q", o.String())
			}
			if o.Len() != 0 {
				t.Errorf("must print no rows, got %q", o.String())
			}
			after, err := os.ReadFile(statePath)
			if err != nil || !bytes.Equal(before, after) {
				t.Errorf("baseline was changed or removed (read err: %v)", err)
			}
		})
	}
}

// splitSpecOutput separates the specfile header line from the spec rows.
func splitSpecOutput(out string) (header string, rows []string) {
	for _, l := range strings.Split(strings.TrimSpace(out), "\n") {
		switch {
		case l == "":
		case strings.HasPrefix(l, "specfile\t"):
			header = l
		default:
			rows = append(rows, l)
		}
	}
	return header, rows
}

// A nullable wrapper around a $ref (Pydantic v2 Optional[Model] or Optional[Enum]) keeps its
// nullability: a response going from {$ref} to anyOf[{$ref}, null] is a nullable-changed row.
func TestSpecNullableThroughRef(t *testing.T) {
	components := `{
	  "Model":{"type":"object","properties":{"x":{"type":"string"}}},
	  "Kind":{"type":"string","enum":["a","b"]}
	}`
	for _, tc := range []struct{ name, ref string }{
		{"object", "Model"},
		{"enum", "Kind"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			plain := `{"$ref":"#/components/schemas/` + tc.ref + `"}`
			wrapped := `{"anyOf":[` + plain + `,{"type":"null"}]}`
			old := specDoc(t, `{}`, obj(`"f":`+plain), components)
			cur := specDoc(t, `{}`, obj(`"f":`+wrapped), components)
			wantRows(t, diffDocs(t, old, cur), row("nullable-changed", "out:f", "nullable false -> true"))
			// And back: dropping the null branch is the reverse change.
			wantRows(t, diffDocs(t, cur, old), row("nullable-changed", "out:f", "nullable true -> false"))
		})
	}
}

// allOf is conjunctive: a field required in any branch is required, and enums narrow to the values
// every branch allows. A union (as anyOf gets) would hide both changes.
func TestSpecAllOfIsConjunctive(t *testing.T) {
	str := `{"type":"string"}`
	t.Run("required in one branch", func(t *testing.T) {
		old := specDoc(t, obj(`"a":`+str), `{}`, "")
		cur := specDoc(t, `{"allOf":[`+obj(`"a":`+str)+`,`+obj(`"a":`+str, "a")+`]}`, `{}`, "")
		wantRows(t, diffDocs(t, old, cur), row("became-required", "in:a", "optional -> required"))
	})
	t.Run("enums intersect", func(t *testing.T) {
		old := specDoc(t, obj(`"f":{"type":"string","enum":["a","b","c"]}`), `{}`, "")
		cur := specDoc(t, obj(`"f":{"allOf":[{"type":"string","enum":["a","b"]},{"enum":["b","c"]}]}`), `{}`, "")
		wantRows(t, diffDocs(t, old, cur),
			row("enum-value-removed", "in:f", "a"),
			row("enum-value-removed", "in:f", "c"))
	})
	t.Run("anyOf still unions", func(t *testing.T) {
		old := specDoc(t, obj(`"f":{"type":"string","enum":["a"]}`), `{}`, "")
		cur := specDoc(t, obj(`"f":{"anyOf":[{"type":"string","enum":["a"]},{"type":"string","enum":["b"]}]}`), `{}`, "")
		wantRows(t, diffDocs(t, old, cur), row("enum-value-added", "in:f", "b"))
	})
}

// A "required" list beside allOf names properties the branches define; it must not be lost.
func TestSpecRequiredBesideAllOf(t *testing.T) {
	str := `{"type":"string"}`
	branch := obj(`"a":` + str)
	components := `{
	  "Base":` + branch + `,
	  "Wrapped":{"allOf":[` + branch + `],"required":["a"]},
	  "WrappedRef":{"allOf":[{"$ref":"#/components/schemas/Base"}],"required":["a"]}
	}`
	old := specDoc(t, branch, `{}`, components)
	wantRequired := row("became-required", "in:a", "optional -> required")
	for name, schema := range map[string]string{
		"inline":               `{"allOf":[` + branch + `],"required":["a"]}`,
		"through a $ref":       `{"$ref":"#/components/schemas/Wrapped"}`,
		"allOf branch is $ref": `{"$ref":"#/components/schemas/WrappedRef"}`,
	} {
		t.Run(name, func(t *testing.T) {
			wantRows(t, diffDocs(t, old, specDoc(t, schema, `{}`, components)), wantRequired)
		})
	}
}
