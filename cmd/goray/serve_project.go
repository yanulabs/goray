package main

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/yanulabs/goray/internal/cache"
	"github.com/yanulabs/goray/internal/index"
	"github.com/yanulabs/goray/internal/tools"
	"github.com/yanulabs/goray/internal/watch"
)

const (
	defaultMaxProjectSessions        = 8
	defaultProjectSessionIdleTimeout = 5 * time.Minute
	defaultProjectSessionSweep       = 30 * time.Second

	// maxRecentProjects bounds the in-memory project selector history. The list
	// is never persisted and only contains roots the server was explicitly asked
	// to open.
	maxRecentProjects = 8
)

var errProjectsClosed = errors.New("project manager is closed")

// serveProjects owns the active project session and a bounded cache of
// per-root sessions. Sessions are reference-counted so a per-call override or
// the report UI can finish an in-flight request before the session's watcher
// and summary cache are closed. It also keeps a bounded, in-memory history for
// the report project selector; only roots the server was explicitly asked to
// open are recorded.
type serveProjects struct {
	ctx            context.Context
	logger         *slog.Logger
	tags           []string
	goos           string
	goarch         string
	dbPath         string
	noWatch        bool
	retainPackages bool
	partial        bool
	coverProfiles  []string
	retention      cache.Retention
	allowedRoots   []string

	mu       sync.RWMutex
	active   *projectSession
	sessions map[sessionKey]*projectSession
	closed   bool

	recent []reportRecentProject

	maxSessions   int
	idleTimeout   time.Duration
	sweepInterval time.Duration

	stop      chan struct{}
	loopWG    sync.WaitGroup
	closeOnce sync.Once
	wg        sync.WaitGroup
}

// sessionKey identifies one index/cache identity. Canonical roots keep
// subdirectory and symlink spellings of the same checkout on one session;
// workspace mode and build tags keep cache identities from colliding.
type sessionKey struct {
	root      string
	workspace bool
	tags      string
}

type projectSession struct {
	key        sessionKey
	root       string
	workspace  bool
	store      *index.Store
	summaries  *cache.Cache
	watcher    *watch.Watcher
	watchError string
	cancel     context.CancelFunc
	wg         *sync.WaitGroup
	logger     *slog.Logger
	done       chan struct{}
	lastUsed   atomic.Int64

	mu      sync.Mutex
	refs    int
	retired bool
	closing bool

	closeOnce sync.Once
}

func newServeProjects(ctx context.Context, opts serveOptions, tags []string, logger *slog.Logger) (*serveProjects, error) {
	allowedRoots, err := canonicalAllowedRoots(opts.allowedRoots)
	if err != nil {
		return nil, err
	}
	projects := &serveProjects{
		ctx: ctx, logger: logger, tags: tags, goos: opts.goos, goarch: opts.goarch, dbPath: opts.dbPath,
		noWatch: opts.noWatch, retainPackages: opts.retainPackages,
		partial:       opts.partial,
		coverProfiles: coverProfileList(opts.coverProfile),
		retention:     opts.retention,
		allowedRoots:  allowedRoots,
		sessions:      make(map[sessionKey]*projectSession),
		maxSessions:   defaultMaxProjectSessions,
		idleTimeout:   defaultProjectSessionIdleTimeout,
		sweepInterval: defaultProjectSessionSweep,
		stop:          make(chan struct{}),
	}
	root, err := index.ResolveProjectRoot(opts.path, opts.workspace)
	if err != nil {
		return nil, err
	}
	if err := checkAllowedRoot(root, projects.allowedRoots); err != nil {
		return nil, err
	}
	session, err := projects.openSession(ctx, root, opts.workspace)
	if err != nil {
		return nil, err
	}
	projects.sessions[session.key] = session
	projects.active = session
	projects.startSweeper()
	projects.rememberLocked(root, opts.workspace)
	return projects, nil
}

func (p *serveProjects) sessionKeyFor(root string, workspace bool) sessionKey {
	return sessionKey{
		root: root, workspace: workspace,
		tags: strings.Join(index.NormalizeTags(p.tags), "\x00"),
	}
}

func (p *serveProjects) openSession(ctx context.Context, root string, workspace bool) (*projectSession, error) {
	dbPath, summaryDBPath, err := cache.ResolvePathsWithOptions(root, p.dbPath, cache.PathOptions{
		Tags: p.tags, Workspace: workspace, GOOS: p.goos, GOARCH: p.goarch,
	})
	if err != nil {
		return nil, err
	}
	summaries, cacheErr := cache.OpenSplitForRoot(dbPath, summaryDBPath, root)
	if cacheErr != nil {
		// Analysis never depends on the summary cache. Keep the session alive
		// with summaries disabled and surface the failure through status.
		p.logger.Warn("summary cache unavailable; continuing without summaries",
			"root", root, "working_db", dbPath, "summary_db", summaryDBPath, "err", cacheErr)
	} else {
		for _, event := range summaries.Quarantined() {
			p.logger.Warn("recovered corrupt cache database: "+event.Warning(),
				"database", event.Database, "path", event.Path,
				"quarantined_path", event.QuarantinedPath, "reason", event.Reason)
		}
	}
	if summaries != nil {
		summaries.SetGCOptions(cache.GCOptions{
			TTL:      p.retention.TTL,
			Capacity: p.retention.Capacity,
			Logger:   p.logger,
		})
	}

	sessionCtx, cancel := context.WithCancel(ctx)
	store := index.NewStoreWithOptions(root, p.logger, index.BuildOptions{
		Tags:             p.tags,
		Workspace:        workspace,
		ReleaseArtifacts: !p.retainPackages,
		Partial:          p.partial,
		GOOS:             p.goos,
		GOARCH:           p.goarch,
		CoverProfiles:    append([]string(nil), p.coverProfiles...),
	})
	if summaries != nil {
		store.SetBuildHook(func(idx *index.Index) error {
			return summaries.Sync(sessionCtx, idx)
		})
	} else {
		store.SetCacheError(cacheErr)
	}
	session := &projectSession{
		key: p.sessionKeyFor(root, workspace), root: root, workspace: workspace,
		store: store, summaries: summaries, cancel: cancel, wg: &p.wg,
		logger: p.logger, done: make(chan struct{}),
	}
	session.touch()
	store.StartContext(sessionCtx)

	if !p.noWatch {
		watchRoots := []string{root}
		if modules, err := index.WorkspaceModuleDirs(root); err == nil {
			watchRoots = append(watchRoots, modules...)
		} else if workspace {
			p.logger.Warn("resolve workspace modules for watching", "err", err)
		}
		watcher, err := newProjectWatcher(watchRoots, p.logger, func(paths []string) {
			store.MarkDirty(paths...)
		})
		if err != nil {
			session.watchError = err.Error()
			p.logger.Warn("file watcher unavailable; serving the last index without automatic refreshes", "root", root, "err", err)
		} else {
			session.watcher = watcher
			store.StartAutoRebuild(sessionCtx)
		}
	} else {
		session.watchError = "watching disabled by --no-watch"
	}
	store.SetWatchStatusProvider(func() index.WatchStatus {
		status := session.watchStatus()
		return index.WatchStatus{
			Watching: status.Watching, Directories: status.Directories,
			Error: status.Error, Skipped: status.Skipped,
		}
	})

	p.wg.Add(1)
	return session, nil
}

// newProjectWatcher is a test seam for exercising watcher startup failures.
var newProjectWatcher = watch.NewWithRoots

func (s *projectSession) watchStatus() watch.Status {
	if s.watcher == nil {
		return watch.Status{Watching: false, Error: s.watchError}
	}
	status := s.watcher.Status()
	if status.Error == "" {
		status.Error = s.watchError
	}
	return status
}

// ResolveProject implements the tools.Resolver interface. It returns the
// handles for one call and never changes the default root observed by
// project_info or the report UI. An empty path targets the active root.
func (p *serveProjects) ResolveProject(_ context.Context, path string, workspace bool) (tools.Project, func(), error) {
	root, err := p.resolveCallRoot(path, workspace)
	if err != nil {
		return tools.Project{}, nil, err
	}

	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return tools.Project{}, nil, errProjectsClosed
	}
	session, err := p.sessionLocked(root, workspace)
	if err != nil {
		return tools.Project{}, nil, err
	}
	return session.project(), session.release, nil
}

func (p *serveProjects) resolveCallRoot(path string, workspace bool) (string, error) {
	if path == "" {
		p.mu.RLock()
		active := p.active
		p.mu.RUnlock()
		if active == nil {
			return "", errors.New("no active project")
		}
		path = active.root
	}
	root, err := index.ResolveProjectRoot(path, workspace)
	if err != nil {
		return "", err
	}
	if err := checkAllowedRoot(root, p.allowedRoots); err != nil {
		return "", err
	}
	return root, nil
}

// sessionLocked returns a referenced session for the requested identity. The
// caller must hold p.mu. Sessions use the server lifetime, not the triggering
// call context, because they remain cached after the call returns. Opening
// while holding the lock prevents two callers from creating competing sessions
// for the same canonical root.
func (p *serveProjects) sessionLocked(root string, workspace bool) (*projectSession, error) {
	key := p.sessionKeyFor(root, workspace)
	if session := p.sessions[key]; session != nil {
		session.acquire()
		return session, nil
	}
	session, err := p.openSession(p.ctx, root, workspace)
	if err != nil {
		return nil, err
	}
	p.sessions[key] = session
	session.acquire()
	p.evictOverflowLocked()
	return session, nil
}

// SwitchProject implements the tools.Switcher interface. It mutates the default
// root; existing per-call sessions stay cached for reuse until they become idle
// or are evicted. A pinned database keeps one working snapshot per canonical
// root, so switching never overwrites another root's rows; summary tables stay
// shared.
func (p *serveProjects) SwitchProject(_ context.Context, path string, workspace bool) (tools.Project, error) {
	root, err := index.ResolveProjectRoot(path, workspace)
	if err != nil {
		return tools.Project{}, err
	}
	if err := checkAllowedRoot(root, p.allowedRoots); err != nil {
		return tools.Project{}, err
	}
	key := p.sessionKeyFor(root, workspace)

	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return tools.Project{}, errProjectsClosed
	}
	if p.active != nil && p.active.key == key {
		p.rememberLocked(root, workspace)
		return p.active.project(), nil
	}
	next, err := p.sessionLocked(root, workspace)
	if err != nil {
		return tools.Project{}, err
	}
	p.active = next
	p.rememberLocked(root, workspace)
	p.evictOverflowLocked()
	next.release()
	return next.project(), nil
}

// ReportProjectState describes the active root for the browser project
// selector. It never waits for indexing, so the header can render the new root
// immediately after a switch even while the report snapshot is still building.
func (p *serveProjects) ReportProjectState() reportProjectState {
	p.mu.RLock()
	session := p.active
	recent := append([]reportRecentProject(nil), p.recent...)
	p.mu.RUnlock()
	if recent == nil {
		recent = []reportRecentProject{}
	}
	if session == nil {
		return reportProjectState{Recent: recent}
	}
	status := session.store.Status()
	state := reportProjectState{
		RootDir:          session.root,
		Workspace:        session.workspace,
		IndexState:       status.IndexState,
		Partial:          status.Partial,
		ExcludedPackages: status.ExcludedPackages,
		Indexing:         status.Indexing,
		Ready:            status.Ready,
		ModulePath:       status.ModulePath,
		LastError:        status.LastError,
		CacheError:       status.CacheError,
		Watching:         status.Watching,
		WatchDirectories: status.WatchDirectories,
		WatchError:       status.WatchError,
		WatchSkipped:     status.WatchSkipped,
		LastRebuildAt:    status.LastRebuildAt,
		Recent:           recent,
	}
	if session.summaries != nil {
		state.CacheQuarantined = session.summaries.Quarantined()
	}
	return state
}

// rememberLocked promotes a root to the front of the bounded recent list. The
// caller must hold p.mu (or be the sole owner during construction).
func (p *serveProjects) rememberLocked(root string, workspace bool) {
	if root == "" {
		return
	}
	next := make([]reportRecentProject, 0, len(p.recent)+1)
	next = append(next, reportRecentProject{RootDir: root, Workspace: workspace})
	for _, entry := range p.recent {
		if entry.RootDir == root && entry.Workspace == workspace {
			continue
		}
		next = append(next, entry)
		if len(next) == maxRecentProjects {
			break
		}
	}
	p.recent = next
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

// Close stops the active project and waits for every cached or retired session
// cleanup. It is safe to call more than once.
func (p *serveProjects) Close() {
	p.closeOnce.Do(func() {
		close(p.stop)
		p.mu.Lock()
		p.closed = true
		sessions := make([]*projectSession, 0, len(p.sessions))
		for _, session := range p.sessions {
			sessions = append(sessions, session)
		}
		p.sessions = nil
		p.active = nil
		p.mu.Unlock()
		for _, session := range sessions {
			session.retire()
		}
		p.loopWG.Wait()
		p.wg.Wait()
	})
}

func (p *serveProjects) startSweeper() {
	if p.sweepInterval <= 0 || p.idleTimeout <= 0 {
		return
	}
	p.loopWG.Add(1)
	go func() {
		defer p.loopWG.Done()
		ticker := time.NewTicker(p.sweepInterval)
		defer ticker.Stop()
		for {
			select {
			case <-p.stop:
				return
			case now := <-ticker.C:
				p.sweepIdle(now)
			}
		}
	}()
}

// sweepIdle closes non-active sessions that have no in-flight references and
// have not been used within idleTimeout. The active default is never evicted.
func (p *serveProjects) sweepIdle(now time.Time) {
	var victims []*projectSession
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return
	}
	for key, session := range p.sessions {
		if session == p.active || session.refCount() != 0 {
			continue
		}
		if now.Sub(session.lastUsedTime()) < p.idleTimeout {
			continue
		}
		delete(p.sessions, key)
		victims = append(victims, session)
	}
	p.mu.Unlock()
	for _, session := range victims {
		session.retire()
	}
}

// evictOverflowLocked enforces the LRU bound by retiring the oldest idle
// non-active sessions. In-flight sessions are skipped so SQLite handles cannot
// disappear under a running call; the cache may briefly exceed the bound when
// every session is busy.
func (p *serveProjects) evictOverflowLocked() {
	if p.maxSessions <= 0 {
		return
	}
	for len(p.sessions) > p.maxSessions {
		var victim *projectSession
		for _, session := range p.sessions {
			if session == p.active || session.refCount() != 0 {
				continue
			}
			if victim == nil || session.lastUsedTime().Before(victim.lastUsedTime()) {
				victim = session
			}
		}
		if victim == nil {
			return
		}
		delete(p.sessions, victim.key)
		victim.retire()
	}
}

func (s *projectSession) project() tools.Project {
	project := tools.Project{Indexer: s.store}
	if s.summaries != nil {
		project.Summaries = s.summaries
	}
	return project
}

func (s *projectSession) touch() {
	s.lastUsed.Store(time.Now().UnixNano())
}

func (s *projectSession) lastUsedTime() time.Time {
	return time.Unix(0, s.lastUsed.Load())
}

func (s *projectSession) refCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.refs
}

func (s *projectSession) acquire() {
	s.mu.Lock()
	s.refs++
	s.mu.Unlock()
	s.touch()
}

func (s *projectSession) release() {
	s.mu.Lock()
	s.refs--
	closeNow := s.retired && s.refs == 0 && !s.closing
	if closeNow {
		s.closing = true
	}
	s.mu.Unlock()
	s.touch()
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
		defer close(s.done)
		s.cancel()
		if s.watcher != nil {
			if err := s.watcher.Close(); err != nil {
				s.logger.Warn("close file watcher", "err", err)
			}
		}
		s.store.WaitForBuild()
		s.store.WaitForAuto()
		if s.summaries != nil {
			if err := s.summaries.Close(); err != nil {
				s.logger.Error("close summary cache", "err", err)
			}
		}
		s.wg.Done()
	})
}
