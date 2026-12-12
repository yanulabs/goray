package tools

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/yanulabs/goray/internal/index"
	"github.com/yanulabs/goray/internal/mcp"
)

const toolsForPkg = "example.com/testsfor/pkg"

func setupTestsForModule(t *testing.T) *index.Index {
	t.Helper()
	root := t.TempDir()
	writeArchFile(t, root, "go.mod", "module example.com/testsfor\n\ngo 1.23\n")
	writeArchFile(t, root, "pkg/prod.go", `package pkg

type Runner interface {
	Run()
}

type Impl struct{}

func (Impl) Run() {}

func Direct() {}

func Helper() { indirect() }

func indirect() {}

func Callback() {}

func Untouched() {}

func Unreferenced() {}
`)
	writeArchFile(t, root, "pkg/prod_test.go", `package pkg

import "testing"

func TestDirect(t *testing.T) { Direct() }

func TestViaHelper(t *testing.T) { Helper() }

func TestInterface(t *testing.T) {
	var runner Runner = Impl{}
	runner.Run()
}

func TestFuncValue(t *testing.T) {
	fn := Callback
	fn()
}

func TestUntouched(t *testing.T) { Untouched() }
`)
	return buildArchIndex(t, root)
}

type testsForToolOutput struct {
	Symbol     testsForSymbol    `json:"symbol"`
	Direction  string            `json:"direction"`
	Tests      []index.TestReach `json:"tests"`
	Symbols    []testsForSymbol  `json:"symbols"`
	Total      int               `json:"total"`
	Offset     int               `json:"offset"`
	Returned   int               `json:"returned"`
	Limit      int               `json:"limit"`
	Truncated  bool              `json:"truncated"`
	NextOffset int               `json:"next_offset"`
	IndexState index.State       `json:"index_state"`
}

func runTestsForTool(t *testing.T, tool mcp.Tool, args map[string]any) testsForToolOutput {
	t.Helper()
	text, failed := tool.Run(context.Background(), args)
	if failed {
		t.Fatalf("get_tests_for failed: %s", text)
	}
	var out testsForToolOutput
	if err := json.Unmarshal([]byte(text), &out); err != nil {
		t.Fatalf("decode: %v\n%s", err, text)
	}
	return out
}

func nodeIDs(nodes []index.CallPathNode) []string {
	ids := make([]string, 0, len(nodes))
	for _, node := range nodes {
		ids = append(ids, node.ID)
	}
	return ids
}

func symbolIDs(symbols []testsForSymbol) []string {
	ids := make([]string, 0, len(symbols))
	for _, symbol := range symbols {
		ids = append(ids, symbol.ID)
	}
	return ids
}

func TestGetTestsForSymbolPathsAndDeterminism(t *testing.T) {
	idx := setupTestsForModule(t)
	tool := toolMap(t, idx)["get_tests_for"]

	cases := []struct {
		target string
		test   string
		depth  int
		path   []string
	}{
		{
			target: toolsForPkg + ".Direct", test: "TestDirect", depth: 1,
			path: []string{toolsForPkg + ".TestDirect", toolsForPkg + ".Direct"},
		},
		{
			target: toolsForPkg + ".indirect", test: "TestViaHelper", depth: 2,
			path: []string{toolsForPkg + ".TestViaHelper", toolsForPkg + ".Helper", toolsForPkg + ".indirect"},
		},
		{
			target: toolsForPkg + ".Impl.Run", test: "TestInterface", depth: 1,
			path: []string{toolsForPkg + ".TestInterface", toolsForPkg + ".Impl.Run"},
		},
		{
			target: toolsForPkg + ".Callback", test: "TestFuncValue", depth: 1,
			path: []string{toolsForPkg + ".TestFuncValue", toolsForPkg + ".Callback"},
		},
		{
			target: toolsForPkg + ".Runner", test: "TestInterface", depth: 1,
			path: []string{toolsForPkg + ".TestInterface", toolsForPkg + ".Runner"},
		},
	}
	for _, tc := range cases {
		out := runTestsForTool(t, tool, map[string]any{"symbol_id": tc.target})
		if out.Direction != "tests_for_symbol" || out.Total != 1 || out.Returned != 1 {
			t.Fatalf("%s = %+v", tc.target, out)
		}
		reach := out.Tests[0]
		if reach.Name != tc.test || reach.Depth != tc.depth || reach.Package != "./pkg" {
			t.Fatalf("%s reach = %+v", tc.target, reach)
		}
		if ids := nodeIDs(reach.Path); !reflect.DeepEqual(ids, tc.path) {
			t.Fatalf("%s path = %v, want %v", tc.target, ids, tc.path)
		}
		for _, node := range reach.Path {
			if node.File == "" || node.Line == 0 {
				t.Fatalf("%s path node lacks file:line: %+v", tc.target, node)
			}
		}
		if out.IndexState != index.StateReady {
			t.Fatalf("%s index_state = %q", tc.target, out.IndexState)
		}
	}

	first := mustRunTool(t, tool, map[string]any{"symbol_id": toolsForPkg + ".indirect"})
	second := mustRunTool(t, tool, map[string]any{"symbol_id": toolsForPkg + ".indirect"})
	if first != second {
		t.Fatalf("output is not deterministic:\n%s\n%s", first, second)
	}

	none := runTestsForTool(t, tool, map[string]any{"symbol_id": toolsForPkg + ".Unreferenced"})
	if none.Total != 0 || len(none.Tests) != 0 || none.Truncated {
		t.Fatalf("unreferenced symbol = %+v", none)
	}
}

func TestGetTestsForTestFunctionReturnsSymbolsAndPaginates(t *testing.T) {
	idx := setupTestsForModule(t)
	tool := toolMap(t, idx)["get_tests_for"]

	out := runTestsForTool(t, tool, map[string]any{"symbol_id": toolsForPkg + ".TestViaHelper"})
	if out.Direction != "symbols_for_test" || !out.Symbol.Test {
		t.Fatalf("test direction = %+v", out)
	}
	want := []string{toolsForPkg + ".Helper", toolsForPkg + ".indirect"}
	if !reflect.DeepEqual(symbolIDs(out.Symbols), want) || out.Total != 2 || out.Truncated {
		t.Fatalf("symbols = %v total=%d truncated=%v", symbolIDs(out.Symbols), out.Total, out.Truncated)
	}
	for _, symbol := range out.Symbols {
		if symbol.Test || symbol.File == "" || symbol.Line == 0 {
			t.Fatalf("symbol metadata = %+v", symbol)
		}
	}

	first := runTestsForTool(t, tool, map[string]any{"symbol_id": toolsForPkg + ".TestViaHelper", "limit": float64(1)})
	if first.Returned != 1 || !first.Truncated || first.NextOffset != 1 || first.Limit != 1 {
		t.Fatalf("first page = %+v", first)
	}
	if ids := symbolIDs(first.Symbols); !reflect.DeepEqual(ids, want[:1]) {
		t.Fatalf("first page symbols = %v", ids)
	}
	second := runTestsForTool(t, tool, map[string]any{
		"symbol_id": toolsForPkg + ".TestViaHelper", "limit": float64(1), "offset": float64(first.NextOffset),
	})
	if second.Returned != 1 || second.Truncated || second.NextOffset != 0 {
		t.Fatalf("second page = %+v", second)
	}
	if ids := symbolIDs(second.Symbols); !reflect.DeepEqual(ids, want[1:]) {
		t.Fatalf("second page symbols = %v", ids)
	}

	capped := runTestsForTool(t, tool, map[string]any{"symbol_id": toolsForPkg + ".TestViaHelper", "limit": float64(999)})
	if capped.Limit != maxTestsForLimit {
		t.Fatalf("limit cap = %d", capped.Limit)
	}
}

func TestGetTestsForDepthLimitAndErrors(t *testing.T) {
	idx := setupTestsForModule(t)
	tool := toolMap(t, idx)["get_tests_for"]

	shallow := runTestsForTool(t, tool, map[string]any{"symbol_id": toolsForPkg + ".indirect", "depth": float64(1)})
	if shallow.Total != 0 || !shallow.Truncated {
		t.Fatalf("depth 1 = %+v", shallow)
	}
	deep := runTestsForTool(t, tool, map[string]any{"symbol_id": toolsForPkg + ".indirect", "depth": float64(2)})
	if deep.Total != 1 || deep.Truncated {
		t.Fatalf("depth 2 = %+v", deep)
	}

	explicit := runTestsForTool(t, tool, map[string]any{
		"symbol_id": toolsForPkg + ".Direct", "direction": "tests_for_symbol",
	})
	if explicit.Direction != "tests_for_symbol" || explicit.Total != 1 {
		t.Fatalf("explicit direction = %+v", explicit)
	}

	for _, tc := range []struct {
		name string
		args map[string]any
		want string
	}{
		{"missing symbol", nil, "non-empty 'symbol_id'"},
		{"unknown symbol", map[string]any{"symbol_id": "no.such.Symbol"}, "symbol_not_found"},
		{"invalid direction", map[string]any{"symbol_id": toolsForPkg + ".Direct", "direction": "nope"}, "direction must be one of"},
		{"not a test", map[string]any{"symbol_id": toolsForPkg + ".Direct", "direction": "symbols_for_test"}, "not_a_test_symbol"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			text, failed := tool.Run(context.Background(), tc.args)
			if !failed || !strings.Contains(text, tc.want) {
				t.Fatalf("result = %q failed=%v, want %q", text, failed, tc.want)
			}
		})
	}
}

func TestImpactAnalysisIncludesTestsToRun(t *testing.T) {
	idx := setupTestsForModule(t)
	tool := toolMap(t, idx)["get_impact_analysis"]
	text := mustRunTool(t, tool, map[string]any{"symbol_id": toolsForPkg + ".indirect"})
	var out struct {
		index.Impact
		IndexState index.State `json:"index_state"`
	}
	if err := json.Unmarshal([]byte(text), &out); err != nil {
		t.Fatalf("decode: %v\n%s", err, text)
	}
	if len(out.TestsToRun) != 1 || out.TestsToRun[0].Name != "TestViaHelper" {
		t.Fatalf("tests_to_run = %+v", out.TestsToRun)
	}
	if !reflect.DeepEqual(out.TestPackagesToRun, []string{"./pkg"}) {
		t.Fatalf("test_packages_to_run = %v", out.TestPackagesToRun)
	}
	if out.TestsToRunTruncated {
		t.Fatal("unexpected tests_to_run truncation")
	}

	text = mustRunTool(t, tool, map[string]any{"symbol_id": toolsForPkg + ".Runner"})
	out = struct {
		index.Impact
		IndexState index.State `json:"index_state"`
	}{}
	if err := json.Unmarshal([]byte(text), &out); err != nil {
		t.Fatalf("decode interface impact: %v\n%s", err, text)
	}
	if len(out.TestsToRun) != 1 || out.TestsToRun[0].Name != "TestInterface" {
		t.Fatalf("interface tests_to_run = %+v", out.TestsToRun)
	}
}
