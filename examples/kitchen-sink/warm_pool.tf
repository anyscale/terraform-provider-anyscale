# --- anyscale_warm_pool (Cloud A's VM deployment) -----------------------------------------------
# Keeps idle worker hosts for reuse. Nothing is pre-warmed: a pool holds no hosts until a node that
# names it ends, and cc_a_default's worker group names this one in compute_config.tf. cc_a_default
# never launches here, so the pool stays empty and costs nothing.

resource "anyscale_warm_pool" "a_workers" {
  cloud_id = anyscale_cloud_resource.a_vm.cloud_id
  # Cloud A has more than one deployment, and only the VM one can hold a pool.
  cloud_resource = anyscale_cloud_resource.a_vm.name
  # Pool names allow only lowercase letters, digits and hyphens, and this one is the lowercased
  # name_prefix plus "-workers". lower() handles case; the precondition below catches a name_prefix
  # with other characters or one too long. It deliberately does not validate name_prefix itself,
  # which would constrain every other resource name in this example.
  name          = "${lower(var.name_prefix)}-workers"
  instance_type = var.worker_instance_type

  lifecycle {
    precondition {
      condition     = can(regex("^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$", "${lower(var.name_prefix)}-workers"))
      error_message = "The warm pool name is the lowercased name_prefix plus -workers, and must be up to 63 lowercase letters, digits and hyphens, starting and ending with a letter or digit, so name_prefix must be at most 55 characters and contain only letters, digits and hyphens."
    }
  }

  # How long an idle host is kept before it is terminated. 600 is the default, in seconds.
  idle_timeout_seconds = 600
}
