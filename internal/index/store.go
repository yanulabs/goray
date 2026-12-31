package index

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"runtime/debug"
	"sync"
	"time"
)

// State is the explicit lifecycle state of the index snapshot.
type State string

// Store lifecycle states.
const (
	StateInitializing State = "initializing"
	StateReady        State = "ready"
	StatePartial      State = "partial"
	StateDirty        State = "dirty"
	StateRebuilding   State = "rebuilding"
	StateError        State = "error"

	debounceDelay = 400 * time.Millisecond
	freshnessWait = 2 * time.Second
)

// indexWaitGrace bounds how long a tool call waits for the initial index. It
// is a variable so tests can exercise the cold-start path without waiting 8s.
var indexWaitGrace = 8 * time.Second

// IndexingError signals that the initial build did not finish within the
// bounded grace period. Tools translate it into a structured indexing payload.
type IndexingError struct {
	Elapsed time.Duration
	State   State
}

func (e *IndexingError) Error() string {
	return fmt.Sprintf("index is still building after %s (state: %s)", e.Elapsed.Round(time.Millisecond), e.State)
}

// ElapsedSeconds is the JSON-friendly elapsed time reported to MCP clients.
func (e *IndexingError) ElapsedSeconds() float64 { return e.Elapsed.Seconds() }

// Status describes the indexer's current state.
type Status struct {
	RootDir              string   `json:"root_dir"`
	Indexing             bool     `json:"indexing"`
	Ready                bool     `json:"ready"`
	IndexState           State    `json:"index_state"`
	Partial              bool     `json:"partial,omitempty"`
	ExcludedPackages     []string `json:"excluded_packages,omitempty"`
	LastError            string   `json:"last_err,omitempty"`
	ModulePath           string   `json:"module_path,omitempty"`
	Packages             int      `json:"packages,omitempty"`
	Modules              int      `json:"modules,omitempty"`
	Symbols              int      `json:"symbols,omitempty"`
	XRefs                int      `json:"xrefs,omitempty"`
	LoadErrors           int      `json:"load_errors,omitempty"`
	LoadErrorDetails     []string `json:"load_error_details,omitempty"`
	TestLoadErrors       int      `json:"test_load_errors,omitempty"`
	TestLoadErrorDetails []string `json:"test_load_error_details,omitempty"`
	BuildMS              int64    `json:"build_ms,omitempty"`
	BuildTags            []string `json:"build_tags,omitempty"`
	GOOS                 string   `json:"goos,omitempty"`
	GOARCH               string   `json:"goarch,omitempty"`
	Workspace            bool     `json:"workspace,omitempty"`
	ModulePaths          []string `json:"module_paths,omitempty"`
	LastBuildMode        string   `json:"last_build_mode,omitempty"`
	AffectedPackages     int      `json:"affected_packages,omitempty"`
	CacheError           string   `json:"cache_error,omitempty"`
	CacheFailures        int      `json:"cache_failures,omitempty"`
	// Watching reports whether file changes trigger automatic rebuilds.
	// WatchError explains why watching is inactive or incomplete. LastRebuildAt
	// is the last successful index build time in RFC3339 UTC.
	Watching         bool     `json:"watching"`
	WatchDirectories int      `json:"watch_directories,omitempty"`
	WatchError       string   `json:"watch_error,omitempty"`
	WatchSkipped     []string `json:"watch_skipped,omitempty"`
	LastRebuildAt    string   `json:"last_rebuild_at,omitempty"`
	// RecoveredPanics lists panics recovered by guarded helpers during the
	// current build; omitted when the build was clean.
	RecoveredPanics []RecoveredPanic `json:"recovered_panics,omitempty"`
	// Coverage fields describe executed test coverage loaded from optional Go
	// cover profiles. They are omitted when no profile was configured.
	CoverageLoaded   bool     `json:"coverage_loaded,omitempty"`
	CoverageMode     string   `json:"coverage_mode,omitempty"`
	CoverageProfiles []string `json:"coverage_profiles,omitempty"`
	CoverageWarnings []string `json:"coverage_warnings,omitempty"`
}

// WatchStatus is the watcher coverage reported alongside index status. A nil
// provider means the store has no watcher, as in one-shot CLI commands.
type WatchStatus struct {
	Watching    bool
	Directories int
	Error       string
	Skipped     []string
}

// Store owns the current immutable index snapshot.
type Store struct {
	root string
	log  *slog.Logger
	opts BuildOptions

	mu          sync.RWMutex
	idx         *Index
	err         error
	loadErrors  []string
	diagnostics []Diagnostic
	indexing    bool
	state       State
	changeSeq   uint64
	stateCh     chan struct{}

	ready     chan struct{}
	readyOnce sync.Once
	buildMu   sync.Mutex
	buildWG   sync.WaitGroup
	autoWG    sync.WaitGroup
	dirtyCh   chan struct{}
	hook      func(*Index) error

	lastMode       string
	lastAffected   int
	pendingChanges []string
	forceFull      bool

	cacheErr      error
	cacheFailures int

	watchStatus func() WatchStatus
}

// NewStoreWithOptions creates a store that loads with the given build tags and
// workspace mode.
func NewStoreWithOptions(root string, logger *slog.Logger, opts BuildOptions) *Store {
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}
	opts.Tags = NormalizeTags(opts.Tags)
	return &Store{
		root: root, log: logger, opts: opts, ready: make(chan struct{}),
		state: StateInitializing, stateCh: make(chan struct{}),
		dirtyCh: make(chan struct{}, 1),
	}
}

// SetBuildHook runs before a new snapshot becomes visible.
func (s *Store) SetBuildHook(hook func(*Index) error) {
	s.mu.Lock()
	s.hook = hook
	s.mu.Unlock()
}

// SetWatchStatusProvider installs a live watcher status source for Status.
// Serve uses it so project_info and the report see directory additions and
// skips without polling the watcher separately.
func (s *Store) SetWatchStatusProvider(provider func() WatchStatus) {
	s.mu.Lock()
	s.watchStatus = provider
	s.mu.Unlock()
}

// SetCacheError records a cache failure that does not invalidate the index,
// such as a summary cache that could not be opened at startup. Analysis tools
// continue to serve the in-memory index while project_info exposes the error.
func (s *Store) SetCacheError(err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.cacheErr = err
	if err != nil {
		s.cacheFailures++
	}
}

// StartContext builds the index in the background with cancellation.
func (s *Store) StartContext(ctx context.Context) {
	s.buildWG.Add(1)
	go func() {
		defer s.buildWG.Done()
		defer s.recoverBackgroundPanic("initial index build")
		_ = s.RebuildContext(ctx)
	}()
}

// Root is the project directory being indexed.
func (s *Store) Root() string { return s.root }

// State returns the current lifecycle state.
func (s *Store) State() State {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.state
}

// MarkDirty signals that source files changed. Passing paths enables
// package-level incremental rebuilds; calling with no paths forces a full
// rebuild, even when path-scoped events were queued earlier in the debounce
// window.
func (s *Store) MarkDirty(paths ...string) {
	s.mu.Lock()
	s.changeSeq++
	if len(paths) == 0 {
		s.forceFull = true
	} else {
		s.pendingChanges = appendUniquePaths(s.pendingChanges, paths...)
	}
	s.setStateLocked(StateDirty)
	s.mu.Unlock()
	select {
	case s.dirtyCh <- struct{}{}:
	default:
	}
}

func appendUniquePaths(existing []string, paths ...string) []string {
	seen := make(map[string]struct{}, len(existing)+len(paths))
	out := make([]string, 0, len(existing)+len(paths))
	for _, path := range existing {
		if path == "" {
			continue
		}
		if _, ok := seen[path]; ok {
			continue
		}
		seen[path] = struct{}{}
		out = append(out, path)
	}
	for _, path := range paths {
		if path == "" {
			continue
		}
		if _, ok := seen[path]; ok {
			continue
		}
		seen[path] = struct{}{}
		out = append(out, path)
	}
	return out
}

// StartAutoRebuild runs the debounced rebuild loop in a tracked goroutine.
func (s *Store) StartAutoRebuild(ctx context.Context) {
	s.autoWG.Add(1)
	go func() {
		defer s.autoWG.Done()
		defer s.recoverBackgroundPanic("auto rebuild")
		s.AutoRebuild(ctx)
	}()
}

// recoverBackgroundPanic keeps a panic in a tracked background task from
// terminating the process. The stack goes to the store logger so operators and
// tests can see the failure instead of a silent restart.
func (s *Store) recoverBackgroundPanic(task string) {
	if recovered := recover(); recovered != nil {
		s.log.Error("background index task panicked", "task", task, "panic", recovered, "stack", string(debug.Stack()))
	}
}

// WaitForAuto blocks until the auto-rebuild loop exits.
func (s *Store) WaitForAuto() {
	s.autoWG.Wait()
}

// AutoRebuild coalesces dirty events into a single trailing rebuild.
func (s *Store) AutoRebuild(ctx context.Context) {
	var timer *time.Timer
	var timerC <-chan time.Time
	for {
		select {
		case <-ctx.Done():
			if timer != nil {
				timer.Stop()
			}
			return
		case <-s.dirtyCh:
			if timer == nil {
				timer = time.NewTimer(debounceDelay)
				timerC = timer.C
			} else {
				if !timer.Stop() {
					select {
					case <-timer.C:
					default:
					}
				}
				timer.Reset(debounceDelay)
			}
		case <-timerC:
			timer = nil
			timerC = nil
			if err := s.rebuild(ctx, true); err != nil {
				s.log.Error("auto reindex failed", "err", err)
			}
		}
	}
}

// WaitForBuild blocks until any active rebuild completes.
func (s *Store) WaitForBuild() {
	s.buildWG.Wait()
}

// RebuildContext is Rebuild with cancellation.
func (s *Store) RebuildContext(ctx context.Context) error {
	return s.rebuild(ctx, false)
}

func (s *Store) rebuild(ctx context.Context, incremental bool) error {
	s.buildMu.Lock()
	defer s.buildMu.Unlock()
	s.buildWG.Add(1)
	defer s.buildWG.Done()

	s.mu.Lock()
	s.indexing = true
	startSeq := s.changeSeq
	s.setStateLocked(StateRebuilding)
	hook := s.hook
	prev := s.idx
	changed := append([]string{}, s.pendingChanges...)
	forceFull := s.forceFull
	s.pendingChanges = nil
	s.forceFull = false
	s.mu.Unlock()

	start := time.Now()
	mode := "full"
	modeLabel := "full"
	if incremental {
		modeLabel = "incremental"
	}
	s.log.Info("indexing started", "root", s.root, "tags", s.opts.Tags, "workspace", s.opts.Workspace, "mode", modeLabel)
	var idx *Index
	var err error
	var hookErr error
	affected := 0
	func() {
		defer func() {
			if recovered := recover(); recovered != nil {
				s.log.Error("index build panicked", "root", s.root, "panic", recovered, "stack", string(debug.Stack()))
				idx = nil
				err = fmt.Errorf("index build panicked: %v", recovered)
			}
		}()
		if incremental && !forceFull && prev != nil && len(changed) > 0 {
			var usedIncremental bool
			idx, usedIncremental, affected, err = BuildIncrementalContext(ctx, s.root, s.opts, prev, changed)
			if usedIncremental {
				mode = "incremental"
			}
		} else {
			idx, err = BuildWithOptionsContext(ctx, s.root, s.opts)
			if err == nil {
				affected = len(idx.Packages)
			}
		}
		if err == nil && hook != nil {
			hookErr = hook(idx)
		}
	}()
	if err == nil && hook != nil {
		// The build hook usually persists working state to the summary cache.
		// A cache failure must not discard a healthy freshly built index: keep
		// serving it and expose the cache problem separately. A panicking hook
		// is caught by the build recovery above and remains a hard failure.
		cacheErr := hookErr
		if cacheErr != nil {
			s.log.Warn("index cache sync failed; serving the in-memory index", "err", cacheErr)
		}
		s.mu.Lock()
		if cacheErr != nil {
			s.cacheErr = cacheErr
			s.cacheFailures++
		} else {
			s.cacheErr = nil
		}
		s.mu.Unlock()
	}
	if s.opts.ReleaseArtifacts {
		// Dropping the package references only makes them collectable. Return
		// the unused build heap to the OS now so an idle server does not keep the
		// large AST/type working set resident until unrelated allocations happen.
		debug.FreeOSMemory()
	}
	if err == nil && idx != nil && len(idx.CoverageWarnings) > 0 {
		for _, warning := range idx.CoverageWarnings {
			s.log.Warn("cover profile warning", "warning", warning)
		}
	}
	duration := time.Since(start)

	s.mu.Lock()
	s.indexing = false
	if err != nil {
		s.err = err
		s.loadErrors = loadErrorMessages(err)
		s.diagnostics = diagnosticsFromError(err)
		// A failed build must not lose files that were already dirty. Otherwise
		// a transient error in one package permanently drops valid edits from
		// other packages once the broken package is fixed.
		s.pendingChanges = appendUniquePaths(changed, s.pendingChanges...)
		if forceFull {
			s.forceFull = true
		}
		s.setStateLocked(StateError)
	} else {
		s.idx = idx
		s.err = nil
		s.loadErrors = nil
		s.diagnostics = nil
		s.lastMode = mode
		s.lastAffected = affected
		switch {
		case s.changeSeq != startSeq:
			s.setStateLocked(StateDirty)
		case idx.Partial:
			s.setStateLocked(StatePartial)
		default:
			s.setStateLocked(StateReady)
		}
	}
	s.mu.Unlock()

	switch {
	case err != nil && ctx.Err() != nil:
		s.log.Info("indexing canceled", "duration", duration)
	case err != nil:
		s.log.Error("indexing failed", "err", err, "duration", duration)
	case idx.Partial:
		s.log.Warn("indexing ready with partial results",
			"mode", mode, "affected_packages", affected, "packages", len(idx.Packages),
			"symbols", len(idx.Symbols), "excluded_packages", idx.ExcludedPackages, "duration", duration)
	default:
		s.log.Info("indexing ready", "mode", mode, "affected_packages", affected, "packages", len(idx.Packages), "symbols", len(idx.Symbols), "duration", duration)
	}
	s.readyOnce.Do(func() { close(s.ready) })
	return err
}

// Wait returns the latest snapshot, waiting up to indexWaitGrace for the
// initial build and briefly for in-flight rebuilds. Only a cold start that
// exceeds the grace period returns *IndexingError; a long rebuild serves the
// last healthy snapshot instead of discarding it.
func (s *Store) Wait(ctx context.Context) (*Index, error) {
	start := time.Now()
	timer := time.NewTimer(indexWaitGrace)
	defer timer.Stop()
	select {
	case <-s.ready:
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-timer.C:
		// The build may have completed while the timer fired; prefer readiness.
		select {
		case <-s.ready:
		default:
			return nil, &IndexingError{Elapsed: time.Since(start), State: s.State()}
		}
	}
	if err := s.waitSettled(ctx); err != nil {
		return nil, err
	}

	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.idx != nil {
		return s.idx, nil
	}
	if s.err != nil {
		return nil, s.err
	}
	return nil, errors.New("index is not ready")
}

func (s *Store) waitSettled(ctx context.Context) error {
	deadline := time.NewTimer(freshnessWait)
	defer deadline.Stop()
	for {
		s.mu.RLock()
		state, ch := s.state, s.stateCh
		s.mu.RUnlock()
		if state != StateDirty && state != StateRebuilding {
			return nil
		}
		select {
		case <-ch:
		case <-deadline.C:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

func loadErrorMessages(err error) []string {
	var loadErr *LoadError
	if errors.As(err, &loadErr) {
		return append([]string{}, loadErr.Errors...)
	}
	return []string{err.Error()}
}

// Diagnostics returns structured load errors without discarding the last
// healthy snapshot. After a failed rebuild the production diagnostics describe
// the current tree; after a successful build only test-only diagnostics remain
// (they are captured on the Index).
func (s *Store) Diagnostics() []Diagnostic {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if len(s.diagnostics) > 0 {
		return append([]Diagnostic{}, s.diagnostics...)
	}
	if s.idx != nil {
		return append([]Diagnostic{}, s.idx.Diagnostics...)
	}
	return nil
}

func (s *Store) setStateLocked(state State) {
	if s.state == state {
		return
	}
	s.state = state
	close(s.stateCh)
	s.stateCh = make(chan struct{})
}

// Status returns a consistent snapshot of the store lifecycle and metadata.
func (s *Store) Status() Status {
	s.mu.RLock()
	defer s.mu.RUnlock()

	status := Status{
		RootDir:    s.root,
		Indexing:   s.indexing,
		Ready:      s.idx != nil,
		IndexState: s.state,
	}
	if s.err != nil {
		status.LastError = s.err.Error()
	}
	if len(s.loadErrors) > 0 {
		status.LoadErrors = len(s.loadErrors)
		status.LoadErrorDetails = append([]string{}, s.loadErrors...)
	} else if s.idx != nil {
		status.LoadErrors = len(s.idx.LoadErrors)
		status.LoadErrorDetails = append([]string{}, s.idx.LoadErrors...)
	}
	if s.idx != nil {
		status.Partial = s.idx.Partial
		status.ExcludedPackages = append([]string{}, s.idx.ExcludedPackages...)
		status.TestLoadErrors = len(s.idx.TestLoadErrors)
		status.TestLoadErrorDetails = append([]string{}, s.idx.TestLoadErrors...)
		status.ModulePath = s.idx.ModulePath
		status.ModulePaths = append([]string{}, s.idx.ModulePaths...)
		status.BuildTags = append([]string{}, s.idx.BuildTags...)
		status.GOOS = s.idx.GOOS
		status.GOARCH = s.idx.GOARCH
		status.Workspace = s.idx.Workspace
		status.Packages = len(s.idx.Packages)
		status.Modules = len(s.idx.Modules)
		status.Symbols = len(s.idx.Symbols)
		status.XRefs = s.idx.TotalXRefs()
		status.BuildMS = s.idx.BuildDuration.Milliseconds()
		status.RecoveredPanics = append([]RecoveredPanic{}, s.idx.RecoveredPanics...)
		if s.idx.Coverage != nil {
			status.CoverageLoaded = true
			status.CoverageMode = s.idx.Coverage.Mode
			status.CoverageProfiles = append([]string{}, s.idx.Coverage.Profiles...)
		}
		if len(s.idx.CoverageWarnings) > 0 {
			status.CoverageWarnings = append([]string{}, s.idx.CoverageWarnings...)
		}
		if !s.idx.BuiltAt.IsZero() {
			status.LastRebuildAt = s.idx.BuiltAt.UTC().Format(time.RFC3339)
		}
	}
	status.LastBuildMode = s.lastMode
	status.AffectedPackages = s.lastAffected
	if s.cacheErr != nil {
		status.CacheError = s.cacheErr.Error()
	}
	status.CacheFailures = s.cacheFailures
	if s.watchStatus != nil {
		watch := s.watchStatus()
		status.Watching = watch.Watching
		status.WatchDirectories = watch.Directories
		status.WatchError = watch.Error
		status.WatchSkipped = append([]string{}, watch.Skipped...)
	}
	return status
}
