# AnyscaleProvider style: rule ledger

Vale rules for the prose this repository publishes (the scope is the `.vale.ini`
section). `.github/scripts/check-doc-jargon.sh` runs them and fails only on
lines a change adds, so existing hits do not block anyone.

A word is an error only if it cannot appear verbatim in a legitimate
instruction to a practitioner. Put a verbatim product string in a code span,
which Vale ignores. In a guide, a scoped Vale comment also works; never use one
inside a `MarkdownDescription`, because it would land in the generated page's
frontmatter.

Changes to this directory change rules only. Page content, including fixes for
existing hits, goes in its own pull request.

| Rule | Level | Why it sits there |
|---|---|---|
| Backend | error | Names an internal component. The reader sees "Anyscale". |
| Modelled | error | Maintainer jargon for what Terraform manages. Covers `modeled`. |
| Legacy | error | The published terms are "unconverted organization" and "role bindings". |
| PlanModifier | error | Provider internals. The reader sees a plan diff or a replacement. |
| Flatten | error | Provider internals. |
| Unmarshal | error | Provider internals. |
| Nil | error | Provider internals. The reader sees `null`. |
| InState | error | Say what Terraform records or shows. |
| Refresh | warning | Mostly the internal sense, but `terraform refresh` is a real command (a code span is ignored). Promote to error once the published pages carry no hits. |
| Computed | suggestion | Sometimes the exact attribute behavior a reader must act on, and a sentence-initial English "Computed" is a false positive. Revisit after a release with no exceptions added. |

Whole-tree measurement of the published set with these rules (inflected forms
included, such as "refreshed" and "plan modifiers"): 100 hits. Errors: backend
47, in state 12, plan modifier 2. Warnings: refresh 34. Suggestions: Computed 5.
Modelled, legacy, flatten, unmarshal and nil have none. None of the errors
blocks anyone, because only lines a change adds can fail.

Rules are existence checks with no vocabulary file. Each rule file is one
word list, one message and one level.
