package index

import (
	"context"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"golang.org/x/tools/go/packages"
)

// BuildIncrementalContext is BuildIncremental with cancellation.
func BuildIncrementalContext(ctx context.Context, rootDir string, opts BuildOptions, prev *Index, changed []string) (*Index, bool, int, error) {
	start := time.Now()
	absRoot, err := filepath.Abs(rootDir)
	if err != nil {
		return nil, false, 0, err
	}
	opts.Tags = NormalizeTags(opts.Tags)
	opts = normalizeTarget(opts)
	if !opts.Workspace {
		opts.Workspace = workspaceRootAt(absRoot)
	}

	full := func() (*Index, bool, int, error) {
		idx, err := BuildWithOptionsContext(ctx, absRoot, opts)
		if err != nil {
			return nil, false, 0, err
		}
		return idx, false, len(idx.Packages), nil
	}
	dirty, ok := incrementalDirtyPackages(prev, absRoot, opts, changed)
	if !ok {
		return full()
	}
	if !packageDirsExist(prev) {
		return full()
	}

	affected := reverseImportClosure(prev, dirty)
	if len(affected)*2 > len(prev.Packages) {
		return full()
	}

	pkgs, testPkgs, ok := loadAffectedPackages(ctx, opts, prev, affected)
	if !ok {
		return full()
	}
	if loadErr := packageLoadErrors(absRoot, pkgs); loadErr != nil {
		// Snapshot safety: surface the error and keep the previous healthy
		// snapshot at the Store level.
		return nil, true, len(pkgs), loadErr
	}

	merged := mergePackages(prev.pkgs, pkgs)
	mergedTests := mergeTestPackages(prev.testPkgs, testPkgs, affected)
	idx, err := buildFromPackages(ctx, absRoot, opts, merged, mergedTests, start)
	if err != nil {
		return nil, true, len(pkgs), err
	}
	idx.incrementalBaseID = prev.SnapshotID()
	idx.incrementalPackages = sortedKeys(affected)
	idx.incrementalScopeSymbols = affectedSummarySymbols(idx, affected)
	idx.incrementalChangedSymbols = changedSummarySymbols(prev.Summary, idx.Summary)
	idx.incrementalAddedEdges, idx.incrementalRemovedEdges = changedSummaryEdges(prev.Summary, idx.Summary)
	idx.incrementalEdgeDelta = true
	return idx, true, len(pkgs), nil
}

// affectedSummarySymbols returns sorted summary symbol IDs owned by the
// affected packages plus the module rollups that aggregate those packages.
func affectedSummarySymbols(idx *Index, affected map[string]bool) []string {
	modules := map[string]bool{}
	for pkg := range affected {
		if info := idx.Packages[pkg]; info != nil && info.ModuleArea != "" {
			modules[info.ModuleArea] = true
		}
	}
	for _, sym := range idx.Summary.Symbols {
		if sym == nil {
			continue
		}
		if affected[sym.PkgPath] && sym.ModuleName != "" {
			modules[sym.ModuleName] = true
		}
	}
	ids := make([]string, 0)
	for _, sym := range idx.Summary.Symbols {
		if sym == nil {
			continue
		}
		if affected[sym.PkgPath] || (sym.Kind == "module" && modules[sym.ModuleName]) {
			ids = append(ids, sym.ID)
		}
	}
	sort.Strings(ids)
	return ids
}

func changedSummaryEdges(prev, next *SummaryData) (added, removed []SummaryEdge) {
	prevEdges := map[SummaryEdge]struct{}{}
	if prev != nil {
		for _, edge := range prev.Edges {
			prevEdges[edge] = struct{}{}
		}
	}
	nextEdges := map[SummaryEdge]struct{}{}
	if next != nil {
		for _, edge := range next.Edges {
			nextEdges[edge] = struct{}{}
			if _, ok := prevEdges[edge]; !ok {
				added = append(added, edge)
			}
		}
	}
	for edge := range prevEdges {
		if _, ok := nextEdges[edge]; !ok {
			removed = append(removed, edge)
		}
	}
	sortSummaryEdges(added)
	sortSummaryEdges(removed)
	return added, removed
}

func sortSummaryEdges(edges []SummaryEdge) {
	sort.Slice(edges, func(i, j int) bool {
		if edges[i].SrcID != edges[j].SrcID {
			return edges[i].SrcID < edges[j].SrcID
		}
		if edges[i].Kind != edges[j].Kind {
			return edges[i].Kind < edges[j].Kind
		}
		return edges[i].DstID < edges[j].DstID
	})
}

// changedSummarySymbols returns sorted summary IDs whose persisted
// working-row fields differ between two snapshots. Comparing the summaries
// catches cross-package derived metrics (fan-in, dead, eligibility) that
// change for reloaded packages' dependencies without reloading those packages.
func changedSummarySymbols(prev, next *SummaryData) []string {
	prevByID := map[string]*SummarySymbol{}
	if prev != nil {
		if prev.ByID != nil {
			prevByID = prev.ByID
		} else {
			for _, sym := range prev.Symbols {
				if sym != nil {
					prevByID[sym.ID] = sym
				}
			}
		}
	}
	nextByID := map[string]*SummarySymbol{}
	if next != nil {
		if next.ByID != nil {
			nextByID = next.ByID
		} else {
			for _, sym := range next.Symbols {
				if sym != nil {
					nextByID[sym.ID] = sym
				}
			}
		}
	}
	changed := make([]string, 0)
	for id, sym := range nextByID {
		before := prevByID[id]
		if before == nil || !samePersistedSummarySymbol(before, sym) {
			changed = append(changed, id)
		}
	}
	for id := range prevByID {
		if nextByID[id] == nil {
			changed = append(changed, id)
		}
	}
	if len(changed) == 0 {
		return nil
	}
	sort.Strings(changed)
	return changed
}

func samePersistedSummarySymbol(a, b *SummarySymbol) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.ID == b.ID &&
		a.ParentID == b.ParentID &&
		a.Kind == b.Kind &&
		a.ModuleName == b.ModuleName &&
		a.PkgPath == b.PkgPath &&
		a.FilePath == b.FilePath &&
		a.StartLine == b.StartLine &&
		a.EndLine == b.EndLine &&
		a.LOC == b.LOC &&
		a.Complexity == b.Complexity &&
		a.FanIn == b.FanIn &&
		a.Exported == b.Exported &&
		a.Dead == b.Dead &&
		a.Eligible == b.Eligible &&
		a.SigHash == b.SigHash &&
		a.SelfHash == b.SelfHash &&
		a.DepHash == b.DepHash &&
		a.ContentHash == b.ContentHash
}

// incrementalDirtyPackages reports the packages directly dirtied by changed,
// when an incremental merge against prev is eligible at all. Any doubt
// (mismatched root/options, partial previous snapshot, module files, or
// files outside known packages) returns ok=false and the caller falls back
// to a full build.
func incrementalDirtyPackages(prev *Index, absRoot string, opts BuildOptions, changed []string) (map[string]bool, bool) {
	if prev == nil || prev.RootDir != absRoot || len(prev.pkgs) == 0 {
		return nil, false
	}
	if prev.Partial || len(prev.ExcludedPackages) > 0 {
		// Excluded packages have no retained artifacts to merge with, and a
		// merged build could silently drop the partial marker while the tree is
		// still broken. Re-evaluate the complete package set instead.
		return nil, false
	}
	if prev.Workspace != opts.Workspace || !sameStrings(prev.BuildTags, opts.Tags) || prev.GOOS != opts.GOOS || prev.GOARCH != opts.GOARCH || len(changed) == 0 {
		return nil, false
	}
	return dirtyPackagesForChanges(prev, absRoot, changed)
}

// dirtyPackagesForChanges maps changed files to their owning packages.
// Module files and files outside any previously known package abort the
// incremental path (ok=false).
func dirtyPackagesForChanges(prev *Index, absRoot string, changed []string) (map[string]bool, bool) {
	dirty := map[string]bool{}
	for _, path := range changed {
		abs := path
		if !filepath.IsAbs(abs) {
			abs = filepath.Join(absRoot, filepath.FromSlash(path))
		}
		abs = filepath.Clean(abs)
		base := filepath.Base(abs)
		if base == "go.mod" || base == "go.sum" || base == "go.work" {
			return nil, false
		}
		pkgPath, ok := packageForFile(prev, abs)
		if !ok {
			// A file outside any previously known package usually means a new
			// package or directory; a blind incremental merge would miss it.
			return nil, false
		}
		dirty[pkgPath] = true
	}
	if len(dirty) == 0 {
		return nil, false
	}
	return dirty, true
}

// packageDirsExist reports whether every recorded package directory still
// exists on disk.
func packageDirsExist(prev *Index) bool {
	for _, info := range prev.Packages {
		if info.Dir == "" {
			continue
		}
		if stat, err := os.Stat(info.Dir); err != nil || !stat.IsDir() {
			return false
		}
	}
	return true
}

func sameStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// packageForFile maps an absolute file path to its exact owning package. A
// directory that is not an existing package directory is not guessed.
func packageForFile(idx *Index, absPath string) (string, bool) {
	dir := filepath.Dir(absPath)
	for pkgPath, info := range idx.Packages {
		if info.Dir == dir {
			return pkgPath, true
		}
	}
	return "", false
}

func reverseImportClosure(idx *Index, dirty map[string]bool) map[string]bool {
	// Production reverse imports describe type dependencies. Test variants add
	// their own imports (including external _test packages) that never appear
	// in RevImports; without them a test package that only imports a changed
	// package is not reloaded and keeps stale XRefs, coverage, and load errors.
	testImporters := map[string]map[string]struct{}{}
	for _, site := range idx.ImportSites {
		if !site.Test || site.FromPkg == "" || site.ToPkg == "" {
			continue
		}
		from := strings.TrimSuffix(site.FromPkg, "_test")
		if testImporters[site.ToPkg] == nil {
			testImporters[site.ToPkg] = map[string]struct{}{}
		}
		testImporters[site.ToPkg][from] = struct{}{}
	}

	affected := map[string]bool{}
	queue := make([]string, 0, len(dirty))
	for pkg := range dirty {
		affected[pkg] = true
		queue = append(queue, pkg)
	}
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		for _, importer := range idx.RevImports[cur] {
			if affected[importer] {
				continue
			}
			affected[importer] = true
			queue = append(queue, importer)
		}
		for importer := range testImporters[cur] {
			if affected[importer] {
				continue
			}
			affected[importer] = true
			queue = append(queue, importer)
		}
	}
	return affected
}

// incrementalLoadHook lets tests observe exactly which packages are reloaded.
var incrementalLoadHook func([]string)

func loadAffectedPackages(ctx context.Context, opts BuildOptions, prev *Index, affected map[string]bool) ([]*packages.Package, []*packages.Package, bool) {
	paths := make([]string, 0, len(affected))
	for pkg := range affected {
		paths = append(paths, pkg)
	}
	sort.Strings(paths)
	if incrementalLoadHook != nil {
		incrementalLoadHook(append([]string{}, paths...))
	}

	config := &packages.Config{
		Context: ctx,
		Dir:     prev.RootDir,
		Tests:   true,
		Mode:    loadMode | packages.NeedForTest,
		Env:     targetEnv(opts),
	}
	if len(opts.Tags) > 0 {
		config.BuildFlags = []string{"-tags=" + strings.Join(opts.Tags, ",")}
	}
	// One load for every affected package keeps go list and export-data work
	// proportional to the dependency graph instead of the package count. Test
	// variants share the same loader and imported type information.
	loaded, err := packages.Load(config, paths...)
	if err != nil {
		return nil, nil, false
	}
	byPath := make(map[string]*packages.Package, len(loaded))
	testSeen := map[string]bool{}
	testPkgs := make([]*packages.Package, 0, len(loaded))
	for _, pkg := range loaded {
		if isTestBinary(pkg) {
			continue
		}
		if pkg.ForTest == "" {
			if pkg.PkgPath != "" {
				byPath[pkg.PkgPath] = pkg
			}
			continue
		}
		if testSeen[pkg.ID] {
			continue
		}
		testSeen[pkg.ID] = true
		testPkgs = append(testPkgs, pkg)
	}
	pkgs := make([]*packages.Package, 0, len(paths))
	for _, pkgPath := range paths {
		info := prev.Packages[pkgPath]
		if info == nil || info.Dir == "" {
			return nil, nil, false
		}
		found := byPath[pkgPath]
		if found == nil {
			return nil, nil, false
		}
		pkgs = append(pkgs, found)
	}
	return pkgs, testPkgs, true
}

func mergePackages(prev, fresh []*packages.Package) []*packages.Package {
	merged := make(map[string]*packages.Package, len(prev))
	for _, p := range prev {
		merged[p.PkgPath] = p
	}
	for _, p := range fresh {
		merged[p.PkgPath] = p
	}
	out := make([]*packages.Package, 0, len(merged))
	for _, p := range merged {
		out = append(out, p)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].PkgPath < out[j].PkgPath })
	return out
}

func mergeTestPackages(prev, fresh []*packages.Package, affected map[string]bool) []*packages.Package {
	merged := make(map[string]*packages.Package, len(prev))
	for _, p := range prev {
		if affected[p.ForTest] || affected[strings.TrimSuffix(p.PkgPath, "_test")] {
			continue
		}
		merged[p.ID] = p
	}
	for _, p := range fresh {
		merged[p.ID] = p
	}
	out := make([]*packages.Package, 0, len(merged))
	for _, p := range merged {
		out = append(out, p)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}
