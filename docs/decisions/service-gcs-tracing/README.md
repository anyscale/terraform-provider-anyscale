# Design: `anyscale_service` `ray_gcs_external_storage_config` and `tracing_config`

**Status: built. Gate 1 closed (real API, static test cloud). Gate 2 is
`TestAccServiceResource_GcsTracingWriteThroughRealAPIResource`; mock tests in
`internal/acctest/resource_service_gcs_tracing_acc_test.go`.**
Builds on `service-inputs-parity` and `service-rollout-outcome`. Product monorepo read-only.

## Decision

Two Optional single-nested attributes, mirroring the API model and the CLI service YAML keys:

- `ray_gcs_external_storage_config { enable, address, redis_certificate_path }`
- `tracing_config { enabled, sampling_ratio, exporter_import_path }`

All nested fields are Optional, none Computed. **State equals configuration; nothing is read back.**

| Deploy | Attribute set | Attribute unset |
|---|---|---|
| ROLLOUT, create, restart | sent as written (only the keys set) | key **omitted**: Anyscale's default applies. Never `{"enable": false}` |
| IN_PLACE | sent as written | live primary value resent (`{"enable": false}` when live GCS is null) |

The IN_PLACE carry is `carryLiveServiceConfigForInPlace`: the backend refuses an in-place upgrade
whose non-ray-serve config differs from the live version's. Adding or changing a setting under
IN_PLACE is rejected at plan time with the other frozen fields (`serviceInPlaceFrozenChanges`);
removing a setting is not, because IN_PLACE then keeps the live value. The backend refuses the
same change itself ("non-ray-serve config has been altered", Gate 1).

## Why there is no read-back

The stored config is a derivation result (`generate_cluster_gcs_external_storage_dict`,
`md5_static_hash`), not the input:

- `null` is returned both for `enable = false` and for "enabled, but the cloud has no Redis".
- A Redis-derived address fills the same slot as a custom one.
- A custom address comes back with a backend-filled `redis_certificate_path` and `enable: true`.

So a read-back diffs against any realistic configuration and cannot tell "turned off" from
"default, no Redis". The attributes are documented as not refreshed; drift is not detected.

## Gate 1: wire shapes (real API)

Logged by `TestAccServiceResource_GCSFTShapeProbeRealAPIResource` (acctest-resource shard,
cloud with no Redis registered). Each row is the API's `primary_version` for a PUT `/apply`:

| Sent | Stored `ray_gcs_external_storage_config` | Stored `tracing_config` |
|---|---|---|
| neither | `null` | `null` |
| `{"enable": false}` | `null` | `null` |
| `{"address": "redis.tfacc-probe.invalid:6379"}` | `{"address":"redis.tfacc-probe.invalid:6379","redis_certificate_path":"/etc/ssl/certs/ca-certificates.crt","enable":true}` | `null` |
| `tracing_config {"enabled": true, "sampling_ratio": 0.5}` | `null` | `{"exporter_import_path":null,"sampling_ratio":0.5,"enabled":true}` |

An IN_PLACE redeploy of the custom-address service without the field answered **400**
`Unable to upgrade service ... in place because non-ray-serve config has been altered`.

The mocks (`inPlaceCarryMock`) return exactly these stored shapes, including the fields the
request did not contain.

Not testable live: the omitted-key default-ON path, because the test cloud has no Redis.
The mock asserts the omission instead.

## Gate 2: framework/Core contract

`TestAccServiceResource_GcsTracingWriteThroughRealAPIResource` (real API, static test cloud, child records only).
It needs no Redis and no custom address, and the service is RUNNING at every step:

1. ROLLOUT with `tracing_config {enabled = true, sampling_ratio = 0.5}` and
   `ray_gcs_external_storage_config {enable = true}`. State equals config; a GET shows the stored
   tracing exactly as sent and the stored GCS config `null` (the no-Redis shape above, so the step
   fails loudly if the cloud ever gains Redis).
2. Same config: empty plan (nothing is read back).
3. IN_PLACE, both attributes removed, `ray_serve_config` changed: applies; GET still shows tracing 0.5.
4. ROLLOUT, both still unset: GET shows tracing `null`.
5. IN_PLACE adding tracing: rejected at plan time (the message names the backend's "non-ray-serve
   config has been altered"). The backend's own 400 is the Gate 1 row above.

The custom-address round trip (send as written, backend-derived `redis_certificate_path` not read
back) and "ROLLOUT with null omits the key, never `{"enable": false}`" are covered by mock tests
only. No live deploy with a custom address has been verified end to end: Gate 1 shows the API
accepts and stores one, not that the service runs.

## Import

Import leaves both attributes null. Configuring them on an imported service plans one rollout.
