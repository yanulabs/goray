package index

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
)

func TestStoreKeepsBuiltIndexWhenCacheHookFails(t *testing.T) {
	dir := t.TempDir()
	writeTagModule(t, dir, "example.com/hookfailure", map[string]string{
		"a.go": "package hookfailure\n\nfunc Value() int { return 1 }\n",
	})
	cacheErr := errors.New("attempt to write a readonly database")
	var failing atomic.Bool
	failing.Store(true)

	store := NewStoreWithOptions(dir, nil, BuildOptions{})
	store.SetBuildHook(func(*Index) error {
		if failing.Load() {
			return cacheErr
		}
		return nil
	})
	store.StartContext(context.Background())
	idx, err := store.Wait(context.Background())
	if err != nil {
		t.Fatalf("Wait after cache hook failure: %v", err)
	}
	if idx == nil || idx.Symbols["example.com/hookfailure.Value"] == nil {
		t.Fatalf("built index was discarded: %+v", idx)
	}
	status := store.Status()
	if status.IndexState != StateReady || !status.Ready {
		t.Fatalf("status after cache hook failure = %+v", status)
	}
	if !strings.Contains(status.CacheError, "readonly") {
		t.Fatalf("cache_error = %q", status.CacheError)
	}
	if status.CacheFailures != 1 {
		t.Fatalf("cache_failures = %d, want 1", status.CacheFailures)
	}
	if status.LastError != "" {
		t.Fatalf("cache failure leaked into last_err: %q", status.LastError)
	}

	// A later successful sync clears the active error but keeps the counter.
	failing.Store(false)
	if err := store.RebuildContext(context.Background()); err != nil {
		t.Fatalf("rebuild after cache recovered: %v", err)
	}
	status = store.Status()
	if status.IndexState != StateReady || status.CacheError != "" || status.CacheFailures != 1 {
		t.Fatalf("status after cache recovered = %+v", status)
	}
}

func TestStoreOpenCacheErrorDoesNotBlockAnalysis(t *testing.T) {
	dir := t.TempDir()
	writeTagModule(t, dir, "example.com/openfailure", map[string]string{
		"a.go": "package openfailure\n\nfunc Value() int { return 2 }\n",
	})
	store := NewStoreWithOptions(dir, nil, BuildOptions{})
	store.SetCacheError(errors.New("open summary database /cache/summary.db: permission denied"))
	store.StartContext(context.Background())
	idx, err := store.Wait(context.Background())
	if err != nil {
		t.Fatalf("Wait after cache open failure: %v", err)
	}
	if idx == nil {
		t.Fatal("analysis index is missing")
	}
	status := store.Status()
	if !strings.Contains(status.CacheError, "permission denied") || status.CacheFailures != 1 {
		t.Fatalf("status = %+v", status)
	}
	if status.IndexState != StateReady {
		t.Fatalf("index state = %s, want ready", status.IndexState)
	}
}

func TestStoreBuildErrorIsStillFatal(t *testing.T) {
	dir := t.TempDir()
	writeTagModule(t, dir, "example.com/buildfailure", map[string]string{
		"a.go": "package buildfailure\n\nfunc Broken( {\n",
	})
	store := NewStoreWithOptions(dir, nil, BuildOptions{})
	store.SetBuildHook(func(*Index) error { return nil })
	if err := store.RebuildContext(context.Background()); err == nil {
		t.Fatal("broken production package should fail the build")
	}
	if state := store.State(); state != StateError {
		t.Fatalf("state = %s, want error", state)
	}
	status := store.Status()
	if status.LastError == "" {
		t.Fatal("last_err is empty after a genuine build failure")
	}
	if status.CacheError != "" {
		t.Fatalf("build failure reported as cache failure: %q", status.CacheError)
	}
}
