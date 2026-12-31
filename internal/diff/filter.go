package diff

import (
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/yanulabs/goray/internal/index"
	"github.com/yanulabs/goray/internal/layering"
)

// Baseline finding kinds. A finding is identified by kind plus the ordered
// key parts emitted below; line numbers are deliberately excluded so moving a
// finding within a file does not invalidate an accepted baseline entry.
const (
	findingCyclesNew        = "cycles.new"
	findingCyclesNewSCCEdge = "cycles.new_scc_edge"
	findingCyclesResolved   = "cycles.resolved"
	findingAPIRemoved       = "api.removed"
	findingAPIModified      = "api.modified"
	findingAPIAdded         = "api.added"
	findingUndocumentedAPI  = "undocumented_api"
	findingHotspotNew       = "hotspots.new"
	findingHotspotDelta     = "hotspots.delta"
	findingDeadNew          = "dead_code.new"
	findingDeadRemoved      = "dead_code.removed"
	findingLayeringNew      = "layering.new"
	findingLayeringResolved = "layering.resolved"
)

type packageLocation struct {
	pkgPath string
	pkgRel  string
	module  string
}

type symbolLocation struct {
	pkgPath string
	pkgRel  string
	module  string
}

// findingIndex resolves finding IDs back to package/module metadata so ignore
// globs can match package paths as well as files.
type findingIndex struct {
	symbols  map[string]symbolLocation
	packages map[string]packageLocation
	modules  map[string][]packageLocation
}

func buildFindingIndex(indexes ...*index.Index) *findingIndex {
	out := &findingIndex{
		symbols:  map[string]symbolLocation{},
		packages: map[string]packageLocation{},
		modules:  map[string][]packageLocation{},
	}
	seenPackages := map[string]bool{}
	for _, idx := range indexes {
		if idx == nil {
			continue
		}
		for _, pkg := range idx.Packages {
			if pkg == nil {
				continue
			}
			loc := packageLocation{pkgPath: pkg.PkgPath, pkgRel: pkg.RelPath, module: pkg.ModuleArea}
			if pkg.PkgPath != "" {
				out.packages[pkg.PkgPath] = loc
			}
			if pkg.RelPath != "" {
				out.packages[pkg.RelPath] = loc
			}
			key := pkg.PkgPath + "\x00" + pkg.RelPath
			if !seenPackages[key] && pkg.ModuleArea != "" {
				seenPackages[key] = true
				out.modules[pkg.ModuleArea] = append(out.modules[pkg.ModuleArea], loc)
			}
		}
		for id, sym := range idx.Symbols {
			if sym == nil {
				continue
			}
			loc := symbolLocation{pkgPath: sym.PkgPath, pkgRel: sym.PkgRel, module: sym.ModuleArea}
			if id != "" {
				out.symbols[id] = loc
			}
			if canonical := sym.CanonicalID(); canonical != "" {
				out.symbols[canonical] = loc
			}
		}
	}
	return out
}

type findingMatcher struct {
	globs *layering.GlobMatcher
	index *findingIndex
}

func newFindingMatcher(globs *layering.GlobMatcher, indexes ...*index.Index) *findingMatcher {
	return &findingMatcher{globs: globs, index: buildFindingIndex(indexes...)}
}

func (m *findingMatcher) matchesFileSymbol(file, id, module string) bool {
	values := fileMatchValues(file)
	if id != "" {
		values = append(values, id)
		if strings.HasPrefix(id, "sym:") {
			values = append(values, strings.TrimPrefix(id, "sym:"))
		}
	}
	values = appendModuleValues(values, module)
	if loc, ok := m.index.symbols[id]; ok {
		values = appendLocationValues(values, loc.pkgPath, loc.pkgRel, loc.module)
	}
	if loc, ok := m.index.packages[id]; ok {
		values = appendLocationValues(values, loc.pkgPath, loc.pkgRel, loc.module)
	}
	return m.globs.Match(values...)
}

func (m *findingMatcher) matchesViolation(violation layering.Violation) bool {
	values := fileMatchValues(violation.File)
	values = append(values, violation.From, violation.To)
	if loc, ok := m.index.packages[violation.From]; ok {
		values = appendLocationValues(values, loc.pkgPath, loc.pkgRel, loc.module)
	}
	if loc, ok := m.index.packages[violation.To]; ok {
		values = appendLocationValues(values, loc.pkgPath, loc.pkgRel, loc.module)
	}
	return m.globs.Match(values...)
}

func (m *findingMatcher) matchesCycle(cycle string) bool {
	if m.globs.Match(cycle) {
		return true
	}
	for _, node := range strings.Split(cycle, " -> ") {
		node = strings.TrimSpace(node)
		if node == "" {
			continue
		}
		if m.globs.Match(node, "mod:"+node) {
			return true
		}
		locs := m.index.modules[node]
		if len(locs) == 0 {
			continue
		}
		allMatch := true
		for _, loc := range locs {
			if !m.globs.Match(appendLocationValues(nil, loc.pkgPath, loc.pkgRel, loc.module)...) {
				allMatch = false
				break
			}
		}
		if allMatch {
			return true
		}
	}
	return false
}

func fileMatchValues(file string) []string {
	file = strings.TrimSpace(filepath.ToSlash(file))
	if file == "" {
		return nil
	}
	values := []string{file}
	if dir := filepath.ToSlash(filepath.Dir(file)); dir != "." && dir != "" {
		values = append(values, dir)
	}
	return values
}

func appendModuleValues(values []string, module string) []string {
	if module != "" {
		values = append(values, module, "mod:"+module)
	}
	return values
}

func appendLocationValues(values []string, pkgPath, pkgRel, module string) []string {
	if pkgPath != "" {
		values = append(values, pkgPath)
	}
	if pkgRel != "" {
		values = append(values, pkgRel)
	}
	return appendModuleValues(values, module)
}

func filterOut[T any](items []T, drop func(T) bool) ([]T, int) {
	if len(items) == 0 {
		return items, 0
	}
	removed := 0
	out := make([]T, 0, len(items))
	for _, item := range items {
		if drop(item) {
			removed++
			continue
		}
		out = append(out, item)
	}
	if removed == 0 {
		return items, 0
	}
	if len(out) == 0 {
		return nil, removed
	}
	return out, removed
}

// filterReportIgnored removes findings matching ignore globs. It returns the
// number of delta findings removed; current layering violations are filtered
// alongside them and adjust the layering totals without double-counting.
func filterReportIgnored(report *Report, globs *layering.GlobMatcher, base, head *index.Index) int {
	if globs == nil || globs.Len() == 0 {
		normalizeLayeringViolations(&report.Layering)
		return 0
	}
	matcher := newFindingMatcher(globs, base, head)
	removed := 0
	var n int
	report.Cycles.New, n = filterOut(report.Cycles.New, matcher.matchesCycle)
	removed += n
	report.Cycles.NewSCCEdges, n = filterOut(report.Cycles.NewSCCEdges, matcher.matchesCycle)
	removed += n
	report.Cycles.Resolved, n = filterOut(report.Cycles.Resolved, matcher.matchesCycle)
	removed += n
	report.API.Removed, n = filterOut(report.API.Removed, func(change APIChange) bool {
		return matcher.matchesFileSymbol(change.File, change.ID, "")
	})
	removed += n
	report.API.Modified, n = filterOut(report.API.Modified, func(change APIChange) bool {
		return matcher.matchesFileSymbol(change.File, change.ID, "")
	})
	removed += n
	report.API.Added, n = filterOut(report.API.Added, func(change APIChange) bool {
		return matcher.matchesFileSymbol(change.File, change.ID, "")
	})
	removed += n
	report.UndocumentedAPI, n = filterOut(report.UndocumentedAPI, func(change APIChange) bool {
		return matcher.matchesFileSymbol(change.File, change.ID, "")
	})
	removed += n
	report.Hotspots.New, n = filterOut(report.Hotspots.New, func(hotspot Hotspot) bool {
		return matcher.matchesFileSymbol(hotspot.File, hotspot.ID, hotspot.Module)
	})
	removed += n
	report.Hotspots.TopDelta, n = filterOut(report.Hotspots.TopDelta, func(hotspot Hotspot) bool {
		return matcher.matchesFileSymbol(hotspot.File, hotspot.ID, hotspot.Module)
	})
	removed += n
	report.Dead.New, n = filterOut(report.Dead.New, func(item DeadItem) bool {
		return matcher.matchesFileSymbol(item.File, item.ID, item.Module)
	})
	removed += n
	report.Dead.Removed, n = filterOut(report.Dead.Removed, func(item DeadItem) bool {
		return matcher.matchesFileSymbol(item.File, item.ID, item.Module)
	})
	removed += n
	report.Layering.New, n = filterOut(report.Layering.New, matcher.matchesViolation)
	removed += n
	report.Layering.Resolved, n = filterOut(report.Layering.Resolved, matcher.matchesViolation)
	removed += n
	filterLayeringViolations(&report.Layering, matcher.matchesViolation)
	return removed
}

func filterLayeringViolations(report *layering.Report, drop func(layering.Violation) bool) {
	wasTruncated := report.Truncated
	filtered, removed := filterOut(report.Violations, drop)
	if removed > 0 {
		report.Total -= removed
		if report.Total < len(filtered) {
			report.Total = len(filtered)
		}
		if report.Total < 0 {
			report.Total = 0
		}
	}
	if filtered == nil {
		filtered = []layering.Violation{}
	}
	report.Violations = filtered
	report.Truncated = wasTruncated || report.Total > len(report.Violations)
}

func normalizeLayeringViolations(report *layering.Report) {
	if report.Violations == nil {
		report.Violations = []layering.Violation{}
	}
}

func collectBaselineFindings(report Report) []baselineFinding {
	var out []baselineFinding
	add := func(kind string, key ...string) {
		out = append(out, baselineFinding{Kind: kind, Key: append([]string(nil), key...)})
	}
	for _, cycle := range report.Cycles.New {
		add(findingCyclesNew, cycle)
	}
	for _, edge := range report.Cycles.NewSCCEdges {
		add(findingCyclesNewSCCEdge, edge)
	}
	for _, cycle := range report.Cycles.Resolved {
		add(findingCyclesResolved, cycle)
	}
	for _, change := range report.API.Removed {
		add(findingAPIRemoved, apiRemovedKey(change)...)
	}
	for _, change := range report.API.Modified {
		add(findingAPIModified, apiModifiedKey(change)...)
	}
	for _, change := range report.API.Added {
		add(findingAPIAdded, apiAddedKey(change)...)
	}
	for _, change := range report.UndocumentedAPI {
		add(findingUndocumentedAPI, undocumentedAPIKey(change)...)
	}
	for _, hotspot := range report.Hotspots.New {
		add(findingHotspotNew, hotspotNewKey(hotspot)...)
	}
	for _, hotspot := range report.Hotspots.TopDelta {
		add(findingHotspotDelta, hotspotDeltaKey(hotspot)...)
	}
	for _, item := range report.Dead.New {
		add(findingDeadNew, deadKey(item)...)
	}
	for _, item := range report.Dead.Removed {
		add(findingDeadRemoved, deadKey(item)...)
	}
	for _, violation := range report.Layering.New {
		add(findingLayeringNew, layeringViolationKey(violation)...)
	}
	for _, violation := range report.Layering.Resolved {
		add(findingLayeringResolved, layeringViolationKey(violation)...)
	}
	return out
}

func apiRemovedKey(change APIChange) []string {
	return []string{change.ID, change.Kind}
}

func apiModifiedKey(change APIChange) []string {
	return []string{change.ID, change.Kind, change.Before, change.After}
}

func apiAddedKey(change APIChange) []string {
	return []string{change.ID, change.Kind, change.Before, change.After}
}

func undocumentedAPIKey(change APIChange) []string {
	return []string{change.ID, change.Kind}
}

func hotspotNewKey(hotspot Hotspot) []string {
	return []string{hotspot.ID}
}

func hotspotDeltaKey(hotspot Hotspot) []string {
	return []string{hotspot.ID, strconv.FormatBool(hotspot.CoverageLost)}
}

func deadKey(item DeadItem) []string {
	return []string{item.ID}
}

func layeringViolationKey(violation layering.Violation) []string {
	return []string{
		violation.Rule, violation.From, violation.To, violation.File,
		strconv.FormatBool(violation.Test),
	}
}

func baselineKeyID(kind string, key []string) string {
	return kind + "\x00" + strings.Join(key, "\x00")
}

func baselineKeySet(doc *baselineDocument) map[string]bool {
	out := map[string]bool{}
	if doc == nil {
		return out
	}
	for _, finding := range doc.Findings {
		out[baselineKeyID(finding.Kind, finding.Key)] = true
	}
	return out
}

// filterReportBaselined removes findings present in the baseline. It returns
// the number of delta findings removed.
func filterReportBaselined(report *Report, doc *baselineDocument) int {
	set := baselineKeySet(doc)
	if len(set) == 0 {
		normalizeLayeringViolations(&report.Layering)
		return 0
	}
	removed := 0
	var n int
	report.Cycles.New, n = filterOut(report.Cycles.New, func(cycle string) bool {
		return set[baselineKeyID(findingCyclesNew, []string{cycle})]
	})
	removed += n
	report.Cycles.NewSCCEdges, n = filterOut(report.Cycles.NewSCCEdges, func(edge string) bool {
		return set[baselineKeyID(findingCyclesNewSCCEdge, []string{edge})]
	})
	removed += n
	report.Cycles.Resolved, n = filterOut(report.Cycles.Resolved, func(cycle string) bool {
		return set[baselineKeyID(findingCyclesResolved, []string{cycle})]
	})
	removed += n
	report.API.Removed, n = filterOut(report.API.Removed, func(change APIChange) bool {
		return set[baselineKeyID(findingAPIRemoved, apiRemovedKey(change))]
	})
	removed += n
	report.API.Modified, n = filterOut(report.API.Modified, func(change APIChange) bool {
		return set[baselineKeyID(findingAPIModified, apiModifiedKey(change))]
	})
	removed += n
	report.API.Added, n = filterOut(report.API.Added, func(change APIChange) bool {
		return set[baselineKeyID(findingAPIAdded, apiAddedKey(change))]
	})
	removed += n
	report.UndocumentedAPI, n = filterOut(report.UndocumentedAPI, func(change APIChange) bool {
		return set[baselineKeyID(findingUndocumentedAPI, undocumentedAPIKey(change))]
	})
	removed += n
	report.Hotspots.New, n = filterOut(report.Hotspots.New, func(hotspot Hotspot) bool {
		return set[baselineKeyID(findingHotspotNew, hotspotNewKey(hotspot))]
	})
	removed += n
	report.Hotspots.TopDelta, n = filterOut(report.Hotspots.TopDelta, func(hotspot Hotspot) bool {
		return set[baselineKeyID(findingHotspotDelta, hotspotDeltaKey(hotspot))]
	})
	removed += n
	report.Dead.New, n = filterOut(report.Dead.New, func(item DeadItem) bool {
		return set[baselineKeyID(findingDeadNew, deadKey(item))]
	})
	removed += n
	report.Dead.Removed, n = filterOut(report.Dead.Removed, func(item DeadItem) bool {
		return set[baselineKeyID(findingDeadRemoved, deadKey(item))]
	})
	removed += n
	report.Layering.New, n = filterOut(report.Layering.New, func(violation layering.Violation) bool {
		return set[baselineKeyID(findingLayeringNew, layeringViolationKey(violation))]
	})
	removed += n
	report.Layering.Resolved, n = filterOut(report.Layering.Resolved, func(violation layering.Violation) bool {
		return set[baselineKeyID(findingLayeringResolved, layeringViolationKey(violation))]
	})
	removed += n
	filterLayeringViolations(&report.Layering, func(violation layering.Violation) bool {
		return set[baselineKeyID(findingLayeringNew, layeringViolationKey(violation))]
	})
	return removed
}

func sortedBaselineFindings(findings []baselineFinding) []baselineFinding {
	out := append([]baselineFinding(nil), findings...)
	sort.Slice(out, func(i, j int) bool {
		if out[i].Kind != out[j].Kind {
			return out[i].Kind < out[j].Kind
		}
		return compareStringSlices(out[i].Key, out[j].Key) < 0
	})
	deduped := make([]baselineFinding, 0, len(out))
	seen := map[string]bool{}
	for _, finding := range out {
		id := baselineKeyID(finding.Kind, finding.Key)
		if seen[id] {
			continue
		}
		seen[id] = true
		finding.Key = append([]string(nil), finding.Key...)
		deduped = append(deduped, finding)
	}
	return deduped
}

func compareStringSlices(left, right []string) int {
	for i := 0; i < len(left) && i < len(right); i++ {
		if left[i] < right[i] {
			return -1
		}
		if left[i] > right[i] {
			return 1
		}
	}
	switch {
	case len(left) < len(right):
		return -1
	case len(left) > len(right):
		return 1
	default:
		return 0
	}
}
