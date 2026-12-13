// Package watch monitors a Go project for index-relevant changes.
package watch

import (
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"

	"github.com/fsnotify/fsnotify"
)

// Status describes the watcher's current directory coverage. Watching stays
// true while at least part of the tree is watched; Skipped lists directories
// that could not be added (for example unreadable directories). Error is set by
// the caller when watcher creation failed entirely.
type Status struct {
	Watching    bool     `json:"watching"`
	Directories int      `json:"watch_directories"`
	Error       string   `json:"watch_error,omitempty"`
	Skipped     []string `json:"watch_skipped,omitempty"`
}

const (
	// maxSkippedDetails bounds the status and log payload for a tree with a
	// large number of unreadable or unwatchable directories.
	maxSkippedDetails = 64
)

// Watcher debounces nothing itself; it emits a plain change notification.
type Watcher struct {
	w        *fsnotify.Watcher
	log      *slog.Logger
	onChange func([]string)
	done     chan struct{}
	wg       sync.WaitGroup

	mu        sync.Mutex
	roots     map[string]bool
	watched   map[string]bool
	skipped   []string
	closed    bool
	closeOnce sync.Once
	closeErr  error
}

// New recursively watches root and invokes onChange with the absolute paths of
// relevant changes. Callers may debounce and deduplicate the batches.
func New(root string, logger *slog.Logger, onChange func([]string)) (*Watcher, error) {
	return NewWithRoots([]string{root}, logger, onChange)
}

// NewWithRoots watches multiple roots. Workspace mode uses this to include
// go.work modules outside the workspace directory. Unreadable subdirectories
// are skipped and reported through Status; startup fails only when a primary
// root cannot be watched or no directory could be added.
func NewWithRoots(roots []string, logger *slog.Logger, onChange func([]string)) (*Watcher, error) {
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}
	absRoots := make([]string, 0, len(roots))
	seen := map[string]bool{}
	for _, root := range roots {
		absRoot, err := filepath.Abs(root)
		if err != nil {
			return nil, err
		}
		absRoot = filepath.Clean(absRoot)
		if seen[absRoot] {
			continue
		}
		seen[absRoot] = true
		absRoots = append(absRoots, absRoot)
	}
	if len(absRoots) == 0 {
		return nil, os.ErrInvalid
	}
	w, err := fsnotify.NewWatcher()
	if err != nil {
		return nil, err
	}
	configuredRoots := make(map[string]bool, len(absRoots))
	for _, root := range absRoots {
		configuredRoots[root] = true
	}
	watcher := &Watcher{
		w: w, roots: configuredRoots, watched: map[string]bool{},
		log: logger, onChange: onChange, done: make(chan struct{}),
	}
	for index, root := range absRoots {
		if err := watcher.addTree(root); err != nil {
			if index == 0 {
				_ = w.Close()
				return nil, err
			}
			// Secondary workspace modules can be transiently missing or
			// unreadable; keep watching the rest of the workspace.
			watcher.recordSkipped(root, err)
		}
	}
	if watcher.directoryCount() == 0 {
		_ = w.Close()
		return nil, fmt.Errorf("no watchable directories under %s", strings.Join(absRoots, ", "))
	}
	watcher.wg.Add(1)
	go watcher.loop()
	return watcher, nil
}

func (w *Watcher) loop() {
	defer w.wg.Done()
	for {
		select {
		case event, ok := <-w.w.Events:
			if !ok {
				return
			}
			if event.Op&(fsnotify.Remove|fsnotify.Rename) != 0 {
				w.unwatchTree(event.Name)
			}
			if event.Op&fsnotify.Create != 0 {
				if info, err := os.Stat(event.Name); err == nil && info.IsDir() {
					if err := w.addTree(event.Name); err != nil {
						w.recordSkipped(event.Name, err)
					}
				}
			}
			if relevant(event) {
				w.onChange([]string{event.Name})
			} else if directoryEvent(event) {
				// Directory creation/removal changes package discovery; force a
				// full rebuild by reporting the directory path.
				w.onChange([]string{filepath.Join(event.Name, "go.mod")})
			}
		case err, ok := <-w.w.Errors:
			if !ok {
				return
			}
			w.logWatchError(err)
		case <-w.done:
			return
		}
	}
}

func (w *Watcher) addTree(root string) error {
	root = filepath.Clean(root)
	return filepath.WalkDir(root, func(path string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			if path == root {
				return walkErr
			}
			w.recordSkipped(path, walkErr)
			if entry != nil && entry.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if path == root && !entry.IsDir() {
			return fmt.Errorf("watch root %s is not a directory", root)
		}
		if !entry.IsDir() {
			return nil
		}
		if !w.isConfiguredRoot(path) && ignoredDir(entry.Name()) {
			return filepath.SkipDir
		}
		if w.isWatched(path) {
			return nil
		}
		if err := w.w.Add(path); err != nil {
			err = withWatchLimitHint(err)
			if path == root {
				return err
			}
			w.recordSkipped(path, err)
			return filepath.SkipDir
		}
		w.markWatched(path)
		return nil
	})
}

// unwatchTree prunes root and its descendants from the watched set. fsnotify
// drops a directory watch when the directory is removed or renamed, so keeping
// these entries would make a recreated directory look already watched and it
// would never be added again. fsnotify may also keep stale watches for renamed
// paths, so remove them explicitly.
func (w *Watcher) unwatchTree(root string) {
	root = filepath.Clean(root)
	prefix := root + string(os.PathSeparator)
	w.mu.Lock()
	paths := make([]string, 0)
	for path := range w.watched {
		if path != root && !strings.HasPrefix(path, prefix) {
			continue
		}
		delete(w.watched, path)
		paths = append(paths, path)
	}
	w.mu.Unlock()
	for _, path := range paths {
		if err := w.w.Remove(path); err != nil && !errors.Is(err, fsnotify.ErrNonExistentWatch) {
			w.log.Warn("unwatch directory", "path", path, "err", err)
		}
	}
}

func (w *Watcher) isConfiguredRoot(path string) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.roots[path]
}

func (w *Watcher) isWatched(path string) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.watched[path]
}

func (w *Watcher) markWatched(path string) {
	w.mu.Lock()
	w.watched[path] = true
	w.mu.Unlock()
}

func (w *Watcher) directoryCount() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return len(w.watched)
}

// recordSkipped keeps the first few per-directory failures for status and logs
// every failure to stderr. A partial failure leaves the rest of the tree
// watched.
func (w *Watcher) recordSkipped(path string, err error) {
	w.mu.Lock()
	if len(w.skipped) < maxSkippedDetails {
		w.skipped = append(w.skipped, fmt.Sprintf("%s: %v", path, err))
	} else if len(w.skipped) == maxSkippedDetails {
		w.skipped = append(w.skipped, "... additional skipped directories omitted")
	}
	w.mu.Unlock()
	w.log.Warn("skipping unwatchable path", "path", path, "err", err)
}

// Status returns a snapshot of the watcher's directory coverage.
func (w *Watcher) Status() Status {
	w.mu.Lock()
	defer w.mu.Unlock()
	skipped := append([]string(nil), w.skipped...)
	return Status{
		Watching:    !w.closed,
		Directories: len(w.watched),
		Skipped:     skipped,
	}
}

// Close stops watching and waits for the event loop.
func (w *Watcher) Close() error {
	w.closeOnce.Do(func() {
		close(w.done)
		w.closeErr = w.w.Close()
		w.wg.Wait()
		w.mu.Lock()
		w.closed = true
		w.mu.Unlock()
	})
	return w.closeErr
}

// withWatchLimitHint annotates an OS watch/file-descriptor exhaustion error
// with a platform-specific remedy so the serve stderr log is actionable.
func withWatchLimitHint(err error) error {
	remedy := watchLimitRemedy(err)
	if remedy == "" {
		return err
	}
	return fmt.Errorf("%w; %s", err, remedy)
}

func (w *Watcher) logWatchError(err error) {
	if remedy := watchLimitRemedy(err); remedy != "" {
		w.log.Warn("watch error", "err", err, "remedy", remedy)
		return
	}
	w.log.Warn("watch error", "err", err)
}

func watchLimitRemedy(err error) string {
	if err == nil {
		return ""
	}
	text := strings.ToLower(err.Error())
	noSpace := strings.Contains(text, "no space left on device") ||
		strings.Contains(text, "enospc") ||
		strings.Contains(text, "max_user_watches")
	tooManyFiles := strings.Contains(text, "too many open files") ||
		strings.Contains(text, "emfile") ||
		strings.Contains(text, "enfile")
	if !noSpace && !tooManyFiles {
		return ""
	}
	switch runtime.GOOS {
	case "linux":
		return "increase fs.inotify.max_user_watches (for example: sudo sysctl fs.inotify.max_user_watches=524288)"
	case "darwin":
		return "increase the process file-descriptor limit (for example: ulimit -n 10240)"
	case "windows":
		return "reduce the number of watched directories or raise the process handle limit"
	default:
		return "increase the OS watch or file-descriptor limit"
	}
}

func relevant(event fsnotify.Event) bool {
	if ignoredName(filepath.Base(event.Name)) {
		return false
	}
	if event.Op&(fsnotify.Write|fsnotify.Create|fsnotify.Remove|fsnotify.Rename) == 0 {
		return false
	}
	base := filepath.Base(event.Name)
	return base == "go.mod" || base == "go.sum" || base == "go.work" || base == "go.work.sum" || strings.HasSuffix(base, ".go")
}

func ignoredDir(name string) bool {
	return name == "vendor" || name == "node_modules" || name == ".git" || strings.HasPrefix(name, ".")
}

func directoryEvent(event fsnotify.Event) bool {
	if event.Op&(fsnotify.Create|fsnotify.Remove|fsnotify.Rename) == 0 {
		return false
	}
	base := filepath.Base(event.Name)
	if ignoredName(base) || ignoredDir(base) {
		return false
	}
	if info, err := os.Stat(event.Name); err == nil {
		return info.IsDir()
	}
	return filepath.Ext(base) == ""
}

func ignoredName(name string) bool {
	if strings.HasPrefix(name, ".") || strings.HasSuffix(name, "~") {
		return true
	}
	switch filepath.Ext(name) {
	case ".swp", ".tmp", ".orig", ".rej":
		return true
	}
	return strings.HasPrefix(name, "#") && strings.HasSuffix(name, "#")
}
