package cache

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/yanulabs/goray/internal/index"
)

const incrementalCorePrefix = "example.com/cachetest/internal/core/"

type incrementalCacheFixture struct {
	root        string
	changedFile string
	prev        *index.Index
}

func newIncrementalCacheFixture(t *testing.T) incrementalCacheFixture {
	t.Helper()
	root := t.TempDir()
	files := map[string]string{}
	for i := 0; i < 6; i++ {
		name := fmt.Sprintf("p%d", i)
		files["internal/core/"+name+"/"+name+".go"] = fmt.Sprintf(
			"package %s\n\nfunc First() int { return %d }\n\nfunc Second() int { return First() + 1 }\n",
			name, i+1)
	}
	files["internal/core/p5/p5.go"] = `package p5

import "example.com/cachetest/internal/core/p4"

func ChangeMe() int { return 1 }

func Stable() int { return p4.First() + 42 }

func Caller() int { return ChangeMe() + Stable() }

func Gone() int { return ChangeMe() + 1 }
`
	writeCacheModule(t, root, files)
	changedFile := filepath.Join(root, "internal", "core", "p5", "p5.go")
	prev, err := index.BuildWithOptionsContext(context.Background(), root, index.BuildOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(prev.IncrementalPackages()) != 0 {
		t.Fatalf("full build reported incremental packages: %v", prev.IncrementalPackages())
	}
	return incrementalCacheFixture{root: root, changedFile: changedFile, prev: prev}
}

func incrementalP5Body(value int, extra string) string {
	return fmt.Sprintf(`package p5

import "example.com/cachetest/internal/core/p3"

func ChangeMe() int { return %d }

func Stable() int { return p3.First() + 42 }

func Caller() int { return ChangeMe() + 1 }
%s`, value, extra)
}

func (f incrementalCacheFixture) buildIncremental(t *testing.T, prev *index.Index, body string) *index.Index {
	t.Helper()
	if err := os.WriteFile(f.changedFile, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	next, used, _, err := index.BuildIncrementalContext(context.Background(), f.root, index.BuildOptions{}, prev, []string{f.changedFile})
	if err != nil {
		t.Fatal(err)
	}
	if !used {
		t.Fatal("expected an incremental rebuild")
	}
	wantPackages := []string{incrementalCorePrefix + "p5"}
	if got := next.IncrementalPackages(); len(got) != 1 || got[0] != wantPackages[0] {
		t.Fatalf("incremental packages = %v, want %v", got, wantPackages)
	}
	return next
}

func (f incrementalCacheFixture) next(t *testing.T) *index.Index {
	t.Helper()
	updated := `package p5

import "example.com/cachetest/internal/core/p3"

func ChangeMe() int { return 2 }

func Stable() int { return p3.First() + 42 }

func Caller() int { return ChangeMe() + 1 }

func Added() int { return Stable() }

func Caller2() int { return Added() + 1 }
`
	return f.buildIncremental(t, f.prev, updated)
}

func openIncrementalTestCache(t *testing.T) *Cache {
	t.Helper()
	c, err := Open(filepath.Join(t.TempDir(), "working.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return c
}

func syncStatsTotal(s syncWriteStats) int {
	return s.SymbolWrites + s.SymbolDeletes + s.EdgeWrites + s.EdgeDeletes
}

func syncWritesFor(t *testing.T, fn func() error) syncWriteStats {
	t.Helper()
	previous := syncWriteHook
	var stats syncWriteStats
	syncWriteHook = func(s syncWriteStats) { stats = s }
	defer func() { syncWriteHook = previous }()
	if err := fn(); err != nil {
		t.Fatal(err)
	}
	return stats
}

type workingDBSnapshot struct {
	Symbols []workingSymbolRow
	Edges   []index.SummaryEdge
}

func snapshotWorkingDB(t *testing.T, c *Cache, root string, includeGeneration bool) workingDBSnapshot {
	t.Helper()
	rows, err := c.db.Query("SELECT "+selectWorkingSymbolColumns+" FROM working_symbols WHERE canonical_root = ? ORDER BY id", root)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	snap := workingDBSnapshot{}
	for rows.Next() {
		var row workingSymbolRow
		if err := rows.Scan(
			&row.ID, &row.ParentID, &row.Kind, &row.ModuleName, &row.PkgPath, &row.FilePath,
			&row.StartLine, &row.EndLine, &row.LOC, &row.Complexity, &row.FanIn,
			&row.Exported, &row.Dead, &row.Eligible,
			&row.SigHash, &row.SelfHash, &row.DepHash, &row.ContentHash, &row.DepManifest, &row.UpdatedGen,
		); err != nil {
			t.Fatal(err)
		}
		if !includeGeneration {
			row.UpdatedGen = 0
		}
		snap.Symbols = append(snap.Symbols, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}

	edgeRows, err := c.db.Query("SELECT src_id, dst_id, kind FROM working_edges WHERE canonical_root = ? ORDER BY src_id, dst_id, kind", root)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = edgeRows.Close() }()
	for edgeRows.Next() {
		var edge index.SummaryEdge
		if err := edgeRows.Scan(&edge.SrcID, &edge.DstID, &edge.Kind); err != nil {
			t.Fatal(err)
		}
		snap.Edges = append(snap.Edges, edge)
	}
	if err := edgeRows.Err(); err != nil {
		t.Fatal(err)
	}
	return snap
}

func assertWorkingSnapshotsEqual(t *testing.T, want, got workingDBSnapshot) {
	t.Helper()
	if len(want.Symbols) != len(got.Symbols) {
		t.Fatalf("symbol rows = %d, want %d", len(got.Symbols), len(want.Symbols))
	}
	for i := range want.Symbols {
		if got.Symbols[i] != want.Symbols[i] {
			t.Fatalf("symbol row %d differs:\n got: %+v\nwant: %+v", i, got.Symbols[i], want.Symbols[i])
		}
	}
	if len(want.Edges) != len(got.Edges) {
		t.Fatalf("edge rows = %d, want %d", len(got.Edges), len(want.Edges))
	}
	for i := range want.Edges {
		if got.Edges[i] != want.Edges[i] {
			t.Fatalf("edge row %d differs: got %+v want %+v", i, got.Edges[i], want.Edges[i])
		}
	}
}

func TestIncrementalSyncMatchesFullSync(t *testing.T) {
	ctx := context.Background()
	fixture := newIncrementalCacheFixture(t)
	incrementalCache := openIncrementalTestCache(t)
	if err := incrementalCache.Sync(ctx, fixture.prev); err != nil {
		t.Fatal(err)
	}
	unchangedID := "sym:" + incrementalCorePrefix + "p0.First"
	moduleID := "mod:internal/core"
	before := snapshotWorkingDB(t, incrementalCache, fixture.prev.RootDir, true)
	if len(before.Symbols) == 0 || len(before.Edges) == 0 {
		t.Fatalf("initial snapshot empty: symbols=%d edges=%d", len(before.Symbols), len(before.Edges))
	}
	beforeByID := map[string]workingSymbolRow{}
	for _, row := range before.Symbols {
		beforeByID[row.ID] = row
	}

	next := fixture.next(t)
	stats := syncWritesFor(t, func() error {
		return incrementalCache.Sync(ctx, next)
	})
	if stats.Full {
		t.Fatal("incremental sync unexpectedly fell back to a full sync")
	}
	if stats.SymbolWrites == 0 || stats.SymbolDeletes == 0 {
		t.Fatalf("incremental writes = %+v, want symbol updates and deletions", stats)
	}
	if stats.EdgeDeletes == 0 || stats.EdgeWrites == 0 {
		t.Fatalf("incremental writes = %+v, want edge deletions and insertions", stats)
	}
	if total := syncStatsTotal(stats); total >= len(before.Symbols)+len(before.Edges) {
		t.Fatalf("incremental writes = %d, not smaller than snapshot rows %d", total, len(before.Symbols)+len(before.Edges))
	}

	fullCache := openIncrementalTestCache(t)
	fullStats := syncWritesFor(t, func() error {
		return fullCache.Sync(ctx, next)
	})
	if !fullStats.Full {
		t.Fatal("fresh cache did not perform a full sync for an incremental index")
	}
	if fullStats.SymbolWrites != len(next.Summary.Symbols) {
		t.Fatalf("full symbol writes = %d, want %d", fullStats.SymbolWrites, len(next.Summary.Symbols))
	}
	// updated_gen is a per-row write watermark: incremental sync intentionally
	// leaves unchanged rows' watermark untouched while a fresh full sync stamps
	// every row with its own generation. All working data must still match.
	assertWorkingSnapshotsEqual(t,
		snapshotWorkingDB(t, fullCache, next.RootDir, false),
		snapshotWorkingDB(t, incrementalCache, next.RootDir, false))

	after := snapshotWorkingDB(t, incrementalCache, next.RootDir, true)
	afterByID := map[string]workingSymbolRow{}
	for _, row := range after.Symbols {
		afterByID[row.ID] = row
	}
	if got := afterByID[unchangedID]; got != beforeByID[unchangedID] {
		t.Fatalf("unaffected row changed:\n got: %+v\nwant: %+v", got, beforeByID[unchangedID])
	}
	if afterByID[moduleID].UpdatedGen == beforeByID[moduleID].UpdatedGen {
		t.Fatalf("affected module row updated_gen did not advance: %+v", afterByID[moduleID])
	}
	if _, ok := afterByID["sym:"+incrementalCorePrefix+"p5.Gone"]; ok {
		t.Fatal("removed symbol still present after incremental sync")
	}
	if _, ok := afterByID["sym:"+incrementalCorePrefix+"p5.Added"]; !ok {
		t.Fatal("added symbol missing after incremental sync")
	}

	// Syncing the same incremental snapshot again must not rewrite any rows.
	noopStats := syncWritesFor(t, func() error {
		return incrementalCache.Sync(ctx, next)
	})
	if noopStats.Full || syncStatsTotal(noopStats) != 0 {
		t.Fatalf("repeat incremental sync wrote rows: %+v", noopStats)
	}
}

func TestIncrementalSyncScopesPinnedRootRows(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "pinned.db")
	fixture := newIncrementalCacheFixture(t)

	rootB := t.TempDir()
	writeCacheModule(t, rootB, map[string]string{
		"internal/core/other/other.go": "package other\n\nfunc Other() int { return 7 }\n",
	})
	idxB, err := index.BuildWithOptionsContext(ctx, rootB, index.BuildOptions{})
	if err != nil {
		t.Fatal(err)
	}

	cacheA, err := OpenForRoot(dbPath, fixture.prev.RootDir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cacheA.Close() })
	cacheB, err := OpenForRoot(dbPath, idxB.RootDir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cacheB.Close() })
	if err := cacheA.Sync(ctx, fixture.prev); err != nil {
		t.Fatal(err)
	}
	if err := cacheB.Sync(ctx, idxB); err != nil {
		t.Fatal(err)
	}
	beforeB := snapshotWorkingDB(t, cacheB, idxB.RootDir, true)

	next := fixture.next(t)
	stats := syncWritesFor(t, func() error {
		return cacheA.Sync(ctx, next)
	})
	if stats.Full {
		t.Fatal("incremental root sync fell back to full")
	}
	assertWorkingSnapshotsEqual(t, beforeB, snapshotWorkingDB(t, cacheB, idxB.RootDir, true))

	fullCache := openIncrementalTestCache(t)
	if err := fullCache.Sync(ctx, next); err != nil {
		t.Fatal(err)
	}
	assertWorkingSnapshotsEqual(t,
		snapshotWorkingDB(t, fullCache, next.RootDir, false),
		snapshotWorkingDB(t, cacheA, next.RootDir, false))
}

func TestSummaryContextReadsProceedDuringSync(t *testing.T) {
	for _, mode := range []string{"single", "split"} {
		t.Run(mode, func(t *testing.T) {
			ctx := context.Background()
			fixture := newIncrementalCacheFixture(t)
			var (
				c   *Cache
				err error
			)
			dir := t.TempDir()
			if mode == "split" {
				c, err = OpenSplit(filepath.Join(dir, "working.db"), filepath.Join(dir, "summary.db"))
			} else {
				c, err = Open(filepath.Join(dir, "working.db"))
			}
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = c.Close() })
			if err := c.Sync(ctx, fixture.prev); err != nil {
				t.Fatal(err)
			}

			next := fixture.next(t)
			paused := make(chan struct{})
			resume := make(chan struct{})
			var releaseOnce sync.Once
			release := func() { releaseOnce.Do(func() { close(resume) }) }
			t.Cleanup(release)
			previousHook := syncBeforeCommitHook
			syncBeforeCommitHook = func() {
				close(paused)
				<-resume
			}
			defer func() { syncBeforeCommitHook = previousHook }()

			syncDone := make(chan error, 1)
			go func() { syncDone <- c.Sync(ctx, next) }()
			select {
			case <-paused:
			case <-time.After(5 * time.Second):
				release()
				t.Fatal("Sync did not reach its commit pause")
			}

			const readers = 8
			readErr := make(chan error, readers)
			var wg sync.WaitGroup
			for i := 0; i < readers; i++ {
				wg.Add(1)
				go func() {
					defer wg.Done()
					readCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
					defer cancel()
					if _, err := c.SummaryContext(readCtx, "sym:"+incrementalCorePrefix+"p0.First", next); err != nil {
						readErr <- err
					}
				}()
			}
			readersDone := make(chan struct{})
			go func() {
				wg.Wait()
				close(readersDone)
			}()
			select {
			case <-readersDone:
			case <-time.After(5 * time.Second):
				release()
				t.Fatal("SummaryContext blocked behind the active Sync transaction")
			}
			release()
			if err := <-syncDone; err != nil {
				t.Fatal(err)
			}
			close(readErr)
			for err := range readErr {
				t.Errorf("concurrent SummaryContext: %v", err)
			}
		})
	}
}

func TestFileBackedCachePoolSizes(t *testing.T) {
	dir := t.TempDir()
	fileCache, err := Open(filepath.Join(dir, "single.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = fileCache.Close() }()
	if got := fileCache.db.Stats().MaxOpenConnections; got != maxPoolConns {
		t.Fatalf("file cache max connections = %d, want %d", got, maxPoolConns)
	}

	splitCache, err := OpenSplit(filepath.Join(dir, "working.db"), filepath.Join(dir, "summary.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = splitCache.Close() }()
	if got := splitCache.db.Stats().MaxOpenConnections; got != maxPoolConns {
		t.Fatalf("split cache max connections = %d, want %d", got, maxPoolConns)
	}

	memoryCache, err := Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = memoryCache.Close() }()
	if got := memoryCache.db.Stats().MaxOpenConnections; got != 1 {
		t.Fatalf("memory cache max connections = %d, want 1", got)
	}
}

func TestIncrementalSyncRowWritesProportional(t *testing.T) {
	ctx := context.Background()
	fixture := newIncrementalCacheFixture(t)
	c := openIncrementalTestCache(t)
	if err := c.Sync(ctx, fixture.prev); err != nil {
		t.Fatal(err)
	}
	next := fixture.next(t)
	before := snapshotWorkingDB(t, c, next.RootDir, true)
	beforeByID := map[string]workingSymbolRow{}
	for _, row := range before.Symbols {
		beforeByID[row.ID] = row
	}
	stats := syncWritesFor(t, func() error {
		return c.Sync(ctx, next)
	})
	if stats.Full {
		t.Fatal("expected incremental sync")
	}
	changedSymbols := map[string]bool{}
	for _, row := range snapshotWorkingDB(t, c, next.RootDir, true).Symbols {
		if old, ok := beforeByID[row.ID]; !ok || old.UpdatedGen != row.UpdatedGen {
			changedSymbols[row.ID] = true
		}
	}
	if len(changedSymbols) == 0 {
		t.Fatal("no symbols changed")
	}
	// Rows written/deleted are bounded by changed symbols plus the affected
	// module row and incident edge changes, not the whole repository.
	if stats.SymbolWrites+stats.SymbolDeletes > len(changedSymbols)+3 {
		t.Fatalf("symbol writes = %d (+%d deletes) for %d changed symbols", stats.SymbolWrites, stats.SymbolDeletes, len(changedSymbols))
	}
	if syncStatsTotal(stats) >= len(before.Symbols)+len(before.Edges) {
		t.Fatalf("incremental writes = %d, not smaller than snapshot rows %d", syncStatsTotal(stats), len(before.Symbols)+len(before.Edges))
	}
	if stats.EdgeWrites+stats.EdgeDeletes > len(before.Edges) {
		t.Fatalf("edge writes = %d (+%d deletes) exceed all edges %d", stats.EdgeWrites, stats.EdgeDeletes, len(before.Edges))
	}
	if got := next.IncrementalPackages(); len(got) != 1 || got[0] != incrementalCorePrefix+"p5" {
		t.Fatalf("unexpected affected packages: %v", got)
	}
}

func TestIncrementalSyncFallsBackAfterSkippedOrFailedSync(t *testing.T) {
	ctx := context.Background()
	fixture := newIncrementalCacheFixture(t)
	c := openIncrementalTestCache(t)
	if err := c.Sync(ctx, fixture.prev); err != nil {
		t.Fatal(err)
	}

	// Skipped sync: idx1 becomes the in-memory snapshot without reaching SQLite.
	// idx2's delta is relative to idx1, while SQLite still holds fixture.prev.
	idx1 := fixture.buildIncremental(t, fixture.prev,
		incrementalP5Body(2, "\nfunc Added() int { return Stable() }\n"))
	if idx1.IncrementalBaseID() != fixture.prev.SnapshotID() {
		t.Fatalf("idx1 base = %q, want %q", idx1.IncrementalBaseID(), fixture.prev.SnapshotID())
	}
	idx2 := fixture.buildIncremental(t, idx1,
		incrementalP5Body(3, "\nfunc Added() int { return Stable() }\n\nfunc Added2() int { return Added() }\n"))
	stats := syncWritesFor(t, func() error { return c.Sync(ctx, idx2) })
	if !stats.Full {
		t.Fatal("sync after skipped snapshot did not fall back to full")
	}
	fullAfterSkip := openIncrementalTestCache(t)
	if err := fullAfterSkip.Sync(ctx, idx2); err != nil {
		t.Fatal(err)
	}
	assertWorkingSnapshotsEqual(t,
		snapshotWorkingDB(t, fullAfterSkip, idx2.RootDir, false),
		snapshotWorkingDB(t, c, idx2.RootDir, false))

	// Failed sync: idx3's transaction never commits, so idx4's base does not
	// match the persisted snapshot and must also fall back to a full sync.
	idx3 := fixture.buildIncremental(t, idx2,
		incrementalP5Body(4, "\nfunc Added() int { return Stable() }\n\nfunc Added2() int { return Added() }\n"))
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	if err := c.Sync(canceled, idx3); err == nil {
		t.Fatal("canceled Sync unexpectedly succeeded")
	}
	idx4 := fixture.buildIncremental(t, idx3,
		incrementalP5Body(5, "\nfunc Added() int { return Stable() }\n\nfunc Added2() int { return Added() }\n\nfunc Added3() int { return Added2() }\n"))
	stats = syncWritesFor(t, func() error { return c.Sync(ctx, idx4) })
	if !stats.Full {
		t.Fatal("sync after failed snapshot did not fall back to full")
	}
	fullAfterFailure := openIncrementalTestCache(t)
	if err := fullAfterFailure.Sync(ctx, idx4); err != nil {
		t.Fatal(err)
	}
	assertWorkingSnapshotsEqual(t,
		snapshotWorkingDB(t, fullAfterFailure, idx4.RootDir, false),
		snapshotWorkingDB(t, c, idx4.RootDir, false))
}

func TestIncrementalSyncFallsBackAfterExternalRootUpdate(t *testing.T) {
	ctx := context.Background()
	fixture := newIncrementalCacheFixture(t)
	dbPath := filepath.Join(t.TempDir(), "pinned.db")
	cacheA, err := OpenForRoot(dbPath, fixture.root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cacheA.Close() })
	// A second handle simulates another process syncing the same root.
	cacheB, err := OpenForRoot(dbPath, fixture.root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cacheB.Close() })
	if err := cacheA.Sync(ctx, fixture.prev); err != nil {
		t.Fatal(err)
	}

	// Both incremental snapshots were built against fixture.prev before either
	// was persisted, like concurrent processes racing on the same working DB.
	idxA := fixture.buildIncremental(t, fixture.prev,
		incrementalP5Body(2, "\nfunc AddedA() int { return Stable() }\n"))
	idxB := fixture.buildIncremental(t, fixture.prev,
		incrementalP5Body(3, "\nfunc AddedB() int { return Stable() }\n"))
	if idxA.IncrementalBaseID() != fixture.prev.SnapshotID() ||
		idxB.IncrementalBaseID() != fixture.prev.SnapshotID() {
		t.Fatal("sibling snapshots do not share the expected base")
	}
	bStats := syncWritesFor(t, func() error { return cacheB.Sync(ctx, idxB) })
	if bStats.Full {
		t.Fatal("first external snapshot unexpectedly fell back to full")
	}
	aStats := syncWritesFor(t, func() error { return cacheA.Sync(ctx, idxA) })
	if !aStats.Full {
		t.Fatal("stale incremental base did not fall back to full sync")
	}
	full := openIncrementalTestCache(t)
	if err := full.Sync(ctx, idxA); err != nil {
		t.Fatal(err)
	}
	assertWorkingSnapshotsEqual(t,
		snapshotWorkingDB(t, full, idxA.RootDir, false),
		snapshotWorkingDB(t, cacheA, idxA.RootDir, false))
}

func TestIncrementalSyncSiblingSnapshotsRemainConsistent(t *testing.T) {
	ctx := context.Background()
	fixture := newIncrementalCacheFixture(t)
	c := openIncrementalTestCache(t)
	if err := c.Sync(ctx, fixture.prev); err != nil {
		t.Fatal(err)
	}
	idxA := fixture.buildIncremental(t, fixture.prev,
		incrementalP5Body(2, "\nfunc AddedA() int { return Stable() }\n"))
	idxB := fixture.buildIncremental(t, fixture.prev,
		incrementalP5Body(3, "\nfunc AddedB() int { return Stable() }\n"))
	if stats := syncWritesFor(t, func() error { return c.Sync(ctx, idxA) }); stats.Full {
		t.Fatal("first sibling did not sync incrementally")
	}
	if stats := syncWritesFor(t, func() error { return c.Sync(ctx, idxB) }); !stats.Full {
		t.Fatal("second sibling from the same base did not fall back to full")
	}
	full := openIncrementalTestCache(t)
	if err := full.Sync(ctx, idxB); err != nil {
		t.Fatal(err)
	}
	assertWorkingSnapshotsEqual(t,
		snapshotWorkingDB(t, full, idxB.RootDir, false),
		snapshotWorkingDB(t, c, idxB.RootDir, false))
}

func TestIncrementalSyncRejectsIncompleteIndex(t *testing.T) {
	c := openIncrementalTestCache(t)
	if err := c.Sync(context.Background(), nil); err == nil {
		t.Fatal("nil index accepted")
	}
	if err := c.Sync(context.Background(), &index.Index{}); err == nil {
		t.Fatal("index without summary accepted")
	}
}
