//go:build !windows

package watch

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestWatcherSkipsUnreadableDirectory(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root can read directories regardless of permission bits")
	}
	root := t.TempDir()
	readable := filepath.Join(root, "pkg")
	locked := filepath.Join(root, "locked")
	for _, dir := range []string{readable, locked} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Chmod(locked, 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(locked, 0o755) })

	changes := make(chan []string, 1)
	watcher, err := NewWithRoots([]string{root}, nil, func(paths []string) {
		select {
		case changes <- paths:
		default:
		}
	})
	if err != nil {
		t.Fatalf("unreadable subdirectory failed the whole watcher: %v", err)
	}
	defer func() { _ = watcher.Close() }()

	status := watcher.Status()
	if !status.Watching {
		t.Fatal("watcher with an unreadable subdirectory reports watching=false")
	}
	if status.Directories < 2 {
		t.Fatalf("watched directories = %d, want the root and readable package", status.Directories)
	}
	if len(status.Skipped) == 0 || !strings.Contains(status.Skipped[0], locked) {
		t.Fatalf("skipped = %v, want %s", status.Skipped, locked)
	}

	// The readable part of the tree must still emit changes.
	if err := os.WriteFile(filepath.Join(readable, "a.go"), []byte("package pkg\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	select {
	case got := <-changes:
		if len(got) != 1 || filepath.Base(got[0]) != "a.go" {
			t.Fatalf("change = %v", got)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for a change outside the unreadable directory")
	}
}
