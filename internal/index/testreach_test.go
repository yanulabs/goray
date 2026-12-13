package index

import (
	"context"
	"reflect"
	"slices"
	"testing"
)

func TestReachingTestsFindsEntriesThroughDirectAndTransitiveEdges(t *testing.T) {
	idx, err := BuildWithOptionsContext(context.Background(), "testdata/sample", BuildOptions{})
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		target string
		want   []string
	}{
		{samplePayments + ".Service.Charge", []string{"TestServiceCharge"}},
		// A type is reached through its methods and fields.
		{samplePayments + ".Service", []string{"TestServiceCharge"}},
		// An interface is reached through concrete implementations.
		{samplePayments + ".Gateway", []string{"TestServiceCharge"}},
		// A changed test entry is itself runnable.
		{samplePayments + ".TestServiceCharge", []string{"TestServiceCharge"}},
	}
	for _, test := range cases {
		got, truncated := idx.ReachingTests(test.target, 0)
		if truncated {
			t.Fatalf("%s: unexpected truncation", test.target)
		}
		names := make([]string, 0, len(got))
		for _, reach := range got {
			names = append(names, reach.Name)
			if reach.Package != "./modules/payments" {
				t.Fatalf("%s package = %q", test.target, reach.Package)
			}
		}
		if !reflect.DeepEqual(names, test.want) {
			t.Fatalf("%s tests = %v, want %v", test.target, names, test.want)
		}
	}

	none, _ := idx.ReachingTests(samplePayments+".unusedHelper", 0)
	if len(none) != 0 {
		t.Fatalf("unused test reach = %+v", none)
	}
	if reach, _ := idx.ReachingTests("missing.Symbol", 0); reach != nil {
		t.Fatalf("missing target reach = %+v", reach)
	}
}

func TestInterfaceImpactUsesResolvedMethodIDs(t *testing.T) {
	idx, err := BuildWithOptionsContext(context.Background(), "testdata/sample", BuildOptions{})
	if err != nil {
		t.Fatal(err)
	}
	iface := idx.Symbols[samplePayments+".Gateway"]
	if iface == nil {
		t.Fatal("Gateway missing")
	}
	impact := idx.ImpactBySymbol(iface, 3)
	if !slices.Contains(impact.TransitiveCallers, sampleBooking+".main") {
		t.Fatalf("interface dispatch caller missing: %+v", impact.TransitiveCallers)
	}
	if !slices.Contains(impact.TransitiveCallers, samplePayments+".TestServiceCharge") {
		t.Fatalf("interface test caller missing: %+v", impact.TransitiveCallers)
	}
}

func TestReachingTestsDepthBoundTruncates(t *testing.T) {
	idx := &Index{
		Symbols: map[string]*Symbol{
			"pkg.target": {ID: "pkg.target", Name: "target", Kind: "func", PkgPath: "pkg", PkgRel: "."},
			"pkg.mid":    {ID: "pkg.mid", Name: "mid", Kind: "func", PkgPath: "pkg", PkgRel: "."},
			"pkg.TestX":  {ID: "pkg.TestX", Name: "TestX", Kind: "func", PkgPath: "pkg", PkgRel: ".", IsTest: true, File: "x_test.go"},
		},
		Callers: map[string][]string{
			"pkg.target": {"pkg.mid"},
			"pkg.mid":    {"pkg.TestX"},
		},
	}
	tests, truncated := idx.ReachingTests("pkg.target", 1)
	if !truncated || len(tests) != 0 {
		t.Fatalf("depth 1 = %+v truncated=%v", tests, truncated)
	}
	tests, truncated = idx.ReachingTests("pkg.target", 2)
	if len(tests) != 1 || tests[0].Name != "TestX" || tests[0].Depth != 2 || truncated {
		t.Fatalf("depth 2 = %+v truncated=%v", tests, truncated)
	}
}
