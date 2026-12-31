package index

import (
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	// MaxModuleCycles bounds elementary cycle enumeration. Tightly coupled
	// module clusters can have factorially many elementary cycles; beyond this
	// bound the strongly connected components and feedback edges stay useful
	// while the cycle list is marked truncated.
	MaxModuleCycles = 1000
	// moduleCycleTimeBudget is a second safety valve for graphs with very few
	// cycles but an expensive search space.
	moduleCycleTimeBudget = time.Second
)

// ModuleCycleEdge is one module dependency edge inside a strongly connected
// component. Removing every feedback edge from a component makes it acyclic.
type ModuleCycleEdge struct {
	From string `json:"from"`
	To   string `json:"to"`
}

// String renders the edge the same way cycle strings are rendered.
func (e ModuleCycleEdge) String() string { return e.From + " -> " + e.To }

// ModuleCycleComponent is one nontrivial strongly connected component of the
// module graph: its members plus feedback edges whose removal breaks every
// cycle in the component. This is the bounded, actionable signal when cycle
// enumeration is truncated.
type ModuleCycleComponent struct {
	Members       []string          `json:"members"`
	FeedbackEdges []ModuleCycleEdge `json:"feedback_edges"`
}

// FeedbackEdgeString renders the component's feedback edges for Markdown and
// other line-oriented output.
func (c ModuleCycleComponent) FeedbackEdgeString() string {
	parts := make([]string, 0, len(c.FeedbackEdges))
	for _, edge := range c.FeedbackEdges {
		parts = append(parts, edge.String())
	}
	return strings.Join(parts, ", ")
}

// ModuleCycleReport is the memoized module cycle analysis for one index
// snapshot. Cycles preserves the historical canonical order for small graphs;
// Truncated reports that enumeration stopped early, and TotalSCCSize counts the
// modules participating in nontrivial components.
type ModuleCycleReport struct {
	Cycles       [][]string             `json:"cycles"`
	Components   []ModuleCycleComponent `json:"components,omitempty"`
	Truncated    bool                   `json:"truncated"`
	TotalSCCSize int                    `json:"total_scc_size"`
}

type moduleCycleCache struct {
	mu     sync.Mutex
	report *ModuleCycleReport
}

// moduleCycleCacheInit guards lazy cache initialization on Index values that
// were not produced by Build (and therefore have no cache yet). The cache
// itself is a pointer so copying Index values never copies a lock.
var moduleCycleCacheInit sync.Mutex

// ModuleCycleReport returns the memoized cycle analysis for this snapshot.
// The returned value and its slices must be treated as read-only; repeated
// calls reuse one computation for the lifetime of the index.
func (idx *Index) ModuleCycleReport() ModuleCycleReport {
	return *idx.moduleCycleReport()
}

func (idx *Index) moduleCycleReport() *ModuleCycleReport {
	moduleCycleCacheInit.Lock()
	cache := idx.cycleCache
	if cache == nil {
		cache = &moduleCycleCache{}
		idx.cycleCache = cache
	}
	moduleCycleCacheInit.Unlock()

	cache.mu.Lock()
	defer cache.mu.Unlock()
	if cache.report == nil {
		report := computeModuleCycleReport(idx)
		cache.report = &report
	}
	return cache.report
}

func computeModuleCycleReport(idx *Index) ModuleCycleReport {
	adj := map[string][]string{}
	nodeSet := map[string]bool{}
	for name, mod := range idx.Modules {
		nodeSet[name] = true
		for dst := range mod.OutModules {
			nodeSet[dst] = true
			adj[name] = append(adj[name], dst)
		}
	}
	for _, neighbors := range adj {
		sort.Strings(neighbors)
	}
	nodes := make([]string, 0, len(nodeSet))
	for name := range nodeSet {
		nodes = append(nodes, name)
	}
	sort.Strings(nodes)
	pos := make(map[string]int, len(nodes))
	for i, name := range nodes {
		pos[name] = i
	}

	collector := &cycleCollector{
		limit:    MaxModuleCycles,
		deadline: time.Now().Add(moduleCycleTimeBudget),
	}
	seen := map[string]bool{}
	var report ModuleCycleReport
	for _, component := range stronglyConnectedComponents(nodes, adj) {
		if !nontrivialComponent(component, adj) {
			continue
		}
		report.TotalSCCSize += len(component)
		report.Components = append(report.Components, ModuleCycleComponent{
			Members:       append([]string(nil), component...),
			FeedbackEdges: moduleCycleFeedbackEdges(component, adj),
		})
		if collector.stopped {
			continue
		}
		sort.Slice(component, func(i, j int) bool { return pos[component[i]] < pos[component[j]] })
		for startIndex := range component {
			if collector.stopped {
				break
			}
			start := component[startIndex]
			allowed := make(map[string]bool, len(component)-startIndex)
			for _, name := range component[startIndex:] {
				allowed[name] = true
			}
			johnsonCircuits(start, adj, allowed, collector)
			collector.dropDuplicates(seen)
		}
	}
	cycles := collector.cycles
	if collector.truncated {
		// When the list is incomplete, prefer the shortest cycles: they are
		// what a reader can act on.
		sort.Slice(cycles, func(i, j int) bool {
			if len(cycles[i]) != len(cycles[j]) {
				return len(cycles[i]) < len(cycles[j])
			}
			return strings.Join(cycles[i], ">") < strings.Join(cycles[j], ">")
		})
	} else {
		sort.Slice(cycles, func(i, j int) bool {
			return strings.Join(cycles[i], ">") < strings.Join(cycles[j], ">")
		})
	}
	report.Cycles = cycles
	report.Truncated = collector.truncated
	return report
}

// cycleCollector accumulates cycles until the count or time budget is hit.
// Deduplication happens after each start node so the historical "first
// canonical representative wins" ordering is preserved.
type cycleCollector struct {
	cycles    [][]string
	deduped   int
	limit     int
	deadline  time.Time
	visits    int
	stopped   bool
	truncated bool
}

func (c *cycleCollector) add(cycle []string) bool {
	if len(c.cycles) >= c.limit {
		c.truncated = true
		c.stopped = true
		return false
	}
	c.cycles = append(c.cycles, cycle)
	if c.expired() {
		c.truncated = true
		c.stopped = true
		return false
	}
	return true
}

func (c *cycleCollector) tick() bool {
	if c.stopped {
		return false
	}
	c.visits++
	if c.visits%1024 == 0 && c.expired() {
		c.truncated = true
		c.stopped = true
	}
	return !c.stopped
}

func (c *cycleCollector) expired() bool {
	return !c.deadline.IsZero() && time.Now().After(c.deadline)
}

func (c *cycleCollector) dropDuplicates(seen map[string]bool) {
	out := c.cycles[:0]
	for i, cycle := range c.cycles {
		if i < c.deduped {
			out = append(out, cycle)
			continue
		}
		key := cycleKey(cycle[:len(cycle)-1])
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, cycle)
	}
	c.cycles = out
	c.deduped = len(out)
}

// stronglyConnectedComponents returns the strongly connected components of
// the directed graph using an iterative Kosaraju pass, so deep graphs do not
// consume recursion stack. Components and their members are sorted so both
// module-cycle and symbol-cycle callers get deterministic output.
func stronglyConnectedComponents(nodes []string, adj map[string][]string) [][]string {
	ids := append([]string(nil), nodes...)
	sort.Strings(ids)

	// Pass 1: record finishing order with iterative DFS.
	visited := make(map[string]bool, len(ids))
	order := make([]string, 0, len(ids))
	type frame struct {
		id    string
		child int
	}
	for _, start := range ids {
		if visited[start] {
			continue
		}
		visited[start] = true
		stack := []frame{{id: start}}
		for len(stack) > 0 {
			top := &stack[len(stack)-1]
			neighbors := adj[top.id]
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

	// Reverse graph over the visited nodes.
	reverse := make(map[string][]string, len(visited))
	for fromID, targets := range adj {
		if !visited[fromID] {
			continue
		}
		for _, toID := range targets {
			reverse[toID] = append(reverse[toID], fromID)
		}
	}
	for _, list := range reverse {
		sort.Strings(list)
	}

	// Pass 2: assign components in reverse finishing order.
	assigned := make(map[string]bool, len(visited))
	components := make([][]string, 0)
	for i := len(order) - 1; i >= 0; i-- {
		start := order[i]
		if assigned[start] {
			continue
		}
		assigned[start] = true
		component := make([]string, 0)
		stack := []string{start}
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
		sort.Strings(component)
		components = append(components, component)
	}
	sort.Slice(components, func(i, j int) bool {
		return strings.Join(components[i], "\x00") < strings.Join(components[j], "\x00")
	})
	return components
}

func nontrivialComponent(component []string, adj map[string][]string) bool {
	if len(component) > 1 {
		return true
	}
	if len(component) == 1 {
		for _, next := range adj[component[0]] {
			if next == component[0] {
				return true
			}
		}
	}
	return false
}

// johnsonCircuits enumerates elementary circuits through start in the induced
// subgraph allowed, using Johnson's blocked-set pruning. It stops early when
// the collector reaches its cycle or time budget.
func johnsonCircuits(start string, adj map[string][]string, allowed map[string]bool, collector *cycleCollector) {
	blocked := map[string]bool{}
	blockedBy := map[string]map[string]bool{}
	stack := make([]string, 0, len(allowed))

	var unblock func(string)
	unblock = func(node string) {
		blocked[node] = false
		for parent := range blockedBy[node] {
			delete(blockedBy[node], parent)
			if blocked[parent] {
				unblock(parent)
			}
		}
	}

	var circuit func(string) bool
	circuit = func(v string) bool {
		found := false
		stack = append(stack, v)
		blocked[v] = true
		for _, w := range adj[v] {
			if !collector.tick() {
				break
			}
			if !allowed[w] {
				continue
			}
			if w == start {
				cycle := append(append([]string{}, stack...), start)
				if collector.add(cycle) {
					found = true
				}
				continue
			}
			if blocked[w] {
				continue
			}
			if circuit(w) {
				found = true
			}
		}
		if found {
			unblock(v)
		} else {
			for _, w := range adj[v] {
				if !allowed[w] {
					continue
				}
				if blockedBy[w] == nil {
					blockedBy[w] = map[string]bool{}
				}
				blockedBy[w][v] = true
			}
		}
		stack = stack[:len(stack)-1]
		return found
	}

	circuit(start)
}

// moduleCycleFeedbackEdges approximates a minimum feedback arc set with the
// deterministic Eades-Lin-Smyth ordering heuristic. Edges that run against the
// resulting linear order are removed to make the component acyclic.
func moduleCycleFeedbackEdges(component []string, adj map[string][]string) []ModuleCycleEdge {
	if len(component) == 0 {
		return nil
	}
	order := newFeedbackOrder(component, adj).linearOrder(component)
	position := make(map[string]int, len(order))
	for i, name := range order {
		position[name] = i
	}
	members := make(map[string]bool, len(component))
	for _, name := range component {
		members[name] = true
	}
	edges := make([]ModuleCycleEdge, 0)
	for _, from := range order {
		for _, to := range adj[from] {
			if members[to] && (from == to || position[from] > position[to]) {
				edges = append(edges, ModuleCycleEdge{From: from, To: to})
			}
		}
	}
	sort.Slice(edges, func(i, j int) bool {
		if edges[i].From != edges[j].From {
			return edges[i].From < edges[j].From
		}
		return edges[i].To < edges[j].To
	})
	return edges
}

type feedbackOrder struct {
	adj       map[string][]string
	incoming  map[string][]string
	indegree  map[string]int
	outdegree map[string]int
	remaining map[string]bool
	left      []string
	right     []string
}

func newFeedbackOrder(component []string, adj map[string][]string) *feedbackOrder {
	order := &feedbackOrder{
		adj:       adj,
		incoming:  make(map[string][]string, len(component)),
		indegree:  make(map[string]int, len(component)),
		outdegree: make(map[string]int, len(component)),
		remaining: make(map[string]bool, len(component)),
		left:      make([]string, 0, len(component)),
		right:     make([]string, 0, len(component)),
	}
	members := make(map[string]bool, len(component))
	for _, name := range component {
		members[name] = true
		order.remaining[name] = true
	}
	for _, from := range component {
		for _, to := range adj[from] {
			if !members[to] {
				continue
			}
			order.incoming[to] = append(order.incoming[to], from)
			order.indegree[to]++
			order.outdegree[from]++
		}
	}
	return order
}

func (o *feedbackOrder) linearOrder(component []string) []string {
	for len(o.remaining) > 0 {
		o.drainDegreeZero(component, false)
		o.drainDegreeZero(component, true)
		if len(o.remaining) == 0 {
			break
		}
		o.remove(o.maxScore(component), true)
	}
	order := make([]string, 0, len(component))
	order = append(order, o.left...)
	for i := len(o.right) - 1; i >= 0; i-- {
		order = append(order, o.right[i])
	}
	return order
}

// drainDegreeZero removes every remaining sink (out == true) or source
// (out == false), preserving deterministic component order.
func (o *feedbackOrder) drainDegreeZero(component []string, out bool) {
	for {
		name := o.nextDegreeZero(component, out)
		if name == "" {
			return
		}
		o.remove(name, !out)
	}
}

func (o *feedbackOrder) nextDegreeZero(component []string, out bool) string {
	for _, name := range component {
		if !o.remaining[name] {
			continue
		}
		if out && o.outdegree[name] == 0 {
			return name
		}
		if !out && o.indegree[name] == 0 {
			return name
		}
	}
	return ""
}

func (o *feedbackOrder) maxScore(component []string) string {
	best := ""
	bestScore := 0
	for _, name := range component {
		if !o.remaining[name] {
			continue
		}
		score := o.outdegree[name] - o.indegree[name]
		if best == "" || score > bestScore {
			best = name
			bestScore = score
		}
	}
	return best
}

func (o *feedbackOrder) remove(name string, toLeft bool) {
	delete(o.remaining, name)
	if toLeft {
		o.left = append(o.left, name)
	} else {
		o.right = append(o.right, name)
	}
	for _, next := range o.adj[name] {
		if o.remaining[next] {
			o.indegree[next]--
		}
	}
	for _, prev := range o.incoming[name] {
		if o.remaining[prev] {
			o.outdegree[prev]--
		}
	}
}

func cycleKey(nodes []string) string {
	best := append([]string{}, nodes...)
	for i := 1; i < len(nodes); i++ {
		candidate := append(append([]string{}, nodes[i:]...), nodes[:i]...)
		if strings.Join(candidate, "\x00") < strings.Join(best, "\x00") {
			best = candidate
		}
	}
	return strings.Join(best, "\x00")
}

// TrackedView returns a shallow snapshot with untracked files and their
// symbols removed. It is used by tools that honor tracked_only; the original
// index is never mutated and untracked files remain in the semantic index.
// File-level metrics and module dependency edges are recomputed from tracked
// summaries and references so partially untracked packages do not over-report
// size, generated code, exports, or cross-module links.
func (idx *Index) TrackedView() *Index {
	if len(idx.UntrackedFiles) == 0 {
		return idx
	}
	moduleCycleCacheInit.Lock()
	effectReportCacheInit.Lock()
	out := *idx
	out.cycleCache = nil
	out.effectsCache = nil
	effectReportCacheInit.Unlock()
	moduleCycleCacheInit.Unlock()
	symbolLookupInit.Lock()
	out.lookupCache = nil
	symbolLookupInit.Unlock()
	out.Symbols, out.SymbolsByName, out.CanonicalSymbols = trackedSymbols(idx)
	out.LargeFiles = trackedLargeFiles(idx.LargeFiles)
	fileStats, haveFileStats := idx.trackedFileStats()
	out.Modules = trackedModuleShells(idx.Modules)
	out.Packages = trackedPackages(idx.Packages, fileStats, haveFileStats)
	applyTrackedSymbolMetrics(&out)
	aggregateTrackedModules(&out)
	recomputeTrackedModuleEdges(&out, idx.UntrackedFiles)
	out.computeDocCoverage()
	return &out
}

func trackedSymbols(idx *Index) (map[string]*Symbol, map[string][]*Symbol, map[string]*Symbol) {
	symbols := make(map[string]*Symbol, len(idx.Symbols))
	byName := make(map[string][]*Symbol, len(idx.SymbolsByName))
	for id, sym := range idx.Symbols {
		if sym.Untracked {
			continue
		}
		symbols[id] = sym
		key := strings.ToLower(sym.Name)
		byName[key] = append(byName[key], sym)
	}
	canonical := make(map[string]*Symbol, len(idx.CanonicalSymbols))
	for id, sym := range idx.CanonicalSymbols {
		if !sym.Untracked {
			canonical[id] = sym
		}
	}
	return symbols, byName, canonical
}

func trackedLargeFiles(files []FileMetric) []FileMetric {
	out := make([]FileMetric, 0, len(files))
	for _, file := range files {
		if !file.Untracked {
			out = append(out, file)
		}
	}
	return out
}

func trackedModuleShells(modules map[string]*ModSummary) map[string]*ModSummary {
	out := make(map[string]*ModSummary, len(modules))
	for name, mod := range modules {
		if mod.AllUntracked {
			continue
		}
		copyMod := *mod
		copyMod.UntrackedFiles = 0
		copyMod.AllUntracked = false
		copyMod.Packages = 0
		copyMod.Files = 0
		copyMod.GeneratedFiles = 0
		copyMod.GeneratedSymbols = 0
		copyMod.GeneratedLOC = 0
		copyMod.ProdLOC = 0
		copyMod.TestLOC = 0
		copyMod.RootExported = 0
		copyMod.TestOnly = false
		copyMod.LargeFiles = trackedLargeFiles(mod.LargeFiles)
		copyMod.OutModules = map[string][]string{}
		copyMod.InModules = map[string][]string{}
		out[name] = &copyMod
	}
	return out
}

func trackedPackages(packages map[string]*PkgInfo, fileStats map[string][]trackedFile, haveFileStats bool) map[string]*PkgInfo {
	out := make(map[string]*PkgInfo, len(packages))
	for path, pkg := range packages {
		copyPkg := *pkg
		copyPkg.UntrackedFiles = 0
		copyPkg.Exported = 0
		copyPkg.GeneratedSymbols = 0
		if haveFileStats {
			applyTrackedFileMetrics(&copyPkg, fileStats[path])
		} else if copyPkg.Files > pkg.UntrackedFiles {
			copyPkg.Files -= pkg.UntrackedFiles
		}
		out[path] = &copyPkg
	}
	return out
}

func applyTrackedFileMetrics(pkg *PkgInfo, files []trackedFile) {
	pkg.Files = 0
	pkg.ProdFiles = 0
	pkg.TestFiles = 0
	pkg.ProdLOC = 0
	pkg.TestLOC = 0
	pkg.GeneratedFiles = 0
	pkg.GeneratedLOC = 0
	for _, file := range files {
		if file.test {
			pkg.TestFiles++
			pkg.TestLOC += file.loc
			continue
		}
		pkg.Files++
		pkg.ProdFiles++
		if file.generated {
			pkg.GeneratedFiles++
			pkg.GeneratedLOC += file.loc
			continue
		}
		pkg.ProdLOC += file.loc
	}
	pkg.TestOnly = pkg.ProdLOC == 0 && pkg.TestLOC > 0
}

func applyTrackedSymbolMetrics(idx *Index) {
	for _, sym := range idx.Symbols {
		if sym.IsTest {
			continue
		}
		pkg := idx.Packages[sym.PkgPath]
		if pkg == nil {
			continue
		}
		if sym.Generated {
			pkg.GeneratedSymbols++
		}
		if sym.Exported {
			pkg.Exported++
		}
	}
}

func aggregateTrackedModules(idx *Index) {
	for _, pkg := range idx.Packages {
		mod := idx.Modules[pkg.ModuleArea]
		if mod == nil {
			continue
		}
		mod.Packages++
		mod.Files += pkg.Files
		mod.GeneratedFiles += pkg.GeneratedFiles
		mod.GeneratedSymbols += pkg.GeneratedSymbols
		mod.GeneratedLOC += pkg.GeneratedLOC
		mod.ProdLOC += pkg.ProdLOC
		mod.TestLOC += pkg.TestLOC
		if isModuleRoot(pkg.RelPath) {
			mod.RootExported += pkg.Exported
		}
	}
	for _, mod := range idx.Modules {
		mod.TestOnly = mod.ProdLOC == 0 && mod.TestLOC > 0
	}
}

func recomputeTrackedModuleEdges(idx *Index, untracked map[string]bool) {
	type edgeSet map[string]map[string]map[string]struct{}
	outModules := edgeSet{}
	inModules := edgeSet{}
	for targetID, refs := range idx.XRefs {
		target := idx.Symbols[targetID]
		if target == nil || target.ModuleArea == "" {
			continue
		}
		for _, ref := range refs {
			if ref.Test || untracked[ref.File] {
				continue
			}
			srcMod := trackedRefModule(idx, ref)
			if srcMod == "" || srcMod == target.ModuleArea || idx.Modules[srcMod] == nil {
				continue
			}
			addNested(outModules, srcMod, target.ModuleArea, target.Name)
			addNested(inModules, target.ModuleArea, srcMod, target.Name)
		}
	}
	for src, targets := range outModules {
		mod := idx.Modules[src]
		if mod == nil {
			continue
		}
		for dst, symbols := range targets {
			mod.OutModules[dst] = sortedKeys(symbols)
		}
	}
	for dst, sources := range inModules {
		mod := idx.Modules[dst]
		if mod == nil {
			continue
		}
		for src, symbols := range sources {
			mod.InModules[src] = sortedKeys(symbols)
		}
	}
}

func trackedRefModule(idx *Index, ref XRef) string {
	if ref.FromMod != "" {
		return ref.FromMod
	}
	if pi := idx.Packages[ref.FromPkg]; pi != nil {
		return pi.ModuleArea
	}
	if pi := idx.Packages[strings.TrimSuffix(ref.FromPkg, "_test")]; pi != nil {
		return pi.ModuleArea
	}
	return ""
}

type trackedFile struct {
	loc       int
	test      bool
	generated bool
}

func (idx *Index) trackedFileStats() (map[string][]trackedFile, bool) {
	if idx.Summary == nil {
		return nil, false
	}
	stats := map[string][]trackedFile{}
	found := false
	for _, sym := range idx.Summary.Symbols {
		if sym.Kind != "file" || sym.FilePath == "" || sym.PkgPath == "" {
			continue
		}
		if idx.UntrackedFiles[sym.FilePath] {
			continue
		}
		stats[sym.PkgPath] = append(stats[sym.PkgPath], trackedFile{
			loc: sym.LOC, test: sym.IsTest, generated: sym.IsGenerated,
		})
		found = true
	}
	return stats, found
}
