package render

import (
	"strings"

	"github.com/yanulabs/goray/internal/index"
)

type jsonRenderer struct{ baseRenderer }

func newJSON() jsonRenderer {
	return jsonRenderer{baseRenderer{name: "json"}}
}

func (jsonRenderer) RenderCodebaseMap(idx *index.Index) string {
	hotspots := codebaseHotspots(idx, 10)
	large := make([]index.FileMetric, 0, len(idx.LargeFiles))
	for _, file := range idx.LargeFiles {
		if !file.Generated {
			large = append(large, file)
		}
	}
	large = limit(large, 10)

	cycleReport := idx.ModuleCycleReport()
	cycleStrings := make([]string, 0, len(cycleReport.Cycles))
	for _, cycle := range cycleReport.Cycles {
		cycleStrings = append(cycleStrings, strings.Join(cycle, " -> "))
	}
	components := cycleReport.Components
	if components == nil {
		components = []index.ModuleCycleComponent{}
	}

	view := map[string]any{
		"module_path":             idx.ModulePath,
		"packages":                len(idx.Packages),
		"symbols":                 len(idx.Symbols),
		"generated_files":         generatedFileCount(idx),
		"untracked_files":         untrackedFileCount(idx),
		"modules":                 idx.ModulesByLOC(),
		"cross_module_edges":      moduleEdges(idx),
		"module_cycles":           cycleStrings,
		"module_cycle_components": components,
		"truncated":               cycleReport.Truncated,
		"total_scc_size":          cycleReport.TotalSCCSize,
		"large_files":             large,
		"top_complex":             hotspots,
		"top_hotspots":            hotspots,
		"partial":                 idx.Partial || len(idx.ExcludedPackages) > 0,
		"excluded_packages":       nonNilStrings(idx.ExcludedPackages),
	}
	if idx.HasCoverage() {
		view["coverage_mode"] = idx.Coverage.Mode
		view["coverage_profiles"] = nonNilStrings(idx.Coverage.Profiles)
	}
	if len(idx.CoverageWarnings) > 0 {
		view["coverage_warnings"] = nonNilStrings(idx.CoverageWarnings)
	}
	return JSON(view)
}

func nonNilStrings(values []string) []string {
	if values == nil {
		return []string{}
	}
	return values
}

func (jsonRenderer) RenderModule(idx *index.Index, mod *index.ModSummary) string {
	view := struct {
		*index.ModSummary
		Subpackages []*index.PkgInfo `json:"subpackages"`
	}{
		ModSummary:  mod,
		Subpackages: modulePackages(idx, mod.Name),
	}
	return JSON(view)
}

func (jsonRenderer) RenderGraph(graph index.Graph) string {
	return JSON(graph)
}
