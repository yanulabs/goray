package index

import (
	"sort"
	"strings"
)

// Dead-code analysis modes for DeadCodeOptions.Mode.
const (
	// DeadCodeUnreferenced is the historical semantics: a symbol is dead
	// when nothing references it (clusters that only reference each other
	// stay live).
	DeadCodeUnreferenced = "unreferenced"
	// DeadCodeUnreachable reports symbols not reachable from any root
	// (entry points, initializers, tests unless ignored, exported API of
	// open-world packages, interface implementations of reachable
	// interfaces) through calls and references.
	DeadCodeUnreachable = "unreachable"
)

// DeadCodeOptions controls closed-world dead-code analysis.
type DeadCodeOptions struct {
	PkgPrefix        string
	Module           string
	ExcludeModules   []string
	IncludeExported  bool
	IncludeGenerated bool
	// IgnoreTestRefs removes references from *_test.go files from the
	// liveness check, reporting production functions that only legacy tests
	// still touch. The default preserves the historical behavior.
	IgnoreTestRefs bool
	// Mode selects the liveness semantics: DeadCodeUnreferenced (default
	// when empty) or DeadCodeUnreachable.
	Mode string
	// Kinds restricts candidate kinds (func, method, type, struct,
	// interface, var, const, field). Empty defaults to func/method in both
	// modes, preserving historical output.
	Kinds []string
}

func (opts DeadCodeOptions) excludes(module string) bool {
	for _, excluded := range opts.ExcludeModules {
		if excluded != "" && module == excluded {
			return true
		}
	}
	return false
}

// IsClosedWorld reports packages whose exported symbols are still internal to
// the module. internal/ and cmd/ cannot be imported externally, so exported
// definitions there are audited by dead-code checks and ignored by breaking-API
// gates.
func IsClosedWorld(pkgRel string) bool {
	return pkgRel == "internal" || strings.HasPrefix(pkgRel, "internal/") ||
		pkgRel == "cmd" || strings.HasPrefix(pkgRel, "cmd/")
}

func isClosedWorld(pkgRel string) bool { return IsClosedWorld(pkgRel) }

func deadCandidateKinds(kinds []string) map[string]bool {
	if len(kinds) == 0 {
		return map[string]bool{"func": true, "method": true}
	}
	out := make(map[string]bool, len(kinds))
	for _, kind := range kinds {
		out[kind] = true
	}
	return out
}

// DeadCode returns dead symbols under the mode selected by opts.Mode
// (unreferenced by default), after suppressing interface-satisfaction and
// runtime-hook false positives.
func (idx *Index) DeadCode(opts DeadCodeOptions) []*Symbol {
	candidateKinds := deadCandidateKinds(opts.Kinds)
	var reached map[string]bool
	if opts.Mode == DeadCodeUnreachable {
		reached = idx.reachableSymbols(opts)
	}
	out := make([]*Symbol, 0)
	for _, sym := range idx.Symbols {
		if !candidateKinds[sym.Kind] {
			continue
		}
		if sym.IsTest {
			continue
		}
		if sym.IsHook || idx.IfaceMethods[sym.ID] {
			continue
		}
		if reached != nil {
			if reached[sym.ID] {
				continue
			}
		} else if refs := idx.XRefs[sym.ID]; len(refs) > 0 && (!opts.IgnoreTestRefs || hasNonTestRef(refs)) {
			continue
		}
		if !opts.IncludeGenerated && sym.Generated {
			continue
		}
		if opts.PkgPrefix != "" && !strings.HasPrefix(sym.PkgRel, opts.PkgPrefix) {
			continue
		}
		if opts.Module != "" && sym.ModuleArea != opts.Module {
			continue
		}
		if opts.excludes(sym.ModuleArea) {
			continue
		}
		if !opts.IncludeExported && sym.Exported && !isClosedWorld(sym.PkgRel) {
			continue
		}
		out = append(out, sym)
	}
	sortSymbols(out)
	return out
}

// reachableSymbols computes the set of symbols reachable from the
// analysis roots through call edges (direct, interface-dispatch, and
// func-value), reference edges (XRefs attributed to a reachable symbol),
// receiver-type/method links, and implementations of reachable interfaces.
// Roots are main/init functions, package-level variables with initializers,
// test symbols (unless IgnoreTestRefs), and exported symbols of
// open-world packages.
func (idx *Index) reachableSymbols(opts DeadCodeOptions) map[string]bool {
	refsByFrom, initVars := idx.reachabilityRefEdges(opts)
	methodsByType, typeByName := idx.reachabilityTypeIndexes()
	implsByIface := idx.reachabilityImplIndexes()

	reached := make(map[string]bool, len(idx.Symbols))
	queue := make([]*Symbol, 0, 64)
	visit := func(sym *Symbol) {
		if sym == nil || reached[sym.ID] {
			return
		}
		reached[sym.ID] = true
		queue = append(queue, sym)
	}
	idx.visitReachabilityRoots(opts, initVars, visit)
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		for _, calleeID := range idx.Callees[cur.ID] {
			visit(idx.Symbols[calleeID])
		}
		for _, targetID := range refsByFrom[cur.ID] {
			visit(idx.Symbols[targetID])
		}
		if cur.RecvType != "" {
			visit(typeByName[cur.PkgPath+"\x00"+cur.RecvType])
		}
		switch cur.Kind {
		case "type", "struct", "interface":
			for _, method := range methodsByType[cur.PkgPath+"\x00"+cur.Name] {
				visit(method)
			}
		}
		if cur.Kind == "interface" {
			for _, implID := range implsByIface[cur.ID] {
				visit(idx.Symbols[implID])
			}
		}
	}
	return reached
}

// reachabilityRefEdges inverts XRefs by referencing symbol and collects
// package-level variables whose initializers reference anything (startup
// roots). Test references are dropped when opts.IgnoreTestRefs is set.
func (idx *Index) reachabilityRefEdges(opts DeadCodeOptions) (map[string][]string, map[string]bool) {
	refsByFrom := make(map[string][]string)
	initVars := make(map[string]bool)
	for targetID, refs := range idx.XRefs {
		for _, ref := range refs {
			if ref.FromFuncID == "" {
				continue
			}
			if opts.IgnoreTestRefs && ref.Test {
				continue
			}
			refsByFrom[ref.FromFuncID] = append(refsByFrom[ref.FromFuncID], targetID)
			if sym := idx.Symbols[ref.FromFuncID]; sym != nil && sym.Kind == "var" {
				initVars[sym.ID] = true
			}
		}
	}
	return refsByFrom, initVars
}

func (idx *Index) reachabilityTypeIndexes() (methodsByType map[string][]*Symbol, typeByName map[string]*Symbol) {
	methodsByType = make(map[string][]*Symbol)
	typeByName = make(map[string]*Symbol)
	for _, sym := range idx.Symbols {
		switch sym.Kind {
		case "method":
			if sym.RecvType != "" {
				key := sym.PkgPath + "\x00" + sym.RecvType
				methodsByType[key] = append(methodsByType[key], sym)
			}
		case "type", "struct", "interface":
			typeByName[sym.PkgPath+"\x00"+sym.Name] = sym
		}
	}
	return methodsByType, typeByName
}

func (idx *Index) reachabilityImplIndexes() map[string][]string {
	implsByIface := make(map[string][]string)
	for ifaceID, matches := range idx.TypeImpls {
		for _, match := range matches {
			implsByIface[ifaceID] = append(implsByIface[ifaceID], match.TypeID)
			for _, methodID := range match.MethodIDs {
				implsByIface[ifaceID] = append(implsByIface[ifaceID], methodID)
			}
		}
	}
	return implsByIface
}

func (idx *Index) visitReachabilityRoots(opts DeadCodeOptions, initVars map[string]bool, visit func(*Symbol)) {
	for _, sym := range idx.Symbols {
		switch {
		case sym.IsTest:
			if !opts.IgnoreTestRefs && (sym.Kind == "func" || sym.Kind == "method") {
				visit(sym)
			}
		case sym.Kind == "func" && (sym.Name == "main" || sym.Name == "init"):
			visit(sym)
		case sym.Kind == "var" && initVars[sym.ID]:
			visit(sym)
		case sym.Exported && sym.PkgRel != "" && !isClosedWorld(sym.PkgRel):
			visit(sym)
		}
	}
}

func hasNonTestRef(refs []XRef) bool {
	for _, ref := range refs {
		if !ref.Test {
			return true
		}
	}
	return false
}

// DeadFunctions is the legacy entry point. It preserves the old behavior of
// including generated symbols and all exported symbols.
func (idx *Index) DeadFunctions(pkgPrefix string, includeExported bool) []*Symbol {
	return idx.DeadCode(DeadCodeOptions{
		PkgPrefix:        pkgPrefix,
		IncludeExported:  includeExported,
		IncludeGenerated: true,
	})
}

// GroupSymbolsBy groups symbols by module or package. "none" and unknown
// values return a single empty-key group.
func GroupSymbolsBy(symbols []*Symbol, groupBy string) map[string][]*Symbol {
	groups := map[string][]*Symbol{}
	for _, sym := range symbols {
		key := ""
		switch groupBy {
		case "module":
			key = sym.ModuleArea
		case "package":
			key = sym.PkgRel
		}
		if key == "" {
			key = sym.ModuleArea
		}
		groups[key] = append(groups[key], sym)
	}
	for _, items := range groups {
		sort.Slice(items, func(i, j int) bool {
			if items[i].ModuleArea != items[j].ModuleArea {
				return items[i].ModuleArea < items[j].ModuleArea
			}
			return items[i].ID < items[j].ID
		})
	}
	return groups
}
