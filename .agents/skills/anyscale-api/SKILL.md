---
name: anyscale-api
description: >-
  Where the Anyscale API is documented and which generation to call. Use when
  adding a resource, data source, acceptance-test helper or sweeper call, or
  migrating a call site off ext/v0 onto api/v2.
---

# Anyscale API reference

- OpenAPI/Swagger docs at <https://console.anyscale.com/api/v2/docs> are the primary reference for
  endpoints and schemas.
- Example requests use `Authorization: Bearer $ANYSCALE_CLI_TOKEN`.

## Always prefer `api/v2`

- `api/v2/...` is the current generation — fastest to receive fields, and the convergence target.
  Default to it for all new resources, data sources, acctest helpers, and sweepers.
- `ext/v0/...` is older and may lag (missing fields, stale shapes). Add no new `ext/v0` calls; when
  you touch code that uses it, prefer migrating.
- **Migration is not a pure rename.** Trace each call site against the real backend model (request
  *and* response) first — some are field-identical aliases, others are genuine code changes, and a
  mismatch can fail **silently**. Known example: list/search pagination goes in the request **body**
  on `ext/v0` but as URL **query parameters** on `api/v2`; getting that wrong silently truncates
  results (a sweep that misses candidates and leaks resources) instead of erroring. Watch for
  differing defaults too — `api/v2` compute-config search defaults to latest-version-only where
  `ext/v0` effectively returned all. Migrate related call sites together, not piecemeal.
