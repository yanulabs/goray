package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/yanulabs/goray/internal/cache"
	"github.com/yanulabs/goray/internal/index"
	"github.com/yanulabs/goray/internal/watch"
)

func TestServeContextSwitchProject(t *testing.T) {
	first, _, _ := newTestModule(t)
	second := filepath.Join(t.TempDir(), "Second Repo")
	writeTestModule(t, second, "example.com/second")
	writeTestFile(t, filepath.Join(second, "second.go"), "package second\n\nfunc Value() int { return 2 }\n")
	wantRoot := canonicalTestRoot(t, second)

	inputReader, inputWriter := io.Pipe()
	outputReader, outputWriter := io.Pipe()
	var stderr bytes.Buffer
	opts := serveOptions{
		path: first, dbPath: ":memory:", logLevel: "off", port: 0, noWatch: true,
	}
	done := make(chan error, 1)
	go func() {
		done <- serveContext(context.Background(), opts, inputReader, outputWriter, &stderr, nil)
	}()
	t.Cleanup(func() {
		_ = inputWriter.Close()
		_ = outputReader.Close()
	})

	scanner := bufio.NewScanner(outputReader)
	send := func(id int, name string, args map[string]any) {
		t.Helper()
		request := map[string]any{
			"jsonrpc": "2.0", "id": id, "method": "tools/call",
			"params": map[string]any{"name": name, "arguments": args},
		}
		body, err := json.Marshal(request)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := inputWriter.Write(append(body, '\n')); err != nil {
			t.Fatal(err)
		}
	}
	receive := func() map[string]any {
		t.Helper()
		if !scanner.Scan() {
			t.Fatalf("no response: %v\nstderr:\n%s", scanner.Err(), stderr.String())
		}
		var response map[string]any
		if err := json.Unmarshal(scanner.Bytes(), &response); err != nil {
			t.Fatalf("decode response %q: %v", scanner.Text(), err)
		}
		return response
	}

	send(1, "switch_project", map[string]any{"root_dir": second})
	switched := decodeToolResult(t, receive())
	if switched["root_dir"] != wantRoot {
		t.Fatalf("switch root = %v, want %s", switched["root_dir"], wantRoot)
	}
	if switched["status"] != "switched" {
		t.Fatalf("switch status = %v", switched["status"])
	}

	// get_codebase_map waits for the initial build, so the following
	// project_info observes a fully populated status for the new root.
	send(2, "get_codebase_map", map[string]any{"format": "json"})
	_ = decodeToolResult(t, receive())

	send(3, "project_info", nil)
	info := decodeToolResult(t, receive())
	if info["root_dir"] != wantRoot {
		t.Fatalf("project_info root = %v, want %s", info["root_dir"], wantRoot)
	}
	if info["module_path"] != "example.com/second" {
		t.Fatalf("module_path = %v", info["module_path"])
	}

	if _, err := inputWriter.Write([]byte(`{"jsonrpc":"2.0","id":4,"method":"shutdown"}` + "\n")); err != nil {
		t.Fatal(err)
	}
	_ = receive()
	if err := <-done; err != nil {
		t.Fatalf("serveContext = %v\nstderr:\n%s", err, stderr.String())
	}
}

func TestServeProjectReportsActiveWatcher(t *testing.T) {
	first, _, _ := newTestModule(t)
	opts := serveOptions{path: first, dbPath: ":memory:", logLevel: "off", port: 0}
	projects, err := newServeProjects(context.Background(), opts, nil, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(projects.Close)
	session := projects.Current()
	if session.watcher == nil {
		t.Fatal("file watcher did not start")
	}
	if _, err := session.store.Wait(context.Background()); err != nil {
		t.Fatal(err)
	}
	status := session.store.Status()
	if !status.Watching {
		t.Fatalf("status reports watching=false: %+v", status)
	}
	if status.WatchDirectories == 0 {
		t.Fatal("watched directory count is zero")
	}
	if status.WatchError != "" {
		t.Fatalf("unexpected watch_error: %q", status.WatchError)
	}
	if status.LastRebuildAt == "" {
		t.Fatal("last_rebuild_at is empty after a successful build")
	}
	state := projects.ReportProjectState()
	if !state.Watching || state.WatchDirectories != status.WatchDirectories || state.LastRebuildAt != status.LastRebuildAt {
		t.Fatalf("report state = watching %v directories %d rebuilt %q, store status = %+v",
			state.Watching, state.WatchDirectories, state.LastRebuildAt, status)
	}
}

func TestServeProjectReportsDisabledWatcher(t *testing.T) {
	projects, _ := newTestProjects(t)
	session := projects.Current()
	if _, err := session.store.Wait(context.Background()); err != nil {
		t.Fatal(err)
	}
	status := session.store.Status()
	if status.Watching {
		t.Fatal("--no-watch project reports watching=true")
	}
	if !strings.Contains(status.WatchError, "--no-watch") {
		t.Fatalf("watch_error = %q", status.WatchError)
	}
	if status.LastRebuildAt == "" {
		t.Fatal("last_rebuild_at is empty after a successful build")
	}
	state := projects.ReportProjectState()
	if state.Watching || state.WatchError != status.WatchError || state.LastRebuildAt != status.LastRebuildAt {
		t.Fatalf("report state = %+v, store status = %+v", state, status)
	}
}

func TestServeProjectReportsWatcherStartupFailure(t *testing.T) {
	first, _, _ := newTestModule(t)
	previous := newProjectWatcher
	newProjectWatcher = func([]string, *slog.Logger, func([]string)) (*watch.Watcher, error) {
		return nil, errors.New("fs.inotify.max_user_watches exhausted")
	}
	t.Cleanup(func() { newProjectWatcher = previous })

	opts := serveOptions{path: first, dbPath: ":memory:", logLevel: "off", port: 0}
	projects, err := newServeProjects(context.Background(), opts, nil, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatalf("watcher failure should not fail the project: %v", err)
	}
	t.Cleanup(projects.Close)
	session := projects.Current()
	if session.watcher != nil {
		t.Fatal("failed watcher was stored as active")
	}
	if _, err := session.store.Wait(context.Background()); err != nil {
		t.Fatalf("index build should still succeed: %v", err)
	}
	status := session.store.Status()
	if status.Watching {
		t.Fatal("failed watcher reports watching=true")
	}
	if !strings.Contains(status.WatchError, "max_user_watches") {
		t.Fatalf("watch_error = %q", status.WatchError)
	}
	state := projects.ReportProjectState()
	if state.Watching || !strings.Contains(state.WatchError, "max_user_watches") {
		t.Fatalf("report state = %+v", state)
	}
}

func TestSwitchProjectPreservesPinnedDatabaseRoots(t *testing.T) {
	first, _, _ := newTestModule(t)
	second := filepath.Join(t.TempDir(), "Second")
	writeTestModule(t, second, "example.com/second")
	writeTestFile(t, filepath.Join(second, "second.go"), "package second\n\nfunc Value() int { return 2 }\n")
	dbPath := filepath.Join(t.TempDir(), "fixed.db")
	opts := serveOptions{
		path: first, dbPath: dbPath, logLevel: "off", port: 0, noWatch: true,
	}
	logger := slog.New(slog.DiscardHandler)
	projects, err := newServeProjects(context.Background(), opts, nil, logger)
	if err != nil {
		t.Fatal(err)
	}

	firstSession := projects.Current()
	if _, err := firstSession.store.Wait(context.Background()); err != nil {
		t.Fatal(err)
	}
	firstRoot := firstSession.store.Root()

	switched, err := projects.SwitchProject(context.Background(), second, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := switched.Indexer.Wait(context.Background()); err != nil {
		t.Fatal(err)
	}
	secondRoot := switched.Indexer.Root()
	if firstRoot == secondRoot {
		t.Fatalf("roots did not change: %q", firstRoot)
	}
	projects.Close()

	for _, root := range []string{firstRoot, secondRoot} {
		c, err := cache.OpenForRoot(dbPath, root)
		if err != nil {
			t.Fatal(err)
		}
		stats, err := c.Stats(context.Background())
		closeErr := c.Close()
		if err != nil {
			t.Fatal(err)
		}
		if closeErr != nil {
			t.Fatal(closeErr)
		}
		if stats.Tables["working_symbols"] == 0 {
			t.Fatalf("root %q lost its working snapshot: %+v", root, stats.Tables)
		}
	}
}

func newTestProjects(t *testing.T) (*serveProjects, string) {
	t.Helper()
	first, _, _ := newTestModule(t)
	opts := serveOptions{
		path: first, dbPath: ":memory:", logLevel: "off", port: 0, noWatch: true,
	}
	projects, err := newServeProjects(context.Background(), opts, nil, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(projects.Close)
	return projects, canonicalTestRoot(t, first)
}

func newTestModuleAt(t *testing.T, name, module string) string {
	t.Helper()
	root := filepath.Join(t.TempDir(), name)
	writeTestModule(t, root, module)
	writeTestFile(t, filepath.Join(root, "main.go"), "package second\n\nfunc Value() int { return 2 }\n")
	return canonicalTestRoot(t, root)
}

func sessionFor(projects *serveProjects, root string, workspace bool) *projectSession {
	projects.mu.RLock()
	defer projects.mu.RUnlock()
	return projects.sessions[projects.sessionKeyFor(root, workspace)]
}

func TestResolveProjectReusesSessionWithoutChangingDefault(t *testing.T) {
	projects, firstRoot := newTestProjects(t)
	secondRoot := newTestModuleAt(t, "Second", "example.com/second")

	active := projects.Current()
	defaultProject, err := active.store.Wait(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if active.root != firstRoot {
		t.Fatalf("active root = %q, want %q", active.root, firstRoot)
	}

	first, releaseFirst, err := projects.ResolveProject(context.Background(), secondRoot, false)
	if err != nil {
		t.Fatal(err)
	}
	defer releaseFirst()
	if projects.Current() != active {
		t.Fatal("per-call override changed the active project")
	}
	store := first.Indexer.(*index.Store)
	if store.Root() != secondRoot {
		t.Fatalf("resolved root = %q, want %q", store.Root(), secondRoot)
	}
	if _, err := store.Wait(context.Background()); err != nil {
		t.Fatal(err)
	}

	second, releaseSecond, err := projects.ResolveProject(context.Background(), secondRoot, false)
	if err != nil {
		t.Fatal(err)
	}
	defer releaseSecond()
	if second.Indexer.(*index.Store) != store {
		t.Fatal("repeated override did not reuse the cached session")
	}

	projects.mu.RLock()
	count := len(projects.sessions)
	projects.mu.RUnlock()
	if count != 2 {
		t.Fatalf("sessions = %d, want 2", count)
	}
	if currentDefault, err := projects.Current().store.Wait(context.Background()); err != nil || currentDefault != defaultProject {
		t.Fatalf("default project changed: idx=%p err=%v", currentDefault, err)
	}
}

func TestSweepIdleRetiresNonActiveSession(t *testing.T) {
	projects, _ := newTestProjects(t)
	secondRoot := newTestModuleAt(t, "Second", "example.com/second")

	_, release, err := projects.ResolveProject(context.Background(), secondRoot, false)
	if err != nil {
		t.Fatal(err)
	}
	session := sessionFor(projects, secondRoot, false)
	if session == nil {
		t.Fatal("second session was not cached")
	}
	release()

	projects.sweepIdle(time.Now().Add(time.Hour))
	if sessionFor(projects, secondRoot, false) != nil {
		t.Fatal("idle session was not removed from the cache")
	}
	select {
	case <-session.done:
	case <-time.After(10 * time.Second):
		t.Fatal("idle session was not closed")
	}
}

func TestEvictOverflowRetiresOldestIdleSession(t *testing.T) {
	projects, _ := newTestProjects(t)
	secondRoot := newTestModuleAt(t, "Second", "example.com/second")
	thirdRoot := newTestModuleAt(t, "Third", "example.com/third")
	projects.maxSessions = 2

	_, releaseSecond, err := projects.ResolveProject(context.Background(), secondRoot, false)
	if err != nil {
		t.Fatal(err)
	}
	second := sessionFor(projects, secondRoot, false)
	releaseSecond()

	_, releaseThird, err := projects.ResolveProject(context.Background(), thirdRoot, false)
	if err != nil {
		t.Fatal(err)
	}
	defer releaseThird()
	if sessionFor(projects, secondRoot, false) != nil {
		t.Fatal("overflow did not evict the oldest idle session")
	}
	select {
	case <-second.done:
	case <-time.After(10 * time.Second):
		t.Fatal("evicted session was not closed")
	}

	projects.mu.RLock()
	count := len(projects.sessions)
	projects.mu.RUnlock()
	if count != 2 {
		t.Fatalf("sessions = %d, want 2", count)
	}
}

func TestCloseRetiresCachedSessions(t *testing.T) {
	projects, _ := newTestProjects(t)
	secondRoot := newTestModuleAt(t, "Second", "example.com/second")

	_, release, err := projects.ResolveProject(context.Background(), secondRoot, false)
	if err != nil {
		t.Fatal(err)
	}
	session := sessionFor(projects, secondRoot, false)
	release()

	projects.Close()
	projects.Close()
	select {
	case <-session.done:
	case <-time.After(10 * time.Second):
		t.Fatal("Close did not retire the cached session")
	}
	if _, _, err := projects.ResolveProject(context.Background(), secondRoot, false); err == nil {
		t.Fatal("ResolveProject succeeded after Close")
	}
}

func decodeToolResult(t *testing.T, response map[string]any) map[string]any {
	t.Helper()
	result, ok := response["result"].(map[string]any)
	if !ok {
		t.Fatalf("response has no result: %v", response)
	}
	if failed, _ := result["isError"].(bool); failed {
		t.Fatalf("tool failed: %v", result)
	}
	content, ok := result["content"].([]any)
	if !ok || len(content) == 0 {
		t.Fatalf("response has no content: %v", result)
	}
	first, ok := content[0].(map[string]any)
	if !ok {
		t.Fatalf("content item = %T", content[0])
	}
	text, ok := first["text"].(string)
	if !ok {
		t.Fatalf("content text = %T", first["text"])
	}
	var payload map[string]any
	if err := json.Unmarshal([]byte(text), &payload); err != nil {
		t.Fatalf("decode tool payload %q: %v", text, err)
	}
	return payload
}

func canonicalTestRoot(t *testing.T, path string) string {
	t.Helper()
	abs, err := filepath.Abs(path)
	if err != nil {
		t.Fatal(err)
	}
	resolved, err := filepath.EvalSymlinks(abs)
	if err != nil {
		t.Fatal(err)
	}
	return resolved
}
