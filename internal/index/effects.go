package index

import (
	"go/ast"
	"go/token"
	"go/types"
	"sort"
	"strconv"
	"strings"
	"sync"

	"golang.org/x/tools/go/packages"
)

// Side-effect values are the v2 summary-cache enum. They are stable strings so
// inferred effects and client-written summaries speak the same vocabulary.
const (
	EffectNone            = "none"
	EffectDBRead          = "db_read"
	EffectDBWrite         = "db_write"
	EffectNetworkIO       = "network_io"
	EffectFSIO            = "fs_io"
	EffectExec            = "exec"
	EffectMutatesReceiver = "mutates_receiver"
	EffectMutatesGlobal   = "mutates_global"
	EffectSpawnsGoroutine = "spawns_goroutine"
	EffectPanics          = "panics"
	EffectEnvRead         = "env_read"
)

const (
	// EffectDefaultDepth is the default maximum call depth for transitive
	// effect discovery.
	EffectDefaultDepth = 8
	// EffectMaxDepth bounds user-requested effect discovery.
	EffectMaxDepth = 20
	// effectMaxNodes bounds one BFS so pathological call graphs cannot make a
	// single get_effects call unbounded work.
	effectMaxNodes = 10000
)

// EffectValues returns the complete summary side_effects enum in stable order.
func EffectValues() []string {
	return []string{
		EffectNone, EffectDBRead, EffectDBWrite, EffectNetworkIO, EffectFSIO,
		EffectExec, EffectMutatesReceiver, EffectMutatesGlobal,
		EffectSpawnsGoroutine, EffectPanics, EffectEnvRead,
	}
}

// EffectEvidence is one direct source of an effect inside a function body.
type EffectEvidence struct {
	Effect   string `json:"effect"`
	SymbolID string `json:"symbol_id,omitempty"`
	Kind     string `json:"kind"`
	Detail   string `json:"detail"`
	File     string `json:"file"`
	Line     int    `json:"line"`
}

// EffectSet is the effect names plus evidence for one reachability scope.
// Effects is always non-empty: a pure function reports ["none"].
type EffectSet struct {
	Effects  []string         `json:"effects"`
	Evidence []EffectEvidence `json:"evidence"`
}

// EffectSignal is a deterministic concurrency fact that has no side_effects
// enum value, such as channel use or mutex synchronization.
type EffectSignal struct {
	Signal string `json:"signal"`
	Detail string `json:"detail,omitempty"`
	File   string `json:"file,omitempty"`
	Line   int    `json:"line,omitempty"`
}

// EffectPathNode is one symbol on the call path that reaches an effect.
type EffectPathNode struct {
	SymbolID string `json:"symbol_id"`
	Name     string `json:"name,omitempty"`
	File     string `json:"file,omitempty"`
	Line     int    `json:"line,omitempty"`
}

// EffectPath records the first deterministic call path that reaches one effect.
// Path is the symbol-ID sequence; Nodes carries the same sequence with names
// and source locations.
type EffectPath struct {
	Effect   string           `json:"effect"`
	Evidence EffectEvidence   `json:"evidence"`
	Path     []string         `json:"path"`
	Nodes    []EffectPathNode `json:"nodes"`
}

// EffectReport is the direct and transitive effect projection for one function.
type EffectReport struct {
	SymbolID             string         `json:"symbol_id"`
	Direct               EffectSet      `json:"direct"`
	Transitive           EffectSet      `json:"transitive"`
	Paths                []EffectPath   `json:"paths"`
	Signals              []EffectSignal `json:"signals,omitempty"`
	SuggestedSideEffects []string       `json:"suggested_side_effects"`
	ConcurrencyHint      string         `json:"concurrency_hint,omitempty"`
	MaxDepth             int            `json:"max_depth"`
	Truncated            bool           `json:"truncated"`
}

type effectReportCache struct {
	mu      sync.Mutex
	reports map[string]*EffectReport
}

var effectReportCacheInit sync.Mutex

// Effects returns the direct and transitive effects for a func or method.
// Transitive discovery follows the same call graph as get_call_graph, including
// interface_dispatch and func_value edges. Results are memoized per snapshot
// and depth; cycles terminate through a visited set.
func (idx *Index) Effects(symbolID string, depth int) (EffectReport, bool) {
	sym := idx.Symbols[symbolID]
	if sym == nil {
		sym = idx.CanonicalSymbols[symbolID]
	}
	if sym == nil || (sym.Kind != "func" && sym.Kind != "method") {
		return EffectReport{}, false
	}
	depth = clampEffectDepth(depth)
	return idx.effectReport(sym, depth), true
}

func clampEffectDepth(depth int) int {
	if depth <= 0 {
		return EffectDefaultDepth
	}
	if depth > EffectMaxDepth {
		return EffectMaxDepth
	}
	return depth
}

func (idx *Index) effectReport(sym *Symbol, depth int) EffectReport {
	effectReportCacheInit.Lock()
	cache := idx.effectsCache
	if cache == nil {
		cache = &effectReportCache{reports: map[string]*EffectReport{}}
		idx.effectsCache = cache
	}
	effectReportCacheInit.Unlock()

	key := sym.ID + "\x00" + strconv.Itoa(depth)
	cache.mu.Lock()
	defer cache.mu.Unlock()
	if report := cache.reports[key]; report != nil {
		return *report
	}
	report := computeEffectReport(idx, sym, depth)
	cache.reports[key] = &report
	return report
}

func computeEffectReport(idx *Index, root *Symbol, depth int) EffectReport {
	report := EffectReport{SymbolID: root.ID, MaxDepth: depth}
	directEvidence := sortedEvidence(idx.DirectEffects[root.ID])
	report.Direct = effectSet(directEvidence)
	report.Transitive = effectSet(nil)

	firstPaths := map[string]EffectPath{}
	recordEvidence := func(path []EffectPathNode, evidence []EffectEvidence) {
		for _, ev := range evidence {
			if _, ok := firstPaths[ev.Effect]; !ok {
				nodes := append([]EffectPathNode(nil), path...)
				ids := make([]string, 0, len(nodes))
				for _, node := range nodes {
					ids = append(ids, node.SymbolID)
				}
				firstPaths[ev.Effect] = EffectPath{
					Effect: ev.Effect, Evidence: ev, Path: ids, Nodes: nodes,
				}
			}
		}
	}

	rootPath := []EffectPathNode{effectPathNode(root)}
	recordEvidence(rootPath, directEvidence)
	allEvidence := append([]EffectEvidence(nil), directEvidence...)
	signals := append([]EffectSignal(nil), idx.DirectSignals[root.ID]...)
	seenSignals := map[EffectSignal]struct{}{}
	for _, signal := range signals {
		seenSignals[signal] = struct{}{}
	}

	type effectQueueNode struct {
		sym  *Symbol
		path []EffectPathNode
	}
	seen := map[string]bool{root.ID: true}
	queue := []effectQueueNode{{sym: root, path: rootPath}}
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		cd := len(cur.path) - 1
		callees := idx.Callees[cur.sym.ID]
		if cd >= depth {
			if len(callees) > 0 {
				report.Truncated = true
			}
			continue
		}
		for _, nextID := range callees {
			if seen[nextID] {
				continue
			}
			next := idx.Symbols[nextID]
			if next == nil {
				continue
			}
			seen[nextID] = true
			if len(seen) > effectMaxNodes {
				report.Truncated = true
				queue = queue[:0]
				break
			}
			nextPath := append(append([]EffectPathNode(nil), cur.path...), effectPathNode(next))
			evidence := sortedEvidence(idx.DirectEffects[nextID])
			allEvidence = append(allEvidence, evidence...)
			recordEvidence(nextPath, evidence)
			for _, signal := range idx.DirectSignals[nextID] {
				if _, ok := seenSignals[signal]; !ok {
					seenSignals[signal] = struct{}{}
					signals = append(signals, signal)
				}
			}
			queue = append(queue, effectQueueNode{sym: next, path: nextPath})
		}
	}

	report.Transitive = effectSet(allEvidence)
	report.Paths = sortedEffectPaths(firstPaths)
	report.Signals = sortedSignals(signals)
	report.SuggestedSideEffects = report.Transitive.Effects
	report.ConcurrencyHint = concurrencyHint(report.Signals)
	return report
}

func effectPathNode(sym *Symbol) EffectPathNode {
	return EffectPathNode{
		SymbolID: sym.ID, Name: sym.Name, File: sym.File, Line: sym.Line,
	}
}

func sortedEvidence(evidence []EffectEvidence) []EffectEvidence {
	out := append([]EffectEvidence(nil), evidence...)
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a.Effect != b.Effect {
			return a.Effect < b.Effect
		}
		if a.SymbolID != b.SymbolID {
			return a.SymbolID < b.SymbolID
		}
		if a.File != b.File {
			return a.File < b.File
		}
		if a.Line != b.Line {
			return a.Line < b.Line
		}
		if a.Detail != b.Detail {
			return a.Detail < b.Detail
		}
		return a.Kind < b.Kind
	})
	deduped := out[:0]
	for _, ev := range out {
		if len(deduped) > 0 && deduped[len(deduped)-1] == ev {
			continue
		}
		deduped = append(deduped, ev)
	}
	return deduped
}

func effectSet(evidence []EffectEvidence) EffectSet {
	set := EffectSet{Evidence: sortedEvidence(evidence)}
	names := map[string]struct{}{}
	for _, ev := range set.Evidence {
		names[ev.Effect] = struct{}{}
	}
	set.Effects = make([]string, 0, len(names))
	for name := range names {
		set.Effects = append(set.Effects, name)
	}
	sort.Strings(set.Effects)
	if len(set.Effects) == 0 {
		set.Effects = []string{EffectNone}
	}
	if set.Evidence == nil {
		set.Evidence = []EffectEvidence{}
	}
	return set
}

func sortedEffectPaths(paths map[string]EffectPath) []EffectPath {
	out := make([]EffectPath, 0, len(paths))
	for _, path := range paths {
		out = append(out, path)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Effect < out[j].Effect })
	return out
}

func sortedSignals(signals []EffectSignal) []EffectSignal {
	out := append([]EffectSignal(nil), signals...)
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a.Signal != b.Signal {
			return a.Signal < b.Signal
		}
		if a.File != b.File {
			return a.File < b.File
		}
		if a.Line != b.Line {
			return a.Line < b.Line
		}
		return a.Detail < b.Detail
	})
	deduped := out[:0]
	for _, signal := range out {
		if len(deduped) > 0 && deduped[len(deduped)-1] == signal {
			continue
		}
		deduped = append(deduped, signal)
	}
	return deduped
}

var signalHints = []struct {
	signal string
	hint   string
}{
	{"goroutine", "spawns goroutines"},
	{"channel_send", "sends on channels"},
	{"channel_receive", "receives from channels"},
	{"select", "selects on channels"},
	{"mutex", "uses mutexes"},
	{"atomic", "uses atomics"},
	{"waitgroup", "waits on sync.WaitGroup"},
}

func concurrencyHint(signals []EffectSignal) string {
	found := map[string]bool{}
	for _, signal := range signals {
		found[signal.Signal] = true
	}
	parts := make([]string, 0, len(found))
	for _, entry := range signalHints {
		if found[entry.signal] {
			parts = append(parts, entry.hint)
		}
	}
	return strings.Join(parts, "; ")
}

type stdlibEffect struct {
	effect string
}

// stdlibEffectTable is deliberately conservative: it only marks APIs whose
// primary purpose is the named effect. Unlisted calls are left to call-graph
// propagation or treated as pure.
var stdlibEffectTable = map[string]stdlibEffect{
	// Filesystem writes.
	"os.WriteFile":        {EffectFSIO},
	"os.Create":           {EffectFSIO},
	"os.Mkdir":            {EffectFSIO},
	"os.MkdirAll":         {EffectFSIO},
	"os.MkdirTemp":        {EffectFSIO},
	"os.Remove":           {EffectFSIO},
	"os.RemoveAll":        {EffectFSIO},
	"os.Rename":           {EffectFSIO},
	"os.Symlink":          {EffectFSIO},
	"os.Link":             {EffectFSIO},
	"os.Chmod":            {EffectFSIO},
	"os.Chown":            {EffectFSIO},
	"os.Lchown":           {EffectFSIO},
	"os.Chtimes":          {EffectFSIO},
	"os.Truncate":         {EffectFSIO},
	"os.File.Write":       {EffectFSIO},
	"os.File.WriteString": {EffectFSIO},
	"os.File.WriteAt":     {EffectFSIO},
	"os.File.Truncate":    {EffectFSIO},
	"os.File.Sync":        {EffectFSIO},
	"io/ioutil.WriteFile": {EffectFSIO},
	"io/ioutil.TempFile":  {EffectFSIO},
	"io/ioutil.TempDir":   {EffectFSIO},
	// Environment access and mutation.
	"os.Getenv":        {EffectEnvRead},
	"os.LookupEnv":     {EffectEnvRead},
	"os.Environ":       {EffectEnvRead},
	"os.ExpandEnv":     {EffectEnvRead},
	"syscall.Getenv":   {EffectEnvRead},
	"syscall.Setenv":   {EffectMutatesGlobal},
	"syscall.Unsetenv": {EffectMutatesGlobal},
	"os.Setenv":        {EffectMutatesGlobal},
	"os.Unsetenv":      {EffectMutatesGlobal},
	"os.Clearenv":      {EffectMutatesGlobal},
	// Process execution.
	"os/exec.Command":        {EffectExec},
	"os/exec.CommandContext": {EffectExec},
	"syscall.Exec":           {EffectExec},
	"syscall.ForkExec":       {EffectExec},
	"syscall.Kill":           {EffectExec},
	// Network clients and servers.
	"net.Dial":                          {EffectNetworkIO},
	"net.DialTimeout":                   {EffectNetworkIO},
	"net.DialTCP":                       {EffectNetworkIO},
	"net.DialUDP":                       {EffectNetworkIO},
	"net.DialIP":                        {EffectNetworkIO},
	"net.DialUnix":                      {EffectNetworkIO},
	"net.Listen":                        {EffectNetworkIO},
	"net.ListenTCP":                     {EffectNetworkIO},
	"net.ListenUDP":                     {EffectNetworkIO},
	"net.ListenIP":                      {EffectNetworkIO},
	"net.ListenUnix":                    {EffectNetworkIO},
	"net.ListenPacket":                  {EffectNetworkIO},
	"net.LookupHost":                    {EffectNetworkIO},
	"net.LookupIP":                      {EffectNetworkIO},
	"net.LookupAddr":                    {EffectNetworkIO},
	"net.LookupCNAME":                   {EffectNetworkIO},
	"net.LookupMX":                      {EffectNetworkIO},
	"net.LookupNS":                      {EffectNetworkIO},
	"net.LookupSRV":                     {EffectNetworkIO},
	"net.LookupTXT":                     {EffectNetworkIO},
	"net/http.Get":                      {EffectNetworkIO},
	"net/http.Post":                     {EffectNetworkIO},
	"net/http.PostForm":                 {EffectNetworkIO},
	"net/http.Head":                     {EffectNetworkIO},
	"net/http.ListenAndServe":           {EffectNetworkIO},
	"net/http.ListenAndServeTLS":        {EffectNetworkIO},
	"net/http.Serve":                    {EffectNetworkIO},
	"net/http.ServeTLS":                 {EffectNetworkIO},
	"net/http.Client.Do":                {EffectNetworkIO},
	"net/http.Client.Get":               {EffectNetworkIO},
	"net/http.Client.Post":              {EffectNetworkIO},
	"net/http.Client.PostForm":          {EffectNetworkIO},
	"net/http.Client.Head":              {EffectNetworkIO},
	"net/http.Server.ListenAndServe":    {EffectNetworkIO},
	"net/http.Server.ListenAndServeTLS": {EffectNetworkIO},
	"net/http.Server.Serve":             {EffectNetworkIO},
	"net/http.Server.ServeTLS":          {EffectNetworkIO},
	"net/http.Transport.RoundTrip":      {EffectNetworkIO},
	// Database access.
	"database/sql.Open":                 {EffectDBRead},
	"database/sql.OpenDB":               {EffectDBRead},
	"database/sql.DB.Exec":              {EffectDBWrite},
	"database/sql.DB.ExecContext":       {EffectDBWrite},
	"database/sql.DB.Query":             {EffectDBRead},
	"database/sql.DB.QueryContext":      {EffectDBRead},
	"database/sql.DB.QueryRow":          {EffectDBRead},
	"database/sql.DB.QueryRowContext":   {EffectDBRead},
	"database/sql.Conn.ExecContext":     {EffectDBWrite},
	"database/sql.Conn.QueryContext":    {EffectDBRead},
	"database/sql.Conn.QueryRowContext": {EffectDBRead},
	"database/sql.Tx.Exec":              {EffectDBWrite},
	"database/sql.Tx.ExecContext":       {EffectDBWrite},
	"database/sql.Tx.Query":             {EffectDBRead},
	"database/sql.Tx.QueryContext":      {EffectDBRead},
	"database/sql.Tx.QueryRow":          {EffectDBRead},
	"database/sql.Tx.QueryRowContext":   {EffectDBRead},
	"database/sql.Stmt.Exec":            {EffectDBWrite},
	"database/sql.Stmt.ExecContext":     {EffectDBWrite},
	"database/sql.Stmt.Query":           {EffectDBRead},
	"database/sql.Stmt.QueryContext":    {EffectDBRead},
	"database/sql.Stmt.QueryRow":        {EffectDBRead},
	"database/sql.Stmt.QueryRowContext": {EffectDBRead},
}

func stdlibEffectKey(fn *types.Func) string {
	if fn == nil || fn.Pkg() == nil {
		return ""
	}
	key := fn.Name()
	if sig, ok := fn.Type().(*types.Signature); ok && sig.Recv() != nil {
		recv := recvTypeName(sig.Recv().Type())
		if recv == "" {
			return ""
		}
		key = recv + "." + key
	}
	return fn.Pkg().Path() + "." + key
}

// collectFuncEffects records direct effect evidence without consulting other
// functions. Transitive discovery later walks the existing call graph.
func (b *builder) collectFuncEffects(p *packages.Package, d *ast.FuncDecl, callerID string) {
	if p == nil || d == nil || d.Body == nil || callerID == "" || p.TypesInfo == nil || p.Fset == nil {
		return
	}
	addEffect := func(effect, kind, detail string, pos token.Pos) {
		position := p.Fset.Position(pos)
		b.idx.DirectEffects[callerID] = append(b.idx.DirectEffects[callerID], EffectEvidence{
			Effect: effect, SymbolID: callerID, Kind: kind, Detail: detail,
			File: relFile(b.absRoot, position.Filename), Line: position.Line,
		})
	}
	addSignal := func(signal, detail string, pos token.Pos) {
		position := p.Fset.Position(pos)
		b.idx.DirectSignals[callerID] = append(b.idx.DirectSignals[callerID], EffectSignal{
			Signal: signal, Detail: detail,
			File: relFile(b.absRoot, position.Filename), Line: position.Line,
		})
	}
	recv := receiverVar(p, d)
	if recv != nil {
		// Assigning to a value-receiver field mutates only the local copy.
		if _, pointer := recv.Type().(*types.Pointer); !pointer {
			recv = nil
		}
	}
	writeTarget := func(lhs ast.Expr, pos token.Pos) {
		effect, detail, ok := b.mutationTarget(p, recv, lhs)
		if ok {
			addEffect(effect, "assignment", detail, pos)
		}
	}

	ast.Inspect(d.Body, func(node ast.Node) bool {
		switch x := node.(type) {
		case *ast.GoStmt:
			addEffect(EffectSpawnsGoroutine, "go_stmt", "go statement", x.Go)
			addSignal("goroutine", "go statement", x.Go)
		case *ast.SendStmt:
			addSignal("channel_send", exprLabel(p, x.Chan), x.Pos())
		case *ast.SelectStmt:
			addSignal("select", "select statement", x.Pos())
		case *ast.UnaryExpr:
			if x.Op == token.ARROW {
				addSignal("channel_receive", exprLabel(p, x.X), x.Pos())
			}
		case *ast.RangeStmt:
			if isChannelType(p.TypesInfo.TypeOf(x.X)) {
				addSignal("channel_receive", exprLabel(p, x.X), x.Pos())
			}
		case *ast.AssignStmt:
			for _, lhs := range x.Lhs {
				writeTarget(lhs, x.Pos())
			}
		case *ast.IncDecStmt:
			writeTarget(x.X, x.Pos())
		case *ast.CallExpr:
			fn, _ := p.TypesInfo.Uses[calledIdent(x.Fun)].(*types.Func)
			if fn == nil {
				if isPanicBuiltin(p, x.Fun) {
					addEffect(EffectPanics, "builtin", "panic", x.Pos())
				}
				return true
			}
			if key := stdlibEffectKey(fn); key != "" {
				if entry, ok := stdlibEffectTable[key]; ok {
					addEffect(entry.effect, "stdlib_call", key, x.Lparen)
				}
			}
			if signal, detail := concurrencyCallSignal(fn); signal != "" {
				addSignal(signal, detail, x.Lparen)
			}
		}
		return true
	})
}

func receiverVar(p *packages.Package, d *ast.FuncDecl) *types.Var {
	obj := p.TypesInfo.Defs[d.Name]
	fn, ok := obj.(*types.Func)
	if !ok {
		return nil
	}
	sig, ok := fn.Type().(*types.Signature)
	if !ok || sig.Recv() == nil {
		return nil
	}
	return sig.Recv()
}

func sameVar(a, b *types.Var) bool {
	if a == nil || b == nil {
		return false
	}
	if a == b {
		return true
	}
	return a.Origin() == b.Origin()
}

// mutationTarget classifies an assignment target as a package-level variable
// write or a receiver mutation. Local variables never produce an effect.
func (b *builder) mutationTarget(p *packages.Package, recv *types.Var, lhs ast.Expr) (string, string, bool) {
	switch x := lhs.(type) {
	case *ast.Ident:
		if obj, ok := p.TypesInfo.Uses[x].(*types.Var); ok {
			if sameVar(obj, recv) {
				return EffectMutatesReceiver, "receiver assignment", true
			}
			if isPackageLevelVar(obj) {
				return EffectMutatesGlobal, objectLabel(obj), true
			}
		}
	case *ast.SelectorExpr:
		if obj, ok := p.TypesInfo.Uses[x.Sel].(*types.Var); ok && obj.IsField() {
			return b.rootMutation(p, recv, x.X)
		}
		if obj, ok := p.TypesInfo.Uses[x.Sel].(*types.Var); ok && isPackageLevelVar(obj) {
			return EffectMutatesGlobal, objectLabel(obj), true
		}
	case *ast.IndexExpr:
		return b.mutationTarget(p, recv, x.X)
	case *ast.IndexListExpr:
		return b.mutationTarget(p, recv, x.X)
	case *ast.SliceExpr:
		return b.mutationTarget(p, recv, x.X)
	case *ast.StarExpr:
		return b.mutationTarget(p, recv, x.X)
	case *ast.ParenExpr:
		return b.mutationTarget(p, recv, x.X)
	}
	return "", "", false
}

func (b *builder) rootMutation(p *packages.Package, recv *types.Var, expr ast.Expr) (string, string, bool) {
	root := rootIdent(expr)
	if root == nil {
		return "", "", false
	}
	obj, _ := p.TypesInfo.Uses[root].(*types.Var)
	if sameVar(obj, recv) {
		return EffectMutatesReceiver, "receiver field write", true
	}
	if isPackageLevelVar(obj) {
		return EffectMutatesGlobal, "write to " + objectLabel(obj), true
	}
	return "", "", false
}

func rootIdent(expr ast.Expr) *ast.Ident {
	for {
		switch x := expr.(type) {
		case *ast.ParenExpr:
			expr = x.X
		case *ast.SelectorExpr:
			expr = x.X
		case *ast.IndexExpr:
			expr = x.X
		case *ast.IndexListExpr:
			expr = x.X
		case *ast.SliceExpr:
			expr = x.X
		case *ast.StarExpr:
			expr = x.X
		case *ast.Ident:
			return x
		default:
			return nil
		}
	}
}

func isPackageLevelVar(obj *types.Var) bool {
	return obj != nil && !obj.IsField() && obj.Pkg() != nil && obj.Parent() == obj.Pkg().Scope()
}

func objectLabel(obj types.Object) string {
	if obj == nil {
		return ""
	}
	if obj.Pkg() != nil {
		return obj.Pkg().Path() + "." + obj.Name()
	}
	return obj.Name()
}

func isPanicBuiltin(p *packages.Package, fun ast.Expr) bool {
	id := calledIdent(fun)
	if id == nil || id.Name != "panic" {
		return false
	}
	_, ok := p.TypesInfo.Uses[id].(*types.Builtin)
	return ok
}

func isChannelType(t types.Type) bool {
	if t == nil {
		return false
	}
	_, ok := t.Underlying().(*types.Chan)
	return ok
}

func concurrencyCallSignal(fn *types.Func) (string, string) {
	if fn == nil || fn.Pkg() == nil {
		return "", ""
	}
	pkgPath := fn.Pkg().Path()
	name := fn.Name()
	if pkgPath == "sync/atomic" {
		return "atomic", "sync/atomic." + name
	}
	sig, ok := fn.Type().(*types.Signature)
	if !ok || sig.Recv() == nil {
		return "", ""
	}
	recv := recvTypeName(sig.Recv().Type())
	detail := pkgPath + "." + recv + "." + name
	switch {
	case pkgPath == "sync" && (recv == "Mutex" || recv == "RWMutex"):
		switch name {
		case "Lock", "Unlock", "RLock", "RUnlock", "TryLock", "TryRLock":
			return "mutex", detail
		}
	case pkgPath == "sync" && recv == "WaitGroup":
		switch name {
		case "Add", "Done", "Wait":
			return "waitgroup", detail
		}
	}
	return "", ""
}

func exprLabel(p *packages.Package, expr ast.Expr) string {
	if expr == nil {
		return ""
	}
	if t := p.TypesInfo.TypeOf(expr); t != nil {
		return types.TypeString(t, qualifier(p.PkgPath))
	}
	return ""
}
