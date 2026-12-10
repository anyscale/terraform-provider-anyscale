package provider

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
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
// label value compares as an exact string.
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
	return canonicalAcceleratorSet(v.ValueString()) == canonicalAcceleratorSet(newValue.ValueString()), diags
}

// canonicalAcceleratorSet returns the backend's stored form of an accelerator set value:
// `in(` then the names sorted and joined by a comma with no spaces, then `)`, with whitespace
// around each name ignored. A single-name set `in(X)` is X. Any other value, including a set
// with an empty name, is returned unchanged, so it only equals itself.
func canonicalAcceleratorSet(value string) string {
	if !strings.HasPrefix(value, "in(") || !strings.HasSuffix(value, ")") {
		return value
	}
	names := strings.Split(strings.TrimSuffix(strings.TrimPrefix(value, "in("), ")"), ",")
	for i, n := range names {
		names[i] = strings.TrimSpace(n)
		if names[i] == "" {
			return value
		}
	}
	if len(names) == 1 {
		return names[0]
	}
	sort.Strings(names)
	return "in(" + strings.Join(names, ",") + ")"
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
		if canonicalAcceleratorSet(cs.ValueString()) != canonicalAcceleratorSet(ss.ValueString()) {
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
