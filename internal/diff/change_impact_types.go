package diff

import (
	"strings"

	"github.com/yanulabs/goray/internal/index"
)

// Change kinds reported by ChangeImpactReport.
const (
	ChangeAdded    = "added"
	ChangeModified = "modified"
	ChangeRemoved  = "removed"
	ChangeRenamed  = "renamed"
)

// Change impact defaults. Callers can raise them; values <= 0 fall back to
// these defaults.
const (
	DefaultChangeDepth       = 3
	DefaultChangeCallerLimit = 100
	DefaultChangeLimit       = 100
)

// ChangeImpactOptions controls change-impact analysis. Files restricts changed
// paths; repository- and module-relative forms are accepted. Depth bounds
// transitive caller discovery, and CallerLimit caps the callers reported per
// changed symbol. Limit and Offset paginate the changed-symbol list using the
// same conventions as other tools.
type ChangeImpactOptions struct {
	Files       []string
	Depth       int
	CallerLimit int
	Limit       int
	Offset      int
}

func normalizeChangeImpactOptions(opts ChangeImpactOptions) ChangeImpactOptions {
	if opts.Depth <= 0 {
		opts.Depth = DefaultChangeDepth
	}
	if opts.CallerLimit <= 0 {
		opts.CallerLimit = DefaultChangeCallerLimit
	}
	if opts.Limit <= 0 {
		opts.Limit = DefaultChangeLimit
	}
	if opts.Offset < 0 {
		opts.Offset = 0
	}
	seen := map[string]bool{}
	files := make([]string, 0, len(opts.Files))
	for _, file := range opts.Files {
		file = strings.TrimSpace(file)
		if file == "" || seen[file] {
			continue
		}
		seen[file] = true
		files = append(files, file)
	}
	opts.Files = files
	return opts
}

// ChangeImpactReport is the JSON/markdown payload for goray impact and the
// get_change_impact MCP tool. Field names are part of the public contract.
type ChangeImpactReport struct {
	BaseRef    string   `json:"base_ref"`
	BaseCommit string   `json:"base_commit"`
	HeadRef    string   `json:"head_ref"`
	Head       string   `json:"head"`
	Files      []string `json:"files,omitempty"`

	Summary         ChangeImpactSummary `json:"summary"`
	ChangedFiles    []ChangedFile       `json:"changed_files"`
	Changes         []ChangedSymbol     `json:"changes"`
	Tests           []TestToRun         `json:"tests"`
	TestPackages    []string            `json:"test_packages"`
	UntestedChanges []string            `json:"untested_changes"`
	BreakingAPI     API                 `json:"breaking_api"`
	Suggested       string              `json:"suggested_cmd,omitempty"`

	TotalChanges int  `json:"total_changes"`
	Returned     int  `json:"returned"`
	Limit        int  `json:"limit"`
	Offset       int  `json:"offset"`
	Truncated    bool `json:"truncated"`
	NextOffset   int  `json:"next_offset,omitempty"`

	// Partial marks a report where either side omitted production packages that
	// failed to load.
	Partial          bool     `json:"partial,omitempty"`
	ExcludedPackages []string `json:"excluded_packages,omitempty"`
}

// ChangeImpactSummary counts the full changed set before pagination.
type ChangeImpactSummary struct {
	ChangedFiles    int  `json:"changed_files"`
	ChangedSymbols  int  `json:"changed_symbols"`
	Added           int  `json:"added"`
	Modified        int  `json:"modified"`
	Removed         int  `json:"removed"`
	Renamed         int  `json:"renamed"`
	ExportedAPI     int  `json:"exported_api"`
	BreakingAPI     int  `json:"breaking_api"`
	Tests           int  `json:"tests"`
	TestPackages    int  `json:"test_packages"`
	UntestedChanges int  `json:"untested_changes"`
	Callers         int  `json:"transitive_callers"`
	Truncated       bool `json:"truncated"`
}

// ChangedFile is one index-relative (module- or workspace-relative) path with a
// parsed diff status.
type ChangedFile struct {
	Path         string   `json:"path"`
	OldPath      string   `json:"old_path,omitempty"`
	Status       string   `json:"status"`
	AddedLines   int      `json:"added_lines"`
	RemovedLines int      `json:"removed_lines"`
	Symbols      []string `json:"symbols"`
}

// ChangeSymbolRef is the stable metadata for one side of a changed symbol.
type ChangeSymbolRef struct {
	ID          string `json:"id"`
	CanonicalID string `json:"canonical_id,omitempty"`
	Name        string `json:"name"`
	Kind        string `json:"kind"`
	File        string `json:"file"`
	Line        int    `json:"line"`
	EndLine     int    `json:"end_line,omitempty"`
	Signature   string `json:"signature"`
	Exported    bool   `json:"exported"`
}

// ChangedSymbol is one added, modified, removed, or renamed symbol. Before is
// populated from the base index and After from the live head index, so removed
// and renamed symbols are reported from the base side.
type ChangedSymbol struct {
	ID          string            `json:"id"`
	Name        string            `json:"name"`
	Kind        string            `json:"kind"`
	File        string            `json:"file"`
	Line        int               `json:"line"`
	EndLine     int               `json:"end_line,omitempty"`
	Change      string            `json:"change"`
	ExportedAPI bool              `json:"exported_api"`
	BreakingAPI bool              `json:"breaking_api"`
	APIChange   string            `json:"api_change,omitempty"`
	Before      *ChangeSymbolRef  `json:"before,omitempty"`
	After       *ChangeSymbolRef  `json:"after,omitempty"`
	Impact      index.Impact      `json:"impact"`
	Tests       []index.TestReach `json:"tests"`
	Truncated   bool              `json:"callers_truncated"`
	Untested    bool              `json:"untested"`
}

// TestToRun is one concrete test entry point and the changed symbols it
// statically reaches.
type TestToRun struct {
	ID      string   `json:"id"`
	Name    string   `json:"name"`
	Package string   `json:"package"`
	PkgPath string   `json:"pkg_path"`
	PkgRel  string   `json:"pkg_rel"`
	File    string   `json:"file"`
	Line    int      `json:"line"`
	Symbols []string `json:"symbols"`
}
