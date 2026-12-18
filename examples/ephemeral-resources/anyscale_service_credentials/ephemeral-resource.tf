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
# arrive as environment variables of this one command; Terraform does
# not save a provisioner's configuration. The token reaches curl on
# stdin because an argument would be visible in the process list while
# the request runs. The request prints nothing; a token the service
# rejects fails the apply. Replace it with your own call.
resource "terraform_data" "call_service" {
  provisioner "local-exec" {
    command = <<-EOT
      printf 'header = "Authorization: Bearer %s"\n' \
        "$SERVICE_TOKEN" |
        curl --config - --fail --silent --show-error \
          --output /dev/null "$SERVICE_URL/"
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
