# Development

[← README](../README.md)

Try changes by hand from a checkout, with a fake agent (`mcp-client`): [testing.md](testing.md).

```bash
make lint test       # gofmt, go mod tidy, vet (Linux + macOS), race tests
make dist            # snapshot release binaries in dist/ (needs goreleaser)
```

- **CI** (`.github/workflows/ci.yml`, every push and pull request): lint (gofmt, tidy, vet, govulncheck); tests on Ubuntu and macOS with the real Landlock and Seatbelt; cross-builds; snapshot release binaries, one installed with `install.sh`.
- **Releases** (`.github/workflows/release.yml`): `git tag v0.1.0 && git push origin v0.1.0` runs CI, then GoReleaser publishes the binaries (`terminal-share_<os>_<arch>`) and `checksums.txt` with build provenance. Tags with a suffix (`v0.2.0-rc.1`) become pre-releases.
- **Dependabot** updates Go modules and actions.

## Changing a built-in group

The groups in [`groups/`](../groups/) are embedded at build time (`groups/embed.go`), so a change needs a rebuild.

- One group per file, named after the file. It may include any built-in group.
- Add a line to the table in `groups/groups_test.go` for every command you allow and every option you refuse, then run `go test ./groups/`.
- Keep the table in [groups.md](groups.md) up to date.
