package index

import (
	"errors"
	"fmt"
	"sort"
	"strings"
)

var symbolIDFormats = []string{
	"sym:<import path>.<Name>",
	"sym:<import path>.(*Type).Method",
	"<import path>.<Name>",
	"<package dir>.<Name>",
	"<package dir>.<Type>.<Method>",
	"<Type>.<Method>",
}

// SymbolIDFormats returns the identifier shapes accepted by symbol-scoped
// tools. The returned slice is a copy so callers cannot mutate the contract.
func SymbolIDFormats() []string {
	return append([]string(nil), symbolIDFormats...)
}

// Resolve finds symbols by exact ID, canonical ID, exact name, tolerant
// shorthand, then ID substring.
func (idx *Index) Resolve(query, kind string, limit int) []*Symbol {
	q := strings.TrimSpace(query)
	if sym, ok := idx.Symbols[q]; ok {
		return []*Symbol{sym}
	}
	if sym, ok := idx.CanonicalSymbols[q]; ok {
		return []*Symbol{sym}
	}

	matches := idx.exactNameMatches(q, kind)
	if len(matches) == 0 {
		matches = idx.shorthandMatches(q, kind)
	}
	if len(matches) > 0 {
		return sortedSymbols(idx, matches, limit)
	}

	q = strings.ToLower(q)
	matches = make([]*Symbol, 0)
	entries := idx.lookupIndex().entries
	for i := range entries {
		sym := entries[i].sym
		if kind != "" && sym.Kind != kind {
			continue
		}
		if strings.Contains(entries[i].lowerID, q) {
			matches = append(matches, sym)
		}
	}
	return sortedSymbols(idx, matches, limit)
}

func sortedSymbols(idx *Index, matches []*Symbol, limit int) []*Symbol {
	sort.Slice(matches, func(i, j int) bool {
		xi, xj := len(idx.XRefs[matches[i].ID]), len(idx.XRefs[matches[j].ID])
		if xi != xj {
			return xi > xj
		}
		return matches[i].ID < matches[j].ID
	})
	if limit > 0 && len(matches) > limit {
		matches = matches[:limit]
	}
	return matches
}

func (idx *Index) exactNameMatches(query, kind string) []*Symbol {
	q := strings.ToLower(strings.TrimSpace(query))
	matches := make([]*Symbol, 0)
	for _, sym := range idx.SymbolsByName[q] {
		if kind == "" || sym.Kind == kind {
			matches = append(matches, sym)
		}
	}
	return matches
}

// shorthandMatches accepts repo-relative package shorthands and method/field
// shorthands. Exact ID and canonical lookups happen before this runs, so this
// only fills the gaps that used to fail with "symbol not found". Candidates
// come from the lookup index maps (plus a name-suffix scan for the ID-suffix
// form) and are verified with symbolMatchesShorthand, so the result set is
// identical to a full scan but deterministic (sorted by ID).
func (idx *Index) shorthandMatches(query, kind string) []*Symbol {
	q := strings.TrimSpace(query)
	if q == "" {
		return nil
	}
	lookup := idx.lookupIndex()
	seen := make(map[*Symbol]bool)
	matches := make([]*Symbol, 0)
	add := func(sym *Symbol) {
		if sym == nil || seen[sym] {
			return
		}
		seen[sym] = true
		if kind != "" && sym.Kind != kind {
			return
		}
		if symbolMatchesShorthand(sym, q) {
			matches = append(matches, sym)
		}
	}
	for _, sym := range lookup.byLeaf[q] {
		add(sym)
	}
	for _, sym := range lookup.byShorthand[q] {
		add(sym)
	}
	if strings.HasPrefix(q, "sym:") {
		for _, sym := range lookup.byCanonicalVariant[q] {
			add(sym)
		}
	}
	// ID-suffix form: any symbol whose ID ends with q has a name ending
	// with q's last /.-separated segment (case-insensitive superset is
	// filtered by symbolMatchesShorthand above). Names ending with the
	// segment end with its last three bytes, indexed in byNameSuffix.
	segment := q[strings.LastIndexAny(q, "/.")+1:]
	if len(segment) >= 3 {
		lowerSegment := strings.ToLower(segment)
		entries := lookup.entries
		for _, entryIdx := range lookup.byNameSuffix[lowerSegment[len(lowerSegment)-3:]] {
			add(entries[entryIdx].sym)
		}
	} else if segment != "" {
		lowerSegment := strings.ToLower(segment)
		for name, syms := range idx.SymbolsByName {
			if !strings.HasSuffix(name, lowerSegment) {
				continue
			}
			for _, sym := range syms {
				add(sym)
			}
		}
	}
	sort.Slice(matches, func(i, j int) bool { return matches[i].ID < matches[j].ID })
	return matches
}

func symbolMatchesShorthand(sym *Symbol, query string) bool {
	if sym == nil {
		return false
	}
	if sym.PkgRel != "" {
		if query == sym.PkgRel+"."+symbolLeaf(sym) {
			return true
		}
	}
	if strings.HasPrefix(query, "sym:") {
		if canonicalMatchesWithoutPointer(sym, query) {
			return true
		}
	}
	if leaf := symbolLeaf(sym); leaf != "" && query == leaf {
		return true
	}
	if sym.RecvType != "" && methodShorthandMatches(sym, query) {
		return true
	}
	if strings.HasSuffix(sym.ID, query) && len(sym.ID) > len(query) {
		switch sym.ID[len(sym.ID)-len(query)-1] {
		case '/', '.':
			return true
		}
	}
	return false
}

func symbolLeaf(sym *Symbol) string {
	if sym.RecvType != "" {
		return sym.RecvType + "." + sym.Name
	}
	return sym.Name
}

// methodShorthandMatches accepts method identifiers with an optional pointer
// receiver marker and an optional package prefix. This covers the common forms
// `Type.Method`, `(*Type).Method`, `dir.Type.Method`, and
// `dir.(*Type).Method` without requiring the canonical `sym:` prefix.
func methodShorthandMatches(sym *Symbol, query string) bool {
	for _, receiver := range []string{sym.RecvType, "(*" + sym.RecvType + ")"} {
		leaf := receiver + "." + sym.Name
		if query == leaf {
			return true
		}
		if sym.PkgRel != "" && query == sym.PkgRel+"."+leaf {
			return true
		}
		if sym.PkgPath != "" && query == sym.PkgPath+"."+leaf {
			return true
		}
	}
	return false
}

func canonicalMatchesWithoutPointer(sym *Symbol, query string) bool {
	canonical := sym.CanonicalID()
	if canonical == "" {
		return false
	}
	if canonical == query {
		return true
	}
	withoutStar := strings.ReplaceAll(canonical, "*", "")
	if withoutStar == query {
		return true
	}
	unwrapped := strings.ReplaceAll(withoutStar, "(", "")
	unwrapped = strings.ReplaceAll(unwrapped, ")", "")
	return unwrapped == query
}

// AmbiguousSymbolError asks the caller to provide one of several IDs.
type AmbiguousSymbolError struct {
	Query string
	IDs   []string
}

func (e *AmbiguousSymbolError) Error() string {
	ids := e.IDs
	if len(ids) > 5 {
		ids = ids[:5]
	}
	prefix := "ambiguous symbol; use an exact ID:"
	if e.Query != "" {
		prefix = fmt.Sprintf("ambiguous symbol %q; use an exact ID:", e.Query)
	}
	return prefix + "\n- " + strings.Join(ids, "\n- ")
}

// PackageTargetError reports that the input names a package rather than a
// symbol, so package-scoped tools can be suggested instead.
type PackageTargetError struct {
	Query   string
	Package string
}

func (e *PackageTargetError) Error() string {
	return fmt.Sprintf("input %q resolves to package %s, not a symbol; use get_api_surface or get_dependency_graph", e.Query, e.Package)
}

// SymbolNotFoundError reports an unresolved target with the accepted formats.
type SymbolNotFoundError struct {
	Query       string
	Suggestions []string
}

func (e *SymbolNotFoundError) Error() string {
	var b strings.Builder
	fmt.Fprintf(&b, "symbol not found: %s", e.Query)
	b.WriteString("; expected one of: ")
	b.WriteString(strings.Join(symbolIDFormats, ", "))
	if len(e.Suggestions) > 0 {
		if len(e.Suggestions) > 5 {
			e.Suggestions = e.Suggestions[:5]
		}
		b.WriteString("; nearest matches: ")
		b.WriteString(strings.Join(e.Suggestions, ", "))
	}
	return b.String()
}

// SingleSymbol resolves a query only when it identifies exactly one symbol.
func (idx *Index) SingleSymbol(query string) (*Symbol, error) {
	query = strings.TrimSpace(query)
	if query == "" {
		return nil, errors.New("'symbol_id' must not be empty")
	}
	if sym, ok := idx.Symbols[query]; ok {
		return sym, nil
	}
	if sym, ok := idx.CanonicalSymbols[query]; ok {
		return sym, nil
	}
	// Canonical IDs only exist for symbols whose summaries are eligible
	// (funcs, methods, and types). For vars, consts, and fields the sym: form
	// still matches the underlying symbol ID, which is what expected_formats
	// promises.
	if bare, ok := strings.CutPrefix(query, "sym:"); ok {
		if sym, ok := idx.Symbols[bare]; ok {
			return sym, nil
		}
	}

	matches := idx.exactNameMatches(query, "")
	if len(matches) == 0 {
		matches = idx.shorthandMatches(query, "")
	}
	if len(matches) == 0 {
		if pkg, ok := idx.ResolvePackage(query); ok {
			return nil, &PackageTargetError{Query: query, Package: pkg}
		}
		matches = idx.Resolve(query, "", 10)
	}
	switch len(matches) {
	case 0:
		return nil, &SymbolNotFoundError{Query: query, Suggestions: idx.nearestSymbols(query, 5)}
	case 1:
		return matches[0], nil
	default:
		ids := make([]string, 0, len(matches))
		for _, m := range matches {
			ids = append(ids, displaySymbolID(m))
		}
		return nil, &AmbiguousSymbolError{Query: query, IDs: ids}
	}
}

type nearestCandidate struct {
	sym   *Symbol
	score int
}

// collectNearest returns the top-limit candidates by (score, fan-in
// descending, ID) over all lookup entries, scoring with a dynamic threshold
// and reusable DP buffers.
func (idx *Index) collectNearest(q string, limit int, lookup *symbolLookupIndex) []nearestCandidate {
	less := func(a, b nearestCandidate) bool {
		if a.score != b.score {
			return a.score < b.score
		}
		xi, xj := len(idx.XRefs[a.sym.ID]), len(idx.XRefs[b.sym.ID])
		if xi != xj {
			return xi > xj
		}
		return a.sym.ID < b.sym.ID
	}
	best := make([]nearestCandidate, 0, limit)
	threshold := int(^uint(0) >> 1)
	scratch := &levenshteinScratch{}
	consider := func(entry *lookupEntry) {
		if entry.lengthLowerBound(q) > threshold {
			return
		}
		score := entry.distance(q, threshold, scratch)
		if score > threshold {
			return
		}
		cand := nearestCandidate{sym: entry.sym, score: score}
		switch {
		case len(best) < limit:
			best = append(best, cand)
		case less(cand, best[len(best)-1]):
			best[len(best)-1] = cand
		default:
			return
		}
		sort.Slice(best, func(a, b int) bool { return less(best[a], best[b]) })
		if len(best) == limit {
			threshold = best[limit-1].score
		}
	}
	for i := range lookup.entries {
		consider(&lookup.entries[i])
	}
	return best
}

// nearestSymbols ranks indexed symbols by edit distance to their name, leaf,
// package-relative shorthand, and full ID. It replaces the previous Resolve
// fallback, which repeated the same zero-result query. Scoring uses the
// prebuilt lookup index with a dynamic threshold: once `limit` candidates
// are known, symbols whose length lower bound exceeds the current worst
// score are skipped and edit distances are computed with an early exit, so
// a miss costs a cheap scan instead of symbols × strings × DP work. The
// ranking (score, fan-in descending, ID) and results are unchanged.
func (idx *Index) nearestSymbols(query string, limit int) []string {
	if limit <= 0 {
		limit = 5
	}
	q := normalizeSuggestionQuery(query)
	if q == "" {
		return nil
	}
	lookup := idx.lookupIndex()
	best := idx.collectNearest(q, limit, lookup)
	seen := map[string]bool{}
	out := make([]string, 0, limit)
	for _, item := range best {
		id := displaySymbolID(item.sym)
		if seen[id] {
			continue
		}
		seen[id] = true
		out = append(out, id)
		if len(out) >= limit {
			break
		}
	}
	return out
}

func normalizeSuggestionQuery(query string) string {
	q := strings.ToLower(strings.TrimSpace(query))
	q = strings.TrimPrefix(q, "sym:")
	return q
}

func minInt(values ...int) int {
	best := values[0]
	for _, value := range values[1:] {
		if value < best {
			best = value
		}
	}
	return best
}

func displaySymbolID(sym *Symbol) string {
	if canonical := sym.CanonicalID(); canonical != "" {
		return canonical
	}
	return sym.ID
}

// RelPath is the module-relative path of a package.
func (idx *Index) RelPath(pkgPath string) string {
	if pi, ok := idx.Packages[pkgPath]; ok {
		return pi.RelPath
	}
	for _, mod := range idx.modulePaths() {
		if pkgPath == mod {
			return "."
		}
		if strings.HasPrefix(pkgPath, mod+"/") {
			return strings.TrimPrefix(pkgPath, mod+"/")
		}
	}
	return pkgPath
}

func (idx *Index) modulePaths() []string {
	if len(idx.ModulePaths) > 0 {
		return idx.ModulePaths
	}
	if idx.ModulePath != "" {
		return []string{idx.ModulePath}
	}
	return nil
}

// ResolvePackage maps a relative/full package path or a module name to a
// package path. A module name resolves to its root package. In workspace mode
// the exact or relative package path is resolved against every module.
func (idx *Index) ResolvePackage(arg string) (string, bool) {
	arg = strings.TrimSpace(arg)
	arg = strings.TrimPrefix(arg, "pkg:")
	arg = strings.TrimSuffix(strings.TrimPrefix(arg, "./"), "/")
	if strings.HasPrefix(arg, "mod:") {
		return idx.moduleRoot(strings.TrimPrefix(arg, "mod:"))
	}

	switch {
	case arg == "" || arg == ".":
		p := idx.ModulePath
		_, ok := idx.Packages[p]
		return p, ok
	case strings.HasPrefix(arg, idx.ModulePath):
		_, ok := idx.Packages[arg]
		return arg, ok
	}

	for _, mod := range idx.modulePaths() {
		if strings.HasPrefix(arg, mod+"/") {
			_, ok := idx.Packages[arg]
			return arg, ok
		}
		if candidate := mod + "/" + arg; idx.Packages[candidate] != nil {
			return candidate, true
		}
	}
	if idx.Modules[arg] != nil {
		return idx.moduleRoot(arg)
	}
	return "", false
}

// ResolveModule maps canonical module IDs, module names, and package paths to
// an indexed module name.
func (idx *Index) ResolveModule(arg string) (string, bool) {
	arg = strings.TrimSpace(arg)
	arg = strings.TrimPrefix(arg, "mod:")
	if arg == "" {
		return "", false
	}
	if idx.Modules[arg] != nil {
		return arg, true
	}
	if pkg, ok := idx.ResolvePackage(arg); ok && idx.Packages[pkg] != nil {
		name := idx.Packages[pkg].ModuleArea
		if name != "" && idx.Modules[name] != nil {
			return name, true
		}
	}
	return "", false
}

func (idx *Index) moduleRoot(name string) (string, bool) {
	var roots []string
	for pkg, pi := range idx.Packages {
		if pi.ModuleArea == name {
			roots = append(roots, pkg)
		}
	}
	if len(roots) == 0 {
		return "", false
	}
	sort.Slice(roots, func(i, j int) bool {
		ri, rj := idx.Packages[roots[i]].RelPath, idx.Packages[roots[j]].RelPath
		if len(ri) != len(rj) {
			return len(ri) < len(rj)
		}
		return ri < rj
	})
	return roots[0], true
}
