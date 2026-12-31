package index

import (
	"sort"
	"strings"
)

// stdlibModule is the synthetic module name used for standard-library imports
// and symbol usages when include_stdlib is enabled.
const stdlibModule = "std"

// ExternalRequirement is one module requirement declared by go.mod (or merged
// across the modules of a go.work workspace).
type ExternalRequirement struct {
	Module           string   `json:"module"`
	Version          string   `json:"version,omitempty"`
	Direct           bool     `json:"direct"`
	Indirect         bool     `json:"indirect"`
	ReplacedBy       string   `json:"replaced_by,omitempty"`
	DeclaredIn       []string `json:"declared_in,omitempty"`
	Stdlib           bool     `json:"stdlib,omitempty"`
	Used             bool     `json:"used"`
	UsedTransitively bool     `json:"used_transitively,omitempty"`
	Unused           bool     `json:"unused,omitempty"`
	IndirectDirect   bool     `json:"indirect_direct,omitempty"`
	ImportedPackages int      `json:"imported_packages"`
	ImportSites      int      `json:"import_sites"`
	Files            int      `json:"files"`
	FanIn            int      `json:"fan_in"`
	Symbols          int      `json:"symbols"`
	SymbolUsages     int      `json:"symbol_usages"`
	Importers        []string `json:"importers,omitempty"`
}

// ExternalImport is one import declaration of a third-party package by an
// indexed package.
type ExternalImport struct {
	Module  string `json:"module"`
	Package string `json:"package"`
	Stdlib  bool   `json:"stdlib,omitempty"`
	FromPkg string `json:"from_pkg"`
	FromMod string `json:"from_mod,omitempty"`
	File    string `json:"file"`
	Line    int    `json:"line"`
	Alias   string `json:"alias,omitempty"`
	Blank   bool   `json:"blank,omitempty"`
	Dot     bool   `json:"dot,omitempty"`
	Test    bool   `json:"test,omitempty"`
}

// ExternalSymbolUsage is one type-checked use of an external symbol.
type ExternalSymbolUsage struct {
	Module     string `json:"module"`
	Package    string `json:"package"`
	Symbol     string `json:"symbol"`
	Name       string `json:"name"`
	Kind       string `json:"kind"`
	Stdlib     bool   `json:"stdlib,omitempty"`
	FromPkg    string `json:"from_pkg"`
	FromMod    string `json:"from_mod,omitempty"`
	FromFuncID string `json:"from_func_id,omitempty"`
	FromFunc   string `json:"from_func,omitempty"`
	File       string `json:"file"`
	Line       int    `json:"line"`
	Test       bool   `json:"test,omitempty"`
}

// ExternalDependencyIndex is the build-time snapshot of module requirements,
// external import sites, and external symbol uses. It is additive: indexes
// built without external packages simply leave the slices empty.
type ExternalDependencyIndex struct {
	Requirements []ExternalRequirement `json:"requirements"`
	Imports      []ExternalImport      `json:"imports"`
	Symbols      []ExternalSymbolUsage `json:"symbols"`
}

// ExternalDependencyOptions filters and paginates an external dependency
// report.
type ExternalDependencyOptions struct {
	Module          string
	Package         string
	Symbol          string
	IncludeStdlib   bool
	IncludeIndirect bool
	IncludeUnused   bool
	IncludeTests    bool
	Limit           int
	Offset          int
	Vulnerable      []string
}

// ExternalDependencyReport is the MCP/JSON payload for one query.
type ExternalDependencyReport struct {
	RootDir         string                    `json:"root_dir"`
	Workspace       bool                      `json:"workspace"`
	Module          string                    `json:"module,omitempty"`
	Package         string                    `json:"package,omitempty"`
	Symbol          string                    `json:"symbol,omitempty"`
	IncludeStdlib   bool                      `json:"include_stdlib"`
	IncludeIndirect bool                      `json:"include_indirect"`
	IncludeUnused   bool                      `json:"include_unused"`
	IncludeTests    bool                      `json:"include_tests"`
	Requirements    []ExternalRequirement     `json:"requirements"`
	Imports         []ExternalImport          `json:"imports"`
	Symbols         []ExternalSymbolUsage     `json:"symbols"`
	Unused          []ExternalRequirement     `json:"unused"`
	IndirectDirect  []ExternalRequirement     `json:"indirect_direct"`
	Vulnerable      []VulnerableSymbolReport  `json:"vulnerable_symbols,omitempty"`
	Summary         ExternalDependencySummary `json:"summary"`
	Limit           int                       `json:"limit"`
	Offset          int                       `json:"offset"`
	ImportTotal     int                       `json:"import_total"`
	SymbolTotal     int                       `json:"symbol_total"`
	ImportsReturned int                       `json:"imports_returned"`
	SymbolsReturned int                       `json:"symbols_returned"`
	Truncated       bool                      `json:"truncated"`
	NextOffset      int                       `json:"next_offset,omitempty"`
}

// ExternalDependencySummary holds totals across the filtered result set.
type ExternalDependencySummary struct {
	Requirements     int `json:"requirements"`
	Direct           int `json:"direct"`
	Indirect         int `json:"indirect"`
	Unused           int `json:"unused"`
	IndirectDirect   int `json:"indirect_direct"`
	ImportedPackages int `json:"imported_packages"`
	ImportSites      int `json:"import_sites"`
	Symbols          int `json:"symbols"`
	SymbolUsages     int `json:"symbol_usages"`
}

// VulnerableSymbolReport reports whether a vulnerable symbol named by a
// govulncheck-style identifier is statically referenced and reachable.
type VulnerableSymbolReport struct {
	Symbol      string                 `json:"symbol"`
	Module      string                 `json:"module,omitempty"`
	Package     string                 `json:"package,omitempty"`
	Found       bool                   `json:"found"`
	Reachable   bool                   `json:"reachable"`
	Production  bool                   `json:"production"`
	TestOnly    bool                   `json:"test_only"`
	UsageCount  int                    `json:"usage_count"`
	Usages      []ExternalSymbolUsage  `json:"usages,omitempty"`
	Truncated   bool                   `json:"truncated,omitempty"`
	Entrypoints []VulnerableEntrypoint `json:"entrypoints,omitempty"`
}

// VulnerableEntrypoint names an exported, init, main, or package-level
// declaration that can statically reach a vulnerable symbol use.
type VulnerableEntrypoint struct {
	SymbolID string `json:"symbol_id"`
	Symbol   string `json:"symbol"`
	File     string `json:"file,omitempty"`
	Line     int    `json:"line,omitempty"`
	Depth    int    `json:"depth"`
}

type externalModuleRef struct {
	module string
	stdlib bool
}

type externalReplace struct {
	oldPath    string
	oldVersion string
	newPath    string
	newVersion string
}

// ExternalDependencyReport builds a filtered, bounded report from the
// build-time external dependency snapshot.
func (idx *Index) ExternalDependencyReport(opts ExternalDependencyOptions) ExternalDependencyReport {
	if opts.Limit <= 0 {
		opts.Limit = 100
	}
	if opts.Limit > 500 {
		opts.Limit = 500
	}
	if opts.Offset < 0 {
		opts.Offset = 0
	}
	report := ExternalDependencyReport{
		RootDir:         idx.RootDir,
		Workspace:       idx.Workspace,
		Module:          opts.Module,
		Package:         opts.Package,
		Symbol:          opts.Symbol,
		IncludeStdlib:   opts.IncludeStdlib,
		IncludeIndirect: opts.IncludeIndirect,
		IncludeUnused:   opts.IncludeUnused,
		IncludeTests:    opts.IncludeTests,
		Requirements:    []ExternalRequirement{},
		Imports:         []ExternalImport{},
		Symbols:         []ExternalSymbolUsage{},
		Unused:          []ExternalRequirement{},
		IndirectDirect:  []ExternalRequirement{},
		Limit:           opts.Limit,
		Offset:          opts.Offset,
	}
	data := idx.ExternalDependencies
	if data == nil {
		return report
	}

	moduleFilter := strings.TrimSpace(strings.TrimPrefix(opts.Module, "mod:"))
	packageFilter := strings.TrimSpace(strings.TrimPrefix(opts.Package, "pkg:"))
	symbolFilter := strings.TrimSpace(opts.Symbol)
	var allowed map[string]bool
	report.Requirements, report.Unused, report.IndirectDirect, allowed =
		filterExternalRequirements(data.Requirements, opts, moduleFilter)
	report.Imports = filterExternalImports(data.Imports, opts, moduleFilter, packageFilter, allowed)
	report.Symbols = filterExternalSymbols(data.Symbols, opts, moduleFilter, packageFilter, symbolFilter, allowed)

	report.Summary = summarizeExternal(report)
	report.ImportTotal = len(report.Imports)
	report.SymbolTotal = len(report.Symbols)
	allSymbols := report.Symbols
	report.Imports = pageExternal(report.Imports, opts.Offset, opts.Limit)
	report.Symbols = pageExternal(report.Symbols, opts.Offset, opts.Limit)
	report.ImportsReturned = len(report.Imports)
	report.SymbolsReturned = len(report.Symbols)
	report.Truncated = opts.Offset+report.ImportsReturned < report.ImportTotal ||
		opts.Offset+report.SymbolsReturned < report.SymbolTotal
	if report.Truncated && (report.ImportsReturned > 0 || report.SymbolsReturned > 0) {
		report.NextOffset = opts.Offset + opts.Limit
	}
	if len(opts.Vulnerable) > 0 {
		report.Vulnerable = idx.vulnerableSymbolReports(opts.Vulnerable, allSymbols)
	}
	return report
}

func filterExternalRequirements(all []ExternalRequirement, opts ExternalDependencyOptions, moduleFilter string) ([]ExternalRequirement, []ExternalRequirement, []ExternalRequirement, map[string]bool) {
	requirements := []ExternalRequirement{}
	unused := []ExternalRequirement{}
	indirectDirect := []ExternalRequirement{}
	allowed := map[string]bool{}
	for _, req := range all {
		if req.Stdlib && !opts.IncludeStdlib {
			continue
		}
		if moduleFilter != "" && req.Module != moduleFilter {
			continue
		}
		if req.Indirect && !req.IndirectDirect && !opts.IncludeIndirect {
			continue
		}
		if req.Unused && !opts.IncludeUnused {
			continue
		}
		allowed[req.Module] = true
		requirements = append(requirements, req)
		if req.Unused {
			unused = append(unused, req)
		}
		if req.IndirectDirect {
			indirectDirect = append(indirectDirect, req)
		}
	}
	return requirements, unused, indirectDirect, allowed
}

func filterExternalImports(all []ExternalImport, opts ExternalDependencyOptions, moduleFilter, packageFilter string, allowed map[string]bool) []ExternalImport {
	imports := []ExternalImport{}
	for _, site := range all {
		if site.Stdlib && !opts.IncludeStdlib {
			continue
		}
		if !allowed[site.Module] {
			continue
		}
		if moduleFilter != "" && site.Module != moduleFilter {
			continue
		}
		if packageFilter != "" && site.Package != packageFilter {
			continue
		}
		if !opts.IncludeTests && site.Test {
			continue
		}
		imports = append(imports, site)
	}
	return imports
}

func filterExternalSymbols(all []ExternalSymbolUsage, opts ExternalDependencyOptions, moduleFilter, packageFilter, symbolFilter string, allowed map[string]bool) []ExternalSymbolUsage {
	symbols := []ExternalSymbolUsage{}
	for _, use := range all {
		if use.Stdlib && !opts.IncludeStdlib {
			continue
		}
		if !allowed[use.Module] {
			continue
		}
		if moduleFilter != "" && use.Module != moduleFilter {
			continue
		}
		if packageFilter != "" && use.Package != packageFilter {
			continue
		}
		if symbolFilter != "" && !externalSymbolMatches(symbolFilter, use) {
			continue
		}
		if !opts.IncludeTests && use.Test {
			continue
		}
		symbols = append(symbols, use)
	}
	return symbols
}

func summarizeExternal(report ExternalDependencyReport) ExternalDependencySummary {
	summary := ExternalDependencySummary{
		Requirements:   len(report.Requirements),
		Unused:         len(report.Unused),
		IndirectDirect: len(report.IndirectDirect),
	}
	packages := map[string]struct{}{}
	symbols := map[string]struct{}{}
	for _, req := range report.Requirements {
		if req.Indirect {
			summary.Indirect++
		} else {
			summary.Direct++
		}
	}
	for _, site := range report.Imports {
		packages[site.Package] = struct{}{}
	}
	for _, use := range report.Symbols {
		symbols[use.Symbol] = struct{}{}
	}
	summary.ImportedPackages = len(packages)
	summary.ImportSites = len(report.Imports)
	summary.Symbols = len(symbols)
	summary.SymbolUsages = len(report.Symbols)
	return summary
}

func pageExternal[T any](items []T, offset, limit int) []T {
	if offset >= len(items) {
		return []T{}
	}
	end := offset + limit
	if end > len(items) {
		end = len(items)
	}
	return append([]T{}, items[offset:end]...)
}

func externalSymbolMatches(filter string, use ExternalSymbolUsage) bool {
	filter = strings.TrimPrefix(filter, "sym:")
	if filter == use.Symbol || filter == use.Name {
		return true
	}
	// Accept Type.Method, (*Type).Method, and bare method/field leaves.
	if strings.HasSuffix(use.Symbol, "."+filter) {
		return true
	}
	unstarred := strings.NewReplacer("(*", "(", "*", "", ")", "").Replace(filter)
	return unstarred != filter && strings.Contains(use.Symbol, "."+unstarred)
}

func (idx *Index) vulnerableSymbolReports(wanted []string, filtered []ExternalSymbolUsage) []VulnerableSymbolReport {
	bySymbol := map[string][]ExternalSymbolUsage{}
	for _, use := range filtered {
		bySymbol[use.Symbol] = append(bySymbol[use.Symbol], use)
	}
	seen := map[string]bool{}
	reports := make([]VulnerableSymbolReport, 0, len(wanted))
	for _, symbol := range wanted {
		symbol = strings.TrimSpace(symbol)
		if symbol == "" || seen[symbol] {
			continue
		}
		seen[symbol] = true
		usages := externalUsagesFor(bySymbol, symbol)
		entry := VulnerableSymbolReport{Symbol: symbol, UsageCount: len(usages)}
		if len(usages) > 0 {
			entry.Found = true
			entry.Module = usages[0].Module
			entry.Package = usages[0].Package
		}
		production := false
		testOnly := len(usages) > 0
		var roots []VulnerableEntrypoint
		for _, use := range usages {
			if use.Test {
				continue
			}
			production = true
			testOnly = false
			roots = append(roots, idx.vulnerableEntrypoints(use.FromFuncID, 8, 5)...)
		}
		entry.Production = production
		entry.TestOnly = testOnly && len(usages) > 0
		entry.Entrypoints = dedupeEntrypoints(roots)
		entry.Reachable = production && (len(entry.Entrypoints) > 0 || hasPackageLevelUsage(usages))
		shown := usages
		if len(shown) > 20 {
			shown = shown[:20]
			entry.Truncated = true
		}
		entry.Usages = shown
		reports = append(reports, entry)
	}
	return reports
}

func externalUsagesFor(bySymbol map[string][]ExternalSymbolUsage, wanted string) []ExternalSymbolUsage {
	if usages := bySymbol[wanted]; len(usages) > 0 {
		return usages
	}
	var out []ExternalSymbolUsage
	for symbol, usages := range bySymbol {
		if strings.HasSuffix(symbol, "."+wanted) {
			out = append(out, usages...)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a.Symbol != b.Symbol {
			return a.Symbol < b.Symbol
		}
		if a.File != b.File {
			return a.File < b.File
		}
		return a.Line < b.Line
	})
	return out
}

func hasPackageLevelUsage(usages []ExternalSymbolUsage) bool {
	for _, use := range usages {
		if use.Test {
			continue
		}
		if strings.HasSuffix(use.FromFuncID, ".init") {
			return true
		}
	}
	return false
}

// vulnerableEntrypoints walks reverse call edges from a use site and returns
// bounded roots: exported functions/methods, main/init, package-level vars and
// consts, and test functions.
func (idx *Index) vulnerableEntrypoints(fromFuncID string, maxDepth, maxRoots int) []VulnerableEntrypoint {
	if fromFuncID == "" {
		return nil
	}
	type item struct {
		id    string
		depth int
	}
	queue := []item{{id: fromFuncID}}
	visited := map[string]bool{}
	var out []VulnerableEntrypoint
	for len(queue) > 0 && len(out) < maxRoots {
		current := queue[0]
		queue = queue[1:]
		if visited[current.id] || current.depth > maxDepth {
			continue
		}
		visited[current.id] = true
		sym := idx.Symbols[current.id]
		if sym == nil {
			continue
		}
		callers := idx.Callers[current.id]
		if externalEntrypoint(sym) {
			out = append(out, VulnerableEntrypoint{
				SymbolID: sym.ID, Symbol: sym.Name, File: sym.File, Line: sym.Line,
				Depth: current.depth,
			})
		}
		if current.depth >= maxDepth {
			continue
		}
		for _, caller := range callers {
			if !visited[caller] {
				queue = append(queue, item{id: caller, depth: current.depth + 1})
			}
		}
	}
	return out
}

func externalEntrypoint(sym *Symbol) bool {
	if sym == nil {
		return false
	}
	if sym.Name == "main" || sym.Name == "init" || sym.IsTest {
		return true
	}
	if sym.Kind == "var" || sym.Kind == "const" {
		return true
	}
	return sym.Exported
}

func dedupeEntrypoints(items []VulnerableEntrypoint) []VulnerableEntrypoint {
	seen := map[string]bool{}
	out := make([]VulnerableEntrypoint, 0, len(items))
	for _, item := range items {
		if seen[item.SymbolID] {
			continue
		}
		seen[item.SymbolID] = true
		out = append(out, item)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Depth != out[j].Depth {
			return out[i].Depth < out[j].Depth
		}
		return out[i].SymbolID < out[j].SymbolID
	})
	return out
}
