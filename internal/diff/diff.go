package diff

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/yanulabs/goray/internal/index"
	"github.com/yanulabs/goray/internal/layering"
)

// DefaultBaseRef is the revision compared when no base is provided.
const DefaultBaseRef = "HEAD"

// WorkingTreeRef is the Report.HeadRef label used when the head side is the
// live working tree rather than a committed revision.
const WorkingTreeRef = "working tree"

// Options controls an architecture diff. Path defaults to the current
// directory and BaseRef defaults to HEAD. HeadRef selects a second committed
// revision; when empty the head side is the live working tree. FailOn accepts
// canonical gate names (see GateNames); callers that accept user input should
// run NormalizeGates first.
type Options struct {
	BaseRef   string
	HeadRef   string
	Path      string
	Tags      []string
	Workspace bool
	// GOOS and GOARCH select the target platform for both indexed sides;
	// empty means the host platform.
	GOOS   string
	GOARCH string
	FailOn []string
	// FailOnSet records that the caller explicitly supplied FailOn (even an
	// empty list), overriding diff.fail_on from .goray.yml. A non-empty FailOn
	// also overrides for programmatic callers.
	FailOnSet bool
	// HotspotComplexity overrides diff.hotspot_complexity when > 0. Zero uses
	// the config value, or the default (10) when unset.
	HotspotComplexity int
	// Ignore overrides the config ignore globs when IgnoreSet is true or the
	// list is non-empty.
	Ignore    []string
	IgnoreSet bool
	// BaselinePath overrides the config baseline path when BaselinePathSet is
	// true; an empty override disables the baseline.
	BaselinePath    string
	BaselinePathSet bool
	// WriteBaseline snapshots the current findings to the effective baseline
	// path and exits without evaluating gates. It requires a working-tree diff.
	WriteBaseline bool
	// ConfigPath optionally selects the .goray.yml config file.
	// Relative paths resolve against the indexed root; when empty the default
	// config is searched from the root upward to the repository root.
	ConfigPath string
	// Partial builds indexes from packages that load when others fail. It is
	// opt-in because diff gates operate on whatever snapshot they receive and
	// strict failure is the safer CI default.
	Partial bool
}

// UsageError marks invalid user input (not a git repository, unknown base ref,
// or a path outside the repository). The CLI maps it to exit code 2.
type UsageError struct {
	Message string
}

func (e *UsageError) Error() string { return e.Message }

func normalizeOptions(opts Options) Options {
	if strings.TrimSpace(opts.BaseRef) == "" {
		opts.BaseRef = DefaultBaseRef
	}
	opts.HeadRef = strings.TrimSpace(opts.HeadRef)
	if strings.TrimSpace(opts.Path) == "" {
		opts.Path = "."
	}
	opts.Tags = index.NormalizeTags(opts.Tags)
	return opts
}

// deadCodeModeFor selects reachability dead-code semantics when the
// dead_code_unreachable gate was requested; the Dead section of the report
// then uses unreachable mode.
func deadCodeModeFor(gates []string) string {
	for _, gate := range gates {
		if gate == GateDeadCodeUnreachable {
			return index.DeadCodeUnreachable
		}
	}
	return ""
}

func buildOptions(opts Options) index.BuildOptions {
	// Release artifacts after each build: a diff only needs the derived index,
	// and retaining both type graphs at once doubles peak memory.
	return index.BuildOptions{
		Tags:             opts.Tags,
		Workspace:        opts.Workspace,
		ReleaseArtifacts: true,
		Partial:          opts.Partial,
		GOOS:             opts.GOOS,
		GOARCH:           opts.GOARCH,
	}
}

// BuildContext indexes the working tree and a detached temporary worktree of
// the base ref, then compares them. When HeadRef is set it indexes detached
// temporary worktrees for both refs and leaves the working tree untouched.
// This is the CLI behavior.
func BuildContext(ctx context.Context, opts Options) (Report, error) {
	opts = normalizeOptions(opts)
	repo, baseCommit, headCommit, err := resolveRepoRefs(ctx, opts)
	if err != nil {
		return Report{}, err
	}
	headRoot, err := index.ResolveProjectRoot(opts.Path, opts.Workspace)
	if err != nil {
		return Report{}, err
	}
	rel, err := repoRelative(repo, headRoot)
	if err != nil {
		return Report{}, err
	}
	if opts.WriteBaseline && headCommit != "" {
		return Report{}, &UsageError{Message: "--write-baseline requires a working-tree diff; omit --head and base..head"}
	}
	buildOpts := buildOptions(opts)
	baseRoot, cleanupBase, err := addRefWorktree(ctx, opts, repo, baseCommit, rel, "base")
	if err != nil {
		return Report{}, err
	}
	defer cleanupBase()

	if headCommit == "" {
		rules, rulesPath, rulesConfigured, err := loadConfig(headRoot, opts.ConfigPath)
		if err != nil {
			return Report{}, err
		}
		settings, err := resolveDiffSettings(opts, rules, rulesPath, rulesConfigured, headRoot)
		if err != nil {
			return Report{}, err
		}
		head, err := index.BuildWithOptionsContext(ctx, headRoot, buildOpts)
		if err != nil {
			return Report{}, fmt.Errorf("index working tree: %w", err)
		}
		base, err := index.BuildWithOptionsContext(ctx, baseRoot, buildOpts)
		if err != nil {
			return Report{}, fmt.Errorf("index base ref: %w", err)
		}
		return finishWorkingTreeReport(ctx, opts, settings, repo, baseCommit, rules, rulesPath, rulesConfigured, base, head)
	}

	headWorktreeRoot, cleanupHead, err := addRefWorktree(ctx, opts, repo, headCommit, rel, "head")
	if err != nil {
		return Report{}, err
	}
	defer cleanupHead()

	rules, rulesPath, rulesConfigured, err := loadConfig(headWorktreeRoot, opts.ConfigPath)
	if err != nil {
		return Report{}, err
	}
	settings, err := resolveDiffSettings(opts, rules, rulesPath, rulesConfigured, headWorktreeRoot)
	if err != nil {
		return Report{}, err
	}
	base, err := index.BuildWithOptionsContext(ctx, baseRoot, buildOpts)
	if err != nil {
		return Report{}, fmt.Errorf("index base ref: %w", err)
	}
	head, err := index.BuildWithOptionsContext(ctx, headWorktreeRoot, buildOpts)
	if err != nil {
		return Report{}, fmt.Errorf("index head ref: %w", err)
	}
	return finishRefReport(opts, settings, baseCommit, headCommit, rules, rulesPath, rulesConfigured, base, head)
}

// BuildWithHeadContext compares an existing live index snapshot (the working
// tree) against a base ref. Only the base ref is indexed, so MCP callers never
// rebuild the working tree they already have in memory. When HeadRef is set
// the live snapshot cannot represent the head side, so both refs are indexed in
// temporary worktrees; the snapshot only identifies the project root.
func BuildWithHeadContext(ctx context.Context, opts Options, head *index.Index) (Report, error) {
	if head == nil {
		return Report{}, errors.New("head index is required")
	}
	if strings.TrimSpace(opts.HeadRef) != "" {
		if head.RootDir != "" {
			opts.Path = head.RootDir
		}
		return BuildContext(ctx, opts)
	}
	opts = normalizeOptions(opts)
	repo, baseCommit, err := resolveRepoRef(ctx, opts)
	if err != nil {
		return Report{}, err
	}
	headRoot := head.RootDir
	if headRoot == "" {
		headRoot = opts.Path
	}
	if headRoot == "" {
		return Report{}, errors.New("head index has no root directory")
	}
	rel, err := repoRelative(repo, headRoot)
	if err != nil {
		return Report{}, err
	}
	rules, rulesPath, rulesConfigured, err := loadConfig(headRoot, opts.ConfigPath)
	if err != nil {
		return Report{}, err
	}
	settings, err := resolveDiffSettings(opts, rules, rulesPath, rulesConfigured, headRoot)
	if err != nil {
		return Report{}, err
	}
	baseRoot, cleanup, err := addRefWorktree(ctx, opts, repo, baseCommit, rel, "base")
	if err != nil {
		return Report{}, err
	}
	defer cleanup()

	base, err := index.BuildWithOptionsContext(ctx, baseRoot, buildOptions(opts))
	if err != nil {
		return Report{}, fmt.Errorf("index base ref: %w", err)
	}
	return finishWorkingTreeReport(ctx, opts, settings, repo, baseCommit, rules, rulesPath, rulesConfigured, base, head)
}

// resolveRepoRefs resolves the git repository plus the base commit and, when
// HeadRef is set, the head commit before any project root resolution, so a
// non-git directory reports a usage error rather than a module-loading failure.
func resolveRepoRefs(ctx context.Context, opts Options) (repo, baseCommit, headCommit string, err error) {
	repo, baseCommit, err = resolveRepoRef(ctx, opts)
	if err != nil {
		return "", "", "", err
	}
	if strings.TrimSpace(opts.HeadRef) == "" {
		return repo, baseCommit, "", nil
	}
	headCommit, err = gitOutput(ctx, repo, "rev-parse", "--verify", opts.HeadRef+"^{commit}")
	if err != nil {
		return "", "", "", &UsageError{Message: fmt.Sprintf("cannot resolve head ref %q: %v", opts.HeadRef, err)}
	}
	return repo, baseCommit, strings.TrimSpace(headCommit), nil
}

// resolveRepoRef resolves the git repository and base commit before any project
// root resolution, so a non-git directory reports a usage error rather than a
// module-loading failure.
func resolveRepoRef(ctx context.Context, opts Options) (repo, baseCommit string, err error) {
	repo, err = gitOutput(ctx, opts.Path, "rev-parse", "--show-toplevel")
	if err != nil {
		return "", "", &UsageError{Message: fmt.Sprintf("not inside a git repository: %v", err)}
	}
	repo = strings.TrimSpace(repo)
	if resolved, resolveErr := filepath.EvalSymlinks(repo); resolveErr == nil {
		repo = resolved
	}
	baseCommit, err = gitOutput(ctx, repo, "rev-parse", "--verify", opts.BaseRef+"^{commit}")
	if err != nil {
		return "", "", &UsageError{Message: fmt.Sprintf("cannot resolve base ref %q: %v", opts.BaseRef, err)}
	}
	return repo, strings.TrimSpace(baseCommit), nil
}

// repoRelative computes the indexed subtree relative to the repository root.
// Both sides are symlink-canonicalized so subdirectory and symlinked checkouts
// produce the same relative path.
func repoRelative(repo, headRoot string) (string, error) {
	if resolved, err := filepath.EvalSymlinks(headRoot); err == nil {
		headRoot = resolved
	}
	rel, err := filepath.Rel(repo, headRoot)
	if err != nil || strings.HasPrefix(rel, "..") {
		return "", &UsageError{Message: fmt.Sprintf("indexed path %s is outside git repository %s", headRoot, repo)}
	}
	return rel, nil
}

// addRefWorktree creates a detached worktree for commit and returns the
// corresponding indexed root plus a cleanup function. Cleanup runs in both
// success and failure paths.
func addRefWorktree(ctx context.Context, opts Options, repo, commit, rel, label string) (root string, cleanup func(), err error) {
	tmpDir, err := os.MkdirTemp("", "goray-diff-*")
	if err != nil {
		return "", nil, err
	}
	cleanup = func() {
		cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cleanupCancel()
		_, _ = gitOutput(cleanupCtx, repo, "worktree", "remove", "--force", tmpDir)
		_ = os.RemoveAll(tmpDir)
	}
	if _, err := gitOutput(ctx, repo, "worktree", "add", "--detach", tmpDir, commit); err != nil {
		cleanup()
		return "", nil, fmt.Errorf("create %s worktree: %w", label, err)
	}
	root = filepath.Join(tmpDir, rel)
	if opts.Workspace {
		if workspace, ok := index.FindGoWork(root); ok {
			root = workspace
		}
	}
	return root, cleanup, nil
}

func finishWorkingTreeReport(ctx context.Context, opts Options, settings diffSettings, repo, baseCommit string, rules layering.Config, rulesPath string, rulesConfigured bool, base, head *index.Index) (Report, error) {
	report, err := CompareWithOptions(base, head, rules, rulesPath, rulesConfigured, CompareOptions{
		DeadCodeMode:      deadCodeModeFor(settings.failOn),
		HotspotComplexity: settings.hotspotComplexity,
	})
	if err != nil {
		return Report{}, layeringUsageError(err)
	}
	report.BaseRef = opts.BaseRef
	report.BaseCommit = baseCommit
	report.HeadRef = WorkingTreeRef
	report.Head = baseCommit
	if headCommit, err := gitOutput(ctx, repo, "rev-parse", "--verify", "HEAD^{commit}"); err == nil {
		report.Head = strings.TrimSpace(headCommit)
	}
	report.Partial, report.ExcludedPackages = partialIndexState(base, head)
	if err := finalizeReport(&report, settings, base, head); err != nil {
		return Report{}, err
	}
	return report, nil
}

func finishRefReport(opts Options, settings diffSettings, baseCommit, headCommit string, rules layering.Config, rulesPath string, rulesConfigured bool, base, head *index.Index) (Report, error) {
	if settings.writeBaseline {
		return Report{}, &UsageError{Message: "--write-baseline requires a working-tree diff; omit --head and base..head"}
	}
	report, err := CompareWithOptions(base, head, rules, rulesPath, rulesConfigured, CompareOptions{
		DeadCodeMode:      deadCodeModeFor(settings.failOn),
		HotspotComplexity: settings.hotspotComplexity,
	})
	if err != nil {
		return Report{}, layeringUsageError(err)
	}
	report.BaseRef = opts.BaseRef
	report.BaseCommit = baseCommit
	report.HeadRef = strings.TrimSpace(opts.HeadRef)
	report.Head = headCommit
	report.Partial, report.ExcludedPackages = partialIndexState(base, head)
	if err := finalizeReport(&report, settings, base, head); err != nil {
		return Report{}, err
	}
	return report, nil
}

func finalizeReport(report *Report, settings diffSettings, base, head *index.Index) error {
	if settings.ignore != nil && settings.ignore.Len() > 0 {
		report.IgnoredFindings = filterReportIgnored(report, settings.ignore, base, head)
	}
	if settings.writeBaseline {
		if settings.baselinePath == "" {
			return &UsageError{Message: "--write-baseline requires a baseline path (set baseline in .goray.yml or pass --baseline)"}
		}
		if err := writeBaseline(settings.baselinePath, collectBaselineFindings(*report)); err != nil {
			return err
		}
		report.BaselinePath = settings.baselineDisplay
		report.Failed = nil
		return nil
	}
	if settings.baselinePath != "" {
		doc, err := loadBaseline(settings.baselinePath, settings.baselineRequired)
		if err != nil {
			return err
		}
		if doc != nil {
			report.BaselinePath = settings.baselineDisplay
			report.BaselinedFindings = filterReportBaselined(report, doc)
		}
	}
	report.Failed = FailedGates(*report, settings.failOn)
	return nil
}

func loadConfig(root, explicit string) (layering.Config, string, bool, error) {
	cfg, path, configured, err := layering.Load(root, explicit)
	if err != nil {
		return layering.Config{}, "", false, layeringUsageError(err)
	}
	return cfg, path, configured, nil
}

func layeringUsageError(err error) error {
	var configErr *layering.ConfigError
	if errors.As(err, &configErr) {
		return &UsageError{Message: fmt.Sprintf("invalid config: %v", err)}
	}
	return err
}

// partialIndexState merges partial-index markers from both compared snapshots.
// Either side may have excluded packages; the union keeps the warning stable
// regardless of which side is rendered.
func partialIndexState(indexes ...*index.Index) (bool, []string) {
	partial := false
	seen := map[string]bool{}
	var excluded []string
	for _, idx := range indexes {
		if idx == nil {
			continue
		}
		if idx.Partial || len(idx.ExcludedPackages) > 0 {
			partial = true
		}
		for _, pkg := range idx.ExcludedPackages {
			if pkg == "" || seen[pkg] {
				continue
			}
			seen[pkg] = true
			excluded = append(excluded, pkg)
		}
	}
	sort.Strings(excluded)
	return partial, excluded
}

func gitOutput(ctx context.Context, dir string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", dir}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0")
	out, err := cmd.CombinedOutput()
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return "", fmt.Errorf("git %s: %w", strings.Join(args, " "), ctxErr)
		}
		return "", fmt.Errorf("git %s: %s", strings.Join(args, " "), strings.TrimSpace(string(out)))
	}
	return string(out), nil
}
