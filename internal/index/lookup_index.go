package index

import (
	"sort"
	"strings"
	"sync"
)

// symbolLookupIndex memoizes the per-snapshot lowercase forms and shorthand
// keys that Resolve, shorthandMatches, and nearestSymbols previously
// recomputed (with fresh allocations) on every call. It is built lazily on
// first use behind symbolLookupInit, mirroring the cycle/effects cache
// pattern: the field is a pointer so copying an Index copies only the
// reference, and TrackedView clears it because it removes symbols.
//
// Memory overhead is roughly four short strings plus shorthand map entries
// per symbol (on the order of a few hundred bytes per symbol; measured with
// BenchmarkLookupIndexBuild). Candidate generation from these maps is
// verified with the original matching predicates, so results are unchanged.
type symbolLookupIndex struct {
	// entries holds every symbol sorted by ID with its lowercase candidate
	// strings for substring search and edit-distance scoring.
	entries []lookupEntry
	// byLeaf maps symbolLeaf(sym) (exact case) to symbols.
	byLeaf map[string][]*Symbol
	// byShorthand maps every accepted shorthand form (PkgRel/PkgPath +
	// leaf, with and without pointer-receiver markers) to symbols.
	byShorthand map[string][]*Symbol
	// byCanonicalVariant maps canonical, no-star, and unwrapped canonical
	// forms to symbols, for sym:-prefixed shorthand queries.
	byCanonicalVariant map[string][]*Symbol
	// byNameSuffix maps the last three bytes of each lowercase name to
	// entry indexes, for ID-suffix shorthand candidate generation.
	byNameSuffix map[string][]int32
}

type lookupEntry struct {
	sym         *Symbol
	lowerName   string
	lowerLeaf   string
	lowerPkgRef string
	lowerID     string
}

var symbolLookupInit sync.Mutex

func (idx *Index) lookupIndex() *symbolLookupIndex {
	symbolLookupInit.Lock()
	cache := idx.lookupCache
	if cache == nil {
		cache = buildSymbolLookupIndex(idx)
		idx.lookupCache = cache
	}
	symbolLookupInit.Unlock()
	return cache
}

func buildSymbolLookupIndex(idx *Index) *symbolLookupIndex {
	entries := make([]lookupEntry, 0, len(idx.Symbols))
	byLeaf := make(map[string][]*Symbol, len(idx.Symbols))
	byShorthand := make(map[string][]*Symbol, len(idx.Symbols))
	byCanonicalVariant := make(map[string][]*Symbol)
	for _, sym := range idx.Symbols {
		leaf := symbolLeaf(sym)
		lowerName := strings.ToLower(sym.Name)
		lowerLeaf := lowerName
		if leaf != sym.Name {
			lowerLeaf = strings.ToLower(leaf)
		}
		entries = append(entries, lookupEntry{
			sym:         sym,
			lowerName:   lowerName,
			lowerLeaf:   lowerLeaf,
			lowerPkgRef: strings.ToLower(sym.PkgRel + "." + leaf),
			lowerID:     strings.ToLower(sym.ID),
		})
		if leaf != "" {
			byLeaf[leaf] = append(byLeaf[leaf], sym)
		}
		for _, key := range shorthandKeys(sym, leaf) {
			byShorthand[key] = append(byShorthand[key], sym)
		}
		if canonical := sym.CanonicalID(); canonical != "" {
			byCanonicalVariant[canonical] = append(byCanonicalVariant[canonical], sym)
			if strings.ContainsAny(canonical, "*()") {
				noStar := strings.ReplaceAll(canonical, "*", "")
				if noStar != canonical {
					byCanonicalVariant[noStar] = append(byCanonicalVariant[noStar], sym)
				}
				unwrapped := strings.ReplaceAll(noStar, "(", "")
				unwrapped = strings.ReplaceAll(unwrapped, ")", "")
				if unwrapped != noStar {
					byCanonicalVariant[unwrapped] = append(byCanonicalVariant[unwrapped], sym)
				}
			}
		}
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].sym.ID < entries[j].sym.ID })
	byNameSuffix := make(map[string][]int32)
	for i := range entries {
		if name := entries[i].lowerName; len(name) >= 3 {
			suffix := name[len(name)-3:]
			byNameSuffix[suffix] = append(byNameSuffix[suffix], int32(i))
		}
	}
	return &symbolLookupIndex{
		entries:            entries,
		byLeaf:             byLeaf,
		byShorthand:        byShorthand,
		byCanonicalVariant: byCanonicalVariant,
		byNameSuffix:       byNameSuffix,
	}
}

// shorthandKeys enumerates the exact query strings accepted by
// symbolMatchesShorthand/methodShorthandMatches for one symbol, excluding
// the ID-suffix form (handled by name-suffix candidate generation).
func shorthandKeys(sym *Symbol, leaf string) []string {
	if leaf == "" {
		return nil
	}
	keys := make([]string, 0, 8)
	if sym.PkgRel != "" {
		keys = append(keys, sym.PkgRel+"."+leaf)
	}
	if sym.RecvType != "" {
		for _, receiver := range []string{sym.RecvType, "(*" + sym.RecvType + ")"} {
			methodLeaf := receiver + "." + sym.Name
			keys = append(keys, methodLeaf)
			if sym.PkgRel != "" {
				keys = append(keys, sym.PkgRel+"."+methodLeaf)
			}
			if sym.PkgPath != "" {
				keys = append(keys, sym.PkgPath+"."+methodLeaf)
			}
		}
	}
	return keys
}

// lengthLowerBound is a lower bound on the edit distance from q to any of
// the entry's candidate strings: edit distance is at least the length
// difference for every string, hence at least the minimum difference.
func (e *lookupEntry) lengthLowerBound(q string) int {
	best := absLenDiff(q, e.lowerName)
	for _, cand := range [3]string{e.lowerLeaf, e.lowerPkgRef, e.lowerID} {
		if d := absLenDiff(q, cand); d < best {
			best = d
		}
	}
	return best
}

func absLenDiff(a, b string) int {
	if len(a) < len(b) {
		return len(b) - len(a)
	}
	return len(a) - len(b)
}

// distance returns the minimum bounded edit distance from q to the entry's
// candidate strings. Results above cutoff may be reported as cutoff+1.
func (e *lookupEntry) distance(q string, cutoff int, scratch *levenshteinScratch) int {
	best := scratch.bounded(q, e.lowerName, cutoff)
	if best == 0 {
		return 0
	}
	cands := [3]string{e.lowerLeaf, e.lowerPkgRef, e.lowerID}
	if e.lowerLeaf == e.lowerName {
		cands[0] = ""
	}
	for _, cand := range cands {
		if cand == "" {
			continue
		}
		if d := scratch.bounded(q, cand, cutoff); d < best {
			best = d
			if best == 0 {
				return 0
			}
		}
	}
	return best
}

// levenshteinScratch holds reusable DP rows so scoring many candidates does
// not allocate per string.
type levenshteinScratch struct {
	prev []int
	curr []int
}

// bounded is levenshtein with an early exit: when the true distance exceeds
// cutoff it returns cutoff+1 instead of the exact value.
func (s *levenshteinScratch) bounded(a, b string, cutoff int) int {
	if a == b {
		return 0
	}
	la, lb := len(a), len(b)
	if la == 0 {
		return lb
	}
	if lb == 0 {
		return la
	}
	if absLenDiff(a, b) > cutoff {
		return cutoff + 1
	}
	if cap(s.prev) < lb+1 {
		s.prev = make([]int, lb+1)
		s.curr = make([]int, lb+1)
	}
	prev, curr := s.prev[:lb+1], s.curr[:lb+1]
	for j := 0; j <= lb; j++ {
		prev[j] = j
	}
	for i := 1; i <= la; i++ {
		curr[0] = i
		rowMin := curr[0]
		for j := 1; j <= lb; j++ {
			cost := 1
			if a[i-1] == b[j-1] {
				cost = 0
			}
			curr[j] = minInt(prev[j]+1, curr[j-1]+1, prev[j-1]+cost)
			if curr[j] < rowMin {
				rowMin = curr[j]
			}
		}
		if rowMin > cutoff {
			return cutoff + 1
		}
		prev, curr = curr, prev
	}
	s.prev, s.curr = prev, curr
	return prev[lb]
}
