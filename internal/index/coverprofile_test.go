package index

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
)

const coverProfileFixtureSource = `package pkg

func Executed() int {
	if true {
		return 1
	}
	return 0
}

func Partial(flag bool) int {
	if flag {
		return 1
	}
	return 0
}

func StaticCoveredButNotExecuted() int {
	return 2
}

func Untouched() int {
	return 3
}

type T struct{ N int }

func (t *T) Method() int {
	return t.N
}
`

const coverProfileFixtureTest = `package pkg

import "testing"

func TestExecuted(t *testing.T) { _ = Executed() }
func TestPartial(t *testing.T) { _ = Partial(true) }
func TestStaticCoveredButNotExecuted(t *testing.T) { _ = StaticCoveredButNotExecuted() }
func TestMethod(t *testing.T) { _ = (&T{N: 1}).Method() }
`

func coverLineOf(t *testing.T, source, needle string) int {
	t.Helper()
	for i, line := range strings.Split(source, "\n") {
		if strings.Contains(line, needle) {
			return i + 1
		}
	}
	t.Fatalf("line containing %q not found", needle)
	return 0
}

func coverFixtureModule(t *testing.T) string {
	t.Helper()
	return writeGoModule(t, map[string]string{
		"go.mod":          "module example.com/cov\n\ngo 1.23\n",
		"pkg/pkg.go":      coverProfileFixtureSource,
		"pkg/pkg_test.go": coverProfileFixtureTest,
	})
}

func writeCoverProfileFile(t *testing.T, name, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestParseCoverProfileModesAndMapping(t *testing.T) {
	src := coverProfileFixtureSource
	partialStart := coverLineOf(t, src, "func Partial")
	partialLast := partialStart + 4
	staticLine := coverLineOf(t, src, "return 2")
	methodLine := coverLineOf(t, src, "return t.N")

	// Since "return 1" occurs in both Executed and Partial, derive the first
	// and second occurrences explicitly.
	returnOnes := []int{}
	for i, line := range strings.Split(src, "\n") {
		if strings.Contains(line, "return 1") {
			returnOnes = append(returnOnes, i+1)
		}
	}
	if len(returnOnes) != 2 {
		t.Fatalf("return 1 lines = %v", returnOnes)
	}
	execLine := returnOnes[0]
	partialReturn := returnOnes[1]
	if partialStart >= partialReturn || !strings.Contains(strings.Split(src, "\n")[partialLast-1], "return 0") {
		t.Fatalf("partial lines = start %d return %d last %d", partialStart, partialReturn, partialLast)
	}

	profileBody := func(mode string) string {
		return "mode: " + mode + "\n" +
			"example.com/cov/pkg/pkg.go:" + strconv.Itoa(execLine) + ".2," + strconv.Itoa(execLine) + ".10 1 1\n" +
			"example.com/cov/pkg/pkg.go:" + strconv.Itoa(execLine+2) + ".2," + strconv.Itoa(execLine+4) + ".3 1 1\n" +
			"example.com/cov/pkg/pkg.go:" + strconv.Itoa(partialReturn) + ".2," + strconv.Itoa(partialReturn) + ".10 1 1\n" +
			"example.com/cov/pkg/pkg.go:" + strconv.Itoa(partialLast) + ".2," + strconv.Itoa(partialLast) + ".10 1 0\n" +
			"example.com/cov/pkg/pkg.go:" + strconv.Itoa(staticLine) + ".2," + strconv.Itoa(staticLine) + ".10 2 0\n" +
			"example.com/cov/pkg/pkg.go:" + strconv.Itoa(methodLine) + ".2," + strconv.Itoa(methodLine) + ".12 1 1\n"
	}

	for _, mode := range []string{CoverModeSet, CoverModeCount, CoverModeAtomic} {
		t.Run(mode, func(t *testing.T) {
			dir := coverFixtureModule(t)
			profile := writeCoverProfileFile(t, "cover.out", profileBody(mode))
			idx, err := BuildWithOptionsContext(context.Background(), dir, BuildOptions{CoverProfile: profile})
			if err != nil {
				t.Fatal(err)
			}
			if !idx.HasCoverage() || idx.Coverage.Mode != mode {
				t.Fatalf("coverage mode = %+v", idx.Coverage)
			}
			if len(idx.CoverageWarnings) != 0 {
				t.Fatalf("unexpected warnings: %v", idx.CoverageWarnings)
			}
			prefix := "example.com/cov/pkg."
			executed, ok := idx.CoverageForSymbol(prefix + "Executed")
			if !ok || !executed.Executed || executed.CoveragePct != 100 || executed.Statements != 2 || executed.CoveredStatements != 2 {
				t.Fatalf("Executed coverage = %+v (ok=%v)", executed, ok)
			}
			partial, _ := idx.CoverageForSymbol(prefix + "Partial")
			if !partial.Executed || partial.CoveragePct != 50 || partial.Statements != 2 || partial.CoveredStatements != 1 {
				t.Fatalf("Partial coverage = %+v", partial)
			}
			static, _ := idx.CoverageForSymbol(prefix + "StaticCoveredButNotExecuted")
			if static.Executed || static.CoveragePct != 0 || static.Statements != 2 || static.CoveredStatements != 0 {
				t.Fatalf("StaticCoveredButNotExecuted coverage = %+v", static)
			}
			untouched, _ := idx.CoverageForSymbol(prefix + "Untouched")
			if untouched.Executed || untouched.CoveragePct != 0 {
				t.Fatalf("Untouched coverage = %+v", untouched)
			}
			method, _ := idx.CoverageForSymbol(prefix + "T.Method")
			if !method.Executed || method.CoveragePct != 100 {
				t.Fatalf("T.Method coverage = %+v", method)
			}
			if !idx.TestCovered[prefix+"StaticCoveredButNotExecuted"] {
				t.Fatal("static test reachability was not preserved")
			}
			if idx.TestCovered[prefix+"Untouched"] {
				t.Fatal("Untouched should not be statically test-covered")
			}
		})
	}
}

func TestCoverageMergeMultipleProfilesAndPackages(t *testing.T) {
	dir := writeGoModule(t, map[string]string{
		"go.mod": "module example.com/mergecov\n\ngo 1.23\n",
		"a/a.go": "package a\n\nfunc A() int {\n\treturn 1\n}\n",
		"b/b.go": "package b\n\nimport \"example.com/mergecov/a\"\n\nfunc B() int {\n\treturn a.A()\n}\n",
	})
	srcA := "package a\n\nfunc A() int {\n\treturn 1\n}\n"
	srcB := "package b\n\nimport \"example.com/mergecov/a\"\n\nfunc B() int {\n\treturn a.A()\n}\n"
	lineA := coverLineOf(t, srcA, "return 1")
	lineB := coverLineOf(t, srcB, "return a.A()")
	first := writeCoverProfileFile(t, "first.out",
		"mode: set\n"+
			"example.com/mergecov/a/a.go:"+strconv.Itoa(lineA)+".2,"+strconv.Itoa(lineA)+".10 1 0\n"+
			"example.com/mergecov/b/b.go:"+strconv.Itoa(lineB)+".2,"+strconv.Itoa(lineB)+".15 1 1\n")
	second := writeCoverProfileFile(t, "second.out",
		"mode: set\n"+
			"example.com/mergecov/a/a.go:"+strconv.Itoa(lineA)+".2,"+strconv.Itoa(lineA)+".10 1 2\n")

	idx, err := BuildWithOptionsContext(context.Background(), dir, BuildOptions{CoverProfiles: []string{first, second}})
	if err != nil {
		t.Fatal(err)
	}
	if idx.Coverage == nil || len(idx.CoverageWarnings) != 0 {
		t.Fatalf("coverage=%+v warnings=%v", idx.Coverage, idx.CoverageWarnings)
	}
	aCov, _ := idx.CoverageForSymbol("example.com/mergecov/a.A")
	if !aCov.Executed || aCov.Statements != 1 || aCov.CoveredStatements != 1 {
		t.Fatalf("merged A coverage = %+v", aCov)
	}
	bCov, _ := idx.CoverageForSymbol("example.com/mergecov/b.B")
	if !bCov.Executed || bCov.CoveragePct != 100 {
		t.Fatalf("B coverage = %+v", bCov)
	}
	if !strings.Contains(strings.Join(idx.Coverage.Profiles, ","), "first.out") ||
		!strings.Contains(strings.Join(idx.Coverage.Profiles, ","), "second.out") {
		t.Fatalf("profiles = %v", idx.Coverage.Profiles)
	}
}

func TestMergeCoverBlockSemantics(t *testing.T) {
	countBlock := &mergedCoverBlock{coverBlock: coverBlock{Mode: CoverModeCount, Count: 2, NumStmt: 1}}
	mergeCoverBlock(countBlock, coverBlock{Mode: CoverModeCount, Count: 3, NumStmt: 1})
	if countBlock.Count != 5 || countBlock.NumStmt != 1 {
		t.Fatalf("count merge = %+v", countBlock)
	}
	atomicBlock := &mergedCoverBlock{coverBlock: coverBlock{Mode: CoverModeAtomic, Count: 4, NumStmt: 2}}
	mergeCoverBlock(atomicBlock, coverBlock{Mode: CoverModeAtomic, Count: 1, NumStmt: 2})
	if atomicBlock.Count != 5 {
		t.Fatalf("atomic merge = %+v", atomicBlock)
	}
	setBlock := &mergedCoverBlock{coverBlock: coverBlock{Mode: CoverModeSet, Count: 0, NumStmt: 1}}
	mergeCoverBlock(setBlock, coverBlock{Mode: CoverModeSet, Count: 1, NumStmt: 1})
	mergeCoverBlock(setBlock, coverBlock{Mode: CoverModeSet, Count: 1, NumStmt: 1})
	if setBlock.Count != 1 {
		t.Fatalf("set merge should OR counts = %+v", setBlock)
	}
}

func TestCoverProfilePathFormsAndCopyIsolation(t *testing.T) {
	src := coverProfileFixtureSource
	dir := coverFixtureModule(t)
	line := coverLineOf(t, src, "return 2")
	absSource := filepath.Join(dir, "pkg", "pkg.go")
	profiles := map[string]string{
		"import path": "mode: set\nexample.com/cov/pkg/pkg.go:" + strconv.Itoa(line) + ".1," + strconv.Itoa(line) + ".9 1 1\n",
		"relative":    "mode: set\npkg/pkg.go:" + strconv.Itoa(line) + ".1," + strconv.Itoa(line) + ".9 1 1\n",
		"absolute":    "mode: set\n" + filepath.ToSlash(absSource) + ":" + strconv.Itoa(line) + ".1," + strconv.Itoa(line) + ".9 1 1\n",
	}
	for name, body := range profiles {
		t.Run(name, func(t *testing.T) {
			profile := writeCoverProfileFile(t, "cover.out", body)
			base, err := BuildWithOptionsContext(context.Background(), dir, BuildOptions{})
			if err != nil {
				t.Fatal(err)
			}
			withCoverage := base.WithCoverProfile(profile)
			if withCoverage == base || base.HasCoverage() || !withCoverage.HasCoverage() {
				t.Fatalf("copy isolation failed: base=%v copy=%v", base.HasCoverage(), withCoverage.HasCoverage())
			}
			cov, _ := withCoverage.CoverageForSymbol("example.com/cov/pkg.StaticCoveredButNotExecuted")
			if !cov.Executed || cov.CoveragePct != 100 {
				t.Fatalf("coverage = %+v", cov)
			}
			if len(withCoverage.CoverageWarnings) != 0 {
				t.Fatalf("warnings = %v", withCoverage.CoverageWarnings)
			}
		})
	}
}

func TestCoverProfilePathValidationAndRootResolution(t *testing.T) {
	dir := coverFixtureModule(t)
	line := coverLineOf(t, coverProfileFixtureSource, "return 2")
	body := "mode: set\n" +
		"example.com/cov/pkg/pkg.go:" + strconv.Itoa(line) + ".1," + strconv.Itoa(line) + ".9 1 1\n"
	if err := os.WriteFile(filepath.Join(dir, "cover.out"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}

	// Relative profile paths resolve against the indexed module root, even
	// when the process working directory is elsewhere.
	idx, err := BuildWithOptionsContext(context.Background(), dir, BuildOptions{CoverProfile: "cover.out"})
	if err != nil {
		t.Fatal(err)
	}
	if !idx.HasCoverage() || len(idx.CoverageWarnings) != 0 {
		t.Fatalf("relative root profile coverage=%+v warnings=%v", idx.Coverage, idx.CoverageWarnings)
	}
	cov, _ := idx.CoverageForSymbol("example.com/cov/pkg.StaticCoveredButNotExecuted")
	if !cov.Executed || cov.CoveragePct != 100 {
		t.Fatalf("relative root profile mapping = %+v", cov)
	}

	// Absolute profile paths remain accepted, including paths that need
	// lexical cleaning.
	cleaned := filepath.Join(dir, "pkg", "..", "cover.out")
	idx, err = BuildWithOptionsContext(context.Background(), dir, BuildOptions{CoverProfile: cleaned})
	if err != nil {
		t.Fatal(err)
	}
	if !idx.HasCoverage() || len(idx.CoverageWarnings) != 0 {
		t.Fatalf("absolute profile coverage=%+v warnings=%v", idx.Coverage, idx.CoverageWarnings)
	}

	// Relative traversal outside the root is rejected with a warning instead
	// of reading arbitrary files.
	for _, traversal := range []string{"../outside.out", "pkg/../../outside.out", ".."} {
		t.Run(traversal, func(t *testing.T) {
			idx, err := BuildWithOptionsContext(context.Background(), dir, BuildOptions{CoverProfile: traversal})
			if err != nil {
				t.Fatalf("traversal should warn, not fail build: %v", err)
			}
			if idx.Coverage != nil {
				t.Fatalf("traversal loaded coverage: %+v", idx.Coverage)
			}
			warnings := strings.Join(idx.CoverageWarnings, " ")
			if !strings.Contains(warnings, "invalid cover profile path") || !strings.Contains(warnings, traversal) {
				t.Fatalf("traversal warnings = %v", idx.CoverageWarnings)
			}
		})
	}
}

func TestWithCoverProfilesConcurrentWithLazyCaches(t *testing.T) {
	dir := coverFixtureModule(t)
	line := coverLineOf(t, coverProfileFixtureSource, "return 2")
	profile := writeCoverProfileFile(t, "cover.out",
		"mode: set\n"+
			"example.com/cov/pkg/pkg.go:"+strconv.Itoa(line)+".1,"+strconv.Itoa(line)+".9 1 1\n")
	base, err := BuildWithOptionsContext(context.Background(), dir, BuildOptions{})
	if err != nil {
		t.Fatal(err)
	}

	const workers = 8
	const iterations = 25
	start := make(chan struct{})
	var wg sync.WaitGroup
	for worker := 0; worker < workers; worker++ {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			<-start
			for i := 0; i < iterations; i++ {
				switch worker % 4 {
				case 0:
					copied := base.WithCoverProfile(profile)
					if copied == base || !copied.HasCoverage() {
						t.Errorf("WithCoverProfile copy = %v coverage=%v", copied == base, copied.HasCoverage())
					}
					cov, _ := copied.CoverageForSymbol("example.com/cov/pkg.StaticCoveredButNotExecuted")
					if !cov.Executed || cov.CoveragePct != 100 {
						t.Errorf("copied coverage = %+v", cov)
					}
				case 1:
					_ = base.ModuleCycleReport()
				case 2:
					if _, ok := base.Effects("example.com/cov/pkg.Executed", 1); !ok {
						t.Error("effects lookup failed")
					}
				case 3:
					if matches := base.Resolve("Executed", "func", 5); len(matches) == 0 {
						t.Error("resolve returned no matches")
					}
				}
			}
		}(worker)
	}
	close(start)
	wg.Wait()
}

func TestCoverProfileWarningsDoNotEchoFileContent(t *testing.T) {
	dir := coverFixtureModule(t)
	const secret = "TOP_SECRET_COVER_CONTENT_987654"
	cases := []struct {
		name string
		body string
		want string
	}{
		{name: "malformed header", body: secret + "\n", want: "malformed mode header"},
		{name: "malformed mode", body: "mode: " + secret + "\n", want: "malformed mode"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			profile := writeCoverProfileFile(t, "leak.out", tc.body)
			idx, err := BuildWithOptionsContext(context.Background(), dir, BuildOptions{CoverProfile: profile})
			if err != nil {
				t.Fatal(err)
			}
			warnings := strings.Join(idx.CoverageWarnings, "\n")
			if strings.Contains(warnings, secret) {
				t.Fatalf("warning leaked profile content: %q", warnings)
			}
			if !strings.Contains(warnings, tc.want) {
				t.Fatalf("warnings = %q, want %q", warnings, tc.want)
			}
		})
	}
}

func TestCoverProfileResolverWorkspaceOverlappingRelativePaths(t *testing.T) {
	const rootSource = `package pkg

func Root() int {
	return 1
}
`
	const subSource = `package pkg

// spacer
// spacer
func Sub() int {
	return 2
}
`
	dir := writeGoModule(t, map[string]string{
		"go.work":        "go 1.23\n\nuse (\n\t.\n\t./sub\n)\n",
		"go.mod":         "module example.com/wsroot\n\ngo 1.23\n",
		"pkg/foo.go":     rootSource,
		"sub/go.mod":     "module example.com/wssub\n\ngo 1.23\n",
		"sub/pkg/foo.go": subSource,
	})
	rootLine := coverLineOf(t, rootSource, "return 1")
	subLine := coverLineOf(t, subSource, "return 2")
	profile := writeCoverProfileFile(t, "cover.out",
		"mode: set\n"+
			"example.com/wsroot/pkg/foo.go:"+strconv.Itoa(rootLine)+".2,"+strconv.Itoa(rootLine)+".10 1 0\n"+
			"example.com/wssub/pkg/foo.go:"+strconv.Itoa(subLine)+".2,"+strconv.Itoa(subLine)+".10 1 1\n")
	idx, err := BuildWithOptionsContext(context.Background(), dir, BuildOptions{Workspace: true, CoverProfile: profile})
	if err != nil {
		t.Fatal(err)
	}
	if len(idx.CoverageWarnings) != 0 {
		t.Fatalf("unexpected coverage warnings: %v", idx.CoverageWarnings)
	}
	rootCov, ok := idx.CoverageForSymbol("example.com/wsroot/pkg.Root")
	if !ok || rootCov.Executed || rootCov.CoveragePct != 0 {
		t.Fatalf("root package coverage = %+v (ok=%v)", rootCov, ok)
	}
	subCov, ok := idx.CoverageForSymbol("example.com/wssub/pkg.Sub")
	if !ok || !subCov.Executed || subCov.CoveragePct != 100 {
		t.Fatalf("submodule package coverage = %+v (ok=%v)", subCov, ok)
	}
}

func TestCoverProfileWarningsMissingMalformedAndStale(t *testing.T) {
	dir := coverFixtureModule(t)
	missing := filepath.Join(dir, "missing.out")
	idx, err := BuildWithOptionsContext(context.Background(), dir, BuildOptions{CoverProfile: missing})
	if err != nil {
		t.Fatal(err)
	}
	if idx.Coverage != nil || len(idx.CoverageWarnings) == 0 || !strings.Contains(strings.Join(idx.CoverageWarnings, " "), "missing.out") {
		t.Fatalf("missing profile coverage=%v warnings=%v", idx.Coverage, idx.CoverageWarnings)
	}
	if !idx.TestCovered["example.com/cov/pkg.StaticCoveredButNotExecuted"] {
		t.Fatal("static coverage lost when profile was missing")
	}

	cases := []struct {
		name     string
		body     string
		contains string
	}{
		{name: "empty", body: "", contains: "missing mode header"},
		{name: "bad header", body: "not a cover profile\n", contains: "malformed mode header"},
		{name: "bad mode", body: "mode: bogus\n", contains: "malformed mode"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			profile := writeCoverProfileFile(t, "bad.out", tc.body)
			idx, err := BuildWithOptionsContext(context.Background(), dir, BuildOptions{CoverProfile: profile})
			if err != nil {
				t.Fatalf("malformed profile should not fail build: %v", err)
			}
			if idx.Coverage != nil {
				t.Fatalf("malformed profile produced coverage: %+v", idx.Coverage)
			}
			if !strings.Contains(strings.Join(idx.CoverageWarnings, " "), tc.contains) {
				t.Fatalf("warnings = %v, want %q", idx.CoverageWarnings, tc.contains)
			}
		})
	}

	t.Run("malformed line keeps valid blocks", func(t *testing.T) {
		line := coverLineOf(t, coverProfileFixtureSource, "return 2")
		body := "mode: set\n" +
			"this is not a block\n" +
			"example.com/cov/pkg/pkg.go:" + strconv.Itoa(line) + ".1," + strconv.Itoa(line) + ".9 1 1\n"
		profile := writeCoverProfileFile(t, "partial.out", body)
		idx, err := BuildWithOptionsContext(context.Background(), dir, BuildOptions{CoverProfile: profile})
		if err != nil {
			t.Fatal(err)
		}
		if idx.Coverage == nil || !strings.Contains(strings.Join(idx.CoverageWarnings, " "), "malformed coverage block") {
			t.Fatalf("coverage=%v warnings=%v", idx.Coverage, idx.CoverageWarnings)
		}
		cov, _ := idx.CoverageForSymbol("example.com/cov/pkg.StaticCoveredButNotExecuted")
		if !cov.Executed || cov.CoveragePct != 100 {
			t.Fatalf("valid block was not applied: %+v", cov)
		}
	})

	t.Run("stale files and unmatched lines", func(t *testing.T) {
		body := "mode: set\n" +
			"example.com/cov/gone/gone.go:1.1,1.5 2 1\n" +
			"example.com/cov/pkg/pkg.go:999.1,999.5 1 1\n"
		profile := writeCoverProfileFile(t, "stale.out", body)
		idx, err := BuildWithOptionsContext(context.Background(), dir, BuildOptions{CoverProfile: profile})
		if err != nil {
			t.Fatal(err)
		}
		warnings := strings.Join(idx.CoverageWarnings, " ")
		if !strings.Contains(warnings, "not in index") || !strings.Contains(warnings, "stale") ||
			!strings.Contains(warnings, "did not match any indexed function") {
			t.Fatalf("stale warnings = %v", idx.CoverageWarnings)
		}
		if idx.Coverage == nil {
			t.Fatal("stale blocks should still load coverage for indexed functions")
		}
		cov, _ := idx.CoverageForSymbol("example.com/cov/pkg.Executed")
		if cov.Executed || cov.CoveragePct != 0 {
			t.Fatalf("stale blocks must not mark functions executed: %+v", cov)
		}
	})

	t.Run("directory as profile", func(t *testing.T) {
		idx, err := BuildWithOptionsContext(context.Background(), dir, BuildOptions{CoverProfile: filepath.Join(dir, "pkg")})
		if err != nil {
			t.Fatal(err)
		}
		if idx.Coverage != nil || len(idx.CoverageWarnings) == 0 {
			t.Fatalf("directory profile coverage=%v warnings=%v", idx.Coverage, idx.CoverageWarnings)
		}
	})
}

func TestHotspotCoverageFieldsFilterSortAndJSON(t *testing.T) {
	dir := coverFixtureModule(t)
	src := coverProfileFixtureSource
	execLine := coverLineOf(t, src, "return 1")
	methodLine := coverLineOf(t, src, "return t.N")
	profile := writeCoverProfileFile(t, "cover.out",
		"mode: set\n"+
			"example.com/cov/pkg/pkg.go:"+strconv.Itoa(execLine)+".1,"+strconv.Itoa(execLine)+".9 1 1\n"+
			"example.com/cov/pkg/pkg.go:"+strconv.Itoa(methodLine)+".1,"+strconv.Itoa(methodLine)+".9 1 1\n")
	idx, err := BuildWithOptionsContext(context.Background(), dir, BuildOptions{CoverProfile: profile})
	if err != nil {
		t.Fatal(err)
	}

	items, _ := idx.Hotspots(HotspotOptions{Target: "func", Limit: 100})
	byName := map[string]Hotspot{}
	for _, item := range items {
		byName[item.Name] = item
		if item.Executed == nil || item.CoveragePct == nil {
			t.Fatalf("hotspot %s missing coverage fields: %+v", item.Name, item)
		}
	}
	if byName["Executed"].Executed == nil || !*byName["Executed"].Executed {
		t.Fatalf("Executed hotspot = %+v", byName["Executed"])
	}
	if byName["StaticCoveredButNotExecuted"].Executed == nil || *byName["StaticCoveredButNotExecuted"].Executed {
		t.Fatalf("StaticCoveredButNotExecuted hotspot = %+v", byName["StaticCoveredButNotExecuted"])
	}
	if byName["StaticCoveredButNotExecuted"].TestCovered == nil || !*byName["StaticCoveredButNotExecuted"].TestCovered {
		t.Fatalf("static test_covered changed: %+v", byName["StaticCoveredButNotExecuted"])
	}

	executedOnly, _ := idx.Hotspots(HotspotOptions{Target: "func", Executed: covBoolPtr(true), Limit: 100})
	for _, item := range executedOnly {
		if item.Executed == nil || !*item.Executed {
			t.Fatalf("executed filter leaked %+v", item)
		}
	}
	if len(executedOnly) != 2 {
		t.Fatalf("executed functions = %d, want 2 (Executed and Method)", len(executedOnly))
	}
	unexecuted, _ := idx.Hotspots(HotspotOptions{Target: "func", Executed: covBoolPtr(false), Limit: 100})
	if len(unexecuted) == 0 {
		t.Fatal("unexecuted filter returned nothing")
	}
	for _, item := range unexecuted {
		if item.Executed == nil || *item.Executed {
			t.Fatalf("unexecuted filter leaked %+v", item)
		}
	}
	staticUntested, _ := idx.Hotspots(HotspotOptions{Target: "func", UntestedOnly: true, Limit: 100})
	for _, item := range staticUntested {
		if item.TestCovered == nil || *item.TestCovered {
			t.Fatalf("untested_only changed semantics: %+v", item)
		}
	}

	sorted, _ := idx.Hotspots(HotspotOptions{Target: "func", SortBy: "coverage", Limit: 100})
	for i := 1; i < len(sorted); i++ {
		left, right := 0.0, 0.0
		if sorted[i-1].CoveragePct != nil {
			left = *sorted[i-1].CoveragePct
		}
		if sorted[i].CoveragePct != nil {
			right = *sorted[i].CoveragePct
		}
		if left > right {
			t.Fatalf("coverage sort ascending broken: %v then %v", left, right)
		}
	}
}

func covBoolPtr(value bool) *bool { return &value }
