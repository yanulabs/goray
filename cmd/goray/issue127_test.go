package main

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"

	"github.com/yanulabs/goray/internal/index"
)

// syncBuffer serializes writes from the serve banner, slog handlers, and
// background index builds so race-enabled tests can share one writer.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func TestServeContextRecoversCorruptDatabase(t *testing.T) {
	isolateCLIEnv(t)
	root, _, _ := newTestModule(t)
	dbPath := filepath.Join(t.TempDir(), "serve.db")
	if err := os.WriteFile(dbPath, []byte("garbage instead of sqlite"), 0o600); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr syncBuffer
	err := serveContext(context.Background(), serveOptions{
		path: root, dbPath: dbPath, logLevel: "info", port: 0, noWatch: true,
	}, strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"shutdown"}`+"\n"), &stdout, &stderr, nil)
	if err != nil {
		t.Fatalf("serve over corrupt DB: %v\nstderr:\n%s", err, stderr.String())
	}
	if !strings.Contains(stderr.String(), "recovered corrupt cache database") {
		t.Fatalf("serve did not report the recovery:\n%s", stderr.String())
	}
	matches, err := filepath.Glob(dbPath + ".corrupt-*")
	if err != nil {
		t.Fatal(err)
	}
	if len(matches) != 1 {
		t.Fatalf("quarantine files = %v", matches)
	}
}

func TestIndexQuarantinesCorruptDatabase(t *testing.T) {
	isolateCLIEnv(t)
	root, _, _ := newTestModule(t)
	dbPath := filepath.Join(t.TempDir(), "index.db")
	if err := os.WriteFile(dbPath, []byte("garbage instead of sqlite"), 0o600); err != nil {
		t.Fatal(err)
	}

	code, stdout, stderr := runDirect(t, "index", "--json", root, "--db", dbPath)
	if code != 0 {
		t.Fatalf("index over corrupt DB: code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	var result indexResult
	if err := json.Unmarshal([]byte(stdout), &result); err != nil {
		t.Fatalf("index JSON: %v\n%s", err, stdout)
	}
	if len(result.CacheQuarantined) != 1 {
		t.Fatalf("cache_quarantined = %+v", result.CacheQuarantined)
	}
	event := result.CacheQuarantined[0]
	if event.Database != "working" || event.Path != dbPath {
		t.Fatalf("quarantine event = %+v", event)
	}
	if _, err := os.Stat(event.QuarantinedPath); err != nil {
		t.Fatalf("quarantined file: %v", err)
	}
	if !strings.Contains(stderr, "warning:") || !strings.Contains(stderr, "moved to") {
		t.Fatalf("stderr missing recovery warning: %q", stderr)
	}
	if result.Symbols == 0 {
		t.Fatalf("index over corrupt DB produced no symbols: %+v", result)
	}
	if stats := dbStats(t, dbPath, root); stats.Tables["working_symbols"] == 0 {
		t.Fatalf("recreated database was not synced: %+v", stats.Tables)
	}
}

func TestIndexQuarantinesCorruptSummaryDatabase(t *testing.T) {
	isolateCLIEnv(t)
	root, _, _ := newTestModule(t)

	code, stdout, stderr := runDirect(t, "db", "path", root, "--summaries")
	if code != 0 {
		t.Fatalf("db path --summaries: code=%d stderr=%q", code, stderr)
	}
	summaryPath := strings.TrimSpace(stdout)
	if err := os.MkdirAll(filepath.Dir(summaryPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(summaryPath, []byte("garbage summary"), 0o600); err != nil {
		t.Fatal(err)
	}

	code, stdout, stderr = runDirect(t, "index", "--json", root)
	if code != 0 {
		t.Fatalf("index over corrupt summary DB: code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	var result indexResult
	if err := json.Unmarshal([]byte(stdout), &result); err != nil {
		t.Fatalf("index JSON: %v\n%s", err, stdout)
	}
	if len(result.CacheQuarantined) != 1 || result.CacheQuarantined[0].Database != "summary" {
		t.Fatalf("cache_quarantined = %+v", result.CacheQuarantined)
	}
	if !strings.Contains(stderr, "Saved summaries") {
		t.Fatalf("summary warning = %q", stderr)
	}
}

func TestExportDegradesWhenCacheUnavailable(t *testing.T) {
	isolateCLIEnv(t)
	root, _, _ := newTestModule(t)
	dbPath := filepath.Join(t.TempDir(), "broken.db")
	if err := os.MkdirAll(dbPath, 0o700); err != nil {
		t.Fatal(err)
	}
	// A directory at the database path cannot be opened as SQLite. Analysis
	// must still produce the report with empty summary state.
	code, stdout, stderr := runDirect(t, "export", "html", root, "--db", dbPath)
	if code != 0 {
		t.Fatalf("export over unavailable cache: code=%d stderr=%q", code, stderr)
	}
	if !strings.Contains(stdout, `id="goray-data"`) {
		t.Fatalf("export output is missing report data:\n%s", stdout)
	}
	if !strings.Contains(stderr, "summary cache unavailable") {
		t.Fatalf("export stderr = %q", stderr)
	}
}

func TestServeProjectsDegradesWhenCachePathUnavailable(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("directory permission semantics differ on Windows")
	}
	if os.Geteuid() == 0 {
		t.Skip("root bypasses directory permissions")
	}
	isolateCLIEnv(t)
	root, _, _ := newTestModule(t)
	locked := filepath.Join(t.TempDir(), "locked")
	if err := os.Mkdir(locked, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(locked, 0o700) })
	if err := os.Chmod(locked, 0o500); err != nil {
		t.Fatal(err)
	}

	logger := slog.New(slog.DiscardHandler)
	opts := serveOptions{path: root, dbPath: filepath.Join(locked, "cache.db"), noWatch: true, logLevel: "off"}
	projects, err := newServeProjects(context.Background(), opts, nil, logger)
	if err != nil {
		t.Fatalf("serve construction must not fail on an unavailable cache: %v", err)
	}
	defer projects.Close()
	session := projects.Current()
	if session == nil {
		t.Fatal("no active session")
	}
	if session.summaries != nil {
		t.Fatal("unavailable cache was reported as open")
	}
	idx, err := session.store.Wait(context.Background())
	if err != nil {
		t.Fatalf("analysis after cache failure: %v", err)
	}
	if idx == nil || len(idx.Symbols) == 0 {
		t.Fatal("analysis index was not built")
	}
	status := session.store.Status()
	if status.CacheError == "" || status.CacheFailures != 1 {
		t.Fatalf("cache status = %+v", status)
	}
	if state := projects.ReportProjectState(); state.CacheError != status.CacheError {
		t.Fatalf("/api/project cache_error = %q, want %q", state.CacheError, status.CacheError)
	}
}

func TestServeProjectsSurfacesSyncFailureWithoutBlockingAnalysis(t *testing.T) {
	isolateCLIEnv(t)
	root, _, _ := newTestModule(t)

	projects, err := newServeProjects(context.Background(), serveOptions{
		path: root, dbPath: ":memory:", noWatch: true, logLevel: "off",
	}, nil, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	defer projects.Close()
	session := projects.Current()
	if session == nil || session.summaries == nil {
		t.Fatal("expected an open summary cache")
	}
	// Finish the initial background build before swapping the hook, otherwise
	// it can start after the forced rebuild and leave the store rebuilding.
	session.store.WaitForBuild()
	if _, err := session.store.Wait(context.Background()); err != nil {
		t.Fatalf("initial index: %v", err)
	}
	// Force the post-build sync hook to fail, as a read-only cache directory
	// would after the SQLite handle was opened.
	session.store.SetBuildHook(func(*index.Index) error {
		return context.Canceled
	})
	if err := session.store.RebuildContext(context.Background()); err != nil {
		t.Fatalf("rebuild with failing sync hook: %v", err)
	}
	idx, err := session.store.Wait(context.Background())
	if err != nil || idx == nil {
		t.Fatalf("analysis after sync failure: idx=%v err=%v", idx, err)
	}
	status := session.store.Status()
	if status.IndexState != index.StateReady || status.CacheError == "" {
		t.Fatalf("status after sync failure = %+v", status)
	}
	if state := projects.ReportProjectState(); state.CacheError == "" {
		t.Fatal("/api/project did not expose cache_error")
	}
}
