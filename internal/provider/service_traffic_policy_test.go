package provider

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

func trafficPolicyObject(t *testing.T, typ attr.Value, static attr.Value) types.Object {
	t.Helper()
	obj, diags := types.ObjectValue(serviceTrafficPolicyAttrTypes, map[string]attr.Value{"type": typ, "static": static})
	if diags.HasError() {
		t.Fatal(diags)
	}
	return obj
}

func trafficPolicyStatic(t *testing.T, weights map[string]int64) types.Object {
	t.Helper()
	elems := map[string]attr.Value{}
	for k, v := range weights {
		elems[k] = types.Int64Value(v)
	}
	m, diags := types.MapValue(types.Int64Type, elems)
	if diags.HasError() {
		t.Fatal(diags)
	}
	obj, diags := types.ObjectValue(serviceTrafficPolicyStaticAttrTypes, map[string]attr.Value{"weights": m})
	if diags.HasError() {
		t.Fatal(diags)
	}
	return obj
}

// An unknown group, type or static is decided at apply time, so the validator must not judge it.
func TestServiceTrafficPolicyValidator_SkipsUnknownAndNull(t *testing.T) {
	nullStatic := types.ObjectNull(serviceTrafficPolicyStaticAttrTypes)
	unknownStatic := types.ObjectUnknown(serviceTrafficPolicyStaticAttrTypes)
	cases := map[string]types.Object{
		"null group":      types.ObjectNull(serviceTrafficPolicyAttrTypes),
		"unknown group":   types.ObjectUnknown(serviceTrafficPolicyAttrTypes),
		"unknown type":    trafficPolicyObject(t, types.StringUnknown(), nullStatic),
		"unknown static":  trafficPolicyObject(t, types.StringValue(serviceTrafficPolicyStatic), unknownStatic),
		"static + static": trafficPolicyObject(t, types.StringValue(serviceTrafficPolicyStatic), trafficPolicyStatic(t, map[string]int64{"a": 1})),
		"equal, no stat":  trafficPolicyObject(t, types.StringValue(serviceTrafficPolicyEqual), nullStatic),
	}
	for name, obj := range cases {
		t.Run(name, func(t *testing.T) {
			var resp validator.ObjectResponse
			serviceTrafficPolicyValidator{}.ValidateObject(context.Background(),
				validator.ObjectRequest{Path: path.Root("traffic_policy"), ConfigValue: obj}, &resp)
			if resp.Diagnostics.HasError() {
				t.Fatalf("unexpected error: %v", resp.Diagnostics)
			}
		})
	}
}

func TestServiceTrafficPolicyValidator_RejectsMismatch(t *testing.T) {
	nullStatic := types.ObjectNull(serviceTrafficPolicyStaticAttrTypes)
	cases := map[string]types.Object{
		"STATIC without static": trafficPolicyObject(t, types.StringValue(serviceTrafficPolicyStatic), nullStatic),
		"EQUAL with static":     trafficPolicyObject(t, types.StringValue(serviceTrafficPolicyEqual), trafficPolicyStatic(t, map[string]int64{"a": 1})),
	}
	for name, obj := range cases {
		t.Run(name, func(t *testing.T) {
			var resp validator.ObjectResponse
			serviceTrafficPolicyValidator{}.ValidateObject(context.Background(),
				validator.ObjectRequest{Path: path.Root("traffic_policy"), ConfigValue: obj}, &resp)
			if !resp.Diagnostics.HasError() {
				t.Fatal("want an error")
			}
		})
	}
}

func TestServiceTrafficPolicyRequest(t *testing.T) {
	ctx := context.Background()
	if got, err := serviceTrafficPolicyRequest(ctx, types.ObjectNull(serviceTrafficPolicyAttrTypes)); got != nil || err != nil {
		t.Fatalf("null = %v, %v; want nil", got, err)
	}
	if got, err := serviceTrafficPolicyRequest(ctx, types.ObjectUnknown(serviceTrafficPolicyAttrTypes)); got != nil || err != nil {
		t.Fatalf("unknown = %v, %v; want nil", got, err)
	}
	obj := trafficPolicyObject(t, types.StringValue(serviceTrafficPolicyStatic), trafficPolicyStatic(t, map[string]int64{"vm-a": 70, "vm-b": 30}))
	got, err := serviceTrafficPolicyRequest(ctx, obj)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(got)
	if want := `{"type":"static","static":{"weights":{"vm-a":70,"vm-b":30}}}`; string(b) != want {
		t.Fatalf("request = %s, want %s", b, want)
	}
	eq := trafficPolicyObject(t, types.StringValue(serviceTrafficPolicyEqual), types.ObjectNull(serviceTrafficPolicyStaticAttrTypes))
	got, _ = serviceTrafficPolicyRequest(ctx, eq)
	b, _ = json.Marshal(got)
	if want := `{"type":"equal"}`; string(b) != want {
		t.Fatalf("request = %s, want %s", b, want)
	}
}

func TestServiceTrafficPolicyFromVersion(t *testing.T) {
	for _, raw := range []string{"", "null", " null "} {
		obj, ok, err := serviceTrafficPolicyFromVersion(json.RawMessage(raw))
		if err != nil || !ok || !obj.IsNull() {
			t.Fatalf("%q: obj=%v ok=%v err=%v; want null, ok", raw, obj, ok, err)
		}
	}
	obj, ok, err := serviceTrafficPolicyFromVersion(json.RawMessage(`{"type":"static","static":{"weights":{"vm-a":100}}}`))
	if err != nil || !ok {
		t.Fatalf("static: ok=%v err=%v", ok, err)
	}
	want := trafficPolicyObject(t, types.StringValue("STATIC"), trafficPolicyStatic(t, map[string]int64{"vm-a": 100}))
	if !obj.Equal(want) {
		t.Fatalf("static = %v, want %v", obj, want)
	}
	// {type: equal} and {type: equal, static: null} are the same policy.
	for _, raw := range []string{`{"type":"equal"}`, `{"type":"equal","static":null}`} {
		obj, ok, err = serviceTrafficPolicyFromVersion(json.RawMessage(raw))
		wantEq := trafficPolicyObject(t, types.StringValue("EQUAL"), types.ObjectNull(serviceTrafficPolicyStaticAttrTypes))
		if err != nil || !ok || !obj.Equal(wantEq) {
			t.Fatalf("%s: obj=%v ok=%v err=%v", raw, obj, ok, err)
		}
	}
	// A shape this provider does not model is reported, not guessed.
	for _, raw := range []string{`{"type":"weighted"}`, `{"type":"static"}`, `{"type":"equal","static":{"weights":{"a":1}}}`} {
		obj, ok, err = serviceTrafficPolicyFromVersion(json.RawMessage(raw))
		if err != nil || ok || !obj.IsNull() {
			t.Fatalf("%s: obj=%v ok=%v err=%v; want null, not ok", raw, obj, ok, err)
		}
	}
	if _, _, err = serviceTrafficPolicyFromVersion(json.RawMessage(`[1]`)); err == nil {
		t.Fatal("malformed policy: want an error")
	}
}

func TestServiceTrafficPolicyChanged(t *testing.T) {
	null := types.ObjectNull(serviceTrafficPolicyAttrTypes)
	set := trafficPolicyObject(t, types.StringValue(serviceTrafficPolicyEqual), types.ObjectNull(serviceTrafficPolicyStaticAttrTypes))
	cases := []struct {
		name        string
		plan, state types.Object
		want        bool
	}{
		{"null to null", null, null, false},
		{"set to same", set, set, false},
		{"null to set", set, null, true},
		{"set to null", null, set, true},
		// An unknown plan resolves at apply time, so it is a change from any state.
		{"null to unknown", types.ObjectUnknown(serviceTrafficPolicyAttrTypes), null, true},
		{"set to unknown", types.ObjectUnknown(serviceTrafficPolicyAttrTypes), set, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := serviceTrafficPolicyChanged(&ServiceResourceModel{TrafficPolicy: c.plan}, &ServiceResourceModel{TrafficPolicy: c.state})
			if got != c.want {
				t.Fatalf("changed = %v, want %v", got, c.want)
			}
		})
	}
}
