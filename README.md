# Terraform provider for Anyscale (Beta)

[AWS tutorial](https://registry.terraform.io/providers/anyscale/anyscale/latest/docs/guides/create-a-vm-cloud) | [GCP tutorial](https://registry.terraform.io/providers/anyscale/anyscale/latest/docs/guides/create-a-vm-cloud-gcp) | [Kubernetes tutorial](https://registry.terraform.io/providers/anyscale/anyscale/latest/docs/guides/create-a-kubernetes-cloud) | [End-to-end tutorial](https://registry.terraform.io/providers/anyscale/anyscale/latest/docs/guides/kitchen-sink-tour) | [Authentication](#authentication) | [Access control](https://registry.terraform.io/providers/anyscale/anyscale/latest/docs/guides/rbac) | [Changelog](CHANGELOG.md) | [Contributing](CONTRIBUTING.md)

[![Release][badge-release]](https://registry.terraform.io/providers/anyscale/anyscale/latest)
[![Build Status][badge-build]][build-status]
[![Terraform Version][badge-terraform]](https://github.com/hashicorp/terraform/releases)
[![Downloads][badge-downloads]](https://registry.terraform.io/providers/anyscale/anyscale/latest)

> [!WARNING]
> ## Beta / Use at Your Own Risk
>
> This Terraform provider is currently in **beta** and is intended for
> **evaluation, experimentation, and early feedback**.
>
> **Do not rely on this provider for production infrastructure.**
>
> Expect:
>
> - Breaking changes between releases
> - Incomplete API coverage
> - Missing features and documentation
> - Bugs that may result in failed or partial infrastructure changes
> - State compatibility changes without notice
>
> Use this provider **at your own risk**.

A Terraform provider for managing Anyscale resources using the Anyscale API v2.

This provider is currently in **beta**. APIs, resource schemas, behavior,
and Terraform state compatibility may change before the first stable release.

We welcome bug reports and feedback as the provider evolves toward a stable v1.0 release.

This beta provider requires Terraform v1.10 or newer.

```hcl
terraform {
  required_providers {
    anyscale = {
      source = "anyscale/anyscale"
    }
  }
}

provider "anyscale" {
  # Optional: defaults to https://console.anyscale.com
  # api_url = "https://console.anyscale.com"

  # Optional: token can be set here, via ANYSCALE_CLI_TOKEN env var,
  # or read from ~/.anyscale/credentials.json
  # token = "your-token-here"
}
```

## Current Beta Capabilities

- Currently supported resources:
  - Anyscale Clouds with the all-in-one deployment pattern (embedded resource configuration)
  - Cloud resource deployments with the multi-resource cloud pattern
  - Compute configurations
  - Container images (build from a Containerfile, or register existing images from a registry)
  - Services (deploy Ray Serve applications and roll out new versions)
  - Runtime environment packages (package a local directory for a service's working_dir)
  - Projects
  - Organization default cloud (sets which cloud is the organization default)
  - System Cluster (enables and starts a cloud's System Cluster)
  - Cloud access (authoritative cloud membership, deny roles, and project roles)
  - Cloud IAM mapping (dataplane IAM mapping rules for a cloud deployment)
  - Organization invitations
  - Organization users (invites new people or adopts existing members; membership only)
  - Organization user roles (grants an organization-level role, with optional container-image deny roles)
  - User groups and their membership (Beta)
  - Role bindings (grant a role to a group or user on an organization, cloud or project; Beta)
  - Anyscale Scheduler configuration (resource flavors, resource queues, scheduling rules, and the
    policy for retiring and replacing managed machines)
- Currently supported data sources:
  - Clouds (single lookup and list/filter)
  - Projects (single lookup and list/filter)
  - Compute configurations
  - Container images (single lookup and list/filter)
  - Services (single lookup and list/filter)
  - The current authenticated user and their connected organization
  - Organization users (single lookup and list/filter)
  - User groups (single lookup and list/filter; Beta)
  - Roles (built-in and organization roles, for use with role bindings; Beta)
  - System Cluster status
  - Cloud IAM mapping
  - Anyscale Scheduler configuration
- Currently supported ephemeral resources:
  - Service credentials (live service authentication token, never stored in state)
- **Automatic Detection**: Cloud provider is detected from configuration blocks; region is inferred only from AWS `subnet_ids_to_az`
- **Flexible Authentication**: Environment variable, credentials file, or provider configuration

## Current Limitations

This provider is under active development. Not all Anyscale APIs and
resources are currently supported.

Current limitations include:

- Incomplete API coverage
- Resource schemas may change
- Import support may be incomplete
- Documentation is still being expanded
- Breaking changes may occur between releases

## Authentication

The provider supports three methods of authentication checked in the following order:

1. **Provider Configuration**: Set `token` in the provider block
2. **Environment Variable**: Set `ANYSCALE_CLI_TOKEN` with your API token
3. **Credentials File**: Store your token in `~/.anyscale/credentials.json`


## Installation

### Development build

```bash
go mod download
make build
```

For local development, configure Terraform to use your local build with `~/.terraformrc`:

```hcl
provider_installation {
  dev_overrides {
    "anyscale/anyscale" = "/path/to/terraform-provider-anyscale"
  }
  direct {}
}
```

**Note**: When using `dev_overrides`, Terraform uses your local binary instead of downloading from registry.

## Usage

### Provider Configuration

```hcl
terraform {
  required_providers {
    anyscale = {
      source = "anyscale/anyscale"
    }
  }
}

provider "anyscale" {
  # Optional: defaults to https://console.anyscale.com
  # api_url = "https://console.anyscale.com"

  # Optional: token can be set here, via ANYSCALE_CLI_TOKEN env var,
  # or read from ~/.anyscale/credentials.json
  # token = "your-token-here"
}
```

## Examples

> [!NOTE]
> These examples demonstrate provider functionality during beta. They are
> not production reference architectures.

See the [`examples/`](examples/) directory for complete, working examples:

- **AWS VM**: [`examples/aws-vm-basic/`](examples/aws-vm-basic/) - Basic AWS VM cloud with compute config examples
- **GCP VM**: [`examples/gcp-vm-basic/`](examples/gcp-vm-basic/) - Basic GCP VM cloud with compute config examples
- **AWS EKS**: [`examples/aws-eks-basic/`](examples/aws-eks-basic/) - AWS EKS Kubernetes cloud
- **GCP GKE**: [`examples/gcp-gke-basic/`](examples/gcp-gke-basic/) - GCP GKE Kubernetes cloud
- **Azure AKS**: [`examples/azure-aks-basic/`](examples/azure-aks-basic/) - Azure AKS Kubernetes cloud (schema-validated only - see the example's README for status)
- **Multi-Resource Cloud**: [`examples/aws-vm-basic-resource/`](examples/aws-vm-basic-resource/) - Empty cloud with separate resource deployment
- **Kitchen Sink**: [`examples/kitchen-sink/`](examples/kitchen-sink/) - Comprehensive multi-cloud build mixing VM and EKS resources on one cloud, plus a representative subset of the provider's resources and data sources

## Versioning

Until the provider reaches a 1.0 release:

- Any release prior to v1.0 may include breaking changes without a major version bump.
- Resource schemas may change.
- Terraform state migrations may be required.

### Minor vs. patch releases

Within the 0.x line, the version bump follows mechanically from the changelog fragment types a release
contains (see [`.changelog/`](.changelog/)), not a case-by-case severity judgment:

- A release with at least one `breaking-change` fragment is a **minor** bump. `breaking-change` covers
  anything that forces an existing configuration to be edited, produces a plan diff that did not exist
  before, or replaces a resource that previously updated in place — regardless of how safe, small, or
  clearly-deserved the underlying fix is.
- A release with no `breaking-change` fragments (only `added`, `fixed`, `deprecated`, or similar) is a
  **patch** bump.

For example, renaming a broken attribute that never worked, or adding `RequiresReplace` to stop a
silent orphaned-resource bug, both still count as `breaking-change` and therefore ship as minor: the
fragment type tracks the effect on existing configurations, not whether the change was a bug fix.

## Feedback

Bug reports, feature requests, and pull requests are welcome.

Please include:

- Terraform version
- Provider version
- Cloud provider
- Example configuration
- Relevant logs

## Development

### Building

```bash
make build
```

### Project structure

```
├── main.go                    # Provider entry point
├── internal/provider/         # Provider implementation
├── examples/                  # Example configurations
└── docs/                      # Generated documentation
```

## Testing

```bash
# Unit tests
make test

# Acceptance tests (requires AWS credentials)
make testacc

# Specific scenario test
make test-aws-vm-basic
```

## Contributing

See [`CONTRIBUTING.md`](CONTRIBUTING.md) for the PR workflow, including the changelog fragment
each PR needs.

## License

[Mozilla Public License 2.0](LICENSE)

[badge-release]: https://img.shields.io/github/v/release/anyscale/terraform-provider-anyscale.svg?style=for-the-badge&labelColor=0066FF&color=CCE0FF
[badge-build]: https://img.shields.io/github/actions/workflow/status/anyscale/terraform-provider-anyscale/ci.yml?style=for-the-badge&branch=main
[badge-terraform]: https://img.shields.io/badge/terraform-1.10+%20-623CE4.svg?logo=terraform&style=for-the-badge&labelColor=DDDDDD
[badge-downloads]: https://img.shields.io/badge/dynamic/json?url=https%3A%2F%2Fregistry.terraform.io%2Fv1%2Fproviders%2Fanyscale%2Fanyscale&query=%24.downloads&label=downloads&style=for-the-badge&labelColor=0066FF&color=CCE0FF
[build-status]: https://github.com/anyscale/terraform-provider-anyscale/actions
