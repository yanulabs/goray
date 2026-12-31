package index

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func manifestFor(t *testing.T, sym *SummarySymbol) []SummaryDependency {
	t.Helper()
	var deps []SummaryDependency
	if err := json.Unmarshal([]byte(sym.DepManifest), &deps); err != nil {
		t.Fatalf("%s manifest %q: %v", sym.ID, sym.DepManifest, err)
	}
	return deps
}

func findManifestDep(t *testing.T, deps []SummaryDependency, id, edgeKind, member string) SummaryDependency {
	t.Helper()
	for _, dep := range deps {
		if dep.ID == id && dep.EdgeKind == edgeKind && dep.Member == member {
			return dep
		}
	}
	t.Fatalf("manifest missing %s %s %s: %+v", id, edgeKind, member, deps)
	return SummaryDependency{}
}

func TestSummaryBehaviorHashMarksCallersAndStaysStable(t *testing.T) {
	baseFiles := map[string]string{
		"a/a.go": `package a

func Leaf() error { return nil }

func Caller() { _ = Leaf() }

func Outer() { Caller() }

func Unrelated() int { return 1 }
`,
	}
	changedFiles := map[string]string{
		"a/a.go": `package a

import "os"

func Leaf() error { return os.WriteFile("x", nil, 0o644) }

func Caller() { _ = Leaf() }

func Outer() { Caller() }

func Unrelated() int { return 1 }
`,
	}

	idx, dir := buildTestModule(t, baseFiles)
	// Hash stability across runs, directories, and map iteration order.
	idxSameDir, err := BuildWithOptionsContext(context.Background(), dir, BuildOptions{})
	if err != nil {
		t.Fatal(err)
	}
	otherDir := t.TempDir()
	writeModule(t, otherDir, baseFiles)
	idxOtherDir, err := BuildWithOptionsContext(context.Background(), otherDir, BuildOptions{})
	if err != nil {
		t.Fatal(err)
	}
	for _, other := range []*Index{idxSameDir, idxOtherDir} {
		for id, want := range idx.Summary.ByID {
			got := other.Summary.ByID[id]
			if got == nil {
				t.Fatalf("missing summary %s", id)
			}
			if got.SigHash != want.SigHash || got.SelfHash != want.SelfHash ||
				got.DepHash != want.DepHash || got.ContentHash != want.ContentHash ||
				got.DepManifest != want.DepManifest {
				t.Fatalf("hash instability for %s:\nwant %+v\ngot  %+v", id, *want, *got)
			}
		}
	}

	leafID := "sym:example.com/sig/a.Leaf"
	callerID := "sym:example.com/sig/a.Caller"
	outerID := "sym:example.com/sig/a.Outer"
	unrelatedID := "sym:example.com/sig/a.Unrelated"
	leafBefore := *summaryOf(t, idx, leafID)
	callerBefore := *summaryOf(t, idx, callerID)
	outerBefore := *summaryOf(t, idx, outerID)
	unrelatedBefore := *summaryOf(t, idx, unrelatedID)
	if dep := findManifestDep(t, manifestFor(t, &callerBefore), leafID, "direct", ""); dep.Behavior != EffectNone || dep.Kind != "func" {
		t.Fatalf("caller behavior dependency = %+v", dep)
	}

	// A body edit that does not change behavior leaves callers synced.
	writeModule(t, dir, map[string]string{
		"a/a.go": `package a

func Leaf() error { if false { return nil }; return nil }

func Caller() { _ = Leaf() }

func Outer() { Caller() }

func Unrelated() int { return 1 }
`,
	})
	idx, err = BuildWithOptionsContext(context.Background(), dir, BuildOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if got := summaryOf(t, idx, callerID); got.DepHash != callerBefore.DepHash {
		t.Fatal("pure body edit changed caller behavior dependency hash")
	}

	// Starting file I/O changes the callee's behavior component and cascades
	// through direct callees without changing the callee signature.
	writeModule(t, dir, changedFiles)
	idx, err = BuildWithOptionsContext(context.Background(), dir, BuildOptions{})
	if err != nil {
		t.Fatal(err)
	}
	leafAfter := summaryOf(t, idx, leafID)
	callerAfter := summaryOf(t, idx, callerID)
	outerAfter := summaryOf(t, idx, outerID)
	unrelatedAfter := summaryOf(t, idx, unrelatedID)
	if leafAfter.SigHash != leafBefore.SigHash {
		t.Fatal("fixture unexpectedly changed Leaf signature")
	}
	if leafAfter.SelfHash == leafBefore.SelfHash {
		t.Fatal("Leaf behavior edit did not change self hash")
	}
	if callerAfter.DepHash == callerBefore.DepHash || callerAfter.ContentHash == callerBefore.ContentHash {
		t.Fatal("behavior change did not invalidate direct caller dep hash")
	}
	if outerAfter.DepHash == outerBefore.DepHash || outerAfter.ContentHash == outerBefore.ContentHash {
		t.Fatal("behavior change did not propagate to transitive caller")
	}
	if unrelatedAfter.ContentHash != unrelatedBefore.ContentHash || unrelatedAfter.DepHash != unrelatedBefore.DepHash {
		t.Fatal("unrelated function was invalidated by behavior change")
	}
	if dep := findManifestDep(t, manifestFor(t, callerAfter), leafID, "direct", ""); dep.Behavior != EffectFSIO {
		t.Fatalf("caller behavior dependency = %+v, want fs_io", dep)
	}
	if dep := findManifestDep(t, manifestFor(t, outerAfter), callerID, "direct", ""); dep.Behavior != EffectFSIO {
		t.Fatalf("outer behavior dependency = %+v, want fs_io", dep)
	}
}

func TestSummaryBehaviorFingerprintsDeterministicPastDepthLimit(t *testing.T) {
	const chainLen = 12 // longer than summaryBehaviorDepth (8)
	callees := make(map[string][]string, chainLen)
	for i := 0; i < chainLen; i++ {
		callees[fmt.Sprintf("f%d", i)] = []string{fmt.Sprintf("f%d", i+1)}
	}
	idx := &Index{
		Callees:       callees,
		CallEdgeKinds: map[string]CallEdge{},
		DirectEffects: map[string][]EffectEvidence{
			fmt.Sprintf("f%d", chainLen): {{Effect: EffectFSIO}},
		},
	}
	s := &summaryBuild{b: &builder{idx: idx}}
	baseline := s.behaviorFingerprints()
	for i := 0; i <= chainLen; i++ {
		id := fmt.Sprintf("f%d", i)
		want := EffectNone
		if chainLen-i <= summaryBehaviorDepth {
			want = EffectFSIO
		}
		if got := baseline[id]; got != want {
			t.Fatalf("baseline fingerprint for %s = %q, want %q", id, got, want)
		}
	}
	for run := 0; run < 250; run++ {
		got := s.behaviorFingerprints()
		if !reflect.DeepEqual(got, baseline) {
			t.Fatalf("run %d produced non-deterministic fingerprints:\n got %v\nwant %v", run, got, baseline)
		}
	}
}

func TestSummaryInterfaceDispatchHashIgnoresImplementationChurn(t *testing.T) {
	files := map[string]string{
		"ports/ports.go": `package ports

type Greeter interface { Greet(x int) string }
`,
		"checkout/checkout.go": `package checkout

import "example.com/sig/ports"

func Call(g ports.Greeter) string { return g.Greet(1) }
`,
		"impl1/impl1.go": `package impl1

type One struct{}

func (One) Greet(x int) string { return "one" }
`,
	}
	idx, dir := buildTestModule(t, files)
	callerID := "sym:example.com/sig/checkout.Call"
	ifaceID := "sym:example.com/sig/ports.Greeter"
	callerBefore := *summaryOf(t, idx, callerID)
	otherDir := t.TempDir()
	writeModule(t, otherDir, files)
	otherIdx, err := BuildWithOptionsContext(context.Background(), otherDir, BuildOptions{})
	if err != nil {
		t.Fatal(err)
	}
	otherCaller := summaryOf(t, otherIdx, callerID)
	if otherCaller.DepHash != callerBefore.DepHash || otherCaller.DepManifest != callerBefore.DepManifest {
		t.Fatal("interface dispatch dependency hash is not stable across directories")
	}
	depBefore := findManifestDep(t, manifestFor(t, &callerBefore), ifaceID, "interface_dispatch", "Greet")
	if depBefore.SignatureHash == "" || depBefore.ImplementationSetHash == "" {
		t.Fatalf("dispatch dependency incomplete: %+v", depBefore)
	}

	// Adding an implementation must not change the caller's dep hash, but must
	// change the advisory implementation-set fingerprint.
	writeModule(t, dir, map[string]string{
		"impl2/impl2.go": `package impl2

type Two struct{}

func (Two) Greet(x int) string { return "two" }
`,
	})
	idx, err = BuildWithOptionsContext(context.Background(), dir, BuildOptions{})
	if err != nil {
		t.Fatal(err)
	}
	callerAfterAdd := summaryOf(t, idx, callerID)
	if callerAfterAdd.DepHash != callerBefore.DepHash || callerAfterAdd.ContentHash != callerBefore.ContentHash {
		t.Fatal("adding an interface implementation marked every caller stale")
	}
	depAfterAdd := findManifestDep(t, manifestFor(t, callerAfterAdd), ifaceID, "interface_dispatch", "Greet")
	if depAfterAdd.SignatureHash != depBefore.SignatureHash {
		t.Fatalf("interface method signature hash changed: %+v -> %+v", depBefore, depAfterAdd)
	}
	if depAfterAdd.ImplementationSetHash == depBefore.ImplementationSetHash {
		t.Fatal("implementation-set fingerprint did not track added implementation")
	}

	// Removing the implementation restores the original implementation set while
	// keeping the caller's dep hash identical.
	if err := os.Remove(filepath.Join(dir, "impl2", "impl2.go")); err != nil {
		t.Fatal(err)
	}
	idx, err = BuildWithOptionsContext(context.Background(), dir, BuildOptions{})
	if err != nil {
		t.Fatal(err)
	}
	callerAfterRemove := summaryOf(t, idx, callerID)
	if callerAfterRemove.DepHash != callerBefore.DepHash {
		t.Fatal("removing an interface implementation marked every caller stale")
	}
	depAfterRemove := findManifestDep(t, manifestFor(t, callerAfterRemove), ifaceID, "interface_dispatch", "Greet")
	if depAfterRemove.ImplementationSetHash != depBefore.ImplementationSetHash {
		t.Fatalf("implementation-set fingerprint did not return to baseline: %+v != %+v", depAfterRemove, depBefore)
	}
}

func TestSummaryInterfaceDispatchZeroToFirstImplementation(t *testing.T) {
	dir := t.TempDir()
	writeModule(t, dir, map[string]string{
		"ports/ports.go": `package ports

type Greeter interface { Greet() string }
`,
		"checkout/checkout.go": `package checkout

import "example.com/sig/ports"

func Call(g ports.Greeter) string { return g.Greet() }
`,
	})
	idx, err := BuildWithOptionsContext(context.Background(), dir, BuildOptions{})
	if err != nil {
		t.Fatal(err)
	}
	callerID := "sym:example.com/sig/checkout.Call"
	before := *summaryOf(t, idx, callerID)

	writeModule(t, dir, map[string]string{
		"impl/impl.go": `package impl

type One struct{}

func (One) Greet() string { return "one" }
`,
	})
	idx, err = BuildWithOptionsContext(context.Background(), dir, BuildOptions{})
	if err != nil {
		t.Fatal(err)
	}
	after := summaryOf(t, idx, callerID)
	if after.DepHash != before.DepHash {
		t.Fatal("first interface implementation changed caller dep hash")
	}
	if before.DepManifest == after.DepManifest {
		t.Fatal("implementation-set manifest did not change for zero-to-one implementation")
	}
}
