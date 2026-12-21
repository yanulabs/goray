package diff

import (
	"fmt"
	"sort"
	"strings"

	"github.com/yanulabs/goray/internal/index"
	"github.com/yanulabs/goray/internal/layering"
)

const maxDiffHotspotDeltas = 10

// Gate names accepted by --fail-on and get_architecture_diff.
const (
	GateCycles   = "cycles"
	GateDeadCode = "dead_code"
	// GateDeadCodeUnreachable gates on the Dead section computed in
	// reachability mode (see Options/CompareWithLayeringMode).
	GateDeadCodeUnreachable = "dead_code_unreachable"
	GateBreakingAPI         = "breaking_api"
	GateUndocumentedAPI     = "undocumented_api"
	GateUntestedHotspots    = "untested_hotspots"
	GateLayering            = "layering"
)

// GateNames lists every supported gate in canonical order.
var GateNames = []string{GateCycles, GateDeadCode, GateDeadCodeUnreachable, GateBreakingAPI, GateUndocumentedAPI, GateUntestedHotspots, GateLayering}

// ValidGate reports whether gate is a supported fail-on gate.
func ValidGate(gate string) bool {
	for _, name := range GateNames {
		if gate == name {
			return true
		}
	}
	return false
}

// NormalizeGates accepts strings and arrays, splitting comma- or
// whitespace-separated values, and validates every gate. Duplicates are
// collapsed so repeated inputs do not duplicate failed_gates.
func NormalizeGates(values []string) ([]string, error) {
	seen := map[string]bool{}
	var out []string
	for _, value := range values {
		for _, gate := range strings.FieldsFunc(value, func(r rune) bool {
			return r == ',' || r == ' ' || r == '\t' || r == '\n'
		}) {
			if gate == "" || seen[gate] {
				continue
			}
			if !ValidGate(gate) {
				return nil, fmt.Errorf("unknown fail_on gate %q (use %s)", gate, strings.Join(GateNames, ", "))
			}
			seen[gate] = true
			out = append(out, gate)
		}
	}
	return out, nil
}

// compare computes every architectural delta between base and head. The
// returned Report has no ref metadata; BuildContext fills it in. The Dead
// section uses the dead-code mode selected by deadMode (empty =
// unreferenced).
func compare(base, head *index.Index, deadMode string) Report {
	return Report{
		Summary: Counters{
			Packages: len(head.Packages), PackagesBase: len(base.Packages),
			Files: indexFileCount(head), FilesBase: indexFileCount(base),
			LOC: indexLOC(head), LOCBase: indexLOC(base),
			Symbols: len(head.Symbols), SymbolsBase: len(base.Symbols),
			ModuleEdges: moduleEdgeCount(head), ModuleEdgesBase: moduleEdgeCount(base),
			UntestedHotspots: untestedHotspotCount(head),
		},
		Cycles:          compareCycles(base, head),
		API:             compareAPI(base, head),
		UndocumentedAPI: compareUndocumentedAPI(base, head),
		Hotspots:        compareHotspots(base, head),
		Dead:            compareDeadCode(base, head, deadMode),
	}
}

// CompareWithLayeringMode compares indexes and evaluates architecture rules
// against both sides with the same config, using the given dead-code mode
// (index.DeadCodeUnreferenced or index.DeadCodeUnreachable) for the Dead
// section. Rules are validated against the head index; the base side may
// legitimately lack packages that a new layer targets.
func CompareWithLayeringMode(base, head *index.Index, cfg layering.Config, configPath string, configured bool, deadMode string) (Report, error) {
	report := compare(base, head, deadMode)
	analyzer, err := layering.New(cfg, configPath, configured)
	if err != nil {
		return Report{}, err
	}
	baseReport, err := analyzer.Evaluate(base, false)
	if err != nil {
		return Report{}, err
	}
	headReport, err := analyzer.Evaluate(head, true)
	if err != nil {
		return Report{}, err
	}
	report.Layering = layering.Compare(baseReport, headReport)
	return report, nil
}

func compareCycles(base, head *index.Index) Cycles {
	baseReport := base.ModuleCycleReport()
	headReport := head.ModuleCycleReport()
	out := Cycles{
		Components:   headReport.Components,
		Truncated:    baseReport.Truncated || headReport.Truncated,
		TotalSCCSize: headReport.TotalSCCSize,
	}

	baseEdges := cycleSCCEdgeSet(base, baseReport.Components)
	headEdges := cycleSCCEdgeSet(head, headReport.Components)
	newEdgeSet := map[string]bool{}
	for edge := range headEdges {
		if !baseEdges[edge] {
			newEdgeSet[edge] = true
			out.NewSCCEdges = append(out.NewSCCEdges, edge)
		}
	}
	sort.Strings(out.NewSCCEdges)

	baseCycles := cycleSet(baseReport.Cycles)
	headCycles := cycleSet(headReport.Cycles)
	for cycle := range headCycles {
		if baseCycles[cycle] {
			continue
		}
		// When the base list is capped, absence is not proof of a new cycle.
		// Require the cycle to contain an edge that newly joined an SCC.
		if baseReport.Truncated && !cycleContainsAny(cycle, newEdgeSet) {
			continue
		}
		out.New = append(out.New, cycle)
	}
	// A capped head list cannot prove that a base cycle disappeared.
	if !headReport.Truncated {
		for cycle := range baseCycles {
			if !headCycles[cycle] {
				out.Resolved = append(out.Resolved, cycle)
			}
		}
	}
	sort.Strings(out.New)
	sort.Strings(out.Resolved)
	return out
}

func compareHotspots(base, head *index.Index) Hotspots {
	var out Hotspots
	headHotspots := complexFunctions(head)
	baseHotspots := complexFunctions(base)
	for id, after := range headHotspots {
		headCovered := hotspotCovered(head, id)
		if headCovered {
			continue
		}
		before, existed := baseHotspots[id]
		if !existed {
			out.New = append(out.New, after)
			continue
		}
		deltaCC := after.AfterCC - before.AfterCC
		deltaLOC := after.AfterLOC - before.AfterLOC
		// Improvements (lower CC/LOC with tests still present) must pass the
		// gate. Regressions and newly lost test coverage must not.
		regressed := deltaCC > 0 || deltaLOC > 0
		coverageLost := hotspotCovered(base, id) && !headCovered
		if !regressed && !coverageLost {
			continue
		}
		delta := after
		delta.BeforeCC = before.AfterCC
		delta.BeforeLOC = before.AfterLOC
		delta.DeltaCC = deltaCC
		delta.DeltaLOC = deltaLOC
		delta.CoverageLost = coverageLost
		out.TopDelta = append(out.TopDelta, delta)
	}
	sort.Slice(out.New, func(i, j int) bool {
		if out.New[i].AfterCC != out.New[j].AfterCC {
			return out.New[i].AfterCC > out.New[j].AfterCC
		}
		return out.New[i].ID < out.New[j].ID
	})
	sort.Slice(out.TopDelta, func(i, j int) bool {
		if out.TopDelta[i].CoverageLost != out.TopDelta[j].CoverageLost {
			return out.TopDelta[i].CoverageLost
		}
		left := out.TopDelta[i].DeltaCC*1000 + out.TopDelta[i].DeltaLOC
		right := out.TopDelta[j].DeltaCC*1000 + out.TopDelta[j].DeltaLOC
		if left != right {
			return left > right
		}
		return out.TopDelta[i].ID < out.TopDelta[j].ID
	})
	if len(out.TopDelta) > maxDiffHotspotDeltas {
		out.TopDelta = out.TopDelta[:maxDiffHotspotDeltas]
	}
	return out
}

func compareDeadCode(base, head *index.Index, deadMode string) DeadCode {
	var out DeadCode
	deadOpts := index.DeadCodeOptions{Mode: deadMode}
	baseDead := deadSet(base.DeadCode(deadOpts))
	headDead := deadSet(head.DeadCode(deadOpts))
	for id, item := range headDead {
		if _, ok := baseDead[id]; !ok {
			out.New = append(out.New, item)
		}
	}
	for id, item := range baseDead {
		if _, ok := headDead[id]; !ok {
			out.Removed = append(out.Removed, item)
		}
	}
	sortDeadItems(out.New)
	sortDeadItems(out.Removed)
	return out
}

func cycleSet(cycles [][]string) map[string]bool {
	out := map[string]bool{}
	for _, cycle := range cycles {
		out[strings.Join(cycle, " -> ")] = true
	}
	return out
}

func cycleSCCEdgeSet(idx *index.Index, components []index.ModuleCycleComponent) map[string]bool {
	out := map[string]bool{}
	for _, component := range components {
		members := make(map[string]bool, len(component.Members))
		for _, name := range component.Members {
			members[name] = true
		}
		for _, from := range component.Members {
			mod := idx.Modules[from]
			if mod == nil {
				continue
			}
			for to := range mod.OutModules {
				if members[to] {
					out[from+" -> "+to] = true
				}
			}
		}
	}
	return out
}

func cycleContainsAny(cycle string, edges map[string]bool) bool {
	nodes := strings.Split(cycle, " -> ")
	for i := 0; i+1 < len(nodes); i++ {
		if edges[nodes[i]+" -> "+nodes[i+1]] {
			return true
		}
	}
	return false
}

func complexFunctions(idx *index.Index) map[string]Hotspot {
	out := map[string]Hotspot{}
	for id, sym := range idx.Symbols {
		if sym.IsTest || (sym.Kind != "func" && sym.Kind != "method") || sym.Cyclomatic < 10 {
			continue
		}
		item := Hotspot{
			ID: id, Name: sym.Name, File: sym.File, Line: sym.Line, Module: sym.ModuleArea,
			AfterCC: sym.Cyclomatic, AfterLOC: sym.LOC, TestCovered: idx.TestCovered[id],
		}
		item.CoveragePct, item.Executed = hotspotCoverage(idx, id)
		out[id] = item
	}
	return out
}

func untestedHotspotCount(idx *index.Index) int {
	count := 0
	for id, sym := range idx.Symbols {
		if sym.IsTest || (sym.Kind != "func" && sym.Kind != "method") || sym.Cyclomatic < 10 {
			continue
		}
		if !hotspotCovered(idx, id) {
			count++
		}
	}
	return count
}

// hotspotCovered reports whether a hotspot counts as tested: executed
// coverage when a profile is loaded, otherwise static test reachability.
func hotspotCovered(idx *index.Index, id string) bool {
	if idx == nil {
		return false
	}
	if idx.HasCoverage() {
		cov, _ := idx.CoverageForSymbol(id)
		return cov.Executed
	}
	return idx.TestCovered[id]
}

func hotspotCoverage(idx *index.Index, id string) (*float64, *bool) {
	if idx == nil || !idx.HasCoverage() {
		return nil, nil
	}
	cov, _ := idx.CoverageForSymbol(id)
	pct := cov.CoveragePct
	executed := cov.Executed
	return &pct, &executed
}

func deadSet(items []*index.Symbol) map[string]DeadItem {
	out := map[string]DeadItem{}
	for _, sym := range items {
		out[sym.ID] = DeadItem{
			ID: sym.ID, Name: sym.Name, Kind: sym.Kind, Module: sym.ModuleArea,
			File: sym.File, Line: sym.Line,
		}
	}
	return out
}

func indexFileCount(idx *index.Index) int {
	n := 0
	for _, pkg := range idx.Packages {
		n += pkg.Files + pkg.TestFiles
	}
	return n
}

func indexLOC(idx *index.Index) int {
	n := 0
	for _, pkg := range idx.Packages {
		n += pkg.ProdLOC + pkg.TestLOC
	}
	return n
}

func moduleEdgeCount(idx *index.Index) int {
	n := 0
	for _, mod := range idx.Modules {
		n += len(mod.OutModules)
	}
	return n
}

func sortDeadItems(items []DeadItem) {
	sort.Slice(items, func(i, j int) bool { return items[i].ID < items[j].ID })
}

// GateTriggered reports whether a gate should fail for the given report.
func GateTriggered(report Report, gate string) bool {
	switch gate {
	case GateCycles:
		return len(report.Cycles.New) > 0 || len(report.Cycles.NewSCCEdges) > 0
	case GateDeadCode, GateDeadCodeUnreachable:
		return len(report.Dead.New) > 0
	case GateBreakingAPI:
		return len(report.API.Removed) > 0 || len(report.API.Modified) > 0
	case GateUndocumentedAPI:
		return len(report.UndocumentedAPI) > 0
	case GateUntestedHotspots:
		return len(report.Hotspots.New) > 0 || len(report.Hotspots.TopDelta) > 0
	case GateLayering:
		return len(report.Layering.New) > 0
	}
	return false
}

// FailedGates evaluates gates in order and returns the triggered ones.
func FailedGates(report Report, gates []string) []string {
	var failed []string
	for _, gate := range gates {
		if GateTriggered(report, gate) {
			failed = append(failed, gate)
		}
	}
	return failed
}
