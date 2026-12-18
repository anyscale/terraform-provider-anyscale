terraform {
  required_version = ">= 1.10"

  required_providers {
    anyscale = {
      source = "anyscale/anyscale"
    }
  }
}

# Credentials come from ANYSCALE_CLI_TOKEN or
# ~/.anyscale/credentials.json (run `anyscale login`). The token decides
# which organization this configuration changes.
provider "anyscale" {}
