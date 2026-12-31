package index

import (
	"context"
	"reflect"
	"testing"
)

func buildSymbolCycleFixture(t *testing.T) *Index {
	t.Helper()
	dir := writeGoModule(t, map[string]string{
		"go.mod": "module example.com/coop\n\ngo 1.23\n",
		"coop/coop.go": `package coop

type A struct{ B *B }

type B struct{ A *A }

type Solo struct{ N int }

func Fa() { Fb() }

func Fb() { Fa() }

func Chain() { Fa() }

func SelfRec(n int) int {
	if n > 0 {
		return SelfRec(n - 1)
	}
	return 0
}
`,
		"other/other.go": `package other

func Unrelated() {}
`,
	})
	idx, err := BuildWithOptionsContext(context.Background(), dir, BuildOptions{})
	if err != nil {
		t.Fatal(err)
	}
	return idx
}

func componentNameSets(idx *Index, components []SymbolCycleComponent) []map[string]bool {
	out := make([]map[string]bool, 0, len(components))
	for _, comp := range components {
		names := make(map[string]bool, len(comp.Symbols))
		for _, id := range comp.Symbols {
			names[idx.Symbols[id].Name] = true
		}
		out = append(out, names)
	}
	return out
}

func hasComponent(sets []map[string]bool, members ...string) bool {
	for _, set := range sets {
		ok := true
		for _, member := range members {
			if !set[member] {
				ok = false
				break
			}
		}
		if ok {
			return true
		}
	}
	return false
}

func TestSymbolCyclesMutualTypesAndFuncs(t *testing.T) {
	idx := buildSymbolCycleFixture(t)
	components := idx.SymbolCycles(SymbolCycleOptions{})
	sets := componentNameSets(idx, components)
	if !hasComponent(sets, "A", "B") {
		t.Fatalf("no {A,B} component: %+v", components)
	}
	if !hasComponent(sets, "Fa", "Fb") {
		t.Fatalf("no {Fa,Fb} component: %+v", components)
	}
	for _, comp := range components {
		names := componentNameSets(idx, []SymbolCycleComponent{comp})[0]
		if names["Chain"] || names["Solo"] || names["SelfRec"] || names["Unrelated"] {
			t.Fatalf("unexpected member in component %v", names)
		}
		if comp.Package != "coop" {
			t.Fatalf("component package = %q, want coop", comp.Package)
		}
	}

	withSelf := componentNameSets(idx, idx.SymbolCycles(SymbolCycleOptions{MinSize: 1}))
	if !hasComponent(withSelf, "SelfRec") {
		t.Fatalf("MinSize=1 should include self-recursive SelfRec: %v", withSelf)
	}
}

func TestSymbolCyclesFiltersAndDeterminism(t *testing.T) {
	idx := buildSymbolCycleFixture(t)
	if got := idx.SymbolCycles(SymbolCycleOptions{PkgPrefix: "other"}); len(got) != 0 {
		t.Fatalf("PkgPrefix=other components = %+v, want none", got)
	}
	first := idx.SymbolCycles(SymbolCycleOptions{})
	second := idx.SymbolCycles(SymbolCycleOptions{})
	if len(first) != len(second) {
		t.Fatalf("nondeterministic component counts: %d vs %d", len(first), len(second))
	}
	for i := range first {
		if len(first[i].Symbols) != len(second[i].Symbols) {
			t.Fatalf("nondeterministic at %d", i)
		}
		for j := range first[i].Symbols {
			if first[i].Symbols[j] != second[i].Symbols[j] {
				t.Fatalf("nondeterministic order at %d/%d", i, j)
			}
		}
	}
}

func TestSymbolCycleReportMatchesIndividualQueries(t *testing.T) {
	idx := buildSymbolCycleFixture(t)
	opts := SymbolCycleOptions{MinSize: 1}
	report := idx.SymbolCycleReport(opts)
	if !reflect.DeepEqual(report.Components, idx.SymbolCycles(opts)) {
		t.Fatalf("report components = %+v, want %+v", report.Components, idx.SymbolCycles(opts))
	}
	if !reflect.DeepEqual(report.Cohesion, idx.PackageCohesion(opts)) {
		t.Fatalf("report cohesion = %+v, want %+v", report.Cohesion, idx.PackageCohesion(opts))
	}
	if again := idx.SymbolCycleReport(opts); !reflect.DeepEqual(again, report) {
		t.Fatal("symbol cycle report is not deterministic")
	}
}

func TestPackageCohesion(t *testing.T) {
	idx := buildSymbolCycleFixture(t)
	cohesion := idx.PackageCohesion(SymbolCycleOptions{})
	var coop *PackageCohesion
	for i := range cohesion {
		if cohesion[i].Package == "coop" {
			coop = &cohesion[i]
		}
	}
	if coop == nil {
		t.Fatalf("no cohesion row for coop: %+v", cohesion)
	}
	if coop.Files < 1 || coop.SymbolEdges == 0 {
		t.Fatalf("coop cohesion = %+v, want files>=1 and symbol_edges>0", *coop)
	}
}
