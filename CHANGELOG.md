# Changelog

## 0.1.1 - 2026-12-14

- Go toolchain 1.26.12 (GO-2026-7052 in `net/http`)

## 0.1.0 - 2026-11-28

First release.

- checks that a release is published, has assets, and that every asset is covered by a SHA-256 checksum file
- verifies the checksums by downloading the assets, or against the digests GitHub reports
- understands one SHA256SUMS file as well as one .sha256 file per asset
- optional platform coverage check and a changelog check
- text and JSON output, exit code 1 when a check fails
