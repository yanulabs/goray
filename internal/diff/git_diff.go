package diff

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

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
