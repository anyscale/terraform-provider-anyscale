package provider

import (
	"context"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
)

// The six cloud config objects are attributes, so `cond ? {...} : null` with a
// condition unknown at plan time makes the whole object unknown. These tests
// drive ValidateConfig and ModifyPlan with every object wholly unknown, as a
// block could never be, and require no error and no panic.

var cloudConfigObjectNames = []string{
	"aws_config", "gcp_config", "azure_config", "kubernetes_config", "object_storage", "file_storage",
}

// cloudRaw builds a raw value for the schema's object type: every attribute null, the given
// strings set, and each of the six config objects set to objState.
func cloudRaw(t *testing.T, typ tftypes.Type, strs map[string]string, objState string) tftypes.Value {
	t.Helper()
	obj, ok := typ.(tftypes.Object)
	if !ok {
		t.Fatalf("schema type %T is not an object", typ)
	}
	isConfigObject := map[string]bool{}
	for _, n := range cloudConfigObjectNames {
		isConfigObject[n] = true
	}
	vals := map[string]tftypes.Value{}
	for name, at := range obj.AttributeTypes {
		switch {
		case isConfigObject[name] && objState == "unknown":
			vals[name] = tftypes.NewValue(at, tftypes.UnknownValue)
		case isConfigObject[name]:
			vals[name] = tftypes.NewValue(at, nil)
		default:
			if s, ok := strs[name]; ok {
				vals[name] = tftypes.NewValue(at, s)
			} else {
				vals[name] = tftypes.NewValue(at, nil)
			}
		}
	}
	return tftypes.NewValue(obj, vals)
}

func TestCloudResource_UnknownConfigObjects(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name string
		res  resource.Resource
		id   string
		strs map[string]string
	}{
		{"anyscale_cloud", &CloudResource{}, "cld_unknown", map[string]string{"name": "unknown-objects", "cloud_provider": "AWS", "compute_stack": "VM", "region": "us-east-1", "cloud_resource_id": "cldrsrc_unknown"}},
		{"anyscale_cloud_resource", &CloudResourceResource{}, "cld_unknown:res", map[string]string{"cloud_id": "cld_unknown", "name": "res", "cloud_provider": "AWS", "compute_stack": "VM", "region": "us-east-1", "cloud_resource_id": "cldrsrc_unknown"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sch := schemaOf(t, tc.res)
			typ := sch.Type().TerraformType(ctx)
			strs := tc.strs
			strs["id"] = tc.id

			cfg := tfsdk.Config{Schema: sch, Raw: cloudRaw(t, typ, strs, "unknown")}
			vresp := &resource.ValidateConfigResponse{}
			tc.res.(resource.ResourceWithValidateConfig).ValidateConfig(ctx, resource.ValidateConfigRequest{Config: cfg}, vresp)
			if vresp.Diagnostics.HasError() {
				t.Errorf("ValidateConfig with unknown objects: %v", vresp.Diagnostics)
			}

			plan := tfsdk.Plan{Schema: sch, Raw: cloudRaw(t, typ, strs, "unknown")}
			state := tfsdk.State{Schema: sch, Raw: cloudRaw(t, typ, strs, "null")}
			mresp := &resource.ModifyPlanResponse{Plan: plan}
			tc.res.(resource.ResourceWithModifyPlan).ModifyPlan(ctx, resource.ModifyPlanRequest{Config: cfg, Plan: plan, State: state}, mresp)
			if mresp.Diagnostics.HasError() {
				t.Errorf("ModifyPlan (update) with unknown objects: %v", mresp.Diagnostics)
			}

			// A create plans against a null state.
			nullState := tfsdk.State{Schema: sch, Raw: tftypes.NewValue(typ, nil)}
			cresp := &resource.ModifyPlanResponse{Plan: plan}
			tc.res.(resource.ResourceWithModifyPlan).ModifyPlan(ctx, resource.ModifyPlanRequest{Config: cfg, Plan: plan, State: nullState}, cresp)
			if cresp.Diagnostics.HasError() {
				t.Errorf("ModifyPlan (create) with unknown objects: %v", cresp.Diagnostics)
			}
		})
	}
}
