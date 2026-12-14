package provider

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/hashicorp/terraform-plugin-framework-validators/float64validator"
	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-framework/types/basetypes"
)

// ray_gcs_external_storage_config and tracing_config are per-version settings sent on every
// deploy and never read back (docs/decisions/service-gcs-tracing): the stored value is a
// derivation result, so state holds exactly what the configuration says.

var serviceRayGCSAttrTypes = map[string]attr.Type{
	"enable":                 types.BoolType,
	"address":                types.StringType,
	"redis_certificate_path": types.StringType,
}

var serviceTracingAttrTypes = map[string]attr.Type{
	"enabled":              types.BoolType,
	"sampling_ratio":       types.Float64Type,
	"exporter_import_path": types.StringType,
}

type serviceRayGCSModel struct {
	Enable               types.Bool   `tfsdk:"enable"`
	Address              types.String `tfsdk:"address"`
	RedisCertificatePath types.String `tfsdk:"redis_certificate_path"`
}

type serviceTracingModel struct {
	Enabled            types.Bool    `tfsdk:"enabled"`
	SamplingRatio      types.Float64 `tfsdk:"sampling_ratio"`
	ExporterImportPath types.String  `tfsdk:"exporter_import_path"`
}

func serviceRayGCSSchemaAttribute() schema.Attribute {
	return schema.SingleNestedAttribute{
		Optional: true,
		MarkdownDescription: "Fault tolerance, which needs Redis. Unset, Anyscale's default applies: on where the cloud has Redis registered. " +
			"Set `address` for your own Redis. " +
			"Not refreshed, so state shows what you set. Removing either setting takes effect on the next `ROLLOUT`; an `IN_PLACE` deploy keeps what is running. " +
			"See [Fault tolerance and tracing](../guides/services.md#fault-tolerance-and-tracing).",
		Attributes: map[string]schema.Attribute{
			"enable": schema.BoolAttribute{
				Optional:            true,
				MarkdownDescription: "`false` turns fault tolerance off. Omit to leave it on.",
			},
			"address": schema.StringAttribute{
				Optional:            true,
				MarkdownDescription: "Redis address. Omit to use the cloud's registered Redis.",
			},
			"redis_certificate_path": schema.StringAttribute{
				Optional:            true,
				MarkdownDescription: "Path to the TLS certificate on the head node. Omit for Anyscale's default.",
			},
		},
	}
}

func serviceTracingSchemaAttribute() schema.Attribute {
	return schema.SingleNestedAttribute{
		Optional: true,
		MarkdownDescription: "Tracing for the Serve application. Unset, tracing is off. " +
			"Not refreshed, so state shows what you set. Removing either setting takes effect on the next `ROLLOUT`; an `IN_PLACE` deploy keeps what is running. " +
			"See [Fault tolerance and tracing](../guides/services.md#fault-tolerance-and-tracing).",
		Attributes: map[string]schema.Attribute{
			"enabled": schema.BoolAttribute{
				Optional:            true,
				MarkdownDescription: "`false` turns tracing off. Omit to leave it on.",
			},
			"sampling_ratio": schema.Float64Attribute{
				Optional:            true,
				MarkdownDescription: "Share of traces recorded and exported, 0 to 1. Omit for 1.",
				Validators:          []validator.Float64{float64validator.Between(0, 1)},
			},
			"exporter_import_path": schema.StringAttribute{
				Optional:            true,
				MarkdownDescription: "Exporter function as `module.submodule:function`. Omit to export to the Serve logs.",
			},
		},
	}
}

// serviceRayGCSRequest returns the wire object for a configured ray_gcs_external_storage_config,
// or nil when it is unset. Only set fields are sent, so an omitted `enable` keeps the backend's
// default (true) exactly as the CLI does.
func serviceRayGCSRequest(ctx context.Context, obj types.Object) (json.RawMessage, error) {
	if obj.IsNull() || obj.IsUnknown() {
		return nil, nil
	}
	var m serviceRayGCSModel
	if diags := obj.As(ctx, &m, basetypes.ObjectAsOptions{}); diags.HasError() {
		return nil, fmt.Errorf("invalid ray_gcs_external_storage_config: %v", diags)
	}
	out := map[string]any{}
	if !m.Enable.IsNull() && !m.Enable.IsUnknown() {
		out["enable"] = m.Enable.ValueBool()
	}
	if !m.Address.IsNull() && !m.Address.IsUnknown() {
		out["address"] = m.Address.ValueString()
	}
	if !m.RedisCertificatePath.IsNull() && !m.RedisCertificatePath.IsUnknown() {
		out["redis_certificate_path"] = m.RedisCertificatePath.ValueString()
	}
	return json.Marshal(out)
}

// serviceTracingRequest is serviceRayGCSRequest's counterpart for tracing_config.
func serviceTracingRequest(ctx context.Context, obj types.Object) (json.RawMessage, error) {
	if obj.IsNull() || obj.IsUnknown() {
		return nil, nil
	}
	var m serviceTracingModel
	if diags := obj.As(ctx, &m, basetypes.ObjectAsOptions{}); diags.HasError() {
		return nil, fmt.Errorf("invalid tracing_config: %v", diags)
	}
	out := map[string]any{}
	if !m.Enabled.IsNull() && !m.Enabled.IsUnknown() {
		out["enabled"] = m.Enabled.ValueBool()
	}
	if !m.SamplingRatio.IsNull() && !m.SamplingRatio.IsUnknown() {
		out["sampling_ratio"] = m.SamplingRatio.ValueFloat64()
	}
	if !m.ExporterImportPath.IsNull() && !m.ExporterImportPath.IsUnknown() {
		out["exporter_import_path"] = m.ExporterImportPath.ValueString()
	}
	return json.Marshal(out)
}

// serviceGCSTracingChanged reports whether either setting differs between plan and state. Any
// difference is a deploy: a set value is sent, and a removed one rolls out without the key.
func serviceGCSTracingChanged(plan, state *ServiceResourceModel) bool {
	return !plan.RayGCSExternalStorageConfig.Equal(state.RayGCSExternalStorageConfig) ||
		!plan.TracingConfig.Equal(state.TracingConfig)
}
