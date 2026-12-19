package provider

import (
	"context"
	"fmt"
	"regexp"
	"sort"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-framework/types/basetypes"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
)

// AcceleratorLabelType is the element type of a node's required_labels map.
//
// When the backend's enable-declarative-accelerator-sets flag is on, it stores an accelerator set
// such as `in(L4, A10G)` in its canonical form `in(A10G,L4)` (names sorted, joined by a comma, no
// spaces) and returns that on read. The value is the same set, so the framework keeps the
// configured spelling instead of reporting a diff or an inconsistent result after apply. Any other
// label value compares as an exact string. Comparing every value element-wise is safe because
// the key allow-list admits only ray.io/accelerator-type and ray.io/tpu-topology, and a value
// that is not a valid `in(...)` set always compares exactly; widen the allow-list only with a
// per-key comparison (TestRequiredLabelsTPUTopologyComparedExactly is the tripwire).
type AcceleratorLabelType struct {
	basetypes.StringType
}

var _ basetypes.StringTypable = AcceleratorLabelType{}

func (t AcceleratorLabelType) Equal(o attr.Type) bool {
	other, ok := o.(AcceleratorLabelType)
	return ok && t.StringType.Equal(other.StringType)
}

func (t AcceleratorLabelType) String() string { return "AcceleratorLabelType" }

func (t AcceleratorLabelType) ValueFromString(_ context.Context, in basetypes.StringValue) (basetypes.StringValuable, diag.Diagnostics) {
	return AcceleratorLabelValue{StringValue: in}, nil
}

func (t AcceleratorLabelType) ValueFromTerraform(ctx context.Context, in tftypes.Value) (attr.Value, error) {
	attrValue, err := t.StringType.ValueFromTerraform(ctx, in)
	if err != nil {
		return nil, err
	}
	stringValue, ok := attrValue.(basetypes.StringValue)
	if !ok {
		return nil, fmt.Errorf("unexpected value type %T for AcceleratorLabelType", attrValue)
	}
	return AcceleratorLabelValue{StringValue: stringValue}, nil
}

func (t AcceleratorLabelType) ValueType(_ context.Context) attr.Value {
	return AcceleratorLabelValue{}
}

// AcceleratorLabelValue is AcceleratorLabelType's value type.
type AcceleratorLabelValue struct {
	basetypes.StringValue
}

var (
	_ basetypes.StringValuable                   = AcceleratorLabelValue{}
	_ basetypes.StringValuableWithSemanticEquals = AcceleratorLabelValue{}
)

func NewAcceleratorLabelValue(value string) AcceleratorLabelValue {
	return AcceleratorLabelValue{StringValue: basetypes.NewStringValue(value)}
}

func (v AcceleratorLabelValue) Type(_ context.Context) attr.Type { return AcceleratorLabelType{} }

func (v AcceleratorLabelValue) Equal(o attr.Value) bool {
	other, ok := o.(AcceleratorLabelValue)
	return ok && v.StringValue.Equal(other.StringValue)
}

func (v AcceleratorLabelValue) StringSemanticEquals(_ context.Context, newValuable basetypes.StringValuable) (bool, diag.Diagnostics) {
	var diags diag.Diagnostics
	newValue, ok := newValuable.(AcceleratorLabelValue)
	if !ok {
		diags.AddError("Semantic Equality Check Error",
			fmt.Sprintf("Unexpected value type %T while checking accelerator label equality. Please report this to the provider developers.", newValuable))
		return false, diags
	}
	return sameAcceleratorLabel(v.ValueString(), newValue.ValueString()), diags
}

// acceleratorNamePattern is one accelerator model name as the backend accepts it: 1 to 63
// characters that start and end with a letter or digit.
var acceleratorNamePattern = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9_.-]{0,61}[A-Za-z0-9])?$`)

// maxAcceleratorSetNames is the most models one accelerator set may name.
const maxAcceleratorSetNames = 4

// canonicalAcceleratorSet returns the backend's stored form of an accelerator set, and whether
// value is a set the backend accepts. It mirrors the backend's selector grammar: `in(` then two
// to four distinct names, none starting with TPU in any case, separated by a comma and at most
// one space, then `)`. A single name `in(X)` stores X. Anything else - two spaces after a comma,
// an empty name, text after `)`, a negation, a duplicate - is not valid, so the caller compares
// it as written and the API sees and answers it.
func canonicalAcceleratorSet(value string) (string, bool) {
	if !strings.HasPrefix(value, "in(") || !strings.HasSuffix(value, ")") {
		return "", false
	}
	body := strings.TrimSuffix(strings.TrimPrefix(value, "in("), ")")
	if strings.Contains(body, ")") {
		return "", false
	}
	parts := strings.Split(body, ",")
	names := make([]string, 0, len(parts))
	for i, part := range parts {
		if i > 0 {
			part = strings.TrimPrefix(part, " ")
		}
		if !acceleratorNamePattern.MatchString(part) {
			return "", false
		}
		names = append(names, part)
	}
	if len(names) == 1 {
		return names[0], true
	}
	sort.Strings(names)
	for i := 1; i < len(names); i++ {
		if names[i] == names[i-1] {
			return "", false
		}
	}
	if len(names) > maxAcceleratorSetNames {
		return "", false
	}
	for _, n := range names {
		if strings.HasPrefix(strings.ToUpper(n), "TPU") {
			return "", false
		}
	}
	return "in(" + strings.Join(names, ",") + ")", true
}

// canonicalAcceleratorSelector is the stored form of a ray.io/accelerator-type value the backend
// accepts: a set as canonicalAcceleratorSet returns it, or a single bare model name as written.
// The backend stores `in(X)` as X, so the two are the same selector. ok is false for anything
// the backend refuses.
func canonicalAcceleratorSelector(value string) (string, bool) {
	if strings.HasPrefix(value, "in(") {
		return canonicalAcceleratorSet(value)
	}
	if acceleratorNamePattern.MatchString(value) {
		return value, true
	}
	return "", false
}

// sameAcceleratorLabel reports whether two label values are equal as written, or are both
// selectors the backend accepts with the same stored form.
func sameAcceleratorLabel(a, b string) bool {
	if a == b {
		return true
	}
	ca, aok := canonicalAcceleratorSelector(a)
	cb, bok := canonicalAcceleratorSelector(b)
	return aok && bok && ca == cb
}

// labelElementString reads a label map element whichever string type it carries.
func labelElementString(v attr.Value) (basetypes.StringValue, bool) {
	sv, ok := v.(basetypes.StringValuable)
	if !ok {
		return basetypes.StringValue{}, false
	}
	str, diags := sv.ToStringValue(context.Background())
	return str, !diags.HasError()
}

// requiredLabelsMapType is the type of a node's required_labels map.
func requiredLabelsMapType() types.MapType {
	return types.MapType{ElemType: AcceleratorLabelType{}}
}

// keepEquivalentAcceleratorLabels is a plan modifier for required_labels. When the configured
// map names the same keys as prior state and every value is equal, or is an accelerator set equal
// to the stored one (`in(L4, A10G)` against `in(A10G,L4)`), it plans the prior state's map. That
// keeps a re-spelled set, and a cold import into a config that spells the set differently, from
// planning an update that changes nothing.
type keepEquivalentAcceleratorLabels struct{}

var _ planmodifier.Map = keepEquivalentAcceleratorLabels{}

func (keepEquivalentAcceleratorLabels) Description(context.Context) string {
	return "Keeps the stored required_labels when the configured accelerator set is the same set."
}

func (m keepEquivalentAcceleratorLabels) MarkdownDescription(ctx context.Context) string {
	return m.Description(ctx)
}

func (keepEquivalentAcceleratorLabels) PlanModifyMap(_ context.Context, req planmodifier.MapRequest, resp *planmodifier.MapResponse) {
	cfg, state := req.ConfigValue, req.StateValue
	if cfg.IsNull() || cfg.IsUnknown() || state.IsNull() || state.IsUnknown() {
		return
	}
	cfgElems, stateElems := cfg.Elements(), state.Elements()
	if len(cfgElems) != len(stateElems) {
		return
	}
	for k, cv := range cfgElems {
		sv, ok := stateElems[k]
		if !ok {
			return
		}
		cs, cok := labelElementString(cv)
		ss, sok := labelElementString(sv)
		if !cok || !sok || cs.IsUnknown() || cs.IsNull() || ss.IsNull() || ss.IsUnknown() {
			return
		}
		if !sameAcceleratorLabel(cs.ValueString(), ss.ValueString()) {
			return
		}
	}
	resp.PlanValue = state
}

// ModifyPlan restores the prior state as the plan when the only difference between them is an
// accelerator set spelled differently from the stored one. The framework marks every computed
// attribute unknown as soon as the plan differs from state, before keepEquivalentAcceleratorLabels
// has put the stored labels back, so without this the plan would still show an in-place update
// that changes nothing. Computed attributes the configuration does not set are compared by
// their prior value; any other difference, including a removed optional value, leaves the plan
// as it is.
func (r *ComputeConfigResource) ModifyPlan(ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse) {
	if req.State.Raw.IsNull() || req.Plan.Raw.IsNull() || req.Plan.Raw.Equal(req.State.Raw) {
		return
	}
	// Act only when some node's required_labels is a respelling of the stored set, or an
	// additional_resources entry's flags/advanced_instance_config is the same JSON spelled
	// differently; any other plan keeps its unknown computed attributes.
	if !respelledRequiredLabels(ctx, req.Config, req.State) && !additionalEntryJSONRespelled(ctx, req.Config, req.State) {
		return
	}
	var planAttrs, state, cfg map[string]tftypes.Value
	if err := req.Plan.Raw.As(&planAttrs); err != nil {
		return
	}
	// As returns the value's own map, so edit a copy.
	plan := make(map[string]tftypes.Value, len(planAttrs))
	for k, v := range planAttrs {
		plan[k] = v
	}
	if err := req.State.Raw.As(&state); err != nil {
		return
	}
	if err := req.Config.Raw.As(&cfg); err != nil {
		return
	}
	for name, a := range req.Plan.Schema.GetAttributes() {
		// An Optional attribute the configuration now leaves out is a real change unless the
		// framework only marked it unknown, so only that case is restored.
		if a.IsComputed() && cfg[name].IsNull() && (!a.IsOptional() || !plan[name].IsKnown()) {
			plan[name] = state[name]
		}
	}
	if !tftypes.NewValue(req.Plan.Raw.Type(), plan).Equal(req.State.Raw) {
		return
	}
	resp.Plan.Raw = req.State.Raw
}

// respelledRequiredLabels reports whether at least one node's required_labels differs between
// config and state only by an equivalent accelerator set spelling. It walks head_node,
// worker_nodes and the same nodes of every additional_resources entry.
func respelledRequiredLabels(ctx context.Context, cfg tfsdk.Config, state tfsdk.State) bool {
	nodePairs := func(root path.Path) [][2]types.Object {
		var pairs [][2]types.Object
		var c, s types.Object
		if cfg.GetAttribute(ctx, root.AtName("head_node"), &c).HasError() || state.GetAttribute(ctx, root.AtName("head_node"), &s).HasError() {
			return nil
		}
		pairs = append(pairs, [2]types.Object{c, s})
		var cw, sw types.List
		if cfg.GetAttribute(ctx, root.AtName("worker_nodes"), &cw).HasError() || state.GetAttribute(ctx, root.AtName("worker_nodes"), &sw).HasError() {
			return pairs
		}
		for i := 0; i < len(cw.Elements()) && i < len(sw.Elements()); i++ {
			co, cok := cw.Elements()[i].(types.Object)
			so, sok := sw.Elements()[i].(types.Object)
			if cok && sok {
				pairs = append(pairs, [2]types.Object{co, so})
			}
		}
		return pairs
	}
	pairs := nodePairs(path.Empty())
	var cAdd, sAdd types.List
	if !cfg.GetAttribute(ctx, path.Root("additional_resources"), &cAdd).HasError() && !state.GetAttribute(ctx, path.Root("additional_resources"), &sAdd).HasError() {
		for i := 0; i < len(cAdd.Elements()) && i < len(sAdd.Elements()); i++ {
			pairs = append(pairs, nodePairs(path.Root("additional_resources").AtListIndex(i))...)
		}
	}
	for _, p := range pairs {
		if labelsRespelled(p[0], p[1]) {
			return true
		}
	}
	return false
}

// labelsRespelled reports whether two nodes' required_labels are not identical but are
// equivalent under sameAcceleratorLabel.
func labelsRespelled(cfgNode, stateNode types.Object) bool {
	if cfgNode.IsNull() || cfgNode.IsUnknown() || stateNode.IsNull() || stateNode.IsUnknown() {
		return false
	}
	cm, cok := cfgNode.Attributes()["required_labels"].(types.Map)
	sm, sok := stateNode.Attributes()["required_labels"].(types.Map)
	if !cok || !sok || cm.IsNull() || cm.IsUnknown() || sm.IsNull() || sm.IsUnknown() || len(cm.Elements()) != len(sm.Elements()) {
		return false
	}
	differs := false
	for k, cv := range cm.Elements() {
		sv, ok := sm.Elements()[k]
		if !ok {
			return false
		}
		cs, c2 := labelElementString(cv)
		ss, s2 := labelElementString(sv)
		if !c2 || !s2 || cs.IsNull() || ss.IsNull() || cs.IsUnknown() || ss.IsUnknown() {
			return false
		}
		if cs.ValueString() == ss.ValueString() {
			continue
		}
		if !sameAcceleratorLabel(cs.ValueString(), ss.ValueString()) {
			return false
		}
		differs = true
	}
	return differs
}
