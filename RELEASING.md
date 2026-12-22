# Releasing

How a new version of `terraform-provider-anyscale` gets from merged PRs to a signed release on the
Terraform Registry. This is the canonical description of the release process; the Makefile,
`.github/workflows/release.yml`, and `.goreleaser.yml` all point here.

For **authoring** changelog entries (the per-PR part every contributor does), see
[CONTRIBUTING.md](CONTRIBUTING.md#changelog-fragments) and [`.changelog/README.md`](.changelog/README.md).
This document is for **cutting** a release.

---

## At a glance

```
per PR:      add .changelog/<PR#>.txt   ──▶  changelog-gate (required) + release-preflight
                                                       │ merge to main
release:  1. make changelog-release VERSION=x.y.z   →  opens a PR that folds fragments into CHANGELOG.md
          2. review + merge that changelog PR
          3. make tag VERSION=x.y.z               →  tags + pushes vX.Y.Z
                                                       │ tag push
automated:   release.yml → GoReleaser (build, GPG-sign, GitHub Release) → Registry webhook ingests
follow-up: 4. bump latestReleasedProviderVersion once the Registry's versions list serves it
```

The changelog is a **byproduct of the fragments that already merged** — there is no separate
"remember to update the changelog" step. If a PR changed user-facing behavior, its fragment is
already in `.changelog/`; the release just consolidates them.

---

## Versioning

- [Semantic Versioning](https://semver.org/), tags are `vX.Y.Z` (the `v` prefix is required by the
  Registry).
- **Patch** (`x.y.Z`) — bug fixes, no new surface. **Minor** (`x.Y.0`) — new resources/data
  sources/attributes, backward compatible. **Major** (`X.0.0`) — breaking changes.
- Breaking-ness is declared explicitly by a `release-note:breaking-change` fragment (see
  `.changelog/README.md`), never inferred. A release containing one must be a major bump (pre-1.0,
  treat a breaking change as at least a minor bump and call it out prominently).
- Released versions are **immutable**: never move or re-cut a published tag (it breaks Registry
  checksums for anyone who already installed it). To fix a bad release, ship the next patch.

---

## Cutting a release

### 0. Preconditions
- A checkout of `main`, up to date, with a clean working tree — or, when `main` is checked out
  somewhere else (an isolated agent worktree cannot check it out), a worktree already on
  `changelog/vx.y.z` cut from the current `origin/main` (see [step 1](#1-finalize-the-changelog-via-a-reviewed-pr)).
  Step 2 can run from that checkout too, or from a throwaway worktree detached at the `origin/main`
  tip (see [step 2](#2-tag-the-release)).
- Everything you intend to ship has merged, and each user-facing PR left a `.changelog/<PR#>.txt`
  fragment (enforced by `changelog-gate` — see below).
- Optional local confidence check of the release machinery (CI also does this on every PR, see
  [Release preflight](#ci-safety-gates)):
  ```bash
  make release-check      # goreleaser check — validates .goreleaser.yml
  make release-snapshot   # full local build, no publish, no tag required
  ```

### 1. Finalize the changelog (via a reviewed PR)
```bash
make changelog-release VERSION=x.y.z
```
This folds every pending fragment into a dated `## [x.y.z]` section in `CHANGELOG.md`, deletes the
consumed fragments, commits to a `changelog/vx.y.z` branch, and opens a PR. It refuses to run unless
you are on `main` — or on the release branch, below — with a clean tree and a semver-shaped
`VERSION`.

When `main` is checked out elsewhere, run it from the release branch instead — an isolated agent
worktree cannot check `main` out, and `git checkout -b` is blocked there:
```bash
git fetch origin '+refs/heads/main:refs/remotes/origin/main'
git branch changelog/vx.y.z origin/main
git worktree add ../tfp-changelog changelog/vx.y.z
cd ../tfp-changelog
make changelog-release VERSION=x.y.z
```
In that shape it is already on the release branch, so it skips creating it and leaves HEAD there.

In both shapes it fetches `origin/main` itself, with the explicit refspec shown above, and refuses
unless HEAD is exactly that fetched tip. A stale local `main`, a release branch cut from an older
`main`, and a branch carrying any extra commit are all refused, so the release PR holds the finalize
commit and nothing else.

A refusal means nothing was finalized or discarded and HEAD has not moved, and it says whether what
it found is behind `origin/main`, ahead of it, or both. Something that is only behind fast-forwards to
the tip (a local `main` with `git pull --ff-only origin main`; a release branch holds nothing of its
own, so it can be recreated at `origin/main`). Commits of your own are kept: save them on another
branch first (for example `git branch <name>-keep HEAD`) before bringing `main` to the tip or
recreating the release branch.

`DRY_RUN=1` runs everything except the push and `gh pr create`, and says so — it is for checking the
finalized `CHANGELOG.md` before opening a real release PR. It leaves the finalize commit on the
release branch and stops there (the `main` shape does not switch back on a dry run), so delete that
branch once you are off it: `git branch -D changelog/vx.y.z`, after removing its worktree if you
used one.

Review the PR like any other change and merge it. Merging this PR is the maintainer's sign-off to tag exactly this version (CLAUDE.md, "Release sign-off"); no separate confirmation is needed once main CI is green on the merge commit. Because the entries were each reviewed as their
own fragment PR, this review is mostly a sanity check on grouping/wording. See
[Why the changelog goes through a PR](#why-the-changelog-goes-through-a-pr).

Before merging, confirm the most recent code change on main has a completed,
green CI run (`gh run list --branch main`). The release gate accepts only
completed main runs - one still running or cancelled by a newer push fails
at tag time.

### 2. Tag the release
Once the changelog PR is merged into `main`, tag it from a throwaway worktree, so whatever else is
open in your checkout is left untouched:
```bash
git fetch origin main
git worktree add --detach ../tfp-release origin/main
cd ../tfp-release
make tag VERSION=x.y.z
cd - && git worktree remove ../tfp-release
```
From your own checkout instead:
```bash
git checkout main && git pull --ff-only origin main
make tag VERSION=x.y.z
```

`make tag` runs `git fetch origin main` itself, then refuses unless HEAD is exactly that fetched
`origin/main` tip — whether HEAD is on branch `main` or detached. It also refuses when the tree has
uncommitted changes to tracked files (staged or not), when `CHANGELOG.md` has no `## [x.y.z]` section
(i.e. step 1 was merged), or when `.changelog/` still holds a fragment. Untracked files are allowed:
they are not part of the tagged commit. It then creates an annotated `vx.y.z` tag and pushes it.
Pushing the tag is what triggers the automated release.

### 3. Verify
- Watch the **Release** workflow run to completion in the Actions tab.
- Confirm the [GitHub Release](https://github.com/anyscale/terraform-provider-anyscale/releases)
  exists, its **body matches the `CHANGELOG.md` section** for this version, and it has the signed
  assets (`..._SHA256SUMS`, `..._SHA256SUMS.sig`, the per-OS/arch zips, and `..._manifest.json`).
- The version's page on the
  [Terraform Registry](https://registry.terraform.io/providers/anyscale/anyscale/latest) updates
  within minutes, but the versions list that `terraform init` reads can lag by about 20 minutes.
  Step 4 waits for that list.
- Each release's `..._SHA256SUMS.sig` is a detached signature over `..._SHA256SUMS`, made with the
  provider's release key: fingerprint
  `3511 15CF 6254 2D4E 5FBD 42E6 9BC8 1CFB FC4D 81A6`, uid
  `Anyscale Terraform Provider <terraform@anyscale.com>`, key ID `9BC81CFBFC4D81A6`. The RSA 4096
  primary key is the one that signs; the key's `[E]` subkey is encryption-only and never signs a
  release. The Terraform Registry serves that public key for every version under `signing_keys` in
  its `/v1/providers/anyscale/anyscale/$VERSION/download/$OS/$ARCH` response, and verifies the same
  signature before serving the version. To check a download:
  ```bash
  VERSION=x.y.z
  gpg --verify "terraform-provider-anyscale_${VERSION}_SHA256SUMS.sig" \
    "terraform-provider-anyscale_${VERSION}_SHA256SUMS"
  ```

### 4. Bump the upgrade tests' starting version
The acceptance tests in `internal/acctest/resource_upgrade_latest_release_acc_test.go` apply a
configuration with the last released provider, then plan it with the build under test. They start
from `latestReleasedProviderVersion`, which is maintained by hand. After each release, bump it to
the new version (no `v` prefix) in a small `skip-changelog` PR, or the tests keep covering an
ever-older upgrade than the one users perform.

**Do not bump every upgrade test.** `internal/acctest/resource_system_cluster_upgrade_acc_test.go`
is pinned to its own constant and must stay there: those tests exist to upgrade from a release
whose `anyscale_system_cluster` predates `terminate_on_destroy`, and starting from a release that
has the attribute makes their first plan a no-op.

Bump it only once the Registry's versions list serves the new version:
```bash
VERSION=0.46.0  # the version just released
curl -s https://registry.terraform.io/v1/providers/anyscale/anyscale/versions \
  | jq -r '.versions[].version' | grep -qx "$VERSION" && echo ready
```
`terraform init` reads that list. The per-version endpoint and the download endpoint answer
earlier: on 0.46.0 the per-version endpoint returned 200 about a minute after the release was
published, the versions list about 20 minutes after. A test started in that window fails with
"no available releases match the given constraints 0.46.0".

---

## What happens on tag push (automated)

`.github/workflows/release.yml` runs on `push` of a `v*.*.*` tag:

1. Imports the GPG signing key from the `GPG_PRIVATE_KEY` / `GPG_PASSPHRASE` repo secrets.
2. Re-extracts this version's section from the committed `CHANGELOG.md` into `release-notes.md`
   (written **outside** `dist/`, which `goreleaser release --clean` wipes), and **fails early if that
   section is missing or empty** — so a tag pushed without a finalized changelog never publishes.
3. Runs `goreleaser release --clean`, which (per `.goreleaser.yml`) builds the cross-platform matrix,
   zips them, produces `..._SHA256SUMS`, GPG-detach-signs the checksums, and uploads everything —
   plus `terraform-registry-manifest.json` (as `..._manifest.json`, advertising **protocol 6.0** for
   this Plugin Framework provider) — to a GitHub Release whose body is `release-notes.md`.
4. Verifies the **published** Release body is non-empty (`gh release view --json body`) and fails the
   workflow loudly if not. This closes a gap step 2 can't see on its own: step 2 only checks that
   `release-notes.md` is non-empty *before* GoReleaser runs, not what actually lands in the published
   body — GoReleaser can still discard that file internally and publish an empty body anyway (this
   happened on v0.3.0). It can't undo an already-public bad release, but it turns a silent defect into
   a loud CI failure instead of one found later by manual inspection — see
   [If something goes wrong](#if-something-goes-wrong).
5. The Terraform Registry ingests the new release through its GitHub webhook and publishes it under
   the **`anyscale/anyscale`** namespace.

---

## CI safety gates

Three checks make it hard to reach a release in a broken state:

- **`changelog-gate`** (required on `main`) — fails a PR that has neither a `.changelog/<PR#>.txt`
  fragment nor the `skip-changelog` label. This is what keeps `CHANGELOG.md` complete without anyone
  hand-editing it. See [CONTRIBUTING.md](CONTRIBUTING.md#changelog-fragments).
- **`release-preflight`** — on every PR/`main` push, validates `.goreleaser.yml` (`goreleaser
  check`), builds a snapshot (no publish, no signing), asserts the Registry manifest is present with
  protocol 6.0, and checks that fragments parse. This surfaces a broken release config on a PR rather
  than after a tag is already public.
- **Acceptance-test gate** (first step of `release.yml`, before signing) — the tag commit is the
  docs-only changelog commit, so CI skips its real-infra acceptance steps. The gate walks back from
  the tag to the previous release for the newest commit whose `Acceptance Tests - Data Sources` and
  `Acceptance Tests - Resources` steps both ran and passed (step results, not job results), then
  requires every file changed since to be docs-only per `.github/docs-only-filter.yml` (the same list
  CI uses to skip). A code change after that commit fails the release; there is no override. Fix: let
  CI finish on the newest code-changing commit, then re-tag. When the range contains no tested commit
  at all — a release whose changes since the previous release are all docs-only — the previous
  release is the baseline and the same per-file check still applies, so a code change anywhere in the
  range still fails. Script: `.github/scripts/release-acctest-gate.sh`.

---

## Why the changelog goes through a PR

`main` requires a review + passing checks (branch protection). `enforce_admins` is intentionally
**off**, so an admin token *could* push straight to `main` — but the release process deliberately
does not rely on that bypass. Finalizing the changelog (`make changelog-release`) and cutting the tag
(`make tag`) are therefore two steps with a normal, reviewed PR in between, exactly like every other
change to `main`. This keeps the reviewed changelog PR as the audit record of what shipped.

---

## Prerequisites and secrets

- **Repo secrets** (already configured; needed by `release.yml`): `GPG_PRIVATE_KEY` (armor-exported
  private key), `GPG_PASSPHRASE`. `GITHUB_TOKEN` is provided automatically.
- **Registry signing key**: the *public* half of the GPG key is registered on the Terraform Registry
  under the `anyscale` namespace's signing keys. The key must be RSA or DSA (the Registry rejects the
  modern ECC/Ed25519 default).
- **Local tooling** (only if you run a release or dry-run locally rather than via CI):
  [`goreleaser`](https://goreleaser.com/), plus a GPG key and `GPG_FINGERPRINT` set for `make release`.

---

## Prereleases (release candidates)

Tag with a SemVer prerelease suffix, e.g. `v1.2.3-rc1`. `.goreleaser.yml` sets `prerelease: auto`, so
GoReleaser marks the GitHub Release as a prerelease automatically. Terraform never auto-selects a
prerelease unless a user pins it with an exact version constraint, so cutting an RC is safe. Finalize
its changelog section the same way (`make changelog-release VERSION=1.2.3-rc1`).

---

## If something goes wrong

- **The release workflow failed after the tag was pushed** (e.g. bad config that slipped past
  preflight, transient GoReleaser/GPG error): delete the tag, fix the problem on `main`, and re-tag.
  ```bash
  make tag-delete VERSION=x.y.z   # deletes the tag locally and on origin
  ```
  Only safe while the version is **not yet published to the Registry**. Deleting a tag also removes
  its (failed/draft) GitHub Release. If the Registry already ingested the version, treat it as
  immutable and ship the next patch instead.
- **Empty or wrong GitHub Release body**: the body is sliced from `CHANGELOG.md` at release time. Fix
  the `## [x.y.z]` section on `main` and re-cut only if the version was never published; otherwise
  correct it in the next release. Step 4 of the automated flow above fails the workflow loudly if the
  *published* body is empty — but only after the fact, since the release already exists by then;
  treat it like any other post-publish defect (fix forward) rather than grounds for a re-cut. The
  failing step's log includes the exact remediation command (description-only `gh release edit`;
  assets and signatures are untouched).
- **A local dry-run before tagging** to catch config problems without touching anything remote:
  ```bash
  make release-dry-run    # goreleaser release --skip=publish --clean
  ```
