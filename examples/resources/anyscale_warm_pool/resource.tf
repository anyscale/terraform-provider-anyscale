# Keeps g5.xlarge hosts ready in the cloud. A node group starts on one
# by naming the pool in its warm_pool field and setting the same
# instance_type.
resource "anyscale_warm_pool" "gpu" {
  cloud_id      = anyscale_cloud.main.id
  name          = "gpu-pool"
  instance_type = "g5.xlarge"

  # Terminate a host after 10 minutes with no node.
  idle_timeout_seconds = 600
}
