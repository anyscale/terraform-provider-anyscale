package provider

import (
	"context"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

func gpuReqRes(gpu types.Int64) types.Object {
	return types.ObjectValueMust(requiredResourcesAttrTypes(), map[string]attr.Value{
		"cpu": types.Int64Value(8), "memory": NewMemoryQuantityValue("32Gi"), "gpu": gpu,
		"accelerator": types.StringNull(), "tpu": types.Int64Null(), "tpu_hosts": types.Int64Null(),
		"cpu_architecture": types.StringNull(),
	})
}

func labelMap(kv map[string]attr.Value) types.Map {
	return types.MapValueMust(types.StringType, kv)
}

// The backend rejects a request whose required_resources carries a GPU count but no
// ray.io/accelerator-type (in required_labels, else in labels) with a 422 from
// check_gpu_accelerator_consistency. This check turns that into a plan-time error, and only when
// required_resources.gpu is set explicitly: a node that sets only instance_type gets its GPUs
// from the instance type, so an unset gpu is never read as "no GPU".
//
// Mutation checks: (1) deleting the validateGPURequiresAcceleratorType call in validateNodeConfig
// fails every "errors" row through the validateNodeConfig test; (2) dropping the labels fallback
// fails "accelerator type only in labels"; (3) erroring on a gpu of 0, or on a null gpu, fails the "gpu zero" and "gpu not set" rows.
func TestValidateGPURequiresAcceleratorType(t *testing.T) {
	const acc = "ray.io/accelerator-type"
	t4 := labelMap(map[string]attr.Value{acc: types.StringValue("T4")})
	unrelated := labelMap(map[string]attr.Value{"team": types.StringValue("ml")})
	nullMap := types.MapNull(types.StringType)

	tests := []struct {
		name      string
		reqLabels types.Map
		labels    types.Map
		reqRes    types.Object
		wantError bool
	}{
		{"errors: gpu set, no labels at all", nullMap, nullMap, gpuReqRes(types.Int64Value(1)), true},
		{"errors: gpu set, unrelated labels only", unrelated, unrelated, gpuReqRes(types.Int64Value(2)), true},
		{"errors: gpu set, empty accelerator-type string", labelMap(map[string]attr.Value{acc: types.StringValue("")}), nullMap, gpuReqRes(types.Int64Value(1)), true},
		{"ok: accelerator type in required_labels", t4, nullMap, gpuReqRes(types.Int64Value(1)), false},
		{"ok: accelerator type only in labels", nullMap, t4, gpuReqRes(types.Int64Value(1)), false},
		{"ok: TPU accelerator type still counts as an accelerator type", labelMap(map[string]attr.Value{acc: types.StringValue("TPU-V5E")}), nullMap, gpuReqRes(types.Int64Value(1)), false},
		{"ok: gpu not set (null), no labels - instance_type supplies the GPUs", nullMap, nullMap, gpuReqRes(types.Int64Null()), false},
		{"ok: gpu zero", nullMap, nullMap, gpuReqRes(types.Int64Value(0)), false},
		{"ok: gpu unknown", nullMap, nullMap, gpuReqRes(types.Int64Unknown()), false},
		{"ok: required_resources not set", nullMap, nullMap, types.ObjectNull(requiredResourcesAttrTypes()), false},
		{"ok: required_resources unknown", nullMap, nullMap, types.ObjectUnknown(requiredResourcesAttrTypes()), false},
		{"ok: labels map unknown (value may supply the type)", nullMap, types.MapUnknown(types.StringType), gpuReqRes(types.Int64Value(1)), false},
		{"ok: accelerator type value unknown", labelMap(map[string]attr.Value{acc: types.StringUnknown()}), nullMap, gpuReqRes(types.Int64Value(1)), false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			diags := validateGPURequiresAcceleratorType(context.Background(), path.Root("head_node"), tc.reqLabels, tc.labels, tc.reqRes)
			if got := diags.HasError(); got != tc.wantError {
				t.Fatalf("HasError = %v, want %v; diags: %v", got, tc.wantError, diags)
			}
			if tc.wantError {
				d := diags.Errors()[0]
				if d.Summary() != "Missing Accelerator Type for GPU Count" || !strings.Contains(d.Detail(), "ray.io/accelerator-type") {
					t.Errorf("unexpected diagnostic: %s / %s", d.Summary(), d.Detail())
				}
			}
		})
	}
}

// Reaches the check the way ValidateConfig does, through validateNodeConfig, for both a head and
// a worker path, so removing the call from validateNodeConfig is caught.
func TestValidateNodeConfig_GPUWithoutAcceleratorType(t *testing.T) {
	node := NodeConfigModel{
		RequiredResources: gpuReqRes(types.Int64Value(1)),
		Labels:            types.MapNull(types.StringType),
		RequiredLabels:    types.MapNull(types.StringType),
	}
	diags := validateNodeConfig(context.Background(), path.Root("worker_nodes").AtListIndex(0), node)
	if !diags.HasError() {
		t.Fatal("expected a plan-time error for gpu without an accelerator type")
	}

	node.RequiredLabels = labelMap(map[string]attr.Value{"ray.io/accelerator-type": types.StringValue("T4")})
	if diags := validateNodeConfig(context.Background(), path.Root("head_node"), node); diags.HasError() {
		t.Fatalf("gpu with an accelerator type must pass: %v", diags)
	}
}
