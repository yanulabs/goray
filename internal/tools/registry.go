// Package tools defines the MCP tools exposed by the server.
package tools

import (
	"context"
	"encoding/json"
	"errors"
	"sync"

	"github.com/yanulabs/goray/internal/cache"
	"github.com/yanulabs/goray/internal/index"
	"github.com/yanulabs/goray/internal/mcp"
	"github.com/yanulabs/goray/internal/render"
)

// Indexer is the index capability required by the tools.
type Indexer interface {
	Wait(context.Context) (*index.Index, error)
	Status() index.Status
	Diagnostics() []index.Diagnostic
	Root() string
	RebuildContext(context.Context) error
}

// Project binds the index and summary cache for one project root.
type Project struct {
	Indexer   Indexer
	Summaries Summaries
}

// Resolver resolves a project root without changing the active default. The
// returned release function must be called when the call finishes; it lets the
// implementation close an idle session once the last reference is gone.
type Resolver interface {
	ResolveProject(ctx context.Context, path string, workspace bool) (Project, func(), error)
}

// Switcher owns the default project root and can resolve per-call roots. The
// implementation owns session lifecycles (watchers, report UI, and summary
// caches) and keeps recently used non-active roots cached for reuse.
type Switcher interface {
	Resolver
	SwitchProject(ctx context.Context, path string, workspace bool) (Project, error)
}

// Summaries is the summary-cache capability required by the tools.
type Summaries interface {
	Enrich(context.Context, string) (json.RawMessage, cache.SyncState, bool, error)
	ListStale(context.Context, cache.StaleFilter) ([]cache.StaleSymbol, error)
	SummaryContext(context.Context, string, *index.Index) (cache.SummaryContext, error)
	UpsertSummaries(context.Context, []cache.SummaryInput) ([]cache.UpsertResult, error)
	Coverage(context.Context, string) (cache.Coverage, error)
	Path() string
	SummaryPath() string
}

type toolset struct {
	mu        sync.RWMutex
	src       Indexer
	formats   *render.Registry
	summaries Summaries
	switcher  Switcher
	count     int

	// Policy fields are immutable after construction and describe the active
	// server restrictions in project_info.
	readOnly     bool
	enabled      []string
	disabled     []string
	allowedRoots []string

	// Server identity is immutable after construction; project_info reports
	// it so a stale serve process is detectable after a binary upgrade.
	serverVersion string
	serverCommit  string
	serverBuiltAt string

	// runTestsMaxTimeoutSeconds bounds run_tests timeout_seconds; zero
	// keeps the default bound.
	runTestsMaxTimeoutSeconds int
	// coverProfiles are the default Go cover profile paths configured for the
	// server. Per-call coverprofile arguments override them.
	coverProfiles []string
}

// projectContextKey carries a per-call project resolved from root_dir or
// workspace. Handlers use forCall to bind their receiver to that project
// without mutating the default project observed by other calls.
type projectContextKey struct{}

// forCall returns a handler-local toolset bound to the call project when the
// guard resolved a root override. Otherwise it returns the shared toolset,
// whose default fields are protected by the read lock held by guardRead.
func (t *toolset) forCall(ctx context.Context) *toolset {
	project, ok := ctx.Value(projectContextKey{}).(Project)
	if !ok {
		return t
	}
	return &toolset{
		src: project.Indexer, summaries: project.Summaries,
		formats: t.formats, switcher: t.switcher, count: t.count,
		readOnly: t.readOnly, enabled: t.enabled, disabled: t.disabled,
		allowedRoots:  t.allowedRoots,
		serverVersion: t.serverVersion, serverCommit: t.serverCommit, serverBuiltAt: t.serverBuiltAt,
		runTestsMaxTimeoutSeconds: t.runTestsMaxTimeoutSeconds,
		coverProfiles:             append([]string(nil), t.coverProfiles...),
	}
}

// rootOverrideRequested reports whether the call supplied a root_dir or an
// explicit workspace flag. A workspace-only override targets the active root
// with the requested workspace interpretation.
func rootOverrideRequested(args map[string]any) bool {
	if strArg(args, "root_dir", "") != "" {
		return true
	}
	_, hasWorkspace := args["workspace"]
	return hasWorkspace
}

// withRootOverride advertises the common per-call project parameters on every
// project-scoped tool. switch_project is excluded: its root_dir selects the
// new default root rather than a one-call override.
func (t *toolset) withRootOverride(tool mcp.Tool) mcp.Tool {
	properties, ok := tool.InputSchema["properties"].(map[string]any)
	if !ok {
		properties = map[string]any{}
		tool.InputSchema["properties"] = properties
	}
	if _, exists := properties["root_dir"]; !exists {
		properties["root_dir"] = propString("Optional project path for this call only: a module directory, a subdirectory inside it, or a go.work root. It overrides the active root without changing switch_project's default.")
	}
	if _, exists := properties["workspace"]; !exists {
		properties["workspace"] = propBool("Interpret root_dir (or the active root when root_dir is omitted) as a go.work workspace for this call only (default: false)")
	}
	tool.Description += " Optional root_dir/workspace target another project for this call without changing the active default."
	return tool
}

// NewWithPolicy returns the tools allowed by policy in stable order. Tool
// filtering happens before the read guard, so removed tools are absent from
// tools/list and cannot run. switch_project is only registered when a switcher
// is available and the policy allows it.
func NewWithPolicy(src Indexer, formats *render.Registry, summaries Summaries, switcher Switcher, policy Policy) []mcp.Tool {
	if formats == nil {
		formats = render.NewRegistry()
	}
	t := &toolset{
		src: src, formats: formats, summaries: summaries, switcher: switcher,
		readOnly:                  policy.ReadOnly,
		allowedRoots:              append([]string(nil), policy.AllowedRoots...),
		serverVersion:             policy.ServerVersion,
		serverCommit:              policy.ServerCommit,
		serverBuiltAt:             policy.ServerBuiltAt,
		runTestsMaxTimeoutSeconds: policy.RunTestsMaxTimeoutSeconds,
		coverProfiles:             normalizeCoverProfileList(policy.CoverProfile, policy.CoverProfiles),
	}
	full := allTools(t, switcher != nil)
	allow := toolNameSet(policy.EnabledTools)
	deny := toolNameSet(policy.DisabledTools)
	if policy.ReadOnly {
		for _, name := range readOnlyToolNames {
			deny[name] = true
		}
	}
	list := make([]mcp.Tool, 0, len(full))
	kept := make(map[string]bool, len(full))
	for _, tool := range full {
		if len(allow) > 0 && !allow[tool.Name] {
			continue
		}
		if deny[tool.Name] {
			continue
		}
		list = append(list, tool)
		kept[tool.Name] = true
	}
	if len(allow) > 0 {
		for _, tool := range full {
			if kept[tool.Name] {
				t.enabled = append(t.enabled, tool.Name)
			}
		}
	}
	for _, tool := range full {
		if !kept[tool.Name] {
			t.disabled = append(t.disabled, tool.Name)
		}
	}
	for i := range list {
		if list[i].Name == "switch_project" {
			continue
		}
		list[i] = t.guardRead(list[i])
	}
	t.count = len(list)
	return list
}

// allTools builds the unfiltered registry in stable order. Policy metadata is
// available before construction so handlers and project_info observe it.
func allTools(t *toolset, includeSwitch bool) []mcp.Tool {
	list := []mcp.Tool{
		t.projectInfo(),
		t.codebaseMap(),
		t.moduleOverview(),
		t.dependencyGraph(),
		t.explainDependency(),
		t.externalDependencies(),
		t.lookupSymbol(),
		t.searchSymbols(),
		t.symbolCycles(),
		t.inspectType(),
		t.apiSurface(),
		t.references(),
		t.callGraph(),
		t.findCallPath(),
		t.effects(),
		t.implementations(),
		t.impactAnalysis(),
		t.testsFor(),
		t.deadCode(),
		t.hotspots(),
		t.functionBody(),
		t.listStaleSummaries(),
		t.getSummaryContext(),
		t.upsertSummaries(),
		t.getSummaryCoverage(),
		t.diagnostics(),
		t.architectureDiff(),
		t.architectureRules(),
		t.changeImpact(),
		t.runTests(),
		t.runLint(),
		t.reindex(),
	}
	if includeSwitch {
		list = append(list, t.switchProject())
	}
	return list
}

// guardRead protects default-project tool calls against switch_project and
// routes per-call root_dir/workspace overrides through the session manager.
// Calls with an explicit root do not take the default read lock, so different
// roots can run concurrently; their handler-local toolset only sees the
// resolved project.
func (t *toolset) guardRead(tool mcp.Tool) mcp.Tool {
	run := tool.Run
	if t.switcher != nil {
		tool = t.withRootOverride(tool)
	}
	tool.Run = func(ctx context.Context, args map[string]any) (string, bool) {
		if !rootOverrideRequested(args) {
			t.mu.RLock()
			defer t.mu.RUnlock()
			return run(ctx, args)
		}
		if t.switcher == nil {
			return "root_dir/workspace overrides are unavailable in this server", true
		}
		project, release, err := t.switcher.ResolveProject(ctx, strArg(args, "root_dir", ""), boolArg(args, "workspace", false))
		if err != nil {
			return "resolve project: " + err.Error(), true
		}
		defer release()
		return run(context.WithValue(ctx, projectContextKey{}, project), args)
	}
	return tool
}

func indexingPayload(err error) (string, bool) {
	var building *index.IndexingError
	if errors.As(err, &building) {
		return render.JSON(map[string]any{
			"index_state":     "indexing",
			"elapsed_seconds": building.ElapsedSeconds(),
			"message":         "index is still building; retry shortly",
		}), true
	}
	return "", false
}

func (t *toolset) indexed(run func(*toolset, *index.Index, map[string]any) (string, bool)) func(context.Context, map[string]any) (string, bool) {
	return func(ctx context.Context, args map[string]any) (string, bool) {
		t := t.forCall(ctx)
		idx, err := t.src.Wait(ctx)
		if err != nil {
			if text, ok := indexingPayload(err); ok {
				return text, false
			}
			return err.Error(), true
		}
		return run(t, idx, args)
	}
}

func (t *toolset) indexedCtx(run func(*toolset, context.Context, *index.Index, map[string]any) (string, bool)) func(context.Context, map[string]any) (string, bool) {
	return func(ctx context.Context, args map[string]any) (string, bool) {
		t := t.forCall(ctx)
		idx, err := t.src.Wait(ctx)
		if err != nil {
			if text, ok := indexingPayload(err); ok {
				return text, false
			}
			return err.Error(), true
		}
		return run(t, ctx, idx, args)
	}
}

func (t *toolset) projectInfo() mcp.Tool {
	return mcp.Tool{
		Name:        "project_info",
		Annotations: readOnlyAnnotations(),
		Description: "Index readiness, module path, package/symbol/xref counts, load errors, partial-index exclusions, watcher status (watching, watch_error, last_rebuild_at), available tools, running server version/commit (server_version, server_commit), target platform (goos, goarch), and recovered indexing panics (recovered_panics). A root_dir/workspace override reports that project without changing the active default.",
		InputSchema: object(nil),
		Run: func(ctx context.Context, _ map[string]any) (string, bool) {
			t := t.forCall(ctx)
			type info struct {
				index.Status
				Tools            int                     `json:"tools"`
				Summaries        bool                    `json:"summaries_enabled"`
				ReadOnly         bool                    `json:"read_only"`
				EnabledTools     []string                `json:"enabled_tools,omitempty"`
				DisabledTools    []string                `json:"disabled_tools,omitempty"`
				AllowedRoots     []string                `json:"allowed_roots,omitempty"`
				DBPath           string                  `json:"db_path"`
				SummaryDBPath    string                  `json:"summary_db_path"`
				PromptVersion    string                  `json:"summary_prompt_version,omitempty"`
				CacheQuarantined []cache.QuarantineEvent `json:"cache_quarantined,omitempty"`
				LastGC           *cache.GCResult         `json:"last_gc,omitempty"`
				ServerVersion    string                  `json:"server_version"`
				ServerCommit     string                  `json:"server_commit,omitempty"`
				ServerBuiltAt    string                  `json:"server_built_at,omitempty"`
			}
			serverVersion := t.serverVersion
			if serverVersion == "" {
				serverVersion = "dev"
			}
			out := info{
				Status: t.src.Status(), Tools: t.count, Summaries: t.summaries != nil,
				ReadOnly: t.readOnly, EnabledTools: t.enabled, DisabledTools: t.disabled,
				AllowedRoots:  t.allowedRoots,
				ServerVersion: serverVersion, ServerCommit: t.serverCommit, ServerBuiltAt: t.serverBuiltAt,
			}
			if t.summaries != nil {
				out.DBPath = t.summaries.Path()
				out.SummaryDBPath = t.summaries.SummaryPath()
				out.PromptVersion = cache.PromptVersion
				if reporter, ok := t.summaries.(interface {
					Quarantined() []cache.QuarantineEvent
				}); ok {
					out.CacheQuarantined = reporter.Quarantined()
				}
				if reader, ok := t.summaries.(interface {
					LastGC(context.Context) (*cache.GCResult, error)
				}); ok {
					if result, err := reader.LastGC(ctx); err == nil {
						out.LastGC = result
					}
				}
			}
			return render.JSON(out), false
		},
	}
}

func object(props map[string]any, required ...string) map[string]any {
	if props == nil {
		props = map[string]any{}
	}
	out := map[string]any{"type": "object", "properties": props}
	if len(required) > 0 {
		out["required"] = required
	}
	return out
}

// readOnlyAnnotations marks a compiler-exact query that never mutates local
// state or reaches the network.
func readOnlyAnnotations() *mcp.ToolAnnotations {
	return &mcp.ToolAnnotations{ReadOnlyHint: true, DestructiveHint: false, IdempotentHint: true, OpenWorldHint: false}
}

// mutatingAnnotations marks a tool that writes derived state (summaries or the
// index) but does not destroy user data.
func mutatingAnnotations() *mcp.ToolAnnotations {
	return &mcp.ToolAnnotations{ReadOnlyHint: false, DestructiveHint: false, IdempotentHint: true, OpenWorldHint: false}
}

// execAnnotations marks a tool that runs local build/test commands. Re-running
// it is not idempotent in the MCP sense because it observes and executes
// repository state.
func execAnnotations() *mcp.ToolAnnotations {
	return &mcp.ToolAnnotations{ReadOnlyHint: false, DestructiveHint: false, IdempotentHint: false, OpenWorldHint: false}
}

func propString(desc string) map[string]any {
	return map[string]any{"type": "string", "description": desc}
}

// propStringOrArray documents a parameter that accepts either one string or a
// JSON array of strings. MCP clients validate against this shape before the
// handler normalizes both forms.
func propStringOrArray(desc string) map[string]any {
	return map[string]any{
		"type":        []string{"string", "array"},
		"items":       map[string]any{"type": "string"},
		"description": desc,
	}
}

func propInt(desc string) map[string]any {
	return map[string]any{"type": "integer", "description": desc}
}

func propIntMin(desc string, minimum int) map[string]any {
	prop := propInt(desc)
	prop["minimum"] = minimum
	return prop
}

func propIntRange(desc string, maximum int) map[string]any {
	prop := propIntMin(desc, 1)
	prop["maximum"] = maximum
	return prop
}

func propBool(desc string) map[string]any {
	return map[string]any{"type": "boolean", "description": desc}
}

func propEnum(desc string, values ...string) map[string]any {
	return map[string]any{"type": "string", "enum": values, "description": desc}
}

func strListArg(args map[string]any, key string) []string {
	switch value := args[key].(type) {
	case []string:
		return value
	case []any:
		out := make([]string, 0, len(value))
		for _, item := range value {
			if s, ok := item.(string); ok && s != "" {
				out = append(out, s)
			}
		}
		return out
	}
	return nil
}

func strArg(args map[string]any, key, fallback string) string {
	if v, ok := args[key].(string); ok && v != "" {
		return v
	}
	return fallback
}

func intArg(args map[string]any, key string, fallback int) int {
	if v, ok := args[key].(float64); ok && int(v) > 0 {
		return int(v)
	}
	return fallback
}

func boolArg(args map[string]any, key string, fallback bool) bool {
	if v, ok := args[key].(bool); ok {
		return v
	}
	return fallback
}

func nonNil[T any](items []T) []T {
	if items == nil {
		return []T{}
	}
	return items
}
