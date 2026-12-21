# Changelog

All notable changes to this project are documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/),
and this project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [Unreleased]

### Added

- Behavior-aware summary staleness and interface-dispatch fan-out control (#141): summary prompt version `v3` adds bounded transitive callee effect-set fingerprints to function/method `dep_hash` (a callee that starts performing file I/O now soft-stales its callers with a `behavior` reason), hashes interface dispatch by interface method signature instead of expanded implementations (implementation add/remove stays `synced` and reports a low-severity `implementation_set` marker), and persists a canonical dependency manifest in working state and summary history. `get_summary_context` exposes machine-readable `stale_reasons` (`reason`, `severity`, `dependency_id`/`dependency_kind`, `edge_kind`, `member`, `detail`), `db export-summaries`/`import-summaries` carry the optional manifest additively, and legacy `v2` rows/records are ignored rather than misclassified.
- Git churn in hotspot ranking (#101): `get_hotspots` adds `churn` (`commits + authors`), `commits`, `authors`, and `churn_risk` (complexity x churn) when git history is available, plus `sort_by=churn_risk` and a `since` window argument (default 90 days) derived from the HEAD commit timestamp and cached per HEAD; function/type hotspots inherit their file's churn. `goray serve --since` and `goray export --since` configure the default window, and the report UI Hotspots view shows sortable Churn and Churn risk columns when available. Outside git or in shallow clones the fields are omitted, default ranking is unchanged, and one deterministic warning is returned.
- `project_info` reports the running server's identity (`server_version`, `server_commit`, `server_built_at`) so clients can detect a stale `goray serve` process after the binary on disk was replaced; a stale process previously surfaced only as `Unknown tool` errors for newer tools with no version signal in tool output.
- Panics recovered by guarded `go/types` helpers during indexing (`safeImplements`, `safeInstantiate`, `matchTypeIface`, `lookupFieldOrMethod`, `typeMethodSet`) are recorded on the snapshot — bounded to 20 distinct site/target/panic triples, each logged once at warn level — and surfaced as `recovered_panics` in `get_diagnostics` (with a `panic` count in `counts_by_kind)`) and in `project_info` via index status. Guarded results are unchanged; clean builds report zero.
- Removed production helpers referenced only by tests (#140, #109): the non-context `index.Build*`/`NewStore`/`Store.Start`/`Rebuild` wrappers, `Index.CallGraph`/`ModuleCycles` conveniences, `builder.canonicalType`, `detectUntracked`, cache path wrappers (`DefaultPath`, `DefaultSummaryPath*`, `ResolvePath*`, plus zero-reference `DefaultPathWithTags`/`ResolveSummaryPath`), single-symbol `Cache.Lookup`/`StateOf` and legacy `Cache.RunGC` (bodies moved verbatim into test helpers), `tools.New`/`NewWithSwitcher`, `watch.New`, and `cmd/goray` `listenLocal`/`reportHandler`. Callers now use the `*Context`/`*WithOptions`/`*WithPolicy`/`NewWithRoots` entry points directly; `Cache.QueryCount` remains as documented test instrumentation. No behavior change.
- Decomposed the high-complexity hotspots listed in #107 by extracting verbatim stage helpers, with no behavior change: `Cache.Stats` (26→8), `Cache.SummaryContext` (20→8), `Cache.UpsertSummaries` (18→7), `BuildIncrementalContext` (27→10), `builder.addTestFileSummaries` (25→10), `LayoutGraph` (22→1), and `reportHandlerFromSource` (27→2, per-route handlers). All seven are now below complexity 15 and ~60 LOC.
- `run_tests` accepts `race` (default true; auto-disabled with an explanatory note when cgo is unavailable, e.g. `CGO_ENABLED=0`), `timeout_seconds` (default 180, bounded by the new server policy `serve --run-tests-max-timeout` / `GORAY_RUN_TESTS_MAX_TIMEOUT`, default bound 600), `short`, `verbose`, `json`, and `coverprofile` (#114). Invalid option types or out-of-range values are rejected before anything runs; package-pattern validation and bounded output are unchanged.
- Fuzz targets and benchmarks (#120, Go portion): fuzz targets for the MCP line reader and method dispatcher, summary validation/compaction, `run_tests` package/option parsing, and symbol resolution — seed corpora run as part of normal `go test`, and 12s smoke runs are clean. New benchmarks for full/incremental index builds, cache sync/stats, and report assembly, runnable via `make bench`. Web lint/unit-test setup remains a follow-up.
- Symbol-level cycle reporting (#106): new `get_symbol_cycles` MCP tool reports intra-package strongly connected components of mutually dependent types/functions (SCCs over call + reference edges, deterministic and bounded, test/generated excluded by default) plus per-package cohesion rollups (files, symbol/file edges, density). Declaration references from type specs are now attributed to the declared type, so type→type reference edges exist for cycle and reachability analysis. Module-cycle output is unchanged; a diff gate for symbol cycles is a possible follow-up.
- Reachability dead-code analysis (#99): `get_dead_code` gains `mode=unreachable`, which walks calls/references from entry points (`main`/`init`, package-level initializers, tests unless `ignore_test_refs`, exported open-world API, implementations of reachable interfaces) and reports unreachable symbols — catching mutually-recursive clusters that reference counting keeps live — plus a `kinds` filter extending candidates to types, structs, interfaces, vars, consts, and fields. Default unreferenced semantics and default func/method candidates are unchanged; `goray diff` gains the matching `dead_code_unreachable` gate (the `dead_code` section is computed in reachability mode when that gate is requested), also available via MCP `fail_on`.
- SARIF output and GitHub Action (#102): `goray diff --format sarif` emits a SARIF 2.1.0 log (stable rule IDs `goray/cycles`, `goray/breaking_api`, `goray/undocumented_api`, `goray/dead_code`, `goray/untested_hotspots`, `goray/layering`; locations where known) for GitHub code scanning, and the MCP `get_architecture_diff` tool accepts `format=sarif`. The composite Action in `action.yml` installs a released goray, runs the diff gates against the PR/push base, uploads SARIF, optionally maintains a single Markdown PR comment, and fails when gates trigger. JSON/Markdown formats and exit codes are unchanged.
- Shell completions and export formats/scoping (#137): new `goray completion <bash|zsh|fish>` command printing completion scripts for all subcommands and flags; `goray export` gains `json` and `mermaid` formats plus `--module`/`--package` scoping for the non-HTML formats (module page for md/json, package subgraph for dot/mermaid; mutually exclusive, rejected for html).
- MCP resources and prompts (#105): `initialize` now advertises `resources` and `prompts` capabilities. `resources/list` exposes `goray://map` and `resources/templates/list` exposes `goray://module/{module}`; `resources/read` serves them through the corresponding tools (honoring `root_dir`/`workspace`/`format`/`detail` URI query params, `-32002` for unknown URIs) under the same concurrency/cancellation policy as `tools/call`. `prompts/list`/`prompts/get` provide static `architecture-audit` and `review-change-impact` (optional `base_ref`) workflow templates; no LLM calls are made server-side.
- Target-platform indexing (#113): `goray serve|index|export|diff|db` accept `--goos`/`--goarch` (env `GORAY_GOOS`/`GORAY_GOARCH`, default host), passed to the package loader via the `go list` environment so platform-suffixed files (`x_windows.go`, `x_linux.go`) index correctly for the requested target on any host. Builds normalize the target onto the snapshot (`project_info` reports `goos`/`goarch`; `goray index --json` includes them), incremental rebuilds fall back to full builds on target changes, MCP diff/change-impact reuse the server target, and working databases are keyed by the normalized (GOOS, GOARCH, tags) set — the host target keeps its historical path.
- New `search_symbols` MCP tool (#104): discover symbols by partial name or fuzzy typo across the whole index without guessing a resolvable name first. Arguments: `query`, `kind`, `module`, `package`, `exported_only`, `include_tests` (default false), `limit`/`offset`; results are ranked by match quality (exact ID/name, shorthand, substring, fuzzy) then fan-in and return canonical IDs, kind, signature, `file:line`, and sync state with deterministic pagination.
- Extracted the canonical type-form phase from the index `builder` into a dedicated `typeCanonicalizer` (#108, first slice): its 22 methods and memoization state (canonical type digests, computation stack, cycle count) now live on their own type, reducing `builder` from 97 to 85 declared methods with no behavior or output change. Further `Index`/`builder` splits remain tracked in #108.
- Extracted the reference-indexing phase from `builder` into a dedicated `refIndexer` (#108, second slice): its 21 methods (XRef/call recording, field ownership, import sites, interface-dispatch expansion) and state (pending dispatch calls, field-owner maps) now live on their own type reached through `builder.refs`, reducing `builder` from 85 to 63 declared methods with no behavior or output change.
- Symbol lookup no longer rescans and re-lowercases every symbol per call (#144): a lazily built per-snapshot lookup index (lowercase ID/name/leaf/pkg-ref forms, shorthand and canonical-variant maps, name-suffix gram) serves the substring fallback, shorthand matching, and did-you-mean suggestions. Shorthand resolution is map-based and deterministic; nearest-symbol scoring precomputes its strings once, rejects candidates by length lower bound against a dynamic top-k threshold, and uses a bounded edit distance with reusable DP buffers (no per-candidate allocations). Results and ordering are unchanged; benchmarks at 10k/100k/1M synthetic symbols are in `internal/index/query_bench_test.go` (lookup index build memory is measured there).
### Removed
- Dropped the hardcoded `.Ports()` selector metric (#134): the AST heuristic counting any `.Ports` selector, the `ports_calls` fields on package/module rollups and report cards, and its renderings (Markdown/DOT/HTML report, module overview) are gone. Unrelated `.Ports` selectors in indexed codebases are no longer counted as an architectural signal. Custom module grouping / closed-world configuration remains tracked with #103.

### Fixed
- Interface dispatch now expands calls through out-of-module interfaces (e.g. `net/http.Handler`) to in-module implementations, bounded to 64 implementations per method: dispatch edges carry `edge_kind: "interface_dispatch"` with the qualified interface as `via`, and external expansions also record references. Entrypoints behind stdlib interfaces (such as goray's own MCP `httpHandler.ServeHTTP`) are now reachable from tests that dispatch through the interface instead of appearing unreferenced and untested (#173).
- Workspace module areas no longer collide when two modules share a last path segment (#134): `areaFor` labels now use the shortest unique suffix across the workspace (e.g. `example.com/a/api` and `example.com/b/api` become areas `a/api` and `b/api`), while non-colliding modules keep their existing last-segment names.
- CI now dogfoods goray's own architecture gates on goray itself (#174): a "Goray self-check" job runs `make goray-check` with the PR base SHA — layering rules (`.goray.yml`) must report 0 violations and `goray diff --fail-on cycles,dead_code,breaking_api,undocumented_api,untested_hotspots,layering` must pass against the base. `make goray-check` reproduces the job locally (default base `HEAD`).

## [0.5.0] - 2026-12-13

### Added

- `goray serve --mcp-http <host:port>` adds an optional shared streamable-HTTP MCP transport at `POST /mcp` while stdio remains the default. All HTTP clients dispatch against the same tool registry, index, watcher, project sessions, and SQLite handles. Requests use one JSON object, return one JSON response (`202` for notifications and canceled calls), reject batches and bodies over 4 MiB, and share the stdio server's concurrency limits and cancellation registry. `initialize` returns a stateless `Mcp-Session-Id` for cancellation isolation. `--mcp-token` enables bearer auth; `--mcp-http-non-loopback` plus a token is required for non-loopback binds.
- API documentation coverage: `get_api_surface` accepts tri-state `documented` filtering, reports per-symbol `documented` flags and package `doc_coverage`, and `get_codebase_map`/`get_module_overview` roll up `exported`, `documented`, `undocumented`, and `coverage_percent` per module and package. `goray diff` adds an `undocumented_api` finding and `--fail-on undocumented_api` gate that only fails for exported symbols newly added without a doc comment; generated files and `*_test.go` files are excluded.
- Declarative architecture layering rules in `.goray.yml`: named layers (package/module globs with `*`, `**`, and `*` wildcard layer references), deny/allow dependency edges, and optional rejection of production imports of test-only packages. `goray rules [path] --format md|json` reports every violation with the exact importing `file:line`; `goray diff --fail-on layering` compares base and head and fails only on new violations, and the new `get_architecture_rules` MCP tool exposes the same evaluation. Invalid rules exit `2`, and report payloads include the current violations. The repository ships its own `.goray.yml` example.
- `goray diff base..head` (and `--head <ref>`), plus the `head_ref` argument on `get_architecture_diff`, compare two committed revisions in detached temporary worktrees without reading or modifying the working tree. Reports carry the input labels in `base_ref`/`head_ref` and the resolved commit SHAs in `base_commit`/`head`.
- `goray diff -o/--out <file>` writes Markdown or JSON through an atomic temp-file rename. `goray index`, `goray export`, and `goray diff` accept `--timeout <duration>`; `0` disables the deadline, and `diff` keeps its 2m default.
- Partial indexes: `serve` defaults to `--partial=true` so one broken production package no longer leaves the server without an index. Failed packages and their reverse importers are excluded and listed in `excluded_packages` with `index_state: partial`; `project_info`, `get_diagnostics`, `get_dead_code`, `get_impact_analysis`, `get_hotspots`, and `get_codebase_map` carry `partial` plus exclusion details. A later healthy rebuild clears the marker. `index`, `diff`, and `impact` stay strict unless `--partial` is passed.
- `get_tests_for` MCP tool maps tests to symbols and back: production symbols return the runnable test entries that statically reach them with deterministic shortest paths and `file:line`, while test entries return the production symbols they reach. The index retains the bounded, per-test test-to-symbol mapping behind `test_covered`, including interface dispatch and function-value edges. `get_impact_analysis` now reports concrete `tests_to_run` names alongside `test_packages_to_run`, and change-impact consumes the same reachability helper.
- `goray impact [base-ref] [path]` and the `get_change_impact` MCP tool map a git ref or working-tree diff to added, modified, removed, and renamed symbols. Each change reports direct references, bounded transitive callers, implementations, exported/breaking API flags, and the concrete tests that statically reach it, plus covering test packages and changed symbols with no test reachability. Removed and renamed symbols resolve from the base-ref index, and JSON matches between the CLI and MCP.
- Deterministic side-effect inference during indexing: `go` statements, panics, package-level and receiver writes, concurrency signals, and a conservative stdlib table for filesystem, network, exec, database, and environment calls. Transitive effects follow direct, interface-dispatch, and function-value call edges with cycle-safe memoization and expose the first call path per effect through the new `get_effects` MCP tool. `get_summary_context` suggests `side_effects`, `upsert_summaries` warns on inferred-effect omissions (or errors with `strict: true`), and `get_function_body`/hotspots include additive effect fields. Prompt versions are unchanged.
- `goray db export-summaries` and `goray db import-summaries` move the summary cache as deterministic, timestamp-free JSONL for backups, CI artifacts, and new machines. Import validates every record with the `upsert_summaries` schema, checks hashes against the current working tree unless `--all`, reports per-line statuses, and never overwrites a conflicting summary. Optional summary fields and additive `side_effects` values no longer require a prompt-version bump.
- `goray serve --read-only` (`GORAY_READ_ONLY`), `--enable-tools`, `--disable-tools`, and `--allowed-roots` restrict shared or untrusted MCP clients. Removed tools are absent from `tools/list` and direct calls fail with a policy error; project roots, report switches, and `root_dir` overrides must stay inside canonical allowed trees. `project_info` reports the active restrictions additively, and defaults are unchanged.
- `get_external_dependencies` MCP tool reports go.mod/go.work direct and indirect requirements with import sites, fan-in, exact external symbol uses and enclosing callers, direct/transitive/unused flags, indirect-imported-directly detection, an optional stdlib view, bounded pagination, and govulncheck-style vulnerable-symbol reachability.

### Security

- `serve --allowed-roots` canonicalizes symlinks and rejects initial roots, `switch_project` targets, per-call `root_dir` overrides, and report project switches outside the configured trees. `--read-only` removes command execution and state mutation tools from the MCP registry.
- The HTTP MCP transport is loopback-only by default, validates `Host` and same-origin `Origin`, rejects DNS-rebinding hostnames and malformed `Mcp-Session-Id` values, bounds request bodies to 4 MiB, and supports constant-time bearer-token authentication. Non-loopback binds require both `--mcp-http-non-loopback` and `--mcp-token`; the token is never printed.
- Require Go 1.26.12 and use Go 1.27.5 for CI and release builds so published binaries include the latest standard-library security fixes. `govulncheck` passes with no known vulnerabilities.

### Fixed

- `serve` now reports watcher state through `project_info` and `GET /api/project` (`watching`, `watch_error`, `watch_directories`, `watch_skipped`, `last_rebuild_at`) and shows a `not watching` badge in the report header. Unreadable subdirectories are logged and skipped instead of disabling the whole watcher, watch-limit failures include a platform-specific remedy, and a watcher startup failure keeps the index usable with the reason visible to clients.
- The MCP stdio transport now survives oversized lines by draining and rejecting them with a `-32600` error instead of exiting, negotiates `initialize` protocol versions from the supported `2024-11-05`, `2025-03-26`, and `2025-06-18` revisions, rejects batch arrays with a specific error, and emits `notifications/progress` for tool calls that supply `params._meta.progressToken`.
- Missing packages and non-callable symbols now return actionable errors: `get_api_surface` returns `package_required` with available package paths instead of a bare "not found", and `get_call_graph` returns `not_callable_symbol` with hints pointing at `get_references`, `get_impact_analysis`, `inspect_type`, and `find_implementations`.
- The watcher re-arms deleted and recreated directories, so edits after a directory swap continue to trigger rebuilds.
- Tool-handler panics are recovered and returned as MCP errors on both the stdio and HTTP MCP transports; report handlers recover to a logged `500` instead of a reset connection, and one failing handler no longer takes down the server.
- Corrupt or non-SQLite cache databases are quarantined to `<name>.corrupt-<timestamp>` and recreated with a stderr warning. Runtime cache failures no longer discard the live in-memory index, and `project_info` plus `GET /api/project` expose `cache_error`, `cache_failures`, and `cache_quarantined`.
- Interface implementation and dispatch resolve generic types and generic interfaces, including constraints and imported interfaces, instead of missing those edges.
- MCP tool arguments are validated against each tool's `inputSchema`; wrong types and malformed values return explicit errors instead of silently falling back to defaults.
- Module cycle enumeration is bounded and memoized, and diff reports add `new_scc_edges`, `components`, `truncated`, and `total_scc_size` so large strongly connected components remain actionable.
- `goray db gc` scans cross-worktree summary databases before eviction, supports `--ttl`, `--capacity`, and `--dry-run`, and records the last result for `db info` and `project_info`.

## [0.4.0] - 2026-12-09

### Added

- `switch_project` MCP tool for runtime project switching. It resolves and opens another module or `go.work` root, starts indexing it in the background, and atomically repoints every subsequent tool call and the local report UI at the new root. Switches are serialized against in-flight tools, failed switches keep the previous project active, and retired watchers, indexes, and summary caches are closed after the report UI releases them.
- Pinned `--db`/`GORAY_DB` databases now keep one working snapshot per canonical root (schema v3), so `switch_project` and per-call root overrides work without per-root files. Summary tables remain shared and content-addressed, and existing single-root databases backfill their root from `cache_meta`. `:memory:` still creates a fresh database per session.
- Optional `root_dir` and `workspace` arguments on every project-scoped MCP tool (except `switch_project`) for one-call project overrides. Overrides resolve or reuse a per-root session without changing the default root, keep up to 8 sessions cached, and close non-active sessions after 5 minutes idle or when the cache is full.
- The report UI shows the active root, workspace flag, and index state. A project selector lists recent roots and accepts a new path; `GET /api/project` exposes state and `POST /api/project/switch` performs a same-origin JSON switch. Browser switching is enabled by default on loopback binds and requires `--report-switch` (`GORAY_REPORT_SWITCH`) on non-loopback binds. The previous graph remains visible while the new root indexes.
- Releases publish a Homebrew formula to `yanulabs/homebrew-tap`, enabling `brew install yanulabs/tap/goray` on macOS and Linux (amd64/arm64). The release workflow installs, tests, and audits the published formula.

## [0.3.1] - 2026-12-05

### Fixed

- `make install` and `make install-mcp` no longer forward a C-toolchain `LDFLAGS` exported by the shell to Go's linker. This fixes installs on systems with Homebrew LLVM or similar, where the inherited `-L/...` value made `go install` fail with `flag provided but not defined`.

## [0.3.0] - 2026-11-26

### Added

- `goray version` now prints commit, build time, Go version, and platform metadata. It supports `--short` and `--json`; top-level `-V` is accepted alongside `-v` and `--version`.
- Function and method hotspots expose `recv_type`, and compact module overview and codebase map tables qualify method names with their receiver (for example, `Cache.Sync`), so results can be passed directly to symbol tools.

### Changed

- `get_function_body` batch mode returns partial results: unresolved IDs are reported in an `errors` slice with resolver context while all resolved bodies are still returned. The tool only fails when nothing resolves.
- `risk_score` scales fan-in logarithmically instead of linearly, so trivial high-fan-in wrappers no longer crowd out genuinely complex functions in `get_hotspots` and module overviews.
- Interface descriptors include method names alongside their signatures (`reconcileAttempts() int` instead of `func() int`), making similar signatures distinguishable in `inspect_type` and breaking-API checks.

### Fixed

- Unexported interface methods now resolve to their concrete implementations by passing the declaring package to `MethodSet.Lookup`. This removes dead-code false positives and restores interface-dispatch call edges for those methods.
- Symbol tools accept the advertised `sym:` prefix for package-level vars, consts, and struct fields through `SingleSymbol`; those IDs previously failed despite being listed in `expected_formats`.

### Documentation

- Corrected the `goray` skill anti-patterns to use the real `symbol_id` parameter name.

## [0.2.0] - 2026-11-26

### Added

- `inspect_type` for compiler-exact struct fields, tags, embeddings, promoted members, method sets, constructors, type parameters, and implementations. Metadata is computed during indexing and works with `ReleaseArtifacts`.
- `find_call_path` for deterministic shortest call chains across direct, interface-dispatch, and function-value edges, with reverse-path hints and bounded depth/path search.
- `get_diagnostics` for structured list/parse/type diagnostics. Failed production builds keep serving the last healthy snapshot.
- `get_architecture_diff` for architecture diffs over MCP. It reuses the live working-tree snapshot, indexes only the base ref, and returns JSON identical to `goray diff --format json`.
- MCP `annotations` for every tool (read-only, destructive, idempotent, and open-world hints). The server exposes 25 tools.
- `get_references` pagination and test/module/package filters; `get_function_body` accepts `symbol_ids` batches and `include_doc`.
- Function-value call edges (`func_value`), package-level initializer call and composite-literal edges, and deterministic distinct IDs for multiple `init` functions.
- `get_dead_code` `ignore_test_refs` option to report production functions referenced only by tests.
- ETag/304 support for `/api/report`, with stable timestamps and abort-aware, deduplicated polling.

### Changed

- Workspace mode loads all `go.work` modules in one `go/packages` pass, preserving a single `go/types` universe. Watchers follow `go.work`, `go.work.sum`, and modules outside the workspace root.
- Single-module and workspace indexes use distinct cache identities. Custom `GOWORK` filenames, Windows cache paths, and Windows port fallback are handled correctly.
- Diff comparison and worktree handling moved to `internal/diff`, shared by the CLI and MCP.
- Compact `get_codebase_map` and `get_module_overview` include cached module summaries and accurate untracked totals; `get_summary_coverage` accepts `mod:` IDs.
- `run_tests` and `run_lint` accept multiple packages, reject flag-like patterns, and forward server build tags.
- Canonical type hashing memoizes shared type DAGs, report assembly uses one bulk summary query, test summaries reuse parsed test ASTs, and unchanged live-report polls return `304`. Summary prompt version is now `v2`.
- Split oversized index, diff, report, and MCP tool files into responsibility-focused modules.

### Fixed

- `goray serve` no longer deadlocks when the watcher is active and the client sends `shutdown` or closes stdin.
- MCP `notifications/cancelled` cancels the matching in-flight tool and suppresses its reply. Semaphore waits honor cancellation, marshal failures return `-32603`, and subprocess output is bounded during execution.
- Field references resolve for generic instantiations, cross-module workspaces, and incremental rebuilds. Interface dispatch and impact follow promoted methods to their declaring types and exclude unrelated methods.
- Failed incremental rebuilds retain pending changes, pathless `MarkDirty` forces a full rebuild, affected-package counts are exact, and test-only reverse importers are reloaded.
- Module cycle enumeration reports all elementary cycles. Non-function impact walks transitive callers, not-found errors return nearest matches, file/type hotspots exclude tests, tracked views recompute metrics and edges, and test metrics honor build tags.
- `breaking_api` ignores `internal/` and `cmd/`, includes exported fields, and compares full interface signatures. `untested_hotspots` only fails on regressions, new hotspots, or lost coverage. `goray diff` accepts a single path positional, symlinked roots, and releases build artifacts.
- Fixed Windows `WSAEADDRINUSE` port fallback and RFC 8089 SQLite URIs, workspace/single-module database collisions, custom `GOWORK` handling, and Antigravity `MCP_CWD` config generation. `make db-info` invokes `db info`.
- `get_summary_context` returns the structured cold-start payload, `get_summary_coverage` normalizes `mod:`, `get_api_surface` paginates before enrichment, and duplicate summary lookups are removed.
- Modified breaking-API entries include both the previous and new signatures in JSON and Markdown output.

## [0.1.4] - 2026-11-24

### Changed

- Production and test packages now share one typed package-loading pass, reducing duplicate type checking, startup allocations, and peak memory while preserving type identity across test references and interface dispatch.
- Canonical signature hashing streams directly into SHA-256 instead of building large temporary strings, without changing summary hashes.
- `goray serve` releases AST and `go/types` artifacts and returns unused build memory to the OS after indexing by default, cutting retained heap on large repositories while keeping queries on the compact derived index. Use `--retain-packages` to opt back into memory-heavy incremental rebuilds.

## [0.1.3] - 2026-11-22

### Fixed

- Indexing now loads typed syntax only for project packages instead of parsing and retaining every transitive dependency; peak memory on a small module dropped from 1.9GB to 155MB.
- The report server caches snapshots and no longer rewrites all working rows on every HTTP poll.
- Incremental rebuilds load all affected packages in one `go/packages` call and honor cancellation.
- `goray diff` reports the real HEAD commit alongside the resolved base commit.
- Cache reads propagate iteration errors, and repeated `Cache.Close` calls retain the first failure.
- Git and browser subprocesses have bounded timeouts, and command tools wait for inherited output pipes to close.

### Changed

- CI verifies the Go version declared in `go.mod`.
- The report TypeScript contract is guarded by a Go field snapshot test.

## [0.1.2] - 2026-11-22

### Security

- Release builds now use Go 1.27.4, and the module requires Go 1.26.11 or newer. The v0.1.1 binaries were built with Go 1.26.0 and contain 46 standard-library vulnerabilities, including GO-2026-6859 in `net/http`.
- CI now runs `govulncheck` on every change.

### Fixed

- The filesystem watcher returns `WalkDir` failures instead of silently skipping unreadable directories.
- `goray diff` computes the base hotspot map once instead of once per head hotspot.
- The MCP server returns stdout write failures instead of silently continuing after a broken pipe.
- `run_tests` and `run_lint` distinguish timeouts and cancellations from exit failures and truncate output on UTF-8 boundaries.
- Sentinel and typed errors are handled through `errors.Is` and `errors.As`; missing state switch cases are explicit.
- Goray-owned cache directories use `0700` and port files use `0600`.

### Changed

- Split the cache and index summary implementations into focused files and reduced the highest-complexity impact, dependency, and module-context functions.
- Added coverage floors, cross-platform builds, embedded web artifact drift checks, and a pinned `golangci-lint` configuration.
- Added exported API documentation and aligned the documented Go and Node requirements.

## [0.1.1] - 2026-11-22

### Fixed

- `get_summary_context` accepts canonical `mod:` IDs for multi-package and single-package modules in single and batch modes, returns the expected module schema and hashes, and includes compact package rollups, dependency edges, exported API, key file excerpts, and cached child package summaries.
- `upsert_summaries` overwrites the stored payload, `model_id`, and timestamp when the same `(content_hash, prompt_version)` is written again, reports `updated` only when a row was actually replaced, and invalidates pending cache touch state.

## [0.1.0] - 2026-11-22

Initial public release.

### Added

- Deterministic Go semantic index built with `go/packages` and `go/types`, including packages, symbols, fields, imports, call edges, interface implementations, references, composite literals, dead code, complexity hotspots, test reachability, and module-level dependency rollups.
- MCP stdio server with 21 tools for architecture maps, module overviews, dependency explanations, symbol lookup, references, call graphs, interface implementations, impact analysis, dead code, hotspots, function bodies, API surfaces, summary caching, and verification commands.
- Compact and paginated MCP projections for high-volume tools, generated-file detection with generated symbol/LOC rollups, `generated_omitted` counters, and explicit payload-truncation metadata.
- Canonical `symbol_id`, `package`, and `module` parameters with backwards-compatible aliases.
- Tolerant symbol resolution for canonical IDs, full Go import paths, repository-relative shorthands, method/field shorthands, and canonical IDs without pointer stars.
- SQLite summary cache with split working-tree and shared summary databases, content/dependency hashing, staleness classification, batched context generation, optimistic upsert checks, coverage reporting, and worktree pruning.
- CLI commands: `serve`, `export` (HTML, Markdown, DOT), `index`, `diff` with CI gates, `db` inspection/removal/pruning, `version`, and help.
- Offline single-file HTML report and a React/TypeScript report source under `web/`.
- Incremental reindexing through filesystem watching and affected-package reloads.
- Interactive `make install-skill` and `make install-mcp` targets covering OpenCode, Claude Code, Codex, Cursor, Gemini CLI, Antigravity, and shared `~/.agents` configuration.
- Cross-platform release builds for Linux, macOS, and Windows on amd64/arm64, with SHA-256 checksums.
- CI verification, GoReleaser validation, CodeQL analysis, Dependabot updates, issue forms, pull request guidance, security policy, and contributor documentation.

### Fixed

- Single-package modules are eligible for summaries.
- Alias fields and test references no longer create false module cycles.
- Large report graphs no longer crash ELK after post-compaction.
- Nil method packages no longer panic interface-dispatch registration.

[Unreleased]: https://github.com/yanulabs/goray/compare/v0.5.0...HEAD
[0.5.0]: https://github.com/yanulabs/goray/releases/tag/v0.5.0
[0.4.0]: https://github.com/yanulabs/goray/releases/tag/v0.4.0
[0.3.1]: https://github.com/yanulabs/goray/releases/tag/v0.3.1
[0.3.0]: https://github.com/yanulabs/goray/releases/tag/v0.3.0
[0.2.0]: https://github.com/yanulabs/goray/releases/tag/v0.2.0
[0.1.4]: https://github.com/yanulabs/goray/releases/tag/v0.1.4
[0.1.3]: https://github.com/yanulabs/goray/releases/tag/v0.1.3
[0.1.2]: https://github.com/yanulabs/goray/releases/tag/v0.1.2
[0.1.1]: https://github.com/yanulabs/goray/releases/tag/v0.1.1
[0.1.0]: https://github.com/yanulabs/goray/releases/tag/v0.1.0
