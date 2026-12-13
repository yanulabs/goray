package index

import (
	"go/ast"
	"go/types"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"golang.org/x/mod/modfile"
	"golang.org/x/tools/go/packages"
)

// loadExternalRequirements parses every main module go.mod plus the active
// go.work. It never runs `go mod`; all metadata is read from disk so reports
// remain deterministic and offline.
func (b *builder) loadExternalRequirements(pkgs, testPkgs []*packages.Package) {
	goMods := b.mainGoModFiles(pkgs, testPkgs)
	raw, mainModules, modReplaces := b.parseGoModRequirements(goMods)
	workReplaces := b.loadWorkReplaces()
	for path, req := range raw {
		if mainModules[path] {
			continue
		}
		req.Indirect = !req.Direct
		if replaced := replacementFor(path, req.Version, workReplaces, modReplaces); replaced != "" {
			req.ReplacedBy = replaced
		}
		sort.Strings(req.DeclaredIn)
		b.externalRequirements[path] = req
	}
	b.collectExternalModuleGraph(pkgs, testPkgs)
}

// collectExternalModuleGraph records modules reachable through any loaded
// package import, including dependencies that only transitive packages import.
// A declared indirect requirement used this way is not reported as unused.
func (b *builder) collectExternalModuleGraph(pkgs, testPkgs []*packages.Package) {
	visited := map[*packages.Package]bool{}
	var visit func(*packages.Package)
	visit = func(p *packages.Package) {
		if p == nil || visited[p] {
			return
		}
		visited[p] = true
		if p.Module != nil && p.Module.Path != "" && !p.Module.Main {
			b.externalTransitive[p.Module.Path] = true
		}
		for _, imported := range p.Imports {
			visit(imported)
		}
	}
	for _, list := range [][]*packages.Package{pkgs, testPkgs} {
		for _, p := range list {
			visit(p)
		}
	}
}

func (b *builder) mainGoModFiles(pkgs, testPkgs []*packages.Package) map[string]struct{} {
	goMods := map[string]struct{}{}
	for _, list := range [][]*packages.Package{pkgs, testPkgs} {
		for _, p := range list {
			if p == nil || p.Module == nil || !p.Module.Main || p.Module.GoMod == "" {
				continue
			}
			goMods[p.Module.GoMod] = struct{}{}
		}
	}
	if b.idx.Workspace {
		if dirs, err := workspaceModules(b.absRoot); err == nil {
			for _, dir := range dirs {
				candidate := filepath.Join(dir, "go.mod")
				if fileExists(candidate) {
					goMods[candidate] = struct{}{}
				}
			}
		}
	}
	if len(goMods) == 0 {
		candidate := filepath.Join(b.absRoot, "go.mod")
		if fileExists(candidate) {
			goMods[candidate] = struct{}{}
		}
	}
	return goMods
}

func (b *builder) parseGoModRequirements(goMods map[string]struct{}) (map[string]*ExternalRequirement, map[string]bool, []externalReplace) {
	raw := map[string]*ExternalRequirement{}
	mainModules := map[string]bool{}
	var replaces []externalReplace
	for _, goMod := range sortedKeys(goMods) {
		data, err := readFileUnder(b.absRoot, goMod)
		if err != nil {
			continue
		}
		file, err := modfile.Parse(goMod, data, nil)
		if err != nil {
			continue
		}
		if file.Module != nil && file.Module.Mod.Path != "" {
			mainModules[file.Module.Mod.Path] = true
		}
		declaredIn := relFile(b.absRoot, goMod)
		for _, req := range file.Require {
			entry := raw[req.Mod.Path]
			if entry == nil {
				entry = &ExternalRequirement{
					Module:  req.Mod.Path,
					Version: req.Mod.Version,
					Direct:  !req.Indirect,
				}
				raw[req.Mod.Path] = entry
			} else if !req.Indirect {
				entry.Direct = true
			}
			if !containsString(entry.DeclaredIn, declaredIn) {
				entry.DeclaredIn = append(entry.DeclaredIn, declaredIn)
			}
		}
		for _, rep := range file.Replace {
			replaces = append(replaces, externalReplace{
				oldPath: rep.Old.Path, oldVersion: rep.Old.Version,
				newPath: rep.New.Path, newVersion: rep.New.Version,
			})
		}
	}
	return raw, mainModules, replaces
}

func (b *builder) loadWorkReplaces() []externalReplace {
	workFile, ok := FindGoWorkFile(b.absRoot)
	if !ok {
		return nil
	}
	data, err := readFileUnder(filepath.Dir(workFile), workFile)
	if err != nil {
		return nil
	}
	work, err := modfile.ParseWork(workFile, data, nil)
	if err != nil {
		return nil
	}
	replaces := make([]externalReplace, 0, len(work.Replace))
	for _, rep := range work.Replace {
		replaces = append(replaces, externalReplace{
			oldPath: rep.Old.Path, oldVersion: rep.Old.Version,
			newPath: rep.New.Path, newVersion: rep.New.Version,
		})
	}
	return replaces
}

func replacementFor(path, version string, lists ...[]externalReplace) string {
	for _, list := range lists {
		for _, rep := range list {
			if rep.oldPath != path {
				continue
			}
			if rep.oldVersion != "" && rep.oldVersion != version {
				continue
			}
			if rep.newVersion == "" {
				return rep.newPath
			}
			return rep.newPath + "@" + rep.newVersion
		}
	}
	return ""
}

func containsString(list []string, want string) bool {
	for _, value := range list {
		if value == want {
			return true
		}
	}
	return false
}

// externalModuleFor maps an external import path to its owning module. Imported
// package metadata wins; requirement prefixes cover packages whose metadata
// was not loaded. Paths without a dotted first element and no requirement are
// treated as standard library.
func (b *builder) externalModuleFor(importPath string) externalModuleRef {
	if ref, ok := b.externalModules[importPath]; ok {
		return ref
	}
	best := ""
	for mod := range b.externalRequirements {
		if importPath == mod || strings.HasPrefix(importPath, mod+"/") {
			if len(mod) > len(best) {
				best = mod
			}
		}
	}
	if best != "" {
		ref := externalModuleRef{module: best}
		b.externalModules[importPath] = ref
		return ref
	}
	if isStdlibImportPath(importPath) {
		ref := externalModuleRef{module: stdlibModule, stdlib: true}
		b.externalModules[importPath] = ref
		return ref
	}
	// Unknown modules still appear in import lists under their import path
	// rather than being silently dropped.
	ref := externalModuleRef{module: importPath}
	b.externalModules[importPath] = ref
	return ref
}

func isStdlibImportPath(importPath string) bool {
	if importPath == "C" {
		return true
	}
	first := importPath
	if i := strings.IndexByte(first, '/'); i >= 0 {
		first = first[:i]
	}
	return !strings.Contains(first, ".")
}

// collectExternalImportSites records every import declaration whose target is
// outside the indexed modules. It runs for production and test packages.
func (b *builder) collectExternalImportSites(pkgs []*packages.Package, testOnly bool) {
	for _, p := range pkgs {
		if p == nil || p.Fset == nil {
			continue
		}
		pi, _ := b.pkgInfoFor(p)
		fromMod := ""
		if pi != nil {
			fromMod = pi.ModuleArea
		}
		for _, file := range p.Syntax {
			if file == nil {
				continue
			}
			path := p.Fset.Position(file.Pos()).Filename
			isTest := strings.HasSuffix(path, "_test.go")
			if testOnly && !isTest {
				continue
			}
			for _, spec := range file.Imports {
				toPkg := strings.Trim(spec.Path.Value, `"`)
				if b.inModule(toPkg) {
					continue
				}
				ref := b.externalModuleFor(toPkg)
				if imported := p.Imports[toPkg]; imported != nil && imported.Module != nil && imported.Module.Path != "" && !imported.Module.Main {
					ref = externalModuleRef{module: imported.Module.Path}
					b.externalModules[toPkg] = ref
				}
				pos := p.Fset.Position(spec.Pos())
				site := ExternalImport{
					Module:  ref.module,
					Package: toPkg,
					Stdlib:  ref.stdlib,
					FromPkg: p.PkgPath,
					FromMod: fromMod,
					File:    relFile(b.absRoot, pos.Filename),
					Line:    pos.Line,
					Test:    isTest,
				}
				if spec.Name != nil {
					site.Alias = spec.Name.Name
					switch spec.Name.Name {
					case "_":
						site.Blank = true
						site.Alias = ""
					case ".":
						site.Dot = true
						site.Alias = ""
					}
				}
				b.externalImports = append(b.externalImports, site)
			}
		}
	}
}

// recordExternalUse records one type-checked identifier whose object lives
// outside the indexed modules. Package-qualified names are skipped; the
// selector or dot-imported identifier is the symbol use.
func (b *builder) recordExternalUse(p *packages.Package, srcMod string, id *ast.Ident, obj types.Object, fromFunc string) {
	if obj == nil || obj.Pkg() == nil {
		return
	}
	if _, ok := obj.(*types.PkgName); ok {
		return
	}
	pkgPath := obj.Pkg().Path()
	if b.inModule(pkgPath) {
		return
	}
	kind, symbol := externalSymbol(pkgPath, obj, b.refs.fieldOwners[id])
	if symbol == "" {
		return
	}
	ref := b.externalModuleFor(pkgPath)
	pos := p.Fset.Position(id.Pos())
	b.externalSymbols = append(b.externalSymbols, ExternalSymbolUsage{
		Module:     ref.module,
		Package:    pkgPath,
		Symbol:     symbol,
		Name:       obj.Name(),
		Kind:       kind,
		Stdlib:     ref.stdlib,
		FromPkg:    p.PkgPath,
		FromMod:    srcMod,
		FromFuncID: fromFunc,
		File:       relFile(b.absRoot, pos.Filename),
		Line:       pos.Line,
		Test:       strings.HasSuffix(pos.Filename, "_test.go"),
	})
}

// externalSymbol formats a symbol in govulncheck-compatible notation:
// package.Symbol, package.Type.Field, package.(Type).Method, or
// package.(*Type).Method.
func externalSymbol(pkgPath string, obj types.Object, fieldOwner string) (string, string) {
	switch value := obj.(type) {
	case *types.Func:
		if sig, ok := value.Type().(*types.Signature); ok && sig.Recv() != nil {
			recv := recvTypeName(sig.Recv().Type())
			if recv != "" {
				marker := recv
				if _, ptr := sig.Recv().Type().(*types.Pointer); ptr {
					marker = "*" + recv
				}
				return "method", pkgPath + ".(" + marker + ")." + value.Name()
			}
		}
		return "func", pkgPath + "." + value.Name()
	case *types.TypeName:
		return "type", pkgPath + "." + value.Name()
	case *types.Const:
		return "const", pkgPath + "." + value.Name()
	case *types.Var:
		if value.IsField() {
			owner := fieldOwner
			if owner != "" {
				owner = strings.TrimPrefix(owner, pkgPath+".")
			}
			if owner == "" {
				return "field", pkgPath + "." + value.Name()
			}
			return "field", pkgPath + "." + owner + "." + value.Name()
		}
		return "var", pkgPath + "." + value.Name()
	}
	return "", ""
}

// finishExternalDependencies aggregates usage counters and publishes the
// immutable external snapshot on the index.
func (b *builder) finishExternalDependencies() {
	type aggregate struct {
		importSites  int
		symbolUsages int
		packages     map[string]struct{}
		files        map[string]struct{}
		importers    map[string]struct{}
		symbols      map[string]struct{}
	}
	aggs := map[string]*aggregate{}
	ensure := func(module string) *aggregate {
		agg := aggs[module]
		if agg == nil {
			agg = &aggregate{
				packages:  map[string]struct{}{},
				files:     map[string]struct{}{},
				importers: map[string]struct{}{},
				symbols:   map[string]struct{}{},
			}
			aggs[module] = agg
		}
		return agg
	}
	for _, site := range b.externalImports {
		agg := ensure(site.Module)
		agg.importSites++
		agg.packages[site.Package] = struct{}{}
		agg.files[site.File] = struct{}{}
		agg.importers[site.FromPkg] = struct{}{}
	}
	for i := range b.externalSymbols {
		use := &b.externalSymbols[i]
		agg := ensure(use.Module)
		agg.symbolUsages++
		agg.symbols[use.Symbol] = struct{}{}
		if use.FromFunc == "" && use.FromFuncID != "" {
			use.FromFunc = funcName(b.idx, use.FromFuncID)
		}
	}

	var requirements []ExternalRequirement
	for module, req := range b.externalRequirements {
		agg := aggs[module]
		if agg != nil {
			req.Used = true
			req.ImportSites = agg.importSites
			req.ImportedPackages = len(agg.packages)
			req.Files = len(agg.files)
			req.FanIn = len(agg.importers)
			req.Symbols = len(agg.symbols)
			req.SymbolUsages = agg.symbolUsages
			req.Importers = sortedKeys(agg.importers)
			req.IndirectDirect = req.Indirect && req.Used
		} else if b.externalTransitive[module] {
			req.UsedTransitively = true
		}
		req.Unused = !req.Used && !req.UsedTransitively
		requirements = append(requirements, *req)
	}
	if agg := aggs[stdlibModule]; agg != nil {
		requirements = append(requirements, ExternalRequirement{
			Module:           stdlibModule,
			Direct:           true,
			Stdlib:           true,
			Used:             true,
			ImportedPackages: len(agg.packages),
			ImportSites:      agg.importSites,
			Files:            len(agg.files),
			FanIn:            len(agg.importers),
			Symbols:          len(agg.symbols),
			SymbolUsages:     agg.symbolUsages,
			Importers:        sortedKeys(agg.importers),
		})
	}
	sortExternalRequirements(requirements)

	imports := append([]ExternalImport{}, b.externalImports...)
	sort.Slice(imports, func(i, j int) bool {
		a, c := imports[i], imports[j]
		if a.Module != c.Module {
			return a.Module < c.Module
		}
		if a.Package != c.Package {
			return a.Package < c.Package
		}
		if a.FromPkg != c.FromPkg {
			return a.FromPkg < c.FromPkg
		}
		if a.File != c.File {
			return a.File < c.File
		}
		return a.Line < c.Line
	})
	symbols := append([]ExternalSymbolUsage{}, b.externalSymbols...)
	sort.Slice(symbols, func(i, j int) bool {
		a, c := symbols[i], symbols[j]
		if a.Module != c.Module {
			return a.Module < c.Module
		}
		if a.Package != c.Package {
			return a.Package < c.Package
		}
		if a.Symbol != c.Symbol {
			return a.Symbol < c.Symbol
		}
		if a.FromPkg != c.FromPkg {
			return a.FromPkg < c.FromPkg
		}
		if a.File != c.File {
			return a.File < c.File
		}
		if a.Line != c.Line {
			return a.Line < c.Line
		}
		return a.FromFuncID < c.FromFuncID
	})

	b.idx.ExternalDependencies = &ExternalDependencyIndex{
		Requirements: requirements,
		Imports:      imports,
		Symbols:      symbols,
	}
}

func sortExternalRequirements(requirements []ExternalRequirement) {
	sort.Slice(requirements, func(i, j int) bool {
		return requirements[i].Module < requirements[j].Module
	})
}

// readFileUnder opens name relative to base through os.Root so a tainted
// configuration path cannot escape the indexed tree.
func readFileUnder(base, name string) ([]byte, error) {
	root, err := os.OpenRoot(base)
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()
	rel, err := filepath.Rel(base, name)
	if err != nil || !filepath.IsLocal(rel) {
		return nil, os.ErrInvalid
	}
	file, err := root.Open(rel)
	if err != nil {
		return nil, err
	}
	defer func() { _ = file.Close() }()
	return io.ReadAll(file)
}
