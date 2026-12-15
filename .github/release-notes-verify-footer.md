---

### Verifying this release

The release's `SHA256SUMS` file lists a SHA-256 for every asset, and `SHA256SUMS.sig` signs it with
the provider's release key. Its key ID is `9BC81CFBFC4D81A6` and its fingerprint is
**TODO(maintainer): the 40-hex fingerprint**. The public key is at
[anyscale-release-signing-key.asc](https://raw.githubusercontent.com/anyscale/terraform-provider-anyscale/main/anyscale-release-signing-key.asc),
and the Terraform Registry serves the same key.

```bash
VERSION=x.y.z                 # the release you downloaded
PLATFORM=darwin_arm64         # your platform
BASE="https://github.com/anyscale/terraform-provider-anyscale/releases/download/v${VERSION}"
CHECKSUMS="terraform-provider-anyscale_${VERSION}_SHA256SUMS"
ZIP="terraform-provider-anyscale_${VERSION}_${PLATFORM}.zip"

curl -fLO "${BASE}/${CHECKSUMS}" || exit 1
curl -fLO "${BASE}/${CHECKSUMS}.sig" || exit 1
curl -fLO "${BASE}/${ZIP}" || exit 1
gpg --import anyscale-release-signing-key.asc || exit 1
gpg --verify "${CHECKSUMS}.sig" "${CHECKSUMS}" || exit 1
grep -F "  ${ZIP}" "${CHECKSUMS}" > "${ZIP}.sha256" || exit 1
shasum -a 256 -c "${ZIP}.sha256" || exit 1
```

Every command must succeed. `gpg --verify` must report a good signature from that fingerprint, and
`shasum` must say `OK` for the zip by name. The full procedure is under "Verifying a release" in
[RELEASING.md](https://github.com/anyscale/terraform-provider-anyscale/blob/main/RELEASING.md#verifying-a-release).
