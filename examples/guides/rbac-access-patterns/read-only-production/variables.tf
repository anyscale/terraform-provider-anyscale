variable "cloud_name" {
  description = "Name of the cloud that holds the production project"
  type        = string
}

variable "production_project_name" {
  description = "Name of the existing production project to give read-only access to"
  type        = string
}

variable "analyst_emails" {
  description = "Emails of accepted organization members to put in the analysts group"
  type        = list(string)
}
