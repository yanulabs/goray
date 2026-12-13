package index

import (
	"context"
	"testing"
)

func buildSearchFixture(t *testing.T) *Index {
	t.Helper()
	root := t.TempDir()
	writeTagModule(t, root, "example.com/search", map[string]string{
		"alpha/alpha.go": `package alpha

type Widget struct{}

func (w *Widget) Render() string { return "" }

func RenderWidget() string { return "" }

func renderHelper() string { return "" }

var DefaultWidget = "x"

const MaxWidgets = 3
`,
		"beta/beta.go": `package beta

func Render() string { return "" }
`,
		"alpha/alpha_test.go": `package alpha

import "testing"

func TestRenderWidget(t *testing.T) {}
`,
	})
	idx, err := BuildWithOptionsContext(context.Background(), root, BuildOptions{})
	if err != nil {
		t.Fatal(err)
	}
	return idx
}

func searchNames(syms []*Symbol) []string {
	names := make([]string, 0, len(syms))
	for _, sym := range syms {
		names = append(names, sym.PkgPath+"."+sym.Name+"("+sym.Kind+")")
	}
	return names
}

func containsName(syms []*Symbol, pkgPath, name string) bool {
	for _, sym := range syms {
		if sym.PkgPath == pkgPath && sym.Name == name {
			return true
		}
	}
	return false
}

func TestSearchSymbolsExactNameRanksFirst(t *testing.T) {
	idx := buildSearchFixture(t)
	got := idx.SearchSymbols(SymbolSearchOptions{Query: "Render"})
	if len(got) == 0 {
		t.Fatal("no results")
	}
	// Exact-name tier beats substring/shorthand tiers: beta.Render (exact
	// name) and alpha method Render (exact name) precede RenderWidget.
	first := got[0]
	if first.Name != "Render" || (first.Kind != "func" && first.Kind != "method") {
		t.Fatalf("first result = %+v, want exact-name Render; all=%v", first, searchNames(got))
	}
	if !containsName(got, "example.com/search/alpha", "RenderWidget") {
		t.Fatalf("substring tier missing RenderWidget: %v", searchNames(got))
	}
}

func TestSearchSymbolsFuzzyTypo(t *testing.T) {
	idx := buildSearchFixture(t)
	got := idx.SearchSymbols(SymbolSearchOptions{Query: "RendrWidget"})
	if !containsName(got, "example.com/search/alpha", "RenderWidget") {
		t.Fatalf("fuzzy typo did not find RenderWidget: %v", searchNames(got))
	}
}

func TestSearchSymbolsFilters(t *testing.T) {
	idx := buildSearchFixture(t)

	byKind := idx.SearchSymbols(SymbolSearchOptions{Query: "Widget", Kind: "struct"})
	if len(byKind) != 1 || byKind[0].Name != "Widget" || byKind[0].Kind != "struct" {
		t.Fatalf("kind filter = %v, want only struct Widget", searchNames(byKind))
	}

	exported := idx.SearchSymbols(SymbolSearchOptions{Query: "render", ExportedOnly: true})
	for _, sym := range exported {
		if !sym.Exported {
			t.Fatalf("exported_only leaked unexported %v", sym.Name)
		}
	}
	if containsName(exported, "example.com/search/alpha", "renderHelper") {
		t.Fatalf("exported_only included renderHelper: %v", searchNames(exported))
	}

	withoutTests := idx.SearchSymbols(SymbolSearchOptions{Query: "TestRenderWidget"})
	if containsName(withoutTests, "example.com/search/alpha", "TestRenderWidget") {
		t.Fatalf("test symbols included by default: %v", searchNames(withoutTests))
	}
	withTests := idx.SearchSymbols(SymbolSearchOptions{Query: "TestRenderWidget", IncludeTests: true})
	if !containsName(withTests, "example.com/search/alpha", "TestRenderWidget") {
		t.Fatalf("include_tests missed TestRenderWidget: %v", searchNames(withTests))
	}

	byModule := idx.SearchSymbols(SymbolSearchOptions{Query: "Render", Module: "alpha"})
	for _, sym := range byModule {
		if sym.PkgPath != "example.com/search/alpha" {
			t.Fatalf("module filter leaked %s", sym.PkgPath)
		}
	}
	if len(byModule) == 0 {
		t.Fatal("module filter returned nothing")
	}

	byPackage := idx.SearchSymbols(SymbolSearchOptions{Query: "Render", Package: "alpha"})
	for _, sym := range byPackage {
		if sym.PkgPath != "example.com/search/alpha" {
			t.Fatalf("package filter leaked %s", sym.PkgPath)
		}
	}
	if len(byPackage) == 0 {
		t.Fatal("package filter returned nothing")
	}
}

func TestSearchSymbolsDeterministicAndEmptyQuery(t *testing.T) {
	idx := buildSearchFixture(t)
	if got := idx.SearchSymbols(SymbolSearchOptions{Query: "  "}); len(got) != 0 {
		t.Fatalf("empty query = %v, want none", searchNames(got))
	}
	first := idx.SearchSymbols(SymbolSearchOptions{Query: "render"})
	second := idx.SearchSymbols(SymbolSearchOptions{Query: "render"})
	if len(first) != len(second) {
		t.Fatalf("nondeterministic counts: %v vs %v", searchNames(first), searchNames(second))
	}
	for i := range first {
		if first[i].ID != second[i].ID {
			t.Fatalf("nondeterministic order at %d: %v vs %v", i, searchNames(first), searchNames(second))
		}
	}
}
