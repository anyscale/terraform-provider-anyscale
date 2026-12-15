---

### Verifying this release

`<version>_SHA256SUMS` lists a SHA-256 for every asset, and `<version>_SHA256SUMS.sig` signs it with
the provider's release key. Its key ID is `9BC81CFBFC4D81A6` and its fingerprint is
**TODO(maintainer): the 40-hex fingerprint**. The public key is at
[anyscale-release-signing-key.asc](https://raw.githubusercontent.com/anyscale/terraform-provider-anyscale/main/anyscale-release-signing-key.asc),
and the Terraform Registry serves the same key.

```bash
gpg --import anyscale-release-signing-key.asc
gpg --verify terraform-provider-anyscale_<version>_SHA256SUMS.sig \
  terraform-provider-anyscale_<version>_SHA256SUMS
shasum -a 256 --ignore-missing -c terraform-provider-anyscale_<version>_SHA256SUMS
```

`gpg --verify` must report a good signature from that fingerprint; `shasum` then confirms the files
you downloaded. The full procedure is under "Verifying a release" in
[RELEASING.md](https://github.com/anyscale/terraform-provider-anyscale/blob/main/RELEASING.md#verifying-a-release).
