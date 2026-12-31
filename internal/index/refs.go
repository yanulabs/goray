package index

import (
	"go/ast"
	"go/types"
	"strings"

	"golang.org/x/tools/go/packages"
)

// refIndexer owns reference indexing: XRef/call-edge recording, field
// ownership collection, and interface-dispatch expansion. It was extracted
// from builder (#108, second slice) so the reference phase carries its own
// cohesive state; shared builder state is reached through r.b.
type refIndexer struct {
	b *builder

	pendingDispatch []dispatchCall
	fieldOwners     map[*ast.Ident]string
	fieldVarOwner   map[*types.Var]string
}

func newRefIndexer(b *builder) *refIndexer {
	return &refIndexer{
		b:             b,
		fieldOwners:   make(map[*ast.Ident]string),
		fieldVarOwner: make(map[*types.Var]string),
	}
}

func (r *refIndexer) indexReferences(pkgs []*packages.Package, testOnly bool) {
	for _, p := range pkgs {
		pi, ok := r.b.pkgInfoFor(p)
		if !ok || p.TypesInfo == nil || p.Fset == nil {
			continue
		}
		r.indexPackageReferences(p, pi, testOnly)
	}
}

func (r *refIndexer) indexPackageReferences(p *packages.Package, pi *PkgInfo, testOnly bool) {
	srcMod := pi.ModuleArea
	recordUse := func(id *ast.Ident, fromFunc string) {
		r.recordUse(p, srcMod, id, fromFunc)
	}

	for _, file := range p.Syntax {
		if file == nil {
			continue
		}
		isTest := strings.HasSuffix(p.Fset.Position(file.Pos()).Filename, "_test.go")
		if testOnly && !isTest {
			continue
		}
		r.collectFieldOwners(p, file)
		for _, decl := range file.Decls {
			switch d := decl.(type) {
			case *ast.FuncDecl:
				r.indexFuncBody(p, pi, d, recordUse)
			case *ast.GenDecl:
				r.indexGenDecl(p, d, recordUse)
			}
		}
	}
}

// indexGenDecl records package-level type and var/const initializer uses.
// Initializer calls, composite literals, and function values are attributed to
// the declared variable (or the package init ID when the declaration is blank)
// so call graphs and impact analysis see package initialization work.
func (r *refIndexer) indexGenDecl(p *packages.Package, decl *ast.GenDecl, recordUse func(*ast.Ident, string)) {
	for _, spec := range decl.Specs {
		switch s := spec.(type) {
		case *ast.TypeSpec:
			// Attribute declaration references (field types, embedded
			// interfaces, constraints) to the declared type itself so
			// reference edges between types exist for reachability and
			// symbol-cycle analysis.
			ownerID := ""
			if obj := p.TypesInfo.Defs[s.Name]; obj != nil {
				if id := r.b.symbolIDFor(obj); id != "" && r.b.idx.Symbols[id] != nil {
					ownerID = id
				}
			}
			inspectIdents(s, func(id *ast.Ident) { recordUse(id, ownerID) })
		case *ast.ValueSpec:
			callerID := r.valueSpecOwner(p, s)
			if s.Type != nil {
				inspectIdents(s.Type, func(id *ast.Ident) { recordUse(id, callerID) })
			}
			for _, value := range s.Values {
				r.indexPackageValue(p, callerID, value, recordUse)
			}
		default:
			inspectIdents(spec, func(id *ast.Ident) { recordUse(id, "") })
		}
	}
}

func (r *refIndexer) valueSpecOwner(p *packages.Package, spec *ast.ValueSpec) string {
	for _, name := range spec.Names {
		obj := p.TypesInfo.Defs[name]
		if obj == nil || obj.Pkg() == nil || obj.Parent() != p.Types.Scope() {
			continue
		}
		if id := r.b.symbolIDFor(obj); id != "" && r.b.idx.Symbols[id] != nil {
			return id
		}
	}
	return p.PkgPath + ".init"
}

func (r *refIndexer) indexPackageValue(p *packages.Package, callerID string, value ast.Expr, recordUse func(*ast.Ident, string)) {
	if value == nil {
		return
	}
	ast.Inspect(value, func(node ast.Node) bool {
		switch x := node.(type) {
		case *ast.Ident:
			recordUse(x, callerID)
			r.recordFuncValue(p, callerID, x)
		case *ast.CompositeLit:
			r.recordComposite(p, callerID, x)
		case *ast.CallExpr:
			r.recordCall(p, callerID, x)
		}
		return true
	})
}

func (r *refIndexer) recordUse(p *packages.Package, srcMod string, id *ast.Ident, fromFunc string) {
	obj := p.TypesInfo.Uses[id]
	if obj == nil || obj.Pkg() == nil {
		return
	}
	if !r.b.inModule(obj.Pkg().Path()) {
		r.b.recordExternalUse(p, srcMod, id, obj, fromFunc)
		return
	}
	targetID := symbolID(obj)
	if field, ok := obj.(*types.Var); ok && field.IsField() {
		owner := r.fieldOwners[id]
		if owner == "" {
			return
		}
		targetID = owner + "." + field.Name()
	}
	target, ok := r.b.idx.Symbols[targetID]
	if !ok {
		return
	}
	pos := p.Fset.Position(id.Pos())
	test := strings.HasSuffix(pos.Filename, "_test.go")
	r.b.idx.XRefs[target.ID] = append(r.b.idx.XRefs[target.ID], XRef{
		TargetID:   target.ID,
		FromPkg:    p.PkgPath,
		FromMod:    srcMod,
		FromFuncID: fromFunc,
		File:       relFile(r.b.absRoot, pos.Filename),
		Line:       pos.Line,
		Test:       test,
	})
	// Architecture edges describe production structure. Test files routinely
	// import many modules (gate/e2e suites), which would manufacture module
	// cycles that do not exist in production. Test references remain available
	// through XRefs, impact analysis, explain_dependency(include_tests=true),
	// and test coverage.
	if !test && srcMod != "" && target.ModuleArea != "" && srcMod != target.ModuleArea {
		addNested(r.b.modOut, srcMod, target.ModuleArea, target.Name)
		addNested(r.b.modIn, target.ModuleArea, srcMod, target.Name)
	}
}

// collectFieldOwners maps each selector/key identifier to the named struct
// that declares the referenced field. Doing it in one pass keeps recordUse
// linear instead of rescanning every file for every identifier.
func (r *refIndexer) collectFieldOwners(p *packages.Package, file *ast.File) {
	if p.TypesInfo == nil {
		return
	}
	ast.Inspect(file, func(node ast.Node) bool {
		switch x := node.(type) {
		case *ast.SelectorExpr:
			if sel := p.TypesInfo.Selections[x]; sel != nil {
				if field, ok := sel.Obj().(*types.Var); ok && field.IsField() {
					if owner := r.fieldOwnerFor(sel.Recv(), field); owner != "" {
						r.fieldOwners[x.Sel] = owner
					}
				}
			}
		case *ast.CompositeLit:
			litType := p.TypesInfo.TypeOf(x)
			for _, elt := range x.Elts {
				kv, ok := elt.(*ast.KeyValueExpr)
				if !ok {
					continue
				}
				key, ok := kv.Key.(*ast.Ident)
				if !ok {
					continue
				}
				if field, ok := p.TypesInfo.Uses[key].(*types.Var); ok && field.IsField() {
					if owner := r.fieldOwnerFor(litType, field); owner != "" {
						r.fieldOwners[key] = owner
					}
				}
			}
		}
		return true
	})
}

// fieldOwnerFor resolves the declaring struct ID for a field object. Pointer
// identity works within one type-checking universe, but generic instantiations
// and packages loaded in separate passes (workspaces and incremental merges)
// expose distinct *types.Var objects for the same field. Origin normalization
// covers generics; the structural lookup covers export-data boundaries.
func (r *refIndexer) fieldOwnerFor(recv types.Type, field *types.Var) string {
	if field == nil {
		return ""
	}
	if owner := r.fieldVarOwner[field.Origin()]; owner != "" {
		return owner
	}
	if recv == nil {
		return ""
	}
	return declaringFieldTypeID(recv, field.Name(), field.Pkg())
}

// declaringFieldTypeID walks the embedded-field index path returned by
// types.LookupFieldOrMethod to find the struct type that declares name.
func declaringFieldTypeID(recv types.Type, name string, pkg *types.Package) string {
	obj, index, _ := types.LookupFieldOrMethod(recv, true, pkg, name)
	if obj == nil || len(index) == 0 {
		return ""
	}
	cur := recv
	if ptr, ok := cur.(*types.Pointer); ok {
		cur = ptr.Elem()
	}
	for _, i := range index[:len(index)-1] {
		st := structUnderlying(cur)
		if st == nil || i < 0 || i >= st.NumFields() {
			return ""
		}
		cur = st.Field(i).Type()
		if ptr, ok := cur.(*types.Pointer); ok {
			cur = ptr.Elem()
		}
	}
	return namedTypeID(cur)
}

func structUnderlying(t types.Type) *types.Struct {
	switch typ := t.(type) {
	case *types.Named:
		if st, ok := typ.Underlying().(*types.Struct); ok {
			return st
		}
	case *types.Alias:
		if st, ok := typ.Underlying().(*types.Struct); ok {
			return st
		}
	case *types.Struct:
		return typ
	}
	return nil
}

func namedTypeID(t types.Type) string {
	if ptr, ok := t.(*types.Pointer); ok {
		t = ptr.Elem()
	}
	switch named := t.(type) {
	case *types.Named:
		if obj := named.Obj(); obj != nil && obj.Pkg() != nil {
			return obj.Pkg().Path() + "." + obj.Name()
		}
	case *types.Alias:
		if obj := named.Obj(); obj != nil && obj.Pkg() != nil {
			return obj.Pkg().Path() + "." + obj.Name()
		}
	}
	return ""
}

func (r *refIndexer) indexFuncBody(
	p *packages.Package,
	pi *PkgInfo,
	d *ast.FuncDecl,
	recordUse func(*ast.Ident, string),
) {
	callerID := ""
	if obj := p.TypesInfo.Defs[d.Name]; obj != nil {
		callerID = r.b.symbolIDFor(obj)
	}
	if d.Type != nil {
		inspectIdents(d.Type, func(id *ast.Ident) { recordUse(id, callerID) })
	}
	if d.Body == nil {
		return
	}
	r.b.collectFuncEffects(p, d, callerID)

	ast.Inspect(d.Body, func(node ast.Node) bool {
		switch x := node.(type) {
		case *ast.GoStmt:
			r.countGoroutine(pi)
		case *ast.Ident:
			recordUse(x, callerID)
			r.recordFuncValue(p, callerID, x)
		case *ast.CompositeLit:
			r.recordComposite(p, callerID, x)
		case *ast.CallExpr:
			r.recordCall(p, callerID, x)
		}
		return true
	})
}

func (r *refIndexer) recordComposite(p *packages.Package, callerID string, lit *ast.CompositeLit) {
	if p.TypesInfo == nil || p.Fset == nil {
		return
	}
	typeID := namedTypeID(p.TypesInfo.TypeOf(lit))
	if typeID == "" || r.b.idx.Symbols[typeID] == nil {
		return
	}
	pos := p.Fset.Position(lit.Pos())
	unkeyed := false
	for _, elt := range lit.Elts {
		if _, ok := elt.(*ast.KeyValueExpr); !ok {
			unkeyed = true
			break
		}
	}
	r.b.idx.CompositeLiterals[typeID] = append(r.b.idx.CompositeLiterals[typeID], CompositeSite{
		TypeID:   typeID,
		FromPkg:  p.PkgPath,
		FromMod:  r.pkgModule(p.PkgPath),
		FromFunc: callerID,
		File:     relFile(r.b.absRoot, pos.Filename),
		Line:     pos.Line,
		Unkeyed:  unkeyed,
		Test:     strings.HasSuffix(pos.Filename, "_test.go"),
	})
}

func (r *refIndexer) recordCall(p *packages.Package, callerID string, call *ast.CallExpr) {
	if callerID == "" {
		return
	}
	id := calledIdent(call.Fun)
	if id == nil {
		return
	}
	r.recordInterfaceDispatch(p, callerID, call)
	fn, ok := p.TypesInfo.Uses[id].(*types.Func)
	if !ok || fn.Pkg() == nil || !r.b.inModule(fn.Pkg().Path()) {
		return
	}
	calleeID := r.b.symbolIDFor(fn)
	if r.b.idx.Symbols[calleeID] == nil {
		return
	}
	addPair(r.b.callees, callerID, calleeID)
	addPair(r.b.callers, calleeID, callerID)
	r.setEdgeKind(callerID, calleeID, CallEdge{Kind: "direct"})
}

// recordFuncValue records a function or method referenced as a value rather
// than called: callbacks, handler registrations, sort comparators, conversion
// arguments, and dispatch-table entries. The func_value edge keeps call graphs
// and static test reachability complete without inventing a call site.
func (r *refIndexer) recordFuncValue(p *packages.Package, callerID string, id *ast.Ident) {
	if callerID == "" || p.TypesInfo == nil || id == nil {
		return
	}
	fn, ok := p.TypesInfo.Uses[id].(*types.Func)
	if !ok || fn == nil || fn.Pkg() == nil || !r.b.inModule(fn.Pkg().Path()) {
		return
	}
	calleeID := r.b.symbolIDFor(fn)
	if calleeID == "" || r.b.idx.Symbols[calleeID] == nil {
		return
	}
	addPair(r.b.callees, callerID, calleeID)
	addPair(r.b.callers, calleeID, callerID)
	r.setEdgeKind(callerID, calleeID, CallEdge{Kind: "func_value"})
}

func (r *refIndexer) setEdgeKind(from, to string, edge CallEdge) {
	key := from + "\x00" + to
	if existing, ok := r.b.edgeKinds[key]; ok && existing.Kind == "direct" {
		return
	}
	r.b.edgeKinds[key] = edge
}

// recordInterfaceDispatch expands an interface method call to the concrete
// implementations known from go/types. In-module interfaces resolve through
// the implementation matrix (IfaceImpls); interfaces declared outside the
// indexed module (e.g. net/http.Handler) are queued for expansion against
// the concrete probes in applyDispatchEdges, bounded per method.
func (r *refIndexer) recordInterfaceDispatch(p *packages.Package, callerID string, call *ast.CallExpr) {
	sel := selectorExpr(call.Fun)
	if sel == nil || p.TypesInfo == nil {
		return
	}
	selection := p.TypesInfo.Selections[sel]
	if selection == nil {
		return
	}
	iface, ok := selection.Recv().Underlying().(*types.Interface)
	if !ok {
		return
	}
	fn, ok := selection.Obj().(*types.Func)
	if !ok || fn == nil {
		return
	}
	sigHash := r.b.canonical.canonicalSignatureHash(fn.Name(), fn.Type())
	var ifaceIDs []string
	if id := namedTypeID(selection.Recv()); id != "" {
		if sym := r.b.idx.Symbols[id]; sym != nil && sym.Kind == "interface" {
			ifaceIDs = []string{id}
		}
	}
	if len(ifaceIDs) == 0 {
		if id := r.b.ifaceOwner[fn]; id != "" {
			ifaceIDs = []string{id}
		} else if fn.Pkg() != nil {
			ifaceIDs = r.b.ifaceMethod[fn.Pkg().Path()+"."+fn.Name()]
		}
	}
	if len(ifaceIDs) > 0 {
		for _, ifaceID := range ifaceIDs {
			r.pendingDispatch = append(r.pendingDispatch, dispatchCall{
				caller: callerID, iface: ifaceID, method: fn.Name(), sigHash: sigHash,
			})
		}
		return
	}
	// External interface (declared outside the indexed module, or an
	// anonymous interface): expand against concrete probes at apply time.
	pos := p.Fset.Position(sel.Pos())
	r.pendingDispatch = append(r.pendingDispatch, dispatchCall{
		caller:        callerID,
		method:        fn.Name(),
		sigHash:       sigHash,
		externalIface: iface,
		via:           types.TypeString(selection.Recv(), func(pkg *types.Package) string { return pkg.Path() }),
		fromPkg:       p.PkgPath,
		file:          relFile(r.b.absRoot, pos.Filename),
		line:          pos.Line,
		test:          strings.HasSuffix(pos.Filename, "_test.go"),
	})
}

type dispatchCall struct {
	caller  string
	iface   string
	method  string
	sigHash string

	// externalIface is set when the receiver's static type is an interface
	// declared outside the indexed module (or anonymous); via is its
	// qualified label for CallEdge.Via. fromPkg/file/line/test carry the
	// call-site provenance used to record an XRef for the expanded edge.
	externalIface *types.Interface
	via           string
	fromPkg       string
	file          string
	line          int
	test          bool
}

// maxExternalDispatchImpls bounds fan-out when expanding one external
// interface method to in-module implementations. Dispatch sites whose
// interface has more implementations than the bound are not expanded.
const maxExternalDispatchImpls = 64

// applyDispatchEdges expands interface call sites after the implementation
// matrix is complete. References are indexed before matchInterfaces runs.
func (r *refIndexer) applyDispatchEdges() {
	externalCache := map[string][]string{}
	for _, call := range r.pendingDispatch {
		impls := make([]string, 0)
		if call.externalIface != nil {
			key := call.via + "\x00" + call.method
			cached, computed := externalCache[key]
			if !computed {
				cached = r.externalDispatchMethods(call.externalIface, call.method)
				externalCache[key] = cached
			}
			for _, methodID := range cached {
				impls = append(impls, methodID)
				addPair(r.b.callees, call.caller, methodID)
				addPair(r.b.callers, methodID, call.caller)
				r.setEdgeKind(call.caller, methodID, CallEdge{Kind: "interface_dispatch", Via: call.via})
				r.appendDispatchRef(call, methodID)
			}
			r.b.addSummaryDispatchSite(call.caller, summaryDispatchSite{
				iface: call.via, method: call.method,
				sigHash: call.sigHash, impls: impls,
			})
			continue
		}
		for _, match := range r.b.idx.IfaceImpls[call.iface] {
			methodID := match.MethodIDs[call.method]
			if methodID == "" {
				// Compatibility for indexes built before exact method maps
				// existed: fall back to the concrete receiver's method ID.
				methodID = match.TypeID + "." + call.method
			}
			if r.b.idx.Symbols[methodID] == nil {
				continue
			}
			impls = append(impls, methodID)
			addPair(r.b.callees, call.caller, methodID)
			addPair(r.b.callers, methodID, call.caller)
			r.setEdgeKind(call.caller, methodID, CallEdge{Kind: "interface_dispatch", Via: call.iface})
		}
		r.b.addSummaryDispatchSite(call.caller, summaryDispatchSite{
			iface: call.iface, method: call.method,
			sigHash: call.sigHash, impls: impls,
		})
	}
}

func (b *builder) addSummaryDispatchSite(caller string, site summaryDispatchSite) {
	if caller == "" {
		return
	}
	if b.summaryDispatch == nil {
		b.summaryDispatch = map[string][]summaryDispatchSite{}
	}
	b.summaryDispatch[caller] = append(b.summaryDispatch[caller], site)
}

// externalDispatchMethods returns the in-module method IDs implementing one
// external interface method, using the same instantiated concrete probes as
// the in-module implementation matrix. Results over the fan-out bound are
// reported as none so ubiquitous interfaces cannot flood the call graph.
func (r *refIndexer) externalDispatchMethods(iface *types.Interface, method string) []string {
	iface.Complete()
	var out []string
	for _, probe := range r.b.concreteProbes {
		set := r.externalDispatchSet(probe, iface)
		if set == nil {
			continue
		}
		for i := 0; i < set.Len(); i++ {
			fn, ok := set.At(i).Obj().(*types.Func)
			if !ok || fn.Name() != method {
				continue
			}
			methodID := r.b.symbolIDFor(fn)
			if methodID != "" && r.b.idx.Symbols[methodID] != nil {
				out = append(out, methodID)
			}
			break
		}
		if len(out) > maxExternalDispatchImpls {
			return nil
		}
	}
	return out
}

// externalDispatchSet returns the probe method set satisfying iface (value
// set preferred, pointer set otherwise), or nil when neither does.
func (r *refIndexer) externalDispatchSet(probe concreteProbe, iface *types.Interface) *types.MethodSet {
	if probe.valueType != nil && probe.valueSet != nil && r.b.safeImplements(probe.valueType, iface) {
		return probe.valueSet
	}
	if probe.ptrType != nil && probe.ptrSet != nil && r.b.safeImplements(probe.ptrType, iface) {
		return probe.ptrSet
	}
	return nil
}

// appendDispatchRef records an XRef for one expanded external dispatch edge
// so get_references and impact analysis see the concrete call site.
func (r *refIndexer) appendDispatchRef(call dispatchCall, methodID string) {
	fromMod := ""
	if sym := r.b.idx.Symbols[call.caller]; sym != nil {
		fromMod = sym.ModuleArea
	}
	r.b.idx.XRefs[methodID] = append(r.b.idx.XRefs[methodID], XRef{
		TargetID:   methodID,
		FromPkg:    call.fromPkg,
		FromMod:    fromMod,
		FromFuncID: call.caller,
		File:       call.file,
		Line:       call.line,
		Test:       call.test,
	})
}

func selectorExpr(expr ast.Expr) *ast.SelectorExpr {
	for {
		switch e := expr.(type) {
		case *ast.ParenExpr:
			expr = e.X
		case *ast.IndexExpr:
			expr = e.X
		case *ast.IndexListExpr:
			expr = e.X
		case *ast.SelectorExpr:
			return e
		default:
			return nil
		}
	}
}

// collectImportSites records every import declaration, including blank and dot
// imports. It runs for production and test packages.
func (r *refIndexer) collectImportSites(pkgs []*packages.Package, testOnly bool) {
	for _, p := range pkgs {
		if p.Fset == nil {
			continue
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
				if !r.b.inModule(toPkg) {
					continue
				}
				pos := p.Fset.Position(spec.Pos())
				site := ImportSite{
					FromPkg: p.PkgPath,
					ToPkg:   toPkg,
					File:    relFile(r.b.absRoot, pos.Filename),
					Line:    pos.Line,
					Test:    isTest,
				}
				if spec.Name != nil {
					site.Name = spec.Name.Name
					switch spec.Name.Name {
					case "_":
						site.Blank = true
					case ".":
						site.Dot = true
					default:
						site.Alias = spec.Name.Name
					}
				}
				r.b.idx.ImportSites = append(r.b.idx.ImportSites, site)
			}
		}
	}
}

func (r *refIndexer) countGoroutine(pi *PkgInfo) {
	pi.Goroutines++
	if pi.ModuleArea != "" {
		r.b.module(pi.ModuleArea).Goroutines++
	}
}

func (r *refIndexer) pkgModule(pkgPath string) string {
	if pi := r.b.idx.Packages[pkgPath]; pi != nil {
		return pi.ModuleArea
	}
	return ""
}
