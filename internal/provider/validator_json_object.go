package provider

import (
	"context"
	"encoding/json"

	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
)

// jsonObjectValidator requires a JSON string to decode to a JSON object. It
// pairs with jsontypes.NormalizedType, which rejects malformed JSON but accepts
// any JSON value, arrays and null included. Malformed JSON is left to the
// custom type so one bad value does not report two errors.
type jsonObjectValidator struct{}

func (v jsonObjectValidator) Description(_ context.Context) string {
	return "value must be a JSON object"
}

func (v jsonObjectValidator) MarkdownDescription(ctx context.Context) string {
	return v.Description(ctx)
}

func (v jsonObjectValidator) ValidateString(_ context.Context, req validator.StringRequest, resp *validator.StringResponse) {
	if req.ConfigValue.IsNull() || req.ConfigValue.IsUnknown() {
		return
	}
	raw := []byte(req.ConfigValue.ValueString())
	if !json.Valid(raw) {
		return
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(raw, &obj); err != nil || obj == nil {
		resp.Diagnostics.AddAttributeError(req.Path, "Expected a JSON Object",
			"This value must be a JSON object, for example jsonencode({...}). Arrays, strings, numbers, booleans and null are not accepted.")
	}
}
