variable "cloud_id" {
  type        = string
  description = "ID of an AWS or GCP cloud that runs on VMs."
}

# Keeps g5.xlarge hosts ready in the cloud. A compute config refers
# to the pool by its name.
resource "anyscale_warm_pool" "gpu" {
  cloud_id      = var.cloud_id
  name          = "gpu-pool"
  instance_type = "g5.xlarge"

  # Terminate a host after 10 minutes with no node.
  idle_timeout_seconds = 600
}
