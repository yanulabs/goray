package index

import (
	"context"
	"fmt"
	"path/filepath"
	"time"

	"golang.org/x/tools/go/packages"
)

// BuildWithOptionsContext is BuildWithOptions with cancellation.
func BuildWithOptionsContext(ctx context.Context, rootDir string, opts BuildOptions) (*Index, error) {
	start := time.Now()
	absRoot, err := filepath.Abs(rootDir)
	if err != nil {
		return nil, err
	}
	opts.Tags = NormalizeTags(opts.Tags)
	opts = normalizeTarget(opts)
	if !opts.Workspace {
		opts.Workspace = workspaceRootAt(absRoot)
	}

	pkgs, testPkgs, err := loadPackages(ctx, absRoot, opts)
	if err != nil {
		return nil, err
	}
	if len(pkgs) == 0 {
		return nil, fmt.Errorf("no Go packages found in %s", absRoot)
	}

	return buildFromPackages(ctx, absRoot, opts, pkgs, testPkgs, start)
}

// buildFromPackages computes all derived structures from type-checked package
// artifacts. Incremental rebuilds merge preloaded unaffected packages with
// freshly loaded affected packages and reuse this exact path.
func buildFromPackages(ctx context.Context, absRoot string, opts BuildOptions, pkgs, testPkgs []*packages.Package, start time.Time) (*Index, error) {
	var partial *partialFilterResult
	if opts.Partial {
		partial = filterPartialPackages(absRoot, pkgs, testPkgs)
		if len(partial.excluded) > 0 {
			pkgs = partial.packages
			testPkgs = partial.tests
			if len(pkgs) == 0 {
				return nil, &LoadError{Errors: partial.loadErrors, Diagnostics: partial.diagnostics}
			}
		}
	}
	if loadErr := packageLoadErrors(absRoot, pkgs); loadErr != nil {
		return nil, loadErr
	}
	modulePaths := findModulePaths(pkgs)
	if len(modulePaths) == 0 {
		return nil, fmt.Errorf("cannot determine module path for %s", absRoot)
	}
	modPath := modulePaths[0]

	untracked := detectUntrackedContext(ctx, absRoot)
	if err := ctx.Err(); err != nil {
		// Untracked detection is best effort, so a canceled context can yield
		// an empty set. Never publish a snapshot with incomplete provenance.
		return nil, err
	}
	idx := newIndex(absRoot, modPath, modulePaths, untracked)
	idx.BuildTags = opts.Tags
	idx.GOOS = opts.GOOS
	idx.GOARCH = opts.GOARCH
	idx.Workspace = opts.Workspace
	if partial != nil && len(partial.excluded) > 0 {
		idx.Partial = true
		idx.ExcludedPackages = append([]string{}, partial.excluded...)
	}

	b := newBuilder(idx, absRoot)
	b.registerTestPackages(testPkgs)
	b.indexPackages(pkgs)
	b.indexTestDefinitions(testPkgs)
	b.loadExternalRequirements(pkgs, testPkgs)
	b.collectExternalImportSites(pkgs, false)
	b.collectExternalImportSites(testPkgs, true)
	b.refs.indexReferences(pkgs, false)
	b.refs.indexReferences(testPkgs, true)
	b.refs.collectImportSites(pkgs, false)
	b.refs.collectImportSites(testPkgs, true)
	b.collectImportedInterfaces(pkgs)
	b.matchInterfaces()
	b.refs.applyDispatchEdges()
	b.collectConstructors(pkgs)
	b.enrichTypeDetailXRefs()
	b.finishExternalDependencies()
	b.finish()
	b.computeTestCoverage()
	b.buildSummary(pkgs, testPkgs)
	b.idx.Diagnostics = collectTestDiagnostics(absRoot, testPkgs)
	if partial != nil && len(partial.excluded) > 0 {
		b.idx.LoadErrors = append([]string{}, partial.loadErrors...)
		b.idx.Diagnostics = append(b.idx.Diagnostics, partial.diagnostics...)
		sortDiagnostics(b.idx.Diagnostics)
	}
	if hasTestFiles(b.idx.Packages) {
		b.idx.TestLoadErrors = collectTestLoadErrors(testPkgs)
	}
	if profiles := coverProfilePaths(opts.CoverProfile, opts.CoverProfiles); len(profiles) > 0 {
		applyCoverProfiles(b.idx, profiles)
	}

	if opts.ReleaseArtifacts {
		idx.pkgs = nil
		idx.testPkgs = nil
	} else {
		idx.pkgs = pkgs
		idx.testPkgs = testPkgs
	}
	idx.BuiltAt = time.Now()
	idx.BuildDuration = time.Since(start)
	return idx, nil
}

func newIndex(absRoot, modPath string, modulePaths []string, untracked map[string]bool) *Index {
	return &Index{
		RootDir:           absRoot,
		ModulePath:        modPath,
		ModulePaths:       modulePaths,
		Packages:          map[string]*PkgInfo{},
		RevImports:        map[string][]string{},
		Symbols:           map[string]*Symbol{},
		SymbolsByName:     map[string][]*Symbol{},
		CanonicalSymbols:  map[string]*Symbol{},
		XRefs:             map[string][]XRef{},
		Callers:           map[string][]string{},
		Callees:           map[string][]string{},
		CallEdgeKinds:     map[string]CallEdge{},
		DirectEffects:     map[string][]EffectEvidence{},
		DirectSignals:     map[string][]EffectSignal{},
		CompositeLiterals: map[string][]CompositeSite{},
		IfaceImpls:        map[string][]ImplMatch{},
		TypeImpls:         map[string][]ImplMatch{},
		IfaceMethods:      map[string]bool{},
		Modules:           map[string]*ModSummary{},
		TypeDetails:       map[string]TypeDetail{},
		TestCovered:       map[string]bool{},
		TestReachByTest:   map[string]TestSymbolReach{},
		UntrackedFiles:    untracked,
		cycleCache:        &moduleCycleCache{},
	}
}
