package index

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/yanulabs/goray/internal/watch"
)

func TestStoreAutoRebuildCoalescing(t *testing.T) {
	dir := t.TempDir()
	write := func(body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module example.com/storetest\n\ngo 1.23\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "a.go"), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("package storetest\n\nfunc A() int { return 1 }\n")

	store := NewStoreWithOptions(dir, nil, BuildOptions{})
	var builds atomic.Int32
	store.SetBuildHook(func(*Index) error {
		builds.Add(1)
		return nil
	})
	store.StartContext(context.Background())
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go store.AutoRebuild(ctx)

	if _, err := store.Wait(context.Background()); err != nil {
		t.Fatal(err)
	}
	if builds.Load() != 1 || store.State() != StateReady {
		t.Fatalf("initial builds=%d state=%s", builds.Load(), store.State())
	}

	write("package storetest\n\nfunc A() int { return 2 }\n")
	for i := 0; i < 10; i++ {
		store.MarkDirty()
	}

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if builds.Load() >= 2 && store.State() == StateReady {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if builds.Load() != 2 || store.State() != StateReady {
		t.Fatalf("after edit builds=%d state=%s", builds.Load(), store.State())
	}
	time.Sleep(700 * time.Millisecond)
	if builds.Load() != 2 {
		t.Fatalf("rebuilds not coalesced: %d", builds.Load())
	}
}

func TestStoreRecoversFromBuildHookPanic(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module example.com/paniccase\n\ngo 1.23\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "a.go"), []byte("package paniccase\n\nfunc A() int { return 1 }\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	var logs bytes.Buffer
	store := NewStoreWithOptions(dir, slog.New(slog.NewTextHandler(&logs, nil)), BuildOptions{})
	store.SetBuildHook(func(*Index) error {
		panic("hook boom")
	})
	store.StartContext(context.Background())
	store.WaitForBuild()

	if state := store.State(); state != StateError {
		t.Fatalf("state after panic = %s, want %s", state, StateError)
	}
	if _, err := store.Wait(t.Context()); err == nil || !strings.Contains(err.Error(), "index build panicked") {
		t.Fatalf("Wait error = %v, want panic error", err)
	}
	logged := logs.String()
	for _, want := range []string{"index build panicked", "hook boom", "goroutine"} {
		if !strings.Contains(logged, want) {
			t.Fatalf("log missing %q:\n%s", want, logged)
		}
	}

	store.SetBuildHook(nil)
	if err := store.RebuildContext(context.Background()); err != nil {
		t.Fatalf("rebuild after panic: %v", err)
	}
	if state := store.State(); state != StateReady {
		t.Fatalf("state after recovery = %s, want %s", state, StateReady)
	}
}

func TestStoreReleaseArtifactsFallsBackToFullRebuild(t *testing.T) {
	dir := t.TempDir()
	writeTagModule(t, dir, "example.com/storerelease", map[string]string{
		"value.go": "package storerelease\n\nfunc Value() int { return 1 }\n",
	})
	store := NewStoreWithOptions(dir, nil, BuildOptions{ReleaseArtifacts: true})
	store.StartContext(context.Background())
	before, err := store.Wait(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if before.pkgs != nil || before.testPkgs != nil {
		t.Fatal("store retained released package artifacts")
	}

	file := filepath.Join(dir, "value.go")
	if err := os.WriteFile(file, []byte("package storerelease\n\nfunc Value() int { return 2 }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	store.MarkDirty(file)
	if err := store.rebuild(t.Context(), true); err != nil {
		t.Fatal(err)
	}
	after, err := store.Wait(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if after.pkgs != nil || after.testPkgs != nil {
		t.Fatal("store retained artifacts after rebuilding")
	}
	if status := store.Status(); status.LastBuildMode != "full" {
		t.Fatalf("last_build_mode = %q, want full", status.LastBuildMode)
	}
}

func TestStoreStatusReportsWatchAndLastRebuild(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module example.com/watchstatus\n\ngo 1.23\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "a.go"), []byte("package watchstatus\n\nfunc A() int { return 1 }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	store := NewStoreWithOptions(dir, nil, BuildOptions{})
	store.SetWatchStatusProvider(func() WatchStatus {
		return WatchStatus{
			Watching: true, Directories: 4, Error: "partial watcher",
			Skipped: []string{"/private: permission denied"},
		}
	})
	store.StartContext(context.Background())
	if _, err := store.Wait(t.Context()); err != nil {
		t.Fatal(err)
	}

	status := store.Status()
	if !status.Watching || status.WatchDirectories != 4 {
		t.Fatalf("watch status = watching %v directories %d", status.Watching, status.WatchDirectories)
	}
	if status.WatchError != "partial watcher" || len(status.WatchSkipped) != 1 {
		t.Fatalf("watch error/skipped = %q %v", status.WatchError, status.WatchSkipped)
	}
	if status.LastRebuildAt == "" {
		t.Fatal("last_rebuild_at is empty after a successful build")
	}
	if _, err := time.Parse(time.RFC3339, status.LastRebuildAt); err != nil {
		t.Fatalf("last_rebuild_at = %q: %v", status.LastRebuildAt, err)
	}
}

func TestStoreRebuildContextCanceled(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module example.com/cancel\n\ngo 1.23\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "a.go"), []byte("package cancel\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	store := NewStoreWithOptions(dir, nil, BuildOptions{})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := store.RebuildContext(ctx); err == nil {
		t.Fatal("canceled rebuild returned nil error")
	}
}

func TestStoreWaitBoundedWhileDirty(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module example.com/storetest\n\ngo 1.23\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "a.go"), []byte("package storetest\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	store := NewStoreWithOptions(dir, nil, BuildOptions{})
	store.StartContext(context.Background())
	if _, err := store.Wait(context.Background()); err != nil {
		t.Fatal(err)
	}
	store.MarkDirty()
	start := time.Now()
	if _, err := store.Wait(context.Background()); err != nil {
		t.Fatal(err)
	}
	if elapsed := time.Since(start); elapsed < 1500*time.Millisecond || elapsed > 5*time.Second {
		t.Fatalf("dirty wait = %s", elapsed)
	}
}

func TestWatcherBurstCoalescesAndKeepsFinalState(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module example.com/burst\n\ngo 1.23\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "base.go"), []byte("package burst\n\nfunc Base() int { return 0 }\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	store := NewStoreWithOptions(dir, nil, BuildOptions{})
	var builds atomic.Int32
	store.SetBuildHook(func(*Index) error { builds.Add(1); return nil })
	store.StartContext(context.Background())
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if _, err := store.Wait(context.Background()); err != nil {
		t.Fatal(err)
	}
	store.StartAutoRebuild(ctx)
	watcher, err := watch.NewWithRoots([]string{dir}, nil, func(paths []string) { store.MarkDirty(paths...) })
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		cancel()
		_ = watcher.Close()
		store.WaitForAuto()
		store.WaitForBuild()
	}()

	for i := 0; i < 60; i++ {
		name := filepath.Join(dir, fmt.Sprintf("burst%02d.go", i))
		body := fmt.Sprintf("package burst\n\nfunc Fn%02d() int { return %d }\n", i, i)
		if err := os.WriteFile(name, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	deadline := time.Now().Add(10 * time.Second)
	var final *Index
	for time.Now().Before(deadline) {
		idx, err := store.Wait(ctx)
		if err == nil {
			if sym := idx.Symbols["example.com/burst.Fn59"]; sym != nil {
				final = idx
				break
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	if final == nil {
		t.Fatalf("final file not indexed; builds=%d state=%s", builds.Load(), store.State())
	}
	if sym := final.Symbols["example.com/burst.Fn00"]; sym == nil {
		t.Fatal("first burst file missing")
	}
	if builds.Load() > 4 {
		t.Fatalf("burst was not coalesced: %d builds", builds.Load())
	}

	closed := make(chan struct{})
	go func() {
		cancel()
		_ = watcher.Close()
		store.WaitForAuto()
		store.WaitForBuild()
		close(closed)
	}()
	select {
	case <-closed:
	case <-time.After(5 * time.Second):
		t.Fatal("watcher/store shutdown leaked")
	}
}
