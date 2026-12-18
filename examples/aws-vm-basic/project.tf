# Anyscale Project Example
# This demonstrates creating projects with different configurations

# Basic project without collaborators
resource "anyscale_project" "basic" {
  name        = "${var.cloud_name}-basic-project"
  cloud_id    = anyscale_cloud.primary.id
  description = "Basic project for testing and development"
}

# Project access is not managed here. In an organization converted to role
# bindings, grant a role on this project with anyscale_iam_role_grant, or
# manage every binding on it with anyscale_iam_role_binding (see the RBAC
# guide). Otherwise manage project collaborators through the Anyscale console
# or API. The data source below reads the project without managing access.

# Data source example: Look up a project by name
data "anyscale_project" "basic_lookup" {
  name     = anyscale_project.basic.name
  cloud_id = anyscale_cloud.primary.id

  depends_on = [anyscale_project.basic]
}

# Data source example: List all projects in this cloud
data "anyscale_projects" "all_in_cloud" {
  cloud_id         = anyscale_cloud.primary.id
  include_defaults = false

  depends_on = [anyscale_project.basic]
}
