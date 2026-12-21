package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
)

func printRootHelp(w io.Writer) {
	_, _ = fmt.Fprint(w, `goray — semantic index and MCP server for Go codebases

Usage:
  goray <command> [arguments]

Commands:
  serve [path]                 Run MCP (stdio + optional HTTP) and the report UI (default: .)
  export <html|md|dot|json|mermaid> [path]
                               Export an architecture report or dependency graph
  db <info|path|rm|prune|gc|export-summaries|import-summaries> [path]
                               Inspect, locate, remove, maintain, or transfer SQLite caches
  index [path]                 Build and sync the semantic index once
  diff [base-ref|base..head] [path]
                               Compare architecture against a git ref (CI gate)
  rules [path]                 Evaluate .goray.yml architecture layering rules
  impact [base-ref] [path]     Changed symbols, callers, and tests for a git ref
  install <mcp|skill> [flags]  Register goray with MCP clients or install the agent skill
  uninstall <mcp|skill> [flags]
                               Remove goray from MCP clients or uninstall the skill
  completion <bash|zsh|fish>   Print a shell completion script
  version                      Print version and exit
  help [command]               Show help for goray or a command

Flags:
  -h, --help                   Show this help
  -V, --version                Print version and build information

Environment:
  GORAY_DB            SQLite cache path (supports :memory:)
  GORAY_LOG_LEVEL     serve log level: off, error, or info (default: info)
  GORAY_PORT          serve preferred port (default: 4321)
  GORAY_PORT_RANGE    serve fallback window size (default: 100)
  GORAY_HOST          serve bind host (default: 127.0.0.1)
  GORAY_STRICT_PORT   fail instead of moving to another port
  GORAY_PORT_FILE     write the chosen report URL and PID to a file
  GORAY_READ_ONLY     remove command-executing and state-changing MCP tools
  GORAY_BUILD_TAGS    Go build tags (comma- or space-separated)
  GORAY_GOOS          target GOOS for indexing (default: host)
  GORAY_GOARCH        target GOARCH for indexing (default: host)
  GORAY_SUMMARY_TTL   summary retention TTL (default: 720h; never disables)
  GORAY_SUMMARY_CAPACITY  max unreferenced summaries (default: 50000; 0 disables)
  GORAY_MCP_HTTP      serve MCP over streamable HTTP at host:port (default: off)
  GORAY_MCP_TOKEN     bearer token for the HTTP MCP transport
  GORAY_MCP_HTTP_NON_LOOPBACK  allow a non-loopback HTTP MCP bind (requires token)
  GORAY_REPORT_SWITCH enable report UI project switching
  GORAY_RUN_TESTS_MAX_TIMEOUT  max timeout_seconds accepted by run_tests (0 = default bound)

Examples:
  goray serve
  goray serve /path/to/repo --open
  goray serve --mcp-http 127.0.0.1:4331
  goray serve --mcp-http 127.0.0.1:4331 --mcp-token "$GORAY_MCP_TOKEN"
  goray export html --open
  goray export html -o report.html
  goray export dot | dot -Tsvg > deps.svg
  goray index --json .
  goray diff main --fail-on cycles,breaking_api,undocumented_api
  goray diff main --fail-on layering
  goray diff v0.3.0..v0.4.0
  goray rules
  goray rules --format json
  goray impact main
  goray impact --format json
  goray install mcp --client claude
  goray install mcp --client opencode,cursor --scope project
  goray install skill --target opencode
  sqlite3 "$(goray db path)"
  goray db info
  goray db rm --dry-run
  goray db prune
  goray db gc --dry-run
  goray db export-summaries -o summaries.jsonl
  goray db import-summaries summaries.jsonl
`)
}

func printServeHelp(w io.Writer) {
	_, _ = fmt.Fprint(w, `Usage:
  goray serve [flags] [path]

Run the MCP stdio server, an optional shared streamable-HTTP MCP endpoint, and a
local architecture report UI for the nearest Go module. The path defaults to
".". The report URL is printed to stderr so stdout stays reserved for MCP
JSON-RPC. Stdio remains the default transport.

Flags:
  --db <path>          SQLite cache path (default: user cache directory; env GORAY_DB)
  --log-level <level>  Log level: off, error, or info (default: info; env GORAY_LOG_LEVEL)
  --port <n>           Preferred HTTP port (default: 4321; env GORAY_PORT; 0 = OS pick)
  --port-range <n>     Fallback window size (default: 100; env GORAY_PORT_RANGE)
  --strict-port        Fail when the preferred port is busy (env GORAY_STRICT_PORT)
  --host <addr>        Bind address (default: 127.0.0.1; env GORAY_HOST)
  --port-file <path>   Write chosen URL and PID; removed on shutdown (env GORAY_PORT_FILE)
  --tags <list>        Go build tags (env GORAY_BUILD_TAGS)
  --goos <os>          Target GOOS for indexing (default: host; env GORAY_GOOS)
  --goarch <arch>      Target GOARCH for indexing (default: host; env GORAY_GOARCH)
  --summary-ttl <d>    Summary retention TTL or "never" (default: 720h; env GORAY_SUMMARY_TTL)
  --summary-capacity <n>  Unreferenced summary limit; 0 disables (default: 50000; env GORAY_SUMMARY_CAPACITY)
  --workspace          Index all modules in the active go.work
  --retain-packages    Keep AST/type data for faster incremental rebuilds (more memory)
  --partial            Serve packages that load when others fail (default: true; --partial=false is strict)
  --open               Open the local report in the default browser
  --report-switch      Enable project switching in the report UI (default: loopback only; env GORAY_REPORT_SWITCH)
  --read-only          Remove run_tests, run_lint, reindex, upsert_summaries, and switch_project (env GORAY_READ_ONLY)
  --enable-tools <list>   Comma- or space-separated MCP tool allowlist
  --disable-tools <list>  Comma- or space-separated MCP tools to remove; conflicts with --enable-tools
  --allowed-roots <list>  Directories that root_dir, switch_project, and report switches must stay within
  --run-tests-max-timeout <n>
                          Maximum timeout_seconds accepted by run_tests (0 = default bound 600; env GORAY_RUN_TESTS_MAX_TIMEOUT)
  --no-watch           Disable fsnotify watching and background reindexing
  --mcp-http <host:port>  Also serve the same tool registry over streamable HTTP at /mcp
                          (default: off; env GORAY_MCP_HTTP; empty host = 127.0.0.1)
  --mcp-token <token>  Require Authorization: Bearer <token> for HTTP MCP
                          (env GORAY_MCP_TOKEN; required for non-loopback binds)
  --mcp-http-non-loopback  Explicitly allow a non-loopback --mcp-http bind
                          (env GORAY_MCP_HTTP_NON_LOOPBACK; requires --mcp-token)
  -h, --help           Show this help

Examples:
  goray serve
  goray serve /path/to/repo --open
  goray serve /path/to/repo --no-watch
  goray serve --port 0
  goray serve --port 4321 --strict-port
  goray serve --host 0.0.0.0 --port-file /tmp/goray-port
  goray serve --host 0.0.0.0 --report-switch
  goray serve --tags integration --workspace
  goray serve --db :memory: --log-level error
  goray serve --partial=false --no-watch
  goray serve --read-only
  goray serve --disable-tools run_tests,run_lint --allowed-roots ~/src
  goray serve --mcp-http 127.0.0.1:4331
  goray serve --mcp-http 127.0.0.1:4331 --mcp-token "$GORAY_MCP_TOKEN"
  goray serve --mcp-http 0.0.0.0:4331 --mcp-http-non-loopback --mcp-token "$GORAY_MCP_TOKEN"
`)
}

func printExportHelp(w io.Writer) {
	_, _ = fmt.Fprint(w, `Usage:
  goray export <html|md|dot|json|mermaid> [flags] [path]

Export a self-contained HTML report, a Markdown architecture map, a Graphviz
DOT graph, a JSON codebase map, or a Mermaid diagram. The path defaults to
".". Without -o, output is written to stdout. --module/--package scope the
non-HTML exports (mutually exclusive; not supported for html).

Flags:
  -o, --out <file>  Write output to a file instead of stdout
  --db <path>       SQLite cache path for cached HTML/Markdown summaries
                    (default: user cache directory; env GORAY_DB)
  --tags <list>     Go build tags (comma- or space-separated; env GORAY_BUILD_TAGS)
  --goos <os>       Target GOOS for indexing (default: host; env GORAY_GOOS)
  --goarch <arch>   Target GOARCH for indexing (default: host; env GORAY_GOARCH)
  --timeout <dur>   Indexing timeout (default: none; 0 disables)
  --workspace       Index all modules in the active go.work
  --module <name>   Scope to one module area (md/json: module page; dot/mermaid:
                    package subgraph of the module)
  --package <path>  Scope to one package (md/json: owning module page;
                    dot/mermaid: package plus transitive intra-module deps)
  --open            Open the HTML report in the default browser (HTML only)
  -h, --help        Show this help

Examples:
  goray export html --open
  goray export html -o report.html
  goray export md . -o ARCHITECTURE.md
  goray export dot | dot -Tsvg > deps.svg
  goray export dot /path/to/repo --out deps.dot
  goray export json . -o map.json
  goray export mermaid --package internal/index .
  goray export md --module internal/index .
  goray export html --timeout 10m -o report.html
`)
}

func printDBHelp(w io.Writer) {
	_, _ = fmt.Fprint(w, `Usage:
  goray db <info|path|rm|prune|gc|export-summaries|import-summaries> [flags] [path]

Inspect, locate, remove, maintain, or transfer the SQLite databases. The path
defaults to ".". By default two databases are used: a per-checkout working
database under <user-cache>/goray/worktrees/ and a shared summary database under
<user-cache>/goray/summaries/. Worktrees and clones of the same module share
summaries while keeping working state isolated.

Subcommands:
  info              Print cache statistics, the last GC result, and recent summaries as JSON
  path              Print only the resolved working database path
  rm                Remove the working DB (default), summary DB, or both
  prune             Remove worktree DBs whose checkout directory no longer exists
  gc                Evict unreferenced summaries by age and capacity
  export-summaries  Write summaries as deterministic JSONL for backup or CI artifacts
  import-summaries  Validate and insert a JSONL summary export into the cache

Each subcommand accepts only the flags that apply to it.

Flags:
  --db <path>   Single-database override for info/path/rm/gc/export-summaries/import-summaries
                (env GORAY_DB)
  --tags <list> Build tags for working DB selection (env GORAY_BUILD_TAGS)
  --goos <os>   Target GOOS selecting the working DB (default: host; env GORAY_GOOS)
  --goarch <a>  Target GOARCH selecting the working DB (default: host; env GORAY_GOARCH)
  --workspace   Resolve paths in the active go.work
  --summaries   With "path" or "rm", target only the shared summary database
  --all         With "rm", remove both working and summary databases;
                with "import-summaries", import records whose hashes do not
                match the current working tree
  -o, --out <file>  With "export-summaries", write atomically to a file
  --dry-run     Print exact files and sizes without deleting (rm/prune);
                with "gc", report what would be removed without changing the DB
  --force       Remove even if another process holds the DB lock (rm/prune)
  --ttl <value> With "gc", summary TTL as a duration or "never" (env GORAY_SUMMARY_TTL)
  --capacity <n> With "gc", unreferenced summary limit; 0 disables (env GORAY_SUMMARY_CAPACITY)
  -h, --help    Show this help

"gc" never evicts summaries referenced by working_symbols in any known worktree
database under <user-cache>/goray/worktrees/. The last GC result is persisted
and shown by "db info" and the project_info MCP tool.

"export-summaries" emits one JSON object per line with symbol_id, content_hash,
self_hash, dep_hash, kind, prompt_version, model_id, and summary. Lines are
sorted by symbol_id and content_hash, and timestamps are omitted so exports are
reviewable in git. "import-summaries" validates each line with the same rules as
upsert_summaries, runs after "goray index" so hashes can be checked, and never
overwrites an existing different summary. Stale hashes are skipped unless
--all is passed. Per-line failures do not abort the import; the command exits 1
only when the file cannot be read, is empty, or every record fails validation.

Examples:
  goray db path
  goray db path --summaries
  goray db info /path/to/repo
  goray db rm                       # working DB only; summaries untouched
  goray db rm --summaries           # shared summary DB only
  goray db rm --all --dry-run
  goray db rm --db /tmp/goray.db
  goray db rm --force .
  goray db prune --dry-run
  goray db gc --dry-run
  goray db gc --ttl 2160h --capacity 100000
  goray db gc --ttl never
  goray db export-summaries -o goray-summaries.jsonl
  goray db import-summaries goray-summaries.jsonl
  goray db import-summaries goray-summaries.jsonl /path/to/repo
  goray db import-summaries goray-summaries.jsonl --all --db /tmp/goray.db
  sqlite3 "$(goray db path)"
`)
}

func printIndexHelp(w io.Writer) {
	_, _ = fmt.Fprint(w, `Usage:
  goray index [flags] [path]

Build the semantic index once, sync working symbols and edges to SQLite, print
a summary, and exit. This does not start file watching, MCP stdio, or the local
report UI.

By default the working state is written to a per-checkout database under
<user-cache>/goray/worktrees/ and summaries are read/written in a shared
database under <user-cache>/goray/summaries/. --db or GORAY_DB switches to a
single database containing all tables.

Flags:
  --db <path>    Single SQLite database override (default: user cache directory;
                 env GORAY_DB; supports :memory:)
  --tags <list>  Go build tags (comma- or space-separated; env GORAY_BUILD_TAGS)
  --goos <os>    Target GOOS for indexing (default: host; env GORAY_GOOS)
  --goarch <arch> Target GOARCH for indexing (default: host; env GORAY_GOARCH)
  --timeout <dur> Indexing timeout (default: none; 0 disables)
  --workspace    Index all modules in the active go.work
  --partial      Index packages that load when others fail (default: false)
  --json         Emit one machine-readable JSON object to stdout
  -h, --help     Show this help

Examples:
  goray index
  goray index /path/to/repo
  goray index --json .
  goray index --tags integration .
  goray index --workspace /path/to/workspace
  goray index --timeout 10m .
  goray index --partial .
  goray index . --db :memory:
  goray index --db /tmp/goray.db /path/to/repo
`)
}

func printDiffHelp(w io.Writer) {
	_, _ = fmt.Fprint(w, `Usage:
  goray diff [base-ref|base..head] [path] [flags]

Index the working tree and a detached temporary worktree of base-ref, then
report deterministic architectural deltas: new/resolved cross-module cycles,
breaking exported API changes, new exported symbols without a doc comment, new
untested complexity hotspots, new dead code, and package/file/LOC/symbol/edge
counters. base-ref defaults to HEAD.

Use base..head or --head <ref> to compare two committed revisions without
touching the working tree. Both revisions are indexed in detached temporary
worktrees; the temporary worktrees are removed even when indexing fails.

Flags:
  --format <md|json|sarif>  Output format (default: md; sarif is SARIF 2.1.0
                            for GitHub code scanning, one result per finding)
  --fail-on <gates>   Comma-separated gates that exit 1 when triggered:
                      cycles, dead_code, dead_code_unreachable, breaking_api, undocumented_api,
                      untested_hotspots, layering
  --config <file>     Architecture rules config (default: .goray.yml; relative
                      to the indexed root)
  --head <ref>        Compare against this revision instead of the working tree
  -o, --out <file>    Write the report to a file with an atomic replace
  --timeout <dur>     Indexing timeout (default: 2m; 0 disables)
  --tags <list>       Go build tags (comma- or space-separated)
  --goos <os>         Target GOOS for indexing both sides (default: host; env GORAY_GOOS)
  --goarch <arch>     Target GOARCH for indexing both sides (default: host; env GORAY_GOARCH)
  --workspace         Index all modules in the active go.work
  --partial           Compare partial indexes instead of failing on broken packages (default: false)
  -h, --help          Show this help

The layering gate compares current .goray.yml violations with the base ref and
fails only on newly introduced violations. Invalid rules exit 2.

Examples:
  goray diff
  goray diff main
  goray diff v0.3.0..v0.4.0
  goray diff v0.3.0 --head v0.4.0
  goray diff origin/main . --format json -o diff.json
  goray diff main --timeout 5m --fail-on cycles,dead_code,breaking_api,undocumented_api,untested_hotspots,layering
`)
}

func printRulesHelp(w io.Writer) {
	_, _ = fmt.Fprint(w, `Usage:
  goray rules [path] [flags]

Evaluate declarative architecture layering rules from .goray.yml. The config is
searched from the indexed root upward to the enclosing git root; pass --config
to select another file. Rules use named layers (package or module globs) and
deny/allow package dependency edges. Violations report the exact importing
file:line.

Exit codes: 0 when the rules are valid (even with violations), 2 for an invalid
or unreadable config or invalid layer/glob reference, 1 for indexing failures.
Use "goray diff --fail-on layering" to fail CI only on new violations.

Flags:
  --config <file>   Rules config file relative to the indexed root
                    (default: .goray.yml)
  --format <md|json>  Output format (default: md)
  --tags <list>     Go build tags (comma- or space-separated)
  --goos <os>       Target GOOS for indexing (default: host; env GORAY_GOOS)
  --goarch <arch>   Target GOARCH for indexing (default: host; env GORAY_GOARCH)
  --timeout <dur>   Indexing timeout (default: none; 0 disables)
  --workspace       Index all modules in the active go.work
  --partial         Evaluate packages that load when others fail (default: false)
  -h, --help        Show this help

Example config:

  rules:
    layers:
      cmd: ["cmd/**"]
      render: ["internal/render", "internal/render/**"]
      cache: ["internal/cache", "internal/cache/**"]
    deny:
      - name: render-no-cache
        from: render
        to: cache
        message: render must not depend on the SQLite cache
    allow:
      - name: cmd-internal
        from: cmd
        to: cmd
    no_test_only_imports: true

Examples:
  goray rules
  goray rules --format json
  goray rules --config .goray.yml .
  goray rules --workspace
`)
}

func printImpactHelp(w io.Writer) {
	_, _ = fmt.Fprint(w, `Usage:
  goray impact [base-ref] [path] [flags]

Map git changes to symbols and answer what to review and test. The working tree
is compared with base-ref (default HEAD), including staged and unstaged changes.
Each changed symbol reports direct references, bounded transitive callers,
affected implementations, exported/breaking API status, and the concrete test
entry points that statically reach it. Removed and renamed symbols are resolved
from the base-ref index.

Flags:
  --format <md|json>    Output format (default: md)
  --files <paths>       Comma-separated repository- or module-relative paths
  --depth <n>           Max transitive caller depth (default: 3)
  --caller-limit <n>    Max transitive callers per symbol (default: 100)
  --limit <n>           Max changed symbols to return (default: 100)
  --offset <n>          Changed-symbol offset for pagination (default: 0)
  -o, --out <file>      Write the report to a file with an atomic replace
  --timeout <dur>       Indexing timeout (default: 2m; 0 disables)
  --tags <list>         Go build tags (comma- or space-separated)
  --goos <os>           Target GOOS for indexing (default: host; env GORAY_GOOS)
  --goarch <arch>       Target GOARCH for indexing (default: host; env GORAY_GOARCH)
  --workspace           Index all modules in the active go.work
  --partial             Map changes using partial indexes instead of failing (default: false)
  -h, --help            Show this help

Examples:
  goray impact
  goray impact main
  goray impact origin/main . --format json
  goray impact --files internal/index/impact.go
  goray impact HEAD --depth 5 --caller-limit 200
`)
}

func printVersionHelp(w io.Writer) {
	_, _ = fmt.Fprint(w, `Usage:
  goray version [--short|--json]

Print the version, commit, build time, Go version, and platform. Use --short for
the version alone or --json for machine-readable metadata. Top-level -v, -V,
and --version are also accepted.

Flags:
  --short   Print only the version
  --json    Print version metadata as one JSON object
  -h, --help Show this help

Examples:
  goray version
  goray version --short
  goray version --json
  goray -V
`)
}

func printInstallHelp(w io.Writer) {
	_, _ = fmt.Fprint(w, `Usage:
  goray install <mcp|skill> [flags]

Commands:
  mcp     Register the goray MCP server in one or more client configs
  skill   Install the embedded goray agent skill

Both subcommands work from an installed binary without a checkout, make, or
Python. Use --dry-run to preview the exact file edits.

Examples:
  goray install mcp --client claude
  goray install mcp --client opencode,cursor --scope project
  goray install skill --target opencode
  goray install skill --target all --mode copy
`)
}

func printUninstallHelp(w io.Writer) {
	_, _ = fmt.Fprint(w, `Usage:
  goray uninstall <mcp|skill> [flags]

Commands:
  mcp     Remove the goray entry from one or more client configs
  skill   Remove the installed goray agent skill

Examples:
  goray uninstall mcp --client claude
  goray uninstall mcp --client all
  goray uninstall skill --target opencode
`)
}

func printInstallMCPHelp(w io.Writer) {
	_, _ = fmt.Fprint(w, `Usage:
  goray install mcp [flags]

Register the goray MCP server in one or more client configuration files.
Without --client in a terminal, an interactive target picker is shown. In a
non-interactive shell, install defaults to opencode.

Clients:
  opencode, claude, codex, cursor, gemini, antigravity, agents
  all, detected, installed, or a comma/space-separated list (numbers accepted)
  A single custom config path is also accepted.

Flags:
  --client <name>    Target client, list, all, detected, installed, or path (env MCP_TARGET)
  --target <name>    Alias for --client
  --scope <scope>    global (default) or project (env MCP_SCOPE)
  --name <key>       MCP server key (default goray; env MCP_NAME)
  --cwd <path>       Antigravity working directory; replaces ${workspaceFolder} (env MCP_CWD)
  --args <string>    Arguments passed to goray (default serve; env MCP_ARGS)
  --config <file>    Explicit config file; bypasses target resolution (env MCP_CONFIG)
  --format <format>  Config format for --config or a custom path: opencode, claude,
                     codex, cursor, gemini, antigravity, agents, generic (env MCP_FORMAT)
  --bin <path>       goray binary path to register (default current executable; env MCP_BIN)
  --dry-run          Print the exact file edits without writing
  -h, --help         Show this help

Environment:
  OPENCODE_CONFIG, CLAUDE_CONFIG_DIR, CODEX_HOME, XDG_CONFIG_HOME, APPDATA, USERPROFILE

Examples:
  goray install mcp --client claude
  goray install mcp --client opencode,cursor --scope project
  goray install mcp --client antigravity --cwd /path/to/repo
  goray install mcp --client codex --scope project --dry-run
  goray install mcp --config /tmp/mcp.json --format claude
`)
}

func printUninstallMCPHelp(w io.Writer) {
	_, _ = fmt.Fprint(w, `Usage:
  goray uninstall mcp [flags]

Remove only the goray entry from one or more MCP client configuration files.
Accepts the same target, scope, name, and config flags as "goray install mcp".
Without --client in a terminal, an interactive target picker is shown; in a
non-interactive shell, installed targets are selected when any are found.

Flags:
  --client <name>    Target client, list, all, detected, installed, or path (env MCP_TARGET)
  --target <name>    Alias for --client
  --scope <scope>    global (default) or project (env MCP_SCOPE)
  --name <key>       MCP server key (default goray; env MCP_NAME)
  --config <file>    Explicit config file; bypasses target resolution (env MCP_CONFIG)
  --format <format>  Config format for --config or a custom path (env MCP_FORMAT)
  --dry-run          Print the exact file edits without writing
  -h, --help         Show this help

Examples:
  goray uninstall mcp --client claude
  goray uninstall mcp --client all
  goray uninstall mcp --config /tmp/mcp.json --format claude --dry-run
`)
}

func printInstallSkillHelp(w io.Writer) {
	_, _ = fmt.Fprint(w, `Usage:
  goray install skill [flags]

Install the embedded goray agent skill for one or more clients. The skill is
shipped inside the binary, so no checkout is required.

Targets:
  opencode, claude, codex, cursor, gemini, agents, all, detected, installed,
  numbers, comma/space-separated lists, or a custom destination directory.

Flags:
  --target <list>   Target(s), detected, installed, all, or path (env SKILL_TARGET)
  --dir <path>      Explicit destination base directory (env SKILL_DIR)
  --mode <mode>     copy (default) or link (env SKILL_MODE)
  --name <name>     Skill directory name (default goray; env SKILL_NAME)
  --source <dir>    Source skill directory instead of the embedded copy
  --dry-run         Print the exact file edits without writing
  -h, --help        Show this help

Examples:
  goray install skill --target opencode
  goray install skill --target all --mode copy
  goray install skill --target ~/.config/opencode/skills --mode link
  goray install skill --target claude --dry-run
`)
}

func printUninstallSkillHelp(w io.Writer) {
	_, _ = fmt.Fprint(w, `Usage:
  goray uninstall skill [flags]

Remove the installed goray agent skill from one or more clients. Accepts the
same target and directory flags as "goray install skill".

Flags:
  --target <list>   Target(s), detected, installed, all, or path (env SKILL_TARGET)
  --dir <path>      Explicit destination base directory (env SKILL_DIR)
  --name <name>     Skill directory name (default goray; env SKILL_NAME)
  --source <dir>    Source skill directory (skipped if it is the destination)
  --dry-run         Print what would be removed without deleting
  -h, --help        Show this help

Examples:
  goray uninstall skill --target opencode
  goray uninstall skill --target all
  goray uninstall skill --target claude --dry-run
`)
}

func runHelp(args []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("help", flag.ContinueOnError)
	quietFlagSet(fs)
	positionals, err := parseFlagSet(fs, args)
	if errors.Is(err, flag.ErrHelp) {
		printRootHelp(stdout)
		return nil
	}
	if err != nil {
		return err
	}
	if len(positionals) == 0 {
		printRootHelp(stdout)
		return nil
	}
	if len(positionals) > 1 {
		return usagef("help accepts at most one command")
	}
	switch positionals[0] {
	case "serve":
		printServeHelp(stdout)
	case "export":
		printExportHelp(stdout)
	case "db":
		printDBHelp(stdout)
	case "index":
		printIndexHelp(stdout)
	case "diff":
		printDiffHelp(stdout)
	case "rules":
		printRulesHelp(stdout)
	case "impact":
		printImpactHelp(stdout)
	case "install":
		printInstallHelp(stdout)
	case "uninstall":
		printUninstallHelp(stdout)
	case "completion":
		printCompletionHelp(stdout)
	case "version":
		printVersionHelp(stdout)
	case "help":
		printRootHelp(stdout)
	default:
		return usagef("unknown command %q", positionals[0])
	}
	return nil
}
