# AnyscaleProvider style: rule ledger

Vale rules for the prose this repository publishes (the scope is the `.vale.ini`
section). `.github/scripts/check-doc-jargon.sh` runs them over that whole scope
on every run and fails on an error-level alert. A warning is printed and
annotated on the PR, a suggestion is printed only, and neither is fatal.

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
| Refresh | error | Mostly the internal sense, but `terraform refresh` is a real command (a code span is ignored). Promoted from warning after a whole-tree run of the published set on main at 1687b69d reported 0 hits. |
| Computed | suggestion | Sometimes the exact attribute behavior a reader must act on, and a sentence-initial English "Computed" is a false positive. Revisit after a release with no exceptions added. |
| UnicodeChars | error | Straight quotes and plain hyphens only (no em or en dashes, no curly quotes). Promoted from warning after a whole-tree run of the published set on main at 1687b69d reported 0 hits. |
| Headings | error | Sentence case. Anyscale, Ray, Kubernetes, AWS, GCP, GKE, EKS, AKS, Helm, Terraform, Azure, Google, IAM, VPC, RBAC, API, CLI, gRPC and `anyscale_*` names keep their capitals, as do the headings the docs generator writes on every page; the other exceptions are listed below. Promoted from warning after a whole-tree run of the published set on main at a1bede38 reported 0 hits (56 files). |

Headings exceptions beyond the maintainer's list (Anyscale, Ray, Kubernetes,
AWS, GCP, GKE, EKS, AKS, Helm), one line each:

- Terraform, Azure, Google: proper nouns.
- IAM, VPC, RBAC, API, CLI: acronyms.
- gRPC: a product name with fixed capitalization.
- `anyscale_*`: resource and data source names, written as identifiers.
- Example Usage, Read-Only, Nested Schema for, Resource, Data Source,
  Ephemeral Resource, anyscale Provider: headings the docs generator writes
  itself, which this repository cannot change.

"Beta" is deliberately not an exception. A heading such as "Current Beta
Capabilities" is fixed in a content pass, not excepted.

Promotion rule: a warning becomes an error only after a fresh whole-tree run of
the published set reports no hits for it. Record the level and the measurement
here when that changes.

Whole-tree measurement of the published set with the word rules (inflected
forms included, such as "refreshed" and "plan modifiers"): 0 hits on main at
1687b69d. Every word rule is at zero (backend, in state, plan modifier,
modelled, legacy, flatten, unmarshal, nil, refresh), and Computed is zero too.
The pre-Phase-2 baseline was 100 hits (backend 47, in state 12, plan modifier 2,
refresh 34, Computed 5), which the content PRs cleared. Every level is checked
over the whole scope, so a new error fails wherever it appears; a warning or a
suggestion is only reported.

Most rules are existence checks (Headings is a capitalization check) with no
vocabulary file. Each rule file is one word list or pattern, one message and one
level.
