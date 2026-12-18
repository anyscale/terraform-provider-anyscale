variable "cloud_name" {
  description = "Name of the existing cloud the teams share"
  type        = string
}

variable "platform_emails" {
  description = "Emails of accepted members who manage the shared cloud"
  type        = list(string)
}

variable "app_emails" {
  description = "Emails of accepted members who work in the application project"
  type        = list(string)
}

variable "app_project_name" {
  description = "Name for the application project this example creates"
  type        = string
  default     = "application"
}
