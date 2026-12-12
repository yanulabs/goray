package index

import (
	"sort"
	"strings"
)

// DefaultTestReachDepth bounds the reverse call-graph walk used to discover
// test entry points. Test helpers usually add only a few frames, so a generous
// bound keeps full reachability while protecting against pathological graphs.
const DefaultTestReachDepth = 25

// maxTestReachNodes caps one reverse walk so a heavily connected production
// graph cannot make per-symbol test discovery quadratic.
const maxTestReachNodes = 5000

// TestReach is one runnable test entry point that statically reaches a symbol.
// Depth is the number of call-graph edges between the test and the target; 0
// means the target itself is the test.
type TestReach struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Package string `json:"package"`
	PkgPath string `json:"pkg_path"`
	PkgRel  string `json:"pkg_rel"`
	File    string `json:"file"`
	Line    int    `json:"line"`
	Depth   int    `json:"depth"`
	// Path is the deterministic shortest chain from the test to the target,
	// populated only by ReachingTestsWithPaths. Each node carries file:line;
	// the last node is the target and may be a non-callable type.
	Path []CallPathNode `json:"path,omitempty"`
}

// TestSymbolReach is the bounded set of production symbols one test function
// or method reaches through the indexed call graph. Symbols is sorted by ID.
// Truncated reports that maxTestReachNodes or maxTestReachSymbols cut the set.
type TestSymbolReach struct {
	TestID    string   `json:"test_id"`
	Symbols   []string `json:"symbols"`
	Truncated bool     `json:"truncated,omitempty"`
}

type reachNode struct {
	id    string
	depth int
}

// ReachingTests returns test entry points that statically reach targetID
// through direct references or the reverse call graph. Traversal is bounded by
// maxDepth (<= 0 uses DefaultTestReachDepth); truncated reports that the bound
// cut the walk before every caller was visited.
func (idx *Index) ReachingTests(targetID string, maxDepth int) (tests []TestReach, truncated bool) {
	return idx.reachingTests(targetID, maxDepth, false)
}

// ReachingTestsWithPaths is ReachingTests plus the deterministic shortest path
// from each test to the target. Paths follow callers/func_value/interface
// dispatch edges and end at the target, which may be a non-callable type.
func (idx *Index) ReachingTestsWithPaths(targetID string, maxDepth int) (tests []TestReach, truncated bool) {
	return idx.reachingTests(targetID, maxDepth, true)
}

func (idx *Index) reachingTests(targetID string, maxDepth int, withPaths bool) (tests []TestReach, truncated bool) {
	target := idx.Symbols[targetID]
	if target == nil {
		return nil, false
	}
	if maxDepth <= 0 {
		maxDepth = DefaultTestReachDepth
	}

	var parents map[string]string
	if withPaths {
		parents = map[string]string{}
	}
	found := map[string]TestReach{}
	add := func(sym *Symbol, depth int) {
		if sym == nil {
			return
		}
		if _, ok := found[sym.ID]; ok {
			return
		}
		reach := TestReach{
			ID: sym.ID, Name: sym.Name, Package: testPackagePattern(sym.PkgRel),
			PkgPath: sym.PkgPath, PkgRel: sym.PkgRel, File: sym.File, Line: sym.Line,
			Depth: depth,
		}
		if withPaths {
			reach.Path = idx.testReachPath(sym.ID, target.ID, parents)
		}
		found[sym.ID] = reach
	}

	// A changed test entry is itself a test that should run.
	if isTestEntry(target) {
		add(target, 0)
	}

	seen := map[string]int{target.ID: 0}
	queue := make([]reachNode, 0, 16)
	push := func(id string, depth int, parent string) {
		if id == "" || id == target.ID {
			return
		}
		if prior, ok := seen[id]; ok && prior <= depth {
			return
		}
		seen[id] = depth
		if withPaths {
			parents[id] = parent
		}
		queue = append(queue, reachNode{id: id, depth: depth})
	}

	for _, root := range idx.testReachSeeds(target) {
		push(root, 1, target.ID)
	}

	visited := 0
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		visited++
		if visited > maxTestReachNodes {
			truncated = true
			break
		}
		sym := idx.Symbols[cur.id]
		if sym == nil {
			continue
		}
		if isTestEntry(sym) {
			add(sym, cur.depth)
		}
		callers := append([]string(nil), idx.Callers[cur.id]...)
		if cur.depth >= maxDepth {
			if len(callers) > 0 {
				truncated = true
			}
			continue
		}
		sort.Strings(callers)
		for _, callerID := range callers {
			push(callerID, cur.depth+1, cur.id)
		}
	}

	tests = make([]TestReach, 0, len(found))
	for _, test := range found {
		tests = append(tests, test)
	}
	sort.Slice(tests, func(i, j int) bool {
		if tests[i].Package != tests[j].Package {
			return tests[i].Package < tests[j].Package
		}
		if tests[i].File != tests[j].File {
			return tests[i].File < tests[j].File
		}
		if tests[i].Line != tests[j].Line {
			return tests[i].Line < tests[j].Line
		}
		return tests[i].Name < tests[j].Name
	})
	return tests, truncated
}

// testReachPath reconstructs the chain from a test back to the target through
// the parent links recorded by the reverse BFS. Parents always point one hop
// closer to the target, so the result is test -> ... -> target.
func (idx *Index) testReachPath(testID, targetID string, parents map[string]string) []CallPathNode {
	path := make([]CallPathNode, 0, 8)
	seen := map[string]bool{}
	for id := testID; id != "" && !seen[id]; id = parents[id] {
		seen[id] = true
		path = append(path, idx.callPathNode(id))
		if id == targetID {
			return path
		}
	}
	if len(path) == 0 || path[len(path)-1].ID != targetID {
		path = append(path, idx.callPathNode(targetID))
	}
	return path
}

// ReachedSymbols returns the bounded production-symbol set retained for a test
// function or method. ok is false when the ID is not a recorded test entry.
// The returned slice is read-only and sorted by symbol ID.
func (idx *Index) ReachedSymbols(testID string) (entry TestSymbolReach, ok bool) {
	entry, ok = idx.TestReachByTest[testID]
	return entry, ok
}

// testReachSeeds returns the functions whose callers can reach target. It
// mirrors impact analysis: types are reached through their fields, methods, and
// composite literals, and interfaces through the concrete methods that satisfy
// them (including test mocks).
func (idx *Index) testReachSeeds(target *Symbol) []string {
	ids := []string{target.ID}
	if isTypeTarget(target) {
		for _, other := range idx.Symbols {
			if other.PkgPath == target.PkgPath && other.RecvType == target.Name && other.ID != target.ID {
				ids = append(ids, other.ID)
			}
		}
	}
	if target.Kind == "interface" {
		for _, match := range idx.IfaceImpls[target.ID] {
			if len(match.MethodIDs) == 0 {
				if impl := idx.Symbols[match.TypeID]; impl != nil {
					ids = append(ids, idx.methodsOfType(impl)...)
				}
				continue
			}
			ids = append(ids, sortedMapValues(match.MethodIDs)...)
		}
	}

	seen := map[string]struct{}{}
	seeds := make([]string, 0, 8)
	add := func(id string) {
		if id == "" {
			return
		}
		if _, ok := seen[id]; ok {
			return
		}
		seen[id] = struct{}{}
		seeds = append(seeds, id)
	}
	for _, id := range ids {
		for _, ref := range idx.XRefs[id] {
			add(ref.FromFuncID)
		}
		if _, ok := idx.Symbols[id]; ok {
			for _, caller := range idx.Callers[id] {
				add(caller)
			}
		}
	}
	for _, site := range idx.CompositeLiterals[target.ID] {
		add(site.FromFunc)
	}
	// Type targets collect methods by ranging over Symbols; sort so equal-depth
	// paths and discovery order do not depend on map iteration.
	sort.Strings(seeds)
	return seeds
}

// testPackagePattern converts a package-relative directory to a go test
// pattern.
func testPackagePattern(rel string) string {
	if rel == "" || rel == "." {
		return "."
	}
	return "./" + strings.TrimPrefix(rel, "./")
}

// isTestEntry reports whether sym is a runnable test entry point. TestMain is
// excluded because it is not selected by -run.
// sortedMapValues returns the values of a string map in lexical order.
func sortedMapValues(values map[string]string) []string {
	out := make([]string, 0, len(values))
	for _, value := range values {
		out = append(out, value)
	}
	sort.Strings(out)
	return out
}

func isTestEntry(sym *Symbol) bool {
	if sym == nil || !sym.IsTest || sym.Kind != "func" {
		return false
	}
	if sym.Name == "TestMain" {
		return false
	}
	for _, prefix := range []string{"Test", "Benchmark", "Fuzz", "Example"} {
		if strings.HasPrefix(sym.Name, prefix) {
			return true
		}
	}
	return false
}
