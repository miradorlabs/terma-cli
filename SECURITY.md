# Security policy

## Reporting a vulnerability

Email **security@terma.ai**. Please don't open a public issue, pull request or discussion for a suspected vulnerability.

Include what you can of:

- the `terma version` output and your OS and architecture
- the steps to reproduce, or a proof of concept
- the impact you see: what an attacker can read, change or run, and from where

We will acknowledge your report, keep you updated while we work on a fix, and credit you in the release notes unless you would rather stay anonymous. Please give us a reasonable time to ship a fix before you disclose publicly.

## Supported versions

Security fixes ship only in the latest release, currently 0.4.x. Run `terma update` to get it. Releases before 0.4.0, including 0.3.x, do not get security fixes.

## What is in scope

`terma` handles sign-in credentials, writes git hooks and agent configuration, runs a local relay on `127.0.0.1`, and updates itself. Reports about any of these are especially welcome:

- credential storage in the OS keychain, or a credential leaking to disk, logs or another account
- the loopback relay accepting requests it should refuse
- hooks or agent configuration that run code the user didn't install
- the self-update accepting a binary that is not a signed release
- `install.sh` and `install.ps1`

## Verifying a release

Every release publishes `checksums.txt`, an Ed25519 signature of it for that tag (`checksums.txt.sig`), and GitHub build provenance. The public keys are pinned in `internal/selfupdate/sign.go`, and the self-update refuses any release whose signature does not verify.

To check a download by hand, put the archive (for example `terma_Darwin_arm64.tar.gz`), `checksums.txt` and `checksums.txt.sig` in one folder, `$DL`, and run this from a clone of this repository:

```bash
gh attestation verify "$DL/terma_Darwin_arm64.tar.gz" --owner miradorlabs
(cd "$DL" && shasum -a 256 --check --ignore-missing checksums.txt)
go run ./scripts/releasesign verify v<version> "$DL/checksums.txt" "$DL/checksums.txt.sig"
```
