package tools

import (
	"github.com/yanulabs/goray/internal/index"
	"github.com/yanulabs/goray/internal/mcp"
	"github.com/yanulabs/goray/internal/render"
)

const (
	defaultTestsForLimit = 50
	maxTestsForLimit     = 200
)

type testsForSymbol struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Kind    string `json:"kind"`
	PkgPath string `json:"pkg_path"`
	PkgRel  string `json:"pkg_rel"`
	File    string `json:"file"`
	Line    int    `json:"line"`
	Test    bool   `json:"test,omitempty"`
}

func newTestsForSymbol(sym *index.Symbol) testsForSymbol {
	if sym == nil {
		return testsForSymbol{}
	}
	return testsForSymbol{
		ID: sym.ID, Name: sym.Name, Kind: sym.Kind, PkgPath: sym.PkgPath,
		PkgRel: sym.PkgRel, File: sym.File, Line: sym.Line, Test: sym.IsTest,
	}
}

type testsForPage struct {
	Total      int  `json:"total"`
	Offset     int  `json:"offset"`
	Returned   int  `json:"returned"`
	Limit      int  `json:"limit"`
	Truncated  bool `json:"truncated"`
	NextOffset int  `json:"next_offset,omitempty"`
}

type testsForSymbolOutput struct {
	Symbol    testsForSymbol    `json:"symbol"`
	Direction string            `json:"direction"`
	Tests     []index.TestReach `json:"tests"`
	testsForPage
	IndexState index.State `json:"index_state"`
}

type symbolsForTestOutput struct {
	Symbol    testsForSymbol   `json:"symbol"`
	Direction string           `json:"direction"`
	Symbols   []testsForSymbol `json:"symbols"`
	testsForPage
	IndexState index.State `json:"index_state"`
}

// testsFor maps test entry points to production symbols and back. Direction is
// inferred from the symbol kind unless the caller overrides it.
func (t *toolset) testsFor() mcp.Tool {
	return mcp.Tool{
		Name:        "get_tests_for",
		Annotations: readOnlyAnnotations(),
		Description: "Static test reachability without running go test. For a production symbol, returns runnable Test/Benchmark/Fuzz/Example functions that reach it with the deterministic shortest path and file:line; for a test entry, returns the production symbols it reaches. Direction is inferred from the symbol kind. Traversal is bounded by depth, output by limit/offset.",
		InputSchema: object(map[string]any{
			"symbol_id": propString("Target symbol ID, full Go identifier, or repository-relative shorthand"),
			"direction": propEnum("Reachability direction (default: auto by symbol kind)", "auto", "tests_for_symbol", "symbols_for_test"),
			"depth":     propIntRange("Max reverse call-graph depth when discovering tests (default: 25, max: 25)", index.DefaultTestReachDepth),
			"limit":     propIntRange("Max entries to return (default: 50, max: 200)", maxTestsForLimit),
			"offset":    propIntMin("Entry offset for pagination (default: 0)", 0),
		}, "symbol_id"),
		Run: t.indexed(func(t *toolset, idx *index.Index, args map[string]any) (string, bool) {
			query := symbolArg(args)
			if query == "" {
				return "provide a non-empty 'symbol_id'", true
			}
			sym, err := idx.SingleSymbol(query)
			if err != nil {
				return symbolErrorPayload(err), true
			}

			direction := strArg(args, "direction", "auto")
			switch direction {
			case "auto":
				if sym.IsTest && (sym.Kind == "func" || sym.Kind == "method") {
					direction = "symbols_for_test"
				} else {
					direction = "tests_for_symbol"
				}
			case "tests_for_symbol":
			case "symbols_for_test":
				if !sym.IsTest || (sym.Kind != "func" && sym.Kind != "method") {
					return render.JSON(map[string]any{
						"error": "not_a_test_symbol",
						"input": sym.ID,
						"kind":  sym.Kind,
						"hint":  "use get_tests_for with a test function/method, or omit direction for automatic inference",
					}), true
				}
			default:
				return "direction must be one of auto, tests_for_symbol, symbols_for_test", true
			}

			limit := intArg(args, "limit", defaultTestsForLimit)
			if limit > maxTestsForLimit {
				limit = maxTestsForLimit
			}
			offset := nonNegativeIntArg(args, "offset", 0)

			switch direction {
			case "symbols_for_test":
				return render.JSON(t.symbolsForTest(idx, sym, offset, limit)), false
			default:
				depth := intArg(args, "depth", index.DefaultTestReachDepth)
				if depth > index.DefaultTestReachDepth {
					depth = index.DefaultTestReachDepth
				}
				return render.JSON(t.testsForSymbol(idx, sym, depth, offset, limit)), false
			}
		}),
	}
}

func (t *toolset) testsForSymbol(idx *index.Index, sym *index.Symbol, depth, offset, limit int) testsForSymbolOutput {
	tests, traversalTruncated := idx.ReachingTestsWithPaths(sym.ID, depth)
	page, start, end := pageEntries(tests, offset, limit)
	page.Truncated = page.Truncated || traversalTruncated
	pageTests := tests[start:end]
	if pageTests == nil {
		pageTests = []index.TestReach{}
	}
	return testsForSymbolOutput{
		Symbol: newTestsForSymbol(sym), Direction: "tests_for_symbol",
		Tests: pageTests, testsForPage: page, IndexState: t.src.Status().IndexState,
	}
}

func (t *toolset) symbolsForTest(idx *index.Index, sym *index.Symbol, offset, limit int) symbolsForTestOutput {
	output := symbolsForTestOutput{
		Symbol: newTestsForSymbol(sym), Direction: "symbols_for_test",
		Symbols: []testsForSymbol{}, IndexState: t.src.Status().IndexState,
	}
	reach, _ := idx.ReachedSymbols(sym.ID)
	all := make([]testsForSymbol, 0, len(reach.Symbols))
	for _, id := range reach.Symbols {
		if target := idx.Symbols[id]; target != nil {
			all = append(all, newTestsForSymbol(target))
		}
	}
	page, start, end := pageEntries(all, offset, limit)
	page.Truncated = page.Truncated || reach.Truncated
	output.Symbols = all[start:end]
	output.testsForPage = page
	return output
}

// pageEntries slices items for offset/limit and reports the total before the
// page so callers can paginate deterministically.
func pageEntries[T any](items []T, offset, limit int) (testsForPage, int, int) {
	total := len(items)
	start := offset
	if start > total {
		start = total
	}
	end := start + limit
	if limit <= 0 || end > total {
		end = total
	}
	page := testsForPage{
		Total: total, Offset: offset, Returned: end - start, Limit: limit,
		Truncated: end < total,
	}
	if page.Truncated {
		page.NextOffset = end
	}
	return page, start, end
}
