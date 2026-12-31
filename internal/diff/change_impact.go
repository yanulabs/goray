package diff

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/yanulabs/goray/internal/index"
)

// BuildChangeImpactContext indexes the live working tree and the base ref, then
// maps their git diff to changed symbols. It is the CLI entry point.
func BuildChangeImpactContext(ctx context.Context, opts Options, impactOpts ChangeImpactOptions) (ChangeImpactReport, error) {
	opts = normalizeOptions(opts)
	impactOpts = normalizeChangeImpactOptions(impactOpts)
	repo, baseCommit, err := resolveRepoRef(ctx, opts)
	if err != nil {
		return ChangeImpactReport{}, err
	}
	headRoot, err := index.ResolveProjectRoot(opts.Path, opts.Workspace)
	if err != nil {
		return ChangeImpactReport{}, err
	}
	rel, err := repoRelative(repo, headRoot)
	if err != nil {
		return ChangeImpactReport{}, err
	}
	baseRoot, cleanup, err := addRefWorktree(ctx, opts, repo, baseCommit, rel, "base")
	if err != nil {
		return ChangeImpactReport{}, err
	}
	defer cleanup()

	buildOpts := buildOptions(opts)
	head, err := index.BuildWithOptionsContext(ctx, headRoot, buildOpts)
	if err != nil {
		return ChangeImpactReport{}, fmt.Errorf("index working tree: %w", err)
	}
	base, err := index.BuildWithOptionsContext(ctx, baseRoot, buildOpts)
	if err != nil {
		return ChangeImpactReport{}, fmt.Errorf("index base ref: %w", err)
	}
	return finishChangeImpact(ctx, opts, impactOpts, repo, baseCommit, rel, headRoot, base, head)
}

// BuildChangeImpactWithHeadContext compares an existing live snapshot against a
// base ref and indexes only the base worktree. MCP callers use this so the
// working tree is never rebuilt.
func BuildChangeImpactWithHeadContext(ctx context.Context, opts Options, impactOpts ChangeImpactOptions, head *index.Index) (ChangeImpactReport, error) {
	if head == nil {
		return ChangeImpactReport{}, errors.New("head index is required")
	}
	opts = normalizeOptions(opts)
	impactOpts = normalizeChangeImpactOptions(impactOpts)
	repo, baseCommit, err := resolveRepoRef(ctx, opts)
	if err != nil {
		return ChangeImpactReport{}, err
	}
	headRoot := head.RootDir
	if headRoot == "" {
		headRoot = opts.Path
	}
	if headRoot == "" {
		return ChangeImpactReport{}, errors.New("head index has no root directory")
	}
	rel, err := repoRelative(repo, headRoot)
	if err != nil {
		return ChangeImpactReport{}, err
	}
	baseRoot, cleanup, err := addRefWorktree(ctx, opts, repo, baseCommit, rel, "base")
	if err != nil {
		return ChangeImpactReport{}, err
	}
	defer cleanup()

	base, err := index.BuildWithOptionsContext(ctx, baseRoot, buildOptions(opts))
	if err != nil {
		return ChangeImpactReport{}, fmt.Errorf("index base ref: %w", err)
	}
	return finishChangeImpact(ctx, opts, impactOpts, repo, baseCommit, rel, headRoot, base, head)
}

func finishChangeImpact(ctx context.Context, opts Options, impactOpts ChangeImpactOptions, repo, baseCommit, rel, headRoot string, base, head *index.Index) (ChangeImpactReport, error) {
	files, err := changedFilesContext(ctx, repo, baseCommit, rel, headRoot)
	if err != nil {
		return ChangeImpactReport{}, err
	}
	report := computeChangeImpact(base, head, repo, rel, files, impactOpts)
	report.BaseRef = opts.BaseRef
	report.BaseCommit = baseCommit
	report.HeadRef = "working tree"
	report.Head = baseCommit
	if headCommit, err := gitOutput(ctx, repo, "rev-parse", "--verify", "HEAD^{commit}"); err == nil {
		report.Head = strings.TrimSpace(headCommit)
	}
	report.Files = append([]string(nil), impactOpts.Files...)
	report.Partial, report.ExcludedPackages = partialIndexState(base, head)
	return report, nil
}

// changedFileDiff is one parsed git diff file entry. Path is the working-tree
// path; OldPath is set for renames.
type changedFileDiff struct {
	Path         string
	OldPath      string
	Status       string
	Hunks        []diffHunk
	AddedLines   int
	RemovedLines int
}

type diffHunk struct {
	OldStart int
	OldLines int
	NewStart int
	NewLines int
}

func changedFilesContext(ctx context.Context, repo, baseCommit, rel, headRoot string) ([]changedFileDiff, error) {
	out, err := gitOutput(ctx, repo, "-c", "core.quotePath=false", "diff", "--unified=0",
		"--no-color", "--no-ext-diff", "--no-textconv", "--find-renames", baseCommit, "--")
	if err != nil {
		return nil, fmt.Errorf("git diff: %w", err)
	}
	files := parseGitDiff(out)
	seen := make(map[string]bool, len(files))
	for _, file := range files {
		seen[file.Path] = true
		if file.OldPath != "" {
			seen[file.OldPath] = true
		}
	}

	// Untracked files are part of the working tree but never appear in git
	// diff output. Query git directly instead of the index's cached untracked
	// set: committing a file does not touch it, so a watcher may not have
	// refreshed that set yet.
	untracked, err := gitOutput(ctx, repo, "ls-files", "--others", "--exclude-standard", "-z", "--")
	if err != nil {
		return nil, fmt.Errorf("list untracked files: %w", err)
	}
	for _, repoPath := range strings.Split(untracked, "\x00") {
		repoPath = path.Clean(filepath.ToSlash(repoPath))
		if repoPath == "" || repoPath == "." || seen[repoPath] || !inIndexedTree(rel, repoPath) {
			continue
		}
		indexPath := indexedDisplayPath(rel, repoPath)
		if indexPath == "." {
			continue
		}
		fullPath := filepath.Join(headRoot, filepath.FromSlash(indexPath))
		if _, err := os.Stat(fullPath); err != nil {
			continue
		}
		lines := countFileLines(fullPath)
		if lines == 0 {
			lines = 1
		}
		files = append(files, changedFileDiff{
			Path: repoPath, Status: ChangeAdded,
			Hunks:      []diffHunk{{NewStart: 1, NewLines: lines}},
			AddedLines: lines,
		})
	}
	return files, nil
}

func parseGitDiff(output string) []changedFileDiff {
	var files []changedFileDiff
	var current *changedFileDiff
	inHunk := false
	flush := func() {
		if current == nil {
			return
		}
		if current.Path == "" {
			current.Path = current.OldPath
		}
		if current.Status == "" {
			current.Status = ChangeModified
		}
		if current.Path != "" {
			files = append(files, *current)
		}
		current = nil
		inHunk = false
	}
	reader := bufio.NewReader(strings.NewReader(output))
	for {
		line, readErr := reader.ReadString('\n')
		if len(line) > 0 {
			line = strings.TrimSuffix(line, "\n")
			line = strings.TrimSuffix(line, "\r")
			switch {
			case strings.HasPrefix(line, "diff --git "):
				flush()
				current = &changedFileDiff{}
				if oldPath, newPath := parseDiffGitHeader(line); newPath != "" {
					current.OldPath = oldPath
					current.Path = newPath
				}
			case current == nil:
				continue
			case strings.HasPrefix(line, "@@ "):
				inHunk = true
				hunk, ok := parseHunkHeader(line)
				if !ok {
					continue
				}
				current.Hunks = append(current.Hunks, hunk)
				current.AddedLines += hunk.NewLines
				current.RemovedLines += hunk.OldLines
			case inHunk:
				// Hunk bodies (added/removed lines) can start with prefixes
				// such as "--- " or "+++ "; never treat them as file headers.
				continue
			case strings.HasPrefix(line, "new file mode "):
				current.Status = ChangeAdded
			case strings.HasPrefix(line, "deleted file mode "):
				current.Status = ChangeRemoved
			case strings.HasPrefix(line, "rename from "):
				current.OldPath = unquoteGitPath(strings.TrimPrefix(line, "rename from "))
				current.Status = ChangeRenamed
			case strings.HasPrefix(line, "rename to "):
				current.Path = unquoteGitPath(strings.TrimPrefix(line, "rename to "))
				current.Status = ChangeRenamed
			case strings.HasPrefix(line, "--- "):
				value := unquoteGitPath(strings.TrimPrefix(line, "--- "))
				if value == "/dev/null" {
					current.Status = ChangeAdded
				} else if pathValue := stripDiffPrefix(value); pathValue != "" {
					current.OldPath = pathValue
					if current.Path == "" {
						current.Path = pathValue
					}
				}
			case strings.HasPrefix(line, "+++ "):
				value := unquoteGitPath(strings.TrimPrefix(line, "+++ "))
				if value == "/dev/null" {
					current.Status = ChangeRemoved
				} else if pathValue := stripDiffPrefix(value); pathValue != "" {
					current.Path = pathValue
				}
			}
		}
		if readErr != nil {
			break
		}
	}
	flush()
	sort.Slice(files, func(i, j int) bool {
		if files[i].Path != files[j].Path {
			return files[i].Path < files[j].Path
		}
		return files[i].OldPath < files[j].OldPath
	})
	return files
}

func parseDiffGitHeader(line string) (oldPath, newPath string) {
	rest := strings.TrimSpace(strings.TrimPrefix(line, "diff --git "))
	if strings.HasPrefix(rest, "\"") {
		first, remainder := splitQuotedGitPath(rest)
		second := strings.TrimSpace(remainder)
		return stripDiffPrefix(unquoteGitPath(first)), stripDiffPrefix(unquoteGitPath(second))
	}
	if separator := strings.LastIndex(rest, " b/"); separator >= 0 && strings.HasPrefix(rest, "a/") {
		return unquoteGitPath(rest[2:separator]), unquoteGitPath(rest[separator+3:])
	}
	fields := strings.Fields(rest)
	if len(fields) == 2 {
		return stripDiffPrefix(unquoteGitPath(fields[0])), stripDiffPrefix(unquoteGitPath(fields[1]))
	}
	return "", ""
}

func splitQuotedGitPath(value string) (first, remainder string) {
	escaped := false
	for i := 1; i < len(value); i++ {
		switch {
		case escaped:
			escaped = false
		case value[i] == '\\':
			escaped = true
		case value[i] == '"':
			return value[:i+1], value[i+1:]
		}
	}
	return value, ""
}

func unquoteGitPath(value string) string {
	value = strings.TrimSpace(value)
	if strings.HasPrefix(value, "\"") && strings.HasSuffix(value, "\"") {
		if unquoted, err := strconv.Unquote(value); err == nil {
			return unquoted
		}
	}
	return value
}

func stripDiffPrefix(value string) string {
	value = strings.TrimSpace(value)
	if tab := strings.IndexByte(value, '\t'); tab >= 0 {
		value = value[:tab]
	}
	switch {
	case strings.HasPrefix(value, "a/"):
		return value[2:]
	case strings.HasPrefix(value, "b/"):
		return value[2:]
	}
	return value
}

func parseHunkHeader(line string) (diffHunk, bool) {
	rest := strings.TrimPrefix(line, "@@ ")
	if end := strings.Index(rest, " @@"); end >= 0 {
		rest = rest[:end]
	}
	fields := strings.Fields(rest)
	if len(fields) != 2 {
		return diffHunk{}, false
	}
	oldStart, oldLines, ok := parseHunkRange(fields[0])
	if !ok {
		return diffHunk{}, false
	}
	newStart, newLines, ok := parseHunkRange(fields[1])
	if !ok {
		return diffHunk{}, false
	}
	return diffHunk{OldStart: oldStart, OldLines: oldLines, NewStart: newStart, NewLines: newLines}, true
}

func parseHunkRange(value string) (start, count int, ok bool) {
	if len(value) < 2 || (value[0] != '-' && value[0] != '+') {
		return 0, 0, false
	}
	count = 1
	digits := value[1:]
	if comma := strings.IndexByte(digits, ','); comma >= 0 {
		parsed, err := strconv.Atoi(digits[comma+1:])
		if err != nil {
			return 0, 0, false
		}
		count = parsed
		digits = digits[:comma]
	}
	parsed, err := strconv.Atoi(digits)
	if err != nil {
		return 0, 0, false
	}
	return parsed, count, true
}

func countFileLines(file string) int {
	data, err := os.ReadFile(file)
	if err != nil {
		return 0
	}
	if len(data) == 0 {
		return 0
	}
	lines := bytes.Count(data, []byte("\n"))
	if !bytes.HasSuffix(data, []byte("\n")) {
		lines++
	}
	return lines
}

func joinRepoPath(rel, file string) string {
	if rel == "" || rel == "." {
		return path.Clean(filepath.ToSlash(file))
	}
	return path.Clean(path.Join(filepath.ToSlash(rel), filepath.ToSlash(file)))
}

// indexedDisplayPath converts a repository-relative git path to the
// index-relative path used by symbols and the rest of goray's output.
func indexedDisplayPath(rel, repoPath string) string {
	if repoPath == "" {
		return ""
	}
	if rel == "" || rel == "." {
		return repoPath
	}
	rel = path.Clean(filepath.ToSlash(rel))
	if repoPath == rel {
		return "."
	}
	if strings.HasPrefix(repoPath, rel+"/") {
		return strings.TrimPrefix(repoPath, rel+"/")
	}
	return repoPath
}

func inIndexedTree(rel, repoPath string) bool {
	if rel == "" || rel == "." {
		return true
	}
	rel = path.Clean(filepath.ToSlash(rel))
	return repoPath == rel || strings.HasPrefix(repoPath, rel+"/")
}

// impactPathFilter matches repository-relative paths. Module-relative inputs
// are accepted too so subdirectory callers do not need to repeat the prefix.
type impactPathFilter struct {
	active bool
	rel    string
	paths  map[string]bool
}

func newImpactPathFilter(files []string, repo, rel string) impactPathFilter {
	filter := impactPathFilter{rel: rel, paths: map[string]bool{}}
	for _, file := range files {
		value := strings.TrimSpace(file)
		if value == "" {
			continue
		}
		if filepath.IsAbs(value) {
			if relative, err := filepath.Rel(repo, value); err == nil {
				value = relative
			}
		}
		value = path.Clean(strings.TrimPrefix(filepath.ToSlash(value), "./"))
		filter.paths[value] = true
		filter.active = true
	}
	return filter
}

func (f impactPathFilter) matches(file changedFileDiff) bool {
	if !f.active {
		return true
	}
	if f.paths[file.Path] || (file.OldPath != "" && f.paths[file.OldPath]) {
		return true
	}
	if f.rel != "" && f.rel != "." {
		prefix := path.Clean(filepath.ToSlash(f.rel)) + "/"
		for _, candidate := range []string{file.Path, file.OldPath} {
			if strings.HasPrefix(candidate, prefix) && f.paths[strings.TrimPrefix(candidate, prefix)] {
				return true
			}
		}
	}
	return false
}

func symbolsByRepoFile(idx *index.Index, rel string) map[string][]*index.Symbol {
	out := map[string][]*index.Symbol{}
	for _, sym := range idx.Symbols {
		repoPath := joinRepoPath(rel, sym.File)
		out[repoPath] = append(out[repoPath], sym)
	}
	for _, symbols := range out {
		sort.Slice(symbols, func(i, j int) bool {
			if symbols[i].Line != symbols[j].Line {
				return symbols[i].Line < symbols[j].Line
			}
			return symbols[i].ID < symbols[j].ID
		})
	}
	return out
}

func symbolEndLine(sym *index.Symbol) int {
	if sym.EndLine < sym.Line {
		return sym.Line
	}
	return sym.EndLine
}

func overlapsRange(sym *index.Symbol, start, count int) bool {
	if count <= 0 {
		return false
	}
	return sym.Line <= start+count-1 && symbolEndLine(sym) >= start
}

func overlappingSymbols(symbols []*index.Symbol, start, count int) []*index.Symbol {
	if count <= 0 {
		return nil
	}
	out := make([]*index.Symbol, 0, 4)
	for _, sym := range symbols {
		if overlapsRange(sym, start, count) {
			out = append(out, sym)
		}
	}
	return out
}

type renamePair struct {
	before *index.Symbol
	after  *index.Symbol
}

func computeChangeImpact(base, head *index.Index, repo, rel string, files []changedFileDiff, opts ChangeImpactOptions) ChangeImpactReport {
	opts = normalizeChangeImpactOptions(opts)
	filter := newImpactPathFilter(opts.Files, repo, rel)

	changedFiles, modified, removed, added, renamed := collectFileChanges(base, head, rel, files, filter)

	apiChanges := compareAPI(base, head)
	changes := buildChangedSymbols(base, head, modified, removed, added, renamed, apiChanges, opts)
	sortChangedSymbols(changes)
	annotateChangedFiles(changedFiles, changes)

	breaking := filterAPI(apiChanges, relevantAPIKeys(changes))
	tests, testPackages := aggregateChangeTests(changes)
	untested := untestedChangeIDs(changes)

	report := ChangeImpactReport{
		Summary:         summarizeChanges(changedFiles, changes, tests, testPackages, untested, breaking),
		ChangedFiles:    nonNilFiles(changedFiles),
		Tests:           tests,
		TestPackages:    testPackages,
		UntestedChanges: nonNilStrings(untested),
		BreakingAPI:     breaking,
		Suggested:       suggestedTestCommand(tests),
		TotalChanges:    len(changes),
		Limit:           opts.Limit,
		Offset:          opts.Offset,
	}
	paginateChanges(&report, changes, opts)
	return report
}

func collectFileChanges(base, head *index.Index, rel string, files []changedFileDiff, filter impactPathFilter) ([]ChangedFile, map[string]*index.Symbol, map[string]*index.Symbol, map[string]*index.Symbol, map[string]renamePair) {
	baseByFile := symbolsByRepoFile(base, rel)
	headByFile := symbolsByRepoFile(head, rel)
	modified := map[string]*index.Symbol{}
	removed := map[string]*index.Symbol{}
	added := map[string]*index.Symbol{}
	renamed := map[string]renamePair{}
	changedFiles := make([]ChangedFile, 0, len(files))

	for _, file := range files {
		if !inIndexedTree(rel, file.Path) && (file.OldPath == "" || !inIndexedTree(rel, file.OldPath)) {
			continue
		}
		if !filter.matches(file) {
			continue
		}
		basePath := file.OldPath
		if basePath == "" {
			basePath = file.Path
		}
		localModified, localRemoved, localAdded, pairs := collectFileSymbols(
			base, head, baseByFile[basePath], headByFile[file.Path], file,
		)
		mergeFileSymbols(modified, removed, added, renamed, localModified, localRemoved, localAdded, pairs)

		changedPath := indexedDisplayPath(rel, file.Path)
		oldPath := indexedDisplayPath(rel, file.OldPath)
		if oldPath == changedPath {
			oldPath = ""
		}
		changedFiles = append(changedFiles, ChangedFile{
			Path: changedPath, OldPath: oldPath, Status: file.Status,
			AddedLines: file.AddedLines, RemovedLines: file.RemovedLines, Symbols: []string{},
		})
	}
	sort.Slice(changedFiles, func(i, j int) bool { return changedFiles[i].Path < changedFiles[j].Path })
	return changedFiles, modified, removed, added, renamed
}

func collectFileSymbols(base, head *index.Index, baseSymbols, headSymbols []*index.Symbol, file changedFileDiff) (map[string]*index.Symbol, map[string]*index.Symbol, map[string]*index.Symbol, []renamePair) {
	localModified := map[string]*index.Symbol{}
	localRemoved := map[string]*index.Symbol{}
	localAdded := map[string]*index.Symbol{}
	if file.Status != ChangeRenamed || len(file.Hunks) > 0 {
		for _, hunk := range file.Hunks {
			collectHunkSymbols(head, baseSymbols, hunk.OldStart, hunk.OldLines, localModified, localRemoved, true)
			collectHunkSymbols(base, headSymbols, hunk.NewStart, hunk.NewLines, localModified, localAdded, false)
		}
	}
	return localModified, localRemoved, localAdded, pairRenames(file, localRemoved, localAdded)
}

// collectHunkSymbols records symbols overlapping one side of a hunk. IDs that
// exist on both sides are modifications; one-sided IDs become removal or
// addition candidates. preferOther stores the counterpart symbol (the head
// side when scanning base ranges) so modified entries always reference head
// metadata.
func collectHunkSymbols(other *index.Index, symbols []*index.Symbol, start, count int, modified, oneSided map[string]*index.Symbol, preferOther bool) {
	for _, sym := range overlappingSymbols(symbols, start, count) {
		if counterpart, ok := other.Symbols[sym.ID]; ok {
			if preferOther {
				modified[sym.ID] = counterpart
			} else {
				modified[sym.ID] = sym
			}
			continue
		}
		if _, ok := oneSided[sym.ID]; !ok {
			oneSided[sym.ID] = sym
		}
	}
}

func mergeFileSymbols(modified, removed, added map[string]*index.Symbol, renamed map[string]renamePair, localModified, localRemoved, localAdded map[string]*index.Symbol, pairs []renamePair) {
	for id, sym := range localModified {
		modified[id] = sym
		delete(removed, id)
		delete(added, id)
	}
	pairedBefore := map[string]bool{}
	pairedAfter := map[string]bool{}
	for _, pair := range pairs {
		pairedBefore[pair.before.ID] = true
		pairedAfter[pair.after.ID] = true
		renamed[pair.before.ID+"\x00"+pair.after.ID] = pair
	}
	for id, sym := range localRemoved {
		if !pairedBefore[id] {
			removed[id] = sym
		}
	}
	for id, sym := range localAdded {
		if !pairedAfter[id] {
			added[id] = sym
		}
	}
}

func buildChangedSymbols(base, head *index.Index, modified, removed, added map[string]*index.Symbol, renamed map[string]renamePair, apiChanges API, opts ChangeImpactOptions) []ChangedSymbol {
	baseAPI := exportedAPI(base)
	headAPI := exportedAPI(head)
	apiKind := apiChangeKinds(apiChanges)
	changes := make([]ChangedSymbol, 0, len(modified)+len(removed)+len(added)+len(renamed))
	appendChange := func(change ChangedSymbol) {
		change.ExportedAPI = symbolInAPI(baseAPI, headAPI, change.Before, change.After)
		change.APIChange, change.BreakingAPI = changeAPIKind(change.Change, change.Before, change.After, apiKind)
		enrichChangeImpact(&change, base, head, opts)
		changes = append(changes, change)
	}
	for _, sym := range removed {
		appendChange(newChangedSymbol(ChangeRemoved, sym, nil))
	}
	for _, sym := range added {
		appendChange(newChangedSymbol(ChangeAdded, nil, sym))
	}
	for id, sym := range modified {
		appendChange(newChangedSymbol(ChangeModified, base.Symbols[id], sym))
	}
	for _, pair := range renamed {
		appendChange(newChangedSymbol(ChangeRenamed, pair.before, pair.after))
	}
	return changes
}

func enrichChangeImpact(change *ChangedSymbol, base, head *index.Index, opts ChangeImpactOptions) {
	side := head
	sym := head.Symbols[change.ID]
	if change.Change == ChangeRemoved {
		side = base
		sym = base.Symbols[change.ID]
	}
	if sym == nil {
		change.Tests = []index.TestReach{}
		change.Untested = true
		return
	}
	impact, impactTruncated := boundedImpact(side, sym, opts)
	change.Impact = impact
	change.Tests = nonNilTests(impact.TestsToRun)
	change.Truncated = impactTruncated || impact.TestsToRunTruncated
	change.Untested = len(change.Tests) == 0
}

func boundedImpact(side *index.Index, sym *index.Symbol, opts ChangeImpactOptions) (index.Impact, bool) {
	impact := side.ImpactBySymbol(sym, opts.Depth)
	if opts.CallerLimit <= 0 || len(impact.TransitiveCallers) <= opts.CallerLimit {
		return impact, false
	}
	impact.TransitiveCallers = append([]string(nil), impact.TransitiveCallers[:opts.CallerLimit]...)
	if len(impact.Callers) > opts.CallerLimit {
		impact.Callers = append([]string(nil), impact.Callers[:opts.CallerLimit]...)
	}
	return impact, true
}

func apiChangeKinds(apiChanges API) map[string]string {
	kind := map[string]string{}
	for _, change := range apiChanges.Added {
		kind[change.ID] = ChangeAdded
	}
	for _, change := range apiChanges.Modified {
		kind[change.ID] = ChangeModified
	}
	for _, change := range apiChanges.Removed {
		kind[change.ID] = ChangeRemoved
	}
	return kind
}

func sortChangedSymbols(changes []ChangedSymbol) {
	sort.Slice(changes, func(i, j int) bool {
		if changes[i].File != changes[j].File {
			return changes[i].File < changes[j].File
		}
		if changes[i].Line != changes[j].Line {
			return changes[i].Line < changes[j].Line
		}
		if changes[i].Change != changes[j].Change {
			return changes[i].Change < changes[j].Change
		}
		return changes[i].ID < changes[j].ID
	})
}

func annotateChangedFiles(changedFiles []ChangedFile, changes []ChangedSymbol) {
	symbolsByPath := map[string][]string{}
	for _, change := range changes {
		symbolsByPath[change.File] = append(symbolsByPath[change.File], change.ID)
	}
	for i := range changedFiles {
		ids := symbolsByPath[changedFiles[i].Path]
		sort.Strings(ids)
		changedFiles[i].Symbols = nonNilStrings(ids)
	}
}

func relevantAPIKeys(changes []ChangedSymbol) map[string]bool {
	relevant := map[string]bool{}
	for _, change := range changes {
		if change.Before != nil {
			relevant[apiKey(change.Before)] = true
		}
		if change.After != nil {
			relevant[apiKey(change.After)] = true
		}
	}
	return relevant
}

func untestedChangeIDs(changes []ChangedSymbol) []string {
	untested := make([]string, 0)
	for _, change := range changes {
		if change.Untested {
			untested = append(untested, change.ID)
		}
	}
	sort.Strings(untested)
	return untested
}

func summarizeChanges(changedFiles []ChangedFile, changes []ChangedSymbol, tests []TestToRun, testPackages, untested []string, breaking API) ChangeImpactSummary {
	summary := ChangeImpactSummary{
		ChangedFiles: len(changedFiles), ChangedSymbols: len(changes),
		Tests: len(tests), TestPackages: len(testPackages),
		BreakingAPI:     len(breaking.Removed) + len(breaking.Modified),
		UntestedChanges: len(untested),
	}
	callers := map[string]struct{}{}
	for _, change := range changes {
		switch change.Change {
		case ChangeAdded:
			summary.Added++
		case ChangeModified:
			summary.Modified++
		case ChangeRemoved:
			summary.Removed++
		case ChangeRenamed:
			summary.Renamed++
		}
		if change.ExportedAPI {
			summary.ExportedAPI++
		}
		if change.Truncated {
			summary.Truncated = true
		}
		for _, caller := range change.Impact.TransitiveCallers {
			callers[caller] = struct{}{}
		}
	}
	summary.Callers = len(callers)
	return summary
}

func paginateChanges(report *ChangeImpactReport, changes []ChangedSymbol, opts ChangeImpactOptions) {
	start := opts.Offset
	if start > len(changes) {
		start = len(changes)
	}
	end := start + opts.Limit
	if end > len(changes) {
		end = len(changes)
	}
	report.Changes = nonNilChanges(changes[start:end])
	report.Returned = len(report.Changes)
	report.Truncated = end < len(changes)
	if report.Truncated {
		report.NextOffset = end
	}
}

func newChangedSymbol(kind string, before, after *index.Symbol) ChangedSymbol {
	sym := before
	if after != nil {
		sym = after
	}
	change := ChangedSymbol{
		ID: sym.ID, Name: sym.Name, Kind: sym.Kind, File: sym.File, Line: sym.Line,
		EndLine: sym.EndLine, Change: kind, Tests: []index.TestReach{},
	}
	if before != nil {
		change.Before = newChangeSymbolRef(before)
	}
	if after != nil {
		change.After = newChangeSymbolRef(after)
	}
	return change
}

func newChangeSymbolRef(sym *index.Symbol) *ChangeSymbolRef {
	return &ChangeSymbolRef{
		ID: sym.ID, CanonicalID: canonicalAPIKey(sym), Name: sym.Name, Kind: sym.Kind,
		File: sym.File, Line: sym.Line, EndLine: sym.EndLine, Signature: sym.Signature,
		Exported: sym.Exported,
	}
}

// canonicalAPIKey matches the key used by compareAPI/exportedAPI.
func canonicalAPIKey(sym *index.Symbol) string {
	if canonical := sym.CanonicalID(); canonical != "" {
		return canonical
	}
	return sym.ID
}

func apiKey(ref *ChangeSymbolRef) string {
	if ref.CanonicalID != "" {
		return ref.CanonicalID
	}
	return ref.ID
}

func symbolInAPI(base, head map[string]APIChange, before, after *ChangeSymbolRef) bool {
	if before != nil {
		if _, ok := base[apiKey(before)]; ok {
			return true
		}
	}
	if after != nil {
		if _, ok := head[apiKey(after)]; ok {
			return true
		}
	}
	return false
}

func changeAPIKind(kind string, before, after *ChangeSymbolRef, apiKind map[string]string) (string, bool) {
	switch kind {
	case ChangeRenamed:
		if after != nil && apiKind[apiKey(after)] == ChangeAdded {
			return ChangeRenamed, before != nil && apiKind[apiKey(before)] == ChangeRemoved
		}
		if before != nil {
			api := apiKind[apiKey(before)]
			return api, api == ChangeRemoved || api == ChangeModified
		}
	case ChangeRemoved:
		if before != nil {
			api := apiKind[apiKey(before)]
			return api, api == ChangeRemoved
		}
	case ChangeAdded:
		if after != nil {
			api := apiKind[apiKey(after)]
			return api, false
		}
	case ChangeModified:
		api := ""
		if after != nil {
			api = apiKind[apiKey(after)]
		}
		if api == "" && before != nil {
			api = apiKind[apiKey(before)]
		}
		if after != nil {
			return api, api == ChangeModified || api == ChangeRemoved
		}
	}
	return "", false
}

// pairRenames pairs removed and added symbols from the same hunk, preferring
// identical signatures. A one-to-one hunk with differing signatures is still a
// rename when the old name disappeared and the new name appeared together.
func pairRenames(file changedFileDiff, removed, added map[string]*index.Symbol) []renamePair {
	if len(removed) == 0 || len(added) == 0 {
		return nil
	}
	paired := map[string]bool{}
	pairs := make([]renamePair, 0)
	for _, hunk := range file.Hunks {
		if hunk.OldLines == 0 || hunk.NewLines == 0 {
			continue
		}
		oldCandidates := unpairedOverlaps(removed, hunk.OldStart, hunk.OldLines, paired)
		newCandidates := unpairedOverlaps(added, hunk.NewStart, hunk.NewLines, paired)
		if len(oldCandidates) == 0 || len(newCandidates) == 0 {
			continue
		}
		for _, before := range oldCandidates {
			for _, after := range newCandidates {
				if paired[before.ID] || paired[after.ID] {
					continue
				}
				if before.Kind == after.Kind && before.Signature == after.Signature {
					paired[before.ID] = true
					paired[after.ID] = true
					pairs = append(pairs, renamePair{before: before, after: after})
					break
				}
			}
		}
		oldCandidates = unpairedOverlaps(removed, hunk.OldStart, hunk.OldLines, paired)
		newCandidates = unpairedOverlaps(added, hunk.NewStart, hunk.NewLines, paired)
		if len(oldCandidates) == 1 && len(newCandidates) == 1 && oldCandidates[0].Kind == newCandidates[0].Kind {
			before, after := oldCandidates[0], newCandidates[0]
			paired[before.ID] = true
			paired[after.ID] = true
			pairs = append(pairs, renamePair{before: before, after: after})
		}
	}
	return pairs
}

func unpairedOverlaps(symbols map[string]*index.Symbol, start, count int, paired map[string]bool) []*index.Symbol {
	out := make([]*index.Symbol, 0, len(symbols))
	for id, sym := range symbols {
		if paired[id] {
			continue
		}
		if overlapsRange(sym, start, count) {
			out = append(out, sym)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Line != out[j].Line {
			return out[i].Line < out[j].Line
		}
		return out[i].ID < out[j].ID
	})
	return out
}

func filterAPI(changes API, relevant map[string]bool) API {
	out := API{Removed: []APIChange{}, Modified: []APIChange{}, Added: []APIChange{}}
	for _, change := range changes.Removed {
		if relevant[change.ID] {
			out.Removed = append(out.Removed, change)
		}
	}
	for _, change := range changes.Modified {
		if relevant[change.ID] {
			out.Modified = append(out.Modified, change)
		}
	}
	for _, change := range changes.Added {
		if relevant[change.ID] {
			out.Added = append(out.Added, change)
		}
	}
	return out
}

func aggregateChangeTests(changes []ChangedSymbol) ([]TestToRun, []string) {
	byID := map[string]*TestToRun{}
	for _, change := range changes {
		for _, test := range change.Tests {
			entry, ok := byID[test.ID]
			if !ok {
				entry = &TestToRun{
					ID: test.ID, Name: test.Name, Package: test.Package,
					PkgPath: test.PkgPath, PkgRel: test.PkgRel, File: test.File, Line: test.Line,
				}
				byID[test.ID] = entry
			}
			if !containsString(entry.Symbols, change.ID) {
				entry.Symbols = append(entry.Symbols, change.ID)
			}
		}
	}
	tests := make([]TestToRun, 0, len(byID))
	pkgSet := map[string]struct{}{}
	for _, test := range byID {
		sort.Strings(test.Symbols)
		tests = append(tests, *test)
	}
	for _, change := range changes {
		for _, pkg := range change.Impact.TestPackagesToRun {
			pkgSet[pkg] = struct{}{}
		}
	}
	for _, test := range tests {
		pkgSet[test.Package] = struct{}{}
	}
	pkgs := make([]string, 0, len(pkgSet))
	for pkg := range pkgSet {
		pkgs = append(pkgs, pkg)
	}
	sort.Strings(pkgs)
	sort.Slice(tests, func(i, j int) bool {
		if tests[i].Package != tests[j].Package {
			return tests[i].Package < tests[j].Package
		}
		if tests[i].File != tests[j].File {
			return tests[i].File < tests[j].File
		}
		if tests[i].Line != tests[j].Line {
			return tests[i].Line < tests[j].Line
		}
		return tests[i].Name < tests[j].Name
	})
	return tests, pkgs
}

func suggestedTestCommand(tests []TestToRun) string {
	if len(tests) == 0 {
		return ""
	}
	names := make([]string, 0, len(tests))
	pkgSet := map[string]struct{}{}
	for _, test := range tests {
		names = append(names, test.Name)
		pkgSet[test.Package] = struct{}{}
	}
	sort.Strings(names)
	names = uniqueStrings(names)
	pkgs := make([]string, 0, len(pkgSet))
	for pkg := range pkgSet {
		pkgs = append(pkgs, pkg)
	}
	sort.Strings(pkgs)
	quoted := make([]string, 0, len(names))
	for _, name := range names {
		quoted = append(quoted, regexp.QuoteMeta(name))
	}
	return "go test -race -count=1 -run '^(" + strings.Join(quoted, "|") + ")$' " + strings.Join(pkgs, " ")
}

func uniqueStrings(values []string) []string {
	if len(values) < 2 {
		return values
	}
	out := values[:1]
	for _, value := range values[1:] {
		if value != out[len(out)-1] {
			out = append(out, value)
		}
	}
	return out
}

func containsString(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}

func nonNilStrings(values []string) []string {
	if values == nil {
		return []string{}
	}
	return values
}

func nonNilTests(values []index.TestReach) []index.TestReach {
	if values == nil {
		return []index.TestReach{}
	}
	return values
}

func nonNilFiles(values []ChangedFile) []ChangedFile {
	if values == nil {
		return []ChangedFile{}
	}
	return values
}

func nonNilChanges(values []ChangedSymbol) []ChangedSymbol {
	if values == nil {
		return []ChangedSymbol{}
	}
	return values
}
