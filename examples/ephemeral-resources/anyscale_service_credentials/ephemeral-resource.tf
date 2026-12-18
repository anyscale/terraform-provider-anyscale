# Fetches live authentication credentials for a running
# anyscale_service without ever writing them to Terraform state or plan
# output; the value is fetched fresh every time this configuration runs.
# auth_token and secondary_auth_token are null when the service does not
# have bearer authentication enabled; secondary_auth_token is otherwise
# null except during a token rotation.
#
# Terraform accepts an ephemeral value in a provider block or a
# provisioner, and nowhere that is saved. This example passes it to a
# provisioner; see
# https://developer.hashicorp.com/terraform/language/manage-sensitive-data
# for the other places, including write-only arguments, which need
# Terraform 1.11.
ephemeral "anyscale_service_credentials" "example" {
  service_id = "service2_abc123"
}

# Calls the service with its own token. The token and the service URL
# arrive as environment variables of this one command: Terraform never
# saves a provisioner's configuration, so neither value reaches the
# console, the plan or the state file. A token the service rejects fails
# the apply. Replace the request with your own.
resource "terraform_data" "call_service" {
  provisioner "local-exec" {
    command = <<-EOT
      curl --fail --silent --show-error --output /dev/null \
        --header "Authorization: Bearer $SERVICE_TOKEN" \
        "$SERVICE_URL/"
    EOT

    environment = {
      SERVICE_TOKEN = (
        ephemeral.anyscale_service_credentials.example.auth_token
      )
      SERVICE_URL = (
        ephemeral.anyscale_service_credentials.example.base_url
      )
    }
  }
}
