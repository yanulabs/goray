package diff

import (
	"context"
	"errors"
	"strings"

	"github.com/yanulabs/goray/internal/index"
)

// BuildChangeImpactContext indexes the live working tree and the base ref, then
// maps their git diff to changed symbols. It is the CLI entry point.
func BuildChangeImpactContext(ctx context.Context, opts Options, impactOpts ChangeImpactOptions) (ChangeImpactReport, error) {
	impactOpts = normalizeChangeImpactOptions(impactOpts)
	ws, err := prepareDiffWorkspace(ctx, opts, nil, false)
	if err != nil {
		return ChangeImpactReport{}, err
	}
	defer ws.cleanup()
	head, err := ws.buildWorkingTree(ctx)
	if err != nil {
		return ChangeImpactReport{}, err
	}
	base, err := ws.buildBase(ctx)
	if err != nil {
		return ChangeImpactReport{}, err
	}
	return finishChangeImpact(ctx, ws.opts, impactOpts, ws.repo, ws.baseCommit, ws.rel, ws.headRoot, base, head)
}

// BuildChangeImpactWithHeadContext compares an existing live snapshot against a
// base ref and indexes only the base worktree. MCP callers use this so the
// working tree is never rebuilt.
func BuildChangeImpactWithHeadContext(ctx context.Context, opts Options, impactOpts ChangeImpactOptions, head *index.Index) (ChangeImpactReport, error) {
	if head == nil {
		return ChangeImpactReport{}, errors.New("head index is required")
	}
	impactOpts = normalizeChangeImpactOptions(impactOpts)
	ws, err := prepareDiffWorkspace(ctx, opts, head, false)
	if err != nil {
		return ChangeImpactReport{}, err
	}
	defer ws.cleanup()
	base, err := ws.buildBase(ctx)
	if err != nil {
		return ChangeImpactReport{}, err
	}
	return finishChangeImpact(ctx, ws.opts, impactOpts, ws.repo, ws.baseCommit, ws.rel, ws.headRoot, base, head)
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
