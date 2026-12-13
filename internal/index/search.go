package index

import (
	"sort"
	"strings"
)

// SymbolSearchOptions filters SearchSymbols results. Zero values disable
// the corresponding filter; IncludeTests defaults to false, matching the
// other discovery tools.
type SymbolSearchOptions struct {
	Query        string
	Kind         string
	Module       string
	Package      string
	ExportedOnly bool
	IncludeTests bool
}

// SearchSymbols finds symbols by partial name across the whole snapshot,
// ranked by match quality, then fan-in, then ID:
//
//   - tier 0: exact ID / canonical ID / sym:-stripped ID hit
//   - tier 1: exact (case-insensitive) name
//   - tier 2: shorthand forms (leaf, Type.Method, package-relative, ...)
//   - tier 3: substring of lowercase name or leaf
//   - tier 4: substring of lowercase full ID
//   - tier 5: fuzzy edit distance within a length-scaled cutoff
//
// Filters (kind, module area, package, exported-only, test symbols)
// compose across all tiers. The result is deterministic and contains every
// match; callers paginate.
func (idx *Index) SearchSymbols(opts SymbolSearchOptions) []*Symbol {
	q := strings.TrimSpace(opts.Query)
	if q == "" {
		return nil
	}
	qLower := strings.ToLower(q)
	qNorm := normalizeSuggestionQuery(q)
	fuzzyCutoff := fuzzySearchCutoff(qNorm)

	passes := idx.searchFilter(opts)

	seen := make(map[*Symbol]bool)
	tier0 := idx.searchTier0(q, passes, seen)

	tier2 := make(map[*Symbol]bool)
	for _, sym := range idx.shorthandMatches(q, "") {
		tier2[sym] = true
	}

	var buckets [6][]searchRanked
	scratch := &levenshteinScratch{}
	entries := idx.lookupIndex().entries
	for i := range entries {
		entry := &entries[i]
		sym := entry.sym
		if seen[sym] || !passes(sym) {
			continue
		}
		var tier, score int
		switch {
		case entry.lowerName == qLower:
			tier = 1
		case tier2[sym]:
			tier = 2
		case qLower != "" && (strings.Contains(entry.lowerName, qLower) || strings.Contains(entry.lowerLeaf, qLower)):
			tier = 3
		case qLower != "" && strings.Contains(entry.lowerID, qLower):
			tier = 4
		default:
			if qNorm == "" {
				continue
			}
			distance := entry.distance(qNorm, fuzzyCutoff, scratch)
			if distance > fuzzyCutoff {
				continue
			}
			tier, score = 5, distance
		}
		buckets[tier] = append(buckets[tier], searchRanked{sym: sym, score: score})
		seen[sym] = true
	}

	out := make([]*Symbol, 0, len(tier0))
	out = append(out, tier0...)
	for tier := 1; tier <= 5; tier++ {
		sortSearchBucket(idx, buckets[tier], tier == 5)
		for _, item := range buckets[tier] {
			out = append(out, item.sym)
		}
	}
	return out
}

type searchRanked struct {
	sym   *Symbol
	score int
}

// searchFilter resolves the package filter once and returns the per-symbol
// predicate composing kind/module/package/exported/test filters.
func (idx *Index) searchFilter(opts SymbolSearchOptions) func(*Symbol) bool {
	pkgPath := ""
	if opts.Package != "" {
		if resolved, ok := idx.ResolvePackage(opts.Package); ok {
			pkgPath = resolved
		}
	}
	return func(sym *Symbol) bool {
		if sym == nil {
			return false
		}
		if opts.Kind != "" && sym.Kind != opts.Kind {
			return false
		}
		if !opts.IncludeTests && sym.IsTest {
			return false
		}
		if opts.ExportedOnly && !sym.Exported {
			return false
		}
		if opts.Module != "" && sym.ModuleArea != opts.Module {
			return false
		}
		if opts.Package != "" {
			if pkgPath != "" {
				if sym.PkgPath != pkgPath {
					return false
				}
			} else if sym.PkgPath != opts.Package && sym.PkgRel != opts.Package {
				return false
			}
		}
		return true
	}
}

// searchTier0 collects direct ID/canonical hits for q, recording them in
// seen so later tiers skip duplicates.
func (idx *Index) searchTier0(q string, passes func(*Symbol) bool, seen map[*Symbol]bool) []*Symbol {
	var tier0 []*Symbol
	add := func(sym *Symbol) {
		if passes(sym) && !seen[sym] {
			seen[sym] = true
			tier0 = append(tier0, sym)
		}
	}
	if sym, ok := idx.Symbols[q]; ok {
		add(sym)
	}
	if sym, ok := idx.CanonicalSymbols[q]; ok {
		add(sym)
	}
	if bare, ok := strings.CutPrefix(q, "sym:"); ok {
		if sym, ok := idx.Symbols[bare]; ok {
			add(sym)
		}
	}
	sort.Slice(tier0, func(i, j int) bool {
		xi, xj := len(idx.XRefs[tier0[i].ID]), len(idx.XRefs[tier0[j].ID])
		if xi != xj {
			return xi > xj
		}
		return tier0[i].ID < tier0[j].ID
	})
	return tier0
}

func sortSearchBucket(idx *Index, list []searchRanked, byScore bool) {
	sort.Slice(list, func(i, j int) bool {
		if byScore && list[i].score != list[j].score {
			return list[i].score < list[j].score
		}
		xi, xj := len(idx.XRefs[list[i].sym.ID]), len(idx.XRefs[list[j].sym.ID])
		if xi != xj {
			return xi > xj
		}
		return list[i].sym.ID < list[j].sym.ID
	})
}

func fuzzySearchCutoff(qNorm string) int {
	switch {
	case len(qNorm) > 15:
		return 4
	case len(qNorm) > 9:
		return 3
	default:
		return 2
	}
}
