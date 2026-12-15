package provider

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework-validators/int64validator"
	"github.com/hashicorp/terraform-plugin-framework-validators/mapvalidator"
	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-framework/types/basetypes"
)

// traffic_policy is a per-version setting sent with each deploy. Terraform holds what the
// configuration says and Read never refreshes it: a change made outside Terraform (the SDK's
// update_traffic_policy) would otherwise show as drift, and removing that drift would roll out a
// whole new version. ImportState alone recovers it from the live version.

const (
	serviceTrafficPolicyEqual  = "EQUAL"
	serviceTrafficPolicyStatic = "STATIC"
)

var serviceTrafficPolicyStaticAttrTypes = map[string]attr.Type{
	"weights": types.MapType{ElemType: types.Int64Type},
}

var serviceTrafficPolicyAttrTypes = map[string]attr.Type{
	"type":   types.StringType,
	"static": types.ObjectType{AttrTypes: serviceTrafficPolicyStaticAttrTypes},
}

type serviceTrafficPolicyModel struct {
	Type   types.String `tfsdk:"type"`
	Static types.Object `tfsdk:"static"`
}

type serviceTrafficPolicyStaticModel struct {
	Weights types.Map `tfsdk:"weights"`
}

func serviceTrafficPolicySchemaAttribute() schema.Attribute {
	return schema.SingleNestedAttribute{
		Optional: true,
		MarkdownDescription: "How one version splits its traffic across the cloud resources it runs on - unlike `canary_percent`, which splits traffic between versions. " +
			"Unset, traffic is split evenly. Terraform shows what you set, and a `ROLLOUT` sends it. " +
			"See [Owning config for imported services](../guides/services.md#owning-config-for-imported-services).",
		Validators: []validator.Object{serviceTrafficPolicyValidator{}},
		Attributes: map[string]schema.Attribute{
			"type": schema.StringAttribute{
				Required:            true,
				MarkdownDescription: "`EQUAL` splits traffic evenly. `STATIC` splits it by `static.weights`.",
				Validators: []validator.String{
					stringvalidator.OneOf(serviceTrafficPolicyEqual, serviceTrafficPolicyStatic),
				},
			},
			"static": schema.SingleNestedAttribute{
				Optional:            true,
				MarkdownDescription: "Required when `type` is `STATIC`, and not allowed otherwise.",
				Attributes: map[string]schema.Attribute{
					"weights": schema.MapAttribute{
						ElementType: types.Int64Type,
						Required:    true,
						MarkdownDescription: "Relative weight, 1 to 100, of each cloud resource, keyed by its name. " +
							"Must include every cloud resource the service runs on, or Anyscale rejects the deploy.",
						Validators: []validator.Map{
							mapvalidator.SizeAtLeast(1),
							mapvalidator.ValueInt64sAre(int64validator.Between(1, 100)),
						},
					},
				},
			},
		},
	}
}

// serviceTrafficPolicyValidator requires static when type is STATIC and rejects it otherwise, the
// rule the backend enforces. A wholly unknown object, or an unknown type or static, is not judged:
// the apply-time value decides.
type serviceTrafficPolicyValidator struct{}

func (serviceTrafficPolicyValidator) Description(context.Context) string {
	return "static is required when type is STATIC, and not allowed otherwise"
}

func (v serviceTrafficPolicyValidator) MarkdownDescription(ctx context.Context) string {
	return v.Description(ctx)
}

func (serviceTrafficPolicyValidator) ValidateObject(ctx context.Context, req validator.ObjectRequest, resp *validator.ObjectResponse) {
	if req.ConfigValue.IsNull() || req.ConfigValue.IsUnknown() {
		return
	}
	var m serviceTrafficPolicyModel
	if diags := req.ConfigValue.As(ctx, &m, basetypes.ObjectAsOptions{}); diags.HasError() {
		resp.Diagnostics.Append(diags...)
		return
	}
	if m.Type.IsNull() || m.Type.IsUnknown() || m.Static.IsUnknown() {
		return
	}
	switch {
	case m.Type.ValueString() == serviceTrafficPolicyStatic && m.Static.IsNull():
		resp.Diagnostics.AddAttributeError(req.Path.AtName("static"), "static Required For A STATIC Traffic Policy",
			"Set static.weights, one weight per cloud resource the service runs on, or use type = \"EQUAL\".")
	case m.Type.ValueString() == serviceTrafficPolicyEqual && !m.Static.IsNull():
		resp.Diagnostics.AddAttributeError(req.Path.AtName("static"), "static Not Allowed For An EQUAL Traffic Policy",
			"Remove static, or set type = \"STATIC\".")
	}
}

// serviceTrafficPolicyWire is the policy as the API takes and returns it: a lowercase type, and
// weights keyed by cloud resource name.
type serviceTrafficPolicyWire struct {
	Type   string                          `json:"type"`
	Static *serviceTrafficPolicyStaticWire `json:"static,omitempty"`
}

type serviceTrafficPolicyStaticWire struct {
	Weights map[string]int64 `json:"weights"`
}

// serviceTrafficPolicyRequest returns the wire policy for the apply body's config, or nil when the
// attribute is unset, so the key is omitted and Anyscale splits traffic evenly.
func serviceTrafficPolicyRequest(ctx context.Context, obj types.Object) (*serviceTrafficPolicyWire, error) {
	if obj.IsNull() || obj.IsUnknown() {
		return nil, nil
	}
	var m serviceTrafficPolicyModel
	if diags := obj.As(ctx, &m, basetypes.ObjectAsOptions{}); diags.HasError() {
		return nil, fmt.Errorf("invalid traffic_policy: %v", diags)
	}
	out := &serviceTrafficPolicyWire{Type: strings.ToLower(m.Type.ValueString())}
	if m.Static.IsNull() || m.Static.IsUnknown() {
		return out, nil
	}
	var s serviceTrafficPolicyStaticModel
	if diags := m.Static.As(ctx, &s, basetypes.ObjectAsOptions{}); diags.HasError() {
		return nil, fmt.Errorf("invalid traffic_policy.static: %v", diags)
	}
	weights := map[string]int64{}
	if diags := s.Weights.ElementsAs(ctx, &weights, false); diags.HasError() {
		return nil, fmt.Errorf("invalid traffic_policy.static.weights: %v", diags)
	}
	out.Static = &serviceTrafficPolicyStaticWire{Weights: weights}
	return out, nil
}

// serviceTrafficPolicyFromVersion converts the API's policy for a version into the attribute value
// for ImportState. It returns a null object, and ok, when the version has none; ok is false for a
// shape this provider does not model (a policy type it does not know), which the caller leaves
// null with a warning.
func serviceTrafficPolicyFromVersion(raw json.RawMessage) (types.Object, bool, error) {
	null := types.ObjectNull(serviceTrafficPolicyAttrTypes)
	trimmed := nonNullRawJSON(raw)
	if trimmed == nil {
		return null, true, nil
	}
	var w serviceTrafficPolicyWire
	if err := json.Unmarshal(trimmed, &w); err != nil {
		return null, false, fmt.Errorf("decode traffic_policy: %w", err)
	}
	typ := strings.ToUpper(w.Type)
	staticObj := types.ObjectNull(serviceTrafficPolicyStaticAttrTypes)
	switch typ {
	case serviceTrafficPolicyEqual:
		if w.Static != nil {
			return null, false, nil
		}
	case serviceTrafficPolicyStatic:
		if w.Static == nil {
			return null, false, nil
		}
		elems := make(map[string]attr.Value, len(w.Static.Weights))
		for k, v := range w.Static.Weights {
			elems[k] = types.Int64Value(v)
		}
		weights, diags := types.MapValue(types.Int64Type, elems)
		if diags.HasError() {
			return null, false, fmt.Errorf("traffic_policy weights: %v", diags)
		}
		var d diag.Diagnostics
		staticObj, d = types.ObjectValue(serviceTrafficPolicyStaticAttrTypes, map[string]attr.Value{"weights": weights})
		if d.HasError() {
			return null, false, fmt.Errorf("traffic_policy static: %v", d)
		}
	default:
		return null, false, nil
	}
	obj, diags := types.ObjectValue(serviceTrafficPolicyAttrTypes, map[string]attr.Value{
		"type":   types.StringValue(typ),
		"static": staticObj,
	})
	if diags.HasError() {
		return null, false, fmt.Errorf("traffic_policy: %v", diags)
	}
	return obj, true, nil
}

// serviceTrafficPolicyChanged reports whether the planned policy differs from state. A wholly
// unknown planned value counts as a change, like build_id and the GCS and tracing settings: it
// resolves at apply time, and a deploy that sends a different policy must also get a new version
// name and be refused under IN_PLACE.
func serviceTrafficPolicyChanged(plan, state *ServiceResourceModel) bool {
	return !plan.TrafficPolicy.Equal(state.TrafficPolicy)
}
