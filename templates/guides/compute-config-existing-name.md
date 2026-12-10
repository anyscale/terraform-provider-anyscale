---
page_title: "Compute Config: Adopting an Existing Name"
subcategory: "Concepts & Reference"
description: |-
  How to manage a compute config that already exists, now that creating under an existing name is refused: import it, edit it, apply.
---

# Compute Config: Adopting an Existing Name

`anyscale_compute_config` no longer adopts an existing config when you create one under a name that
is already in use in the cloud. Earlier versions did: the create call added a new version to the
existing config and Terraform began managing it. Now the apply fails with "Compute Config Already
Exists", so a config that was created by the CLI, the console or another state is never taken over
by accident.

## Who is affected

You are affected if a configuration or state relied on that adoption:

- A `resource "anyscale_compute_config"` whose `name` and `cloud_id` match a config that already
  exists, applied from empty state (a new workspace, a new state file, or after `terraform state rm`).
- A module applied by more than one state, each declaring the same name in the same cloud.

Existing state is not touched: a resource already in state keeps planning and applying as before, and
editing it still publishes a new version.

## Manage an existing config: import it

Import the latest version of the config, then edit and apply.

1. Find the latest version's `config_id` (for example `cpt_abc123`), or its `name:version`, with the
   [`anyscale_compute_config`](../data-sources/compute_config.md) data source or
   `anyscale compute-config get <name>`.
2. Import it, with the command or an `import` block:

   ```shell
   terraform import anyscale_compute_config.example cpt_abc123
   ```

   ```terraform
   import {
     to = anyscale_compute_config.example
     id = "cpt_abc123"
   }
   ```

3. Edit the configuration to the values you want and apply. The apply publishes the next version of
   the same config (version N+1, same `name`); the previous versions stay in the history.

Import binds to the exact version you give it, not to the latest one, so import the latest:
importing an older version and applying publishes a new latest version built from your
configuration, so changes made in the newer versions no longer take effect. See [Importing an
existing compute config](./compute-config.md#importing-an-existing-compute-config) for the
import IDs and what import recovers.

## Destroying the config archives every version

Destroy and replace archive the whole config, not just the version Terraform tracks: every version
under that name, including ones created outside Terraform, is archived together. An archived config
keeps its name, so the name cannot be reused. If you only want Terraform to stop managing the config,
run `terraform state rm anyscale_compute_config.example` instead of destroying it.

## Or choose a new name

If you want a separate config rather than a new version of the existing one, give the resource a name
that is not in use in that cloud. Changing `name` on a resource already in state replaces it, which
archives the old config; see [Renaming a compute
config](./compute-config.md#renaming-a-compute-config-or-changing-its-cloud).
