# goray

[![CI](https://github.com/yanulabs/goray/actions/workflows/ci.yml/badge.svg?branch=main)](https://github.com/yanulabs/goray/actions/workflows/ci.yml)
[![Release](https://img.shields.io/github/v/release/yanulabs/goray?sort=semver)](https://github.com/yanulabs/goray/releases)
[![Go Reference](https://pkg.go.dev/badge/github.com/yanulabs/goray.svg)](https://pkg.go.dev/github.com/yanulabs/goray)
[![License: MIT](https://img.shields.io/badge/license-MIT-blue.svg)](LICENSE)

Static semantic indexer, MCP stdio + streamable-HTTP server, and offline architecture reporter for Go modules.

> **Status:** pre-1.0. The CLI and MCP schemas are usable, but minor releases may add or adjust behavior. Pin a release when integrating into production automation.

`goray` loads a Go module with `go/packages` and `go/types` to compute dependency graphs, call graphs, interface implementations, dead code, complexity hotspots, and blast radius. It ships as a single pure-Go binary (no CGO) and exposes the index either as a self-contained HTML/Markdown/DOT export or over MCP for coding agents.

`goray` never calls an LLM. If a connected MCP client submits structured symbol summaries via `upsert_summaries`, `goray` validates, hashes, and caches them in an external SQLite summary database that can be shared across worktrees. Every command and report works with an empty cache.

## Install

### Go toolchain

```sh
# Latest release
go install github.com/yanulabs/goray/cmd/goray@latest

# Pin a version
go install github.com/yanulabs/goray/cmd/goray@v0.5.0

goray version
```

Building from source requires Go 1.26.12 or newer. `goray` is pure Go with `CGO_ENABLED=0`; installed builds report their module version through `goray version`.

### Homebrew

macOS and Linux (amd64/arm64) installations from the `yanulabs/tap` tap:

```sh
brew install yanulabs/tap/goray

# Upgrade
brew upgrade goray

# Uninstall
brew uninstall goray
brew untap yanulabs/tap
```

On Homebrew 7 and newer, the first install may ask you to trust the tap. If you
need to do it explicitly, run `brew trust yanulabs/tap` and retry the install.
The formula is generated from the GitHub release archives and updated
automatically for each `v*` tag.

### Prebuilt binaries

Download Linux, macOS, or Windows archives (amd64/arm64) from
[GitHub Releases](https://github.com/yanulabs/goray/releases). Each release
includes `checksums.txt` with SHA-256 digests covering the archives and the
Linux packages below.

### Linux packages (deb, rpm, apk)

Every release publishes `.deb`, `.rpm`, and `.apk` packages for Linux `amd64`
and `arm64`, named `goray_<version>_linux_<arch>.<ext>`. Download the package
for your distribution and architecture from
[GitHub Releases](https://github.com/yanulabs/goray/releases).

Debian / Ubuntu (`.deb`):

```sh
sudo dpkg -i goray_<version>_linux_amd64.deb
goray version

# Upgrade
sudo dpkg -i goray_<new-version>_linux_amd64.deb

# Uninstall
sudo dpkg -r goray
```

Fedora / RHEL-compatible (`.rpm`):

```sh
sudo rpm -i goray_<version>_linux_amd64.rpm
goray version

# Upgrade
sudo rpm -U goray_<new-version>_linux_amd64.rpm

# Uninstall
sudo rpm -e goray
```

Alpine (`.apk`):

```sh
sudo apk add --allow-untrusted goray_<version>_linux_amd64.apk
goray version

# Upgrade
sudo apk add --allow-untrusted --upgrade goray_<new-version>_linux_amd64.apk

# Uninstall
sudo apk del goray
```

Packages are built with [nFPM](https://nfpm.goreleaser.com/) from the same
static `CGO_ENABLED=0` binary as the archives and install:

- `/usr/bin/goray`
- `/usr/share/doc/goray/LICENSE`
- `/usr/share/doc/goray/README.md`
- `/usr/share/doc/goray/CHANGELOG.md`

Package metadata:

- Name `goray`, vendor `Yanu Labs`, homepage
  <https://github.com/yanulabs/goray>, license `MIT`, maintainer
  `Yanu Labs <36811836+Yanujz@users.noreply.github.com>`.
- Debian section `devel`, priority `optional`; RPM group `Development/Tools`.
- No runtime dependencies: a pure-Go static binary that never requires a
  runtime or external service.
- Debian packages do not carry standard vendor/license control fields; the MIT
  license is shipped in `/usr/share/doc/goray/LICENSE`. RPM metadata records
  vendor and license; APK metadata records license.
- Packages are unsigned and not served from hosted apt/yum/apk repositories, so
  Alpine installs use `--allow-untrusted`. Verify downloads against the
  release's `checksums.txt`.

Inspect package metadata with `dpkg-deb --info <file>.deb`,
`rpm -qpi <file>.rpm`, or `apk info -a goray` after installation.

### Container images

Multi-architecture container images (`linux/amd64`, `linux/arm64`) are
published to GitHub Container Registry:

```sh
docker pull ghcr.io/yanulabs/goray:vX.Y.Z
docker run --rm ghcr.io/yanulabs/goray:vX.Y.Z version
```

Every stable release publishes its immutable full-version tag `vX.Y.Z`. The
moving `X.Y`, `X`, and `latest` tags are published only when that release is
the highest stable `v*.*.*` tag, so republishing or backporting an older release
never downgrades moving tags. Prereleases publish only their full
`vX.Y.Z-<suffix>` tag. Published full-version tags are never overwritten.

Mount the current module at `/workspace` for CLI export or MCP stdio. The image
is self-contained: it runs as the non-root `nonroot` user (UID 65532) on
`golang:1.27.5`, includes the Go 1.27.5 toolchain and `git`, sets
`GOTOOLCHAIN=local`, and keeps `HOME`, `GOPATH`, `GOCACHE`, `GOMODCACHE`, and
`XDG_CACHE_HOME` under writable `/tmp`. No host Go toolchain mount is needed:

```sh
docker run --rm -v "$PWD:/workspace" -w /workspace ghcr.io/yanulabs/goray:vX.Y.Z export html -o /workspace/report.html
docker run -i --rm -v "$PWD:/workspace" -w /workspace ghcr.io/yanulabs/goray:vX.Y.Z serve
```

The bundled Go toolchain loads packages with `go/packages` and backs the
`run_tests` and `run_lint` MCP tools. The bundled `git` supports untracked-file
detection and is required by the `diff` and `impact` commands; the image trusts
`/workspace` as a git safe directory. `diff` and `impact` create temporary git
worktrees under `.git`, so they need write access to the checkout. If the
bind-mounted directory is not writable by UID 65532, add
`--user "$(id -u):$(id -g)"` so exported files are owned by your host user and
git-backed commands can write temporary worktrees:

```sh
docker run --rm --user "$(id -u):$(id -g)" \
  -v "$PWD:/workspace" -w /workspace \
  ghcr.io/yanulabs/goray:vX.Y.Z diff HEAD~1
```

Modules with external dependencies are downloaded on demand into the
container's `/tmp` module cache, or can use a vendor directory in the mounted
module. The image pins `GOTOOLCHAIN=local`; pass `-e GOTOOLCHAIN=auto` if a
module requires a newer Go toolchain and network toolchain downloads are
acceptable. Image signing and provenance attestations are out of scope for this
workflow and are not published yet.

### From a local checkout

```sh
make install          # installs to GOBIN (or GOPATH/bin) with git version
make build            # builds ./bin/goray
make install-skill    # installs the agent skill; prompts for target(s)
make install-mcp      # installs the binary and registers the MCP server; prompts
```

`make install-mcp` and `make install-skill` accept the same selection syntax:
target numbers or names, comma/space-separated lists, `detected`, `installed`,
`all`, or an explicit path. The MCP installer detects OpenCode, Claude Code,
Codex, Cursor, Gemini CLI, Antigravity, and the shared `~/.agents` directory.

## Quick start

Generate and open an offline architecture report for the current module:

```sh
goray export html --open

```

## MCP client setup

`make install-mcp` installs the binary, discovers installed clients, and prompts
for one or more targets. `make uninstall-mcp` removes the `goray` entry using the
same selection syntax.

```sh
make install-mcp                                  # interactive target picker
make install-mcp MCP_TARGET=claude                # one client
make install-mcp MCP_TARGET=opencode,cursor       # several clients
make install-mcp MCP_TARGET=antigravity           # Antigravity App/IDE
make install-mcp MCP_TARGET=all                   # every supported client
make install-mcp MCP_TARGET=detected              # only detected clients
make install-mcp MCP_SCOPE=project                # project-local configs in $PWD
make install-mcp MCP_ARGS='serve /absolute/path/to/repo'  # pin a repository
make install-mcp MCP_CONFIG=/tmp/mcp.json         # explicit file, no prompt
```

Supported targets:

| Target | Global config | Project config | Entry format |
| --- | --- | --- | --- |
| `opencode` | `~/.config/opencode/opencode.json` | `./opencode.json` | `mcp.servers.<name>` |
| `claude` | `~/.claude.json` | `./.mcp.json` | `mcpServers.<name>` |
| `codex` | `~/.codex/config.toml` | `./.codex/config.toml` | `[mcp_servers.<name>]` |
| `cursor` | `~/.cursor/mcp.json` | `./.cursor/mcp.json` | `mcpServers.<name>` |
| `gemini` | `~/.gemini/settings.json` | `./.gemini/settings.json` | `mcpServers.<name>` |
| `antigravity` | `~/.gemini/config/mcp_config.json` | `./.agents/mcp_config.json` | `mcpServers.<name>` |
| `agents` | `~/.agents/mcp.json` | `./.agents/mcp.json` | `mcpServers.<name>` |

`MCP_NAME` defaults to `goray` and `MCP_ARGS` defaults to `serve`; names are
restricted to letters, digits, `_`, and `-`. `MCP_FORMAT` overrides format
inference for `MCP_CONFIG` (`opencode`, `claude`, `codex`, `cursor`, `gemini`,
`antigravity`, `agents`, or `generic`). `OPENCODE_CONFIG` remains available as an
OpenCode-only override. `CLAUDE_CONFIG_DIR` and `CODEX_HOME` are honored.
Project-scoped Codex configs load only for trusted projects.

Antigravity App/IDE never reads Gemini CLI's `~/.gemini/settings.json`; it reads
`~/.gemini/config/mcp_config.json` globally and `.agents/mcp_config.json` per
workspace. Antigravity also spawns MCP servers with cwd `/`, so the installer
writes `args: ["serve", "${workspaceFolder}"]` for `goray`. If your Antigravity
build passes `${workspaceFolder}` through literally, pin the repo with
`MCP_CWD=/absolute/path/to/repo`; that writes a `cwd` entry and omits the
positional `${workspaceFolder}` argument so the literal value cannot override
it. Restart Antigravity or use **Customizations → Installed → MCP Servers →
Restart** after installing.

The installer edits JSON/TOML files with `python3` and follows symlinked config
files. It refuses to rewrite JSONC files; use the client's own command for those.
When stdin is not a terminal and no target is supplied, `make install-mcp`
defaults to `opencode` for backwards compatibility.

Equivalent per-client commands:

```sh
opencode mcp add goray -- goray serve .
claude mcp add --scope user goray -- goray serve
codex mcp add goray -- goray serve
gemini mcp add --scope user goray goray serve
```

OpenCode V2 reads servers from `mcp.servers` (not directly under `mcp`). The generated configuration looks like:

```jsonc
{
  "$schema": "https://opencode.ai/config.json",
  "mcp": {
    "servers": {
      "goray": {
        "type": "local",
        "command": ["goray", "serve"]
      }
    }
  }
}
```

The local server's `cwd` defaults to the OpenCode workspace. Set `"cwd": "/path/to/repo"` only if you want a fixed repository.

The repository also includes `.opencode/skills/goray/SKILL.md`, which OpenCode discovers automatically (or loads via `@goray`).

## CLI

```text
goray <command> [flags] [path]

```

`[path]` defaults to `.` and is resolved upward to the nearest directory containing `go.mod` (file paths inside the module work as well). Commands can be run from any subdirectory, and nested Go modules resolve to their own root. Flags may appear before or after `[path]`.

| Command | Description |
| --- | --- |
| `goray serve [path]` | Run the MCP stdio server, optional shared HTTP MCP transport, and report UI |
| `goray export <html|md|dot> [path]` | Export an HTML report, Markdown map, or Graphviz DOT graph |
| `goray db <info|path|rm|prune|gc|export-summaries|import-summaries> [path]` | Inspect, locate, remove, prune, garbage-collect, or transfer SQLite caches |
| `goray index [path]` | Build and sync the semantic index once |
| `goray diff [base-ref|base..head] [path]` | Deterministic architectural delta vs a git ref or between two refs, with CI gates |
| `goray rules [path]` | Evaluate `.goray.yml` architecture layering rules and report file:line violations |
| `goray impact [base-ref] [path]` | Changed symbols, callers, exported API, and tests for a git ref or working tree |
| `goray version` | Print version (`-v` / `--version` also accepted) |
| `goray help [command]` | Show help for root or a specific command |

### `serve`

```sh
goray serve [path] [--db <path>] [--log-level off|error|info] \
  [--port <n>] [--port-range <n>] [--strict-port] [--host <addr>] \
  [--port-file <path>] [--tags <list>] [--goos <os>] [--goarch <arch>] \
  [--coverprofile <file>] [--workspace] [--retain-packages] \
  [--partial] [--summary-ttl <duration|never>] [--summary-capacity <n>] \
  [--open] [--report-switch] [--no-watch] \
  [--read-only] [--enable-tools <list>] [--disable-tools <list>] [--allowed-roots <paths>] \
  [--mcp-http <host:port>] [--mcp-token <token>] [--mcp-http-non-loopback]

```

* `--db <path>` — single-database override (default: split working and shared summary databases under the user cache dir; env `GORAY_DB`; supports `:memory:`).
* `--log-level <level>` — stderr verbosity: `off`, `error`, or `info` (default: `info`; env `GORAY_LOG_LEVEL`).
* `--port <n>` — preferred report UI port (default: `4321`; env `GORAY_PORT`; `0` lets the OS pick). On `EADDRINUSE`, the next free port is tried automatically.
* `--port-range <n>` — candidate window size after the preferred port (default: `100`; env `GORAY_PORT_RANGE`).
* `--strict-port` — fail instead of moving when the preferred port is busy (env `GORAY_STRICT_PORT=true`).
* `--host <addr>` — bind address (default: `127.0.0.1`; env `GORAY_HOST`). Non-loopback binds print a warning.
* `--port-file <path>` — write the chosen URL and PID to a file and remove it on clean shutdown (env `GORAY_PORT_FILE`). Useful for following a moved port from the Vite dev proxy.
* `--tags <list>` — Go build tags, comma- or space-separated (env `GORAY_BUILD_TAGS`).
* `--goos <os>` / `--goarch <arch>` — target platform for indexing (default: host; env `GORAY_GOOS`/`GORAY_GOARCH`). Platform-suffixed files (`x_windows.go`) are indexed for the requested target on any host; working databases are keyed by the normalized (GOOS, GOARCH, tags) set, with the host target keeping the historical path. Also accepted by `index`, `export`, `diff`, and `db`; MCP diff tools reuse the server target, and `project_info` reports `goos`/`goarch`.
* `--coverprofile <file>` — ingest a Go cover profile (`go test -coverprofile` output) to add executed statement coverage to hotspots, reports, and the `untested_hotspots` gate (env `GORAY_COVERPROFILE`). Without it, coverage behavior is unchanged and only static `test_covered` is reported. See [Static vs executed test coverage](#static-vs-executed-test-coverage).
* `--workspace` — index every module in the active `go.work` as one semantic graph.
* `--summary-ttl <value>` — summary retention TTL as a Go duration or `never` (default: `720h`; env `GORAY_SUMMARY_TTL`). `0` also disables age-based eviction.
* `--summary-capacity <n>` — maximum unreferenced summaries retained; `0` disables capacity eviction (default: `50000`; env `GORAY_SUMMARY_CAPACITY`).
* `--retain-packages` — keep type-checked ASTs for faster incremental rebuilds at the cost of substantially higher long-running memory use. By default, Goray releases these artifacts after each build and watched changes use a full rebuild.
* `--partial` — publish an index built from the production packages that type-check when other packages fail (default: `true`; use `--partial=false` for strict all-or-nothing startup). Failed packages and their reverse importers are excluded, `index_state` becomes `partial`, and `project_info`/`get_diagnostics` list the exclusions. A later healthy rebuild replaces the partial snapshot and clears the warnings.
* `--open` — open the local report URL in the default browser.
* `--report-switch` — enable project switching from the report UI (default: enabled on loopback binds, disabled on non-loopback binds; env `GORAY_REPORT_SWITCH`). The endpoint requires a same-origin JSON `POST`.
* `--read-only` — remove `run_tests`, `run_lint`, `reindex`, `upsert_summaries`, and `switch_project` from `tools/list` and reject direct calls to them (env `GORAY_READ_ONLY`). Useful for shared or untrusted agents that should only query the index.
* `--enable-tools <list>` — comma- or space-separated allowlist of MCP tool names. Only those tools are registered; unknown names are a usage error.
* `--disable-tools <list>` — comma- or space-separated MCP tools to remove. It composes with `--read-only` and cannot be combined with `--enable-tools`.
* `--allowed-roots <paths>` — comma- or space-separated existing directories. `root_dir`, `switch_project`, and the report project switch may only target a root equal to or beneath one of these trees. Paths are made absolute and symlink-free, so symlinked escapes are rejected. Omit it for the default unrestricted behavior.
* `--no-watch` — disable `fsnotify` watching and background reindexing. `project_info` and `GET /api/project` report `watching: false` with the reason in `watch_error`.
* `--mcp-http <host:port>` — additionally serve the same MCP tool registry over streamable HTTP at `http://<host:port>/mcp` (default: off; env `GORAY_MCP_HTTP`). An empty host means `127.0.0.1`. The stdio transport stays enabled, and every HTTP client shares this process's index, watcher, project sessions, and SQLite handles instead of spawning another `goray serve`.
* `--mcp-token <token>` — require `Authorization: Bearer <token>` on every HTTP MCP request (env `GORAY_MCP_TOKEN`). Optional on loopback and mandatory when the HTTP bind is not loopback.
* `--mcp-http-non-loopback` — explicit opt-in for a non-loopback `--mcp-http` address (env `GORAY_MCP_HTTP_NON_LOOPBACK`). The CLI also requires `--mcp-token`; neither stdio nor the report UI changes.

`serve` also runs a local read-only report UI and prints a Vite-style banner to **stderr**, keeping stdout reserved for MCP JSON-RPC:

```text
  goray dev

  ➜  Local:   http://127.0.0.1:4321/
  ➜  MCP:     stdio
  ➜  Press Ctrl+C to stop
  GORAY_REPORT_URL=http://127.0.0.1:4321/
```

With `--mcp-http 127.0.0.1:4331`, the banner also shows
`➜  MCP:     stdio + http://127.0.0.1:4331/mcp` and stderr adds a
machine-readable `GORAY_MCP_HTTP_URL=http://127.0.0.1:4331/mcp` line. The report
URL and MCP URL use independent listeners; `--port`/`--port-range` still apply
only to the report server, and the MCP address never silently falls back.

When the port moves, stderr also prints `Port 4321 is in use, trying another one...`. The
machine-readable `GORAY_REPORT_URL=` line stays on stderr so stdout remains a clean MCP
JSON-RPC channel. All candidate ports busy in non-strict mode is an error listing the tried
range; non-`EADDRINUSE` bind failures propagate unchanged.

The MCP stdio transport accepts one JSON-RPC object per line and negotiates the `2024-11-05`, `2025-03-26`, and `2025-06-18` protocol revisions. `initialize` echoes a supported client version and falls back to `2025-06-18` for unknown or missing versions. Each message is limited to 4 MiB: oversized lines are drained and answered with a `-32600` error (including size and `tools/call` guidance) without stopping the server. Batch arrays are rejected with a specific `-32600` error. When a `tools/call` supplies `params._meta.progressToken`, the server emits `notifications/progress` at tool start and completion; tool results are unchanged. `initialize` also advertises `resources` and `prompts` capabilities: `resources/list` exposes `goray://map` and `resources/templates/list` exposes `goray://module/{module}` (read via the corresponding tools, honoring `root_dir`/`workspace`/`format`/`detail` URI query params), and `prompts/list`/`prompts/get` provide static `architecture-audit` and `review-change-impact` workflow templates (the latter accepts an optional `base_ref` argument). No LLM calls are made server-side; prompts are templates clients expand locally.

The optional streamable-HTTP transport (`POST /mcp`) serves the same registry from the same process. A request must send one JSON-RPC object with `Content-Type: application/json`; batch arrays remain unsupported. Requests return `200` with one JSON-RPC response, notifications and canceled calls return `202 Accepted` with no body, and bodies over 4 MiB return `413`. `Accept` may include `application/json` and/or `text/event-stream`; this implementation always returns JSON and does not emit progress notifications over HTTP. `initialize` returns a random `Mcp-Session-Id` response header. The transport is stateless, but clients that echo that header on later requests get cancellation isolation, so one client's `notifications/cancelled` cannot stop another client's call with the same numeric request ID. Concurrent `tools/call` requests from all HTTP clients share the same concurrency limits as stdio.

HTTP security is deterministic and local by default. The handler validates `Host` against the configured listener authorities (loopback by default), rejects cross-origin `Origin` values and DNS-rebinding hostnames, validates the `Mcp-Session-Id` syntax, and can require a constant-time bearer token. A non-loopback `--mcp-http` address is refused unless `--mcp-http-non-loopback` and a non-empty `--mcp-token` are both supplied. The token is never printed or placed in a URL; pass it as `Authorization: Bearer <token>`. Stdio output remains untouched while HTTP clients are active.

The report reflects the current index snapshot and summary cache. The live page reads `GET /api/report` every five seconds and updates in place, preserving the active view, filters, selection, and graph zoom. Polls send `If-None-Match`; unchanged snapshots return `304 Not Modified` with a stable `generated_at`, so idle pages do not re-encode or re-render the report. The initial index builds in the background. File edits trigger debounced rebuilds; incoming queries wait briefly for an in-flight rebuild or serve the last healthy snapshot while reporting `index_state`. With `--partial=true` (the `serve` default), production parse/type errors publish a partial snapshot for the packages that did load instead of leaving startup with no index; failed packages and their reverse importers are listed as excluded. With `--partial=false`, production errors keep the last good snapshot and surface `error`. Test-only compile errors are surfaced as warnings either way.

The MCP `switch_project` tool repoints a running server at another module directory or `go.work` root without restarting it. The switch is serialized against other tool calls, starts indexing the new root in the background, and moves the report UI with it. The previous watcher and summary cache are closed after in-flight report requests finish. With `--db`/`GORAY_DB`, the pinned database keeps one working snapshot per canonical root and shares summary tables, so switching preserves both roots' working state. The `:memory:` override creates a fresh database per session.

Every project-scoped MCP tool (all tools except `switch_project`) also accepts optional `root_dir` and `workspace` arguments for a one-call override. The override resolves or reuses a cached session for that root without changing the default root reported by `project_info` or shown by the report UI. Omitting `root_dir` targets the active root; `workspace` alone reinterprets the active root as a `go.work` workspace. The server keeps up to 8 sessions and closes non-active sessions after 5 minutes idle, or sooner when the cache is full.

The report UI shows the active root, workspace flag, and index state. Its project selector lists recent roots and accepts a new path; it uses `GET /api/project` for state and same-origin JSON `POST /api/project/switch` to switch. Browser switching is enabled by default only on loopback binds; non-loopback binds require `--report-switch` (`GORAY_REPORT_SWITCH`). While the new root indexes, the previous graph stays on screen and the header shows `initializing` or `rebuilding`.

Watcher state is part of `project_info` and `GET /api/project`: `watching` is false when watching is disabled or startup failed, `watch_error` carries the reason, `watch_directories` is the number of watched directories, and `watch_skipped` lists directories that could not be watched. `last_rebuild_at` is the last successful index build time as an RFC3339 UTC timestamp. Unreadable subdirectories are logged to stderr and skipped without disabling the rest of the tree; when the OS watch limit is exhausted the warning includes a platform-specific remedy (for example `fs.inotify.max_user_watches` on Linux). The live report header shows a `not watching` badge while the watcher is inactive. `project_info` also reports `server_version`, `server_commit`, and `server_built_at` identifying the running binary, so a stale `serve` process left over from before an upgrade (which answers newer tools with `Unknown tool`) is detectable from tool output alone; panics recovered by guarded `go/types` helpers during indexing are recorded on the snapshot and surfaced as `recovered_panics` in `project_info` and `get_diagnostics` (clean builds report none).

Server-side restrictions are opt-in and leave the default behavior unchanged. `--read-only` (or `GORAY_READ_ONLY`) removes `run_tests`, `run_lint`, `reindex`, `upsert_summaries`, and `switch_project`; `--enable-tools` or `--disable-tools` refine the registry by name. Removed tools are absent from `tools/list`, and a direct `tools/call` returns a `disabled by server policy` error instead of invoking them. `--allowed-roots` confines `root_dir` overrides, `switch_project`, the initial serve path, and the report project switch to canonical directories and their descendants; an outside target fails before a session is opened. `project_info` reports the active policy additively through `read_only`, `enabled_tools`/`disabled_tools`, and `allowed_roots`.

### `export`

```sh
goray export <html|md|dot|json|mermaid> [path] [-o <file>] [--db <path>] [--tags <list>] [--goos <os>] [--goarch <arch>] [--coverprofile <file>] [--timeout <duration>] [--workspace] [--module <name>|--package <path>] [--open]

```

* `-o, --out <file>` — write to a file instead of `stdout`.
* `--db <path>` — SQLite cache path used to enrich `html`/`md` exports with cached summaries.
* `--tags <list>` / `--workspace` — same build-tag and `go.work` semantics as `serve`/`index`.
* `--goos <os>` / `--goarch <arch>` — target platform for indexing (default: host; env `GORAY_GOOS`/`GORAY_GOARCH`).
* `--coverprofile <file>` — include executed coverage (`coverage_pct`, `executed`) on exported symbol rows and hotspots where applicable (env `GORAY_COVERPROFILE`); missing or stale profiles warn on stderr.
* `--timeout <duration>` — indexing deadline (for example `10m`). The default is no timeout; `0` also disables it.
* `--module <name>` / `--package <path>` — scope non-HTML exports (mutually exclusive): `md`/`json` render the module page (for `--package`, its owning module); `dot`/`mermaid` render a package subgraph (all module packages, or the package plus its transitive intra-module dependencies for `--package`).
* `--open` — open the generated report in the default browser (`html` only). Without `-o`, writes to `$TMPDIR/goray-<repo-slug>-report.html` and prints the path to `stderr`.

```sh
goray export html --open
goray export html -o report.html /path/to/repo
goray export md -o ARCHITECTURE.md
goray export dot | dot -T svg > deps.svg
goray export json -o map.json
goray export mermaid --package internal/index .
goray export md --module internal/index .

```

### `completion`

```sh
goray completion <bash|zsh|fish>
```

Prints a shell completion script for `goray` subcommands and flags to stdout, e.g. `goray completion bash >> ~/.bash_completion`, `goray completion zsh > "${fpath[1]}/_goray"`, or `goray completion fish > ~/.config/fish/completions/goray.fish`.

The HTML export is a single offline file with all CSS, JS, and indexed metadata embedded (no external assets, no source dumps). The UI is a React + TypeScript + Tailwind build compiled by Vite into `internal/render/dist/report.html` and embedded with `go:embed`. It includes a viewport-locked workbench with graph, hotspots, interfaces, and explorer views, a resizable inspector, and a `Cmd+K` command palette. The committed artifact means `go install`, `go build`, and `go test` never require Node.js.

### `db`

```sh
goray db path [path] [--db <path>] [--summaries]
goray db info [path] [--db <path>]
goray db rm [path] [--summaries] [--all] [--dry-run] [--force] [--db <path>]
goray db prune [--dry-run] [--force]
goray db gc [path] [--dry-run] [--ttl <duration|never>] [--capacity <n>] [--db <path>]
goray db export-summaries [path] [-o <file>] [--db <path>]
goray db import-summaries <file> [--all] [--db <path>]
```

`db path` prints only the resolved working database path to `stdout` without
indexing or creating the file:

```sh
sqlite3 "$(goray db path)"
```

`db path --summaries` prints only the shared summary database path. `db info`
prints JSON statistics, includes both `db_path` and `summary_db_path`, and
reports the persisted `last_gc` result after the first collection pass.

`db rm` is safe by default:

```sh
goray db rm                 # current checkout's working DB + -wal/-shm only; summaries untouched
goray db rm --summaries     # shared summary DB only; working DB untouched
goray db rm --all           # both DBs and all sidecars
goray db rm --dry-run       # print exact files and byte sizes, delete nothing
goray db rm --db /path/x.db # explicit single DB; --db :memory: fails with exit code 2
```

Removal is idempotent (a missing DB prints `nothing to remove` and exits 0).
Before deleting, `db rm` acquires an exclusive SQLite lock; if another process
(such as `goray serve`) holds the DB it fails with exit code 1 unless `--force`
is passed. An explicit `--db` / `GORAY_DB` target is treated as a single DB,
including its `-wal` and `-shm` sidecars.

`db prune` scans `<user-cache>/goray/worktrees/*.db`, reads the `canonical_root`
persisted during `Sync`, and removes only databases whose checkout directory no
longer exists. It never touches `summaries/`, and skips locked or unannotated
databases while reporting them in the output.

A corrupt or non-SQLite file at a cache path no longer blocks the CLI. On open,
goray moves the file (and its `-wal`/`-shm` sidecars) to
`<name>.corrupt-<timestamp>`, recreates an empty database, and prints a warning
to **stderr**. Working state is safe to regenerate. A quarantined summary
database keeps saved summaries in the moved copy; analysis continues with an
empty cache until the summaries are restored or re-upserted. Runtime cache
failures (for example an unwritable cache directory) never discard the live
in-memory index: `serve` keeps answering analysis calls, summary tools report
that the cache is unavailable, and `project_info` plus `GET /api/project`
expose `cache_error` and `cache_failures` (and `cache_quarantined` after a
recovery).

`db gc` evicts unreferenced summaries by age and capacity and prints a JSON
report with `removed_summaries`, `removed_history`, `removed_bytes`, the oldest
removed age, the applied limits, and (with `--dry-run`) an `entries` list of the
exact rows that would be deleted. `--dry-run` never changes the database and is
not recorded as the last GC result. A normal pass persists its result as
`summary_meta.last_gc`, which `db info` and the `project_info` MCP tool expose.

```sh
goray db gc --dry-run                 # list eviction candidates only
goray db gc --ttl 2160h               # 90 days instead of the default 720h
goray db gc --ttl never               # disable age-based eviction
goray db gc --capacity 0              # disable capacity eviction
```

Retention defaults to 720h (30 days) and 50,000 unreferenced summaries. Set
`GORAY_SUMMARY_TTL` / `GORAY_SUMMARY_CAPACITY` or the matching
`--summary-ttl` / `--summary-capacity` flags on `serve`. A TTL of `never` or `0`
disables age-based eviction; capacity `0` disables capacity eviction. Invalid
values fail the invoking command with an actionable error.

GC treats a summary as live when any known worktree database still references
its content hash. By default it scans `<user-cache>/goray/worktrees/*.db`;
when the summary database lives in the standard shared layout, a branch that has
been idle past the TTL is therefore preserved as long as its worktree database
still references that summary. An unreadable or locked worktree database aborts
deletion rather than risking a blind eviction, and non-zero removals are logged
at info level with the row count and oldest age.

`db export-summaries` writes the summary cache as deterministic JSONL, one
record per line, sorted by canonical `symbol_id` then `content_hash`:

```json
{"symbol_id":"sym:example.com/app/pkg.Work","content_hash":"…","self_hash":"…","dep_hash":"…","dep_manifest":[…],"kind":"func","prompt_version":"v3","model_id":"model-id","summary":{"intent":"…","side_effects":["none"],"invariants":[]}}
```

Records contain no timestamps, so exports are safe to commit, review, diff, and
share. `dep_manifest` is optional and additive: new records include the compact
dependency-component manifest used for staleness reasons, while legacy records
without it remain importable and fall back to generic `deps_changed` reasons. `-o`/`--out` writes atomically through a temporary file; without it the
JSONL stream goes to stdout. Export works in split mode, single-database mode,
and with an explicit `--db path`.

`db import-summaries` streams an export, validates every record with the same
schema rules as `upsert_summaries`, and inserts it into the summary database. Run
`goray index` first: by default, records are inserted only when their
`self_hash`, `dep_hash`, `content_hash`, and `kind` match the current working
tree, so stale backups cannot pollute synced lookups. Pass `--all` to restore
records that no longer match (they remain visible as `hard_stale`/`soft_stale`
baselines). Existing rows are never overwritten: identical records report
`unchanged`, and records that share a content hash but carry a different summary
report `conflict`. The JSON report lists every input line with its status and
error. Invalid or mismatched lines never abort the rest of the import; the
command exits `1` only when the file cannot be read, is empty, or every record
fails validation.

A CI workflow can restore summaries, reindex, import, and upload the refreshed
export as an artifact:

```yaml
- uses: actions/cache@v4
  with:
    path: .goray-summaries.jsonl
    key: goray-summaries-${{ hashFiles('go.sum') }}-${{ github.sha }}
    restore-keys: goray-summaries-${{ hashFiles('go.sum') }}-
- run: goray index .
- run: test ! -f .goray-summaries.jsonl || goray db import-summaries .goray-summaries.jsonl
- run: goray db export-summaries -o .goray-summaries.jsonl
- uses: actions/upload-artifact@v4
  with:
    name: goray-summaries
    path: .goray-summaries.jsonl
```

Additive summary schema changes do not require a prompt version bump: optional
JSON fields are tolerated and preserved, and new `side_effects` values are
accepted by extending the shared enum in `internal/cache/summary_validate.go`.
Only changes to hashing or previously valid semantics bump `PromptVersion` and
invalidate old cache keys. Prompt version `v3` gates behavior-aware dependency
hashing: function/method `dep_hash` entries include the callee's deterministic
effect-set fingerprint (propagated over direct and function-value edges) in
addition to its signature, and interface dispatch edges are hashed by the
interface method signature rather than the expanded implementation list.
Adding or removing an interface implementation changes only an advisory
low-severity `implementation_set` marker, not `dep_hash`. Legacy `v2` cache and
export records remain stored/exportable but are skipped by `v3` lookups and
imports with `prompt_version_mismatch`.

### `index`

```sh
goray index [path] [--db <path>] [--tags <list>] [--goos <os>] [--goarch <arch>] [--coverprofile <file>] [--timeout <duration>] [--workspace] [--partial] [--json]
```

Builds the semantic index exactly once and syncs `working_symbols` and
`working_edges` to SQLite. It does not start fsnotify, the MCP stdio server, or
the local report UI. `--timeout <duration>` bounds the build (for example
`10m`); the default is no timeout, and `0` also disables it. `--coverprofile
<file>` (or `GORAY_COVERPROFILE`) additionally ingests executed statement
coverage and reports a `Cover:` line plus the `coverage_profile`,
`coverage_mode`, and `coverage_warnings` JSON fields; profile problems print a
warning and never fail the build.

```sh
goray index
goray index /path/to/repo --json
goray index --db :memory: .
```

`--json` emits a single object with `root`, `module_path`, `module_paths`,
`build_tags`, `goos`, `goarch`, `workspace`, `partial`, `excluded_packages`,
`build_mode`, `db_path`, `summary_db_path`, `packages`, `files`, `symbols`,
`edges`, `eligible`, `synced`, `coverage_percent`, `warnings`,
`coverage_profile`, `coverage_mode`, `coverage_warnings`, and `duration_ms`.
The three coverage fields are additive and omitted when no profile is used.

Build tags accept comma- or space-separated values and `GORAY_BUILD_TAGS`.
Normalized tag sets get a distinct working DB (order-independent), so
`--tags integration` never overwrites the default snapshot; the shared summary
DB stays content-addressed. Files gated behind `//go:build` tags participate in
test reachability and dead-code analysis only when their tags are active.

`--workspace` (or a workspace-root path containing `go.work` without `go.mod`)
loads every `use` module into one semantic graph. `GOWORK=off` disables
workspace detection; a path inside one module still resolves to that module
unless `--workspace` is explicit.

Production parse/type errors exit `1` without overwriting an existing healthy
working snapshot by default. `--partial` instead builds from the packages that
type-check, exits `0`, reports `partial: true` with `excluded_packages`, and
prints a warning to stderr; the excluded set includes the failed packages and
their reverse importers. Errors confined to `*_test.go` files sync production
state, print warnings to stderr, and exit `0` in both modes.

### `diff`

```sh
goray diff [base-ref|base..head] [path] [--head <ref>] [--format md|json|sarif] [--fail-on <gates>] [--config <file>] [-o <file>] [--timeout <duration>] [--tags <list>] [--goos <os>] [--goarch <arch>] [--coverprofile <file>] [--workspace] [--partial]
```

Indexes the working tree against a temporary detached git worktree of
`base-ref` (default `HEAD`) without touching the user's checkout, then reports:

* new and resolved cross-module cycles;
* removed/modified exported symbols (breaking) and added exported symbols;
* newly added exported symbols without a leading doc comment, excluding
  generated files and `*_test.go` files;
* new untested production functions with cyclomatic complexity >= 10, plus the
  largest complexity/LOC deltas;
* newly introduced and newly removed dead symbols;
* new and resolved `.goray.yml` architecture layering violations, each with the
  exact importing `file:line`;
* package, file, LOC, symbol, cross-module edge, and untested-hotspot counters.

`--coverprofile <file>` (or `GORAY_COVERPROFILE`) attaches executed statement
coverage to the head side of the comparison. `untested_hotspots` then treats a
complex function as tested only when the profile observed at least one executed
statement (in addition to new hotspots, deltas from static test-covered base
functions to unexecuted head functions are reported as `coverage_lost`).
Without a profile the gate uses static test reachability exactly as before.
Hotspot entries add `coverage_pct` and `executed` when coverage is loaded, and
profile warnings appear in `coverage_warnings` and on stderr.

`base..head` (or `base-ref --head <ref>`) compares two committed revisions.
Both revisions are indexed in detached temporary worktrees, and the working
tree is never read or modified. JSON reports the input labels in `base_ref` and
`head_ref` and the resolved commit SHAs in `base_commit` and `head`. Markdown
shows both refs and commits.

`--fail-on` accepts `cycles`, `dead_code`, `dead_code_unreachable`,
`breaking_api`, `undocumented_api`, `untested_hotspots`, and `layering`
(comma-separated). `dead_code_unreachable` computes the `dead_code` section
in reachability mode — symbols not reachable from entry points,
initializers, tests, or exported open-world API, including
mutually-recursive clusters that plain reference counting keeps live; the
MCP `get_dead_code` tool exposes the same via `mode=unreachable` (plus a
`kinds` filter for type/var/const/field candidates). `undocumented_api` fails
only when head adds an exported symbol that has no leading doc comment;
documentation debt that already existed in `base-ref`, generated files, and test
files never trigger it. The `layering` gate reads `.goray.yml` once (or
`--config <file>`) and evaluates both sides with the same rules, so it fails
only when head introduces a violation that is absent from base. Invalid rules
exit `2` with the config path and validation error. Triggered gates exit `1`;
success exits `0`. A missing git repository or unresolvable ref exits `2`.
Temporary worktrees are always removed, including on error. `-o, --out <file>`
writes the report through a temp file and atomic rename, and `--timeout
<duration>` bounds the run (default `2m`; `0` disables it). Diff gates stay
strict unless `--partial` is passed; partial comparisons add `partial: true` and
`excluded_packages` to JSON reports. JSON also adds `undocumented_api` and
`layering`.

```sh
goray diff main --fail-on cycles,breaking_api,undocumented_api
goray diff main --fail-on layering
goray diff v0.3.0..v0.4.0 --format json
goray diff v0.3.0 --head v0.4.0
goray diff origin/main . --format json -o diff.json
goray diff main --timeout 5m
goray diff main --format sarif --fail-on cycles,dead_code,breaking_api,undocumented_api,untested_hotspots,layering -o goray.sarif
goray diff main --coverprofile cover.out --fail-on untested_hotspots
```

With `--format sarif`, the report is emitted as SARIF 2.1.0 (one result per
finding, stable rule IDs `goray/cycles`, `goray/breaking_api`,
`goray/undocumented_api`, `goray/dead_code`, `goray/untested_hotspots`,
`goray/layering`, locations where known) for GitHub code scanning. The
composite GitHub Action in this repository (`action.yml`) installs a released
goray, runs the diff with gates against the PR base, uploads the SARIF, and
optionally maintains a single Markdown PR comment:

```yaml
jobs:
  goray:
    runs-on: ubuntu-latest
    permissions:
      contents: read
      security-events: write   # upload SARIF to code scanning
      pull-requests: write     # only needed with comment-pr: "true"
    steps:
      - uses: actions/checkout@v7
        with:
          fetch-depth: 0       # goray diff indexes the base ref
      - uses: yanulabs/goray@main
        with:
          goray-version: v0.5.0
          comment-pr: "true"
```

### `rules`

```sh
goray rules [path] [--config <file>] [--format md|json] [--tags <list>] [--workspace] [--timeout <duration>]
```

Indexes the project and evaluates the declarative rules in `.goray.yml`
(searched from the indexed root upward to the enclosing git root) or the file
passed with `--config` (relative paths resolve against the indexed root). Output
lists every violation with its rule, source and
target package, message, and exact importing `file:line`. The command exits `0`
when the config is valid even if it finds violations, exits `2` for an
unreadable config or an invalid layer/glob/direction, and exits `1` for an
indexing failure. Use `goray diff --fail-on layering` to fail CI only on newly
introduced violations.

```yaml
rules:
  layers:
    cmd: ["cmd/**"]
    render: ["internal/render", "internal/render/**"]
    cache: ["internal/cache", "internal/cache/**"]
    index: ["internal/index", "internal/index/**"]
  deny:
    - name: render-no-cache
      from: render
      to: cache
      message: internal/render must not depend on the cache
    - name: nothing-imports-cmd
      from: "*"
      to: cmd
  allow:
    - name: cmd-internal
      from: cmd
      to: cmd
  no_test_only_imports: true
```

Schema and semantics:

* `layers` maps a layer name to package or module globs. A package matches when
  any glob matches its full import path, its module-relative path, its module
  name, or `mod:<module>`. `*` matches within one path segment, `**` crosses
  segments, and `dir/**` also matches `dir` itself. A glob that matches no
  package is a config error.
* `deny` rules forbid dependency edges from `from` to `to`. `from`/`to` name a
  layer, or `*` for any package. `include_tests` defaults to `true`; set it to
  `false` to ignore `*_test.go` imports. `name` and `message` are optional;
  names default to `from->to` and must be unique.
* `allow` rules suppress matching deny rules (and the test-only-import check)
  for their `from`/`to` layers. This is the escape hatch for intentional
  exceptions; `include_tests` follows the same default.
* `no_test_only_imports: true` rejects production imports whose target package
  has only test files (for example an internal test-support package).
* Unknown YAML keys, unknown layer references, duplicate rule names, invalid
  globs, and globs that match no package are rejected. Layer matching and
  violation ordering are deterministic.

The repository ships its own [`.goray.yml`](.goray.yml) example: `internal/render`
must not import `internal/cache`, and nothing may import `cmd/*`.

### `impact`

```sh
goray impact [base-ref] [path] [--format md|json] [--files <paths>] \
  [--depth <n>] [--caller-limit <n>] [--limit <n>] [--offset <n>] \
  [--tags <list>] [--workspace] [--partial]
```

Indexes the working tree and a temporary detached worktree of `base-ref`
(default `HEAD`, including staged and unstaged changes), parses
`git diff --unified=0` hunks, and maps changed line ranges to symbols:

* added symbols come from the live working-tree index;
* removed and renamed symbols are resolved from the base index;
* modified symbols are matched by ID across both indexes.

For every changed symbol the report includes direct references, bounded
transitive callers, affected interface implementations, `exported_api` and
`breaking_api` flags (using the same rules as `goray diff`), the concrete test
entry points (`Test*`, `Benchmark*`, `Fuzz*`, `Example*`) that statically reach
it, and its covering test packages. Top-level `tests`, `test_packages`,
`untested_changes`, and `breaking_api` sections summarize the diff, and
`limit`/`offset` paginate the changed-symbol list. `--files` restricts the
analysis to specific repository- or module-relative paths.

```sh
goray impact
goray impact main
goray impact origin/main . --format json > impact.json
goray impact --files internal/index/impact.go
```

## Storage and caching

By default, storage is split into two SQLite databases outside the repository so
nothing needs to be gitignored:

```text
<os.UserCacheDir()>/goray/worktrees/<dir-slug>-<sha256(canonicalRoot)[:12]>.db
<os.UserCacheDir()>/goray/summaries/<mod-slug>-<sha256(modulePath)[:12]>.db
```

The **working database** is checkout-local and ephemeral. It stores only
`working_symbols`, `working_edges`, and checkout schema metadata. Symlinks are
resolved before hashing the canonical root, so every `git worktree` checkout
and moved directory gets an isolated snapshot.

The **summary database** is content-addressed and shared. It stores only
`summary_cache`, `symbol_history`, and summary schema metadata. `<mod-slug>` is
derived from the last segment of the module path in `go.mod` (lowercase
`a-z0-9._-`, max 32 chars, fallback `module`). Worktrees and clones of the same
module resolve to the same file, so a summary cached for a content hash is
immediately reusable across branches.

`--db` and `GORAY_DB` (including `:memory:`) switch to single-database mode:
all tables live in that one database and no shared summary file is created.
Pinned databases scope `working_symbols` and `working_edges` by
`canonical_root`, so one file can hold working snapshots for several project
roots while summary tables stay shared; schema v3 migrates existing working
rows from `cache_meta.canonical_root`. `:memory:` remains per cache handle, so
each project switch starts with an empty working database.

* **Concurrency:** the summary database is attached per SQLite connection with
  WAL and a 5000 ms busy timeout. Working-state syncs never write summary
  tables, and summary upserts/GC/LRU flushes never write working tables; no
  transaction spans both databases.
* **Canonical IDs:** line-independent identifiers (`mod:`, `pkg:`, `file:`,
  `sym:`) so cached entries survive line shifts, file moves, and branch switches.
* **Semantic hashing:** normalized AST combined with resolved `go/types`
  signatures and compiler directives, using a cycle-safe `sig_hash` /
  `self_hash` / `dep_hash` / `content_hash` chain. Since prompt version `v3`,
  function/method dependency hashes also include bounded transitive effect-set
  fingerprints for direct/function-value callees (so a callee that starts doing
  file I/O soft-stales its callers), and interface dispatch edges hash the
  interface method signature rather than every concrete implementation.
* **Staleness states:** `synced`, `soft_stale` (dependencies changed),
  `hard_stale` (symbol changed), `missing`, and `not_eligible`. Direct lookup
  always checks `(content_hash, prompt_version)` before consulting
  `symbol_history`, so both branches of a worktree pair stay synced
  independently. `get_summary_context` adds a machine-readable `stale_reasons`
  list with `reason` (`signature`, `behavior`, `implementation_set`, `content`,
  `self_changed`, or `deps_changed`), `severity` (`high` or `low`),
  `dependency_id`/`dependency_kind`, `edge_kind`, optional `member`, and
  `detail`; low-severity `implementation_set` markers are advisory and do not
  change `sync_state`.
* **Eligibility:** generated files and `*_test.go` symbols remain indexed for
  navigation and impact analysis, but are excluded from summary eligibility and
  production risk hotspots.
* **Deterministic effects:** indexing records direct side effects (`go`, panic,
  package-variable and receiver writes, and a conservative stdlib table for
  filesystem, network, exec, database, and environment calls) and propagates
  them over the call graph, including interface dispatch and function values.
  `get_effects` exposes the evidence and first call path; summary context and
  `upsert_summaries` use the same v2 `side_effects` enum without a prompt
  version bump.
* **Module grouping:** uses `modules/<name>` when present; otherwise
  `cmd/<name>`, `internal/<name>`, `pkg/<name>`, or the first path segment
  (`root` for top-level packages).
* **Maintenance:** batched LRU access tracking with periodic garbage collection
  and optimistic hash checks on write. GC scans known worktree databases before
  eviction, so shared summaries referenced by another branch are not deleted
  merely because the current checkout has not read them recently. Retention is
  configurable through `GORAY_SUMMARY_TTL`, `GORAY_SUMMARY_CAPACITY`,
  `--summary-ttl`, and `--summary-capacity`; `goray db gc --dry-run` previews
  eviction.
* **Portability:** `goray db export-summaries` emits deterministic, timestamp-free
  JSONL keyed by canonical symbol ID, and `goray db import-summaries` revalidates
  hashes against the current index before inserting. The export is a safe cache
  backup and CI artifact; importing never overwrites a conflicting summary.

## MCP tools

Every tool advertises MCP `annotations`: read-only queries set `readOnlyHint: true`, `destructiveHint: false`, `idempotentHint: true`, and `openWorldHint: false` so clients can auto-approve them. `upsert_summaries`, `reindex`, and `switch_project` are idempotent writers; `run_tests` and `run_lint` execute local commands. `serve --read-only`, `--enable-tools`, `--disable-tools`, and `--allowed-roots` can narrow the registry and project scope; `project_info` reports the active restrictions.

When the live index is partial, `project_info` and `get_diagnostics` report `index_state: partial`, `partial: true`, and `excluded_packages`. Tools whose answers depend on the complete package graph — `get_dead_code`, `get_impact_analysis`, `get_hotspots`, and `get_codebase_map` — add the same `partial` and `excluded_packages` fields so callers can avoid treating missing-package results as definitive.

Documentation coverage treats a symbol as documented when its leading doc
comment is non-empty after trimming whitespace. `get_api_surface`,
`get_codebase_map`, and `get_module_overview` exclude `*_test.go` symbols
always and generated symbols by default; `include_generated=true` (API surface
and module overview) includes generated exports in coverage. Percentages are
rounded to one decimal place and are `0` when a package or module has no
exported symbols.

### Static vs executed test coverage

`test_covered` is computed statically: goray walks the type-checked call graph
from `*_test.go` functions and marks production functions that are reachable.
This works without running tests, but a statically reachable function can still
never execute (branches, skipped paths, mocks, or tests filtered by build tags).

Supplying `--coverprofile <file>` (or `GORAY_COVERPROFILE`) on `serve`,
`index`, `export`, or `diff` adds executed statement coverage parsed from Go
cover profile output (`mode: set`, `count`, or `atomic`). Profile blocks are
merged across files/packages and mapped onto indexed function line ranges, then
exposed alongside the unchanged static field:

* `coverage_pct` — executed statement percentage for the function (`0` when no
  block matched or every matched block had count `0`);
* `executed` — true only when the profile observed at least one executed block
  for the function (false for a statically reachable function with count `0`);
* `test_covered` — the existing static reachability flag, unchanged.

Without a profile, output is identical and `coverage_pct`/`executed` are
omitted. Missing, unreadable, malformed, or stale profiles (unknown files or
unmatched function line ranges) never fail the command; they produce clear
warnings (stderr for CLIs, `coverage_warnings` in JSON/MCP responses,
`project_info.coverage_warnings` for serve) and fall back gracefully. MCP
`get_hotspots` and `get_architecture_diff` accept a per-call `coverprofile`
argument (string or array) that overrides the server-configured profile.

`get_hotspots` supports `sort_by=coverage` (lowest coverage first; also accepts
`coverage_pct`), `executed=true|false`, `executed_only`, and `unexecuted_only`.
The legacy `untested_only` filter remains static test unreachability. When a
profile is supplied to `diff` or `get_architecture_diff`, the
`untested_hotspots` gate evaluates executed coverage instead of static
reachability.

### Architecture and dependencies

| Tool | Purpose |
| --- | --- |
| `project_info` | Index state, module path, working and summary DB paths, watcher status (`watching`, `watch_error`, `last_rebuild_at`), active serve policy (`read_only`, `enabled_tools`/`disabled_tools`, `allowed_roots`), last summary GC result, symbol counts, load errors |
| `get_diagnostics` | Structured `package`/`file`/`line`/`col`/`kind`/`message` compile diagnostics with `include_tests` and `package` filters; production errors keep the last healthy snapshot |
| `get_codebase_map` | Compact module scorecard with generated, untracked, and `doc_coverage` rollups (`exported`, `documented`, `undocumented`, `coverage_percent`), cached module summaries, cross-module edge counts, cycles, large files, top hotspots (with optional `coverprofile` executed coverage), pagination metadata; `detail`, `summary_only`, `top_modules`, `sort_by`, `tracked_only` (`md`/`json`/`dot`/`mermaid`) |
| `get_module_overview` | Compact package rollups with per-package `doc_coverage`, dependency edges, large files, top hotspots with optional `coverprofile` executed coverage, and the cached module summary with `include_generated`; `detail=full` for the legacy projection (`md`/`json`) |
| `get_dependency_graph` | Package BFS dependency graph and fan-in/fan-out ranking (`json`/`mermaid`/`dot`) |
| `explain_dependency` | Exact imports, `file:line` symbol usages, blank/dot imports, enclosing callers, and counters behind a module/package edge |
| `get_external_dependencies` | go.mod/go.work direct and indirect requirements with import counts and fan-in, exact `file:line` external symbol usages and enclosing callers, direct/transitive usage and declared-but-unused flags, indirect-imported-directly detection, optional stdlib, pagination, and vulnerable-symbol reachability |
| `get_architecture_diff` | Deterministic architecture diff against `base_ref` (default `HEAD`) and either the live working tree or an optional `head_ref` commit, including newly added `undocumented_api` exports, optional `fail_on` gates including `layering` and `config`, and optional `coverprofile` executed coverage for `untested_hotspots`; reuses the live working-tree snapshot unless `head_ref` is set, and returns CLI-identical JSON |
| `get_architecture_rules` | Validates and evaluates `.goray.yml` layering rules: named package/module layers, deny/allow dependency edges, and optional test-only-import rejection; returns every current violation with exact importing `file:line` (`format`, `config`, plus per-call `root_dir`/`workspace`) |

### Symbols, calls, and impact

| Tool | Purpose |
| --- | --- |
| `lookup_symbol` | Canonical ID/full Go path/repo-relative/fuzzy symbol lookup with cached or enclosing summary metadata |
| `search_symbols` | Discover symbols by partial name or fuzzy typo across the index, ranked by match quality then fan-in, with kind/module/package/exported/test filters and deterministic pagination |
| `get_api_surface` | Paginated exported symbols with `documented` true/false filtering (composes with `kind` and pagination), per-symbol `documented` flags, package `doc_coverage`, generated-symbol collapsing, and cached summary metadata |
| `get_references` | Paginated type-checked references with enclosing caller and `file:line`; `offset`, `include_tests`, `module`, and `package` filters plus `next_offset` |
| `get_call_graph` | BFS callers/callees with typed `direct` and in-module `interface_dispatch` edges |
| `find_call_path` | Deterministic shortest call chains between two functions/methods with per-hop `file:line`, `edge_kind` (`direct`/`interface_dispatch`/`func_value`), and reverse-path hints |
| `get_effects` | Direct and transitive side effects over direct/interface-dispatch/function-value call edges, with `file:line` evidence, first call path per effect, concurrency signals, and v2-enum `suggested_side_effects`; `depth` defaults to 8, `limit` to 50 |
| `find_implementations` | `go/types.Implements` interface-to-type matrix, including test mocks |
| `get_impact_analysis` | Kind-aware blast radius: implementations, test mocks, direct refs, composite literals, transitive callers, test packages, and concrete `tests_to_run` names for `go test -run` |
| `get_tests_for` | Static test reachability in both directions: production symbol to runnable test entries with deterministic shortest `path` and `file:line`, or test entry to the production symbols it reaches; `direction`, `depth`, `limit`/`offset` |
| `get_change_impact` | Changed symbols for `base_ref` or the working tree, with bounded callers, implementations, exported/breaking API flags, concrete reaching tests, covering test packages, and untested changes; reuses the live snapshot and matches `goray impact --format json` |
| `get_dead_code` | Dead functions/methods (unreferenced by default; `mode=unreachable` for reachability, `kinds` for type/var/const/field candidates) with closed-world, interface, generated, module, and grouped filters |
| `get_symbol_cycles` | Intra-package symbol cycles (strongly connected components of mutually dependent types/functions) plus per-package cohesion rollups; `package_prefix`/`module`, `min_size`, test/generated inclusion, and component `limit` filters |
| `get_hotspots` | Rank funcs/files/types by risk, complexity, LOC, fan-in, or lowest executed coverage; static test reachability, optional `coverprofile`, `coverage_pct`/`executed` fields, `executed`/`executed_only`/`unexecuted_only` filters, and module/generated/untracked filters |
| `get_function_body` | Source body, LOC, and cyclomatic complexity for funcs, methods, and type declarations; batched `symbol_ids` (max 10) and optional doc comments |

Test reachability is retained at build time as a per-test symbol set behind `test_covered`. Each walk is capped at 5,000 nodes and each test records at most 2,000 production symbols; impact results cap concrete tests at 200. On this repository that mapping currently holds about 725 tests and 175k links (roughly 2.8 MiB of string headers plus map buckets). Test-to-symbol queries are map lookups; symbol-to-test queries are one bounded reverse walk. `get_tests_for` and `get_impact_analysis` paginate or truncate with explicit `truncated`/`tests_to_run_truncated` flags.

### Summary cache

| Tool | Purpose |
| --- | --- |
| `list_stale_summaries` | Eligible symbols missing or stale, ordered bottom-up |
| `get_summary_context` | Schema, hashes, staleness, machine-readable `stale_reasons` (signature/behavior/implementation_set with dependency ID/kind and high/low severity), source, dependency context (batched up to 25), plus `suggested_side_effects`/`inferred_effects` and `suggested_concurrency` for functions and methods |
| `upsert_summaries` | Validate and store structured JSON summaries with hash conflict checks; inferred-effect omissions warn by default, and `strict: true` turns contradictions into validation errors |
| `get_summary_coverage` | Coverage breakdown by kind and module |

### Verification and control

| Tool | Purpose |
| --- | --- |
| `run_tests` | Run `go test -race -count=1` on string or array package patterns, forwarding server build tags; optional `race` (default true, auto-disabled with a note when cgo is unavailable), `timeout_seconds` (default 180, bounded by `serve --run-tests-max-timeout`), `short`, `verbose`, `json`, and `coverprofile` |
| `run_lint` | Run `golangci-lint run`, falling back to `go vet` |
| `reindex` | Force a full index rebuild and working-state sync |
| `switch_project` | Repoint the running server and report UI at another module or `go.work` root; serialized against other tool calls and keeps one working snapshot per root when a database file is pinned |

## Layout

```text
cmd/goray                CLI entrypoint, subcommand routing, versioning
internal/index           go/packages + go/types indexer, hashing, eligibility
internal/layering        .goray.yml rules config, glob matching, and evaluation
internal/diff            architecture diff comparison and git worktree loading
internal/cache           SQLite schema, working state, summary store, GC
internal/watch           fsnotify watcher with debounced rebuilds
internal/mcp             JSON-RPC 2.0 stdio + streamable-HTTP transport
internal/tools           MCP tool registry and handlers
internal/report          HTML report view-model builder
internal/render          Markdown/DOT/HTML renderers and embedded web assets
internal/render/dist     Committed single-file Vite build (report.html)
web                      Quarantined React/TypeScript/Tailwind report source
.opencode/skills/goray   OpenCode skill definition
scripts/mcp-config.py    MCP client config installer for make install-mcp

```

## Development

```sh
make verify       # gofmt check, go vet, go test -race -count=1, golangci-lint
make web-install  # npm ci inside web/
make web-dev      # Vite dev server; proxies /api to http://127.0.0.1:4321
make web-build    # typecheck + build internal/render/dist/report.html
```

`make build` and `make verify` stay Node-free. Only `make web-build` requires Node.js, and its output is committed. For frontend work, run `goray serve` in one terminal and `make web-dev` in another; edit `web/src` without rebuilding the Go binary. If `serve` picks a port other than `4321`, point the proxy at it with `GORAY_DEV_API=http://127.0.0.1:<port> make web-dev`.

Release artifacts are built with [GoReleaser](https://goreleaser.com/) when a
`v*` tag is pushed. The same tag triggers `.github/workflows/container.yml`,
which smoke-tests a linux/amd64 image before publishing multi-architecture
(`linux/amd64`, `linux/arm64`) images to `ghcr.io/yanulabs/goray`. Validate the
release config with `make release-check`, or build local snapshot artifacts
with `make release-snapshot`. See [CHANGELOG.md](CHANGELOG.md) for release
history.

## Contributing

See [CONTRIBUTING.md](CONTRIBUTING.md) for development setup, tests, coding
rules, and the release process. Participation is governed by the
[Code of Conduct](CODE_OF_CONDUCT.md).

## Security

Report vulnerabilities privately through
[GitHub Security Advisories](https://github.com/yanulabs/goray/security/advisories/new).
See [SECURITY.md](SECURITY.md) for scope and supported versions.

## License

MIT. See [LICENSE](LICENSE).
