# The organization the provider's token is connected to - takes no
# arguments
data "anyscale_organization" "current" {}

output "organization_id" {
  value       = data.anyscale_organization.current.id
  description = "ID of the connected organization"
}

output "organization_default_cloud_id" {
  value       = data.anyscale_organization.current.default_cloud_id
  description = "Default cloud ID, if one is configured"
}

# `uses_role_bindings` is true when the organization uses role bindings
# and false when not; it is null when the state cannot be read. Test it
# with a conditional: a null in `uses_role_bindings ? a : b` stops the
# plan, which is why that form is recommended. Comparisons with a null
# are always false: `== false` makes an unreadable state look converted;
# `== true` and `coalesce(uses_role_bindings, false)` make it look
# unconverted.
output "organization_access_model" {
  value = data.anyscale_organization.current.uses_role_bindings ? (
    "role bindings"
  ) : "not role bindings"
  description = "The organization's access model"
}
