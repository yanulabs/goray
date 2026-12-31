package index

import (
	"math/bits"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// HotspotOptions controls hotspot ranking and filtering.
type HotspotOptions struct {
	Target           string
	SortBy           string
	Limit            int
	Module           string
	ExcludeModules   []string
	MinComplexity    int
	MinLoc           int
	IncludeGenerated bool
	TrackedOnly      bool
	UntestedOnly     bool
	// Since overrides the git churn window. Zero selects the index default.
	Since time.Duration
}

func (opts HotspotOptions) selected(module string, generated, untracked bool) bool {
	if opts.Module != "" && module != opts.Module {
		return false
	}
	for _, excluded := range opts.ExcludeModules {
		if excluded != "" && module == excluded {
			return false
		}
	}
	if !opts.IncludeGenerated && generated {
		return false
	}
	if opts.TrackedOnly && untracked {
		return false
	}
	return true
}

func (opts HotspotOptions) meets(complexity, loc int) bool {
	return complexity >= opts.MinComplexity && loc >= opts.MinLoc
}

func (opts HotspotOptions) allowed(module string, generated, untracked bool, complexity, loc int) bool {
	return opts.selected(module, generated, untracked) && opts.meets(complexity, loc)
}

// Hotspot is one ranked item. TestCovered is a pointer so an explicit false is
// serialized for function hotspots.
type Hotspot struct {
	ID              string `json:"id"`
	CanonicalID     string `json:"canonical_id,omitempty"`
	Name            string `json:"name"`
	RecvType        string `json:"recv_type,omitempty"`
	Kind            string `json:"kind"`
	File            string `json:"file"`
	Line            int    `json:"line"`
	Module          string `json:"module"`
	LOC             int    `json:"loc"`
	Complexity      int    `json:"complexity"`
	TotalComplexity int    `json:"total_complexity,omitempty"`
	FanIn           int    `json:"fan_in"`
	RiskScore       int    `json:"risk_score"`
	Churn           int    `json:"churn,omitempty"`
	Commits         int    `json:"commits,omitempty"`
	Authors         int    `json:"authors,omitempty"`
	ChurnRisk       int    `json:"churn_risk,omitempty"`
	TestCovered     *bool  `json:"test_covered,omitempty"`
	Fields          int    `json:"fields,omitempty"`
	Methods         int    `json:"methods,omitempty"`
	Generated       bool   `json:"generated,omitempty"`
	Untracked       bool   `json:"untracked,omitempty"`
	// DirectEffects, TransitiveEffects, and Effects are additive deterministic
	// facts for function and method hotspots. Pure functions report ["none"].
	DirectEffects     []string `json:"direct_effects,omitempty"`
	TransitiveEffects []string `json:"transitive_effects,omitempty"`
	Effects           []string `json:"effects,omitempty"`
}

// Hotspots returns ranked items and the total number of matches before limit.
func (idx *Index) Hotspots(opts HotspotOptions) ([]Hotspot, int) {
	items, total, _ := idx.HotspotsWithWarning(opts)
	return items, total
}

// HotspotsWithWarning returns ranked items, the total number of matches before
// limit, and a single deterministic warning when git history is unavailable
// for the requested churn window. Existing item fields and default ranking are
// unchanged when churn is unavailable.
func (idx *Index) HotspotsWithWarning(opts HotspotOptions) ([]Hotspot, int, string) {
	snapshot := idx.churnSnapshot(opts.Since)
	var items []Hotspot
	switch opts.Target {
	case "func":
		items = idx.funcHotspots(opts, snapshot)
	case "file":
		items = idx.fileHotspots(opts, snapshot)
	case "type":
		items = idx.typeHotspots(opts, snapshot)
	default:
		items = idx.funcHotspots(opts, snapshot)
	}
	sortHotspots(items, opts.SortBy)
	total := len(items)
	if opts.Limit > 0 && len(items) > opts.Limit {
		items = items[:opts.Limit]
	}
	idx.attachHotspotEffects(items)
	warning := ""
	if !snapshot.available {
		warning = snapshot.warning
	}
	return items, total, warning
}

func applyHotspotChurn(item *Hotspot, snapshot churnSnapshot) {
	if !snapshot.available || item.File == "" {
		return
	}
	clean := filepath.ToSlash(filepath.Clean(filepath.FromSlash(item.File)))
	clean = strings.TrimPrefix(clean, "./")
	churn, ok := snapshot.files[clean]
	if !ok || churn.Commits <= 0 {
		return
	}
	item.Churn = churn.Churn
	item.Commits = churn.Commits
	item.Authors = churn.Authors
	item.ChurnRisk = ChurnRiskScore(item.Complexity, churn.Churn)
}

// attachHotspotEffects enriches only the returned page so effect inference never
// changes ranking and bounded limits keep transitive discovery proportionally
// small.
func (idx *Index) attachHotspotEffects(items []Hotspot) {
	for i := range items {
		if items[i].Kind != "func" && items[i].Kind != "method" {
			continue
		}
		report, ok := idx.Effects(items[i].ID, EffectDefaultDepth)
		if !ok {
			continue
		}
		items[i].DirectEffects = report.Direct.Effects
		items[i].TransitiveEffects = report.Transitive.Effects
		items[i].Effects = report.Transitive.Effects
	}
}

// riskScore weights complexity linearly and fan-in logarithmically so trivial
// high-fan-in wrappers do not crowd out genuinely complex functions.
func riskScore(complexity, fanIn int) int {
	if complexity < 1 {
		complexity = 1
	}
	return complexity * (1 + bits.Len(uint(fanIn)))
}

func (idx *Index) funcHotspots(opts HotspotOptions, snapshot churnSnapshot) []Hotspot {
	items := make([]Hotspot, 0)
	for _, sym := range idx.Symbols {
		if sym.Kind != "func" && sym.Kind != "method" {
			continue
		}
		if sym.IsTest || !opts.allowed(sym.ModuleArea, sym.Generated, sym.Untracked, sym.Cyclomatic, sym.LOC) {
			continue
		}
		covered := idx.TestCovered[sym.ID]
		if opts.UntestedOnly && covered {
			continue
		}
		fanIn := len(idx.Callers[sym.ID])
		item := Hotspot{
			ID: sym.ID, CanonicalID: sym.CanonicalID(), Name: sym.Name, RecvType: sym.RecvType, Kind: sym.Kind,
			File: sym.File, Line: sym.Line, Module: sym.ModuleArea,
			LOC: sym.LOC, Complexity: sym.Cyclomatic, FanIn: fanIn,
			RiskScore: riskScore(sym.Cyclomatic, fanIn), TestCovered: &covered,
			Generated: sym.Generated, Untracked: sym.Untracked,
		}
		applyHotspotChurn(&item, snapshot)
		items = append(items, item)
	}
	return items
}

type fileAggregate struct {
	hotspot   Hotspot
	totalComp int
	callers   map[string]bool
}

func (idx *Index) fileHotspots(opts HotspotOptions, snapshot churnSnapshot) []Hotspot {
	aggregates := map[string]*fileAggregate{}
	for _, sym := range idx.Symbols {
		// Filters that depend on file-level aggregates (min_complexity,
		// min_loc) are applied after aggregation so a large file is not
		// discarded because its individual symbols are small.
		if sym.IsTest || !opts.selected(sym.ModuleArea, sym.Generated, sym.Untracked) {
			continue
		}
		agg := aggregates[sym.File]
		if agg == nil {
			agg = &fileAggregate{
				hotspot: Hotspot{
					ID: "file:" + sym.File, CanonicalID: "file:" + sym.File,
					Name: sym.File, Kind: "file", File: sym.File, Module: sym.ModuleArea,
					Generated: sym.Generated, Untracked: sym.Untracked,
				},
				callers: map[string]bool{},
			}
			aggregates[sym.File] = agg
		}
		if sym.LOC > 0 {
			agg.hotspot.LOC += sym.LOC
		}
		agg.totalComp += sym.Cyclomatic
		if sym.Cyclomatic > agg.hotspot.Complexity {
			agg.hotspot.Complexity = sym.Cyclomatic
		}
		if sym.Line > 0 && (agg.hotspot.Line == 0 || sym.Line < agg.hotspot.Line) {
			agg.hotspot.Line = sym.Line
		}
		agg.hotspot.Generated = agg.hotspot.Generated || sym.Generated
		agg.hotspot.Untracked = agg.hotspot.Untracked || sym.Untracked
		for _, caller := range idx.Callers[sym.ID] {
			agg.callers[caller] = true
		}
	}
	items := make([]Hotspot, 0, len(aggregates))
	for path, agg := range aggregates {
		for _, metric := range idx.LargeFiles {
			if metric.Path == path {
				agg.hotspot.LOC = metric.LOC
				break
			}
		}
		agg.hotspot.FanIn = len(agg.callers)
		agg.hotspot.TotalComplexity = agg.totalComp
		agg.hotspot.RiskScore = agg.hotspot.Complexity*3 + agg.hotspot.LOC/10 + agg.hotspot.FanIn*2
		applyHotspotChurn(&agg.hotspot, snapshot)
		if !opts.meets(agg.hotspot.Complexity, agg.hotspot.LOC) {
			continue
		}
		items = append(items, agg.hotspot)
	}
	return items
}

func (idx *Index) typeHotspots(opts HotspotOptions, snapshot churnSnapshot) []Hotspot {
	methodCounts := map[string]int{}
	for _, sym := range idx.Symbols {
		if sym.Kind == "method" && sym.RecvType != "" && !sym.IsTest {
			methodCounts[sym.PkgPath+"."+sym.RecvType]++
		}
	}
	items := make([]Hotspot, 0)
	for _, sym := range idx.Symbols {
		if sym.Kind != "struct" && sym.Kind != "type" {
			continue
		}
		if sym.IsTest || !opts.selected(sym.ModuleArea, sym.Generated, sym.Untracked) {
			continue
		}
		fanIn := len(idx.Callers[sym.ID]) + len(idx.XRefs[sym.ID])
		methods := methodCounts[sym.PkgPath+"."+sym.Name]
		complexity := sym.Fields + methods
		if !opts.meets(complexity, sym.LOC) {
			continue
		}
		item := Hotspot{
			ID: sym.ID, CanonicalID: sym.CanonicalID(), Name: sym.Name, Kind: sym.Kind,
			File: sym.File, Line: sym.Line, Module: sym.ModuleArea, LOC: sym.LOC,
			Complexity: complexity, FanIn: fanIn, RiskScore: sym.Fields*2 + methods*3 + fanIn,
			Fields: sym.Fields, Methods: methods, Generated: sym.Generated, Untracked: sym.Untracked,
		}
		applyHotspotChurn(&item, snapshot)
		items = append(items, item)
	}
	return items
}

func sortHotspots(items []Hotspot, sortBy string) {
	if sortBy == "churn_risk" {
		hasChurn := false
		for _, item := range items {
			if item.ChurnRisk > 0 {
				hasChurn = true
				break
			}
		}
		if !hasChurn {
			// Without git history (or when no file has commits in the window)
			// keep the default risk ranking unchanged.
			sortBy = "risk"
		}
	}
	score := func(item Hotspot) int {
		switch sortBy {
		case "complexity":
			return item.Complexity
		case "loc":
			return item.LOC
		case "fan_in":
			return item.FanIn
		case "churn_risk":
			return item.ChurnRisk
		default:
			return item.RiskScore
		}
	}
	sort.Slice(items, func(i, j int) bool {
		if score(items[i]) != score(items[j]) {
			return score(items[i]) > score(items[j])
		}
		return items[i].ID < items[j].ID
	})
}
