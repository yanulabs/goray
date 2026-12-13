package index

import "testing"

func TestSymbolDocumentedTrimsWhitespace(t *testing.T) {
	cases := []struct {
		doc  string
		want bool
	}{
		{doc: "", want: false},
		{doc: " \n\t", want: false},
		{doc: "Widget is documented.", want: true},
	}
	for _, test := range cases {
		sym := &Symbol{Doc: test.doc}
		if got := sym.Documented(); got != test.want {
			t.Fatalf("Documented(%q) = %v, want %v", test.doc, got, test.want)
		}
	}
	var nilSymbol *Symbol
	if nilSymbol.Documented() {
		t.Fatal("nil symbol reported documentation")
	}
}

func TestDocCoverageMethodsExcludeTestsAndGenerated(t *testing.T) {
	idx := &Index{
		Packages: map[string]*PkgInfo{
			"example.com/m/a": {PkgPath: "example.com/m/a", ModuleArea: "a"},
			"example.com/m/b": {PkgPath: "example.com/m/b", ModuleArea: "b"},
		},
		Modules: map[string]*ModSummary{
			"a": {Name: "a"},
			"b": {Name: "b"},
		},
		Symbols: map[string]*Symbol{
			"a.Documented":   {ID: "a.Documented", PkgPath: "example.com/m/a", ModuleArea: "a", Exported: true, Doc: "Documented."},
			"a.Undocumented": {ID: "a.Undocumented", PkgPath: "example.com/m/a", ModuleArea: "a", Exported: true},
			"a.Generated":    {ID: "a.Generated", PkgPath: "example.com/m/a", ModuleArea: "a", Exported: true, Doc: "Generated.", Generated: true},
			"a.Test":         {ID: "a.Test", PkgPath: "example.com/m/a", ModuleArea: "a", Exported: true, Doc: "Test.", IsTest: true},
			"a.Private":      {ID: "a.Private", PkgPath: "example.com/m/a", ModuleArea: "a"},
			"b.Documented":   {ID: "b.Documented", PkgPath: "example.com/m/b", ModuleArea: "b", Exported: true, Doc: "Documented."},
		},
	}
	wantA := DocCoverage{Exported: 2, Documented: 1, Undocumented: 1, CoveragePercent: 50}
	if got := idx.PackageDocCoverage("example.com/m/a", false); got != wantA {
		t.Fatalf("package coverage = %+v, want %+v", got, wantA)
	}
	if got := idx.ModuleDocCoverage("a", false); got != wantA {
		t.Fatalf("module coverage = %+v, want %+v", got, wantA)
	}
	wantAll := DocCoverage{Exported: 3, Documented: 2, Undocumented: 1, CoveragePercent: 66.7}
	if got := idx.TotalDocCoverage(false); got != wantAll {
		t.Fatalf("total coverage = %+v, want %+v", got, wantAll)
	}
	wantGenerated := DocCoverage{Exported: 3, Documented: 2, Undocumented: 1, CoveragePercent: 66.7}
	if got := idx.PackageDocCoverage("example.com/m/a", true); got != wantGenerated {
		t.Fatalf("generated coverage = %+v, want %+v", got, wantGenerated)
	}
	if got := idx.PackageDocCoverage("example.com/m/missing", false); got != (DocCoverage{}) {
		t.Fatalf("missing package coverage = %+v", got)
	}

	idx.computeDocCoverage()
	if idx.Packages["example.com/m/a"].DocCoverage != wantA {
		t.Fatalf("persisted package coverage = %+v, want %+v", idx.Packages["example.com/m/a"].DocCoverage, wantA)
	}
	if idx.Modules["a"].DocCoverage != wantA {
		t.Fatalf("persisted module coverage = %+v, want %+v", idx.Modules["a"].DocCoverage, wantA)
	}
	if idx.Modules["b"].DocCoverage != (DocCoverage{Exported: 1, Documented: 1, CoveragePercent: 100}) {
		t.Fatalf("module b coverage = %+v", idx.Modules["b"].DocCoverage)
	}
}

func TestTrackedViewRecomputesDocCoverage(t *testing.T) {
	idx := &Index{
		Packages: map[string]*PkgInfo{
			"example.com/m/a": {PkgPath: "example.com/m/a", ModuleArea: "a", Files: 2, UntrackedFiles: 1},
		},
		Modules: map[string]*ModSummary{"a": {Name: "a", Files: 2, UntrackedFiles: 1}},
		Symbols: map[string]*Symbol{
			"a.Tracked": {ID: "a.Tracked", PkgPath: "example.com/m/a", ModuleArea: "a", Exported: true, Doc: "Tracked."},
			"a.Scratch": {ID: "a.Scratch", PkgPath: "example.com/m/a", ModuleArea: "a", Exported: true, Untracked: true},
		},
		UntrackedFiles: map[string]bool{"a/scratch.go": true},
	}
	idx.computeDocCoverage()
	if got := idx.Packages["example.com/m/a"].DocCoverage; got.Exported != 2 || got.Documented != 1 {
		t.Fatalf("source coverage = %+v", got)
	}
	view := idx.TrackedView()
	want := DocCoverage{Exported: 1, Documented: 1, CoveragePercent: 100}
	if got := view.Packages["example.com/m/a"].DocCoverage; got != want {
		t.Fatalf("tracked package coverage = %+v, want %+v", got, want)
	}
	if got := view.Modules["a"].DocCoverage; got != want {
		t.Fatalf("tracked module coverage = %+v, want %+v", got, want)
	}
	if got := idx.Packages["example.com/m/a"].DocCoverage; got.Exported != 2 {
		t.Fatalf("source coverage mutated = %+v", got)
	}
}
