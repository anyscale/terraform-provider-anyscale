package provider

import (
	"context"

	"github.com/hashicorp/terraform-plugin-framework-jsontypes/jsontypes"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

// normalizedJSONSemanticEqualPlanModifier keeps a semantically equal JSON
// string from planning a diff. The framework runs jsontypes.Normalized
// semantic equality on Create, Update and Read, but not while planning, so a
// reformatted config (whitespace or key order) or a formatted config against
// compact imported state would otherwise look like a change. When the planned
// and prior state values are JSON-equal, the prior state value is kept.
type normalizedJSONSemanticEqualPlanModifier struct{}

func (m normalizedJSONSemanticEqualPlanModifier) Description(_ context.Context) string {
	return "keeps the prior state value when the planned value is semantically equal JSON"
}

func (m normalizedJSONSemanticEqualPlanModifier) MarkdownDescription(ctx context.Context) string {
	return m.Description(ctx)
}

func (m normalizedJSONSemanticEqualPlanModifier) PlanModifyString(ctx context.Context, req planmodifier.StringRequest, resp *planmodifier.StringResponse) {
	if req.StateValue.IsNull() || req.StateValue.IsUnknown() || req.PlanValue.IsNull() || req.PlanValue.IsUnknown() {
		return
	}
	state := jsontypes.NewNormalizedValue(req.StateValue.ValueString())
	plan := jsontypes.NewNormalizedValue(req.PlanValue.ValueString())
	equal, diags := plan.StringSemanticEquals(ctx, state)
	resp.Diagnostics.Append(diags...)
	if diags.HasError() || !equal {
		return
	}
	resp.PlanValue = req.StateValue
}

// additionalEntryJSONRespelled reports whether an additional_resources entry's
// flags or advanced_instance_config differs between config and state only by
// JSON formatting (semantically equal). ModifyPlan uses it, like
// respelledRequiredLabels, to decide whether computed attributes the framework
// marked unknown should go back to their prior values.
func additionalEntryJSONRespelled(ctx context.Context, cfg tfsdk.Config, state tfsdk.State) bool {
	var cAdd, sAdd types.List
	if cfg.GetAttribute(ctx, path.Root("additional_resources"), &cAdd).HasError() ||
		state.GetAttribute(ctx, path.Root("additional_resources"), &sAdd).HasError() {
		return false
	}
	ce, se := cAdd.Elements(), sAdd.Elements()
	for i := 0; i < len(ce) && i < len(se); i++ {
		co, cok := ce[i].(types.Object)
		so, sok := se[i].(types.Object)
		if !cok || !sok || co.IsNull() || so.IsNull() || co.IsUnknown() || so.IsUnknown() {
			continue
		}
		for _, name := range []string{"flags", "advanced_instance_config"} {
			cv, cok := co.Attributes()[name].(jsontypes.Normalized)
			sv, sok := so.Attributes()[name].(jsontypes.Normalized)
			if !cok || !sok || cv.IsNull() || sv.IsNull() || cv.IsUnknown() || sv.IsUnknown() {
				continue
			}
			if cv.ValueString() == sv.ValueString() {
				continue
			}
			if eq, diags := cv.StringSemanticEquals(ctx, sv); !diags.HasError() && eq {
				return true
			}
		}
	}
	return false
}
