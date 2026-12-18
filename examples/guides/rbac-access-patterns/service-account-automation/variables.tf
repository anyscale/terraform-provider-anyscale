variable "cloud_name" {
  description = "Name of the existing cloud the automation deploys into"
  type        = string
}

variable "project_name" {
  description = "Name of the existing project the automation runs jobs in"
  type        = string
}

variable "service_account_email" {
  description = "Email of the existing service account to grant roles to"
  type        = string
}
