---
name: provider-conventions
description: >-
  Conventions for writing this provider's Go code, schemas and published
  Registry docs. Use when editing internal/provider/, mapping API fields to
  Terraform state, writing a schema MarkdownDescription, or touching examples
  that render on the Registry page.
---

# Provider conventions

## Coding conventions

- Use the shared helpers in `api_helpers.go` (e.g. generic `DoRequestAndParse[T]`) instead of
  hand-rolling request → read → close → status-check → unmarshal.
- **Nullable/optional API field → Computed attribute:** parse into a `*string` and set state with
  `types.StringPointerValue(...)`, so absent/`null` becomes Terraform `null`, never `""`. The
  null-vs-empty-string distinction is a user-facing contract; collapsing it is a bug.
- Report config/auth problems with `resp.Diagnostics.AddError`. No panics, no fatal logs.
- Schema `MarkdownDescription` strings are what `tfplugindocs` publishes — explain non-obvious
  behavior (why a data source takes no arguments, why an attribute can be `null`, what a value is
  for), don't just label the field. `anyscale_organization` is a good example.
- **Optimize published docs for brevity. Clear and direct beats complete.** Both humans and AI agents
  read these pages, and both need signal rather than narrative — a reader scanning for what an
  attribute does should not have to parse a paragraph of accumulated caveat to find it.
  - **An attribute's description covers that attribute.** Anything explaining a *shared model* —
    lifecycle, refresh semantics, how a block behaves as a whole — belongs in `templates/guides/*.md`
    with a link from the attribute, not restated per attribute.
  - **Two smells that mean the text belongs in a guide:** the same explanation appears on more than
    one attribute (or on the same attribute of two resources — that is four copies), or a single
    description runs past roughly 60 words. Neither is a hard limit; both are prompts to check
    whether you are documenting the field or the model.
  - **Omit provider internals.** A practitioner needs "this is not refreshed from the API", not that
    framework Blocks cannot be `Computed`. Keep the *consequence*, drop the mechanism.
  - **Rewrite, never append.** These strings reach their worst state by accretion — each fix adds a
    clause and none removes one. When behavior changes, restate the whole description as it now is.
  - **Do not reflow a long description into paragraphs — it renders broken, and it is not the fix.**
    A blank line inside a `MarkdownDescription` does not paragraph-break within the attribute's list
    item: CommonMark's list-continuation rule ends the list there, so one attribute fragments into
    several broken lists. Measured on a real attempt: 13 words shorter, 10 lines *longer* per page.
    Keep each description a single unbroken paragraph and cut content, or move it to a guide.
  - **Measure the rendered page, not the diff.** `make docs` then read `docs/resources/*.md`. Source
    that looks tidier can render worse, and word count can fall while line count rises.
  - **What earns length:** anything that changes what a practitioner does. A value that can be
    silently overwritten, an attribute rejected at plan time on one provider, an exception to a rule
    stated elsewhere. Cut narration and history; keep consequences.
- **Write for a practitioner.** The reader is a customer with a Terraform configuration open, not a
  provider maintainer. If a sentence needs this repo's source to explain it, it is written wrong.
  - **Consequence first, reason second.** Say what the reader loses, gets, or must do before saying
    why.
  - **Use the reader's words.** "What Terraform manages", not "modelled". "Anyscale's defaults", not
    "the backend's default". These never reach a published page: backend, modelled, in state,
    Computed, plan modifier, refresh, flatten, unmarshal, nil. Say what the reader sees instead: a
    plan diff, a replacement, a warning at apply time.
  - **Define a specialized term once, in a clause, where it first appears.** Never assume an
    Anyscale or Ray product name is known.
  - **Name the trigger and the setting**, one line per thing that changes, so a reader can scan for
    theirs.
  - **Give the action when there is one, and only when it is verified.** Never invent a workaround
    to soften a loss. A trace through the code is not an execution.
  - **Prose first; a list only when prose would become one long sentence.**
  - **Say it once.** If the paragraph above already says it, cut the repeat.
  - The model to copy:

    > A `ROLLOUT` builds the new version only from what Terraform manages, which includes
    > `ray_gcs_external_storage_config` and `tracing_config` when you set them. Anything else goes
    > back to Anyscale's defaults:
    >
    > - Traffic is split evenly across the version's clusters.
    > - Tracing is off.
    > - Fault tolerance is on where the cloud resource has Redis configured
    >   (`aws_config.memorydb_*`, `gcp_config.memorystore_*` or `kubernetes_config.redis_endpoint`),
    >   and off elsewhere.
    >
    > An `IN_PLACE` update keeps all three: it updates the running version instead of building a
    > new one.

    It leads with the consequence, names the trigger first, drops "modelled", and turns three
    settings into a list instead of one long sentence.
- **`docs/` is output, not source.** Doc edits belong in the schema's `MarkdownDescription`, in
  `templates/index.md.tmpl` (landing page), or in `templates/guides/*.md` — then `make docs`. Editing
  `docs/` directly gets overwritten on the next regeneration.
- **Registry example width: keep lines to 72 columns or fewer.** Files under `examples/resources`,
  `examples/data-sources`, `examples/provider` and `examples/ephemeral-resources` render in a
  fixed-width Registry code box. It clips at about column 77 with no visible scroll cue, so readers
  miss the rest of the line.
  - Wrap comments.
  - Move a trailing `# ...` comment onto its own line above the code.
  - Break long expressions: parenthesize the value, put a `for` expression on several lines, put one
    object attribute per line.
  - Keep `output`/`variable` descriptions short.
  - Enforced by `make docs-validate` (`.github/scripts/check-example-width.sh`, limit
    `EXAMPLE_WIDTH`, README files excluded). A line over the limit passes only if it contains
    `terraform import`, contains a URL, or is an attribute assigned a single string literal.
    Anything else, including ARNs inside longer expressions, must be wrapped.
