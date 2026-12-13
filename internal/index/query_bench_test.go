package index

import (
	"fmt"
	"strconv"
	"strings"
	"testing"
)

// syntheticLookupIndex builds an Index with n symbols spread across packages
// for lookup benchmarks. It is only constructed inside benchmarks, never in
// regular tests.
func syntheticLookupIndex(n int) *Index {
	idx := &Index{
		Symbols:          make(map[string]*Symbol, n),
		CanonicalSymbols: make(map[string]*Symbol, n),
		SymbolsByName:    make(map[string][]*Symbol),
		XRefs:            make(map[string][]XRef),
	}
	for i := 0; i < n; i++ {
		pkgPath := fmt.Sprintf("example.com/mod%d/pkg%d", i%100, i%1000)
		name := fmt.Sprintf("Symbol%d", i)
		sym := &Symbol{
			ID:      pkgPath + "." + name,
			Name:    name,
			Kind:    "func",
			PkgPath: pkgPath,
			PkgRel:  fmt.Sprintf("pkg%d", i%1000),
		}
		idx.Symbols[sym.ID] = sym
		key := strings.ToLower(name)
		idx.SymbolsByName[key] = append(idx.SymbolsByName[key], sym)
	}
	return idx
}

func benchmarkLookupSizes(b *testing.B, fn func(b *testing.B, idx *Index)) {
	for _, size := range []int{10_000, 100_000, 1_000_000} {
		idx := syntheticLookupIndex(size)
		b.Run(strconv.Itoa(size), func(b *testing.B) {
			fn(b, idx)
		})
	}
}

// BenchmarkResolveShorthand exercises the shorthand candidate maps.
func BenchmarkResolveShorthand(b *testing.B) {
	benchmarkLookupSizes(b, func(b *testing.B, idx *Index) {
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			if got := idx.Resolve("pkg999.Symbol999", "func", 5); len(got) == 0 {
				b.Fatal("no shorthand match")
			}
		}
	})
}

// BenchmarkResolveSubstringMiss exercises the case-insensitive ID substring
// fallback over prebuilt lowercase IDs.
func BenchmarkResolveSubstringMiss(b *testing.B) {
	benchmarkLookupSizes(b, func(b *testing.B, idx *Index) {
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			_ = idx.Resolve("NoSuchSymbolXYZ", "", 5)
		}
	})
}

// BenchmarkNearestSymbolsMiss exercises the bounded did-you-mean path taken
// by SingleSymbol on a typo.
func BenchmarkNearestSymbolsMiss(b *testing.B) {
	benchmarkLookupSizes(b, func(b *testing.B, idx *Index) {
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			_ = idx.nearestSymbols("Symbol12345x", 5)
		}
	})
}

// BenchmarkLookupIndexBuild measures one-time index construction cost and
// allocations (the per-snapshot memory overhead of the lookup index).
func BenchmarkLookupIndexBuild(b *testing.B) {
	benchmarkLookupSizes(b, func(b *testing.B, idx *Index) {
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			_ = buildSymbolLookupIndex(idx)
		}
	})
}
