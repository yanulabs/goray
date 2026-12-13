package index

import (
	"sort"
	"strings"
)

// SymbolCycleOptions controls symbol-level cycle reporting.
type SymbolCycleOptions struct {
	// PkgPrefix restricts to packages whose relative path has this prefix.
	PkgPrefix string
	// Module restricts to one module area.
	Module string
	// MinSize is the minimum component size (default 2; 1 also reports
	// self-recursive symbols).
	MinSize int
	// IncludeTests and IncludeGenerated admit test/generated symbols as
	// cycle nodes (excluded by default).
	IncludeTests     bool
	IncludeGenerated bool
}

// SymbolCycleComponent is one strongly connected component of mutually
// dependent symbols within a single package.
type SymbolCycleComponent struct {
	Package string   `json:"package"`
	PkgPath string   `json:"pkg_path"`
	Symbols []string `json:"symbols"`
}

// PackageCohesion summarizes intra-package coupling for one package.
type PackageCohesion struct {
	Package     string `json:"package"`
	PkgPath     string `json:"pkg_path"`
	Files       int    `json:"files"`
	SymbolEdges int    `json:"symbol_edges"`
	FileEdges   int    `json:"file_edges"`
	// Cohesion is FileEdges / (Files*(Files-1)): the share of possible
	// cross-file dependencies actually present (0 when Files < 2).
	Cohesion float64 `json:"cohesion"`
}

func symbolCycleKind(sym *Symbol) bool {
	switch sym.Kind {
	case "func", "method", "type", "struct", "interface", "var", "const":
		return true
	}
	return false
}

func passesSymbolCycleFilters(sym *Symbol, opts SymbolCycleOptions) bool {
	if !symbolCycleKind(sym) {
		return false
	}
	if sym.IsTest && !opts.IncludeTests {
		return false
	}
	if sym.Generated && !opts.IncludeGenerated {
		return false
	}
	if opts.PkgPrefix != "" && !strings.HasPrefix(sym.PkgRel, opts.PkgPrefix) {
		return false
	}
	if opts.Module != "" && sym.ModuleArea != opts.Module {
		return false
	}
	return true
}

// intraPackageGraph builds per-package symbol graphs: nodes are candidate
// symbols grouped by package path; edges are call edges and reference
// edges attributed to an in-package source symbol.
func (idx *Index) intraPackageGraph(opts SymbolCycleOptions) (nodes map[string]map[string]*Symbol, edges map[string]map[string][]string) {
	nodes = make(map[string]map[string]*Symbol)
	for _, sym := range idx.Symbols {
		if !passesSymbolCycleFilters(sym, opts) {
			continue
		}
		group := nodes[sym.PkgPath]
		if group == nil {
			group = make(map[string]*Symbol)
			nodes[sym.PkgPath] = group
		}
		group[sym.ID] = sym
	}
	edgeSets := make(map[string]map[string]map[string]bool)
	addEdge := func(fromID, toID string) {
		from := idx.Symbols[fromID]
		to := idx.Symbols[toID]
		if from == nil || to == nil || from.PkgPath != to.PkgPath {
			return
		}
		group := nodes[from.PkgPath]
		if group == nil {
			return
		}
		if _, ok := group[fromID]; !ok {
			return
		}
		if _, ok := group[toID]; !ok {
			return
		}
		byFrom := edgeSets[from.PkgPath]
		if byFrom == nil {
			byFrom = make(map[string]map[string]bool)
			edgeSets[from.PkgPath] = byFrom
		}
		targets := byFrom[fromID]
		if targets == nil {
			targets = make(map[string]bool)
			byFrom[fromID] = targets
		}
		targets[toID] = true
	}
	for fromID, callees := range idx.Callees {
		for _, calleeID := range callees {
			addEdge(fromID, calleeID)
		}
	}
	for targetID, refs := range idx.XRefs {
		for _, ref := range refs {
			if ref.FromFuncID != "" {
				addEdge(ref.FromFuncID, targetID)
			}
		}
	}
	edges = make(map[string]map[string][]string, len(edgeSets))
	for pkgPath, byFrom := range edgeSets {
		sorted := make(map[string][]string, len(byFrom))
		for fromID, targets := range byFrom {
			list := make([]string, 0, len(targets))
			for toID := range targets {
				list = append(list, toID)
			}
			sort.Strings(list)
			sorted[fromID] = list
		}
		edges[pkgPath] = sorted
	}
	return nodes, edges
}

// SymbolCycles reports symbol-level strongly connected components (size at
// least MinSize, default 2) within each package: mutually dependent types
// and functions that package-level cycle detection cannot see because Go
// forbids import cycles. Output is deterministic: components sorted by
// package then first symbol ID, symbol IDs sorted within each component.
func (idx *Index) SymbolCycles(opts SymbolCycleOptions) []SymbolCycleComponent {
	minSize := opts.MinSize
	if minSize < 1 {
		minSize = 2
	}
	nodes, edges := idx.intraPackageGraph(opts)
	out := make([]SymbolCycleComponent, 0)
	for pkgPath, group := range nodes {
		for _, component := range strongComponents(group, edges[pkgPath]) {
			if len(component) < minSize {
				continue
			}
			if len(component) == 1 && minSize <= 1 && !hasSelfEdge(edges[pkgPath], component[0]) {
				continue
			}
			sort.Strings(component)
			out = append(out, SymbolCycleComponent{
				Package: group[component[0]].PkgRel,
				PkgPath: pkgPath,
				Symbols: component,
			})
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Package != out[j].Package {
			return out[i].Package < out[j].Package
		}
		return out[i].Symbols[0] < out[j].Symbols[0]
	})
	return out
}

func hasSelfEdge(edges map[string][]string, id string) bool {
	for _, to := range edges[id] {
		if to == id {
			return true
		}
	}
	return false
}

// strongComponents runs Kosaraju's algorithm (iterative) over one package
// graph. Node and neighbor traversal is sorted, so components are
// deterministic; each component's members are returned sorted by the
// caller.
func strongComponents(group map[string]*Symbol, edges map[string][]string) [][]string {
	ids := make([]string, 0, len(group))
	for id := range group {
		ids = append(ids, id)
	}
	sort.Strings(ids)

	// Pass 1: finishing order via iterative DFS.
	visited := make(map[string]bool, len(ids))
	order := make([]string, 0, len(ids))
	for _, start := range ids {
		if visited[start] {
			continue
		}
		type frame struct {
			id    string
			child int
		}
		visited[start] = true
		stack := []frame{{id: start}}
		for len(stack) > 0 {
			top := &stack[len(stack)-1]
			neighbors := edges[top.id]
			if top.child < len(neighbors) {
				next := neighbors[top.child]
				top.child++
				if !visited[next] {
					visited[next] = true
					stack = append(stack, frame{id: next})
				}
				continue
			}
			order = append(order, top.id)
			stack = stack[:len(stack)-1]
		}
	}

	// Reverse graph.
	reverse := make(map[string][]string, len(ids))
	for fromID, targets := range edges {
		for _, toID := range targets {
			reverse[toID] = append(reverse[toID], fromID)
		}
	}
	for _, list := range reverse {
		sort.Strings(list)
	}

	// Pass 2: assign components in reverse finishing order.
	assigned := make(map[string]bool, len(ids))
	var components [][]string
	for i := len(order) - 1; i >= 0; i-- {
		start := order[i]
		if assigned[start] {
			continue
		}
		var component []string
		stack := []string{start}
		assigned[start] = true
		for len(stack) > 0 {
			cur := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			component = append(component, cur)
			for _, next := range reverse[cur] {
				if !assigned[next] {
					assigned[next] = true
					stack = append(stack, next)
				}
			}
		}
		components = append(components, component)
	}
	return components
}

// PackageCohesion summarizes intra-package coupling per package: symbol
// edges, distinct cross-file edges, and cohesion density. Sorted by
// cross-file edges descending, then package.
func (idx *Index) PackageCohesion(opts SymbolCycleOptions) []PackageCohesion {
	nodes, edges := idx.intraPackageGraph(opts)
	out := make([]PackageCohesion, 0, len(nodes))
	for pkgPath, group := range nodes {
		files := make(map[string]bool)
		for _, sym := range group {
			files[sym.File] = true
		}
		symbolEdges := 0
		filePairs := map[[2]string]bool{}
		for fromID, targets := range edges[pkgPath] {
			symbolEdges += len(targets)
			fromFile := group[fromID].File
			for _, toID := range targets {
				if toFile := group[toID].File; toFile != fromFile {
					filePairs[[2]string{fromFile, toFile}] = true
				}
			}
		}
		cohesion := 0.0
		if len(files) > 1 {
			cohesion = float64(len(filePairs)) / float64(len(files)*(len(files)-1))
		}
		pkgRel := ""
		for _, sym := range group {
			pkgRel = sym.PkgRel
			break
		}
		out = append(out, PackageCohesion{
			Package: pkgRel, PkgPath: pkgPath,
			Files: len(files), SymbolEdges: symbolEdges,
			FileEdges: len(filePairs), Cohesion: cohesion,
		})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].FileEdges != out[j].FileEdges {
			return out[i].FileEdges > out[j].FileEdges
		}
		return out[i].Package < out[j].Package
	})
	return out
}
