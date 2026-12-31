# Contributing to goray

Thanks for helping improve goray. This project is a deterministic Go code-intelligence engine, MCP server, and report generator; changes should preserve reproducible analysis and avoid runtime LLM dependencies.

By participating, you agree to follow the [Code of Conduct](CODE_OF_CONDUCT.md).

## Development setup

Requirements:

- Go 1.26.12 or newer. CI and release builds use Go 1.27.5.
- `golangci-lint` v2 for `make lint` / `make verify`.
- Node.js 22.12+ and npm only for frontend work under `web/` (see `.nvmrc`).

Clone and build:

```sh
git clone https://github.com/yanulabs/goray.git
cd goray
make build
./bin/goray version
```

Install dependencies and run the checks:

```sh
go mod download
make verify
```

`make verify` runs formatting checks, `go vet`, the full race-enabled test suite, and `golangci-lint`. Run it before opening a pull request. Use `make bench` to run the benchmark suite (index builds, incremental rebuilds, cache sync/stats, report assembly, symbol lookups) when a change touches indexing or query-hot paths; record before/after numbers in the pull request.

CI also runs goray against itself: the "Goray self-check" job builds the branch and runs `make goray-check GORAY_DIFF_BASE=<base>` (layering rules must report 0 violations, and the architecture diff gates — cycles, dead code, breaking API, undocumented API, untested hotspots, layering — must pass against the base ref). Run `make goray-check` locally (defaults to diffing the working tree against `HEAD`) before opening a pull request that touches package boundaries or exported API.

## Repository layout

| Path | Purpose |
| --- | --- |
| `cmd/goray` | CLI entry point and command dispatch |
| `internal/index` | `go/packages` / `go/types` indexing and semantic queries |
| `internal/tools` | MCP tool schemas and handlers |
| `internal/cache` | SQLite working and summary caches |
| `internal/render` | Markdown, JSON, DOT, Mermaid, and HTML rendering |
| `internal/report` | Offline report view model |
| `internal/install` | Cross-platform MCP config and skill installers |
| `internal/skill` | Embedded agent skill (`SKILL.md`) |
| `internal/watch` | Incremental rebuilds |
| `web` | React report source; build output is committed under `internal/render/dist` |
| `scripts/homebrew-formula` | Release formula generator |

## Coding rules

- Preserve deterministic behavior. Do not add runtime network calls or LLM calls to the indexer, CLI, report, or MCP tools.
- Prefer `go/types` and `go/packages` over text matching for semantic questions.
- Keep MCP tool behavior backwards compatible. Add parameters as optional aliases before renaming existing contracts.
- Add focused table-driven tests for parsing, resolution, filters, pagination, and error shapes.
- Keep JSON field names stable; downstream agents depend on them.
- Update `.opencode/skills/goray/SKILL.md` when a tool schema or critical parameter changes. `TestSkillDocCoversAllRegisteredTools` enforces coverage.
- Do not commit generated databases, caches, `bin/`, `dist/`, or `web/node_modules/`.

## Commit messages

Use conventional prefixes where possible:

```text
feat(tools): add compact api surface pagination
fix(index): resolve repo-relative method shorthands
docs: document MCP client installation
test(cache): cover parent summary metadata
ci: validate goreleaser config
```

Keep commits focused. Explain why in the body when the behavior is subtle.

## Pull requests

1. Open an issue first for large features or breaking changes.
2. Add tests and documentation in the same pull request.
3. Ensure `make verify` passes.
4. Fill out the pull request template and link related issues.
5. Do not include secrets, private source code, or personal data in fixtures or logs.

## Release process

Releases use Semantic Versioning and are published from annotated tags.

1. Update `CHANGELOG.md`.
2. Update the supported-versions table in `SECURITY.md` when the release starts a new minor line.
3. Run `make verify`.
4. Validate the release configuration with `make release-check`.
5. Commit the release preparation.
6. Create and push an annotated tag:

   ```sh
   git tag -a v0.1.0 -m "goray v0.1.0"
   git push origin main
   git push origin v0.1.0
   ```

Pushing a `v*` tag runs `.github/workflows/release.yml`, which verifies the tree and publishes GoReleaser archives for Linux, macOS, and Windows on amd64/arm64, Linux `.deb`, `.rpm`, and `.apk` packages on amd64/arm64, and `checksums.txt` covering all release artifacts. It then generates `Formula/goray.rb` with `scripts/homebrew-formula`, publishes it to [`yanulabs/homebrew-tap`](https://github.com/yanulabs/homebrew-tap), and audits the published formula on macOS.

CI's `Linux packages` job builds a GoReleaser snapshot and smoke-tests the generated `.deb`, `.rpm`, and `.apk` packages in Debian, Fedora, and Alpine containers, checking package metadata, installed files, `goray version`, and removal behavior.

The same `v*` tag also runs `.github/workflows/container.yml`, which builds and smoke-tests a linux/amd64 image before publishing `linux/amd64` and `linux/arm64` images to `ghcr.io/yanulabs/goray`. The runtime image is self-contained and non-root (UID 65532), shipping the Go toolchain and `git` so container smoke tests run analysis and git-backed commands without host toolchain mounts. Stable tags publish `vX.Y.Z` (immutable); the moving `X.Y`, `X`, and `latest` tags are published only when that tag is the highest stable `v*.*.*` tag, so an older backfill tag never downgrades them. Prerelease tags publish only the full tag. Existing `vX.Y.Z` tags are never overwritten, and the availability check fails closed on registry or authentication errors. The workflow authenticates with `GITHUB_TOKEN` (`contents: read`, `packages: write`). It can also be dispatched manually: leave the `tag` input empty for a test-only build and smoke run, or pass an existing `v*` tag to publish it if that immutable tag does not already exist. Make the GHCR package public in repository package settings if anonymous pulls are required.

The Homebrew step requires the `HOMEBREW_TAP_GITHUB_TOKEN` repository secret: a fine-grained personal access token with `Contents: Read and write` access to the tap repository only. The default `GITHUB_TOKEN` is scoped to this repository and cannot push to another one. If the secret is missing, the release still succeeds with a warning but skips the tap publish and the macOS formula audit; publish `Formula/goray.rb` manually or add the secret and rerun the failed job.

## Reporting security issues

Do not open a public issue for a vulnerability. Follow [SECURITY.md](SECURITY.md).

## License

Contributions are accepted under the [MIT License](LICENSE).
