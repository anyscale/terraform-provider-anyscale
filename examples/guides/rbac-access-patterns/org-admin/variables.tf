variable "admin_emails" {
  description = "Emails of accepted organization members who administer the organization"
  type        = list(string)
}

variable "group_name" {
  description = "Name for the organization administrator group this example creates"
  type        = string
  default     = "org-admins"
}
