# TODO

Planned work, not started yet.

## Distribution

Today: Homebrew, release archives and `go install`.

- [ ] Windows: Scoop (GoReleaser can publish the manifest) or winget
- [ ] Arch Linux: an AUR package (`kscope-bin`)
- [ ] Debian, Ubuntu, Fedora: `.deb` and `.rpm` packages (GoReleaser's nFPM)

## Signed releases

The macOS binaries are not signed, so the Homebrew cask removes their
quarantine flag.

- [ ] Sign and notarize the macOS binaries (needs a paid Apple Developer
      account), then drop the `xattr` step from the cask
- [ ] Sign the checksums file (cosign, keyless from GitHub Actions) and
      document how to verify a download
