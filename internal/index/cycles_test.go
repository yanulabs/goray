package index

import (
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"
)

func cycleTestModule(out ...string) *ModSummary {
	targets := make(map[string][]string, len(out))
	for _, dst := range out {
		targets[dst] = nil
	}
	return &ModSummary{OutModules: targets, InModules: map[string][]string{}}
}

func fullyConnectedModules(n int) map[string]*ModSummary {
	names := make([]string, n)
	for i := range names {
		names[i] = fmt.Sprintf("m%02d", i)
	}
	modules := make(map[string]*ModSummary, n)
	for i, name := range names {
		out := make([]string, 0, n-1)
		for j, dst := range names {
			if i != j {
				out = append(out, dst)
			}
		}
		modules[name] = cycleTestModule(out...)
	}
	return modules
}

func TestModuleCyclesPreserveSmallGraphOrderAndComponents(t *testing.T) {
	idx := &Index{Modules: map[string]*ModSummary{
		"a": cycleTestModule("b", "c"),
		"b": cycleTestModule("c", "a"),
		"c": cycleTestModule("a"),
		"d": cycleTestModule("d"),
	}}
	report := idx.ModuleCycleReport()
	want := [][]string{
		{"a", "b", "a"},
		{"a", "b", "c", "a"},
		{"a", "c", "a"},
		{"d", "d"},
	}
	if !reflect.DeepEqual(report.Cycles, want) {
		t.Fatalf("cycles = %v, want %v", report.Cycles, want)
	}
	if report.Truncated || report.TotalSCCSize != 4 {
		t.Fatalf("report metadata = %+v", report)
	}
	if len(report.Components) != 2 {
		t.Fatalf("components = %+v", report.Components)
	}
	if got := report.Components[0].Members; !reflect.DeepEqual(got, []string{"a", "b", "c"}) {
		t.Fatalf("component members = %v", got)
	}
	if len(report.Components[0].FeedbackEdges) == 0 {
		t.Fatalf("component has no feedback edges: %+v", report.Components[0])
	}
	if got := report.Components[1].FeedbackEdges; len(got) != 1 || got[0].String() != "d -> d" {
		t.Fatalf("self-loop feedback edges = %v", got)
	}
}

func TestModuleCyclesBoundsFullyConnectedCluster(t *testing.T) {
	const modules = 14
	idx := &Index{Modules: fullyConnectedModules(modules)}
	start := time.Now()
	report := idx.ModuleCycleReport()
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("14-module cluster took %s", elapsed)
	}
	if !report.Truncated {
		t.Fatal("fully connected cluster was not truncated")
	}
	if len(report.Cycles) == 0 || len(report.Cycles) > MaxModuleCycles {
		t.Fatalf("cycle count = %d, want 1..%d", len(report.Cycles), MaxModuleCycles)
	}
	if report.TotalSCCSize != modules {
		t.Fatalf("total_scc_size = %d, want %d", report.TotalSCCSize, modules)
	}
	if len(report.Components) != 1 || len(report.Components[0].Members) != modules {
		t.Fatalf("components = %+v", report.Components)
	}
	wantFeedback := modules * (modules - 1) / 2
	if got := len(report.Components[0].FeedbackEdges); got != wantFeedback {
		t.Fatalf("feedback edges = %d, want %d", got, wantFeedback)
	}
	for _, cycle := range report.Cycles {
		if len(cycle) < 3 || len(cycle) > modules+1 {
			t.Fatalf("unbounded cycle %v", cycle)
		}
	}

	// A second identical snapshot must produce byte-identical output.
	other := (&Index{Modules: fullyConnectedModules(modules)}).ModuleCycleReport()
	if !reflect.DeepEqual(report, other) {
		t.Fatal("cycle report is not deterministic")
	}
}

func TestModuleCycleFeedbackEdgesBreakEveryCycle(t *testing.T) {
	modules := fullyConnectedModules(7)
	idx := &Index{Modules: modules}
	report := idx.ModuleCycleReport()
	if len(report.Components) != 1 {
		t.Fatalf("components = %+v", report.Components)
	}
	removed := make(map[string]bool, len(report.Components[0].FeedbackEdges))
	for _, edge := range report.Components[0].FeedbackEdges {
		removed[edge.String()] = true
	}
	adj := map[string][]string{}
	nodes := make([]string, 0, len(modules))
	for name, mod := range modules {
		nodes = append(nodes, name)
		for dst := range mod.OutModules {
			if !removed[name+" -> "+dst] {
				adj[name] = append(adj[name], dst)
			}
		}
	}
	for _, component := range stronglyConnectedComponents(nodes, adj) {
		if nontrivialComponent(component, adj) {
			t.Fatalf("feedback edges left a cycle among %v", component)
		}
	}
}

func TestModuleCycleReportIsMemoizedAndTrackedViewIsIndependent(t *testing.T) {
	idx := &Index{
		Modules: map[string]*ModSummary{
			"a": cycleTestModule("b"),
			"b": cycleTestModule("a"),
		},
		UntrackedFiles: map[string]bool{"scratch.go": true},
	}
	first := idx.moduleCycleReport()
	second := idx.moduleCycleReport()
	if first != second {
		t.Fatal("cycle report was recomputed")
	}
	if got := strings.Join(first.Cycles[0], " -> "); got != "a -> b -> a" {
		t.Fatalf("cycle = %q", got)
	}

	view := idx.TrackedView()
	if view == idx {
		t.Fatal("TrackedView returned the source snapshot")
	}
	if cycles := view.ModuleCycleReport().Cycles; len(cycles) != 0 {
		t.Fatalf("tracked view inherited stale cycles: %v", cycles)
	}
	if got := idx.ModuleCycleReport().Cycles; len(got) != 1 {
		t.Fatalf("source snapshot cycles changed: %v", got)
	}
}

func TestCycleCollectorStopsAtLimitAndDeadline(t *testing.T) {
	limited := &cycleCollector{limit: 2}
	if !limited.add([]string{"a", "a"}) || !limited.add([]string{"b", "b"}) {
		t.Fatal("collector stopped before the limit")
	}
	if limited.add([]string{"c", "c"}) {
		t.Fatal("collector accepted a cycle past the limit")
	}
	if !limited.stopped || !limited.truncated || len(limited.cycles) != 2 {
		t.Fatalf("limited collector = %+v", limited)
	}

	expired := &cycleCollector{limit: 10, deadline: time.Now().Add(-time.Second)}
	if expired.add([]string{"a", "a"}) {
		t.Fatal("expired collector accepted a cycle")
	}
	if !expired.stopped || !expired.truncated {
		t.Fatalf("expired collector = %+v", expired)
	}

	budgeted := &cycleCollector{limit: 10, deadline: time.Now().Add(-time.Second), visits: 1023}
	if budgeted.tick() {
		t.Fatal("tick accepted an expired collector")
	}
	if !budgeted.truncated || !budgeted.stopped {
		t.Fatalf("budgeted collector = %+v", budgeted)
	}
}
