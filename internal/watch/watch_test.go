package watch

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/fsnotify/fsnotify"
)

func waitChange(t *testing.T, changes <-chan []string) {
	t.Helper()
	select {
	case <-changes:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for watch event")
	}
}

type changeRecorder struct {
	mu    sync.Mutex
	paths []string
}

func (r *changeRecorder) notify(paths []string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.paths = append(r.paths, paths...)
}

func (r *changeRecorder) reset() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.paths = nil
}

func (r *changeRecorder) snapshot() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.paths...)
}

func waitForChange(t *testing.T, recorder *changeRecorder, path string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		for _, changed := range recorder.snapshot() {
			if changed == path {
				return
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for change to %q; got %v", path, recorder.snapshot())
}

func waitForWatch(t *testing.T, watcher *Watcher, path string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		for _, watched := range watcher.w.WatchList() {
			if watched == path {
				return
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %q to be watched; watch list: %v", path, watcher.w.WatchList())
}

func waitForUnwatched(t *testing.T, watcher *Watcher, path string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		found := false
		for _, watched := range watcher.w.WatchList() {
			if watched == path {
				found = true
				break
			}
		}
		if !found {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %q to be unwatched; watch list: %v", path, watcher.w.WatchList())
}

func TestNewRejectsMissingRoot(t *testing.T) {
	if _, err := NewWithRoots([]string{filepath.Join(t.TempDir(), "missing")}, nil, nil); err == nil {
		t.Fatal("expected an error for a missing watch root")
	}
}

func TestWatcherStatusTracksCoverage(t *testing.T) {
	root := t.TempDir()
	for _, dir := range []string{"pkg/nested", "vendor", ".hidden"} {
		if err := os.MkdirAll(filepath.Join(root, dir), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	watcher, err := NewWithRoots([]string{root}, nil, func([]string) {})
	if err != nil {
		t.Fatal(err)
	}
	status := watcher.Status()
	if !status.Watching {
		t.Fatal("new watcher reports watching=false")
	}
	if status.Directories != 3 {
		t.Fatalf("watched directories = %d, want 3 (root, pkg, pkg/nested)", status.Directories)
	}
	if len(status.Skipped) != 0 {
		t.Fatalf("unexpected skipped directories: %v", status.Skipped)
	}

	if err := watcher.Close(); err != nil {
		t.Fatal(err)
	}
	if status := watcher.Status(); status.Watching {
		t.Fatal("closed watcher still reports watching=true")
	}
}

func TestNewWithRootsToleratesSecondaryMissingRoot(t *testing.T) {
	base := t.TempDir()
	primary := filepath.Join(base, "primary")
	if err := os.MkdirAll(primary, 0o755); err != nil {
		t.Fatal(err)
	}
	missing := filepath.Join(base, "missing")
	watcher, err := NewWithRoots([]string{primary, missing}, nil, func([]string) {})
	if err != nil {
		t.Fatalf("secondary missing root disabled the watcher: %v", err)
	}
	defer func() { _ = watcher.Close() }()

	status := watcher.Status()
	if !status.Watching || status.Directories != 1 {
		t.Fatalf("status = %+v", status)
	}
	if len(status.Skipped) != 1 || !strings.Contains(status.Skipped[0], missing) {
		t.Fatalf("skipped = %v, want %s", status.Skipped, missing)
	}
}

func TestWatchLimitRemedy(t *testing.T) {
	for _, test := range []struct {
		name   string
		err    error
		remedy bool
	}{
		{name: "inotify limit", err: errors.New("fsnotify.Add: no space left on device"), remedy: true},
		{name: "file descriptors", err: errors.New("too many open files"), remedy: true},
		{name: "permission", err: os.ErrPermission},
	} {
		t.Run(test.name, func(t *testing.T) {
			got := watchLimitRemedy(test.err)
			if test.remedy && got == "" {
				t.Fatal("expected an OS-specific remedy")
			}
			if !test.remedy && got != "" {
				t.Fatalf("remedy = %q, want empty", got)
			}
		})
	}
}

func TestWatcherRecursiveAndIgnored(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "pkg"), 0o755); err != nil {
		t.Fatal(err)
	}
	changes := make(chan []string, 1)
	notify := func(paths []string) {
		select {
		case changes <- paths:
		default:
		}
	}
	watcher, err := NewWithRoots([]string{dir}, nil, notify)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = watcher.Close() }()

	if err := os.WriteFile(filepath.Join(dir, "pkg", "a.go"), []byte("package pkg\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	waitChange(t, changes)

	// A newly created directory is added dynamically.
	newDir := filepath.Join(dir, "newpkg")
	if err := os.Mkdir(newDir, 0o755); err != nil {
		t.Fatal(err)
	}
	time.Sleep(200 * time.Millisecond)
	if err := os.WriteFile(filepath.Join(newDir, "b.go"), []byte("package newpkg\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	waitChange(t, changes)

	// Ignored directories and editor temp files never notify.
	time.Sleep(100 * time.Millisecond)
drain:
	for {
		select {
		case <-changes:
		default:
			break drain
		}
	}
	if err := os.MkdirAll(filepath.Join(dir, "vendor"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "vendor", "v.go"), []byte("package vendor\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "pkg", "a.go.swp"), []byte("temp"), 0o644); err != nil {
		t.Fatal(err)
	}
	select {
	case <-changes:
		t.Fatal("ignored path produced a change notification")
	case <-time.After(300 * time.Millisecond):
	}
}

func TestWatcherRewatchRecreatedDirectory(t *testing.T) {
	root := t.TempDir()
	sub := filepath.Join(root, "pkg")
	nested := filepath.Join(sub, "nested")
	if err := os.MkdirAll(nested, 0o755); err != nil {
		t.Fatal(err)
	}
	recorder := &changeRecorder{}
	watcher, err := NewWithRoots([]string{root}, nil, recorder.notify)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = watcher.Close() }()

	// Removing a directory reports a synthetic package change once the
	// removal has been processed.
	if err := os.RemoveAll(sub); err != nil {
		t.Fatal(err)
	}
	waitForChange(t, recorder, filepath.Join(sub, "go.mod"))
	recorder.reset()

	if err := os.MkdirAll(nested, 0o755); err != nil {
		t.Fatal(err)
	}
	waitForChange(t, recorder, filepath.Join(sub, "go.mod"))
	waitForWatch(t, watcher, sub)
	waitForWatch(t, watcher, nested)
	recorder.reset()

	file := filepath.Join(nested, "a.go")
	if err := os.WriteFile(file, []byte("package pkg\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	waitForChange(t, recorder, file)
}

func TestWatcherRenameMovesWatch(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows denies renaming a directory while fsnotify holds its watch handle")
	}
	root := t.TempDir()
	oldDir := filepath.Join(root, "pkg")
	newDir := filepath.Join(root, "renamed")
	oldNested := filepath.Join(oldDir, "nested")
	newNested := filepath.Join(newDir, "nested")
	if err := os.MkdirAll(oldNested, 0o755); err != nil {
		t.Fatal(err)
	}
	recorder := &changeRecorder{}
	watcher, err := NewWithRoots([]string{root}, nil, recorder.notify)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = watcher.Close() }()

	if err := os.Rename(oldDir, newDir); err != nil {
		t.Fatal(err)
	}
	waitForWatch(t, watcher, newNested)
	waitForUnwatched(t, watcher, oldDir)
	waitForUnwatched(t, watcher, oldNested)
	recorder.reset()

	movedFile := filepath.Join(newNested, "a.go")
	if err := os.WriteFile(movedFile, []byte("package renamed\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	waitForChange(t, recorder, movedFile)

	// Reusing the old path (for example after a git switch) must establish a
	// new watch rather than trusting the stale pre-rename entry.
	if err := os.Mkdir(oldDir, 0o755); err != nil {
		t.Fatal(err)
	}
	waitForWatch(t, watcher, oldDir)
	recorder.reset()

	reusedFile := filepath.Join(oldDir, "b.go")
	if err := os.WriteFile(reusedFile, []byte("package pkg\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	waitForChange(t, recorder, reusedFile)
}

func TestRelevantWorkspaceFiles(t *testing.T) {
	cases := []struct {
		name  string
		event fsnotify.Event
		want  bool
	}{
		{name: "go.work write", event: fsnotify.Event{Name: "/tmp/ws/go.work", Op: fsnotify.Write}, want: true},
		{name: "go.work create", event: fsnotify.Event{Name: "/tmp/ws/go.work", Op: fsnotify.Create}, want: true},
		{name: "go.work.sum write", event: fsnotify.Event{Name: "/tmp/ws/go.work.sum", Op: fsnotify.Write}, want: true},
		{name: "go source", event: fsnotify.Event{Name: "/tmp/ws/a.go", Op: fsnotify.Write}, want: true},
		{name: "go.mod", event: fsnotify.Event{Name: "/tmp/ws/go.mod", Op: fsnotify.Write}, want: true},
		{name: "read only", event: fsnotify.Event{Name: "/tmp/ws/a.go", Op: fsnotify.Chmod}, want: false},
		{name: "editor temp", event: fsnotify.Event{Name: "/tmp/ws/a.go.swp", Op: fsnotify.Write}, want: false},
		{name: "unrelated file", event: fsnotify.Event{Name: "/tmp/ws/notes.txt", Op: fsnotify.Write}, want: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := relevant(tc.event); got != tc.want {
				t.Fatalf("relevant(%+v) = %v, want %v", tc.event, got, tc.want)
			}
		})
	}
}

func TestNewWithRootsWatchesExternalWorkspaceModule(t *testing.T) {
	base := t.TempDir()
	workspace := filepath.Join(base, "workspace")
	sibling := filepath.Join(base, "sibling")
	for _, dir := range []string{workspace, sibling} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	changes := make(chan []string, 1)
	notify := func(paths []string) {
		select {
		case changes <- paths:
		default:
		}
	}
	watcher, err := NewWithRoots([]string{workspace, sibling}, nil, notify)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = watcher.Close() }()

	if err := os.WriteFile(filepath.Join(sibling, "s.go"), []byte("package sibling\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	select {
	case got := <-changes:
		if len(got) != 1 || filepath.Base(got[0]) != "s.go" {
			t.Fatalf("change = %v", got)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for an external module change")
	}
}
