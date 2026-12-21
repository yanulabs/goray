package index

import (
	"go/types"
	"sort"
	"strings"
)

type builder struct {
	idx         *Index
	modPath     string
	modulePaths []string
	absRoot     string

	revImports map[string]map[string]struct{}
	callers    map[string]map[string]struct{}
	callees    map[string]map[string]struct{}
	edgeKinds  map[string]CallEdge
	modOut     map[string]map[string]map[string]struct{}
	modIn      map[string]map[string]map[string]struct{}

	concrete []concreteType
	// concreteProbes retains the instantiated probes built by
	// matchInterfaces so external interface dispatch can reuse the exact
	// go/types implementation matrix after it is computed.
	concreteProbes []concreteProbe
	ifaces         []ifaceType
	visibleIfaces  []ifaceType
	ifaceOwner     map[types.Object]string
	ifaceMethod    map[string][]string
	// refs owns reference indexing state and recording (extracted phase,
	// #108; see refs.go).
	refs *refIndexer
	// summaryDispatch records interface dispatch sites (including sites with
	// zero in-module implementations) so summary dependency hashes can track
	// interface method signatures and implementation-set changes independently.
	summaryDispatch map[string][]summaryDispatchSite
	symbolIDs       map[types.Object]string
	facts           map[string]fileFacts
	testFiles       map[string]map[string]struct{}
	testFilesLoaded bool
	// canonical owns canonical type-form computation and its memoization
	// state (extracted phase, #108; see hash.go).
	canonical *typeCanonicalizer
	// areaLabels maps each workspace module path to its shortest unique
	// suffix label (see workspaceAreaLabels).
	areaLabels map[string]string

	// go/types indirections for the guarded helpers in panics.go; tests
	// replace a field to inject a panic. Nil means the real go/types entry
	// point (see newBuilder).
	implementsFunc          func(types.Type, *types.Interface) bool
	instantiateFunc         func(*types.Context, types.Type, []types.Type, bool) (types.Type, error)
	newMethodSetFunc        func(types.Type) *types.MethodSet
	lookupFieldOrMethodFunc func(types.Type, bool, *types.Package, string) (types.Object, []int, bool)

	externalRequirements map[string]*ExternalRequirement
	externalModules      map[string]externalModuleRef
	externalTransitive   map[string]bool
	externalImports      []ExternalImport
	externalSymbols      []ExternalSymbolUsage
}

func newBuilder(idx *Index, absRoot string) *builder {
	// Recovered panics describe this build only, even when an incremental
	// build reuses a previous snapshot.
	idx.RecoveredPanics = nil
	b := &builder{
		implementsFunc:          types.Implements,
		instantiateFunc:         types.Instantiate,
		newMethodSetFunc:        types.NewMethodSet,
		lookupFieldOrMethodFunc: types.LookupFieldOrMethod,
		modPath:                 idx.ModulePath,
		modulePaths:             append([]string{}, idx.ModulePaths...),
		absRoot:                 absRoot,
		revImports:              map[string]map[string]struct{}{},
		callers:                 map[string]map[string]struct{}{},
		callees:                 map[string]map[string]struct{}{},
		edgeKinds:               map[string]CallEdge{},
		modOut:                  map[string]map[string]map[string]struct{}{},
		modIn:                   map[string]map[string]map[string]struct{}{},
		ifaceOwner:              map[types.Object]string{},
		ifaceMethod:             map[string][]string{},
		summaryDispatch:         map[string][]summaryDispatchSite{},
		symbolIDs:               map[types.Object]string{},
		facts:                   map[string]fileFacts{},
		idx:                     idx,

		externalRequirements: map[string]*ExternalRequirement{},
		externalModules:      map[string]externalModuleRef{},
		externalTransitive:   map[string]bool{},
	}
	b.canonical = newTypeCanonicalizer(b.inModule)
	b.areaLabels = workspaceAreaLabels(idx.ModulePaths)
	b.refs = newRefIndexer(b)
	return b
}

// symbolIDFor returns the stable ID assigned to an object. Most objects use
// symbolID directly; repeated init functions carry a deterministic suffix so
// they do not overwrite each other.
func (b *builder) symbolIDFor(obj types.Object) string {
	if id, ok := b.symbolIDs[obj]; ok {
		return id
	}
	return symbolID(obj)
}

func (b *builder) inModule(pkgPath string) bool {
	_, ok := b.owningModule(pkgPath)
	return ok
}

// owningModule returns the longest module path that contains pkgPath.
func (b *builder) owningModule(pkgPath string) (string, bool) {
	best := ""
	for _, mod := range b.modulePaths {
		if pkgPath == mod || strings.HasPrefix(pkgPath, mod+"/") {
			if len(mod) > len(best) {
				best = mod
			}
		}
	}
	if best == "" {
		if pkgPath == b.modPath || strings.HasPrefix(pkgPath, b.modPath+"/") {
			return b.modPath, true
		}
		return "", false
	}
	return best, true
}

func (b *builder) relPackage(pkgPath string) string {
	mod, ok := b.owningModule(pkgPath)
	if !ok {
		mod = b.modPath
	}
	if pkgPath == mod {
		return "."
	}
	return strings.TrimPrefix(pkgPath, mod+"/")
}

// areaFor namespaces module groups by workspace module so two modules cannot
// collide on a shared relative path such as "internal/config".
func (b *builder) areaFor(pkgPath, rel string) string {
	area, _ := moduleArea(rel)
	if len(b.modulePaths) < 2 {
		return area
	}
	mod, ok := b.owningModule(pkgPath)
	if !ok {
		return area
	}
	label := b.areaLabels[mod]
	if label == "" {
		label = mod
		if i := strings.LastIndex(label, "/"); i >= 0 {
			label = label[i+1:]
		}
	}
	if area == "" || area == "root" {
		return label
	}
	return label + "/" + area
}

// workspaceAreaLabels assigns each workspace module path the shortest
// suffix (by path segments) that is unique among the workspace modules.
// Non-colliding modules keep the historical last-segment label (for example
// "example.com/a" -> "a"); colliding suffixes such as
// "example.com/a/api" and "example.com/b/api" expand leftwards to
// "a/api" and "b/api" so their module areas stay distinct (#134).
func workspaceAreaLabels(modulePaths []string) map[string]string {
	segments := make(map[string][]string, len(modulePaths))
	depth := make(map[string]int, len(modulePaths))
	for _, mod := range modulePaths {
		segments[mod] = strings.Split(mod, "/")
		depth[mod] = 1
	}
	label := func(mod string) string {
		segs := segments[mod]
		d := depth[mod]
		if d > len(segs) {
			d = len(segs)
		}
		return strings.Join(segs[len(segs)-d:], "/")
	}
	for {
		groups := make(map[string][]string, len(modulePaths))
		for _, mod := range modulePaths {
			groups[label(mod)] = append(groups[label(mod)], mod)
		}
		grew := false
		for _, mods := range groups {
			if len(mods) < 2 {
				continue
			}
			for _, mod := range mods {
				if depth[mod] < len(segments[mod]) {
					depth[mod]++
					grew = true
				}
			}
		}
		if !grew {
			break
		}
	}
	out := make(map[string]string, len(modulePaths))
	for _, mod := range modulePaths {
		out[mod] = label(mod)
	}
	return out
}

func (b *builder) module(name string) *ModSummary {
	if m, ok := b.idx.Modules[name]; ok {
		return m
	}
	m := &ModSummary{Name: name, OutModules: map[string][]string{}, InModules: map[string][]string{}}
	b.idx.Modules[name] = m
	return m
}

func (b *builder) addSymbol(sym *Symbol, pi *PkgInfo) {
	b.idx.Symbols[sym.ID] = sym
	if canonical := sym.CanonicalID(); canonical != "" {
		b.idx.CanonicalSymbols[canonical] = sym
	}
	key := strings.ToLower(sym.Name)
	b.idx.SymbolsByName[key] = append(b.idx.SymbolsByName[key], sym)
	if sym.IsTest {
		return
	}
	if sym.Generated {
		pi.GeneratedSymbols++
		if pi.ModuleArea != "" {
			b.module(pi.ModuleArea).GeneratedSymbols++
		}
	}
	if !sym.Exported {
		return
	}
	pi.Exported++
	if isModuleRoot(pi.RelPath) && sym.ModuleArea != "" {
		b.module(sym.ModuleArea).RootExported++
	}
}

func (b *builder) finish() {
	for k, set := range b.revImports {
		b.idx.RevImports[k] = sortedKeys(set)
	}
	for k, set := range b.callers {
		b.idx.Callers[k] = sortedKeys(set)
	}
	for k, set := range b.callees {
		b.idx.Callees[k] = sortedKeys(set)
	}
	b.idx.CallEdgeKinds = b.edgeKinds
	for src, targets := range b.modOut {
		m := b.module(src)
		for dst, symbols := range targets {
			m.OutModules[dst] = sortedKeys(symbols)
		}
	}
	for dst, sources := range b.modIn {
		m := b.module(dst)
		for src, symbols := range sources {
			m.InModules[src] = sortedKeys(symbols)
		}
	}

	sort.Slice(b.idx.LargeFiles, func(i, j int) bool {
		if b.idx.LargeFiles[i].LOC != b.idx.LargeFiles[j].LOC {
			return b.idx.LargeFiles[i].LOC > b.idx.LargeFiles[j].LOC
		}
		return b.idx.LargeFiles[i].Path < b.idx.LargeFiles[j].Path
	})
	for _, m := range b.idx.Modules {
		m.AllUntracked = m.Files > 0 && m.UntrackedFiles == m.Files
		m.TestOnly = m.ProdLOC == 0 && m.TestLOC > 0
		sort.Slice(m.LargeFiles, func(i, j int) bool {
			if m.LargeFiles[i].LOC != m.LargeFiles[j].LOC {
				return m.LargeFiles[i].LOC > m.LargeFiles[j].LOC
			}
			return m.LargeFiles[i].Path < m.LargeFiles[j].Path
		})
	}
	b.idx.computeDocCoverage()
}
