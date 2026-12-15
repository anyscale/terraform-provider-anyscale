# Design: `anyscale_service` `traffic_policy`

**Status: built. Gate 1 closed (real API, static test cloud). Gate 2 is the mock tests in
`internal/acctest/resource_service_traffic_policy_acc_test.go` and the unit tests in
`internal/provider/service_traffic_policy_test.go`.**
Builds on `service-gcs-tracing`. Product monorepo read-only.

## Decision

One Optional single-nested attribute, mirroring the service YAML:

```hcl
traffic_policy = {
  type = "STATIC" # or "EQUAL"
  static = {
    weights = { "<cloud resource name>" = 70 } # 1 to 100 each
  }
}
```

| Rule | Behavior |
|---|---|
| Shape | `type` Required, `EQUAL` or `STATIC`, sent lowercase. `static.weights` is `map(number)`, each 1 to 100. A validator requires `static` when `type` is `STATIC` and rejects it otherwise. |
| Not Computed, never replaced | A change is a deploy-field change. |
| ROLLOUT, create, restart | A set policy goes in the apply body's `config.traffic_policy`. Unset, the key is omitted and the new version splits evenly. |
| IN_PLACE | The backend ignores the field. Any change is refused at plan time, removal included, because the live weights would stay while state read null. An unchanged policy is not sent. |
| Read | Never refreshes it. A policy changed outside Terraform (`update_traffic_policy`) is not detected, and undoing it would roll out a whole new version. |
| Import | Recovered from the version state's deploy fields describe, in `ImportState` only. The live value is exact, so a configuration that sets it imports to no change. |

Out of scope: `apply_traffic_policy_update` (changes weights without a new version). It cannot set a
version back to null, applies asynchronously with no completion signal, and would make this the one
field that skips the deploy path.

Weight coverage is the backend's 400: the provider cannot see which cloud resources a version runs on.

## Gate 1: wire shapes (real API)

`tfp-test-aws-useast1-STATIC` (one cloud resource, `vm-aws-us-east-2`), throwaway services named with
`acctest.UniqueName`, terminated and deleted by the test's cleanup. Deploys were raw `PUT
/api/v2/services-v2/apply` calls.

| # | Request (`config` part) | Result |
|---|---|---|
| 1 | ROLLOUT `{"type":"static","static":{"weights":{"vm-aws-us-east-2":100}}}` | 202. `primary_version.traffic_policy` = `{"type":"static","static":{"weights":{"vm-aws-us-east-2":100}}}`. **Weights are keyed by cloud resource name.** |
| 2 | ROLLOUT, no `traffic_policy` | 202. While rolling out the canary reads `null` and the primary keeps its static policy. Settled: primary `null`. |
| 3 | ROLLOUT `{"type":"equal"}` | 202. Reads `{"type":"equal","static":null}`. |
| 4a | IN_PLACE, changed `{"vm-aws-us-east-2":50}` | 202. After the update settles the policy is still `100`: ignored. |
| 4b | IN_PLACE, `traffic_policy` omitted while live is static | 202. Not a 400 (unlike GCS config). Live policy still static `100`. |
| 4c | IN_PLACE, the same static policy sent unchanged | 202. Policy unchanged. |

A second deploy sent while an in-place update is still `UPDATING` is a 400 ("An in-place update ... is
in progress"), which is why 4b ran only after 4a settled.

Rejections, all before any version is created:

| Request | Status | Message |
|---|---|---|
| `{"type":"static"}` | 422 | A static traffic policy requires `static.weights`. |
| `{"type":"equal","static":{...}}` | 422 | `static` is only allowed when type is static. |
| weight 101 | 422 | Input should be less than or equal to 100 |
| unknown resource name | 400 | traffic_policy.static.weights must name cloud resources of cloud ... and cover every cloud resource the new version runs on; unknown: ...; missing: ... |
| `"type":"STATIC"` (uppercase) | 422 | Input should be 'equal' or 'static' |

Consequences carried into the mocks (`trafficPolicyMock`): a new version stores exactly the policy
sent, or null; an equal policy comes back with `"static": null`; IN_PLACE leaves the live policy alone.

## Tests

- Sent on create and ROLLOUT, EQUAL sent lowercase, unset omits the key, removal under ROLLOUT is a
  deploy that sends none.
- IN_PLACE add, change and removal each rejected at plan time with no apply sent. An unchanged policy
  applies and is not sent.
- Validation: `STATIC` without `static`, `EQUAL` with `static`, weights below 1 or above 100, empty
  weights, lowercase type.
- Import (Test A): a cold import with a live static policy recovers it, and the same configuration
  then plans no deploy. EQUAL and null import as such.
- Import (Test B): a state holding a policy plans an in-place update, never a replacement, when the
  configuration changes or drops it.
- Unit: the validator skips unknown values, request and import conversion, an unmodelled policy shape.
