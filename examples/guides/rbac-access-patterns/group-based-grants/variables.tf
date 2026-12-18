variable "cloud_name" {
  description = "Name of the cloud that holds every project in project_names"
  type        = string
}

variable "project_names" {
  description = "Names of existing projects the team may write in"
  type        = list(string)
}

variable "team_emails" {
  description = "Emails of accepted organization members to put in the team group"
  type        = list(string)
}

variable "group_name" {
  description = "Name for the team group this example creates"
  type        = string
  default     = "data-science"
}
