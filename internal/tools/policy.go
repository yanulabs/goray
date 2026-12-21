package tools

import (
	"github.com/yanulabs/goray/internal/mcp"
	"github.com/yanulabs/goray/internal/render"
)

// readOnlyToolNames are removed by Policy.ReadOnly. They execute local commands
// or mutate the index, summary cache, or active project.
var readOnlyToolNames = []string{
	"run_tests", "run_lint", "reindex", "upsert_summaries", "switch_project",
}

// Policy controls which tools a server registers and which project trees it
// may open. The zero value keeps the default registry and an unrestricted root
// policy. A resolver that receives AllowedRoots must enforce them; serve does
// so before opening a session.
type Policy struct {
	// ReadOnly removes command-executing and state-changing tools.
	ReadOnly bool
	// EnabledTools is an allowlist. When non-empty, only these tools are
	// registered, minus any read-only exclusions.
	EnabledTools []string
	// DisabledTools removes named tools. ReadOnly exclusions compose with it.
	DisabledTools []string
	// AllowedRoots limits project roots to these canonical directories and
	// their descendants. An empty list leaves root selection unrestricted.
	AllowedRoots []string
	// ServerVersion, ServerCommit, and ServerBuiltAt identify the running
	// binary in project_info, so clients can detect a stale server process
	// after the binary on disk was replaced. Empty fields report "dev" /
	// are omitted.
	ServerVersion string
	ServerCommit  string
	ServerBuiltAt string
	// RunTestsMaxTimeoutSeconds bounds the timeout_seconds argument accepted
	// by run_tests. Zero keeps the default bound.
	RunTestsMaxTimeoutSeconds int
	// CoverProfile and CoverProfiles configure default executed test coverage
	// for tools that accept executed coverage (get_hotspots,
	// get_architecture_diff). A per-call coverprofile argument overrides them.
	CoverProfile  string
	CoverProfiles []string
}

// ReadOnlyTools returns the tool names removed by read-only mode.
func ReadOnlyTools() []string {
	return append([]string(nil), readOnlyToolNames...)
}

// KnownToolNames returns every tool name a server can register, including
// switch_project even when the caller supplies no switcher.
func KnownToolNames() []string {
	t := &toolset{formats: render.NewRegistry()}
	list := allTools(t, true)
	names := make([]string, len(list))
	for i, tool := range list {
		names[i] = tool.Name
	}
	return names
}

// DisabledToolNames returns every known tool that registered does not include.
// Servers use it to distinguish a policy-disabled tool from an unknown name.
func DisabledToolNames(registered []mcp.Tool) []string {
	present := make(map[string]bool, len(registered))
	for _, tool := range registered {
		present[tool.Name] = true
	}
	var disabled []string
	for _, name := range KnownToolNames() {
		if !present[name] {
			disabled = append(disabled, name)
		}
	}
	return disabled
}

func toolNameSet(names []string) map[string]bool {
	out := make(map[string]bool, len(names))
	for _, name := range names {
		if name != "" {
			out[name] = true
		}
	}
	return out
}
