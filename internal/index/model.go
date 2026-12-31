// Package index builds and queries a semantic index of a Go module.
package index

import (
	"sort"
	"time"

	"golang.org/x/tools/go/packages"
)

// Symbol is a package-level declaration or a method.
type Symbol struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	Kind       string `json:"kind"` // func, method, interface, struct, type, var, const
	PkgPath    string `json:"pkg_path"`
	PkgRel     string `json:"pkg_rel"`
	ModuleArea string `json:"module_area"`
	RecvType   string `json:"recv_type,omitempty"`
	RecvPtr    bool   `json:"-"`
	Methods    int    `json:"-"`
	Fields     int    `json:"fields,omitempty"`
	Exported   bool   `json:"exported"`
	Signature  string `json:"signature"`
	File       string `json:"file"`
	Line       int    `json:"line"`
	EndLine    int    `json:"end_line,omitempty"`
	LOC        int    `json:"loc,omitempty"`
	Cyclomatic int    `json:"cyclomatic,omitempty"`

	// Doc is the normalized leading doc comment, empty when undocumented.
	// DocStartLine is the first line of that comment. Both are hidden from
	// default JSON because they are only needed for documentation coverage.
	Doc          string `json:"-"`
	DocStartLine int    `json:"-"`

	// Provenance flags. Generated and Untracked are exposed by audit tools;
	// IsTest and IsHook are used to suppress false positives but hidden from
	// default JSON output.
	Generated bool `json:"generated,omitempty"`
	Untracked bool `json:"untracked,omitempty"`
	IsTest    bool `json:"-"`
	IsHook    bool `json:"-"`

	// canonicalID overrides the computed canonical ID for declarations whose
	// symbol ID needs a deterministic disambiguator, such as repeated init
	// functions in one package.
	canonicalID string
}

// XRef is one type-checked use of a symbol.
type XRef struct {
	TargetID   string `json:"target_id"`
	FromPkg    string `json:"from_pkg"`
	FromMod    string `json:"from_mod,omitempty"`
	FromFuncID string `json:"from_func_id,omitempty"`
	File       string `json:"file"`
	Line       int    `json:"line"`
	Test       bool   `json:"test,omitempty"`
}

// ImportSite is one import declaration of a package.
type ImportSite struct {
	FromPkg string `json:"from_pkg"`
	ToPkg   string `json:"to_pkg"`
	File    string `json:"file"`
	Line    int    `json:"line"`
	Name    string `json:"name,omitempty"`
	Alias   string `json:"alias,omitempty"`
	Blank   bool   `json:"blank,omitempty"`
	Dot     bool   `json:"dot,omitempty"`
	Test    bool   `json:"test,omitempty"`
}

// CallEdge labels one call-graph edge.
type CallEdge struct {
	Kind string `json:"edge_kind"`
	Via  string `json:"via_interface,omitempty"`
}

// CompositeSite is one composite literal constructing a named type.
type CompositeSite struct {
	TypeID   string `json:"type_id"`
	FromPkg  string `json:"from_pkg"`
	FromMod  string `json:"from_mod,omitempty"`
	FromFunc string `json:"from_func_id,omitempty"`
	File     string `json:"file"`
	Line     int    `json:"line"`
	Unkeyed  bool   `json:"unkeyed,omitempty"`
	Test     bool   `json:"test,omitempty"`
}

// ImplMatch records an interface/type satisfaction edge. MethodIDs maps each
// required interface method name to the exact concrete method symbol that
// satisfies it, including methods promoted from an embedded struct.
type ImplMatch struct {
	IfaceID   string            `json:"iface_id"`
	TypeID    string            `json:"type_id"`
	ViaPtr    bool              `json:"via_ptr"`
	TypeFile  string            `json:"type_file"`
	TypeLine  int               `json:"type_line"`
	IfaceFile string            `json:"iface_file"`
	IfaceLine int               `json:"iface_line"`
	MethodIDs map[string]string `json:"method_ids,omitempty"`
}

// FileMetric is one file's size and generated/untracked classification.
type FileMetric struct {
	Path      string `json:"path"`
	LOC       int    `json:"loc"`
	Generated bool   `json:"generated,omitempty"`
	Untracked bool   `json:"untracked,omitempty"`
}

// PkgInfo is the architecture-level summary of one package.
type PkgInfo struct {
	PkgPath    string   `json:"pkg_path"`
	RelPath    string   `json:"rel_path"`
	Name       string   `json:"name"`
	Dir        string   `json:"dir"`
	ModuleArea string   `json:"module_area"`
	Imports    []string `json:"imports"` // intra-module only
	ProdFiles  int      `json:"prod_files"`
	Files      int      `json:"files"`
	TestFiles  int      `json:"test_files"`
	ProdLOC    int      `json:"prod_loc"`
	TestLOC    int      `json:"test_loc"`
	TestOnly   bool     `json:"test_only,omitempty"`
	Exported   int      `json:"exported"`
	Goroutines int      `json:"goroutines"`

	GeneratedFiles   int `json:"generated_files,omitempty"`
	GeneratedSymbols int `json:"generated_symbols,omitempty"`
	GeneratedLOC     int `json:"generated_loc,omitempty"`
	UntrackedFiles   int `json:"untracked_files,omitempty"`

	// DocCoverage counts exported, non-test, non-generated symbols by doc
	// comment presence. It is recomputed for tracked-only views.
	DocCoverage DocCoverage `json:"doc_coverage"`
}

// ModSummary aggregates the packages under modules/<name>.
type ModSummary struct {
	Name             string              `json:"name"`
	Packages         int                 `json:"packages"`
	Files            int                 `json:"files"`
	GeneratedFiles   int                 `json:"generated_files"`
	GeneratedSymbols int                 `json:"generated_symbols"`
	GeneratedLOC     int                 `json:"generated_loc"`
	UntrackedFiles   int                 `json:"untracked_files"`
	AllUntracked     bool                `json:"all_untracked,omitempty"`
	ProdLOC          int                 `json:"prod_loc"`
	TestLOC          int                 `json:"test_loc"`
	TestOnly         bool                `json:"test_only,omitempty"`
	RootExported     int                 `json:"root_exported"`
	Goroutines       int                 `json:"goroutines"`
	OutModules       map[string][]string `json:"out_modules"`
	InModules        map[string][]string `json:"in_modules"`
	LargeFiles       []FileMetric        `json:"large_files,omitempty"`
	DocCoverage      DocCoverage         `json:"doc_coverage"`
}

// Index is an immutable snapshot after Build returns.
type Index struct {
	RootDir     string
	ModulePath  string
	ModulePaths []string
	BuildTags   []string
	// GOOS and GOARCH record the effective target platform this snapshot
	// was indexed for (normalized; see BuildOptions).
	GOOS           string
	GOARCH         string
	Workspace      bool
	BuiltAt        time.Time
	BuildDuration  time.Duration
	LoadErrors     []string
	TestLoadErrors []string
	// Diagnostics holds structured load errors captured on a successful build.
	// Strict builds only retain test-only errors; partial builds also retain
	// the production failures that caused exclusions. Production errors live on
	// the Store alongside the last healthy snapshot after a strict failure.
	Diagnostics []Diagnostic
	// RecoveredPanics records panics recovered by guarded go/types helpers
	// during this build (see panics.go). Bounded and deduplicated; empty for
	// a clean build.
	RecoveredPanics []RecoveredPanic
	// Partial reports that the snapshot was built from the packages that
	// type-checked while production packages failed to load.
	Partial bool
	// ExcludedPackages lists the production package paths omitted from a partial
	// index: failed packages and their reverse importers, sorted.
	ExcludedPackages []string

	Packages         map[string]*PkgInfo
	RevImports       map[string][]string
	Symbols          map[string]*Symbol
	SymbolsByName    map[string][]*Symbol
	CanonicalSymbols map[string]*Symbol
	XRefs            map[string][]XRef
	Callers          map[string][]string
	Callees          map[string][]string
	CallEdgeKinds    map[string]CallEdge
	// DirectEffects and DirectSignals record deterministic side-effect and
	// concurrency evidence discovered in function bodies during indexing.
	DirectEffects map[string][]EffectEvidence
	DirectSignals map[string][]EffectSignal
	IfaceImpls    map[string][]ImplMatch
	TypeImpls     map[string][]ImplMatch
	IfaceMethods  map[string]bool
	Modules       map[string]*ModSummary
	LargeFiles    []FileMetric
	Summary       *SummaryData
	// TypeDetails is compact declaration metadata for structs, interfaces,
	// named types, and aliases. It is computed from go/types during the build
	// so inspect_type works after ReleaseArtifacts drops package artifacts.
	TypeDetails map[string]TypeDetail

	// TestCovered holds production functions reachable from any *_test.go
	// function through the indexed call graph. It is computed at build time.
	TestCovered map[string]bool
	// TestReachByTest retains the bounded test-to-symbol mapping behind
	// TestCovered: each test function or method maps to the production symbols
	// it reaches. Entries are computed at build time, ordered by symbol ID, and
	// capped per test (see maxTestReachSymbols).
	TestReachByTest map[string]TestSymbolReach
	// ImportSites records every import declaration by source and target
	// package, including blank and dot imports.
	ImportSites []ImportSite
	// ExternalDependencies is the build-time snapshot of go.mod/go.work
	// requirements, third-party import sites, and exact external symbol uses.
	// It is nil for indexes constructed directly by tests.
	ExternalDependencies *ExternalDependencyIndex
	// CompositeLiterals records construction sites for named in-module types.
	CompositeLiterals map[string][]CompositeSite
	// UntrackedFiles holds relative paths reported as untracked by git. The
	// index never excludes these files; callers decide whether to filter them.
	UntrackedFiles map[string]bool

	// pkgs and testPkgs retain type-checked artifacts so incremental rebuilds
	// can reload only affected packages.
	pkgs     []*packages.Package
	testPkgs []*packages.Package
	// snapshotID uniquely identifies this build. incrementalBaseID records the
	// snapshotID this snapshot was incrementally built from, or "" for a full
	// build. Cache sync uses them to verify that the persisted working state
	// still matches the snapshot the delta was computed against.
	snapshotID        string
	incrementalBaseID string
	// incrementalPackages records the sorted package paths reloaded for an
	// incremental build; nil for full snapshots.
	incrementalPackages []string
	// incrementalChangedSymbols records summary symbol IDs whose working-table
	// fields changed relative to the previous index, including unaffected
	// packages whose derived metrics (fan-in, dead, eligibility) changed.
	incrementalChangedSymbols []string
	// incrementalScopeSymbols records all summary symbol IDs belonging to the
	// affected packages and their module rollups in an incremental snapshot.
	incrementalScopeSymbols []string
	// incrementalAddedEdges and incrementalRemovedEdges record the exact
	// summary edge delta relative to the previous incremental snapshot.
	incrementalAddedEdges   []SummaryEdge
	incrementalRemovedEdges []SummaryEdge
	incrementalEdgeDelta    bool

	// cycleCache memoizes ModuleCycleReport. It is a pointer so copying an
	// Index value copies only the reference, never a lock; derived snapshots
	// that replace Modules must clear it (see TrackedView).
	cycleCache *moduleCycleCache
	// effectsCache memoizes transitive effect reports per symbol and depth.
	// Like cycleCache it is a pointer, and TrackedView clears it because the
	// tracked snapshot removes symbols the report may have traversed.
	effectsCache *effectReportCache
	// lookupCache memoizes lowercase forms and shorthand keys for Resolve /
	// nearestSymbols (see lookup_index.go). Like cycleCache it is a pointer,
	// and TrackedView clears it because the tracked snapshot removes symbols.
	lookupCache *symbolLookupIndex
}

// TotalXRefs returns the number of recorded references.
func (idx *Index) TotalXRefs() int {
	n := 0
	for _, refs := range idx.XRefs {
		n += len(refs)
	}
	return n
}

// SnapshotID returns the unique identifier assigned to this index build.
// Indexes constructed directly by tests return "".
func (idx *Index) SnapshotID() string {
	if idx == nil {
		return ""
	}
	return idx.snapshotID
}

// IncrementalBaseID returns the SnapshotID of the previous index this snapshot
// was incrementally built from. Full builds and full fallbacks return "".
func (idx *Index) IncrementalBaseID() string {
	if idx == nil {
		return ""
	}
	return idx.incrementalBaseID
}

// IncrementalPackages returns the sorted package paths reloaded by the
// incremental build that produced this snapshot. Full builds and full
// fallbacks return nil. Cache sync uses this to limit working-state writes to
// affected packages.
func (idx *Index) IncrementalPackages() []string {
	if idx == nil || len(idx.incrementalPackages) == 0 {
		return nil
	}
	return append([]string{}, idx.incrementalPackages...)
}

// IncrementalChangedSymbols returns the sorted summary symbol IDs whose
// persisted working rows differ from the previous snapshot for an incremental
// build. It includes symbols outside the reloaded packages whose derived
// metrics changed (for example fan-in or dead flags), and IDs of removed
// symbols. Full builds return nil.
func (idx *Index) IncrementalChangedSymbols() []string {
	if idx == nil || len(idx.incrementalChangedSymbols) == 0 {
		return nil
	}
	return append([]string{}, idx.incrementalChangedSymbols...)
}

// IncrementalScopeSymbols returns the sorted summary symbol IDs belonging to
// the packages reloaded by an incremental build and their module rollups.
// Full builds return nil.
func (idx *Index) IncrementalScopeSymbols() []string {
	if idx == nil || len(idx.incrementalScopeSymbols) == 0 {
		return nil
	}
	return append([]string{}, idx.incrementalScopeSymbols...)
}

// IncrementalEdgeChanges returns the summary edges added and removed between
// the previous snapshot and this incremental build. ok is false for full
// builds, where callers should replace the complete edge set.
func (idx *Index) IncrementalEdgeChanges() (added, removed []SummaryEdge, ok bool) {
	if idx == nil || !idx.incrementalEdgeDelta {
		return nil, nil, false
	}
	if len(idx.incrementalAddedEdges) > 0 {
		added = append([]SummaryEdge{}, idx.incrementalAddedEdges...)
	}
	if len(idx.incrementalRemovedEdges) > 0 {
		removed = append([]SummaryEdge{}, idx.incrementalRemovedEdges...)
	}
	return added, removed, true
}

// SortedModuleNames returns module names in lexical order.
func (idx *Index) SortedModuleNames() []string {
	out := make([]string, 0, len(idx.Modules))
	for name := range idx.Modules {
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}

// ModulesByLOC returns modules ordered by production size.
func (idx *Index) ModulesByLOC() []*ModSummary {
	out := make([]*ModSummary, 0, len(idx.Modules))
	for _, m := range idx.Modules {
		out = append(out, m)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].ProdLOC != out[j].ProdLOC {
			return out[i].ProdLOC > out[j].ProdLOC
		}
		return out[i].Name < out[j].Name
	})
	return out
}
