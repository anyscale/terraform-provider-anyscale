# --- anyscale_warm_pool (Cloud A's VM deployment) -----------------------------------------------
# Keeps idle worker hosts for reuse. Nothing is pre-warmed: a pool holds no hosts until a node that
# names it ends, and cc_a_default's worker group names this one in compute_config.tf. cc_a_default
# never launches here, so the pool stays empty and costs nothing.

resource "anyscale_warm_pool" "a_workers" {
  cloud_id = anyscale_cloud_resource.a_vm.cloud_id
  # Cloud A has more than one deployment, and only the VM one can hold a pool.
  cloud_resource = anyscale_cloud_resource.a_vm.name
  # Pool names allow only lowercase letters, digits and hyphens. lower() covers a mixed-case
  # name_prefix without constraining it for every other resource name in this example.
  name          = "${lower(var.name_prefix)}-workers"
  instance_type = var.worker_instance_type

  # How long an idle host is kept before it is terminated. 600 is the default, in seconds.
  idle_timeout_seconds = 600
}
