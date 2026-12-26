# Installing a download

Every [release](https://github.com/dedo1911/kube-periscope/releases/latest) has
the files below, for amd64 and arm64. For Homebrew, Scoop and Go see the
[README](../README.md#install).

## Debian, Ubuntu

```bash
sudo apt install ./kscope_*.deb
```

## Fedora, RHEL

```bash
sudo dnf install ./kscope-*.rpm
```

The packages come from no repository, so they are not updated by themselves:
install the new one over the old one.

## Archives

Unpack the archive and put `kscope` on your `PATH`. The macOS binaries are not
notarized: clear the quarantine flag of one downloaded with a browser.

```bash
xattr -d com.apple.quarantine kscope
```

## Verify a download

From v1.17.0 `checksums.txt` is signed with
[cosign](https://docs.sigstore.dev/cosign/system_config/installation/), without
a key: the signature says that the release workflow of this repository made it.
Download `checksums.txt` and `checksums.txt.sigstore.json` next to your file,
and use the tag of the release:

```bash
cosign verify-blob \
  --certificate-identity https://github.com/dedo1911/kube-periscope/.github/workflows/release.yml@refs/tags/v1.17.0 \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com \
  --bundle checksums.txt.sigstore.json checksums.txt
```

Then check the file itself (on macOS, `shasum -a 256` instead of `sha256sum`):

```bash
sha256sum --check --ignore-missing checksums.txt
```
