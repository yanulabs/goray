package index

import (
	"context"
	"testing"
)

func buildReachabilityFixture(t *testing.T) *Index {
	t.Helper()
	dir := writeGoModule(t, map[string]string{
		"go.mod": "module example.com/reach\n\ngo 1.23\n",
		"cmd/app/main.go": `package main

import "example.com/reach/internal/lib"

func main() { lib.Used() }
`,
		"internal/lib/lib.go": `package lib

type UsedStruct struct {
	UsedField   int
	UnusedField int
}

type UnusedStruct struct{ Hidden int }

var unusedVar = 1

const unusedConst = 2

func Used() UsedStruct { return UsedStruct{UsedField: 1} }

func MutualA() { MutualB() }

func MutualB() { MutualA() }

func Orphan() {}

func OnlyFromTest() {}
`,
		"internal/lib/lib_test.go": `package lib

import "testing"

func TestOnlyFromTest(t *testing.T) { OnlyFromTest() }
`,
	})
	idx, err := BuildWithOptionsContext(context.Background(), dir, BuildOptions{})
	if err != nil {
		t.Fatal(err)
	}
	return idx
}

func deadNameSet(syms []*Symbol) map[string]bool {
	names := make(map[string]bool, len(syms))
	for _, sym := range syms {
		names[sym.Name] = true
	}
	return names
}

func TestDeadCodeUnreferencedKeepsMutualClusterLive(t *testing.T) {
	idx := buildReachabilityFixture(t)
	dead := deadNameSet(idx.DeadCode(DeadCodeOptions{}))
	if !dead["Orphan"] {
		t.Fatalf("Orphan not reported dead (unreferenced): %v", dead)
	}
	if dead["MutualA"] || dead["MutualB"] {
		t.Fatalf("mutual cluster reported dead in unreferenced mode: %v", dead)
	}
	if dead["Used"] || dead["main"] {
		t.Fatalf("reachable symbols reported dead: %v", dead)
	}
}

func TestDeadCodeUnreachableReportsMutualCluster(t *testing.T) {
	idx := buildReachabilityFixture(t)
	dead := deadNameSet(idx.DeadCode(DeadCodeOptions{Mode: DeadCodeUnreachable}))
	if !dead["MutualA"] || !dead["MutualB"] {
		t.Fatalf("mutual cluster not reported unreachable: %v", dead)
	}
	if !dead["Orphan"] {
		t.Fatalf("Orphan not reported unreachable: %v", dead)
	}
	if dead["Used"] || dead["main"] {
		t.Fatalf("reachable symbols reported unreachable: %v", dead)
	}
	if dead["OnlyFromTest"] {
		t.Fatalf("test-reachable symbol reported unreachable with tests as roots: %v", dead)
	}

	deadNoTests := deadNameSet(idx.DeadCode(DeadCodeOptions{Mode: DeadCodeUnreachable, IgnoreTestRefs: true}))
	if !deadNoTests["OnlyFromTest"] {
		t.Fatalf("OnlyFromTest not reported when test refs ignored: %v", deadNoTests)
	}
}

func TestDeadCodeUnreachableKinds(t *testing.T) {
	idx := buildReachabilityFixture(t)
	dead := deadNameSet(idx.DeadCode(DeadCodeOptions{
		Mode:  DeadCodeUnreachable,
		Kinds: []string{"type", "struct", "var", "const", "field"},
	}))
	for _, want := range []string{"UnusedStruct", "unusedVar", "unusedConst", "UnusedField"} {
		if !dead[want] {
			t.Fatalf("%s not reported dead with kinds filter: %v", want, dead)
		}
	}
	for _, name := range []string{"UsedStruct", "UsedField", "main", "Used"} {
		if dead[name] {
			t.Fatalf("%s reported dead with kinds filter: %v", name, dead)
		}
	}
	// Default kinds stay func/method even in unreachable mode.
	def := deadNameSet(idx.DeadCode(DeadCodeOptions{Mode: DeadCodeUnreachable}))
	if def["UnusedStruct"] || def["unusedVar"] {
		t.Fatalf("default kinds leaked type/var candidates: %v", def)
	}
}
