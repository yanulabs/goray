package index

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"golang.org/x/tools/go/packages"
)

func partialFixtureFiles() map[string]string {
	return map[string]string{
		"good/good.go": "package good\n\nfunc Good() int { return 1 }\n",
		// Keep the signature valid so importers can type-check: the broken body
		// still makes the package unavailable, and reverse importers must be
		// excluded by dependency analysis rather than their own errors.
		"broken/broken.go": "package broken\n\nfunc Broken() int { return \"not an int\" }\n",
		"use/use.go": `package use

import "example.com/partial/broken"

func Use() int { return broken.Broken() }
`,
		"cmd/app/main.go": `package main

import (
	"example.com/partial/good"
	"example.com/partial/use"
)

func main() { _ = good.Good(); _ = use.Use() }
`,
	}
}

func TestPartialBuildExcludesBrokenPackagesAndReverseImporters(t *testing.T) {
	root := t.TempDir()
	files := partialFixtureFiles()
	writeTagModule(t, root, "example.com/partial", files)

	_, err := BuildWithOptionsContext(context.Background(), root, BuildOptions{})
	var loadErr *LoadError
	if !errors.As(err, &loadErr) {
		t.Fatalf("strict build error = %v, want *LoadError", err)
	}
	if len(loadErr.Diagnostics) == 0 {
		t.Fatal("strict build did not report diagnostics")
	}

	idx, err := BuildWithOptionsContext(context.Background(), root, BuildOptions{Partial: true})
	if err != nil {
		t.Fatalf("partial build: %v", err)
	}
	if !idx.Partial {
		t.Fatal("index is not marked partial")
	}
	wantExcluded := []string{
		"example.com/partial/broken",
		"example.com/partial/cmd/app",
		"example.com/partial/use",
	}
	if !slices.Equal(idx.ExcludedPackages, wantExcluded) {
		t.Fatalf("excluded packages = %v, want %v", idx.ExcludedPackages, wantExcluded)
	}
	if idx.Symbols["example.com/partial/good.Good"] == nil {
		t.Fatal("healthy package missing from partial index")
	}
	for _, path := range wantExcluded {
		if idx.Packages[path] != nil {
			t.Fatalf("excluded package %s leaked into the index", path)
		}
		if idx.Symbols[path+".Broken"] != nil || idx.Symbols[path+".Use"] != nil {
			t.Fatalf("excluded package %s leaked symbols into the index", path)
		}
	}
	if len(idx.LoadErrors) == 0 {
		t.Fatal("partial index did not retain legacy load errors")
	}
	diagnosed := map[string]bool{}
	for _, diagnostic := range idx.Diagnostics {
		diagnosed[diagnostic.Package] = true
	}
	for _, path := range wantExcluded {
		if !diagnosed[path] {
			t.Fatalf("no diagnostic explains excluded package %s: %+v", path, idx.Diagnostics)
		}
	}
	var rootReason bool
	for _, diagnostic := range idx.Diagnostics {
		if diagnostic.Package == "example.com/partial/broken" && strings.Contains(diagnostic.Message, "cannot use") {
			rootReason = true
		}
	}
	if !rootReason {
		t.Fatalf("root failure diagnostic missing: %+v", idx.Diagnostics)
	}
}

func TestFilterPartialPackagesExcludesTransitiveImporters(t *testing.T) {
	broken := &packages.Package{
		PkgPath: "example.com/partial/broken",
		Errors:  []packages.Error{{Msg: "boom", Kind: packages.TypeError}},
	}
	use := &packages.Package{
		PkgPath: "example.com/partial/use",
		Imports: map[string]*packages.Package{"example.com/partial/broken": broken},
	}
	app := &packages.Package{
		PkgPath: "example.com/partial/app",
		Imports: map[string]*packages.Package{"example.com/partial/use": use},
	}
	good := &packages.Package{PkgPath: "example.com/partial/good"}

	result := filterPartialPackages("/repo", []*packages.Package{broken, use, app, good}, nil)
	want := []string{
		"example.com/partial/app",
		"example.com/partial/broken",
		"example.com/partial/use",
	}
	if !slices.Equal(result.excluded, want) {
		t.Fatalf("excluded = %v, want %v", result.excluded, want)
	}
	if len(result.packages) != 1 || result.packages[0].PkgPath != "example.com/partial/good" {
		t.Fatalf("kept packages = %+v", result.packages)
	}
	for _, path := range []string{"example.com/partial/use", "example.com/partial/app"} {
		var found bool
		for _, diagnostic := range result.diagnostics {
			if diagnostic.Package == path && strings.Contains(diagnostic.Message, "imports unavailable package") {
				found = true
			}
		}
		if !found {
			t.Fatalf("importer %s diagnostic missing: %+v", path, result.diagnostics)
		}
	}
}

func TestPartialBuildFailsWhenEveryProductionPackageIsBroken(t *testing.T) {
	root := t.TempDir()
	writeTagModule(t, root, "example.com/allbroken", map[string]string{
		"a/a.go": "package a\n\nfunc Broken( {\n",
	})
	_, err := BuildWithOptionsContext(context.Background(), root, BuildOptions{Partial: true})
	var loadErr *LoadError
	if !errors.As(err, &loadErr) {
		t.Fatalf("all-broken partial build error = %v, want *LoadError", err)
	}
}

func TestStoreTransitionsBetweenPartialAndReady(t *testing.T) {
	root := t.TempDir()
	files := partialFixtureFiles()
	writeTagModule(t, root, "example.com/partial", files)

	store := NewStoreWithOptions(root, nil, BuildOptions{Partial: true})
	store.StartContext(context.Background())
	idx, err := store.Wait(context.Background())
	if err != nil {
		t.Fatalf("partial store wait: %v", err)
	}
	if !idx.Partial || store.State() != StatePartial {
		t.Fatalf("partial state = %s idx.Partial=%v", store.State(), idx.Partial)
	}
	status := store.Status()
	if !status.Partial || status.IndexState != StatePartial || len(status.ExcludedPackages) == 0 {
		t.Fatalf("partial status = %+v", status)
	}
	if len(store.Diagnostics()) == 0 {
		t.Fatal("partial store diagnostics are empty")
	}

	// A watched edit in an excluded package forces a full rebuild instead of
	// merging against the partial package set.
	writeTagModule(t, root, "example.com/partial", map[string]string{
		"good/good.go": "package good\n\nfunc Good() int { return 2 }\n",
	})
	store.MarkDirty(root + "/good/good.go")
	if err := store.rebuild(context.Background(), true); err != nil {
		t.Fatal(err)
	}
	if store.State() != StatePartial {
		t.Fatalf("partial state after unrelated edit = %s", store.State())
	}

	// Fixing the broken package and its importers clears the partial marker and
	// the exclusion diagnostics.
	writeTagModule(t, root, "example.com/partial", map[string]string{
		"good/good.go":     "package good\n\nfunc Good() int { return 2 }\n",
		"broken/broken.go": "package broken\n\nfunc Broken() int { return 2 }\n",
	})
	if err := store.RebuildContext(context.Background()); err != nil {
		t.Fatalf("healthy rebuild: %v", err)
	}
	ready, err := store.Wait(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if ready.Partial || len(ready.ExcludedPackages) != 0 {
		t.Fatalf("healthy rebuild stayed partial: %+v", ready.ExcludedPackages)
	}
	if store.State() != StateReady {
		t.Fatalf("healthy state = %s", store.State())
	}
	if status := store.Status(); status.Partial || len(status.ExcludedPackages) != 0 {
		t.Fatalf("healthy status = %+v", status)
	}
	if len(store.Diagnostics()) != 0 {
		t.Fatalf("diagnostics after healthy rebuild = %+v", store.Diagnostics())
	}
	if ready.Symbols["example.com/partial/broken.Broken"] == nil {
		t.Fatal("recovered package missing from healthy index")
	}
}
