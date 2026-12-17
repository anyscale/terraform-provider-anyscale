package provider

import (
	"context"
	"fmt"
	"reflect"
	"regexp"
	"sort"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/ephemeral"
	"github.com/hashicorp/terraform-plugin-framework/provider"
	"github.com/hashicorp/terraform-plugin-framework/resource"
)

// descriptionBlankLineAllowlist is the set of MarkdownDescriptions that still contain a blank line
// (a "\n\n"). A blank line ends the attribute's list item in the rendered docs, so the one
// attribute renders as several broken lists. The list only shrinks: TestSchemaDescriptionsHaveNoBlankLines
// fails on a new offender and on an entry that no longer has a blank line, so fix a description by
// rewriting it into one paragraph and deleting its entry here.
//
// Keys are "<kind> <type name>.<attribute or block path>". The schema's own top-level description is
// not checked: it renders as page prose, where paragraphs are fine.
var descriptionBlankLineAllowlist = map[string]bool{}

// descriptionWordLimit is the length above which a description is reported (not failed): past it,
// the text usually documents a shared model that belongs in a guide, not one attribute.
const descriptionWordLimit = 60

// schemaDescription is one MarkdownDescription found while walking a schema.
type schemaDescription struct {
	path string
	text string
}

// walkSchemaDescriptions returns every non-empty MarkdownDescription in a schema value of any of
// the three framework schema packages (resource, data source, ephemeral), including nested
// attributes and blocks. It walks by reflection because the three packages define distinct but
// structurally identical types, and nested objects sit behind internal interfaces.
func walkSchemaDescriptions(root string, schema any) []schemaDescription {
	var out []schemaDescription
	var walk func(v reflect.Value, path string)
	// topLevel keeps the schema's own description out of the blank-line rule (see below) but in the
	// length report, so it is marked by its bare path.
	walk = func(v reflect.Value, path string) {
		for v.Kind() == reflect.Pointer || v.Kind() == reflect.Interface {
			if v.IsNil() {
				return
			}
			v = v.Elem()
		}
		if v.Kind() != reflect.Struct {
			return
		}
		// tfplugindocs publishes MarkdownDescription and falls back to Description when it is empty
		// (the timeouts blocks and some provider arguments set only Description).
		text := ""
		for _, field := range []string{"MarkdownDescription", "Description"} {
			if f := v.FieldByName(field); f.IsValid() && f.Kind() == reflect.String && f.String() != "" {
				text = f.String()
				break
			}
		}
		if text != "" {
			out = append(out, schemaDescription{path: path, text: text})
		}
		for _, group := range []string{"Attributes", "Blocks"} {
			f := v.FieldByName(group)
			if !f.IsValid() || f.Kind() != reflect.Map {
				continue
			}
			for _, key := range f.MapKeys() {
				walk(f.MapIndex(key), path+"."+key.String())
			}
		}
		if f := v.FieldByName("NestedObject"); f.IsValid() {
			walk(f, path)
		}
	}
	walk(reflect.ValueOf(schema), root)
	sort.Slice(out, func(i, j int) bool { return out[i].path < out[j].path })
	return out
}

// providerSchemaDescriptions collects the descriptions of every resource, data source and
// ephemeral resource the provider registers.
func providerSchemaDescriptions(t *testing.T) []schemaDescription {
	t.Helper()
	ctx := context.Background()
	p := NewFramework("test")()
	var out []schemaDescription

	for _, newResource := range p.Resources(ctx) {
		r := newResource()
		md := &resource.MetadataResponse{}
		r.Metadata(ctx, resource.MetadataRequest{ProviderTypeName: "anyscale"}, md)
		out = append(out, walkSchemaDescriptions("resource "+md.TypeName, schemaOf(t, r))...)
	}
	for _, newDataSource := range p.DataSources(ctx) {
		d := newDataSource()
		md := &datasource.MetadataResponse{}
		d.Metadata(ctx, datasource.MetadataRequest{ProviderTypeName: "anyscale"}, md)
		out = append(out, walkSchemaDescriptions("data source "+md.TypeName, datasourceSchemaOf(t, d))...)
	}
	// The provider's own arguments render as list items on the index page too.
	ps := &provider.SchemaResponse{}
	p.Schema(ctx, provider.SchemaRequest{}, ps)
	if ps.Diagnostics.HasError() {
		t.Fatalf("provider Schema() returned diagnostics: %s", ps.Diagnostics)
	}
	out = append(out, walkSchemaDescriptions("provider anyscale", ps.Schema)...)

	pe, ok := p.(provider.ProviderWithEphemeralResources)
	if !ok {
		t.Fatal("the provider does not implement ProviderWithEphemeralResources")
	}
	for _, newEphemeral := range pe.EphemeralResources(ctx) {
		e := newEphemeral()
		md := &ephemeral.MetadataResponse{}
		e.Metadata(ctx, ephemeral.MetadataRequest{ProviderTypeName: "anyscale"}, md)
		out = append(out, walkSchemaDescriptions("ephemeral "+md.TypeName, ephemeralSchemaOf(t, e))...)
	}
	if len(out) == 0 {
		t.Fatal("found no schema descriptions: the walker is broken")
	}
	return out
}

// blankLine matches a blank line as CommonMark sees it: a line with nothing on it, or only spaces,
// tabs or a carriage return (CRLF text). Any of these ends the attribute's list item.
var blankLine = regexp.MustCompile(`\n[ \t]*\r?\n`)

// blankLineOffenders returns the paths of descriptions that contain a blank line.
func blankLineOffenders(descs []schemaDescription) map[string]bool {
	offenders := map[string]bool{}
	for _, d := range descs {
		// The schema's own description (a path without a dot after the type name) renders as page
		// prose, where paragraphs are fine; only attribute and block descriptions sit in a list item.
		if blankLine.MatchString(d.text) && strings.Count(d.path, ".") > 0 {
			offenders[d.path] = true
		}
	}
	return offenders
}

// TestSchemaDescriptionsHaveNoBlankLines: a blank line (\n\n) inside a MarkdownDescription ends the
// attribute's list item in the rendered page, so one attribute renders as several broken lists.
// Existing offenders are listed in descriptionBlankLineAllowlist and may only be removed from it.
func TestSchemaDescriptionsHaveNoBlankLines(t *testing.T) {
	offenders := blankLineOffenders(providerSchemaDescriptions(t))
	checkBlankLineRatchet(t, offenders, descriptionBlankLineAllowlist)
}

func checkBlankLineRatchet(t testing.TB, offenders, allowlist map[string]bool) {
	t.Helper()
	var added, stale []string
	for path := range offenders {
		if !allowlist[path] {
			added = append(added, path)
		}
	}
	for path := range allowlist {
		if !offenders[path] {
			stale = append(stale, path)
		}
	}
	sort.Strings(added)
	sort.Strings(stale)
	for _, p := range added {
		t.Errorf("%s: MarkdownDescription contains a blank line, which ends the attribute's list item and renders broken lists. Rewrite it as one paragraph (move shared explanation to a guide)", p)
	}
	for _, p := range stale {
		t.Errorf("%s: listed in descriptionBlankLineAllowlist but its description has no blank line any more. Delete the entry", p)
	}
}

// topLevelLinkAllowlist is the set of schema top-level MarkdownDescriptions that still contain a
// markdown link. tfplugindocs copies the top-level description into the page frontmatter, which
// flattens a link to "Label path". Bare URLs are fine: the generator keeps them. The list only
// shrinks: TestSchemaTopLevelDescriptionsHaveNoLinks fails on a new offender and on an entry that no
// longer has a link, so clean a description by deleting its entry here.
//
// Keys are "<kind> <type name>", as providerSchemaDescriptions builds them.
var topLevelLinkAllowlist = map[string]bool{
	"data source anyscale_cloud_iam_mapping":        true,
	"data source anyscale_compute_config":           true,
	"data source anyscale_iam_organization_user":    true,
	"data source anyscale_iam_organization_users":   true,
	"data source anyscale_iam_role":                 true,
	"data source anyscale_iam_role_binding":         true,
	"data source anyscale_iam_user_group":           true,
	"data source anyscale_iam_user_groups":          true,
	"data source anyscale_scheduler_config":         true,
	"resource anyscale_cloud":                       true,
	"resource anyscale_cloud_access":                true,
	"resource anyscale_cloud_iam_mapping":           true,
	"resource anyscale_cloud_resource":              true,
	"resource anyscale_compute_config":              true,
	"resource anyscale_iam_organization_invitation": true,
	"resource anyscale_iam_organization_user":       true,
	"resource anyscale_iam_role_binding":            true,
	"resource anyscale_iam_role_grant":              true,
	"resource anyscale_iam_user_group":              true,
	"resource anyscale_iam_user_group_members":      true,
	"resource anyscale_organization_default_cloud":  true,
	"resource anyscale_organization_user_role":      true,
	"resource anyscale_runtime_env_package":         true,
	"resource anyscale_scheduler_config":            true,
	"resource anyscale_service":                     true,
}

// inlineLink matches "[label](target)"; referenceLink matches "[label][ref]" and "[label][]".
var (
	inlineLink    = regexp.MustCompile(`\[[^\]]+\]\([^)\s]+\)`)
	referenceLink = regexp.MustCompile(`\[[^\]]+\]\[[^\]]*\]`)
)

// hasMarkdownLink reports whether text contains an inline or reference link. A bare URL is not a
// link here: it survives the frontmatter unchanged.
func hasMarkdownLink(text string) bool {
	return inlineLink.MatchString(text) || referenceLink.MatchString(text)
}

// topLevelLinkOffenders returns the "<kind> <type>" keys of schema top-level descriptions that
// contain a markdown link. Attribute descriptions are skipped: they never reach the frontmatter. The
// provider's own schema is skipped too: the index page comes from templates/index.md.tmpl.
func topLevelLinkOffenders(descs []schemaDescription) map[string]bool {
	offenders := map[string]bool{}
	for _, d := range descs {
		if strings.Contains(d.path, ".") {
			continue
		}
		if strings.HasPrefix(d.path, "provider ") {
			continue
		}
		if hasMarkdownLink(d.text) {
			offenders[d.path] = true
		}
	}
	return offenders
}

// TestSchemaTopLevelDescriptionsHaveNoLinks: a markdown link in a schema's top-level description is
// flattened in the page frontmatter, so the reader sees "Label path" instead of a link. Existing
// offenders are listed in topLevelLinkAllowlist and may only be removed from it.
func TestSchemaTopLevelDescriptionsHaveNoLinks(t *testing.T) {
	checkTopLevelLinkRatchet(t, topLevelLinkOffenders(providerSchemaDescriptions(t)), topLevelLinkAllowlist)
}

func checkTopLevelLinkRatchet(t testing.TB, offenders, allowlist map[string]bool) {
	t.Helper()
	var added, stale []string
	for path := range offenders {
		if !allowlist[path] {
			added = append(added, path)
		}
	}
	for path := range allowlist {
		if !offenders[path] {
			stale = append(stale, path)
		}
	}
	sort.Strings(added)
	sort.Strings(stale)
	for _, p := range added {
		t.Errorf("%s: top-level MarkdownDescription has a markdown link, which the page frontmatter flattens to \"Label path\". Move the link to an attribute description or a guide, and name the target in plain text.", p)
	}
	for _, p := range stale {
		t.Errorf("%s: listed in topLevelLinkAllowlist but has no link; delete the entry", p)
	}
}

func TestTopLevelLinkRatchetLogic(t *testing.T) {
	texts := []struct {
		name string
		text string
		want bool
	}{
		{"inline link", "[see the guide](https://example.com/a)", true},
		{"reference link", "[see the guide][g]", true},
		{"collapsed reference", "[g][]", true},
		{"bare URL is allowed", "see https://example.com/a for details", false},
		{"plain text", "plain text", false},
		{"link text without a target", "[not a link]", false},
	}
	for _, c := range texts {
		if got := hasMarkdownLink(c.text); got != c.want {
			t.Errorf("%s: hasMarkdownLink(%q) = %t, want %t", c.name, c.text, got, c.want)
		}
	}

	descs := []schemaDescription{
		{path: "resource a", text: "[link](https://example.com)"},
		{path: "resource a.attr", text: "[link](https://example.com)"},
		{path: "provider anyscale", text: "[link](https://example.com)"},
		{path: "data source b", text: "no link here"},
	}
	offenders := topLevelLinkOffenders(descs)
	if len(offenders) != 1 || !offenders["resource a"] {
		t.Fatalf("offenders = %v, want only the schema's top-level resource description", offenders)
	}

	cases := map[string]struct {
		allow    map[string]bool
		wantErrs int
		wantText string
	}{
		"allowlisted offender passes": {allow: map[string]bool{"resource a": true}},
		"new offender fails":          {allow: map[string]bool{}, wantErrs: 1, wantText: "resource a: top-level MarkdownDescription has a markdown link"},
		"stale allowlist entry fails": {allow: map[string]bool{"resource a": true, "data source b": true}, wantErrs: 1, wantText: "data source b: listed in topLevelLinkAllowlist"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			rec := &recordingTB{TB: t}
			checkTopLevelLinkRatchet(rec, offenders, c.allow)
			if len(rec.errs) != c.wantErrs {
				t.Fatalf("got %d errors %v, want %d", len(rec.errs), rec.errs, c.wantErrs)
			}
			if c.wantText != "" && !strings.Contains(strings.Join(rec.errs, "\n"), c.wantText) {
				t.Fatalf("errors %v do not contain %q", rec.errs, c.wantText)
			}
		})
	}
}

// TestSchemaDescriptionsLongReport logs every description over descriptionWordLimit words, longest
// first within sorted paths. It never fails: it is the worklist for moving shared explanation into
// the guides.
func TestSchemaDescriptionsLongReport(t *testing.T) {
	type longOne struct {
		path  string
		words int
	}
	var long []longOne
	for _, d := range providerSchemaDescriptions(t) {
		if n := len(strings.Fields(d.text)); n > descriptionWordLimit {
			long = append(long, longOne{d.path, n})
		}
	}
	sort.Slice(long, func(i, j int) bool { return long[i].path < long[j].path })
	top := 0
	for _, l := range long {
		if !strings.Contains(l.path, ".") {
			top++
		}
	}
	t.Logf("%d descriptions are over %d words (%d schema-level, %d attribute or block):", len(long), descriptionWordLimit, top, len(long)-top)
	for _, l := range long {
		t.Logf("%4d  %s", l.words, l.path)
	}
}

// recordingTB captures what checkBlankLineRatchet reports without failing the real test.
type recordingTB struct {
	testing.TB
	errs []string
}

func (r *recordingTB) Helper() {}
func (r *recordingTB) Errorf(format string, args ...any) {
	r.errs = append(r.errs, fmt.Sprintf(format, args...))
}

func TestBlankLineRatchetLogic(t *testing.T) {
	descs := []schemaDescription{
		{path: "resource a.x", text: "one\n\ntwo"},
		{path: "resource a.y", text: "fine"},
		{path: "resource a", text: "top level\n\nparagraphs are fine"},
	}
	offenders := blankLineOffenders(descs)
	if len(offenders) != 1 || !offenders["resource a.x"] {
		t.Fatalf("offenders = %v, want only the attribute description (the schema's own description is exempt)", offenders)
	}

	blank := map[string]string{
		"empty line":                    "a\n\nb",
		"spaces only":                   "a\n   \nb",
		"tab only":                      "a\n\t\nb",
		"CRLF":                          "a\r\n\r\nb",
		"CRLF with spaces":              "a\r\n  \r\nb",
		"single newline is not blank":   "a\nb",
		"trailing newline is not blank": "a\n",
		"CRLF line break is not blank":  "a\r\nb",
	}
	for name, text := range blank {
		want := !strings.Contains(name, "not blank")
		if got := blankLine.MatchString(text); got != want {
			t.Errorf("%s: blankLine.MatchString(%q) = %t, want %t", name, text, got, want)
		}
	}

	cases := map[string]struct {
		allow    map[string]bool
		wantErrs int
		wantText string
	}{
		"allowlisted offender passes": {allow: map[string]bool{"resource a.x": true}},
		"new offender fails":          {allow: map[string]bool{}, wantErrs: 1, wantText: "resource a.x: MarkdownDescription contains a blank line"},
		"stale allowlist entry fails": {allow: map[string]bool{"resource a.x": true, "resource a.y": true}, wantErrs: 1, wantText: "resource a.y: listed in descriptionBlankLineAllowlist"},
		"new and stale both fail":     {allow: map[string]bool{"resource gone.z": true}, wantErrs: 2},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			rec := &recordingTB{TB: t}
			checkBlankLineRatchet(rec, offenders, c.allow)
			if len(rec.errs) != c.wantErrs {
				t.Fatalf("got %d errors %v, want %d", len(rec.errs), rec.errs, c.wantErrs)
			}
			if c.wantText != "" && !strings.Contains(strings.Join(rec.errs, "\n"), c.wantText) {
				t.Fatalf("errors %v do not contain %q", rec.errs, c.wantText)
			}
		})
	}
}

// TestSchemaDescriptionWalkerCoverage checks the walker reaches what the docs publish: the
// provider's own arguments, and the Description fallback for fields with no MarkdownDescription.
func TestSchemaDescriptionWalkerCoverage(t *testing.T) {
	type field struct {
		Description         string
		MarkdownDescription string
	}
	type schemaLike struct {
		Attributes map[string]field
	}
	got := walkSchemaDescriptions("x", schemaLike{Attributes: map[string]field{
		"plain":    {Description: "plain only"},
		"markdown": {Description: "ignored", MarkdownDescription: "markdown wins"},
		"empty":    {},
	}})
	want := map[string]string{"x.plain": "plain only", "x.markdown": "markdown wins"}
	if len(got) != len(want) {
		t.Fatalf("got %v, want paths %v", got, want)
	}
	for _, d := range got {
		if want[d.path] != d.text {
			t.Errorf("%s = %q, want %q", d.path, d.text, want[d.path])
		}
	}

	paths := map[string]bool{}
	for _, d := range providerSchemaDescriptions(t) {
		paths[d.path] = true
	}
	// One known path per walked family, so skipping any of them fails here.
	for _, p := range []string{
		"provider anyscale.api_url",                         // provider schema
		"resource anyscale_cloud.object_storage.region",     // attribute inside a block
		"data source anyscale_clouds.cloud_provider",        // data source
		"data source anyscale_clouds.clouds.is_default",     // nested attribute
		"ephemeral anyscale_service_credentials.auth_token", // ephemeral resource
	} {
		if !paths[p] {
			t.Errorf("the walk does not reach %s", p)
		}
	}
}
