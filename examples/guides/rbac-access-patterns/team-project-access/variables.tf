variable "cloud_name" {
  description = "Name of an existing Anyscale cloud the team works in"
  type        = string
}

variable "project_name" {
  description = "Name for the project this example creates"
  type        = string
  default     = "ml-platform-shared"
}

variable "team_emails" {
  description = "Emails of accepted organization members to put in the team group"
  type        = list(string)
}
