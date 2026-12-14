# Design: `anyscale_service` `ray_gcs_external_storage_config` and `tracing_config`

**Status: built. Gate 1 closed (real API, static test cloud). Gate 2 is
`TestAccServiceResource_GcsTracingWriteThrough`; mock tests in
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

`TestAccServiceResource_GcsTracingWriteThrough` (real API, test cloud, cleaned up):

1. ROLLOUT with a custom address and tracing: state equals config (`redis_certificate_path` and
   `enable` stay null); a GET shows both on the live primary version.
2. Same config: empty plan.
3. IN_PLACE, both attributes removed, `ray_serve_config` changed: succeeds; GET shows the address
   and tracing unchanged.
4. ROLLOUT, still unset: GET shows both null.
5. IN_PLACE adding tracing: rejected at plan time. The backend's own refusal is the Gate 1 row
   above.

The address is unreachable on purpose, so the service may not become healthy within the short
step timeouts. Whether steps 1 and 3 then apply cleanly is settled by the CI run, not assumed.

## Import

Import leaves both attributes null. Configuring them on an imported service plans one rollout.
