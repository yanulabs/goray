package index

import (
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// Cover profile modes emitted by go test -coverprofile.
const (
	CoverModeSet    = "set"
	CoverModeCount  = "count"
	CoverModeAtomic = "atomic"
)

// SymbolCoverage is the executed statement coverage for one production
// function or method, derived from Go cover profile blocks mapped onto the
// symbol's line range. Unlike TestCovered (static call-graph reachability),
// Executed only reports what the profile actually observed at runtime.
type SymbolCoverage struct {
	Statements        int     `json:"statements"`
	CoveredStatements int     `json:"covered_statements"`
	CoveragePct       float64 `json:"coverage_pct"`
	Executed          bool    `json:"executed"`
}

// CoverageData is executed statement coverage loaded from one or more Go cover
// profiles. It is nil when no profile was supplied or no profile could be
// parsed. Functions contains an entry for every indexed production function
// and method, with zero values when the profile had no matching blocks.
type CoverageData struct {
	Profiles  []string                  `json:"profiles,omitempty"`
	Mode      string                    `json:"mode,omitempty"`
	Functions map[string]SymbolCoverage `json:"functions,omitempty"`
}

type coverBlock struct {
	File      string
	StartLine int
	StartCol  int
	EndLine   int
	EndCol    int
	NumStmt   int
	Count     uint64
	Mode      string
}

type coverBlockKey struct {
	File      string
	StartLine int
	StartCol  int
	EndLine   int
	EndCol    int
}

type mergedCoverBlock struct {
	coverBlock
}

var coverBlockLineRE = regexp.MustCompile(`^(.+):(\d+)\.(\d+),(\d+)\.(\d+)\s+(\d+)\s+(\d+)$`)

// WithCoverProfile returns a shallow copy of idx with executed statement
// coverage loaded from path. The receiver is not mutated. Missing, unreadable,
// malformed, or stale profiles are recorded as warnings on the copy.
func (idx *Index) WithCoverProfile(path string) *Index {
	if strings.TrimSpace(path) == "" {
		return idx
	}
	return idx.WithCoverProfiles([]string{path})
}

// WithCoverProfiles is WithCoverProfile for multiple profile files, merging
// blocks across profiles and packages.
func (idx *Index) WithCoverProfiles(paths []string) *Index {
	if idx == nil {
		return nil
	}
	normalized := normalizeCoverProfilePaths(paths)
	if len(normalized) == 0 {
		return idx
	}
	// Lazy caches write their pointer fields under these global init mutexes,
	// so copying the shared snapshot requires holding all three (see
	// TrackedView). The derived copy clears them so it owns fresh caches.
	moduleCycleCacheInit.Lock()
	effectReportCacheInit.Lock()
	symbolLookupInit.Lock()
	out := *idx
	out.cycleCache = nil
	out.effectsCache = nil
	out.lookupCache = nil
	symbolLookupInit.Unlock()
	effectReportCacheInit.Unlock()
	moduleCycleCacheInit.Unlock()
	applyCoverProfiles(&out, normalized)
	return &out
}

// HasCoverage reports whether executed statement coverage is loaded.
func (idx *Index) HasCoverage() bool {
	return idx != nil && idx.Coverage != nil
}

// CoverageForSymbol returns the executed coverage entry for id. ok is false
// when no coverage profile is loaded; loaded entries always exist for indexed
// production functions and methods.
func (idx *Index) CoverageForSymbol(id string) (SymbolCoverage, bool) {
	if idx == nil || idx.Coverage == nil {
		return SymbolCoverage{}, false
	}
	if cov, ok := idx.Coverage.Functions[id]; ok {
		return cov, true
	}
	return SymbolCoverage{}, true
}

func coverProfilePaths(single string, many []string) []string {
	raw := make([]string, 0, len(many)+1)
	if strings.TrimSpace(single) != "" {
		raw = append(raw, single)
	}
	raw = append(raw, many...)
	return normalizeCoverProfilePaths(raw)
}

func normalizeCoverProfilePaths(paths []string) []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(paths))
	for _, raw := range paths {
		path := strings.TrimSpace(raw)
		if path == "" || seen[path] {
			continue
		}
		seen[path] = true
		out = append(out, path)
	}
	return out
}

func applyCoverProfiles(idx *Index, paths []string) {
	coverage, warnings := loadCoverageForIndex(idx, paths)
	idx.Coverage = coverage
	idx.CoverageWarnings = warnings
}

func loadCoverageForIndex(idx *Index, paths []string) (*CoverageData, []string) {
	paths = normalizeCoverProfilePaths(paths)
	if len(paths) == 0 || idx == nil {
		return nil, nil
	}

	var blocks []coverBlock
	var modes []string
	var warnings []string
	for _, path := range paths {
		data, err := readCoverProfile(idx.RootDir, path)
		if err != nil {
			warnings = append(warnings, fmt.Sprintf("coverprofile %s: %v", path, err))
			continue
		}
		mode, parsed, parseWarnings := parseCoverProfileFile(path, data)
		warnings = append(warnings, parseWarnings...)
		if mode == "" {
			continue
		}
		modes = append(modes, mode)
		for i := range parsed {
			parsed[i].Mode = mode
			blocks = append(blocks, parsed[i])
		}
	}
	if len(modes) == 0 {
		return nil, dedupeStrings(warnings)
	}

	files := coverageIndexedFiles(idx)
	resolver := newCoverFileResolver(idx, files)
	merged := map[coverBlockKey]*mergedCoverBlock{}
	unknownFiles := map[string]int{}
	for _, block := range blocks {
		rel, ok := resolver.resolve(block.File)
		if !ok {
			unknownFiles[block.File]++
			continue
		}
		key := coverBlockKey{
			File: rel, StartLine: block.StartLine, StartCol: block.StartCol,
			EndLine: block.EndLine, EndCol: block.EndCol,
		}
		existing := merged[key]
		if existing == nil {
			copied := block
			if copied.Mode == CoverModeSet && copied.Count > 0 {
				copied.Count = 1
			}
			merged[key] = &mergedCoverBlock{coverBlock: copied}
			continue
		}
		mergeCoverBlock(existing, block)
	}

	// Every production function starts uncovered so a profile cannot silently
	// leave functions without a coverage verdict.
	functions := map[string]SymbolCoverage{}
	funcsByFile := map[string][]*Symbol{}
	for id, sym := range idx.Symbols {
		if sym == nil || sym.IsTest || (sym.Kind != "func" && sym.Kind != "method") {
			continue
		}
		functions[id] = SymbolCoverage{}
		file := cleanCoverPath(sym.File)
		if file == "" {
			continue
		}
		funcsByFile[file] = append(funcsByFile[file], sym)
	}
	for file := range funcsByFile {
		sortCoverFuncs(funcsByFile[file])
	}

	blockKeys := make([]coverBlockKey, 0, len(merged))
	for key := range merged {
		blockKeys = append(blockKeys, key)
	}
	sort.Slice(blockKeys, func(i, j int) bool {
		return coverBlockKeyLess(blockKeys[i], blockKeys[j])
	})

	unmatched := map[string]int{}
	for _, key := range blockKeys {
		block := merged[key]
		sym := matchCoverBlock(funcsByFile[key.File], key.StartLine)
		if sym == nil {
			unmatched[key.File]++
			continue
		}
		cov := functions[sym.ID]
		cov.Statements += block.NumStmt
		if block.Count > 0 {
			cov.CoveredStatements += block.NumStmt
			cov.Executed = true
		}
		functions[sym.ID] = cov
	}

	for id, cov := range functions {
		cov.CoveragePct = coveragePercent(cov.CoveredStatements, cov.Statements)
		functions[id] = cov
	}

	warnings = append(warnings, staleCoverageWarnings(unknownFiles, unmatched)...)
	mode := ""
	if len(modes) > 0 {
		mode = modes[0]
		for _, candidate := range modes[1:] {
			if candidate != mode {
				mode = "mixed"
				break
			}
		}
	}
	return &CoverageData{
		Profiles:  append([]string(nil), paths...),
		Mode:      mode,
		Functions: functions,
	}, dedupeStrings(warnings)
}

func mergeCoverBlock(existing *mergedCoverBlock, incoming coverBlock) {
	if incoming.NumStmt > existing.NumStmt {
		existing.NumStmt = incoming.NumStmt
	}
	count := incoming.Count
	if incoming.Mode == CoverModeSet && count > 0 {
		count = 1
	}
	switch {
	case existing.Mode == CoverModeSet && incoming.Mode == CoverModeSet:
		if count > 0 {
			existing.Count = 1
		}
	default:
		existing.Count = saturatingAdd(existing.Count, count)
	}
}

func saturatingAdd(a, b uint64) uint64 {
	if ^uint64(0)-a < b {
		return ^uint64(0)
	}
	return a + b
}

func readCoverProfile(root, rawPath string) ([]byte, error) {
	if filepath.IsAbs(rawPath) {
		return readAbsoluteCoverProfile(rawPath)
	}
	local := filepath.FromSlash(rawPath)
	if !filepath.IsLocal(local) {
		return nil, fmt.Errorf("invalid cover profile path %q: relative paths must stay within the project root", rawPath)
	}
	bases := make([]string, 0, 2)
	if root != "" {
		bases = append(bases, root)
	}
	if cwd, err := os.Getwd(); err == nil {
		bases = append(bases, cwd)
	}
	seen := map[string]bool{}
	var firstErr error
	for _, base := range bases {
		base = filepath.Clean(base)
		if base == "" || seen[base] {
			continue
		}
		seen[base] = true
		data, err := readLocalCoverProfile(base, local)
		if err == nil {
			return data, nil
		}
		if firstErr == nil {
			firstErr = err
		}
	}
	if firstErr == nil {
		firstErr = os.ErrNotExist
	}
	return nil, firstErr
}

func readAbsoluteCoverProfile(rawPath string) ([]byte, error) {
	clean := filepath.Clean(rawPath)
	if !filepath.IsAbs(clean) {
		return nil, fmt.Errorf("invalid absolute cover profile path %q", rawPath)
	}
	// Validate that the cleaned path is rooted at its volume (or filesystem
	// root) before reading. This is a lexical guard; explicit absolute profile
	// paths are intentionally accepted anywhere on the filesystem by contract.
	prefix := filepath.VolumeName(clean) + string(filepath.Separator)
	if strings.HasPrefix(clean, prefix) {
		return os.ReadFile(clean)
	}
	return nil, fmt.Errorf("invalid absolute cover profile path %q", rawPath)
}

func readLocalCoverProfile(base, local string) ([]byte, error) {
	if !filepath.IsLocal(local) {
		return nil, fmt.Errorf("invalid cover profile path %q: relative paths must stay within the project root", local)
	}
	candidate := filepath.Join(base, local)
	prefix := pathPrefix(base)
	if strings.HasPrefix(candidate, prefix) {
		return os.ReadFile(candidate)
	}
	return nil, fmt.Errorf("cover profile path %q escapes base directory %q", local, base)
}

func pathPrefix(base string) string {
	if strings.HasSuffix(base, string(filepath.Separator)) {
		return base
	}
	return base + string(filepath.Separator)
}

func parseCoverProfileFile(display string, data []byte) (string, []coverBlock, []string) {
	lines := strings.Split(string(data), "\n")
	headerIndex := -1
	mode := ""
	for i, raw := range lines {
		line := strings.TrimSpace(strings.TrimPrefix(raw, "\ufeff"))
		if line == "" {
			continue
		}
		headerIndex = i
		if !strings.HasPrefix(line, "mode:") {
			return "", nil, []string{fmt.Sprintf(
				"coverprofile %s: malformed mode header (expected mode: set, count, or atomic)",
				display)}
		}
		mode = strings.TrimSpace(strings.TrimPrefix(line, "mode:"))
		switch mode {
		case CoverModeSet, CoverModeCount, CoverModeAtomic:
		default:
			return "", nil, []string{fmt.Sprintf(
				"coverprofile %s: malformed mode (expected set, count, or atomic)",
				display)}
		}
		break
	}
	if headerIndex < 0 {
		return "", nil, []string{fmt.Sprintf("coverprofile %s: empty profile (missing mode header)", display)}
	}

	blocks := make([]coverBlock, 0)
	warnings := make([]string, 0)
	for i := headerIndex + 1; i < len(lines); i++ {
		line := strings.TrimSpace(strings.TrimSuffix(lines[i], "\r"))
		if line == "" {
			continue
		}
		block, err := parseCoverBlock(line)
		if err != nil {
			warnings = append(warnings, fmt.Sprintf("coverprofile %s:%d: malformed coverage block: %v", display, i+1, err))
			continue
		}
		blocks = append(blocks, block)
	}
	return mode, blocks, warnings
}

func parseCoverBlock(line string) (coverBlock, error) {
	match := coverBlockLineRE.FindStringSubmatch(line)
	if match == nil {
		return coverBlock{}, errors.New("expected file:startLine.startCol,endLine.endCol numStmt count")
	}
	startLine, err := strconv.Atoi(match[2])
	if err != nil {
		return coverBlock{}, fmt.Errorf("invalid start line: %w", err)
	}
	startCol, err := strconv.Atoi(match[3])
	if err != nil {
		return coverBlock{}, fmt.Errorf("invalid start column: %w", err)
	}
	endLine, err := strconv.Atoi(match[4])
	if err != nil {
		return coverBlock{}, fmt.Errorf("invalid end line: %w", err)
	}
	endCol, err := strconv.Atoi(match[5])
	if err != nil {
		return coverBlock{}, fmt.Errorf("invalid end column: %w", err)
	}
	numStmt, err := strconv.Atoi(match[6])
	if err != nil {
		return coverBlock{}, fmt.Errorf("invalid statement count: %w", err)
	}
	count, err := strconv.ParseUint(match[7], 10, 64)
	if err != nil {
		return coverBlock{}, fmt.Errorf("invalid execution count: %w", err)
	}
	if startLine < 1 || endLine < 1 || startCol < 1 || endCol < 1 {
		return coverBlock{}, errors.New("line and column values must be positive")
	}
	if endLine < startLine || (endLine == startLine && endCol < startCol) {
		return coverBlock{}, errors.New("block end precedes start")
	}
	if numStmt < 0 {
		return coverBlock{}, errors.New("statement count must not be negative")
	}
	return coverBlock{
		File: match[1], StartLine: startLine, StartCol: startCol,
		EndLine: endLine, EndCol: endCol, NumStmt: numStmt, Count: count,
	}, nil
}

func coveragePercent(covered, total int) float64 {
	if total <= 0 {
		return 0
	}
	return math.Round(float64(covered)/float64(total)*1000) / 10
}

func cleanCoverPath(path string) string {
	path = strings.ReplaceAll(path, "\\", "/")
	for strings.HasPrefix(path, "./") {
		path = strings.TrimPrefix(path, "./")
	}
	return path
}

func coverageIndexedFiles(idx *Index) map[string]bool {
	files := map[string]bool{}
	if idx == nil {
		return files
	}
	for _, sym := range idx.Symbols {
		if sym == nil || sym.File == "" {
			continue
		}
		files[cleanCoverPath(sym.File)] = true
	}
	if idx.Summary != nil {
		for _, sym := range idx.Summary.Symbols {
			if sym != nil && sym.Kind == "file" && sym.FilePath != "" {
				files[cleanCoverPath(sym.FilePath)] = true
			}
		}
	}
	return files
}

type coverFileResolver struct {
	root     string
	indexed  map[string]bool
	files    []string
	packages []*PkgInfo
	modules  []string
}

func newCoverFileResolver(idx *Index, files map[string]bool) *coverFileResolver {
	resolver := &coverFileResolver{indexed: files}
	if idx != nil {
		resolver.root = idx.RootDir
		resolver.modules = append(resolver.modules, idx.ModulePaths...)
		if idx.ModulePath != "" {
			resolver.modules = append(resolver.modules, idx.ModulePath)
		}
		for _, pkg := range idx.Packages {
			if pkg != nil && pkg.PkgPath != "" {
				resolver.packages = append(resolver.packages, pkg)
			}
		}
		sort.Slice(resolver.packages, func(i, j int) bool {
			if len(resolver.packages[i].PkgPath) != len(resolver.packages[j].PkgPath) {
				return len(resolver.packages[i].PkgPath) > len(resolver.packages[j].PkgPath)
			}
			return resolver.packages[i].PkgPath < resolver.packages[j].PkgPath
		})
		seen := map[string]bool{}
		modules := make([]string, 0, len(resolver.modules))
		for _, mod := range resolver.modules {
			if mod == "" || seen[mod] {
				continue
			}
			seen[mod] = true
			modules = append(modules, mod)
		}
		sort.Slice(modules, func(i, j int) bool {
			if len(modules[i]) != len(modules[j]) {
				return len(modules[i]) > len(modules[j])
			}
			return modules[i] < modules[j]
		})
		resolver.modules = modules
	}
	for file := range files {
		resolver.files = append(resolver.files, file)
	}
	sort.Strings(resolver.files)
	return resolver
}

func (r *coverFileResolver) resolve(raw string) (string, bool) {
	normalized := cleanCoverPath(strings.TrimSpace(raw))
	if normalized == "" {
		return "", false
	}
	if r.indexed[normalized] {
		return normalized, true
	}
	for _, candidate := range r.candidates(raw, normalized) {
		if r.indexed[candidate] {
			return candidate, true
		}
	}
	// Fall back to a unique suffix match for absolute paths from another
	// checkout/worktree (for example a profile generated in the main checkout
	// and applied to a diff temporary worktree).
	var suffixMatches []string
	for _, file := range r.files {
		if strings.HasSuffix(normalized, "/"+file) {
			suffixMatches = append(suffixMatches, file)
		}
	}
	if len(suffixMatches) == 1 {
		return suffixMatches[0], true
	}
	return "", false
}

func (r *coverFileResolver) candidates(raw, normalized string) []string {
	out := make([]string, 0, 8)
	add := func(candidate string) {
		candidate = cleanCoverPath(candidate)
		if candidate != "" {
			out = append(out, candidate)
		}
	}
	if filepath.IsAbs(raw) && r.root != "" {
		if rel, err := filepath.Rel(r.root, raw); err == nil {
			add(rel)
		}
	}
	// Check concrete indexed packages before module-prefix stripping: workspace
	// modules with overlapping relative paths (root pkg/foo.go and sub/pkg/foo.go)
	// would otherwise have the shorter module-prefix candidate misattribute the
	// file to the wrong module's package.
	for _, pkg := range r.packages {
		if !strings.HasPrefix(normalized, pkg.PkgPath+"/") {
			continue
		}
		rest := strings.TrimPrefix(normalized, pkg.PkgPath+"/")
		if strings.Contains(rest, "/") {
			// This is a child subpackage, not a file directly in pkg.
			continue
		}
		if pkg.Dir != "" && r.root != "" {
			if rel, err := filepath.Rel(r.root, filepath.Join(pkg.Dir, filepath.FromSlash(rest))); err == nil {
				add(rel)
			}
		}
		if pkg.RelPath != "" {
			if pkg.RelPath == "." {
				add(rest)
			} else {
				add(pkg.RelPath + "/" + rest)
			}
		}
	}
	for _, mod := range r.modules {
		if strings.HasPrefix(normalized, mod+"/") {
			add(strings.TrimPrefix(normalized, mod+"/"))
		}
	}
	return out
}

func sortCoverFuncs(symbols []*Symbol) {
	sort.Slice(symbols, func(i, j int) bool {
		if symbols[i].Line != symbols[j].Line {
			return symbols[i].Line < symbols[j].Line
		}
		leftEnd := symbolCoverEndLine(symbols[i])
		rightEnd := symbolCoverEndLine(symbols[j])
		if leftEnd != rightEnd {
			return leftEnd < rightEnd
		}
		return symbols[i].ID < symbols[j].ID
	})
}

func symbolCoverEndLine(sym *Symbol) int {
	if sym.EndLine > 0 {
		return sym.EndLine
	}
	if sym.LOC > 0 {
		return sym.Line + sym.LOC - 1
	}
	return sym.Line
}

func matchCoverBlock(symbols []*Symbol, line int) *Symbol {
	var best *Symbol
	bestSpan := 0
	for _, sym := range symbols {
		if sym.Line <= 0 {
			continue
		}
		end := symbolCoverEndLine(sym)
		if line < sym.Line || line > end {
			continue
		}
		span := end - sym.Line
		if best == nil || span < bestSpan || (span == bestSpan && sym.Line > best.Line) {
			best = sym
			bestSpan = span
		}
	}
	return best
}

func coverBlockKeyLess(a, b coverBlockKey) bool {
	if a.File != b.File {
		return a.File < b.File
	}
	if a.StartLine != b.StartLine {
		return a.StartLine < b.StartLine
	}
	if a.StartCol != b.StartCol {
		return a.StartCol < b.StartCol
	}
	if a.EndLine != b.EndLine {
		return a.EndLine < b.EndLine
	}
	return a.EndCol < b.EndCol
}

func staleCoverageWarnings(unknownFiles, unmatched map[string]int) []string {
	var warnings []string
	if len(unknownFiles) > 0 {
		names := make([]string, 0, len(unknownFiles))
		blocks := 0
		for name, count := range unknownFiles {
			names = append(names, name)
			blocks += count
		}
		sort.Strings(names)
		display := names
		if len(display) > 5 {
			display = display[:5]
		}
		suffix := ""
		if len(names) > len(display) {
			suffix = fmt.Sprintf(" (+%d more)", len(names)-len(display))
		}
		warnings = append(warnings, fmt.Sprintf(
			"coverprofile: %d block(s) reference %d file(s) not in index (stale profile?): %s%s",
			blocks, len(names), strings.Join(display, ", "), suffix))
	}
	if len(unmatched) > 0 {
		files := make([]string, 0, len(unmatched))
		for file := range unmatched {
			files = append(files, file)
		}
		sort.Strings(files)
		for _, file := range files {
			warnings = append(warnings, fmt.Sprintf(
				"coverprofile: %d block(s) in %s did not match any indexed function (stale profile?)",
				unmatched[file], file))
		}
	}
	return warnings
}

func dedupeStrings(values []string) []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(values))
	for _, value := range values {
		if value == "" || seen[value] {
			continue
		}
		seen[value] = true
		out = append(out, value)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}
