package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// Spec mode (-spec FILE) compares the live OpenAPI document, which the operator saved
// beforehand, against the previous run's projection of it. It makes no network call.
//
// The projection keeps only what the provider can be affected by: every path and method inside
// the provider's surface (the mapping's Endpoints and Bases), with the request body and the 2xx
// response flattened to one entry per field: type, whether it is required, nullable, and its enum
// values. Descriptions and examples are ignored.
//
// Rows, one per change, tab-separated, in rank order:
//
//	spec  <path>  <METHOD>  <kind>  <in|out>:<field>  <detail>
//
// A path-removed row has "-" for field and detail. Kinds, most severe first: removed-field,
// type-changed, became-required (an optional request field that became required, or a new
// required one), enum-value-removed, nullable-changed, path-removed, new-field, enum-value-added.
//
// Before the rows, one header line says which spec was read and which baseline it was compared
// with, so a reader can tell how fresh the comparison is:
//
//	specfile  <file name>  <sha256, 12 hex>  <baseline sha256, 12 hex, or - when none>

// specKinds is the rank order of the row kinds; a lower index is more severe.
var specKinds = []string{
	"removed-field", "type-changed", "became-required", "enum-value-removed",
	"nullable-changed", "path-removed", "new-field", "enum-value-added",
}

var httpMethods = []string{"get", "put", "post", "delete", "patch"}

// specField is one flattened request or response field.
type specField struct {
	Type     string   `json:"type"`
	Required bool     `json:"required,omitempty"`
	Nullable bool     `json:"nullable,omitempty"`
	Enum     []string `json:"enum,omitempty"`
}

// specProjection is what is stored between runs.
type specProjection struct {
	// SHA is the sha256 of the spec file this projection came from, so a later run can say which
	// baseline it compared against.
	SHA string `json:"sha256,omitempty"`
	// Ops is every in-scope "<path> <METHOD>".
	Ops []string `json:"ops"`
	// Fields is keyed "<path> <METHOD> <in|out> <field>".
	Fields map[string]specField `json:"fields"`
}

// inScope reports whether a spec path is provider surface: it matches a provider endpoint, or sits
// at or beneath a base the provider composes suffixes onto.
func inScope(m *Mapping, path string) bool {
	if !strings.HasPrefix(path, apiPrefix) {
		return false
	}
	for _, e := range m.Endpoints {
		if pathsMatch(path, e) {
			return true
		}
	}
	for b := range m.Bases {
		if hasPrefix(path, b) {
			return true
		}
	}
	return false
}

// projectSpec flattens the in-scope part of a parsed OpenAPI document.
func projectSpec(doc map[string]any, m *Mapping) specProjection {
	p := specProjection{Fields: map[string]specField{}}
	paths, _ := doc["paths"].(map[string]any)
	for path, item := range paths {
		if !inScope(m, path) {
			continue
		}
		ops, _ := item.(map[string]any)
		for _, method := range httpMethods {
			op, ok := ops[method].(map[string]any)
			if !ok {
				continue
			}
			label := path + " " + strings.ToUpper(method)
			p.Ops = append(p.Ops, label)
			f := &flattener{doc: doc, out: p.Fields, prefix: label}
			if body, ok := op["requestBody"].(map[string]any); ok {
				f.dir = "in"
				f.walk(jsonContentSchema(body), "", false, nil)
			}
			if resps, ok := op["responses"].(map[string]any); ok {
				f.dir = "out"
				for code, r := range resps {
					if !strings.HasPrefix(code, "2") {
						continue
					}
					if rm, ok := r.(map[string]any); ok {
						f.walk(jsonContentSchema(rm), "", false, nil)
					}
				}
			}
		}
	}
	sort.Strings(p.Ops)
	return p
}

// jsonContentSchema returns content["application/json"].schema of a request body or response.
func jsonContentSchema(holder map[string]any) map[string]any {
	content, _ := holder["content"].(map[string]any)
	mt, _ := content["application/json"].(map[string]any)
	s, _ := mt["schema"].(map[string]any)
	return s
}

// flattener walks one schema, resolving $ref transitively. A $ref already being expanded on the
// current path is recorded by name and not entered again, so a cycle terminates.
type flattener struct {
	doc    map[string]any
	out    map[string]specField
	prefix string // "<path> <METHOD>"
	dir    string // in | out
}

func (f *flattener) key(field string) string {
	return f.prefix + " " + f.dir + " " + field
}

// resolve follows a "#/components/schemas/X" reference and returns its name.
func (f *flattener) resolve(ref string) (map[string]any, string) {
	const pre = "#/"
	if !strings.HasPrefix(ref, pre) {
		return nil, ref
	}
	var cur any = f.doc
	for _, seg := range strings.Split(strings.TrimPrefix(ref, pre), "/") {
		m, ok := cur.(map[string]any)
		if !ok {
			return nil, ref
		}
		cur = m[seg]
	}
	s, _ := cur.(map[string]any)
	return s, ref[strings.LastIndex(ref, "/")+1:]
}

// walk records the field at name (empty for the body root) and recurses into its children.
// required says the parent object lists this field as required; stack holds the refs open on this
// path.
func (f *flattener) walk(s map[string]any, name string, required bool, stack []string) {
	if s == nil {
		return
	}
	if ref, ok := s["$ref"].(string); ok {
		for _, open := range stack {
			if open == ref {
				if name != "" {
					refNullable, _ := s["nullable"].(bool)
					f.record(name, specField{Type: "ref:" + ref[strings.LastIndex(ref, "/")+1:], Required: required, Nullable: refNullable})
				}
				return
			}
		}
		refNullable, _ := s["nullable"].(bool)
		target, _ := f.resolve(ref)
		if target == nil {
			if name != "" {
				f.record(name, specField{Type: "unresolved:" + ref, Required: required, Nullable: refNullable})
			}
			return
		}
		// A wrapper such as anyOf[{$ref}, null] is nullable; the target must keep that.
		f.walk(withNullable(target, refNullable), name, required, append(append([]string(nil), stack...), ref))
		return
	}

	// Merge allOf into one view; take the non-null branches of anyOf/oneOf as alternatives.
	merged := map[string]any{}
	for k, v := range s {
		merged[k] = v
	}
	nullable, _ := s["nullable"].(bool)
	var alts []map[string]any
	for _, key := range []string{"anyOf", "oneOf"} {
		list, _ := s[key].([]any)
		for _, a := range list {
			am, _ := a.(map[string]any)
			if t, _ := am["type"].(string); t == "null" {
				nullable = true
				continue
			}
			alts = append(alts, am)
		}
	}
	var allOf []map[string]any
	if list, ok := s["allOf"].([]any); ok {
		for _, a := range list {
			if am, ok := a.(map[string]any); ok {
				allOf = append(allOf, am)
			}
		}
	}
	typ, tnull := schemaType(s)
	nullable = nullable || tnull

	if len(allOf) > 0 {
		f.walkAllOf(s, allOf, name, required, nullable, stack)
		for _, a := range alts {
			f.walk(withNullable(a, nullable), name, required, stack)
		}
		return
	}

	if name != "" && len(alts) == 0 {
		fld := specField{Type: typ, Required: required, Nullable: nullable}
		if enum, ok := s["enum"].([]any); ok {
			for _, e := range enum {
				fld.Enum = append(fld.Enum, fmt.Sprint(e))
			}
			sort.Strings(fld.Enum)
		}
		f.record(name, fld)
	}

	reqSet := map[string]bool{}
	if reqs, ok := s["required"].([]any); ok {
		for _, r := range reqs {
			if rs, ok := r.(string); ok {
				reqSet[rs] = true
			}
		}
	}
	if props, ok := s["properties"].(map[string]any); ok {
		for pn, pv := range props {
			pm, _ := pv.(map[string]any)
			f.walk(pm, joinField(name, pn), reqSet[pn], stack)
		}
	}
	if items, ok := s["items"].(map[string]any); ok {
		f.walk(items, name+"[]", false, stack)
	}
	if ap, ok := s["additionalProperties"].(map[string]any); ok {
		f.walk(ap, name+"{}", false, stack)
	}
	for _, a := range alts {
		f.walk(withNullable(a, nullable), name, required, stack)
	}
}

// walkAllOf flattens a schema whose allOf lists branches that must ALL hold. Each branch (and the
// schema's own keywords, which count as one more) is flattened on its own, then a field that more
// than one branch describes is combined conjunctively: required if any branch requires it, and an
// enum narrows to the values every branch allows. anyOf and oneOf keep the union rules in record.
func (f *flattener) walkAllOf(s map[string]any, allOf []map[string]any, name string, required, nullable bool, stack []string) {
	branches := append([]map[string]any(nil), allOf...)
	own := map[string]any{}
	for k, v := range s {
		switch k {
		case "allOf", "anyOf", "oneOf":
		default:
			own[k] = v
		}
	}
	for _, k := range []string{"properties", "items", "additionalProperties", "enum", "type"} {
		if _, ok := own[k]; ok {
			branches = append(branches, own)
			break
		}
	}
	combined := map[string]specField{}
	for _, b := range branches {
		sub := &flattener{doc: f.doc, out: map[string]specField{}, prefix: f.prefix, dir: f.dir}
		sub.walk(withNullable(b, nullable), name, required, stack)
		for k, fld := range sub.out {
			if prev, ok := combined[k]; ok {
				combined[k] = andField(prev, fld)
			} else {
				combined[k] = fld
			}
		}
	}
	// A "required" list beside allOf names properties that the branches define: they are
	// required whichever branch declared them.
	if reqs, ok := s["required"].([]any); ok {
		for _, r := range reqs {
			rn, ok := r.(string)
			if !ok {
				continue
			}
			k := f.key(joinField(name, rn))
			if fld, ok := combined[k]; ok {
				fld.Required = true
				combined[k] = fld
			}
		}
	}
	for k, fld := range combined {
		f.recordKey(k, fld)
	}
}

// andField combines two descriptions of one field that must both hold.
func andField(a, b specField) specField {
	switch {
	case a.Type == "any":
		a.Type = b.Type
	case b.Type != "any" && a.Type != b.Type:
		a.Type = joinTypes(a.Type, b.Type)
	}
	a.Required = a.Required || b.Required
	a.Nullable = a.Nullable && b.Nullable
	switch {
	case len(a.Enum) == 0:
		a.Enum = b.Enum
	case len(b.Enum) > 0:
		a.Enum = intersectSorted(a.Enum, b.Enum)
	}
	return a
}

func joinTypes(a, b string) string {
	set := map[string]bool{}
	for _, t := range strings.Split(a+"|"+b, "|") {
		set[t] = true
	}
	ts := make([]string, 0, len(set))
	for t := range set {
		ts = append(ts, t)
	}
	sort.Strings(ts)
	return strings.Join(ts, "|")
}

func intersectSorted(a, b []string) []string {
	in := map[string]bool{}
	for _, v := range b {
		in[v] = true
	}
	var out []string
	for _, v := range a {
		if in[v] {
			out = append(out, v)
		}
	}
	return out
}

// withNullable carries a parent's nullability into a branch so the field it records keeps it.
func withNullable(branch map[string]any, nullable bool) map[string]any {
	if !nullable {
		return branch
	}
	c := map[string]any{}
	for k, v := range branch {
		c[k] = v
	}
	c["nullable"] = true
	return c
}

// schemaType returns a schema's type, and whether a type list included null.
func schemaType(s map[string]any) (string, bool) {
	switch t := s["type"].(type) {
	case string:
		return t, false
	case []any:
		var names []string
		null := false
		for _, v := range t {
			if vs, ok := v.(string); ok {
				if vs == "null" {
					null = true
				} else {
					names = append(names, vs)
				}
			}
		}
		sort.Strings(names)
		return strings.Join(names, "|"), null
	}
	if _, ok := s["properties"]; ok {
		return "object", false
	}
	return "any", false
}

func joinField(parent, name string) string {
	if parent == "" {
		return name
	}
	return parent + "." + name
}

// record stores a field; when two branches record the same field, the type keeps the union and the
// field is required only if every branch says so.
func (f *flattener) record(name string, fld specField) {
	f.recordKey(f.key(name), fld)
}

func (f *flattener) recordKey(k string, fld specField) {
	if old, ok := f.out[k]; ok {
		if old.Type != fld.Type {
			set := map[string]bool{}
			for _, t := range strings.Split(old.Type+"|"+fld.Type, "|") {
				set[t] = true
			}
			var ts []string
			for t := range set {
				ts = append(ts, t)
			}
			sort.Strings(ts)
			old.Type = strings.Join(ts, "|")
		}
		old.Required = old.Required && fld.Required
		old.Nullable = old.Nullable || fld.Nullable
		old.Enum = unionSorted(old.Enum, fld.Enum)
		f.out[k] = old
		return
	}
	f.out[k] = fld
}

func unionSorted(a, b []string) []string {
	set := map[string]bool{}
	for _, v := range a {
		set[v] = true
	}
	for _, v := range b {
		set[v] = true
	}
	if len(set) == 0 {
		return nil
	}
	out := make([]string, 0, len(set))
	for v := range set {
		out = append(out, v)
	}
	sort.Strings(out)
	return out
}

// specRow is one change before it is formatted.
type specRow struct {
	kind, path, method, field, detail string
}

func (r specRow) String() string {
	return strings.Join([]string{"spec", r.path, r.method, r.kind, r.field, r.detail}, "\t")
}

// splitKey takes "<path> <METHOD> <dir> <field>" apart.
func splitKey(k string) (path, method, dir, field string) {
	parts := strings.SplitN(k, " ", 4)
	for len(parts) < 4 {
		parts = append(parts, "")
	}
	return parts[0], parts[1], parts[2], parts[3]
}

// diffProjections lists every change from old to cur, most severe kind first.
func diffProjections(old, cur specProjection) []string {
	curOps := map[string]bool{}
	for _, o := range cur.Ops {
		curOps[o] = true
	}
	oldOps := map[string]bool{}
	for _, o := range old.Ops {
		oldOps[o] = true
	}
	var rows []specRow
	removedOps := map[string]bool{}
	for _, o := range old.Ops {
		if !curOps[o] {
			removedOps[o] = true
			path, method, _ := strings.Cut(o, " ")
			rows = append(rows, specRow{"path-removed", path, method, "-", "-"})
		}
	}
	for k, of := range old.Fields {
		path, method, dir, field := splitKey(k)
		if removedOps[path+" "+method] {
			continue
		}
		nf, ok := cur.Fields[k]
		label := dir + ":" + field
		if !ok {
			rows = append(rows, specRow{"removed-field", path, method, label, of.Type})
			continue
		}
		if of.Type != nf.Type {
			rows = append(rows, specRow{"type-changed", path, method, label, of.Type + " -> " + nf.Type})
		}
		if dir == "in" && !of.Required && nf.Required {
			rows = append(rows, specRow{"became-required", path, method, label, "optional -> required"})
		}
		if dir == "out" && of.Nullable != nf.Nullable {
			rows = append(rows, specRow{"nullable-changed", path, method, label, fmt.Sprintf("nullable %t -> %t", of.Nullable, nf.Nullable)})
		}
		for _, v := range minus(of.Enum, nf.Enum) {
			rows = append(rows, specRow{"enum-value-removed", path, method, label, v})
		}
		for _, v := range minus(nf.Enum, of.Enum) {
			rows = append(rows, specRow{"enum-value-added", path, method, label, v})
		}
	}
	for k, nf := range cur.Fields {
		path, method, dir, field := splitKey(k)
		if _, ok := old.Fields[k]; ok || !oldOps[path+" "+method] {
			continue // existing field, or a whole new operation (not a change to a known one)
		}
		if dir == "in" && nf.Required {
			// A new required request field breaks every existing caller (422), so it ranks as a
			// field that became required, not as an addition.
			rows = append(rows, specRow{"became-required", path, method, dir + ":" + field, "absent -> required"})
			continue
		}
		rows = append(rows, specRow{"new-field", path, method, dir + ":" + field, nf.Type})
	}
	rank := map[string]int{}
	for i, k := range specKinds {
		rank[k] = i
	}
	sort.Slice(rows, func(i, j int) bool {
		a, b := rows[i], rows[j]
		switch {
		case rank[a.kind] != rank[b.kind]:
			return rank[a.kind] < rank[b.kind]
		case a.path != b.path:
			return a.path < b.path
		case a.method != b.method:
			return a.method < b.method
		case a.field != b.field:
			return a.field < b.field
		}
		return a.detail < b.detail
	})
	out := make([]string, len(rows))
	for i, r := range rows {
		out[i] = r.String()
	}
	return out
}

// minus returns the values of a that are not in b.
func minus(a, b []string) []string {
	in := map[string]bool{}
	for _, v := range b {
		in[v] = true
	}
	var out []string
	for _, v := range a {
		if !in[v] {
			out = append(out, v)
		}
	}
	return out
}

// runSpec projects the saved spec, diffs it against the stored projection, prints the changes and
// stores the new projection. The first run stores only the baseline.
func runSpec(c config, m *Mapping, stdout io.Writer, stderr io.Writer) int {
	raw, err := os.ReadFile(c.Spec)
	if err != nil {
		_, _ = fmt.Fprintln(stderr, "error: reading spec:", err)
		return 1
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		_, _ = fmt.Fprintln(stderr, "error: parsing spec:", err)
		return 1
	}
	// Fail closed before the diff and the write: a document without paths, or one that projects to
	// nothing, would report every field as removed and overwrite the baseline.
	if paths, ok := doc["paths"].(map[string]any); !ok || len(paths) == 0 {
		_, _ = fmt.Fprintln(stderr, "error: spec has no paths object (is this an OpenAPI document?); baseline left untouched")
		return 1
	}
	cur := projectSpec(doc, m)
	cur.SHA = shortSHA(raw)
	if len(cur.Ops) == 0 {
		_, _ = fmt.Fprintln(stderr, "error: spec has no operations inside the provider's surface; baseline left untouched")
		return 1
	}
	statePath := filepath.Join(c.State, "spec-projection.json")
	prevRaw, rerr := os.ReadFile(statePath) //nolint:gosec // state path from flag
	switch {
	case rerr == nil:
		var prev specProjection
		if err := json.Unmarshal(prevRaw, &prev); err != nil {
			_, _ = fmt.Fprintln(stderr, "error: parsing", statePath+":", err)
			return 1
		}
		baseline := prev.SHA
		if baseline == "" {
			baseline = "-"
		}
		_, _ = fmt.Fprintf(stdout, "specfile\t%s\t%s\t%s\n", filepath.Base(c.Spec), cur.SHA, baseline)
		for _, r := range diffProjections(prev, cur) {
			_, _ = fmt.Fprintln(stdout, r)
		}
	case os.IsNotExist(rerr):
		_, _ = fmt.Fprintf(stdout, "specfile\t%s\t%s\t-\n", filepath.Base(c.Spec), cur.SHA)
		_, _ = fmt.Fprintln(stderr, "no baseline spec projection: recording", len(cur.Ops), "operations")
	default:
		_, _ = fmt.Fprintln(stderr, "error: reading", statePath+":", rerr)
		return 1
	}
	if !c.DryRun {
		b, err := json.MarshalIndent(cur, "", "  ")
		if err != nil {
			_, _ = fmt.Fprintln(stderr, "error: encoding projection:", err)
			return 1
		}
		if err := writeAtomic(statePath, append(b, '\n')); err != nil {
			_, _ = fmt.Fprintln(stderr, "error: writing spec-projection.json:", err)
			return 1
		}
	}
	return 0
}

// shortSHA is the first 12 hex digits of the sha256 of b.
func shortSHA(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])[:12]
}
