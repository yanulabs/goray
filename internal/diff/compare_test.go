package diff

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/yanulabs/goray/internal/index"
)

func TestCompareAPIUsesCanonicalIDsAndStableOrdering(t *testing.T) {
	symbol := func(name, signature string) *index.Symbol {
		return &index.Symbol{
			ID: "example.com/m." + name, Name: name, Kind: "func", PkgPath: "example.com/m",
			Exported: true, Signature: signature, File: "api.go", Line: 1,
		}
	}
	base := &index.Index{Symbols: map[string]*index.Symbol{
		"example.com/m.Removed":  symbol("Removed", "func Removed()"),
		"example.com/m.Stable":   symbol("Stable", "func Stable()"),
		"example.com/m.Changed":  symbol("Changed", "func Changed(int)"),
		"example.com/m.Private":  {ID: "example.com/m.Private", Name: "Private", Kind: "func", PkgPath: "example.com/m"},
		"example.com/m.TestOnly": {ID: "example.com/m.TestOnly", Name: "TestOnly", Kind: "func", PkgPath: "example.com/m", Exported: true, IsTest: true},
	}}
	head := &index.Index{Symbols: map[string]*index.Symbol{
		"example.com/m.Added":    symbol("Added", "func Added()"),
		"example.com/m.Stable":   symbol("Stable", "func Stable()"),
		"example.com/m.Changed":  symbol("Changed", "func Changed(string)"),
		"example.com/m.Private":  {ID: "example.com/m.Private", Name: "Private", Kind: "func", PkgPath: "example.com/m"},
		"example.com/m.TestOnly": {ID: "example.com/m.TestOnly", Name: "TestOnly", Kind: "func", PkgPath: "example.com/m", Exported: true, IsTest: true},
	}}

	want := API{
		Removed:  []APIChange{{ID: "sym:example.com/m.Removed", Name: "Removed", Kind: "func", File: "api.go", Line: 1, Before: "func Removed()"}},
		Modified: []APIChange{{ID: "sym:example.com/m.Changed", Name: "Changed", Kind: "func", File: "api.go", Line: 1, Before: "func Changed(int)", After: "func Changed(string)"}},
		Added:    []APIChange{{ID: "sym:example.com/m.Added", Name: "Added", Kind: "func", File: "api.go", Line: 1, Before: "func Added()"}},
	}
	for range 20 {
		if got := compareAPI(base, head); !reflect.DeepEqual(got, want) {
			t.Fatalf("compareAPI = %+v, want %+v", got, want)
		}
	}
}

func TestCompareHotspotsFiltersCoverageAndComputesDeltas(t *testing.T) {
	symbol := func(id string, complexity, loc int) *index.Symbol {
		return &index.Symbol{ID: id, Name: id, Kind: "func", Cyclomatic: complexity, LOC: loc}
	}
	base := &index.Index{Symbols: map[string]*index.Symbol{
		"changed": symbol("changed", 10, 10),
		"same":    symbol("same", 10, 10),
	}}
	head := &index.Index{
		Symbols: map[string]*index.Symbol{
			"new-high": symbol("new-high", 20, 5),
			"new-low":  symbol("new-low", 10, 5),
			"covered":  symbol("covered", 30, 5),
			"changed":  symbol("changed", 12, 15),
			"same":     symbol("same", 10, 10),
			"simple":   symbol("simple", 9, 100),
			"test":     {ID: "test", Name: "test", Kind: "func", Cyclomatic: 30, LOC: 5, IsTest: true},
		},
		TestCovered: map[string]bool{"covered": true},
	}

	got := compareHotspots(base, head)
	if len(got.New) != 2 || got.New[0].ID != "new-high" || got.New[1].ID != "new-low" {
		t.Fatalf("new hotspots = %+v", got.New)
	}
	wantDelta := []Hotspot{{
		ID: "changed", Name: "changed", AfterCC: 12, AfterLOC: 15,
		BeforeCC: 10, BeforeLOC: 10, DeltaCC: 2, DeltaLOC: 5,
	}}
	if !reflect.DeepEqual(got.TopDelta, wantDelta) {
		t.Fatalf("hotspot deltas = %+v, want %+v", got.TopDelta, wantDelta)
	}
}

func TestCompareHotspotsUsesExecutedCoverageForGate(t *testing.T) {
	symbol := func(id string, complexity, loc int) *index.Symbol {
		return &index.Symbol{ID: id, Name: id, Kind: "func", Cyclomatic: complexity, LOC: loc}
	}
	base := &index.Index{
		Symbols: map[string]*index.Symbol{
			"static-but-zero": symbol("static-but-zero", 10, 10),
		},
		TestCovered: map[string]bool{"static-but-zero": true},
	}
	head := &index.Index{
		Symbols: map[string]*index.Symbol{
			"static-but-zero": symbol("static-but-zero", 10, 10),
			"executed":        symbol("executed", 15, 10),
			"new-zero":        symbol("new-zero", 12, 10),
		},
		TestCovered: map[string]bool{
			"static-but-zero": true,
			"executed":        true,
		},
		Coverage: &index.CoverageData{Functions: map[string]index.SymbolCoverage{
			"static-but-zero": {CoveragePct: 0, Executed: false},
			"executed":        {CoveragePct: 100, Executed: true},
			"new-zero":        {CoveragePct: 0, Executed: false},
		}},
	}
	got := compareHotspots(base, head)
	if len(got.New) != 1 || got.New[0].ID != "new-zero" {
		t.Fatalf("new hotspots = %+v, want new-zero", got.New)
	}
	if got.New[0].Executed == nil || *got.New[0].Executed || got.New[0].CoveragePct == nil || *got.New[0].CoveragePct != 0 {
		t.Fatalf("new hotspot coverage fields = %+v", got.New[0])
	}
	if len(got.TopDelta) != 1 || got.TopDelta[0].ID != "static-but-zero" || !got.TopDelta[0].CoverageLost {
		t.Fatalf("top deltas = %+v, want coverage loss for static-but-zero", got.TopDelta)
	}
	if got.TopDelta[0].Executed == nil || *got.TopDelta[0].Executed {
		t.Fatalf("top delta executed = %+v", got.TopDelta[0])
	}
	report := Report{Hotspots: got}
	if !GateTriggered(report, GateUntestedHotspots) {
		t.Fatal("executed coverage regression did not trigger untested_hotspots")
	}
	if got := untestedHotspotCount(head); got != 2 {
		t.Fatalf("untestedHotspotCount = %d, want 2", got)
	}

	// When every head complex function executed, the gate stays clean even if
	// the static TestCovered map would have said otherwise.
	coveredHead := &index.Index{
		Symbols: map[string]*index.Symbol{
			"only": symbol("only", 20, 20),
		},
		Coverage: &index.CoverageData{Functions: map[string]index.SymbolCoverage{
			"only": {CoveragePct: 50, Executed: true},
		}},
	}
	clean := compareHotspots(base, coveredHead)
	if len(clean.New) != 0 || len(clean.TopDelta) != 0 {
		t.Fatalf("executed function should satisfy the gate: %+v", clean)
	}
	if got := untestedHotspotCount(coveredHead); got != 0 {
		t.Fatalf("untestedHotspotCount(coveredHead) = %d, want 0", got)
	}
}

func TestCompareHotspotsCapsDeltasAfterSorting(t *testing.T) {
	base := &index.Index{Symbols: map[string]*index.Symbol{}}
	head := &index.Index{Symbols: map[string]*index.Symbol{}, TestCovered: map[string]bool{}}
	for i := range 12 {
		id := fmt.Sprintf("fn-%02d", i)
		base.Symbols[id] = &index.Symbol{ID: id, Name: id, Kind: "func", Cyclomatic: 10, LOC: 10}
		head.Symbols[id] = &index.Symbol{ID: id, Name: id, Kind: "func", Cyclomatic: 10, LOC: 11 + i}
	}
	got := compareHotspots(base, head)
	if len(got.TopDelta) != maxDiffHotspotDeltas {
		t.Fatalf("delta count = %d, want %d", len(got.TopDelta), maxDiffHotspotDeltas)
	}
	for i := 1; i < len(got.TopDelta); i++ {
		if got.TopDelta[i-1].DeltaLOC < got.TopDelta[i].DeltaLOC {
			t.Fatalf("deltas not sorted descending: %+v", got.TopDelta)
		}
	}
	if got.TopDelta[0].ID != "fn-11" || got.TopDelta[9].ID != "fn-02" {
		t.Fatalf("unexpected retained deltas: %+v", got.TopDelta)
	}
}

func TestCompareCyclesReportsNewAndResolved(t *testing.T) {
	base := &index.Index{Modules: map[string]*index.ModSummary{
		"a": {Name: "a", OutModules: map[string][]string{"b": nil}},
		"b": {Name: "b", OutModules: map[string][]string{"a": nil}},
	}}
	head := &index.Index{Modules: map[string]*index.ModSummary{
		"c": {Name: "c", OutModules: map[string][]string{"d": nil}},
		"d": {Name: "d", OutModules: map[string][]string{"c": nil}},
	}}
	want := Cycles{
		New:          []string{"c -> d -> c"},
		Resolved:     []string{"a -> b -> a"},
		NewSCCEdges:  []string{"c -> d", "d -> c"},
		Components:   []index.ModuleCycleComponent{{Members: []string{"c", "d"}, FeedbackEdges: []index.ModuleCycleEdge{{From: "d", To: "c"}}}},
		TotalSCCSize: 2,
	}
	if got := compareCycles(base, head); !reflect.DeepEqual(got, want) {
		t.Fatalf("compareCycles = %+v, want %+v", got, want)
	}
}

func fullyConnectedDiffModules(n int) map[string]*index.ModSummary {
	modules := make(map[string]*index.ModSummary, n)
	names := make([]string, n)
	for i := range names {
		names[i] = fmt.Sprintf("m%02d", i)
	}
	for i, name := range names {
		out := make(map[string][]string, n-1)
		for j, dst := range names {
			if i != j {
				out[dst] = nil
			}
		}
		modules[name] = &index.ModSummary{Name: name, OutModules: out}
	}
	return modules
}

func TestCompareCyclesBoundsTruncatedClusterAndStaysDeterministic(t *testing.T) {
	base := &index.Index{Modules: map[string]*index.ModSummary{}}
	head := &index.Index{Modules: fullyConnectedDiffModules(14)}
	first := compareCycles(base, head)
	if !first.Truncated || first.TotalSCCSize != 14 {
		t.Fatalf("truncation metadata = %+v", first)
	}
	if len(first.New) == 0 || len(first.New) > index.MaxModuleCycles {
		t.Fatalf("new cycles = %d", len(first.New))
	}
	if wantEdges := 14 * 13; len(first.NewSCCEdges) != wantEdges {
		t.Fatalf("new SCC edge count = %d, want %d", len(first.NewSCCEdges), wantEdges)
	}
	if len(first.Components) != 1 || len(first.Components[0].Members) != 14 {
		t.Fatalf("components = %+v", first.Components)
	}
	if !GateTriggered(Report{Cycles: first}, GateCycles) {
		t.Fatal("new SCC edges did not trigger the cycles gate")
	}
	for i := 0; i < 5; i++ {
		again := compareCycles(base, &index.Index{Modules: fullyConnectedDiffModules(14)})
		if !reflect.DeepEqual(first, again) {
			t.Fatalf("cycle diff changed between runs:\nfirst: %+v\nagain: %+v", first, again)
		}
	}
}

func TestCompareCyclesTruncatedBaseDoesNotReportPhantomNewCycles(t *testing.T) {
	base := &index.Index{Modules: fullyConnectedDiffModules(14)}
	head := &index.Index{Modules: fullyConnectedDiffModules(14)}
	report := compareCycles(base, head)
	if !report.Truncated {
		t.Fatal("expected truncated comparison")
	}
	if len(report.New) != 0 || len(report.NewSCCEdges) != 0 || len(report.Resolved) != 0 {
		t.Fatalf("identical graphs produced a cycle delta: %+v", report)
	}
	if GateTriggered(Report{Cycles: report}, GateCycles) {
		t.Fatal("identical truncated graphs triggered the cycles gate")
	}
}

func TestGateTriggered(t *testing.T) {
	cases := []struct {
		name   string
		report Report
		gate   string
		want   bool
	}{
		{name: "new cycle", gate: GateCycles, report: Report{Cycles: Cycles{New: []string{"a -> a"}}}, want: true},
		{name: "new SCC edge", gate: GateCycles, report: Report{Cycles: Cycles{NewSCCEdges: []string{"a -> b"}}}, want: true},
		{name: "resolved cycle", gate: GateCycles, report: Report{Cycles: Cycles{Resolved: []string{"a -> a"}}}},
		{name: "new dead code", gate: GateDeadCode, report: Report{Dead: DeadCode{New: []DeadItem{{ID: "dead"}}}}, want: true},
		{name: "removed API", gate: GateBreakingAPI, report: Report{API: API{Removed: []APIChange{{ID: "old"}}}}, want: true},
		{name: "modified API", gate: GateBreakingAPI, report: Report{API: API{Modified: []APIChange{{ID: "changed"}}}}, want: true},
		{name: "added API", gate: GateBreakingAPI, report: Report{API: API{Added: []APIChange{{ID: "new"}}}}},
		{name: "new undocumented API", gate: GateUndocumentedAPI, report: Report{UndocumentedAPI: []APIChange{{ID: "new"}}}, want: true},
		{name: "pre-existing undocumented API", gate: GateUndocumentedAPI, report: Report{API: API{Added: []APIChange{{ID: "new"}}}}},
		{name: "hotspot delta", gate: GateUntestedHotspots, report: Report{Hotspots: Hotspots{TopDelta: []Hotspot{{ID: "changed"}}}}, want: true},
		{name: "unknown gate", gate: "unknown"},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			if got := GateTriggered(test.report, test.gate); got != test.want {
				t.Fatalf("GateTriggered(%q) = %v, want %v", test.gate, got, test.want)
			}
		})
	}
}

func TestFailedGatesPreservesOrder(t *testing.T) {
	report := Report{
		Cycles: Cycles{New: []string{"a -> a"}},
		API:    API{Removed: []APIChange{{ID: "old"}}},
	}
	got := FailedGates(report, []string{GateBreakingAPI, GateDeadCode, GateCycles})
	want := []string{GateBreakingAPI, GateCycles}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("FailedGates = %v, want %v", got, want)
	}
	if got := FailedGates(report, nil); got != nil {
		t.Fatalf("empty gates = %v", got)
	}
}

func TestNormalizeGatesAcceptsStringsAndArrays(t *testing.T) {
	cases := []struct {
		name    string
		values  []string
		want    []string
		wantErr string
	}{
		{name: "comma string", values: []string{"cycles, breaking_api"}, want: []string{GateCycles, GateBreakingAPI}},
		{name: "space string", values: []string{"dead_code untested_hotspots"}, want: []string{GateDeadCode, GateUntestedHotspots}},
		{name: "undocumented api", values: []string{"undocumented_api"}, want: []string{GateUndocumentedAPI}},
		{name: "array with duplicates", values: []string{"cycles", "cycles", "dead_code"}, want: []string{GateCycles, GateDeadCode}},
		{name: "empty", values: nil},
		{name: "unknown", values: []string{"cycles,nope"}, wantErr: "unknown fail_on gate"},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			got, err := NormalizeGates(test.values)
			if test.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), test.wantErr) {
					t.Fatalf("error = %v, want %q", err, test.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, test.want) {
				t.Fatalf("gates = %v, want %v", got, test.want)
			}
		})
	}
}

func TestReportJSONFieldNamesStayStable(t *testing.T) {
	data, err := json.Marshal(Report{
		BaseRef: "HEAD",
		Summary: Counters{Packages: 2},
		Cycles:  Cycles{New: []string{"a -> b -> a"}, NewSCCEdges: []string{"a -> b"}, TotalSCCSize: 2},
		API:     API{Modified: []APIChange{{ID: "sym:x", Name: "X"}}},
		Hotspots: Hotspots{
			TopDelta: []Hotspot{{ID: "sym:y", DeltaCC: 1}},
		},
		Dead:            DeadCode{New: []DeadItem{{ID: "sym:z"}}},
		UndocumentedAPI: []APIChange{{ID: "sym:u", Name: "U"}},
		Failed:          []string{GateCycles},
	})
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)
	for _, want := range []string{
		`"base_ref"`, `"base_commit"`, `"head_ref"`, `"head"`, `"summary"`,
		`"breaking_api"`, `"hotspots"`, `"top_delta"`, `"after_complexity"`,
		`"dead_code"`, `"failed_gates"`, `"packages_base"`, `"untested_hotspots"`,
		`"new_scc_edges"`, `"truncated"`, `"total_scc_size"`, `"undocumented_api"`, `"layering"`,
	} {
		if !strings.Contains(text, want) {
			t.Errorf("report JSON missing %s: %s", want, text)
		}
	}
}
