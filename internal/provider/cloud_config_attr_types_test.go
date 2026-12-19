package provider

import (
	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

// azureConfigAttrTypes is the live azure_config attribute set. Only tests use
// it, to build a null Object for fixtures.
func azureConfigAttrTypes() map[string]attr.Type {
	return map[string]attr.Type{
		"tenant_id": types.StringType,
	}
}
