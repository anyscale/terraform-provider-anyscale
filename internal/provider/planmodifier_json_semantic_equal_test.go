package provider

import (
	"context"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework-jsontypes/jsontypes"
	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
)

// additionalEntryJSONRespelled is the trigger that lets ModifyPlan restore prior
// state when an additional_resources entry's flags or advanced_instance_config
// is the same JSON spelled differently. It reports true only for a respelling
// (not identical text, not a real value change), skips null or unknown entries
// and attributes, and compares only paired entries when the lists differ in
// length.
func TestAdditionalEntryJSONRespelled(t *testing.T) {
	ctx := context.Background()
	r := &ComputeConfigResource{}
	var schemaResp resource.SchemaResponse
	r.Schema(ctx, resource.SchemaRequest{}, &schemaResp)
	sch := schemaResp.Schema

	blankAttrs := map[string]tftypes.Value{}
	for name, typ := range sch.Type().TerraformType(ctx).(tftypes.Object).AttributeTypes {
		blankAttrs[name] = tftypes.NewValue(typ, nil)
	}
	blank := tftypes.NewValue(sch.Type().TerraformType(ctx), blankAttrs)

	entryType := types.ObjectType{AttrTypes: additionalResourceAttrTypes()}
	entry := func(flags, advanced attr.Value) attr.Value {
		attrs := map[string]attr.Value{}
		for name, typ := range additionalResourceAttrTypes() {
			attrs[name] = zeroOf(typ)
		}
		if flags != nil {
			attrs["flags"] = flags
		}
		if advanced != nil {
			attrs["advanced_instance_config"] = advanced
		}
		return types.ObjectValueMust(additionalResourceAttrTypes(), attrs)
	}
	list := func(entries ...attr.Value) types.List {
		return types.ListValueMust(entryType, entries)
	}
	stateFor := func(v types.List) tfsdk.State {
		st := tfsdk.State{Schema: sch, Raw: blank}
		if d := st.SetAttribute(ctx, path.Root("additional_resources"), v); d.HasError() {
			t.Fatalf("setting additional_resources: %v", d)
		}
		return st
	}
	called := func(cfg, state types.List) bool {
		cs := stateFor(cfg)
		ss := stateFor(state)
		return additionalEntryJSONRespelled(ctx, tfsdk.Config{Schema: sch, Raw: cs.Raw}, ss)
	}

	compact := jsontypes.NewNormalizedValue(`{"a":1,"b":2}`)
	respelled := jsontypes.NewNormalizedValue(`{ "b": 2, "a": 1 }`)
	changed := jsontypes.NewNormalizedValue(`{"a":1,"b":3}`)
	nullJSON := jsontypes.NewNormalizedNull()
	unknownJSON := jsontypes.NewNormalizedUnknown()

	plain := entry(compact, compact)
	respelledEntry := entry(respelled, compact)

	tests := []struct {
		name       string
		cfg, state types.List
		want       bool
	}{
		{"identical flags and advanced_instance_config", list(plain), list(plain), false},
		{"flags respelled", list(entry(respelled, nil)), list(entry(compact, nil)), true},
		{"advanced_instance_config respelled", list(entry(nil, respelled)), list(entry(nil, compact)), true},
		{"flags real change", list(entry(changed, nil)), list(entry(compact, nil)), false},
		{"advanced_instance_config real change", list(entry(nil, changed)), list(entry(nil, compact)), false},
		{"flags null in config", list(entry(nullJSON, nil)), list(entry(compact, nil)), false},
		{"flags null in state", list(entry(compact, nil)), list(entry(nullJSON, nil)), false},
		{"advanced_instance_config null in config", list(entry(nil, nullJSON)), list(entry(nil, compact)), false},
		{"advanced_instance_config null in state", list(entry(nil, compact)), list(entry(nil, nullJSON)), false},
		{"flags unknown in config", list(entry(unknownJSON, nil)), list(entry(compact, nil)), false},
		{"advanced_instance_config unknown in state", list(entry(nil, compact)), list(entry(nil, unknownJSON)), false},
		{"null entry in config", list(types.ObjectNull(additionalResourceAttrTypes())), list(plain), false},
		{"unknown entry in state", list(plain), list(types.ObjectUnknown(additionalResourceAttrTypes())), false},
		{"additional_resources absent from config", types.ListNull(entryType), list(plain), false},
		{"additional_resources absent from state", list(plain), types.ListNull(entryType), false},
		{"different entry counts, config longer", list(plain, plain), list(plain), false},
		{"different entry counts, state longer", list(plain), list(plain, plain), false},
		{"different entry counts skip unpaired respelled entry", list(plain, respelledEntry), list(plain), false},
		{"respelling only in second entry, flags", list(plain, entry(respelled, nil)), list(plain, entry(compact, nil)), true},
		{"respelling only in second entry, advanced_instance_config", list(plain, entry(nil, respelled)), list(plain, entry(nil, compact)), true},
		{"null first entry in config, respelled second pair", list(types.ObjectNull(additionalResourceAttrTypes()), entry(respelled, nil)), list(plain, entry(compact, nil)), true},
		{"unknown first entry in state, respelled second pair", list(plain, entry(respelled, nil)), list(types.ObjectUnknown(additionalResourceAttrTypes()), entry(compact, nil)), true},
		{"respelled pair plus one unpaired entry, config longer", list(entry(respelled, nil), plain), list(entry(compact, nil)), true},
		{"respelled pair plus one unpaired entry, state longer", list(entry(compact, nil)), list(entry(respelled, nil), plain), true},
		{"flags null, advanced_instance_config respelled", list(entry(nullJSON, respelled)), list(plain), true},
		{"flags unknown, advanced_instance_config respelled", list(entry(unknownJSON, respelled)), list(plain), true},
		{"flags changed, advanced_instance_config respelled", list(entry(changed, respelled)), list(plain), true},
		{"flags identical, advanced_instance_config respelled", list(entry(compact, respelled)), list(plain), true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := called(tc.cfg, tc.state); got != tc.want {
				t.Errorf("additionalEntryJSONRespelled = %v, want %v", got, tc.want)
			}
		})
	}
}
