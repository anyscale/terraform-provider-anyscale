package provider

import (
	"context"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework-jsontypes/jsontypes"
	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-framework/types/basetypes"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
)

func gpuReqRes(gpu types.Int64) types.Object {
	return types.ObjectValueMust(requiredResourcesAttrTypes(), map[string]attr.Value{
		"cpu": types.Int64Value(8), "memory": NewMemoryQuantityValue("32Gi"), "gpu": gpu,
		"accelerator": types.StringNull(), "tpu": types.Int64Null(), "tpu_hosts": types.Int64Null(),
		"cpu_architecture": types.StringNull(),
	})
}

func gpuReqResWithAccelerator(gpu types.Int64, accelerator types.String) types.Object {
	return types.ObjectValueMust(requiredResourcesAttrTypes(), map[string]attr.Value{
		"cpu": types.Int64Null(), "memory": MemoryQuantityValueNull(), "gpu": gpu,
		"accelerator": accelerator, "tpu": types.Int64Null(), "tpu_hosts": types.Int64Null(),
		"cpu_architecture": types.StringNull(),
	})
}

func labelMap(kv map[string]attr.Value) types.Map {
	return types.MapValueMust(types.StringType, kv)
}

const acceleratorKey = "ray.io/accelerator-type"

// The backend's check_gpu_accelerator_consistency rejects, with a 422 at apply, a node whose GPU
// count and accelerator type are not set together. It reads only the submitted
// required_resources.gpu and the type from required_labels, else labels - never instance_type - so
// an unset gpu is "no GPU" in both directions, TPU types are exempt, and anything unknown defers.
//
// Mutation checks (each fails the rows named):
//   - deleting the validateGPUAcceleratorConsistency call in validateNodeConfig: the
//     validateNodeConfig test;
//   - reading only required_labels for the type: "labels only" rows in both directions;
//   - treating a null or unknown gpu as an error, or a gpu of 0 as set: the "gpu null", "gpu
//     unknown" and "gpu zero" rows;
//   - dropping the TPU exemption: the "TPU type" rows;
//   - treating an unknown map or value as absent: the "unknown" rows.
func TestValidateGPUAcceleratorConsistency(t *testing.T) {
	t4 := labelMap(map[string]attr.Value{acceleratorKey: types.StringValue("T4")})
	tpu := labelMap(map[string]attr.Value{acceleratorKey: types.StringValue("TPU-V5E")})
	unrelated := labelMap(map[string]attr.Value{"team": types.StringValue("ml")})
	emptyType := labelMap(map[string]attr.Value{acceleratorKey: types.StringValue("")})
	nullMap := types.MapNull(types.StringType)
	nullRes := types.ObjectNull(requiredResourcesAttrTypes())

	set := labelMap(map[string]attr.Value{acceleratorKey: types.StringValue("in(L4, A10G)")})

	tests := []struct {
		name        string
		reqLabels   types.Map
		labels      types.Map
		reqRes      types.Object
		wantSummary string // "" means no error
		wantPath    string
	}{
		// GPU count without an accelerator type.
		{"gpu set, no labels", nullMap, nullMap, gpuReqRes(types.Int64Value(1)), "Missing Accelerator Type for GPU Count", "head_node.required_resources.gpu"},
		{"gpu set, unrelated labels only", unrelated, unrelated, gpuReqRes(types.Int64Value(2)), "Missing Accelerator Type for GPU Count", "head_node.required_resources.gpu"},
		{"gpu set, empty type string", emptyType, nullMap, gpuReqRes(types.Int64Value(1)), "Missing Accelerator Type for GPU Count", "head_node.required_resources.gpu"},
		{"gpu set, type in required_labels", t4, nullMap, gpuReqRes(types.Int64Value(1)), "", ""},
		{"gpu set, type only in labels", nullMap, t4, gpuReqRes(types.Int64Value(1)), "", ""},

		// Accelerator type without a GPU count.
		{"type in required_labels, gpu null", t4, nullMap, gpuReqRes(types.Int64Null()), "Missing GPU Count for Accelerator Type", "head_node.required_labels"},
		{"type only in labels, gpu null (labels only)", nullMap, t4, gpuReqRes(types.Int64Null()), "Missing GPU Count for Accelerator Type", "head_node.labels"},
		{"type only in labels, required_resources not set", nullMap, t4, nullRes, "Missing GPU Count for Accelerator Type", "head_node.labels"},
		{"type in required_labels, gpu zero", t4, nullMap, gpuReqRes(types.Int64Value(0)), "Missing GPU Count for Accelerator Type", "head_node.required_labels"},
		{"required_labels empty type falls back to labels", emptyType, t4, nullRes, "Missing GPU Count for Accelerator Type", "head_node.labels"},

		// required_resources.accelerator names the accelerator too, and a set is a label value:
		// newer backends accept both, older ones answer at apply, so none fails the plan.
		{"gpu set, accelerator alone", nullMap, nullMap, gpuReqResWithAccelerator(types.Int64Value(1), types.StringValue("L4")), "", ""},
		{"gpu set, accelerator unknown", nullMap, nullMap, gpuReqResWithAccelerator(types.Int64Value(1), types.StringUnknown()), "", ""},
		{"gpu set, empty accelerator string", nullMap, nullMap, gpuReqResWithAccelerator(types.Int64Value(1), types.StringValue("")), "Missing Accelerator Type for GPU Count", "head_node.required_resources.gpu"},
		{"gpu set, label disagrees with accelerator", t4, nullMap, gpuReqResWithAccelerator(types.Int64Value(1), types.StringValue("L4")), "", ""},
		{"gpu set, accelerator set in required_labels", set, nullMap, gpuReqResWithAccelerator(types.Int64Value(1), types.StringValue("L4")), "", ""},
		{"gpu set, set in required_labels", set, nullMap, gpuReqRes(types.Int64Value(1)), "", ""},
		{"set in required_labels, gpu null", set, nullMap, gpuReqRes(types.Int64Null()), "Missing GPU Count for Accelerator Type", "head_node.required_labels"},
		{"accelerator alone, gpu null", nullMap, nullMap, gpuReqResWithAccelerator(types.Int64Null(), types.StringValue("L4")), "", ""},

		// Neither set: an instance_type-only GPU node has no submitted GPU and no label.
		{"neither, gpu null (instance_type supplies the GPUs)", nullMap, nullMap, gpuReqRes(types.Int64Null()), "", ""},
		{"neither, required_resources not set", nullMap, nullMap, nullRes, "", ""},
		{"neither, gpu zero", nullMap, nullMap, gpuReqRes(types.Int64Value(0)), "", ""},

		// TPU is exempt here (validateRequiredLabels owns it).
		{"TPU type, no gpu", tpu, nullMap, gpuReqRes(types.Int64Null()), "", ""},
		{"TPU type, gpu set", tpu, nullMap, gpuReqRes(types.Int64Value(1)), "", ""},
		{"TPU type only in labels, no gpu", nullMap, tpu, nullRes, "", ""},

		// Unknown inputs defer; they are never read as absent or zero.
		{"gpu unknown, type set", t4, nullMap, gpuReqRes(types.Int64Unknown()), "", ""},
		{"gpu unknown, no type", nullMap, nullMap, gpuReqRes(types.Int64Unknown()), "", ""},
		{"required_resources unknown, type set", t4, nullMap, types.ObjectUnknown(requiredResourcesAttrTypes()), "", ""},
		{"required_labels unknown", types.MapUnknown(types.StringType), nullMap, gpuReqRes(types.Int64Value(1)), "", ""},
		{"labels unknown, gpu set, no required type", nullMap, types.MapUnknown(types.StringType), gpuReqRes(types.Int64Value(1)), "", ""},
		{"labels unknown, gpu null", nullMap, types.MapUnknown(types.StringType), gpuReqRes(types.Int64Null()), "", ""},
		{"type value unknown", labelMap(map[string]attr.Value{acceleratorKey: types.StringUnknown()}), nullMap, gpuReqRes(types.Int64Value(1)), "", ""},
		{"known type in required_labels beats unknown labels", t4, types.MapUnknown(types.StringType), gpuReqRes(types.Int64Value(1)), "", ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			diags := validateGPUAcceleratorConsistency(context.Background(), path.Root("head_node"), tc.reqLabels, tc.labels, tc.reqRes)
			if tc.wantSummary == "" {
				if len(diags) != 0 {
					t.Fatalf("want no diagnostics, got %v", diags)
				}
				return
			}
			if len(diags.Errors()) != 1 {
				t.Fatalf("want exactly one error, got %v", diags)
			}
			d := diags.Errors()[0]
			if d.Summary() != tc.wantSummary {
				t.Errorf("summary = %q, want %q", d.Summary(), tc.wantSummary)
			}
			if wp, ok := d.(diag.DiagnosticWithPath); !ok || wp.Path().String() != tc.wantPath {
				t.Errorf("path = %v, want %s", d, tc.wantPath)
			}
			if !strings.Contains(d.Detail(), "accelerator-type") {
				t.Errorf("detail does not name ray.io/accelerator-type: %s", d.Detail())
			}
		})
	}
}

// emptyNode is a node with every attribute null, so a test sets only what it exercises.
func emptyNode() NodeConfigModel {
	return NodeConfigModel{
		InstanceType:           types.StringNull(),
		Resources:              types.MapNull(types.Float64Type),
		RequiredResources:      types.ObjectNull(requiredResourcesAttrTypes()),
		Labels:                 types.MapNull(types.StringType),
		RequiredLabels:         types.MapNull(types.StringType),
		AdvancedInstanceConfig: jsontypes.NewNormalizedNull(),
		Flags:                  jsontypes.NewNormalizedNull(),
		CloudDeployment:        types.ObjectNull(cloudDeploymentAttrTypes()),
	}
}

func TestValidateNodeConfig_GPUAcceleratorConsistency(t *testing.T) {
	node := emptyNode()
	node.RequiredResources = gpuReqRes(types.Int64Value(1))
	if diags := validateNodeConfig(context.Background(), path.Root("head_node"), node); !diags.HasError() {
		t.Fatal("expected a plan-time error for gpu without an accelerator type")
	}

	// GPU VM that sets only the accelerator type in labels: no required GPU, so the apply would 422.
	node = emptyNode()
	node.InstanceType = types.StringValue("g4dn.xlarge")
	node.Labels = labelMap(map[string]attr.Value{acceleratorKey: types.StringValue("T4")})
	if diags := validateNodeConfig(context.Background(), path.Root("head_node"), node); !diags.HasError() {
		t.Fatal("expected a plan-time error for a labels-only accelerator type with no required gpu")
	}

	// instance_type-only GPU node: neither a submitted GPU nor a label.
	node = emptyNode()
	node.InstanceType = types.StringValue("g4dn.xlarge")
	if diags := validateNodeConfig(context.Background(), path.Root("head_node"), node); diags.HasError() {
		t.Fatalf("an instance_type-only node must pass: %v", diags)
	}
}

func testWorker(node NodeConfigModel) WorkerNodeConfigModel {
	return WorkerNodeConfigModel{
		Name: types.StringNull(), MinNodes: types.Int64Value(0), MaxNodes: types.Int64Value(1),
		MarketType: types.StringNull(), NodeConfigModel: node,
	}
}

func additionalResourcesList(t *testing.T, entries ...AdditionalResourceModel) types.List {
	t.Helper()
	ctx := context.Background()
	objs := make([]attr.Value, 0, len(entries))
	for _, e := range entries {
		o, d := types.ObjectValueFrom(ctx, additionalResourceAttrTypes(), e)
		if d.HasError() {
			t.Fatalf("building additional_resources entry: %v", d)
		}
		objs = append(objs, o)
	}
	return types.ListValueMust(types.ObjectType{AttrTypes: additionalResourceAttrTypes()}, objs)
}

func additionalEntry(t *testing.T, head *NodeConfigModel, workers ...WorkerNodeConfigModel) AdditionalResourceModel {
	t.Helper()
	ctx := context.Background()
	entry := AdditionalResourceModel{
		CloudResource:          types.StringValue("cldrsrc_secondary"),
		Zones:                  types.ListNull(types.StringType),
		MinResources:           types.MapNull(types.Float64Type),
		MaxResources:           types.MapNull(types.Float64Type),
		EnableCrossZoneScaling: types.BoolNull(),
		AdvancedInstanceConfig: jsontypes.NewNormalizedNull(),
		Flags:                  jsontypes.NewNormalizedNull(),
		AutoSelectWorkerConfig: types.BoolNull(),
		HeadNode:               types.ObjectNull(nodeConfigAttrTypes()),
		WorkerNodes:            types.ListNull(types.ObjectType{AttrTypes: workerNodeConfigAttrTypes()}),
	}
	if head != nil {
		o, d := types.ObjectValueFrom(ctx, nodeConfigAttrTypes(), *head)
		if d.HasError() {
			t.Fatalf("building head node: %v", d)
		}
		entry.HeadNode = o
	}
	if len(workers) > 0 {
		l, d := types.ListValueFrom(ctx, types.ObjectType{AttrTypes: workerNodeConfigAttrTypes()}, workers)
		if d.HasError() {
			t.Fatalf("building worker nodes: %v", d)
		}
		entry.WorkerNodes = l
	}
	return entry
}

// The backend validates the head and worker nodes of additional_resources (they become
// deployment_configs entries of the same compute config) with the same rules as the primary
// nodes, so a GPU count without an accelerator type there must fail at plan time, at the nested
// attribute path, not at apply.
//
// Mutation check: removing the validateAdditionalResourceNodes call in ValidateConfig - or the
// head or worker loop inside it - fails the matching subtest.
func TestValidateAdditionalResourceNodes_GPUAcceleratorConsistency(t *testing.T) {
	ctx := context.Background()
	bad := emptyNode()
	bad.RequiredResources = gpuReqRes(types.Int64Value(1))
	good := emptyNode()
	good.RequiredResources = gpuReqRes(types.Int64Value(1))
	good.RequiredLabels = labelMap(map[string]attr.Value{acceleratorKey: types.StringValue("T4")})

	firstError := func(t *testing.T, diags diag.Diagnostics) string {
		t.Helper()
		if len(diags.Errors()) != 1 {
			t.Fatalf("want exactly one error, got %v", diags)
		}
		wp, ok := diags.Errors()[0].(diag.DiagnosticWithPath)
		if !ok {
			t.Fatalf("error carries no path: %v", diags)
		}
		return wp.Path().String()
	}

	t.Run("head node", func(t *testing.T) {
		diags := validateAdditionalResourceNodes(ctx, additionalResourcesList(t,
			additionalEntry(t, &good),
			additionalEntry(t, &bad),
		))
		if got, want := firstError(t, diags), "additional_resources[1].head_node.required_resources.gpu"; got != want {
			t.Errorf("path = %s, want %s", got, want)
		}
	})

	t.Run("worker node", func(t *testing.T) {
		diags := validateAdditionalResourceNodes(ctx, additionalResourcesList(t,
			additionalEntry(t, nil, testWorker(good), testWorker(bad)),
		))
		if got, want := firstError(t, diags), "additional_resources[0].worker_nodes[1].required_resources.gpu"; got != want {
			t.Errorf("path = %s, want %s", got, want)
		}
	})

	t.Run("valid and unset entries pass", func(t *testing.T) {
		none := additionalEntry(t, nil)
		if diags := validateAdditionalResourceNodes(ctx, additionalResourcesList(t, additionalEntry(t, &good, testWorker(good)), none)); diags.HasError() {
			t.Fatalf("valid entries must pass: %v", diags)
		}
		if diags := validateAdditionalResourceNodes(ctx, types.ListNull(types.ObjectType{AttrTypes: additionalResourceAttrTypes()})); len(diags) != 0 {
			t.Fatalf("null list must pass: %v", diags)
		}
		if diags := validateAdditionalResourceNodes(ctx, types.ListUnknown(types.ObjectType{AttrTypes: additionalResourceAttrTypes()})); len(diags) != 0 {
			t.Fatalf("unknown list must defer: %v", diags)
		}
	})
}

// Through the resource's real ValidateConfig, so the wiring of the primary, additional_resources
// head and additional_resources worker checks is proven, not just the helpers.
//
// Mutation check: removing the validateAdditionalResourceNodes call from ValidateConfig fails the
// additional_resources subtests.
func TestComputeConfigValidateConfig_GPUAcceleratorConsistency(t *testing.T) {
	ctx := context.Background()
	bad := emptyNode()
	bad.RequiredResources = gpuReqRes(types.Int64Value(1))

	run := func(t *testing.T, mutate func(*ComputeConfigResourceModel)) diag.Diagnostics {
		t.Helper()
		r := &ComputeConfigResource{}
		var schemaResp resource.SchemaResponse
		r.Schema(ctx, resource.SchemaRequest{}, &schemaResp)

		model := ComputeConfigResourceModel{
			ID: types.StringNull(), ConfigID: types.StringNull(), NameVersion: types.StringNull(),
			Name: types.StringValue("gpu-check"), CloudID: types.StringNull(), CloudResource: types.StringNull(),
			Zones: types.ListNull(types.StringType), MinResources: types.MapNull(types.Float64Type),
			MaxResources: types.MapNull(types.Float64Type), EnableCrossZoneScaling: types.BoolNull(),
			IdleTerminationMinutes: types.Int64Null(), MaximumUptimeMinutes: types.Int64Null(),
			AdvancedInstanceConfig: types.DynamicNull(), AutoSelectWorkerConfig: types.BoolNull(),
			Flags: types.DynamicNull(), Version: types.Int64Null(), CreatedAt: types.StringNull(),
			LastModifiedAt:      types.StringNull(),
			HeadNode:            types.ObjectNull(nodeConfigAttrTypes()),
			WorkerNodes:         types.ListNull(types.ObjectType{AttrTypes: workerNodeConfigAttrTypes()}),
			AdditionalResources: types.ListNull(types.ObjectType{AttrTypes: additionalResourceAttrTypes()}),
		}
		mutate(&model)

		holder := tfsdk.Plan{Schema: schemaResp.Schema, Raw: tftypes.NewValue(schemaResp.Schema.Type().TerraformType(ctx), nil)}
		if d := holder.Set(ctx, &model); d.HasError() {
			t.Fatalf("building config: %v", d)
		}
		resp := &resource.ValidateConfigResponse{}
		r.ValidateConfig(ctx, resource.ValidateConfigRequest{Config: tfsdk.Config{Schema: schemaResp.Schema, Raw: holder.Raw}}, resp)
		return resp.Diagnostics
	}

	errorPaths := func(diags diag.Diagnostics) []string {
		var out []string
		for _, d := range diags.Errors() {
			if wp, ok := d.(diag.DiagnosticWithPath); ok && d.Summary() == "Missing Accelerator Type for GPU Count" {
				out = append(out, wp.Path().String())
			}
		}
		return out
	}

	t.Run("primary head", func(t *testing.T) {
		got := errorPaths(run(t, func(m *ComputeConfigResourceModel) {
			o, _ := types.ObjectValueFrom(ctx, nodeConfigAttrTypes(), bad)
			m.HeadNode = o
		}))
		if len(got) != 1 || got[0] != "head_node.required_resources.gpu" {
			t.Fatalf("paths = %v", got)
		}
	})

	t.Run("additional_resources head and worker", func(t *testing.T) {
		got := errorPaths(run(t, func(m *ComputeConfigResourceModel) {
			m.AdditionalResources = additionalResourcesList(t, additionalEntry(t, &bad, testWorker(bad)))
		}))
		want := []string{"additional_resources[0].head_node.required_resources.gpu", "additional_resources[0].worker_nodes[0].required_resources.gpu"}
		if len(got) != 2 || got[0] != want[0] || got[1] != want[1] {
			t.Fatalf("paths = %v, want %v", got, want)
		}
	})
}

func tpuReqRes(tpu, hosts types.Int64) types.Object {
	return types.ObjectValueMust(requiredResourcesAttrTypes(), map[string]attr.Value{
		"cpu": types.Int64Null(), "memory": MemoryQuantityValue{StringValue: types.StringNull()}, "gpu": types.Int64Null(),
		"accelerator": types.StringNull(), "tpu": tpu, "tpu_hosts": hosts,
		"cpu_architecture": types.StringNull(),
	})
}

func tpuLabels(topology attr.Value) types.Map {
	kv := map[string]attr.Value{acceleratorKey: types.StringValue("TPU-V5E")}
	if topology != nil {
		kv["ray.io/tpu-topology"] = topology
	}
	return labelMap(kv)
}

// The TPU checks in validateRequiredLabels defer, like the GPU check, when an input is not yet
// known: a node whose required_resources or label values come from another resource must not fail
// before they resolve. Known-incomplete configurations still fail.
//
// Mutation checks: reading an unknown required_resources as absent, an unknown tpu or tpu_hosts as
// missing, or an unknown labels map or topology value as a missing topology, fails the matching
// "unknown" rows; dropping the known-missing branches fails the "missing" rows.
func TestValidateRequiredLabels_TPUDefersOnUnknown(t *testing.T) {
	topo := types.StringValue("2x2")
	nullMap := types.MapNull(types.StringType)
	unknownMap := types.MapUnknown(types.StringType)
	tests := []struct {
		name      string
		reqLabels types.Map
		labels    types.Map
		reqRes    types.Object
		wantError bool
	}{
		{"complete", tpuLabels(topo), nullMap, tpuReqRes(types.Int64Value(4), types.Int64Value(1)), false},
		{"topology only in labels", tpuLabels(nil), labelMap(map[string]attr.Value{"ray.io/tpu-topology": topo}), tpuReqRes(types.Int64Value(4), types.Int64Value(1)), false},

		{"missing: tpu null", tpuLabels(topo), nullMap, tpuReqRes(types.Int64Null(), types.Int64Value(1)), true},
		{"missing: tpu zero", tpuLabels(topo), nullMap, tpuReqRes(types.Int64Value(0), types.Int64Value(1)), true},
		{"missing: tpu_hosts null", tpuLabels(topo), nullMap, tpuReqRes(types.Int64Value(4), types.Int64Null()), true},
		{"missing: required_resources not set", tpuLabels(topo), nullMap, types.ObjectNull(requiredResourcesAttrTypes()), true},
		{"missing: topology", tpuLabels(nil), nullMap, tpuReqRes(types.Int64Value(4), types.Int64Value(1)), true},
		{"missing: topology, empty labels map", tpuLabels(nil), labelMap(map[string]attr.Value{}), tpuReqRes(types.Int64Value(4), types.Int64Value(1)), true},

		{"unknown: required_resources", tpuLabels(topo), nullMap, types.ObjectUnknown(requiredResourcesAttrTypes()), false},
		{"unknown: tpu", tpuLabels(topo), nullMap, tpuReqRes(types.Int64Unknown(), types.Int64Value(1)), false},
		{"unknown: tpu_hosts", tpuLabels(topo), nullMap, tpuReqRes(types.Int64Value(4), types.Int64Unknown()), false},
		{"unknown: labels map holding the topology", tpuLabels(nil), unknownMap, tpuReqRes(types.Int64Value(4), types.Int64Value(1)), false},
		{"unknown: topology value", tpuLabels(types.StringUnknown()), nullMap, tpuReqRes(types.Int64Value(4), types.Int64Value(1)), false},
		{"unknown: accelerator type value", labelMap(map[string]attr.Value{acceleratorKey: types.StringUnknown()}), nullMap, types.ObjectUnknown(requiredResourcesAttrTypes()), false},
		{"unknown resources, but a known missing topology still fails", tpuLabels(nil), nullMap, types.ObjectUnknown(requiredResourcesAttrTypes()), true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			diags := validateRequiredLabels(context.Background(), path.Root("head_node"), tc.reqLabels, tc.labels, tc.reqRes)
			if got := diags.HasError(); got != tc.wantError {
				t.Fatalf("HasError = %v, want %v; diags: %v", got, tc.wantError, diags)
			}
		})
	}
}

// The configuration crossreview found failing: TPU labels with a topology, and required_resources
// computed from another resource, on the primary node and on an additional_resources head and
// worker. All must pass validation until the counts resolve.
//
// Mutation check: making validateRequiredLabels read an unknown required_resources as absent fails
// every subtest.
func TestTPUNodeWithUnknownResources_PassesPlanValidation(t *testing.T) {
	ctx := context.Background()
	node := emptyNode()
	node.RequiredLabels = tpuLabels(types.StringValue("2x2"))
	node.RequiredResources = types.ObjectUnknown(requiredResourcesAttrTypes())

	t.Run("primary node", func(t *testing.T) {
		if diags := validateNodeConfig(ctx, path.Root("head_node"), node); diags.HasError() {
			t.Fatalf("unknown required_resources must defer: %v", diags)
		}
	})
	t.Run("additional_resources head and worker", func(t *testing.T) {
		diags := validateAdditionalResourceNodes(ctx, additionalResourcesList(t, additionalEntry(t, &node, testWorker(node))))
		if diags.HasError() {
			t.Fatalf("unknown required_resources must defer: %v", diags)
		}
	})
}

// canonicalAcceleratorSet mirrors the backend's selector grammar: two to four distinct names,
// none a TPU model, separated by a comma and at most one space. Anything the backend would
// refuse is invalid, so it is compared as written and reaches the API.
func TestCanonicalAcceleratorSet(t *testing.T) {
	tests := []struct {
		in        string
		want      string
		wantValid bool
	}{
		{"in(L4, A10G)", "in(A10G,L4)", true},
		{"in(A10G,L4)", "in(A10G,L4)", true},
		{"in(T4,L4,A10G)", "in(A10G,L4,T4)", true},
		{"in(L4)", "L4", true},
		{"in(a10g,L4)", "in(L4,a10g)", true},
		{"in(A10G,  L4)", "", false},  // two spaces: the backend splitter allows at most one
		{"in( L4,A10G)", "", false},   // a space before the first name
		{"in(L4 ,A10G)", "", false},   // a space before a comma
		{"in(L4,)", "", false},        // empty name
		{"in()", "", false},           // no names
		{"in(L4, A10G", "", false},    // missing )
		{"in(L4,A10G)x", "", false},   // text after )
		{"in(L4,A10G))", "", false},   // stray )
		{"!in(L4,A10G)", "", false},   // negation
		{"in(L4,L4)", "", false},      // duplicate
		{"in(A,B,C,D,E)", "", false},  // more than four
		{"in(L4,TPU-V5E)", "", false}, // TPU model in a set
		{"in(L4,tpu-v5e)", "", false},
		{"L4", "", false}, // not a set
		{"", "", false},
		{"in(-L4,A10G)", "", false}, // name must start with a letter or digit
	}
	for _, tc := range tests {
		got, ok := canonicalAcceleratorSet(tc.in)
		if ok != tc.wantValid || got != tc.want {
			t.Errorf("canonicalAcceleratorSet(%q) = (%q, %v), want (%q, %v)", tc.in, got, ok, tc.want, tc.wantValid)
		}
	}
}

func TestAcceleratorLabelValueSemanticEquals(t *testing.T) {
	eq := func(a, b string) bool {
		got, diags := NewAcceleratorLabelValue(a).StringSemanticEquals(context.Background(), NewAcceleratorLabelValue(b))
		if diags.HasError() {
			t.Fatalf("diags: %v", diags)
		}
		return got
	}
	if !eq("in(L4, A10G)", "in(A10G,L4)") {
		t.Error("a reordered set must be equal to its stored form")
	}
	if eq("in(A10G,  L4)", "in(A10G,L4)") {
		t.Error("a two-space spelling is malformed and must not equal the stored set")
	}
	if eq("in(L4, A10G)", "in(A10G,T4)") {
		t.Error("different sets must differ")
	}
	if eq("L4", "T4") {
		t.Error("different single models must differ")
	}
	if !eq("in(A10G,  L4)", "in(A10G,  L4)") {
		t.Error("identical strings are always equal")
	}
}

// Only ray.io/accelerator-type and ray.io/tpu-topology are allowed in required_labels, and the
// element type compares every value alike. This pins that the second key's values compare
// exactly, and that the allow-list has not grown: a new key means a per-key comparison is due.
func TestRequiredLabelsTPUTopologyComparedExactly(t *testing.T) {
	if len(allowedRequiredLabelKeys) != 2 {
		t.Fatalf("allowedRequiredLabelKeys has %d keys; the element-wise set comparison assumes only the accelerator and TPU topology keys", len(allowedRequiredLabelKeys))
	}
	for _, pair := range [][2]string{{"2x4", "4x2"}, {"2x2x4", "2x4x2"}} {
		got, _ := NewAcceleratorLabelValue(pair[0]).StringSemanticEquals(context.Background(), NewAcceleratorLabelValue(pair[1]))
		if got {
			t.Errorf("tpu-topology %q must differ from %q", pair[0], pair[1])
		}
	}
}

func TestSameAcceleratorLabel(t *testing.T) {
	tests := []struct {
		a, b string
		want bool
	}{
		{"in(L4, A10G)", "in(A10G,L4)", true},
		{"in(L4)", "L4", true}, // the backend stores in(X) as X
		{"L4", "in(L4)", true},
		{"in(TPU-V5E)", "TPU-V5E", true},
		{"in(L4)", "A10G", false},
		{"in( L4)", "L4", false}, // a space after ( is not valid: the name would hold a space
		{"in(L4 )", "L4", false},
		{"in()", "", false},
		{"in(A10G,  L4)", "in(A10G,L4)", false},
		{"L4", "L4", true},
		{"L4", "l4", false},
		{"in(A10G,L4)", "A10G", false},
		{"2x4", "4x2", false},
	}
	for _, tc := range tests {
		if got := sameAcceleratorLabel(tc.a, tc.b); got != tc.want {
			t.Errorf("sameAcceleratorLabel(%q, %q) = %v, want %v", tc.a, tc.b, got, tc.want)
		}
	}
}

// labelsNode is a node object with only instance_type and required_labels set.
func labelsNode(instanceType string, labels map[string]string) types.Object {
	attrs := map[string]attr.Value{}
	for name, typ := range nodeConfigAttrTypes() {
		switch typ := typ.(type) {
		case types.ObjectType:
			attrs[name] = types.ObjectNull(typ.AttrTypes)
		case types.MapType:
			attrs[name] = types.MapNull(typ.ElemType)
		case jsontypes.NormalizedType:
			attrs[name] = jsontypes.NewNormalizedNull()
		default:
			attrs[name] = types.StringNull()
		}
	}
	attrs["required_resources"] = types.ObjectNull(requiredResourcesAttrTypes())
	attrs["instance_type"] = types.StringValue(instanceType)
	if labels != nil {
		elems := map[string]attr.Value{}
		for k, v := range labels {
			elems[k] = NewAcceleratorLabelValue(v)
		}
		attrs["required_labels"] = types.MapValueMust(AcceleratorLabelType{}, elems)
	}
	return types.ObjectValueMust(nodeConfigAttrTypes(), attrs)
}

// labelsRespelled is the predicate that gates the plan-collapsing ModifyPlan: true only when a
// node's required_labels differ from state by an equivalent respelling of the accelerator set.
func TestLabelsRespelled(t *testing.T) {
	set := func(v string) map[string]string { return map[string]string{acceleratorKey: v} }
	tests := []struct {
		name       string
		cfg, state types.Object
		want       bool
	}{
		{"respelled set", labelsNode("g5", set("in(L4, A10G)")), labelsNode("g5", set("in(A10G,L4)")), true},
		{"single name against in(X)", labelsNode("g5", set("in(L4)")), labelsNode("g5", set("L4")), true},
		{"identical labels", labelsNode("g5", set("in(A10G,L4)")), labelsNode("g5", set("in(A10G,L4)")), false},
		{"different set", labelsNode("g5", set("in(L4, T4)")), labelsNode("g5", set("in(A10G,L4)")), false},
		{"malformed spelling", labelsNode("g5", set("in(A10G,  L4)")), labelsNode("g5", set("in(A10G,L4)")), false},
		{"different key set", labelsNode("g5", map[string]string{acceleratorKey: "in(L4, A10G)", "ray.io/tpu-topology": "2x4"}), labelsNode("g5", set("in(A10G,L4)")), false},
		{"another attribute differs, labels identical", labelsNode("g5", set("in(A10G,L4)")), labelsNode("g6", set("in(A10G,L4)")), false},
		{"null labels", labelsNode("g5", nil), labelsNode("g5", set("in(A10G,L4)")), false},
		{"null node", types.ObjectNull(nodeConfigAttrTypes()), labelsNode("g5", set("in(A10G,L4)")), false},
	}
	for _, tc := range tests {
		if got := labelsRespelled(tc.cfg, tc.state); got != tc.want {
			t.Errorf("%s: labelsRespelled = %v, want %v", tc.name, got, tc.want)
		}
	}
}

// respelledRequiredLabels walks head_node, worker_nodes and additional_resources nodes.
func TestRespelledRequiredLabelsWalksEveryNode(t *testing.T) {
	ctx := context.Background()
	r := &ComputeConfigResource{}
	var schemaResp resource.SchemaResponse
	r.Schema(ctx, resource.SchemaRequest{}, &schemaResp)
	sch := schemaResp.Schema
	stored, respelled := map[string]string{acceleratorKey: "in(A10G,L4)"}, map[string]string{acceleratorKey: "in(L4, A10G)"}

	blank := func() tftypes.Value {
		attrs := map[string]tftypes.Value{}
		for name, typ := range sch.Type().TerraformType(ctx).(tftypes.Object).AttributeTypes {
			attrs[name] = tftypes.NewValue(typ, nil)
		}
		return tftypes.NewValue(sch.Type().TerraformType(ctx), attrs)
	}
	workerFor := func(labels map[string]string) types.Object {
		attrs := labelsNode("g5", labels).Attributes()
		w := map[string]attr.Value{}
		for k, v := range attrs {
			w[k] = v
		}
		w["name"], w["min_nodes"], w["max_nodes"], w["market_type"] = types.StringValue("w"), types.Int64Value(0), types.Int64Value(1), types.StringNull()
		return types.ObjectValueMust(workerNodeConfigAttrTypes(), w)
	}
	build := func(head, worker, addHead map[string]string) (tfsdk.Config, tfsdk.State) {
		mk := func() tfsdk.State {
			st := tfsdk.State{Schema: sch, Raw: blank()}
			if d := st.SetAttribute(ctx, path.Root("head_node"), labelsNode("m5", head)); d.HasError() {
				t.Fatalf("head: %v", d)
			}
			wl := types.ListValueMust(types.ObjectType{AttrTypes: workerNodeConfigAttrTypes()}, []attr.Value{workerFor(worker)})
			if d := st.SetAttribute(ctx, path.Root("worker_nodes"), wl); d.HasError() {
				t.Fatalf("workers: %v", d)
			}
			entry := map[string]attr.Value{}
			for k, typ := range additionalResourceAttrTypes() {
				entry[k] = zeroOf(typ)
			}
			entry["head_node"] = labelsNode("m5", addHead)
			entry["worker_nodes"] = types.ListNull(types.ObjectType{AttrTypes: workerNodeConfigAttrTypes()})
			al := types.ListValueMust(types.ObjectType{AttrTypes: additionalResourceAttrTypes()}, []attr.Value{types.ObjectValueMust(additionalResourceAttrTypes(), entry)})
			if d := st.SetAttribute(ctx, path.Root("additional_resources"), al); d.HasError() {
				t.Fatalf("additional: %v", d)
			}
			return st
		}
		return tfsdk.Config{Schema: sch, Raw: mk().Raw}, mk()
	}
	mkPair := func(cfgHead, cfgWorker, cfgAdd, stHead, stWorker, stAdd map[string]string) bool {
		cfg, _ := build(cfgHead, cfgWorker, cfgAdd)
		_, st := build(stHead, stWorker, stAdd)
		return respelledRequiredLabels(ctx, cfg, st)
	}
	if mkPair(stored, stored, stored, stored, stored, stored) {
		t.Error("no label difference must be false")
	}
	if !mkPair(respelled, stored, stored, stored, stored, stored) {
		t.Error("a respelled head_node set must be true")
	}
	if !mkPair(stored, respelled, stored, stored, stored, stored) {
		t.Error("a respelled worker_nodes set must be true")
	}
	if !mkPair(stored, stored, respelled, stored, stored, stored) {
		t.Error("a respelled additional_resources head set must be true")
	}
	if mkPair(map[string]string{acceleratorKey: "in(L4,T4)"}, stored, stored, stored, stored, stored) {
		t.Error("a different set must be false")
	}
}

// zeroOf returns a value of the given type to hand to nullValueOf.
func zeroOf(typ attr.Type) attr.Value {
	switch typ := typ.(type) {
	case types.ObjectType:
		return types.ObjectNull(typ.AttrTypes)
	case types.MapType:
		return types.MapNull(typ.ElemType)
	case types.ListType:
		return types.ListNull(typ.ElemType)
	case basetypes.BoolType:
		return types.BoolNull()
	case jsontypes.NormalizedType:
		return jsontypes.NewNormalizedNull()
	default:
		return types.StringNull()
	}
}
