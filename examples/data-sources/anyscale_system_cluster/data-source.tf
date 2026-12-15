# Read-only lookup of a cloud's System Cluster status. If none has
# been created, the attributes are null instead of an error.
data "anyscale_system_cluster" "primary" {
  cloud_id = "cld_abc123"
}

output "system_cluster_state" {
  value       = data.anyscale_system_cluster.primary.state
  description = "Current status, or null if never created"
}
