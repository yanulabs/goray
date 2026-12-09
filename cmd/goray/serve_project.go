package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"sync"

	"github.com/yanulabs/goray/internal/cache"
	"github.com/yanulabs/goray/internal/index"
	"github.com/yanulabs/goray/internal/tools"
	"github.com/yanulabs/goray/internal/watch"
)

// serveProjects owns the active project session and can swap it at runtime.
// Sessions are reference-counted so the report UI can finish an in-flight
// request before the previous summary cache is closed.
type serveProjects struct {
	ctx            context.Context
	logger         *slog.Logger
	tags           []string
	dbPath         string
	noWatch        bool
	retainPackages bool

	fixedDB      bool
	sharedMemory bool

	mu     sync.RWMutex
	active *projectSession
	wg     sync.WaitGroup
}

type projectSession struct {
	root      string
	workspace bool
	store     *index.Store
	summaries *cache.Cache
	watcher   *watch.Watcher
	cancel    context.CancelFunc
	wg        *sync.WaitGroup
	logger    *slog.Logger

	mu      sync.Mutex
	refs    int
	retired bool
	closing bool

	closeOnce sync.Once
}

func newServeProjects(ctx context.Context, opts serveOptions, tags []string, logger *slog.Logger) (*serveProjects, error) {
	projects := &serveProjects{
		ctx: ctx, logger: logger, tags: tags, dbPath: opts.dbPath,
		noWatch: opts.noWatch, retainPackages: opts.retainPackages,
	}
	projects.fixedDB, projects.sharedMemory = databasePin(opts)
	root, err := index.ResolveProjectRoot(opts.path, opts.workspace)
	if err != nil {
		return nil, err
	}
	session, err := projects.openSession(ctx, root, opts.workspace)
	if err != nil {
		return nil, err
	}
	projects.active = session
	return projects, nil
}

// databasePin reports whether --db or GORAY_DB selects one shared database.
// A shared in-memory database is safe to reuse because each OpenSplit call
// creates a fresh SQLite database.
func databasePin(opts serveOptions) (pinned, memory bool) {
	path := opts.dbPath
	if path == "" {
		path = os.Getenv("GORAY_DB")
	}
	if path == "" {
		return false, false
	}
	return true, path == ":memory:"
}

func (p *serveProjects) openSession(ctx context.Context, root string, workspace bool) (*projectSession, error) {
	dbPath, summaryDBPath, err := cache.ResolvePathsWithOptions(root, p.dbPath, cache.PathOptions{
		Tags: p.tags, Workspace: workspace,
	})
	if err != nil {
		return nil, err
	}
	summaries, err := cache.OpenSplit(dbPath, summaryDBPath)
	if err != nil {
		return nil, fmt.Errorf("open summary cache: %w", err)
	}

	sessionCtx, cancel := context.WithCancel(ctx)
	store := index.NewStoreWithOptions(root, p.logger, index.BuildOptions{
		Tags:             p.tags,
		Workspace:        workspace,
		ReleaseArtifacts: !p.retainPackages,
	})
	store.SetBuildHook(func(idx *index.Index) error {
		return summaries.Sync(sessionCtx, idx)
	})
	session := &projectSession{
		root: root, workspace: workspace, store: store, summaries: summaries,
		cancel: cancel, wg: &p.wg, logger: p.logger,
	}
	store.StartContext(sessionCtx)

	if !p.noWatch {
		watchRoots := []string{root}
		if modules, err := index.WorkspaceModuleDirs(root); err == nil {
			watchRoots = append(watchRoots, modules...)
		} else if workspace {
			p.logger.Warn("resolve workspace modules for watching", "err", err)
		}
		watcher, err := watch.NewWithRoots(watchRoots, p.logger, func(paths []string) {
			store.MarkDirty(paths...)
		})
		if err != nil {
			p.logger.Warn("file watcher unavailable", "err", err)
		} else {
			session.watcher = watcher
			store.StartAutoRebuild(sessionCtx)
		}
	}

	p.wg.Add(1)
	return session, nil
}

// SwitchProject implements the tools.Switcher interface.
func (p *serveProjects) SwitchProject(_ context.Context, path string, workspace bool) (tools.Project, error) {
	if p.fixedDB && !p.sharedMemory {
		return tools.Project{}, errors.New("project switching is unavailable while --db or GORAY_DB pins a single database file; use per-root databases or :memory: mode")
	}
	root, err := index.ResolveProjectRoot(path, workspace)
	if err != nil {
		return tools.Project{}, err
	}

	p.mu.RLock()
	current := p.active
	p.mu.RUnlock()
	if current != nil && current.root == root && current.workspace == workspace {
		return current.project(), nil
	}

	next, err := p.openSession(p.ctx, root, workspace)
	if err != nil {
		return tools.Project{}, err
	}

	p.mu.Lock()
	previous := p.active
	p.active = next
	p.mu.Unlock()
	if previous != nil {
		previous.retire()
	}
	return next.project(), nil
}

// ReportProject returns the active stores plus a release function the report
// server must call when the request is done.
func (p *serveProjects) ReportProject() (*index.Store, *cache.Cache, func()) {
	p.mu.RLock()
	session := p.active
	if session != nil {
		session.acquire()
	}
	p.mu.RUnlock()
	if session == nil {
		return nil, nil, func() {}
	}
	return session.store, session.summaries, session.release
}

// Current exposes the active session for startup logging. It must not be used
// for long-lived handles while a switch can occur.
func (p *serveProjects) Current() *projectSession {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.active
}

// Close stops the active project and waits for every retired session cleanup.
func (p *serveProjects) Close() {
	p.mu.Lock()
	active := p.active
	p.active = nil
	p.mu.Unlock()
	if active != nil {
		active.retire()
	}
	p.wg.Wait()
}

func (s *projectSession) project() tools.Project {
	return tools.Project{Indexer: s.store, Summaries: s.summaries}
}

func (s *projectSession) acquire() {
	s.mu.Lock()
	s.refs++
	s.mu.Unlock()
}

func (s *projectSession) release() {
	s.mu.Lock()
	s.refs--
	closeNow := s.retired && s.refs == 0 && !s.closing
	if closeNow {
		s.closing = true
	}
	s.mu.Unlock()
	if closeNow {
		go s.close()
	}
}

func (s *projectSession) retire() {
	s.mu.Lock()
	s.retired = true
	closeNow := s.refs == 0 && !s.closing
	if closeNow {
		s.closing = true
	}
	s.mu.Unlock()
	if closeNow {
		go s.close()
	}
}

func (s *projectSession) close() {
	s.closeOnce.Do(func() {
		s.cancel()
		if s.watcher != nil {
			if err := s.watcher.Close(); err != nil {
				s.logger.Warn("close file watcher", "err", err)
			}
		}
		s.store.WaitForBuild()
		s.store.WaitForAuto()
		if err := s.summaries.Close(); err != nil {
			s.logger.Error("close summary cache", "err", err)
		}
		s.wg.Done()
	})
}
