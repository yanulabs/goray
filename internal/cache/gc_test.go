package cache

import (
	"bytes"
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/yanulabs/goray/internal/index"
)

func seedGCSummary(t *testing.T, c *Cache, hash string, accessed time.Time) {
	t.Helper()
	payload := `{"intent":"seeded","side_effects":["none"],"invariants":[]}`
	if _, err := c.db.Exec(`
INSERT INTO `+c.summaryTable("summary_cache")+`
    (content_hash, prompt_version, self_hash, dep_hash, kind, model_id, summary_json, created_at, last_accessed_at)
VALUES (?, ?, '', '', 'func', 'test', ?, ?, ?)`,
		hash, PromptVersion, payload, formatTime(accessed), formatTime(accessed)); err != nil {
		t.Fatal(err)
	}
	if _, err := c.db.Exec(`
INSERT INTO `+c.summaryTable("symbol_history")+`
    (symbol_id, prompt_version, last_content_hash, last_self_hash, last_dep_hash, updated_at)
VALUES (?, ?, ?, '', '', ?)
ON CONFLICT(symbol_id, prompt_version) DO UPDATE SET last_content_hash = excluded.last_content_hash`,
		hash, PromptVersion, hash, formatTime(accessed)); err != nil {
		t.Fatal(err)
	}
}

func countSummaries(t *testing.T, c *Cache) int {
	t.Helper()
	var count int
	if err := c.db.QueryRow("SELECT COUNT(*) FROM " + c.summaryTable("summary_cache")).Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count
}

func TestGCProtectsSummariesReferencedByOtherWorktrees(t *testing.T) {
	isolateCacheHome(t)
	base, err := os.UserCacheDir()
	if err != nil {
		t.Fatal(err)
	}
	worktreeA := filepath.Join(t.TempDir(), "worktree-a")
	worktreeB := filepath.Join(t.TempDir(), "worktree-b")
	writeWorktreeModule(t, worktreeA, "int")
	writeWorktreeModule(t, worktreeB, "int")

	summaryPath := filepath.Join(base, "goray", "summaries", "shared.db")
	ctx := context.Background()

	storeB, err := OpenSplit(filepath.Join(base, "goray", "worktrees", "b.db"), summaryPath)
	if err != nil {
		t.Fatal(err)
	}
	idxB, err := index.BuildWithOptionsContext(context.Background(), worktreeB, index.BuildOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if err := storeB.Sync(ctx, idxB); err != nil {
		t.Fatal(err)
	}
	if err := storeB.Close(); err != nil {
		t.Fatal(err)
	}

	storeA, err := OpenSplit(filepath.Join(t.TempDir(), "a.db"), summaryPath)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = storeA.Close() }()
	idxA, err := index.BuildWithOptionsContext(context.Background(), worktreeA, index.BuildOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if err := storeA.Sync(ctx, idxA); err != nil {
		t.Fatal(err)
	}
	workID := "sym:" + testModule + "/a.Work"
	contextBefore, err := storeA.SummaryContext(ctx, workID, idxA)
	if err != nil {
		t.Fatal(err)
	}
	if result := upsertSummary(t, storeA, idxA, workID, testFuncSummary("original")); result.Status != "updated" {
		t.Fatalf("upsert: %+v", result)
	}

	// Changing worktree A makes its old content hash locally unreferenced, but
	// worktree B still points at the same summary.
	writeWorktreeModule(t, worktreeA, "int64")
	idxA2, err := index.BuildWithOptionsContext(context.Background(), worktreeA, index.BuildOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if err := storeA.Sync(ctx, idxA2); err != nil {
		t.Fatal(err)
	}

	now := time.Now().UTC().Add(time.Hour)
	result, err := storeA.RunGCWithOptions(ctx, now, GCOptions{TTL: time.Nanosecond})
	if err != nil {
		t.Fatal(err)
	}
	if result.RemovedSummaries != 0 || result.ProtectedSummaries != 1 {
		t.Fatalf("gc result = %+v, want one protected summary", result)
	}
	if result.WorktreeDBsScanned != 1 {
		t.Fatalf("worktree DBs scanned = %d", result.WorktreeDBsScanned)
	}
	var cached int
	if err := storeA.db.QueryRow("SELECT COUNT(*) FROM summaries.summary_cache WHERE content_hash = ?", contextBefore.ContentHash).Scan(&cached); err != nil {
		t.Fatal(err)
	}
	if cached != 1 {
		t.Fatalf("protected summary rows = %d", cached)
	}

	// Disabling discovery proves the row was protected by the other worktree
	// database rather than by local references.
	result, err = storeA.RunGCWithOptions(ctx, now, GCOptions{TTL: time.Nanosecond, WorktreeDBs: []string{}})
	if err != nil {
		t.Fatal(err)
	}
	if result.RemovedSummaries != 1 || result.ProtectedSummaries != 0 {
		t.Fatalf("gc result without scan = %+v", result)
	}
	if count := countSummaries(t, storeA); count != 0 {
		t.Fatalf("summary rows after unscanned GC = %d", count)
	}
}

func TestGCDryRunAndRetentionDimensions(t *testing.T) {
	c := openTestCache(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)
	seedGCSummary(t, c, "hash-old", now.Add(-72*time.Hour))
	seedGCSummary(t, c, "hash-middle", now.Add(-2*time.Hour))
	seedGCSummary(t, c, "hash-new", now.Add(-time.Minute))

	dry, err := c.RunGCWithOptions(ctx, now, GCOptions{DryRun: true, Capacity: 1})
	if err != nil {
		t.Fatal(err)
	}
	if dry.RemovedSummaries != 2 || len(dry.Entries) != 2 {
		t.Fatalf("dry run = %+v", dry)
	}
	if dry.Entries[0].ContentHash != "hash-old" || dry.Entries[0].Reason != "capacity" {
		t.Fatalf("dry-run entries = %+v", dry.Entries)
	}
	if dry.RemovedBytes == 0 {
		t.Fatal("dry run did not report bytes")
	}
	if count := countSummaries(t, c); count != 3 {
		t.Fatalf("dry run removed rows: %d", count)
	}
	if last, err := c.LastGC(ctx); err != nil || last != nil {
		t.Fatalf("dry run persisted last_gc = %+v (%v)", last, err)
	}

	// A zero capacity disables capacity eviction; only the TTL applies.
	result, err := c.RunGCWithOptions(ctx, now, GCOptions{TTL: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	if result.RemovedSummaries != 2 || result.RemovedHistory != 2 {
		t.Fatalf("ttl gc = %+v", result)
	}
	if result.TTLSeconds != 3600 || result.Capacity != 0 {
		t.Fatalf("ttl/capacity report = %d/%d", result.TTLSeconds, result.Capacity)
	}
	if result.OldestAgeSeconds < int64(72*time.Hour/time.Second) {
		t.Fatalf("oldest age = %d", result.OldestAgeSeconds)
	}
	if count := countSummaries(t, c); count != 1 {
		t.Fatalf("summary rows after ttl gc = %d", count)
	}
	last, err := c.LastGC(ctx)
	if err != nil || last == nil {
		t.Fatalf("last_gc = %+v (%v)", last, err)
	}
	if last.RemovedSummaries != 2 || len(last.Entries) != 0 {
		t.Fatalf("persisted last_gc = %+v", last)
	}
}

func TestGCNeverTTLStillHonorsCapacity(t *testing.T) {
	c := openTestCache(t)
	ctx := context.Background()
	now := time.Now().UTC()
	seedGCSummary(t, c, "hash-older", now.Add(-48*time.Hour))
	seedGCSummary(t, c, "hash-old", now.Add(-24*time.Hour))

	result, err := c.RunGCWithOptions(ctx, now, GCOptions{TTL: 0, Capacity: 0})
	if err != nil {
		t.Fatal(err)
	}
	if result.RemovedSummaries != 0 || countSummaries(t, c) != 2 {
		t.Fatalf("never gc removed rows: %+v", result)
	}
	if result.TTLSeconds != 0 || result.Capacity != 0 {
		t.Fatalf("never report = %d/%d", result.TTLSeconds, result.Capacity)
	}

	result, err = c.RunGCWithOptions(ctx, now, GCOptions{TTL: 0, Capacity: 1})
	if err != nil {
		t.Fatal(err)
	}
	if result.RemovedSummaries != 1 {
		t.Fatalf("capacity gc = %+v", result)
	}
	var remaining string
	if err := c.db.QueryRow("SELECT content_hash FROM " + c.summaryTable("summary_cache")).Scan(&remaining); err != nil {
		t.Fatal(err)
	}
	if remaining != "hash-old" {
		t.Fatalf("remaining hash = %q", remaining)
	}
}

func TestGCLogsRemovalsAtInfo(t *testing.T) {
	c := openTestCache(t)
	now := time.Now().UTC()
	seedGCSummary(t, c, "hash-logged", now.Add(-36*time.Hour))
	var logs bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&logs, nil))
	result, err := c.RunGCWithOptions(context.Background(), now, GCOptions{TTL: time.Hour, Logger: logger})
	if err != nil {
		t.Fatal(err)
	}
	if result.RemovedSummaries != 1 {
		t.Fatalf("gc result = %+v", result)
	}
	output := logs.String()
	for _, want := range []string{"summary cache gc removed rows", `"summaries":1`, `"oldest_age":129600`, `"ttl":"1h0m0s"`} {
		if !bytes.Contains([]byte(output), []byte(want)) {
			t.Fatalf("log missing %q:\n%s", want, output)
		}
	}
}

func TestSetGCOptionsAppliesToAutomaticGC(t *testing.T) {
	dir := t.TempDir()
	files := map[string]string{"a/a.go": `package a

func Leaf() int {
	if true { if true { if true { if true { if true { if true { if true { if true { if true { if true { return 1 } } } } } } } } } }
	return 0
}
`}
	c := openTestCache(t)
	seedGCSummary(t, c, "hash-idle", time.Now().UTC().Add(-365*24*time.Hour))
	c.SetGCOptions(GCOptions{TTL: 0, Capacity: 0})
	idx := buildSync(t, c, dir, files)
	if result := upsertSummary(t, c, idx, "sym:"+testModule+"/a.Leaf", testFuncSummary("leaf")); result.Status != "updated" {
		t.Fatalf("upsert: %+v", result)
	}
	if count := countSummaries(t, c); count != 2 {
		t.Fatalf("automatic GC ignored TTL=never; rows = %d", count)
	}
}
