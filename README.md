# releasecheck

Check that a GitHub release is complete and consistent.

```
$ releasecheck -platforms linux/amd64,darwin/arm64,windows/amd64 xEstiwen/ignorecheck v0.1.0
xEstiwen/ignorecheck v0.1.0
  PASS  published      v0.1.0 is published
  PASS  assets         6 assets
  PASS  platforms      assets for linux/amd64, darwin/arm64, windows/amd64
  PASS  checksum file  SHA256SUMS.txt
  PASS  coverage       every asset is listed in SHA256SUMS.txt
  PASS  checksums      5 verified by download
  PASS  changelog      CHANGELOG.md has an entry for 0.1.0
result: ok, 0 warning(s)
```

After pushing a tag it is easy to ship something broken without noticing: a binary missing from the checksum file, a checksum that no longer matches the uploaded file, a release left as a draft, a changelog that was committed after the tag. `releasecheck` looks at the published release and tells you.

## Useful if you

- publish binaries from CI and want to confirm the result, not just that the workflow was green
- want a guard in a release pipeline that fails when the checksums do not match the assets
- install tools from GitHub releases and want to check one before you trust it

## Intent

`releasecheck` checks that a release agrees with itself. It reads, it never edits or uploads anything, and it does not tell you the software is safe. A matching checksum proves the file was not changed after the checksums were written, nothing more. For provenance use `gh attestation verify`, for signatures use `cosign`.

## Checks

| Check | Fails when | Warns when |
|---|---|---|
| `published` | the release is a draft | it is a pre-release |
| `assets` | there are none | |
| `checksum file` | no `SHA256SUMS`, `checksums.txt` or `*.sha256` asset exists | |
| `coverage` | an asset is missing from the checksum files | a checksum file lists a file that is not an asset |
| `conflicts` | two checksum files disagree about one asset | |
| `checksums` | an asset's SHA-256 differs from the checksum file | an asset was too large to download |
| `digests` | the digest GitHub reports differs from the checksum file | |
| `platforms` | | an `os/arch` you asked for with `-platforms` has no asset |
| `changelog` | | `CHANGELOG.md` at the tag has no heading for the version |

Both a single `SHA256SUMS.txt` and one `name.sha256` file per asset are understood.

## Build

```bash
git clone https://github.com/xEstiwen/releasecheck.git
cd releasecheck
go build -o releasecheck ./cmd/releasecheck
```

## Usage

```bash
releasecheck owner/repo            # latest release
releasecheck owner/repo v1.2.3
releasecheck -json owner/repo v1.2.3
releasecheck -no-download owner/repo v1.2.3
```

| Flag | |
|---|---|
| `-platforms` | comma separated `os/arch` pairs that must have an asset |
| `-no-download` | compare against the digests GitHub reports instead of downloading every asset |
| `-max-size` | largest asset to download in MiB, default 300 |
| `-json` | machine readable output |

The exit code is `0` when nothing failed, `1` when a check failed and `2` for usage and network errors. Warnings do not fail the run. In a workflow:

```yaml
- run: releasecheck ${{ github.repository }} ${{ github.ref_name }} -platforms linux/amd64,windows/amd64
```

A token is read from `GITHUB_TOKEN`, `GH_TOKEN` or `gh auth token`. Public releases also work without one, at GitHub's lower anonymous rate limit.

## Limits

- Only SHA-256 checksums are understood.
- Platform detection matches the operating system and architecture in the asset name (`linux`, `darwin`, `macos`, `windows`, `.exe`, `amd64`, `x86_64`, `arm64`, `aarch64`). An unusual naming scheme will produce a warning.
- It does not run the binaries, so it cannot check that the version a binary reports matches the tag.
- The changelog check expects a Markdown heading that starts with the version, such as `## 1.2.3 - 2026-01-01` or `## [1.2.3]`.
- I did not find a tool that checks this, which does not prove there is none. `gh release verify` and `gh attestation verify` check provenance, `goreleaser check` validates configuration.

## Dogfooding

Pointing it at my own releases found a mistake. `unmask` v0.1.0 was tagged before its changelog was committed, so the tag has no `CHANGELOG.md`. Release tags are not edited after the fact, so that release keeps the warning.

## Development

```bash
go test ./...
golangci-lint run
```

## Contributing

Bug reports and pull requests are welcome. For anything bigger than a fix, open an issue first so we can agree on the direction. Run `go test ./...` and `golangci-lint run` before sending a change, and add a test for the behaviour you touched.

## License

MIT
