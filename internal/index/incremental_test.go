package index

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"testing"
)

func writeIncrementalModule(t *testing.T) (root, leafFile string) {
	t.Helper()
	root = t.TempDir()
	writeTagModule(t, root, "example.com/inc", map[string]string{
		"leaf/leaf.go": `package leaf

func Value() int { return 1 }
`,
		"mid/mid.go": `package mid

import "example.com/inc/leaf"

func Use() int { return leaf.Value() + 1 }
`,
		"sibling/sibling.go": `package sibling

func Alone() int { return 7 }
`,
		"sibling2/sibling.go": `package sibling2

func Alone() int { return 8 }
`,
		"sibling3/sibling.go": `package sibling3

func Alone() int { return 9 }
`,
		"sibling4/sibling.go": `package sibling4

func Alone() int { return 10 }
`,
		"sibling5/sibling.go": `package sibling5

func Alone() int { return 11 }
`,
		"cmd/app/main.go": `package main

import "example.com/inc/mid"

func main() { _ = mid.Use() }
`,
		"leaf/leaf_test.go": `package leaf

import "testing"

func TestValue(t *testing.T) {
	if Value() != 1 {
		t.Fatal("bad")
	}
}
`,
	})
	return root, filepath.Join(root, "leaf", "leaf.go")
}

func assertSnapshotsEqual(t *testing.T, want, got *Index) {
	t.Helper()
	if !reflect.DeepEqual(sortedKeys(want.Symbols), sortedKeys(got.Symbols)) {
		t.Fatalf("symbol sets differ: want %d got %d", len(want.Symbols), len(got.Symbols))
	}
	for id, wantSym := range want.Symbols {
		gotSym := got.Symbols[id]
		if gotSym == nil {
			t.Fatalf("missing symbol %s", id)
		}
		if wantSym.Kind != gotSym.Kind || wantSym.File != gotSym.File || wantSym.Line != gotSym.Line ||
			wantSym.Signature != gotSym.Signature || wantSym.IsTest != gotSym.IsTest {
			t.Fatalf("symbol mismatch %s: %+v != %+v", id, wantSym, gotSym)
		}
	}
	if !reflect.DeepEqual(want.XRefs, got.XRefs) {
		t.Fatalf("xrefs differ")
	}
	if !reflect.DeepEqual(want.Callers, got.Callers) || !reflect.DeepEqual(want.Callees, got.Callees) {
		t.Fatalf("call graph differs")
	}
	if !reflect.DeepEqual(want.CallEdgeKinds, got.CallEdgeKinds) {
		t.Fatalf("call edge kinds differ")
	}
	if !reflect.DeepEqual(want.TestCovered, got.TestCovered) {
		t.Fatalf("test coverage differs")
	}
	if !reflect.DeepEqual(want.IfaceImpls, got.IfaceImpls) || !reflect.DeepEqual(want.TypeImpls, got.TypeImpls) {
		t.Fatalf("implementation matrix differs")
	}
	if !reflect.DeepEqual(want.TypeDetails, got.TypeDetails) {
		t.Fatalf("type metadata differs")
	}
	if !reflect.DeepEqual(want.CompositeLiterals, got.CompositeLiterals) {
		t.Fatalf("composite literals differ")
	}
	if !reflect.DeepEqual(want.ImportSites, got.ImportSites) {
		t.Fatalf("import sites differ")
	}
	for id, wantSummary := range want.Summary.ByID {
		gotSummary := got.Summary.ByID[id]
		if gotSummary == nil {
			t.Fatalf("missing summary %s", id)
		}
		if wantSummary.SelfHash != gotSummary.SelfHash || wantSummary.DepHash != gotSummary.DepHash ||
			wantSummary.ContentHash != gotSummary.ContentHash || wantSummary.SigHash != gotSummary.SigHash {
			t.Fatalf("summary hash mismatch %s: %+v != %+v", id, wantSummary, gotSummary)
		}
	}
	if !reflect.DeepEqual(want.TestLoadErrors, got.TestLoadErrors) {
		t.Fatalf("test load errors differ: %v != %v", want.TestLoadErrors, got.TestLoadErrors)
	}
}

func TestIncrementalEquivalence(t *testing.T) {
	root, leafFile := writeIncrementalModule(t)
	prev, err := BuildWithOptionsContext(context.Background(), root, BuildOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(leafFile, []byte("package leaf\n\nfunc Value() int { return 2 }\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	var loaded []string
	incrementalLoadHook = func(paths []string) { loaded = append([]string{}, paths...) }
	defer func() { incrementalLoadHook = nil }()

	incremental, usedIncremental, _, err := BuildIncrementalContext(context.Background(), root, BuildOptions{}, prev, []string{leafFile})
	if err != nil {
		t.Fatal(err)
	}
	if !usedIncremental {
		t.Fatal("expected an incremental rebuild")
	}
	sort.Strings(loaded)
	wantLoaded := []string{"example.com/inc/cmd/app", "example.com/inc/leaf", "example.com/inc/mid"}
	if !reflect.DeepEqual(loaded, wantLoaded) {
		t.Fatalf("loaded packages = %v, want %v", loaded, wantLoaded)
	}

	full, err := BuildWithOptionsContext(context.Background(), root, BuildOptions{})
	if err != nil {
		t.Fatal(err)
	}
	assertSnapshotsEqual(t, full, incremental)
	if incremental.Symbols["example.com/inc/leaf.Value"].Line == 0 {
		t.Fatal("leaf symbol missing after incremental rebuild")
	}
}

func TestIncrementalPackagesMetadata(t *testing.T) {
	root, leafFile := writeIncrementalModule(t)
	prev, err := BuildWithOptionsContext(context.Background(), root, BuildOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if got := prev.IncrementalPackages(); got != nil {
		t.Fatalf("full build incremental packages = %v, want nil", got)
	}
	if err := os.WriteFile(leafFile, []byte("package leaf\n\nfunc Value() int { return 2 }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	incremental, usedIncremental, _, err := BuildIncrementalContext(context.Background(), root, BuildOptions{}, prev, []string{leafFile})
	if err != nil || !usedIncremental {
		t.Fatalf("incremental build used=%v err=%v", usedIncremental, err)
	}
	want := []string{"example.com/inc/cmd/app", "example.com/inc/leaf", "example.com/inc/mid"}
	sort.Strings(want)
	if got := incremental.IncrementalPackages(); !reflect.DeepEqual(got, want) {
		t.Fatalf("incremental packages = %v, want %v", got, want)
	}
	got := incremental.IncrementalPackages()
	got[0] = "mutated"
	if again := incremental.IncrementalPackages(); !reflect.DeepEqual(again, want) {
		t.Fatalf("IncrementalPackages returned mutable internal state: %v", again)
	}
	scope := incremental.IncrementalScopeSymbols()
	if !slices.Contains(scope, "sym:example.com/inc/leaf.Value") || !slices.Contains(scope, "mod:leaf") {
		t.Fatalf("incremental scope missing leaf symbols: %v", scope)
	}
	if slices.Contains(scope, "sym:example.com/inc/sibling.Alone") {
		t.Fatalf("incremental scope includes unaffected sibling: %v", scope)
	}
	added, removed, ok := incremental.IncrementalEdgeChanges()
	if !ok || len(added) != 0 || len(removed) != 0 {
		t.Fatalf("incremental edge delta = added %v removed %v ok %v", added, removed, ok)
	}
	if _, _, ok := prev.IncrementalEdgeChanges(); ok {
		t.Fatal("full build reported an incremental edge delta")
	}
	if err := os.WriteFile(leafFile, []byte("package leaf\n\nfunc Value() int { return helper() }\n\nfunc helper() int { return 2 }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	withEdges, usedIncremental, _, err := BuildIncrementalContext(context.Background(), root, BuildOptions{}, incremental, []string{leafFile})
	if err != nil || !usedIncremental {
		t.Fatalf("edge-changing incremental build used=%v err=%v", usedIncremental, err)
	}
	added, removed, ok = withEdges.IncrementalEdgeChanges()
	if !ok || len(added) != 1 || len(removed) != 0 {
		t.Fatalf("edge-changing delta = added %v removed %v ok %v", added, removed, ok)
	}
	wantEdge := SummaryEdge{SrcID: "sym:example.com/inc/leaf.Value", DstID: "sym:example.com/inc/leaf.helper", Kind: "calls"}
	if added[0] != wantEdge {
		t.Fatalf("added edge = %+v, want %+v", added[0], wantEdge)
	}
	if err := os.WriteFile(filepath.Join(root, "go.mod"), []byte("module example.com/inc\n\ngo 1.23\n\n// touched\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	fallback, used, _, err := BuildIncrementalContext(context.Background(), root, BuildOptions{}, incremental, []string{filepath.Join(root, "go.mod")})
	if err != nil || used {
		t.Fatalf("fallback build used=%v err=%v", used, err)
	}
	if got := fallback.IncrementalPackages(); got != nil {
		t.Fatalf("fallback incremental packages = %v, want nil", got)
	}
}

func TestIncrementalFallsBackForModuleAndPackageChanges(t *testing.T) {
	root, leafFile := writeIncrementalModule(t)
	prev, err := BuildWithOptionsContext(context.Background(), root, BuildOptions{})
	if err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(filepath.Join(root, "go.mod"), []byte("module example.com/inc\n\ngo 1.23\n\n// touched\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, used, _, err := BuildIncrementalContext(context.Background(), root, BuildOptions{}, prev, []string{filepath.Join(root, "go.mod")}); err != nil || used {
		t.Fatalf("go.mod change: used=%v err=%v", used, err)
	}

	fresh, err := BuildWithOptionsContext(context.Background(), root, BuildOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "newpkg"), 0o755); err != nil {
		t.Fatal(err)
	}
	newFile := filepath.Join(root, "newpkg", "new.go")
	if err := os.WriteFile(newFile, []byte("package newpkg\n\nfunc New() {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, used, _, err := BuildIncrementalContext(context.Background(), root, BuildOptions{}, fresh, []string{newFile}); err != nil || used {
		t.Fatalf("new package: used=%v err=%v", used, err)
	}
	_ = leafFile
}

func TestSnapshotIDsTrackIncrementalBase(t *testing.T) {
	root, leafFile := writeIncrementalModule(t)
	prev, err := BuildWithOptionsContext(context.Background(), root, BuildOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if prev.SnapshotID() == "" {
		t.Fatal("full build has no snapshot ID")
	}
	if prev.IncrementalBaseID() != "" {
		t.Fatalf("full build incremental base = %q, want empty", prev.IncrementalBaseID())
	}

	if err := os.WriteFile(leafFile, []byte("package leaf\n\nfunc Value() int { return 2 }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	first, used, _, err := BuildIncrementalContext(context.Background(), root, BuildOptions{}, prev, []string{leafFile})
	if err != nil || !used {
		t.Fatalf("first incremental build used=%v err=%v", used, err)
	}
	if first.SnapshotID() == "" || first.SnapshotID() == prev.SnapshotID() {
		t.Fatalf("incremental snapshot ID = %q, want fresh ID distinct from %q", first.SnapshotID(), prev.SnapshotID())
	}
	if first.IncrementalBaseID() != prev.SnapshotID() {
		t.Fatalf("first incremental base = %q, want %q", first.IncrementalBaseID(), prev.SnapshotID())
	}

	if err := os.WriteFile(leafFile, []byte("package leaf\n\nfunc Value() int { return 3 }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	second, used, _, err := BuildIncrementalContext(context.Background(), root, BuildOptions{}, first, []string{leafFile})
	if err != nil || !used {
		t.Fatalf("second incremental build used=%v err=%v", used, err)
	}
	if second.SnapshotID() == first.SnapshotID() || second.SnapshotID() == prev.SnapshotID() {
		t.Fatalf("second incremental snapshot ID %q is not unique", second.SnapshotID())
	}
	if second.IncrementalBaseID() != first.SnapshotID() {
		t.Fatalf("second incremental base = %q, want %q", second.IncrementalBaseID(), first.SnapshotID())
	}

	full, err := BuildWithOptionsContext(context.Background(), root, BuildOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if full.IncrementalBaseID() != "" {
		t.Fatalf("full build incremental base = %q, want empty", full.IncrementalBaseID())
	}
	if full.SnapshotID() == prev.SnapshotID() || full.SnapshotID() == first.SnapshotID() {
		t.Fatalf("full snapshot ID %q is not unique", full.SnapshotID())
	}
}

func TestIncrementalSyntaxErrorKeepsStoreHealthy(t *testing.T) {
	root, leafFile := writeIncrementalModule(t)
	store := NewStoreWithOptions(root, nil, BuildOptions{})
	store.StartContext(context.Background())
	before, err := store.Wait(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(leafFile, []byte("package leaf\n\nfunc Value() int { return 1 \n"), 0o644); err != nil {
		t.Fatal(err)
	}
	err = store.RebuildContext(context.Background())
	if err == nil {
		t.Fatal("expected a rebuild error for a syntax error")
	}
	store.MarkDirty(leafFile)
	if err := store.rebuild(context.Background(), true); err == nil {
		t.Fatal("expected an incremental rebuild error")
	}
	after, err := store.Wait(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if after != before {
		t.Fatal("store replaced the healthy snapshot after a failed rebuild")
	}
	if store.Status().IndexState != StateError {
		t.Fatalf("state = %s", store.Status().IndexState)
	}

	if err := os.WriteFile(leafFile, []byte("package leaf\n\nfunc Value() int { return 3 }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	store.MarkDirty(leafFile)
	if err := store.rebuild(context.Background(), true); err != nil {
		t.Fatal(err)
	}
	recovered, err := store.Wait(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if recovered.Symbols["example.com/inc/leaf.Value"] == nil {
		t.Fatal("index did not recover after fixing the syntax error")
	}
	if status := store.Status(); status.LastBuildMode != "incremental" {
		t.Fatalf("last_build_mode = %q, want incremental", status.LastBuildMode)
	}
	if err := store.RebuildContext(context.Background()); err != nil {
		t.Fatal(err)
	}
	if status := store.Status(); status.LastBuildMode != "full" {
		t.Fatalf("reindex last_build_mode = %q, want full", status.LastBuildMode)
	}
}
