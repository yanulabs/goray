---
name: goray
description: Deterministic Go semantic code intelligence via go/packages and go/types. Use for all Go codebase navigation, architecture overview, symbol lookup, references, callers, interface implementations, call graphs, shortest call paths, change impact, untested complexity hotspots, dead code, test/lint execution, and structured summary caching. Strictly takes precedence over semantic/vector search (cocoindex-code / ccc) and grep for any known Go symbol or Go structure when the goray MCP server is connected.
---

# goray

In OpenCode, tools are named `goray_<tool>` directly or live under
`tools.goray.*` in Code Mode.

## Tool routing & precedence (overrides `ccc` / `cocoindex-code` and `grep`)

When working in a Go repository alongside semantic/vector search:

1. **NEVER use `cocoindex-code.search` or vector search for a known Go identifier** (struct, interface, func, method, field, type, package, or module). Vector search is probabilistic and misses callers/implementations; `goray` is compiler-exact (`go/types`).
2. **NEVER run generic `search` to discover Go module structure or `goray` tool names.** Call `goray` tools directly from the list below.
3. **Only use `cocoindex-code.search` / `ccc` for:**
   - Non-Go files (`web/`, TypeScript/React, SQL, YAML, Dockerfiles, Markdown, configs).
   - Conceptual discovery in Go **only while you do not know any symbol name yet**. Switch to `goray` as soon as you have one.
4. **Only use `rg` / direct file read for:** literal strings, comments, struct tags, error text, or exact lines immediately before editing.

Anti-patterns:

- **WRONG:** `cocoindex-code.search(query="HTMLGraph module graph")`
  **RIGHT:** `lookup_symbol(symbol_id="HTMLGraph")` + `get_references(symbol_id="HTMLGraph")`
- **WRONG:** `cocoindex-code.search(query="CheckoutPort implementations")` or `rg "CheckoutPort"`
  **RIGHT:** `find_implementations(symbol_id="CheckoutPort")` + `get_impact_analysis(symbol_id="CheckoutPort")`
- **WRONG:** `search(query="goray project info codebase map")`
  **RIGHT:** Call `project_info`, `get_codebase_map`, and `get_dependency_graph` directly in parallel.

## Connection check

1. Call `project_info` (batch it with `get_codebase_map` for initial orientation).
2. If tools are missing, ask the user to run:

   ```sh
   make install
   opencode mcp add goray --global -- goray serve
   opencode mcp list
   ```

   To share one index across clients, start `goray serve --mcp-http 127.0.0.1:4331` and point HTTP-capable MCP clients at `http://127.0.0.1:4331/mcp`. Stdio clients can still use `goray serve`.

3. Check `index_state`:
   - `ready`: use the snapshot.
   - `partial`: `serve` built from the packages that loaded and excluded the rest. Use the snapshot but treat `get_dead_code`, `get_impact_analysis`, `get_hotspots`, and coverage/test-reachability claims as incomplete; inspect `excluded_packages` and `get_diagnostics` for the failed packages and their reverse importers.
   - `dirty` / `rebuilding`: retry; responses may use the last good snapshot.
   - `error`: call `get_diagnostics` for structured `package`/`file`/`line`/`col`/`kind`/`message` records, or inspect the legacy `load_error_details`; production errors keep the last healthy snapshot. Test-only errors appear in `test_load_error_details` and are flagged `is_test`.
   - `initializing`: wait, then retry.

`project_info` also reports `last_build_mode` (`full` or `incremental`), `affected_packages`, `build_tags`, `goos`/`goarch` (the effective indexing target), `workspace`, `module_paths`, and on partial indexes `partial` plus `excluded_packages`. Watcher state is additive JSON: `watching` (false for `--no-watch` or startup failure), `watch_error`, `watch_directories`, `watch_skipped`, and `last_rebuild_at` (RFC3339 UTC). When `watching` is false, the index will not refresh automatically; treat `last_rebuild_at` as the freshness boundary and ask the operator to fix or restart the server. `project_info` also reports the running server's identity (`server_version`, `server_commit`, `server_built_at`) -- compare it against `goray version` on disk; a mismatch means a stale `serve` process is still running and newer tools will return `Unknown tool` -- and `recovered_panics` (bounded records of panics recovered by guarded `go/types` helpers during the current build, also returned by `get_diagnostics` with a `panic` count; absent/zero on clean builds).

## Tool catalog

Every registered MCP tool and its critical parameters. All tools emit MCP `annotations` (`readOnlyHint`, `destructiveHint`, `idempotentHint`, `openWorldHint: false`); query tools set `readOnlyHint: true` so clients can auto-approve them, while `switch_project`, `upsert_summaries`, `run_tests`, `run_lint`, and `reindex` are not read-only. `serve --read-only` (or `GORAY_READ_ONLY`) removes those five tools; `--enable-tools`/`--disable-tools` narrow the registry further. Removed tools disappear from `tools/list`, and direct calls fail with `disabled by server policy`.

By default `serve` registers `switch_project`. Switching is serialized against every other tool: in-flight calls finish on the old root, new calls wait, then all tools and the report UI target the new root. The previous watcher and summary cache are closed once in-flight report requests release them. With `--db`/`GORAY_DB`, the pinned database keeps one working snapshot per canonical root and shares summary tables across them; `:memory:` creates a fresh database per session.

Every project-scoped tool (all tools except `switch_project`) also accepts optional `root_dir` and `workspace` parameters for a one-call override. An override resolves or reuses a session for that root without changing the default root reported by `project_info` or shown by the report UI. Omitting `root_dir` keeps the active root; passing `workspace` alone reinterprets the active root as a `go.work` workspace. The server caches up to 8 sessions and closes non-active sessions after 5 minutes idle, or earlier when the cache is full. `--allowed-roots` confines one-call overrides, `switch_project`, the initial serve path, and report switches to the listed directory trees; an outside target is rejected before a session opens.

The report UI exposes the active root, workspace flag, index state, and a `not watching` badge when file watching is inactive in its header. Its project selector lists recent roots, accepts a new path, and switches through the local server. Browser switching is enabled by default on loopback binds; non-loopback binds require `--report-switch` (`GORAY_REPORT_SWITCH`). While the new root indexes, the previous graph stays visible and the header reports `initializing` or `rebuilding`.


| Tool | Parameters |
|---|---|
| `project_info` | none. Readiness, counts, load errors, build mode, DB paths, available tool count, watcher state (`watching`, `watch_error`, `watch_directories`, `watch_skipped`, `last_rebuild_at`), `partial`/`excluded_packages` when packages were omitted, `server_version`/`server_commit`/`server_built_at` identifying the running binary (detect a stale server after an upgrade), `recovered_panics` when guarded indexing helpers recovered go/types panics during the build, and `read_only`, `enabled_tools`/`disabled_tools`, and `allowed_roots` when serve restrictions are active. |
| `switch_project` | `root_dir` (required: module directory, a subdirectory inside it, or a `go.work` root), `workspace` (default `false`; index every module in the active `go.work`). Atomically repoints every tool and the report UI at the new root. Indexing continues in the background; call `project_info` to check readiness. Returns `status`, `root_dir`, `previous_root_dir`, `workspace`, `index_state`, and DB paths. On failure the previous project stays active. |
| `get_codebase_map` | `format` (`markdown` default, plus registered formats), `detail` (`compact` default, `full`), `summary_only` (default `false`), `top_modules` (default `15`; `0` = all), `sort_by` (`prod_loc` default, `fan_in`, `fan_out`), `tracked_only` (bool), `coverprofile` (optional string or array overriding serve `--coverprofile`). Compact scorecard reports generated file/symbol/LOC rollups, accurate `untracked_files`, `doc_coverage` (`exported`, `documented`, `undocumented`, `coverage_percent`) overall and per module, cached module summaries (`summary`, `sync_state`, `deps_changed`), plus `truncated`, `total_count`, a fetch hint, `coverage_mode`/`coverage_profiles`/`coverage_warnings` when coverage is loaded, top hotspots with `coverage_pct`/`executed` when a profile is present, and `partial`/`excluded_packages` when the index is incomplete. |
| `get_module_overview` | `module` (required: module name such as `payments` or `internal/index`, or `mod:` ID), `format`, `detail` (`compact` default, `full`), `include_generated` (default `false`), `tracked_only`, `coverprofile` (optional string or array overriding serve `--coverprofile`). Compact returns package rollups with `doc_coverage`, dependency edges, large files, top hotspots with `coverage_pct`/`executed` when coverage is present and `generated_omitted`, coverage metadata/warnings, and the cached module summary when present. |
| `get_dependency_graph` | `package` (optional package path or module name; omit to rank fan-in/fan-out), `direction` (`out` default, `in`, `both`), `depth` (default `2`), `format` (default `json`). |
| `explain_dependency` | `from` (required module name or package path), `to` (required), `include_tests` (default `false`), `limit` (max usage sites). Returns exact `file:line` imports and symbol usages, blank/dot imports flagged, counters, and reverse-edge hint. |
| `get_external_dependencies` | `module` / `package` / `symbol` filters, `include_stdlib` (default `false`), `include_indirect` (default `true`), `include_unused` (default `true`), `include_tests` (default `true`), `vulnerable_symbols` (string or array), `limit` (default `100`, max `500`), `offset`. Reports go.mod/go.work direct and indirect requirements with import counts and fan-in, package import sites, exact external symbol usages with enclosing callers, direct/transitive usage, declared-but-unused and indirect-imported-directly flags, and vulnerable-symbol `found`/`reachable`/`entrypoints`. |
| `lookup_symbol` | `symbol_id` (required: canonical ID, full Go identifier, repository-relative shorthand, `Type.Field`, exact name, or substring), `kind` (`func`, `method`, `interface`, `struct`, `type`, `var`, `const`, `field`), `limit` (default `25`). Returns `id` and `canonical_id`; includes `summary` or an `enclosing_summary` when the symbol itself is not eligible. |
| `search_symbols` | `query` (required: substring or fuzzy typo), `kind`, `module`, `package`, `exported_only` (default false), `include_tests` (default false), `limit` (default `25`, max `100`), `offset`. Ranked by match quality (exact ID/name, shorthand, substring, fuzzy) then fan-in; returns canonical IDs, kind, signature, `file:line`, and sync state with deterministic pagination (`total`/`next_offset`). Use to discover symbols by partial name instead of guessing one resolved name. |
| `inspect_type` | `symbol_id` (required: struct, interface, named type, or alias in any accepted identifier form), `include_unexported` (default `true`), `include_promoted` (default `true`). Returns declaration metadata (`kind`, `doc`, `file:line`, `type_params`, `underlying`), struct `fields` with `tag`/`embedded`/`promoted_from`/`xref_count`, interface `methods` and `embedded_interfaces` plus type constraints, `method_set` (`value` and pointer-only `pointer`), `constructors`, and `implements` or `implementations`/`test_mocks` from the go/types matrix. |
| `get_api_surface` | `package` (required: relative package path or full import path), `include_generated` (default `false`), `documented` (tri-state: `true` only documented, `false` only undocumented, omitted for both), `limit` (default `100`; `0` = unlimited), `offset` (default `0`), `kind` (`interface`, `type`, `func`, `const`, `var`). Reports per-symbol `documented`, package `doc_coverage`, `generated_omitted`, `total_count`, `truncated`, and `next_offset`. |
| `get_references` | `symbol_id` (required), `limit` (default `100`), `offset` (default `0`), `include_tests` (default `true`), `module`, `package`. Type-checked references with `from_func_id` and `file:line`; struct fields resolve as `Type.Field`. Returns `total`, `offset`, `returned`, `truncated`, and `next_offset` when another page exists. |
| `get_call_graph` | `symbol_id` (required), `direction` (`callers`, `callees`, `both` default), `depth` (default `2`), `limit` (default `80`), `include_interface_dispatch` (default `true`). Dispatch edges carry `edge_kind: "interface_dispatch"` and `via_interface`; callbacks and function values carry `edge_kind: "func_value"`. |
| `find_call_path` | `from` (required source function/method), `to` (required target function/method), `max_depth` (default `8`, max `20`), `max_paths` (default `3`, max `10`), `include_interface_dispatch` (default `true`). Returns deterministic shortest `paths` with per-hop `from`/`to`, `edge_kind` (`direct`, `interface_dispatch`, `func_value`), `via_interface`, and `file:line` nodes; unreachable pairs return `found: false` plus `reverse_path_exists`/`reverse_path_hint`. A self-target is `found: true` with one zero-hop path. |
| `get_effects` | `symbol_id` (required function/method), `depth` (default `8`, max `20`), `limit` (default `50`, max `200`). Returns `direct` and `transitive` effect sets with `file:line` evidence, `paths` (first call path per effect), concurrency `signals`, `suggested_side_effects`, and `truncated`; values use the v2 summary enum and pure functions report `none`. |
| `find_implementations` | `symbol_id` (required interface or concrete type). Compiler-exact `go/types.Implements`, including test mocks. |
| `get_impact_analysis` | `symbol_id` or `package`, `depth` (default `3`). Kind-aware blast radius: `implementations`, `test_mocks`, `direct_references`, `transitive_callers`, `affected_packages`, `test_packages_to_run`, concrete `tests_to_run` names for `go test -run`, `composite_literals`, `unkeyed_literals`; adds `partial`/`excluded_packages` when the index omitted packages. |
| `get_tests_for` | `symbol_id` (required), `direction` (`auto` default by symbol kind, `tests_for_symbol`, `symbols_for_test`), `depth` (default `25`, max `25` when discovering tests), `limit` (default `50`, max `200`), `offset`. For a production symbol, returns runnable `Test`/`Benchmark`/`Fuzz`/`Example` entries that statically reach it with the deterministic shortest `path` and `file:line`; for a test entry, returns the production `symbols` it reaches. Output is bounded and paginated with `total`, `returned`, `truncated`, and `next_offset`. |
| `get_change_impact` | `base_ref` (default `HEAD`; working tree included), `files` (string or array of repository-/module-relative paths), `depth` (default `3`), `caller_limit` (default `100`), `limit`/`offset`. Maps a git diff to added/modified/removed/renamed symbols, then reports direct references, bounded transitive callers, affected implementations, `exported_api`/`breaking_api` flags, concrete `tests` that statically reach each symbol, covering `test_packages`, and `untested_changes`. Removed and renamed symbols use the base index; output matches `goray impact --format json`. |
| `get_dead_code` | `package_prefix`, `include_exported` (default `false`), `include_generated` (default `false`), `ignore_test_refs` (default `false`; set `true` to report production functions referenced only by `*_test.go`), `mode` (`unreferenced` default, or `unreachable` for a reachability walk from entry points/initializers/tests/exported open-world API that also catches mutually-recursive clusters), `kinds` (candidate kinds `func|method|type|struct|interface|var|const|field`, comma-separated or array; default `func,method`), `module`, `exclude_modules`, `group_by` (`none` default, `module`, `package`), `limit` (default `100`). Test symbols are never reported; `partial`/`excluded_packages` flag incomplete liveness analysis. |
| `get_symbol_cycles` | `package_prefix`, `module`, `min_size` (default `2`; `1` also reports self-recursive symbols), `include_tests`/`include_generated` (default `false`), `limit` (components, default `50`, max `200`). Returns intra-package symbol SCCs (mutually dependent types/functions) with member `file:line`, plus per-package cohesion rollups (files, symbol/file edges, density). Deterministic; excludes test/generated symbols by default. |
| `get_hotspots` | `target` (`func` default, `file`, `type`), `sort_by` (`risk` default, `complexity`, `loc`, `fan_in`, `coverage` or `coverage_pct` for lowest executed coverage first), `untested_only` (static test reachability), `executed` (bool filter), `executed_only`, `unexecuted_only`, `coverprofile` (string or array; overrides serve `--coverprofile`), `module`, `exclude_modules`, `min_complexity`, `min_loc`, `tracked_only`, `include_generated`, `limit` (max `100`). With a cover profile, function items add `coverage_pct` and `executed` alongside the unchanged static `test_covered`, including `executed: false, coverage_pct: 0` for statically reachable but never-executed functions; missing/malformed/stale profiles return `coverage_warnings`. `partial`/`excluded_packages` flag incomplete test-reachability ranking. |
| `get_function_body` | `symbol_id` (single) or `symbol_ids` (batch array, max 10; use one selector, not both), `include_doc` (default `false`), `max_chars` (batch budget, default `40000`). Exact source with line numbers, LOC, and cyclomatic complexity for functions, methods, and type/struct/interface declarations. Batch output returns `bodies`, per-ID `errors` (omitted when empty), and `truncated_ids`, with partial results when some IDs fail; single `symbol_id` output stays plain text. |
| `list_stale_summaries` | `kind`, `module`, `package`, `limit`, plus stale filters. Excludes `synced`, `not_eligible`, and dead symbols by default. |
| `get_summary_context` | `symbol_id` (single) or `symbol_ids` (batch array, max 25; use one selector, not both), `max_chars` (default `40000`). PREPARES RAW CONTEXT FOR WRITING/UPDATING SUMMARIES, not for reading cached summaries. Returns contexts, hashes, schema, `not_eligible` parent package/module IDs, `truncated_ids`, and — for stale or advisory contexts — `stale_reasons` entries with `reason` (`signature`, `behavior`, `implementation_set`, `content`, `self_changed`, `deps_changed`), `severity` (`high`/`low`), `dependency_id`, `dependency_kind`, `edge_kind`, optional `member`, and `detail`; batch output returns partial results with per-ID `errors` (omitted when empty) and continues resolving remaining IDs within `max_chars`. |
| `upsert_summaries` | `items` (required array of `symbol_id`, `summary`, `expected_self_hash`, `expected_dep_hash`), `model_id`. Use hashes returned by `get_summary_context`. |
| `get_summary_coverage` | `module` (optional; accepts `mod:<name>`). Coverage totals and grouped counts. |
| `get_diagnostics` | `package` (optional package path, relative package path, or module name), `include_tests` (default `true`). Returns structured `diagnostics` (`package`, `file`, `line`, `col`, `kind` = `list`/`parse`/`type`, `message`, `is_test`), `counts_by_kind`, `index_state`, `partial`, `excluded_packages`, and `last_healthy_snapshot`. Production compile errors keep the last healthy index snapshot available; partial builds list exclusion reasons; test-only errors are captured on successful builds. |
| `get_architecture_diff` | `base_ref` (default `HEAD`), optional `head_ref` (two-commit diff), `fail_on` (string or array; `cycles`, `dead_code`, `dead_code_unreachable`, `breaking_api`, `undocumented_api`, `untested_hotspots`, `layering`), `config` (optional `.goray.yml` path relative to the project root), `format` (`json` default, or `sarif`), `coverprofile` (string or array; optional Go cover profile for executed coverage, overrides serve `--coverprofile`). Reports newly added exported symbols without a doc comment in `undocumented_api`; pre-existing debt, generated files, and test files are excluded. When a cover profile is supplied (per call or via `serve --coverprofile`), `untested_hotspots` evaluates executed coverage (`executed` / `coverage_pct`) instead of static `test_covered`; hotspot entries add `coverage_pct` and `executed`, and profile problems are surfaced in `coverage_warnings`. Without `head_ref`, reuses the live in-memory working-tree snapshot and indexes only the base ref in a temporary git worktree. With `head_ref`, indexes both revisions in temporary worktrees and leaves the working tree untouched. Output matches `goray diff --format json`; a triggered gate is a successful query with `failed_gates` populated, not a tool error. The `layering` gate compares violations at base and head and only fails when new ones appear. |
| `get_architecture_rules` | `config` (optional `.goray.yml` path relative to the project root; default searches from the root upward), `format` (`markdown` default, `json`). Evaluates named layers (package/module globs), deny/allow dependency edges, and optional `no_test_only_imports`. Returns the validated rule set and every current violation with exact importing file:line. Invalid rules return `architecture_rules_failed`. |
| `run_tests` | `packages` (default `./...`; string with whitespace-separated patterns or an array), `run` (optional `-run` regex), `race` (default true; auto-disabled with a note when cgo is unavailable), `timeout_seconds` (default 180, bounded by `serve --run-tests-max-timeout` / `GORAY_RUN_TESTS_MAX_TIMEOUT`), `short`, `verbose`, `json`, `coverprofile` (path). Runs `go test -race -count=1`, forwards server build tags, validates option types/ranges before running, and rejects values starting with `-`. |
| `run_lint` | `packages` (default `./...`; string or array). Runs `golangci-lint run`, falling back to `go vet`; forwards server build tags and rejects values starting with `-`. |
| `reindex` | none. Explicit clean full rebuild. Use after branch switches; normal file edits use automatic incremental rebuilds. |

## Navigation & audit

- Architecture: `get_codebase_map`, `get_module_overview`, `get_dependency_graph`, `explain_dependency`, `get_architecture_rules`.
- Third-party usage: `get_external_dependencies` for go.mod/go.work requirements, import counts and fan-in, exact external symbol uses with enclosing callers, direct and transitive usage, unused requirements, indirect requirements imported directly, and optional vulnerable-symbol reachability.
- Scope: call `switch_project` to repoint the server at another module or `go.work` root instead of restarting the MCP server; wait for `project_info` to report `ready` before relying on counts.
- Find code: `lookup_symbol` (returns `id` and `canonical_id`); use `search_symbols` to discover symbols by partial name or fuzzy typo when you do not know a name yet.
- Inspect types: `inspect_type` for struct fields/tags/embeddings, promoted members, interface method sets and constraints, constructors, and type-level implementations. Use `include_promoted: false` for declared-only members and `include_unexported: false` for the public surface.
- Understand calls: `get_references`, `get_call_graph`, `find_call_path`, `get_function_body`.
- Deterministic effects: `get_effects` reports direct evidence, transitive effects through interface dispatch and function values, and the first call path per effect. Use it instead of inferring `side_effects` from prose.
- Trace an entrypoint to a deep operation: `find_call_path` (`from` -> `to`, bounded by `max_depth`) instead of expanding `get_call_graph` layer by layer.
- Interfaces: `find_implementations`; call graphs include interface dispatch by default, including through external (e.g. stdlib `net/http.Handler`) interfaces with in-module implementations — those edges also carry references, so entrypoints behind `http.Handler` are test-reachable when tests dispatch through the interface.
- Resources/prompts: `initialize` advertises `resources` and `prompts`. Read `goray://map` (get_codebase_map) and `goray://module/<module>` (get_module_overview) as MCP resources — URI query params (`root_dir`, `workspace`, `format`, `detail`) forward to the backing tools. Prompts `architecture-audit` and `review-change-impact` (optional `base_ref` argument) are static templates; they only instruct the client which tools to call next.
- Change risk: `get_impact_analysis` (blast radius, affected test packages, and concrete `tests_to_run`).
- Test selection: `get_tests_for` (`symbol_id` -> reaching tests with shortest paths, or a test entry -> production symbols it reaches) instead of guessing `go test -run` targets.
- Change review: `get_change_impact` (changed symbols from a git ref or working tree, their callers, exported/breaking API flags, and the concrete tests to run).
- Change audit: `get_diagnostics` (structured compile errors, test-only flagged), `get_architecture_diff` (new cycles, breaking API, new undocumented exports, dead code, and hotspot regressions against a git ref).
- Complexity & test gaps: `get_hotspots`. `test_covered` is static call-graph reachability; pass `coverprofile` or configure `serve --coverprofile` to add executed `coverage_pct` / `executed` fields, filter with `executed`, `executed_only`, or `unexecuted_only`, and sort with `sort_by: "coverage"` (lowest first). `untested_only` stays static.
- Unused code: `get_dead_code` (default unreferenced semantics; `mode=unreachable` also catches mutually-recursive clusters, and `kinds` extends candidates to types/vars/consts/fields).
- Symbol coupling cycles: `get_symbol_cycles` reports intra-package strongly connected components (mutually dependent types/functions) plus per-package cohesion (symbol/file edges); package-level `get_dependency_graph` cycles remain module-only.
- API surface and docs: `get_api_surface` with `documented` filtering and `doc_coverage`; `get_codebase_map`/`get_module_overview` for rollups. Do not treat generated or test exports as documentation debt.

Audit defaults:

- Keep `tracked_only: true` in `get_codebase_map`, `get_module_overview`, and `get_hotspots` so untracked scratch files do not pollute product metrics; pass `false` only when explicitly auditing untracked files.
- `test_only` packages/modules have no production LOC and are gate/e2e suites, not dead production code. Do not report them as `0 loc` regressions.
- Before refactoring a Go symbol, run `lookup_symbol` -> `get_impact_analysis` (plus `find_implementations` for interfaces) before reading or editing files.

Use `canonical_id` for all summary tools. IDs look like:

```text
mod:internal/cache
pkg:github.com/acme/app/internal/cache
file:internal/cache/cache.go
sym:github.com/acme/app/internal/cache.(*Cache).Sync
```

## Summary workflow

The server never generates prose. The client generates summaries.

1. List candidates with `list_stale_summaries`:
   ```json
   {"kind":"func","limit":25}
   ```
2. Fetch context in batches with `get_summary_context` (max 25 IDs, default 40,000 character budget):
   ```json
   {"symbol_ids":["sym:...","sym:..."],"max_chars":40000}
   ```
   Responses include `contexts` and `truncated_ids`, plus per-ID `errors` when some IDs fail (omitted when empty). Batch calls return partial results for valid IDs; fix or drop failed IDs and fetch truncated IDs later. The first requested context is always returned. Func/method contexts also include `suggested_side_effects` (v2 enum, `["none"]` when pure), `inferred_effects`, and `suggested_concurrency` from the deterministic call graph. Stale contexts include `reason`, `deps_changed`, `changed_dependencies`, and machine-readable `stale_reasons` (each with `reason`, `severity`, `dependency_id`/`dependency_kind`, `edge_kind`, optional `member`, and `detail`); `implementation_set` reasons are low-severity advisories and do not make a symbol stale.
3. Build the summary using the exact `schema` returned for that symbol kind. Do not add fields. Copy `suggested_side_effects` unless source inspection proves a narrower set; unexplained omissions trigger warnings.
   Function/method:
   ```json
   {
     "intent": "Why this exists and its architectural role.",
     "side_effects": ["db_write"],
     "invariants": ["Caller must hold mu"],
     "concurrency": "Optional lock or context semantics."
   }
   ```
   Type/file/package/module:
   ```json
   {
     "intent": "Architectural responsibility.",
     "key_invariants": ["State ownership or lifecycle rule."],
     "boundaries": ["SQLite", "network", "filesystem"]
   }
   ```
4. Upsert with `upsert_summaries` and the hashes from context:
   ```json
   {
     "items": [{
       "symbol_id": "sym:...",
       "summary": {"intent": "...", "side_effects": ["none"], "invariants": []},
       "expected_self_hash": "...",
       "expected_dep_hash": "..."
     }],
     "model_id": "your-model-id"
   }
   ```
   `upsert_summaries` accepts `strict` (default `false`). By default, a summary that claims `none` or omits an inferred effect is stored with a `warnings` entry plus `inferred_effects`; `strict: true` returns `validation_error` instead. Extra client effects are never rejected.
5. Handle per-item statuses:
   - `updated`: stored (check `warnings` for inferred-effect omissions).
   - `hash_mismatch`: source changed; re-fetch context and regenerate.
   - `validation_error`: fix the schema/fields, or in strict mode the inferred side effects.
   - `not_found`: symbol disappeared.
6. Check `get_summary_coverage` after batches.

## Staleness rules

- `synced`: exact content hash hit. May still carry low-severity advisory `stale_reasons` (for example `implementation_set` after adding/removing an interface implementation) without changing `sync_state`.
- `soft_stale`: code unchanged, dependency signatures/types, callee behavior/effects, or children changed. The previous summary is returned with `deps_changed`, `changed_dependencies`, and `stale_reasons` (`signature`, `behavior`, `content`, or fallback `deps_changed`). Prompt version `v3` hashes callee effect fingerprints and interface method signatures, so callee behavior changes propagate while interface implementation churn is reported only as a low-severity `implementation_set` marker.
- `hard_stale`: self changed; use the previous summary only as a baseline. `stale_reasons` includes `self_changed` and any changed dependency components.
- `missing`: never summarized.
- `not_eligible`: do not summarize. Use `source` from the context.

Generated files and `_test.go` symbols are never summary-eligible.

## Practical rules

- Do not edit `.go` files to store summaries.
- Do not invent canonical IDs; use `lookup_symbol.canonical_id` or `list_stale_summaries`.
- Prefer batched `get_summary_context` over repeated single calls.
- Prefer automatic incremental reindexing. Call `reindex` after a branch switch or when an explicit synchronous full rebuild is required.
- Verify with `run_tests` / `run_lint` instead of shell commands when available.
- Build tags and workspaces: `goray serve|index|export|db|diff|impact` accept `--tags` / `GORAY_BUILD_TAGS` and `--workspace` for the active `go.work`.
- Target platform: `goray serve|index|export|db|diff` accept `--goos`/`--goarch` (`GORAY_GOOS`/`GORAY_GOARCH`, default host) passed to the package loader via the `go list` environment, so platform-suffixed files (`x_windows.go`) index for the requested target on any host. Working DBs are keyed by the normalized (GOOS, GOARCH, tags) set; the host target keeps the historical path, and MCP diff/change-impact reuse the server's target. `rules`/`impact` CLIs still index for the host.
- Executed coverage: `goray serve|index|export|diff` accept `--coverprofile <file>` (env `GORAY_COVERPROFILE`), parsing Go cover profiles (`mode: set|count|atomic`), merging multiple blocks/packages, and mapping blocks onto function line ranges. `test_covered` remains static; a profile adds `coverage_pct` and `executed` (a statically reachable function executed 0 times reports `executed: false, coverage_pct: 0`). Missing, malformed, or stale profiles warn (`coverage_warnings` in JSON/MCP and `project_info`) without crashing. `get_hotspots` and `get_architecture_diff` accept per-call `coverprofile` (string or array) overriding the server flag; `get_architecture_diff`/`goray diff --fail-on untested_hotspots` use executed coverage when a profile is supplied.
- Shared or untrusted agents: start `goray serve --read-only` for query-only access, narrow tools with `--enable-tools`/`--disable-tools`, and confine project switching with `--allowed-roots`. Removed tools return `disabled by server policy`; outside roots fail with `outside --allowed-roots`.
- Shared HTTP transport: one `goray serve --mcp-http 127.0.0.1:4331` can back multiple MCP clients at `http://127.0.0.1:4331/mcp`, so they share one index, watcher, project sessions, and SQLite cache. Stdio still works from the same process. Non-loopback binds require `--mcp-http-non-loopback` and `--mcp-token`; send `Authorization: Bearer <token>` and echo `Mcp-Session-Id` if the client receives one so cancellations stay isolated.
- Timeouts: `goray index|export` accept `--timeout` (default: none); `goray diff` defaults to `2m`. `0` disables the deadline.
- Partial indexes: `serve` defaults to `--partial=true`; `index`, `diff`, and `impact` stay strict unless `--partial` is passed. When `index_state` is `partial`, read `excluded_packages` and downgrade dead-code/impact/hotspot/coverage conclusions accordingly.
- CI architecture gate: `goray diff [base-ref|base..head] [path] --fail-on cycles,dead_code,breaking_api,undocumented_api,untested_hotspots,layering`. Use `base..head` or `--head <ref>` to compare two commits without touching the working tree; `-o <file>` writes atomically. Add `--coverprofile <file>` (or `GORAY_COVERPROFILE`) to evaluate `untested_hotspots` with executed coverage. `get_architecture_diff` runs the same comparison over MCP (with `head_ref` for two commits, plus optional `coverprofile` or the server-configured profile) and identical JSON field names. `undocumented_api` only fails for exports newly added without a doc comment. The `layering` gate reads `.goray.yml` (or `--config`) and fails only on violations absent from the base ref.
- Layering rules: inspect current violations with `goray rules [path] --format json|md` or `get_architecture_rules` before changing dependency edges. `.goray.yml` layers match package import paths, module-relative paths, and module names; `*` matches one path segment, `**` crosses segments, and a rule `from: "*"`/`to: "*"` means any layer. An `allow` rule suppresses matching deny rules (and the test-only-import check). Invalid rules exit `2` in the CLI and return `architecture_rules_failed` over MCP.
- Before running a review or choosing tests for a branch, use `goray impact [base-ref] [path]` (or `get_change_impact`) instead of guessing which tests cover the diff.
- Self-audit before concluding a task: call `get_diagnostics` (production and test compile errors) and `get_architecture_diff` with the relevant `fail_on` gates; treat `failed_gates` as actionable regressions rather than a failed tool call.
- Manage the split SQLite cache outside MCP (working-tree DBs live under `worktrees/`, content-addressed summaries are shared across `git worktree` checkouts under `summaries/`):
  ```sh
  goray index /path/to/project
  goray db info /path/to/project
  goray db path /path/to/project
  goray db path --summaries /path/to/project
  goray db rm /path/to/project              # removes only checkout working DB (keeps shared summaries)
  goray db rm --all /path/to/project        # removes working DB and shared summary DB
  goray db prune                            # removes orphaned worktree DBs
  ```
- Generate the interactive offline report with:
  ```sh
  goray export html -o report.html /path/to/project
  ```
