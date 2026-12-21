package cache

import (
	"encoding/json"

	"github.com/yanulabs/goray/internal/index"
)

// Dependency is one summary-context dependency link.
type Dependency struct {
	ID        string          `json:"id"`
	Kind      string          `json:"kind"`
	SyncState SyncState       `json:"sync_state"`
	Exported  bool            `json:"is_exported"`
	Eligible  bool            `json:"is_eligible"`
	Summary   json.RawMessage `json:"summary,omitempty"`
	Source    string          `json:"source,omitempty"`
}

// Stale reason names exposed in get_summary_context.stale_reasons.
const (
	// StaleReasonSignature reports a dependency signature or type shape change.
	StaleReasonSignature = "signature"
	// StaleReasonBehavior reports a dependency effect/behavior change.
	StaleReasonBehavior = "behavior"
	// StaleReasonImplementationSet reports an interface implementation-set
	// change. It is advisory (low severity) and does not stale the summary.
	StaleReasonImplementationSet = "implementation_set"
	// StaleReasonContent reports a child content-hash change in rollup symbols.
	StaleReasonContent = "content"
	// StaleReasonSelfChanged reports that the symbol's own self hash changed.
	StaleReasonSelfChanged = "self_changed"
	// StaleReasonDepsChanged is the generic fallback when no component manifest
	// is available to explain a dependency hash change.
	StaleReasonDepsChanged = "deps_changed"
)

// Stale reason severities. High reasons explain a stale sync state; low
// reasons are advisory and never change sync_state by themselves.
const (
	// StaleSeverityHigh marks a reason that contributes to staleness.
	StaleSeverityHigh = "high"
	// StaleSeverityLow marks an advisory reason such as implementation-set churn.
	StaleSeverityLow = "low"
)

// StaleReason is one machine-readable explanation for a summary's staleness or
// an advisory dependency change.
type StaleReason struct {
	Reason         string `json:"reason"`
	Severity       string `json:"severity"`
	DependencyID   string `json:"dependency_id,omitempty"`
	DependencyKind string `json:"dependency_kind,omitempty"`
	EdgeKind       string `json:"edge_kind,omitempty"`
	Member         string `json:"member,omitempty"`
	Detail         string `json:"detail,omitempty"`
}

// SummaryContext is the source, schema, and dependency payload for a summary target.
type SummaryContext struct {
	Symbol              WorkingSymbol   `json:"symbol"`
	SyncState           SyncState       `json:"sync_state"`
	PromptVersion       string          `json:"prompt_version"`
	Schema              map[string]any  `json:"schema"`
	SelfHash            string          `json:"self_hash"`
	DepHash             string          `json:"dep_hash"`
	ContentHash         string          `json:"content_hash"`
	DepsChanged         bool            `json:"deps_changed,omitempty"`
	Reason              string          `json:"reason,omitempty"`
	StaleReasons        []StaleReason   `json:"stale_reasons,omitempty"`
	ChangedDependencies []string        `json:"changed_dependencies,omitempty"`
	PreviousSummary     json.RawMessage `json:"previous_summary,omitempty"`
	Source              string          `json:"source,omitempty"`
	Doc                 string          `json:"doc,omitempty"`
	Signature           string          `json:"signature,omitempty"`
	Directives          []string        `json:"directives,omitempty"`
	Dependencies        []Dependency    `json:"dependencies,omitempty"`
	Note                string          `json:"note,omitempty"`
	// InferredEffects is additive, deterministic guidance derived from the
	// indexed call graph. SuggestedSideEffects uses the v2 enum, including
	// ["none"] for pure functions.
	InferredEffects      *index.EffectReport `json:"inferred_effects,omitempty"`
	SuggestedSideEffects []string            `json:"suggested_side_effects,omitempty"`
	SuggestedConcurrency string              `json:"suggested_concurrency,omitempty"`

	ParentPackageID            string    `json:"parent_package_id,omitempty"`
	ParentModuleID             string    `json:"parent_module_id,omitempty"`
	ParentPackageSummaryCached *bool     `json:"parent_package_summary_cached,omitempty"`
	ParentModuleSummaryCached  *bool     `json:"parent_module_summary_cached,omitempty"`
	ParentPackageSyncState     SyncState `json:"parent_package_sync_state,omitempty"`
	ParentModuleSyncState      SyncState `json:"parent_module_sync_state,omitempty"`

	Module *ModuleContext `json:"module_context,omitempty"`
}

// ModuleContext is the compact architectural context returned for mod: targets.
type ModuleContext struct {
	Name                   string              `json:"name"`
	ProdLOC                int                 `json:"prod_loc"`
	TestLOC                int                 `json:"test_loc"`
	Packages               int                 `json:"packages"`
	Files                  int                 `json:"files"`
	PackageRollups         []ModulePackage     `json:"package_rollups"`
	DependencyEdges        ModuleEdges         `json:"dependency_edges"`
	ExportedAPI            []ModuleAPI         `json:"exported_api,omitempty"`
	KeyFiles               []ModuleFileExcerpt `json:"key_files,omitempty"`
	CachedPackageSummaries []string            `json:"cached_package_summaries,omitempty"`
	Truncated              bool                `json:"truncated"`
}

// ModulePackage is one package rollup inside a module summary context.
type ModulePackage struct {
	ID        string   `json:"id"`
	PkgPath   string   `json:"pkg_path"`
	RelPath   string   `json:"rel_path"`
	Name      string   `json:"name"`
	ProdFiles int      `json:"prod_files"`
	Files     int      `json:"files"`
	ProdLOC   int      `json:"prod_loc"`
	TestLOC   int      `json:"test_loc"`
	Exported  int      `json:"exported"`
	TestOnly  bool     `json:"test_only,omitempty"`
	Imports   []string `json:"imports,omitempty"`
	Doc       string   `json:"doc,omitempty"`
}

// ModuleEdge is one incoming or outgoing module dependency edge.
type ModuleEdge struct {
	Module  string `json:"module"`
	Symbols int    `json:"symbols"`
}

// ModuleEdges is the module-level dependency edge projection.
type ModuleEdges struct {
	Out []ModuleEdge `json:"out"`
	In  []ModuleEdge `json:"in"`
}

// ModuleAPI is one exported declaration inside a module.
type ModuleAPI struct {
	ID        string `json:"id"`
	Kind      string `json:"kind"`
	PkgPath   string `json:"pkg_path"`
	Signature string `json:"signature,omitempty"`
	FilePath  string `json:"file_path,omitempty"`
	StartLine int    `json:"start_line,omitempty"`
}

// ModuleFileExcerpt is a bounded excerpt of one key production file.
type ModuleFileExcerpt struct {
	Path      string `json:"path"`
	LOC       int    `json:"loc"`
	Excerpt   string `json:"excerpt"`
	Truncated bool   `json:"truncated,omitempty"`
}
