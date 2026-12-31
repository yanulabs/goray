package index

import (
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	// DefaultChurnWindow is the default git history window used for hotspot
	// churn: 90 days ending at the HEAD commit timestamp.
	DefaultChurnWindow = 90 * 24 * time.Hour

	churnTimeout            = 10 * time.Second
	maxChurnCacheEntries    = 128
	churnNotGitWarning      = "git churn unavailable: not a git repository; churn fields omitted"
	churnShallowWarning     = "git churn unavailable: shallow clone history; churn fields omitted"
	churnNoHistoryWarning   = "git churn unavailable: no git history; churn fields omitted"
	churnUnavailableWarning = "git churn unavailable; churn fields omitted"
)

// FileChurn is the git history activity for one file within a churn window.
// Commits counts commits touching the file, Authors counts distinct author
// identities (email, falling back to name), and Churn is Commits + Authors.
type FileChurn struct {
	Commits int `json:"commits"`
	Authors int `json:"authors"`
	Churn   int `json:"churn"`
}

// ChurnRiskScore returns complexity x churn for hotspot ranking. Complexity
// below 1 is treated as 1; zero churn yields zero.
func ChurnRiskScore(complexity, churn int) int {
	if churn <= 0 {
		return 0
	}
	if complexity < 1 {
		complexity = 1
	}
	return complexity * churn
}

// NormalizeChurnWindow returns window when positive, otherwise the 90-day
// default.
func NormalizeChurnWindow(window time.Duration) time.Duration {
	if window <= 0 {
		return DefaultChurnWindow
	}
	return window
}

// ParseChurnWindow parses a churn window relative to the HEAD commit
// timestamp. Accepted forms are an integer number of days, suffixes d (days),
// w (weeks), mo (30-day months), y (365-day years), or a Go duration such as
// 2160h. Empty input selects the 90-day default.
func ParseChurnWindow(raw string) (time.Duration, error) {
	value := strings.TrimSpace(strings.ToLower(raw))
	if value == "" {
		return DefaultChurnWindow, nil
	}
	if days, err := strconv.Atoi(value); err == nil {
		if days <= 0 {
			return 0, fmt.Errorf("churn window must be positive: %q", raw)
		}
		if int64(days) > math.MaxInt64/int64(24*time.Hour) {
			return 0, fmt.Errorf("churn window too large: %q", raw)
		}
		return time.Duration(days) * 24 * time.Hour, nil
	}
	units := []struct {
		suffix string
		unit   time.Duration
	}{
		{suffix: "mo", unit: 30 * 24 * time.Hour},
		{suffix: "d", unit: 24 * time.Hour},
		{suffix: "w", unit: 7 * 24 * time.Hour},
		{suffix: "y", unit: 365 * 24 * time.Hour},
	}
	for _, entry := range units {
		if !strings.HasSuffix(value, entry.suffix) {
			continue
		}
		count, err := strconv.Atoi(strings.TrimSuffix(value, entry.suffix))
		if err != nil || count <= 0 {
			return 0, fmt.Errorf("invalid churn window %q (use e.g. 90d, 12w, 720h)", raw)
		}
		if int64(count) > math.MaxInt64/int64(entry.unit) {
			return 0, fmt.Errorf("churn window too large: %q", raw)
		}
		return time.Duration(count) * entry.unit, nil
	}
	parsed, err := time.ParseDuration(value)
	if err != nil || parsed <= 0 {
		return 0, fmt.Errorf("invalid churn window %q (use e.g. 90d, 12w, 720h)", raw)
	}
	return parsed, nil
}

type churnSnapshot struct {
	available bool
	warning   string
	head      string
	window    time.Duration
	files     map[string]FileChurn // paths relative to the indexed root
}

type churnCacheKey struct {
	root   string
	window time.Duration
}

type churnCacheEntry struct {
	head     string
	snapshot churnSnapshot
}

var (
	churnCacheMu      sync.Mutex
	churnCacheEntries = map[churnCacheKey]churnCacheEntry{}
)

// ChurnWindowOrDefault returns the index's configured default churn window or
// the 90-day default.
func (idx *Index) ChurnWindowOrDefault() time.Duration {
	if idx == nil || idx.ChurnWindow <= 0 {
		return DefaultChurnWindow
	}
	return idx.ChurnWindow
}

func (idx *Index) effectiveChurnWindow(window time.Duration) time.Duration {
	if window > 0 {
		return window
	}
	return idx.ChurnWindowOrDefault()
}

// FileChurnMap returns per-file churn keyed by root-relative path for window,
// or nil when git history is unavailable, plus a single deterministic warning.
// A zero window selects the index's default churn window.
func (idx *Index) FileChurnMap(window time.Duration) (map[string]FileChurn, string) {
	if idx == nil || idx.RootDir == "" {
		return nil, churnNotGitWarning
	}
	snapshot := idx.churnSnapshot(window)
	if !snapshot.available {
		return nil, snapshot.warning
	}
	return snapshot.files, ""
}

// ChurnWarning returns the deterministic warning for unavailable git history
// within window, or an empty string when churn is available. A zero window
// selects the index's default churn window.
func (idx *Index) ChurnWarning(window time.Duration) string {
	if idx == nil || idx.RootDir == "" {
		return churnNotGitWarning
	}
	return idx.churnSnapshot(window).warning
}

func (idx *Index) churnSnapshot(window time.Duration) churnSnapshot {
	if idx == nil || idx.RootDir == "" {
		return churnSnapshot{warning: churnNotGitWarning}
	}
	return loadChurnSnapshot(idx.RootDir, idx.effectiveChurnWindow(window))
}

func canonicalChurnRoot(root string) string {
	abs, err := filepath.Abs(root)
	if err != nil {
		abs = root
	}
	if resolved, err := filepath.EvalSymlinks(abs); err == nil {
		abs = resolved
	}
	return filepath.Clean(abs)
}

func gitChurnOutput(ctx context.Context, dir string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", dir}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0")
	return cmd.Output()
}

func loadChurnSnapshot(root string, window time.Duration) churnSnapshot {
	window = NormalizeChurnWindow(window)
	rootKey := canonicalChurnRoot(root)
	key := churnCacheKey{root: rootKey, window: window}

	ctx, cancel := context.WithTimeout(context.Background(), churnTimeout)
	defer cancel()

	meta, err := gitChurnOutput(ctx, rootKey, "rev-parse", "--show-toplevel", "--is-shallow-repository")
	if err != nil {
		if errors.Is(err, exec.ErrNotFound) {
			return churnSnapshot{window: window, warning: churnUnavailableWarning}
		}
		return churnSnapshot{window: window, warning: churnNotGitWarning}
	}
	lines := strings.Split(strings.TrimSpace(string(meta)), "\n")
	if len(lines) < 2 {
		return churnSnapshot{window: window, warning: churnNotGitWarning}
	}
	top := strings.TrimSpace(lines[0])
	if resolved, err := filepath.EvalSymlinks(top); err == nil {
		top = resolved
	}
	relRoot, err := filepath.Rel(top, rootKey)
	if err != nil || relRoot == ".." || strings.HasPrefix(relRoot, ".."+string(filepath.Separator)) {
		return churnSnapshot{window: window, warning: churnNotGitWarning}
	}
	prefix := ""
	if relRoot != "." {
		prefix = filepath.ToSlash(relRoot) + "/"
	}
	if strings.TrimSpace(lines[1]) == "true" {
		return churnSnapshot{window: window, warning: churnShallowWarning}
	}

	headMeta, err := gitChurnOutput(ctx, top, "rev-parse", "--verify", "HEAD")
	if err != nil {
		return churnSnapshot{window: window, warning: churnNoHistoryWarning}
	}
	head := strings.TrimSpace(string(headMeta))
	if head == "" {
		return churnSnapshot{window: window, warning: churnNoHistoryWarning}
	}

	headMeta, err = gitChurnOutput(ctx, top, "-c", "core.quotePath=false", "log", "--no-show-signature", "-1", "--format=%ct", head)
	if err != nil {
		return churnSnapshot{window: window, head: head, warning: churnNoHistoryWarning}
	}
	headSeconds, err := strconv.ParseInt(strings.TrimSpace(string(headMeta)), 10, 64)
	if err != nil {
		return churnSnapshot{window: window, head: head, warning: churnNoHistoryWarning}
	}

	churnCacheMu.Lock()
	if entry, ok := churnCacheEntries[key]; ok && entry.head == head {
		snapshot := entry.snapshot
		churnCacheMu.Unlock()
		return snapshot
	}
	churnCacheMu.Unlock()

	cutoff := headSeconds - int64(window/time.Second)
	if cutoff < 0 {
		cutoff = 0
	}
	raw, err := gitChurnOutput(ctx, top, "-c", "core.quotePath=false", "log", "--no-show-signature",
		"--no-merges", "--since=@"+strconv.FormatInt(cutoff, 10),
		"--format=%x1e%H%x00%aN%x00%aE%x00%ct", "--name-only", head)
	if err != nil {
		return churnSnapshot{window: window, head: head, warning: churnUnavailableWarning}
	}

	files := parseChurnLog(raw, prefix, cutoff)
	snapshot := churnSnapshot{available: true, head: head, window: window, files: files}

	churnCacheMu.Lock()
	if len(churnCacheEntries) >= maxChurnCacheEntries {
		churnCacheEntries = map[churnCacheKey]churnCacheEntry{}
	}
	churnCacheEntries[key] = churnCacheEntry{head: head, snapshot: snapshot}
	churnCacheMu.Unlock()
	return snapshot
}

type churnFileAccumulator struct {
	commits int
	authors map[string]struct{}
}

func parseChurnLog(raw []byte, prefix string, cutoff int64) map[string]FileChurn {
	accumulators := map[string]*churnFileAccumulator{}
	for _, record := range strings.Split(string(raw), "\x1e") {
		if record == "" {
			continue
		}
		lines := strings.Split(record, "\n")
		if len(lines) == 0 {
			continue
		}
		header := strings.TrimSuffix(lines[0], "\r")
		fields := strings.Split(header, "\x00")
		if len(fields) < 4 {
			continue
		}
		commitSeconds, err := strconv.ParseInt(strings.TrimSpace(fields[3]), 10, 64)
		if err != nil || commitSeconds < cutoff {
			continue
		}
		author := strings.ToLower(strings.TrimSpace(fields[2]))
		if author == "" {
			author = strings.ToLower(strings.TrimSpace(fields[1]))
		}
		if author == "" {
			author = "unknown"
		}
		seenPaths := map[string]bool{}
		for _, line := range lines[1:] {
			path := strings.TrimSuffix(line, "\r")
			if path == "" || seenPaths[path] {
				continue
			}
			seenPaths[path] = true
			if prefix != "" {
				if !strings.HasPrefix(path, prefix) {
					continue
				}
				path = strings.TrimPrefix(path, prefix)
			}
			if path == "" {
				continue
			}
			acc := accumulators[path]
			if acc == nil {
				acc = &churnFileAccumulator{authors: map[string]struct{}{}}
				accumulators[path] = acc
			}
			acc.commits++
			acc.authors[author] = struct{}{}
		}
	}
	files := make(map[string]FileChurn, len(accumulators))
	for path, acc := range accumulators {
		authors := len(acc.authors)
		files[path] = FileChurn{Commits: acc.commits, Authors: authors, Churn: acc.commits + authors}
	}
	return files
}
