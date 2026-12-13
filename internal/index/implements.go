package index

import (
	"go/token"
	"go/types"

	"golang.org/x/tools/go/packages"
)

type concreteType struct {
	id    string
	named *types.Named
	sym   *Symbol
	value *types.MethodSet
	ptr   *types.MethodSet
}

type ifaceType struct {
	id    string
	iface *types.Interface
	// origin is the declared type (usually *types.Named) that carries the
	// interface's type parameters. It is instantiated to match generic
	// interfaces against candidate implementations. It is nil for predeclared
	// interfaces such as error.
	origin types.Type
	params *types.TypeParamList
	sym    *Symbol
}

func newIfaceType(id string, origin types.Type, iface *types.Interface, sym *Symbol) ifaceType {
	return ifaceType{id: id, iface: iface, origin: origin, params: declaredTypeParams(origin), sym: sym}
}

// declaredTypeParams returns the type parameters of a named or aliased
// declaration, or nil for non-generic types.
func declaredTypeParams(t types.Type) *types.TypeParamList {
	switch x := t.(type) {
	case *types.Named:
		return x.TypeParams()
	case *types.Alias:
		return x.TypeParams()
	}
	return nil
}

func newConcreteType(id string, named *types.Named, sym *Symbol) concreteType {
	return concreteType{
		id:    id,
		named: named,
		sym:   sym,
		value: types.NewMethodSet(named),
		ptr:   types.NewMethodSet(types.NewPointer(named)),
	}
}

// collectImportedInterfaces gathers every non-empty interface visible to the
// module: module-local declarations, exported interfaces from directly imported
// packages (stdlib and third-party), and the predeclared error interface.
// Empty interfaces are excluded because any type satisfies them.
func (b *builder) collectImportedInterfaces(pkgs []*packages.Package) {
	seen := map[string]bool{}
	add := func(id string, origin types.Type, iface *types.Interface, sym *Symbol) {
		if iface == nil || iface.NumMethods() == 0 || seen[id] {
			return
		}
		seen[id] = true
		b.visibleIfaces = append(b.visibleIfaces, newIfaceType(id, origin, iface, sym))
	}

	for _, local := range b.ifaces {
		add(local.id, local.origin, local.iface, local.sym)
	}
	if obj := types.Universe.Lookup("error"); obj != nil {
		if tn, ok := obj.(*types.TypeName); ok {
			if iface, ok := tn.Type().Underlying().(*types.Interface); ok {
				add("builtin:error", nil, iface, &Symbol{ID: "builtin:error", Name: "error"})
			}
		}
	}
	for _, p := range pkgs {
		if !b.inModule(p.PkgPath) || p.Types == nil {
			continue
		}
		for _, imported := range p.Types.Imports() {
			if imported == nil {
				continue
			}
			impPath := imported.Path()
			scope := imported.Scope()
			for _, name := range scope.Names() {
				if !token.IsExported(name) {
					continue
				}
				tn, ok := scope.Lookup(name).(*types.TypeName)
				if !ok {
					continue
				}
				iface, ok := tn.Type().Underlying().(*types.Interface)
				if !ok || iface.NumMethods() == 0 {
					continue
				}
				add(impPath+"."+name, tn.Type(), iface, &Symbol{ID: impPath + "." + name, Name: name, PkgPath: impPath})
			}
		}
	}
}

// safeImplements guards against types.Implements panics on uninstantiated
// generic or otherwise incomplete types. A recovered panic is recorded on
// the snapshot (see panics.go) and reported as "does not implement".
func (b *builder) safeImplements(t types.Type, iface *types.Interface) (ok bool) {
	defer func() {
		if recovered := recover(); recovered != nil {
			b.recordRecoveredPanic("safeImplements", panicTarget(t), recovered)
			ok = false
		}
	}()
	implements := b.implementsFunc
	if implements == nil {
		implements = types.Implements
	}
	return implements(t, iface)
}

// safeInstantiate instantiates orig and reports whether the operation
// succeeded. go/types panics for non-generic or otherwise malformed origins;
// generic matching treats those declarations as non-implementable instead.
func (b *builder) safeInstantiate(orig types.Type, targs []types.Type, validate bool) (inst types.Type, ok bool) {
	defer func() {
		if recovered := recover(); recovered != nil {
			b.recordRecoveredPanic("safeInstantiate", panicTarget(orig), recovered)
			inst, ok = nil, false
		}
	}()
	instantiate := b.instantiateFunc
	if instantiate == nil {
		instantiate = types.Instantiate
	}
	inst, err := instantiate(nil, orig, targs, validate)
	if err != nil || inst == nil {
		return nil, false
	}
	return inst, true
}

func typeParamsSlice(params *types.TypeParamList) []types.Type {
	if params == nil || params.Len() == 0 {
		return nil
	}
	out := make([]types.Type, params.Len())
	for i := range out {
		out[i] = params.At(i)
	}
	return out
}

// concreteProbe is a concrete type plus the method sets used for matching.
// Generic types are instantiated with their own type parameters so go/types
// can compare signatures that refer to them. Method sets built directly from
// an uninstantiated generic carry fresh type-parameter objects, so probes are
// also the source for structural unification against generic interfaces.
type concreteProbe struct {
	typ       concreteType
	valueType types.Type
	ptrType   types.Type
	valueSet  *types.MethodSet
	ptrSet    *types.MethodSet
}

func (b *builder) newConcreteProbe(typ concreteType) concreteProbe {
	probe := concreteProbe{typ: typ, valueSet: typ.value, ptrSet: typ.ptr}
	if typ.named == nil {
		return probe
	}
	probe.valueType = typ.named
	probe.ptrType = types.NewPointer(typ.named)
	params := typ.named.TypeParams()
	if params == nil || params.Len() == 0 {
		return probe
	}
	// A generic named type is not a valid value type on its own. Instantiating
	// it with its own type parameters yields C[T] whose method set can be
	// compared with instantiated interfaces. Validation is unnecessary (and
	// can be fragile for self-referential constraints); interface constraints
	// are checked when the interface is instantiated instead.
	if inst, ok := b.safeInstantiate(typ.named, typeParamsSlice(params), false); ok {
		probe.valueType = inst
		probe.ptrType = types.NewPointer(inst)
		probe.valueSet = types.NewMethodSet(inst)
		probe.ptrSet = types.NewMethodSet(probe.ptrType)
	}
	return probe
}

// ifaceMatch records the method set that satisfied an interface and the exact
// (possibly instantiated) interface that was used for the check.
type ifaceMatch struct {
	iface   *types.Interface
	methods *types.MethodSet
	viaPtr  bool
}

// matchTypeIface reports whether typ implements iface. Non-generic interfaces
// use types.Implements on an instantiated probe of the concrete type. Generic
// interfaces are instantiated from type arguments inferred by structurally
// unifying the interface and concrete method signatures; constrained type
// arguments are validated by types.Instantiate. Any go/types panic is treated
// as "does not implement" so indexing never crashes on malformed generics.
func (b *builder) matchTypeIface(probe concreteProbe, iface ifaceType) (match ifaceMatch, ok bool) {
	defer func() {
		if recovered := recover(); recovered != nil {
			target := panicTarget(probe.valueType)
			if target == "" {
				target = panicTarget(iface.origin)
			}
			b.recordRecoveredPanic("matchTypeIface", target, recovered)
			match, ok = ifaceMatch{}, false
		}
	}()
	if iface.iface == nil || probe.ptrSet == nil {
		return ifaceMatch{}, false
	}
	required := iface.iface.NumMethods()
	if probe.ptrSet.Len() < required {
		return ifaceMatch{}, false
	}

	if iface.params == nil || iface.params.Len() == 0 {
		if probe.valueSet.Len() >= required && b.safeImplements(probe.valueType, iface.iface) {
			return ifaceMatch{iface: iface.iface, methods: probe.valueSet}, true
		}
		if b.safeImplements(probe.ptrType, iface.iface) {
			return ifaceMatch{iface: iface.iface, methods: probe.ptrSet, viaPtr: true}, true
		}
		return ifaceMatch{}, false
	}

	// Interfaces with embedded type terms (constraints) cannot be used as
	// value types, so no type can implement them.
	if !iface.iface.IsMethodSet() {
		return ifaceMatch{}, false
	}
	for _, args := range ifaceArgCandidates(probe, iface) {
		inst, instantiated := b.safeInstantiate(iface.origin, args, true)
		if !instantiated {
			continue
		}
		instIface, isIface := inst.Underlying().(*types.Interface)
		if !isIface || !instIface.IsMethodSet() {
			continue
		}
		if probe.valueSet.Len() >= required && b.safeImplements(probe.valueType, instIface) {
			return ifaceMatch{iface: instIface, methods: probe.valueSet}, true
		}
		if b.safeImplements(probe.ptrType, instIface) {
			return ifaceMatch{iface: instIface, methods: probe.ptrSet, viaPtr: true}, true
		}
	}
	return ifaceMatch{}, false
}

// ifaceArgCandidates returns possible type arguments for a generic interface.
// The first candidate comes from unifying method signatures, which handles
// non-generic implementations and parameter permutation. The remaining
// candidates cover cases where a type parameter is only constrained (not
// structurally implied) by a method signature.
func ifaceArgCandidates(probe concreteProbe, iface ifaceType) [][]types.Type {
	count := iface.params.Len()
	candidates := make([][]types.Type, 0, 3)
	add := func(args []types.Type) {
		if len(args) != count {
			return
		}
		for _, seen := range candidates {
			same := true
			for i := range args {
				if !types.Identical(args[i], seen[i]) {
					same = false
					break
				}
			}
			if same {
				return
			}
		}
		candidates = append(candidates, args)
	}

	if args, ok := inferIfaceArgs(probe, iface); ok {
		add(args)
	}
	if tp := probe.typ.named.TypeParams(); tp != nil && tp.Len() == count {
		add(typeParamsSlice(tp))
	}
	add(typeParamsSlice(iface.params))
	return candidates
}

// inferIfaceArgs structurally unifies interface method signatures with the
// concrete type's method set and solves for the interface's type parameters.
// Value methods are tried first, then pointer methods. The probe's method sets
// are used because method sets built from an uninstantiated generic type carry
// fresh type-parameter objects that do not compare identical to the
// declaration's parameters.
func inferIfaceArgs(probe concreteProbe, iface ifaceType) ([]types.Type, bool) {
	for _, methods := range []*types.MethodSet{probe.valueSet, probe.ptrSet} {
		if methods == nil {
			continue
		}
		if args, ok := inferIfaceArgsFromMethodSet(methods, iface); ok {
			return args, true
		}
	}
	return nil, false
}

func inferIfaceArgsFromMethodSet(methods *types.MethodSet, iface ifaceType) ([]types.Type, bool) {
	unifier := newTypeUnifier(iface.params)
	for i := 0; i < iface.iface.NumMethods(); i++ {
		want := iface.iface.Method(i)
		sel := methods.Lookup(want.Pkg(), want.Name())
		if sel == nil {
			return nil, false
		}
		got, ok := sel.Obj().(*types.Func)
		if !ok || got == nil {
			return nil, false
		}
		if !unifier.unify(want.Type(), got.Type()) {
			return nil, false
		}
	}
	return unifier.result()
}

// typeUnifier binds interface type parameters to concrete types while walking
// matching method signatures. Composite types are compared structurally so
// that parameters nested in slices, maps, functions, and instantiated named
// types are also solved. Symbols that do not belong to a type parameter must
// be identical.
type typeUnifier struct {
	params []*types.TypeParam
	bound  []types.Type
}

func newTypeUnifier(params *types.TypeParamList) *typeUnifier {
	if params == nil {
		return &typeUnifier{}
	}
	u := &typeUnifier{
		params: make([]*types.TypeParam, params.Len()),
		bound:  make([]types.Type, params.Len()),
	}
	for i := range u.params {
		u.params[i] = params.At(i)
	}
	return u
}

func (u *typeUnifier) result() ([]types.Type, bool) {
	out := make([]types.Type, len(u.bound))
	for i, arg := range u.bound {
		if arg == nil {
			// Parameters that do not occur in any method signature are
			// unconstrained by the implementation. Using the parameter itself
			// as the witness satisfies its own constraint and keeps the
			// instantiation valid.
			if i >= len(u.params) {
				return nil, false
			}
			arg = u.params[i]
		}
		out[i] = arg
	}
	return out, true
}

func (u *typeUnifier) paramIndex(tp *types.TypeParam) int {
	for i, candidate := range u.params {
		if candidate == tp {
			return i
		}
	}
	return -1
}

func (u *typeUnifier) unify(a, b types.Type) bool {
	if a == nil || b == nil {
		return false
	}
	a = types.Unalias(a)
	b = types.Unalias(b)
	if types.Identical(a, b) {
		return true
	}
	if tp, ok := a.(*types.TypeParam); ok {
		return u.bindTypeParam(tp, b)
	}
	if matched, handled := u.unifyContainer(a, b); handled {
		return matched
	}
	return u.unifyComposite(a, b)
}

func (u *typeUnifier) bindTypeParam(tp *types.TypeParam, b types.Type) bool {
	i := u.paramIndex(tp)
	if i < 0 {
		return false
	}
	if u.bound[i] == nil {
		u.bound[i] = b
		return true
	}
	return types.Identical(u.bound[i], b)
}

// unifyContainer handles composite types whose only identity-bearing
// component is an element, key, or direction.
func (u *typeUnifier) unifyContainer(a, b types.Type) (matched, handled bool) {
	switch a := a.(type) {
	case *types.Pointer:
		b, ok := b.(*types.Pointer)
		return ok && u.unify(a.Elem(), b.Elem()), true
	case *types.Slice:
		b, ok := b.(*types.Slice)
		return ok && u.unify(a.Elem(), b.Elem()), true
	case *types.Array:
		b, ok := b.(*types.Array)
		return ok && a.Len() == b.Len() && u.unify(a.Elem(), b.Elem()), true
	case *types.Map:
		b, ok := b.(*types.Map)
		return ok && u.unify(a.Key(), b.Key()) && u.unify(a.Elem(), b.Elem()), true
	case *types.Chan:
		b, ok := b.(*types.Chan)
		return ok && a.Dir() == b.Dir() && u.unify(a.Elem(), b.Elem()), true
	}
	return false, false
}

// unifyComposite handles signatures, structs, instantiated named types, and
// interface literals. Symbols are compared by declaration identity so
// structurally similar but unrelated named types do not unify.
func (u *typeUnifier) unifyComposite(a, b types.Type) bool {
	switch a := a.(type) {
	case *types.Signature:
		b, ok := b.(*types.Signature)
		return ok && a.Variadic() == b.Variadic() &&
			u.unifyTuple(a.Params(), b.Params()) && u.unifyTuple(a.Results(), b.Results())
	case *types.Struct:
		return u.unifyStruct(a, b)
	case *types.Named:
		return u.unifyNamed(a, b)
	case *types.Interface:
		return u.unifyInterface(a, b)
	}
	return false
}

func (u *typeUnifier) unifyStruct(a *types.Struct, b types.Type) bool {
	bStruct, ok := b.(*types.Struct)
	if !ok || a.NumFields() != bStruct.NumFields() {
		return false
	}
	for i := 0; i < a.NumFields(); i++ {
		af, bf := a.Field(i), bStruct.Field(i)
		if af.Name() != bf.Name() || af.Embedded() != bf.Embedded() || a.Tag(i) != bStruct.Tag(i) {
			return false
		}
		if !af.Exported() && !samePkg(af.Pkg(), bf.Pkg()) {
			return false
		}
		if !u.unify(af.Type(), bf.Type()) {
			return false
		}
	}
	return true
}

func (u *typeUnifier) unifyNamed(a *types.Named, b types.Type) bool {
	bNamed, ok := b.(*types.Named)
	if !ok || a.Obj() != bNamed.Obj() {
		return false
	}
	aArgs, bArgs := a.TypeArgs(), bNamed.TypeArgs()
	if aArgs.Len() != bArgs.Len() {
		return false
	}
	for i := 0; i < aArgs.Len(); i++ {
		if !u.unify(aArgs.At(i), bArgs.At(i)) {
			return false
		}
	}
	return true
}

func (u *typeUnifier) unifyInterface(a *types.Interface, b types.Type) bool {
	bIface, ok := b.(*types.Interface)
	if !ok || a.NumMethods() != bIface.NumMethods() {
		return false
	}
	for i := 0; i < a.NumMethods(); i++ {
		am, bm := a.Method(i), bIface.Method(i)
		if am.Name() != bm.Name() || !samePkg(am.Pkg(), bm.Pkg()) {
			return false
		}
		if !u.unify(am.Type(), bm.Type()) {
			return false
		}
	}
	return true
}

func (u *typeUnifier) unifyTuple(a, b *types.Tuple) bool {
	if a == nil || b == nil || a.Len() != b.Len() {
		return a == b
	}
	for i := 0; i < a.Len(); i++ {
		if !u.unify(a.At(i).Type(), b.At(i).Type()) {
			return false
		}
	}
	return true
}

func samePkg(a, b *types.Package) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.Path() == b.Path()
}

// markInterfaceMethod records the concrete method that satisfies an interface
// method and returns the exact method symbol IDs keyed by required method name.
// Lookup must pass the interface method's declaring package: go/types ignores it
// for exported names but requires it to resolve unexported names. Promoted
// methods on embedded structs resolve to the declaring embedded type, which is
// what call graphs and impact analysis must follow.
func markInterfaceMethod(methods *types.MethodSet, iface *types.Interface, idx *Index) map[string]string {
	resolved := make(map[string]string, iface.NumMethods())
	for i := 0; i < iface.NumMethods(); i++ {
		want := iface.Method(i)
		if sel := methods.Lookup(want.Pkg(), want.Name()); sel != nil {
			if fn, ok := sel.Obj().(*types.Func); ok {
				id := symbolID(fn)
				idx.IfaceMethods[id] = true
				resolved[want.Name()] = id
			}
		}
	}
	return resolved
}

// matchInterfaces builds the exact go/types implementation matrix for
// module-local interfaces, then suppresses dead-code false positives for every
// visible interface (including stdlib/imported ones such as fmt.Stringer).
// Generic concrete types are probed in an instantiated form; generic
// interfaces are instantiated with inferred or constrained type arguments.
//
// Matching policy:
//   - A non-generic interface must be satisfied by C[T] for a generic type C,
//     meaning every valid instantiation of C implements it.
//   - A generic interface's type arguments are solved existentially: from the
//     concrete method signatures for non-generic types, or from the concrete
//     type parameters (whose constraints are validated) for generic types.
//   - Constraint interfaces with embedded type terms cannot be implemented and
//     are excluded.
func (b *builder) matchInterfaces() {
	probes := make([]concreteProbe, 0, len(b.concrete))
	for _, typ := range b.concrete {
		probes = append(probes, b.newConcreteProbe(typ))
	}
	b.concreteProbes = probes

	for _, iface := range b.ifaces {
		for i := range probes {
			probe := probes[i]
			match, ok := b.matchTypeIface(probe, iface)
			if !ok {
				continue
			}
			impl := ImplMatch{
				IfaceID:   iface.id,
				TypeID:    probe.typ.id,
				ViaPtr:    match.viaPtr,
				TypeFile:  probe.typ.sym.File,
				TypeLine:  probe.typ.sym.Line,
				IfaceFile: iface.sym.File,
				IfaceLine: iface.sym.Line,
			}
			impl.MethodIDs = markInterfaceMethod(match.methods, match.iface, b.idx)
			b.idx.IfaceImpls[iface.id] = append(b.idx.IfaceImpls[iface.id], impl)
			b.idx.TypeImpls[probe.typ.id] = append(b.idx.TypeImpls[probe.typ.id], impl)
		}
	}

	for i := range probes {
		probe := probes[i]
		for _, iface := range b.visibleIfaces {
			match, ok := b.matchTypeIface(probe, iface)
			if !ok {
				continue
			}
			markInterfaceMethod(match.methods, match.iface, b.idx)
		}
	}
}
