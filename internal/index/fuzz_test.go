package index

import (
	"strings"
	"testing"
)

func fuzzLookupIndex() *Index {
	idx := &Index{
		Symbols:          make(map[string]*Symbol),
		CanonicalSymbols: make(map[string]*Symbol),
		SymbolsByName:    make(map[string][]*Symbol),
		XRefs:            make(map[string][]XRef),
	}
	add := func(id, name, kind, recv string) {
		sym := &Symbol{
			ID: id, Name: name, Kind: kind, RecvType: recv,
			PkgPath: "example.com/fuzz/pkg", PkgRel: "pkg", ModuleArea: "pkg",
		}
		idx.Symbols[id] = sym
		key := strings.ToLower(name)
		idx.SymbolsByName[key] = append(idx.SymbolsByName[key], sym)
		if canonical := sym.CanonicalID(); canonical != "" {
			idx.CanonicalSymbols[canonical] = sym
		}
	}
	add("example.com/fuzz/pkg.Symbol1", "Symbol1", "func", "")
	add("example.com/fuzz/pkg.Widget", "Widget", "struct", "")
	add("example.com/fuzz/pkg.(*Widget).Render", "Render", "method", "Widget")
	add("example.com/fuzz/pkg.Helper", "Helper", "func", "")
	return idx
}

var fuzzIndex = fuzzLookupIndex()

// FuzzResolveSymbols drives symbol resolution (exact, shorthand, substring,
// and did-you-mean paths) with adversarial identifiers.
func FuzzResolveSymbols(f *testing.F) {
	for _, seed := range []string{
		"Symbol1",
		"pkg.Symbol1",
		"pkg.(*Widget).Render",
		"sym:example.com/fuzz/pkg.Widget",
		"sym:",
		"",
		"  ",
		"./pkg",
		"Symbol2",
		"sÿmbol",
		strings.Repeat("x", 500),
		"pkg." + strings.Repeat("LongName", 20),
	} {
		f.Add(seed)
	}
	f.Fuzz(func(_ *testing.T, query string) {
		_ = fuzzIndex.Resolve(query, "", 10)
		_ = fuzzIndex.nearestSymbols(query, 5)
		_, _ = fuzzIndex.SingleSymbol(query)
	})
}
