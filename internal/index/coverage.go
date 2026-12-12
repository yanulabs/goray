package index

import "sort"

// maxTestReachSymbols caps the retained test-to-symbol mapping per test. The
// traversal itself is bounded by maxTestReachNodes, so a pathological call
// graph cannot make one build or query quadratic. ReachingTests remains the
// unbounded-by-count reverse view and is sorted before callers paginate.
//
// Measured on the goray repository itself (2026-12-13): 725 test entries,
// 174,791 symbol links, roughly 2.8 MiB of string headers plus map buckets;
// no test hit the per-test cap.
const maxTestReachSymbols = 2000

// computeTestCoverage derives test reachability without executing go test. It
// seeds from the type-checked call edges of indexed test functions, so build
// tags, receiver types, and package boundaries are honored exactly.
func (b *builder) computeTestCoverage() {
	seeds := b.testCoverageSeeds()
	testReferencedTypes := b.testReferencedTypes()
	covered := b.expandTestCoverage(seeds, testReferencedTypes)
	for id := range covered {
		if sym := b.idx.Symbols[id]; sym != nil && !sym.IsTest {
			b.idx.TestCovered[id] = true
		}
	}
	b.computeTestReachMap(testReferencedTypes)
}

// computeTestReachMap retains per-test reachability instead of only the union
// consumed by TestCovered. It walks each test entry once through Callees with
// the same interface-dispatch filter as the coverage expansion: a production
// adapter is followed only when the test wires its concrete type, so mock-only
// tests do not claim production coverage.
func (b *builder) computeTestReachMap(testReferencedTypes map[string]bool) {
	testIDs := make([]string, 0, len(b.idx.Symbols)/4)
	for id, sym := range b.idx.Symbols {
		if sym.IsTest && (sym.Kind == "func" || sym.Kind == "method") {
			testIDs = append(testIDs, id)
		}
	}
	sort.Strings(testIDs)
	for _, testID := range testIDs {
		symbols, truncated := b.reachableProductionSymbols(testID, testReferencedTypes)
		b.idx.TestReachByTest[testID] = TestSymbolReach{
			TestID: testID, Symbols: symbols, Truncated: truncated,
		}
	}
}

// reachableProductionSymbols returns the production symbols reached from one
// test entry. Recording is capped at maxTestReachSymbols, but traversal keeps
// going while the global node bound allows it so truncated sets are still a
// useful (and deterministic) prefix rather than an arbitrary cut of the queue.
func (b *builder) reachableProductionSymbols(testID string, testReferencedTypes map[string]bool) ([]string, bool) {
	seen := map[string]bool{testID: true}
	queue := []string{testID}
	found := make([]string, 0, 16)
	truncated := false
	visited := 0
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		visited++
		if visited > maxTestReachNodes {
			truncated = true
			break
		}
		for _, callee := range b.idx.Callees[cur] {
			if seen[callee] {
				continue
			}
			if edge, ok := b.idx.CallEdgeKinds[cur+"\x00"+callee]; ok && edge.Kind == "interface_dispatch" {
				target := b.idx.Symbols[callee]
				if target != nil && !target.IsTest && !testReferencedTypes[target.PkgPath+"."+target.RecvType] {
					continue
				}
			}
			seen[callee] = true
			queue = append(queue, callee)
			if sym := b.idx.Symbols[callee]; sym != nil && !sym.IsTest {
				if len(found) >= maxTestReachSymbols {
					truncated = true
					continue
				}
				found = append(found, callee)
			}
		}
	}
	sort.Strings(found)
	return found, truncated
}

func (b *builder) testCoverageSeeds() map[string]bool {
	seeds := map[string]bool{}
	for id, sym := range b.idx.Symbols {
		if !sym.IsTest || (sym.Kind != "func" && sym.Kind != "method") {
			continue
		}
		for _, callee := range b.idx.Callees[id] {
			seeds[callee] = true
		}
	}
	return seeds
}

// testReferencedTypes prevents interface dispatch from marking a production
// adapter as covered when a test only wires a mock. A dispatched concrete
// receiver is followed only when tests reference or construct that type.
func (b *builder) testReferencedTypes() map[string]bool {
	referenced := map[string]bool{}
	for id, refs := range b.idx.XRefs {
		sym := b.idx.Symbols[id]
		if sym == nil || (sym.Kind != "type" && sym.Kind != "struct" && sym.Kind != "interface") {
			continue
		}
		for _, ref := range refs {
			if ref.Test {
				referenced[id] = true
				break
			}
		}
	}
	for typeID, sites := range b.idx.CompositeLiterals {
		for _, site := range sites {
			if site.Test {
				referenced[typeID] = true
				break
			}
		}
	}
	return referenced
}

func (b *builder) expandTestCoverage(seeds, testReferencedTypes map[string]bool) map[string]bool {
	covered := make(map[string]bool, len(seeds))
	queue := make([]string, 0, len(seeds))
	for id := range seeds {
		covered[id] = true
		queue = append(queue, id)
	}
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		for _, callee := range b.idx.Callees[cur] {
			if covered[callee] {
				continue
			}
			if edge, ok := b.idx.CallEdgeKinds[cur+"\x00"+callee]; ok && edge.Kind == "interface_dispatch" {
				target := b.idx.Symbols[callee]
				if target != nil && !target.IsTest && !testReferencedTypes[target.PkgPath+"."+target.RecvType] {
					continue
				}
			}
			covered[callee] = true
			queue = append(queue, callee)
		}
	}
	return covered
}
