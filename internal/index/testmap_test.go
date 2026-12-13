package index

import (
	"context"
	"reflect"
	"slices"
	"testing"
)

const testMapPkg = "example.com/testmap/pkg"

func buildTestMapFixture(t *testing.T) *Index {
	t.Helper()
	root := t.TempDir()
	writeTagModule(t, root, "example.com/testmap", map[string]string{
		"pkg/prod.go": `package pkg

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
`,
		"pkg/prod_test.go": `package pkg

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

func TestNoReach(t *testing.T) {}
`,
	})
	idx, err := BuildWithOptionsContext(context.Background(), root, BuildOptions{})
	if err != nil {
		t.Fatal(err)
	}
	return idx
}

func TestTestReachMapAttributionAndUnion(t *testing.T) {
	idx := buildTestMapFixture(t)
	want := map[string][]string{
		testMapPkg + ".TestDirect":    {testMapPkg + ".Direct"},
		testMapPkg + ".TestViaHelper": {testMapPkg + ".Helper", testMapPkg + ".indirect"},
		testMapPkg + ".TestInterface": {testMapPkg + ".Impl.Run"},
		testMapPkg + ".TestFuncValue": {testMapPkg + ".Callback"},
		testMapPkg + ".TestUntouched": {testMapPkg + ".Untouched"},
		testMapPkg + ".TestNoReach":   {},
	}
	for testID, symbols := range want {
		reach, ok := idx.ReachedSymbols(testID)
		if !ok {
			t.Fatalf("%s missing from reach map", testID)
		}
		if reach.Truncated {
			t.Fatalf("%s unexpectedly truncated", testID)
		}
		if !reflect.DeepEqual(reach.Symbols, symbols) {
			t.Fatalf("%s symbols = %v, want %v", testID, reach.Symbols, symbols)
		}
	}

	// The per-test mapping is the provenance behind TestCovered, so their union
	// must agree and must never contain test symbols.
	union := map[string]bool{}
	for testID := range want {
		reach, _ := idx.ReachedSymbols(testID)
		for _, id := range reach.Symbols {
			union[id] = true
			if sym := idx.Symbols[id]; sym == nil || sym.IsTest {
				t.Fatalf("%s mapped to non-production symbol %q", testID, id)
			}
		}
	}
	for id := range idx.TestCovered {
		if !union[id] {
			t.Fatalf("TestCovered %q has no mapping provenance", id)
		}
	}
	for id := range union {
		if !idx.TestCovered[id] {
			t.Fatalf("mapped symbol %q is not TestCovered", id)
		}
	}
}

func TestTestReachMapReverseViewIsExact(t *testing.T) {
	idx := buildTestMapFixture(t)
	cases := []struct {
		symbol string
		tests  []string
	}{
		{testMapPkg + ".Direct", []string{"TestDirect"}},
		{testMapPkg + ".Helper", []string{"TestViaHelper"}},
		{testMapPkg + ".indirect", []string{"TestViaHelper"}},
		{testMapPkg + ".Impl.Run", []string{"TestInterface"}},
		{testMapPkg + ".Callback", []string{"TestFuncValue"}},
		{testMapPkg + ".Untouched", []string{"TestUntouched"}},
		{testMapPkg + ".Runner", []string{"TestInterface"}},
		{testMapPkg + ".Impl", []string{"TestInterface"}},
	}
	for _, test := range cases {
		got, truncated := idx.ReachingTests(test.symbol, 0)
		if truncated {
			t.Fatalf("%s unexpectedly truncated", test.symbol)
		}
		names := make([]string, 0, len(got))
		for _, reach := range got {
			names = append(names, reach.Name)
		}
		if !reflect.DeepEqual(names, test.tests) {
			t.Fatalf("%s tests = %v, want %v", test.symbol, names, test.tests)
		}
	}
	if tests, _ := idx.ReachingTests(testMapPkg+".NoSuchSymbol", 0); tests != nil {
		t.Fatalf("missing symbol reach = %+v", tests)
	}
}

func TestReachingTestsWithPathsCoversDirectHelperInterfaceAndFuncValue(t *testing.T) {
	idx := buildTestMapFixture(t)
	cases := []struct {
		target string
		test   string
		path   []string
		depth  int
	}{
		{
			target: testMapPkg + ".indirect", test: "TestViaHelper",
			path:  []string{testMapPkg + ".TestViaHelper", testMapPkg + ".Helper", testMapPkg + ".indirect"},
			depth: 2,
		},
		{
			target: testMapPkg + ".Impl.Run", test: "TestInterface",
			path:  []string{testMapPkg + ".TestInterface", testMapPkg + ".Impl.Run"},
			depth: 1,
		},
		{
			target: testMapPkg + ".Callback", test: "TestFuncValue",
			path:  []string{testMapPkg + ".TestFuncValue", testMapPkg + ".Callback"},
			depth: 1,
		},
		{
			target: testMapPkg + ".TestDirect", test: "TestDirect",
			path:  []string{testMapPkg + ".TestDirect"},
			depth: 0,
		},
	}
	for _, tc := range cases {
		tests, truncated := idx.ReachingTestsWithPaths(tc.target, 0)
		if truncated {
			t.Fatalf("%s unexpectedly truncated", tc.target)
		}
		var found *TestReach
		for i := range tests {
			if tests[i].Name == tc.test {
				found = &tests[i]
			}
		}
		if found == nil {
			t.Fatalf("%s missing test %s: %+v", tc.target, tc.test, tests)
		}
		ids := make([]string, 0, len(found.Path))
		for _, node := range found.Path {
			ids = append(ids, node.ID)
			if node.File == "" || node.Line == 0 {
				t.Fatalf("%s path node lacks file:line: %+v", tc.target, node)
			}
		}
		if !reflect.DeepEqual(ids, tc.path) {
			t.Fatalf("%s path = %v, want %v", tc.target, ids, tc.path)
		}
		if found.Depth != tc.depth || len(found.Path) != tc.depth+1 {
			t.Fatalf("%s depth = %d path len = %d, want %d", tc.target, found.Depth, len(found.Path), tc.depth)
		}
	}

	again, _ := idx.ReachingTestsWithPaths(testMapPkg+".indirect", 0)
	first, _ := idx.ReachingTestsWithPaths(testMapPkg+".indirect", 0)
	if !reflect.DeepEqual(first, again) {
		t.Fatalf("paths are not deterministic:\n%+v\n%+v", first, again)
	}
}

func TestTestReachMapRespectsInterfaceMockFiltering(t *testing.T) {
	idx := buildPortsFixture(t)
	reach, ok := idx.ReachedSymbols("example.com/ports/checkout.TestPay")
	if !ok {
		t.Fatal("TestPay missing from reach map")
	}
	if slices.Contains(reach.Symbols, "example.com/ports/payments.Module.Charge") {
		t.Fatalf("mock-only test claimed production adapter: %v", reach.Symbols)
	}
	for _, want := range []string{
		"example.com/ports/checkout.Service.Pay",
		"example.com/ports/checkout.New",
		"example.com/ports/payments.Version",
	} {
		if !slices.Contains(reach.Symbols, want) {
			t.Fatalf("TestPay missing %s: %v", want, reach.Symbols)
		}
	}
	if slices.ContainsFunc(reach.Symbols, func(id string) bool {
		return idx.Symbols[id] == nil || idx.Symbols[id].IsTest
	}) {
		t.Fatalf("reach map leaked test symbols: %v", reach.Symbols)
	}
}

func TestImpactTestsToRunIsBounded(t *testing.T) {
	symbols := map[string]*Symbol{
		"pkg.Target": {ID: "pkg.Target", Name: "Target", Kind: "func", PkgPath: "pkg", PkgRel: "."},
	}
	callers := make([]string, 0, maxImpactTests+5)
	callees := map[string][]string{"pkg.Target": {}}
	for i := 0; i < maxImpactTests+5; i++ {
		id := "pkg.Test" + string(rune('A'+i/26)) + string(rune('A'+i%26))
		symbols[id] = &Symbol{
			ID: id, Name: "Test" + string(rune('A'+i/26)) + string(rune('A'+i%26)),
			Kind: "func", PkgPath: "pkg", PkgRel: ".", File: "x_test.go", Line: i + 1, IsTest: true,
		}
		callers = append(callers, id)
	}
	idx := &Index{
		Symbols: symbols,
		Callers: map[string][]string{"pkg.Target": callers},
		Callees: callees,
		Packages: map[string]*PkgInfo{
			"pkg": {PkgPath: "pkg", RelPath: ".", TestFiles: 1},
		},
	}
	impact := idx.ImpactBySymbol(symbols["pkg.Target"], 1)
	if len(impact.TestsToRun) != maxImpactTests || !impact.TestsToRunTruncated {
		t.Fatalf("tests_to_run = %d truncated=%v, want %d and truncated", len(impact.TestsToRun), impact.TestsToRunTruncated, maxImpactTests)
	}
	for i := 1; i < len(impact.TestsToRun); i++ {
		if impact.TestsToRun[i-1].Name > impact.TestsToRun[i].Name {
			t.Fatalf("tests_to_run is not sorted: %s before %s", impact.TestsToRun[i-1].Name, impact.TestsToRun[i].Name)
		}
	}
}

func BenchmarkReachingTestsWithPaths(b *testing.B) {
	idx, err := BuildWithOptionsContext(context.Background(), "testdata/sample", BuildOptions{})
	if err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		if _, truncated := idx.ReachingTestsWithPaths(samplePayments+".Service.Charge", 0); truncated {
			b.Fatal("unexpected truncation")
		}
	}
}

func BenchmarkTestReachMapLookup(b *testing.B) {
	idx, err := BuildWithOptionsContext(context.Background(), "testdata/sample", BuildOptions{})
	if err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		reach, ok := idx.ReachedSymbols(samplePayments + ".TestServiceCharge")
		if !ok || len(reach.Symbols) == 0 {
			b.Fatalf("missing reach map entry: %+v", reach)
		}
	}
}
