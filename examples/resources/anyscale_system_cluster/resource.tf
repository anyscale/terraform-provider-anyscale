# Enable and start this cloud's System Cluster (task/actor observability
# dashboards). Creating this resource waits until it reaches Running.
# Later applies do not restart a terminated cluster; use `terraform
# apply -replace` for that.
resource "anyscale_system_cluster" "primary" {
  cloud_id = "cld_abc123"
}

# Destroying this resource turns the cloud's System Cluster off and
# terminates it. To leave it running instead, set
# terminate_on_destroy = false.

output "system_cluster_state" {
  value       = anyscale_system_cluster.primary.state
  description = "Current status (e.g. Running, StartingUp, Terminated)"
}

output "system_cluster_workload_service_url" {
  value       = anyscale_system_cluster.primary.workload_service_url
  description = "URL the observability dashboards use for this cluster"
}
