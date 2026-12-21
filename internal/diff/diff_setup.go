package diff

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/yanulabs/goray/internal/index"
)

// diffWorkspace holds the resolved git refs, indexed roots, and detached
// worktrees shared by the diff and change-impact entry points. Callers must
// call cleanup when finished.
type diffWorkspace struct {
	opts          Options
	buildOpts     index.BuildOptions
	headBuildOpts index.BuildOptions
	repo          string
	baseCommit    string
	headCommit    string
	rel           string
	headRoot      string
	baseRoot      string
	cleanup       func()
}

// prepareDiffWorkspace normalizes options, resolves the git repository and
// base ref (plus the head ref when honorHeadRef is set), resolves the head
// root, and creates the detached base/head worktrees needed for indexing. A
// non-nil head identifies an existing live snapshot root instead of resolving
// opts.Path.
func prepareDiffWorkspace(ctx context.Context, opts Options, head *index.Index, honorHeadRef bool) (*diffWorkspace, error) {
	opts = normalizeOptions(opts)
	ws := &diffWorkspace{
		opts:          opts,
		buildOpts:     buildOptions(opts),
		headBuildOpts: headBuildOptions(opts),
		cleanup:       func() {},
	}
	var err error
	if honorHeadRef && strings.TrimSpace(opts.HeadRef) != "" {
		ws.repo, ws.baseCommit, ws.headCommit, err = resolveRepoRefs(ctx, opts)
		if err != nil {
			return nil, err
		}
		ws.headRoot, err = index.ResolveProjectRoot(opts.Path, opts.Workspace)
		if err != nil {
			return nil, err
		}
	} else {
		ws.repo, ws.baseCommit, err = resolveRepoRef(ctx, opts)
		if err != nil {
			return nil, err
		}
		if head != nil {
			ws.headRoot = head.RootDir
			if ws.headRoot == "" {
				ws.headRoot = opts.Path
			}
			if ws.headRoot == "" {
				return nil, errors.New("head index has no root directory")
			}
		} else {
			ws.headRoot, err = index.ResolveProjectRoot(opts.Path, opts.Workspace)
			if err != nil {
				return nil, err
			}
		}
	}
	ws.rel, err = repoRelative(ws.repo, ws.headRoot)
	if err != nil {
		return nil, err
	}
	baseRoot, cleanupBase, err := addRefWorktree(ctx, opts, ws.repo, ws.baseCommit, ws.rel, "base")
	if err != nil {
		return nil, err
	}
	ws.baseRoot = baseRoot
	ws.cleanup = cleanupBase
	if ws.headCommit != "" {
		headRoot, cleanupHead, err := addRefWorktree(ctx, opts, ws.repo, ws.headCommit, ws.rel, "head")
		if err != nil {
			ws.cleanup()
			return nil, err
		}
		baseCleanup := ws.cleanup
		ws.cleanup = func() {
			cleanupHead()
			baseCleanup()
		}
		ws.headRoot = headRoot
	}
	return ws, nil
}

func (w *diffWorkspace) buildBase(ctx context.Context) (*index.Index, error) {
	base, err := index.BuildWithOptionsContext(ctx, w.baseRoot, w.buildOpts)
	if err != nil {
		return nil, fmt.Errorf("index base ref: %w", err)
	}
	return base, nil
}

func (w *diffWorkspace) buildWorkingTree(ctx context.Context) (*index.Index, error) {
	head, err := index.BuildWithOptionsContext(ctx, w.headRoot, w.headBuildOpts)
	if err != nil {
		return nil, fmt.Errorf("index working tree: %w", err)
	}
	return head, nil
}

func (w *diffWorkspace) buildHeadRef(ctx context.Context) (*index.Index, error) {
	head, err := index.BuildWithOptionsContext(ctx, w.headRoot, w.headBuildOpts)
	if err != nil {
		return nil, fmt.Errorf("index head ref: %w", err)
	}
	return head, nil
}
