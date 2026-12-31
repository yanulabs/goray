package main

import (
	"fmt"
	"io"
	"strings"

	"github.com/yanulabs/goray/internal/diff"
)

func printDiffMarkdown(w io.Writer, report diff.Report) error {
	var b strings.Builder
	if report.Partial {
		fmt.Fprintf(&b, "> **Partial index:** %d package(s) excluded: %s\n\n", len(report.ExcludedPackages), strings.Join(report.ExcludedPackages, ", "))
	}
	if len(report.CoverageWarnings) > 0 {
		for _, warning := range report.CoverageWarnings {
			fmt.Fprintf(&b, "> **Coverage warning:** %s\n", warning)
		}
		b.WriteString("\n")
	}
	writeDiffSummaryMarkdown(&b, report)
	writeDiffCyclesMarkdown(&b, report.Cycles)
	writeDiffAPIMarkdown(&b, report.API)
	writeDiffUndocumentedAPIMarkdown(&b, report.UndocumentedAPI)
	writeDiffHotspotsMarkdown(&b, report.Hotspots)
	writeDiffDeadCodeMarkdown(&b, report.Dead)
	writeDiffLayeringMarkdown(&b, report)
	if len(report.Failed) > 0 {
		fmt.Fprintf(&b, "\n**Failed gates:** %s\n", strings.Join(report.Failed, ", "))
	}
	_, err := io.WriteString(w, b.String())
	return err
}

func writeDiffSummaryMarkdown(b *strings.Builder, report diff.Report) {
	head := diff.WorkingTreeRef
	if report.HeadRef != "" && report.HeadRef != diff.WorkingTreeRef {
		head = fmt.Sprintf("`%s`", report.HeadRef)
	}
	fmt.Fprintf(b, "# goray diff: `%s` vs %s\n\n", report.BaseRef, head)
	fmt.Fprintf(b, "Base commit: `%s`  \nHead commit: `%s`\n\n", report.BaseCommit, report.Head)
	fmt.Fprintf(b, "| Metric | Base | Head | Delta |\n|---|---:|---:|---:|\n")
	row := func(name string, before, after int) {
		fmt.Fprintf(b, "| %s | %d | %d | %+d |\n", name, before, after, after-before)
	}
	row("Packages", report.Summary.PackagesBase, report.Summary.Packages)
	row("Files", report.Summary.FilesBase, report.Summary.Files)
	row("LOC", report.Summary.LOCBase, report.Summary.LOC)
	row("Symbols", report.Summary.SymbolsBase, report.Summary.Symbols)
	row("Module edges", report.Summary.ModuleEdgesBase, report.Summary.ModuleEdges)
	fmt.Fprintf(b, "| Untested hotspots | - | %d | - |\n", report.Summary.UntestedHotspots)
}

func writeDiffCyclesMarkdown(b *strings.Builder, cycles diff.Cycles) {
	fmt.Fprintf(b, "\n## Cycles\n\n- New: %d\n- Resolved: %d\n- SCC modules: %d\n- Truncated: %t\n",
		len(cycles.New), len(cycles.Resolved), cycles.TotalSCCSize, cycles.Truncated)
	for _, cycle := range cycles.New {
		fmt.Fprintf(b, "  - `%s`\n", cycle)
	}
	for _, cycle := range cycles.Resolved {
		fmt.Fprintf(b, "  - resolved `%s`\n", cycle)
	}
	for _, edge := range cycles.NewSCCEdges {
		fmt.Fprintf(b, "  - new SCC edge `%s`\n", edge)
	}
	if len(cycles.Components) > 0 {
		b.WriteString("\n### Strongly Connected Components\n\n")
		for _, component := range cycles.Components {
			fmt.Fprintf(b, "- `%s`: remove `%s`\n",
				strings.Join(component.Members, ", "), component.FeedbackEdgeString())
		}
	}
}

func writeDiffAPIMarkdown(b *strings.Builder, api diff.API) {
	fmt.Fprintf(b, "\n## Breaking API\n\n- Removed: %d\n- Modified: %d\n- Added: %d\n",
		len(api.Removed), len(api.Modified), len(api.Added))
	for _, change := range api.Removed {
		fmt.Fprintf(b, "  - removed `%s` (%s:%d)\n", change.Name, change.File, change.Line)
	}
	for _, change := range api.Modified {
		fmt.Fprintf(b, "  - modified `%s` (%s:%d): `%s` -> `%s`\n", change.Name, change.File, change.Line, change.Before, change.After)
	}
}

func writeDiffUndocumentedAPIMarkdown(b *strings.Builder, items []diff.APIChange) {
	fmt.Fprintf(b, "\n## Undocumented API\n\n- New exported symbols without a doc comment: %d\n", len(items))
	for _, change := range items {
		fmt.Fprintf(b, "  - `%s` (%s:%d)\n", change.Name, change.File, change.Line)
	}
}

func writeDiffHotspotsMarkdown(b *strings.Builder, hotspots diff.Hotspots) {
	fmt.Fprintf(b, "\n## Hotspots\n\n- New untested complex functions: %d\n", len(hotspots.New))
	for _, hotspot := range hotspots.New {
		suffix := ""
		if hotspot.Executed != nil || hotspot.CoveragePct != nil {
			suffix = fmt.Sprintf(" [executed=%s coverage=%.1f%%]", boolLabel(hotspot.Executed), floatLabel(hotspot.CoveragePct))
		}
		fmt.Fprintf(b, "  - `%s` CC=%d LOC=%d (%s:%d)%s\n", hotspot.Name, hotspot.AfterCC, hotspot.AfterLOC, hotspot.File, hotspot.Line, suffix)
	}
	if len(hotspots.TopDelta) > 0 {
		b.WriteString("\n| Function | CC | LOC | ΔCC | ΔLOC |\n|---|---:|---:|---:|---:|\n")
		for _, hotspot := range hotspots.TopDelta {
			fmt.Fprintf(b, "| `%s` | %d -> %d | %d -> %d | %+d | %+d |\n",
				hotspot.Name, hotspot.BeforeCC, hotspot.AfterCC, hotspot.BeforeLOC, hotspot.AfterLOC, hotspot.DeltaCC, hotspot.DeltaLOC)
		}
	}
}

func boolLabel(value *bool) string {
	if value == nil {
		return "-"
	}
	if *value {
		return "true"
	}
	return "false"
}

func floatLabel(value *float64) float64 {
	if value == nil {
		return 0
	}
	return *value
}

func writeDiffDeadCodeMarkdown(b *strings.Builder, dead diff.DeadCode) {
	fmt.Fprintf(b, "\n## Dead Code\n\n- New: %d\n- Removed: %d\n", len(dead.New), len(dead.Removed))
	for _, item := range dead.New {
		fmt.Fprintf(b, "  - new `%s` (%s:%d)\n", item.Name, item.File, item.Line)
	}
	for _, item := range dead.Removed {
		fmt.Fprintf(b, "  - removed `%s` (%s:%d)\n", item.Name, item.File, item.Line)
	}
}

func writeDiffLayeringMarkdown(b *strings.Builder, report diff.Report) {
	rules := report.Layering
	fmt.Fprintf(b, "\n## Layering\n\n")
	if !rules.Configured {
		fmt.Fprintf(b, "- No rules config found (default `.goray.yml`).\n")
		return
	}
	fmt.Fprintf(b, "- Config: `%s`\n- Current violations: %d\n- New: %d\n- Resolved: %d\n",
		rules.ConfigPath, rules.Total, len(rules.New), len(rules.Resolved))
	for _, violation := range rules.New {
		suffix := ""
		if violation.Test {
			suffix = " [test]"
		}
		fmt.Fprintf(b, "  - new `%s`: `%s` -> `%s` at `%s:%d`%s\n",
			violation.Rule, violation.From, violation.To, violation.File, violation.Line, suffix)
		if violation.Message != "" {
			fmt.Fprintf(b, "    %s\n", violation.Message)
		}
	}
	for _, violation := range rules.Resolved {
		fmt.Fprintf(b, "  - resolved `%s`: `%s` -> `%s`\n", violation.Rule, violation.From, violation.To)
	}
	if rules.Truncated {
		fmt.Fprintf(b, "\n> Layering violations were truncated at %d; new-violation results may be incomplete.\n", len(rules.Violations))
	}
}
