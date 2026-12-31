package cache

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/yanulabs/goray/internal/index"
)

func worktreeModuleFiles() map[string]string {
	files := map[string]string{}
	var body strings.Builder
	body.WriteString("package a\n\n")
	for i := 0; i < 10; i++ {
		// Funcs exceed the summary-eligibility LOC threshold (60).
		fmt.Fprintf(&body, "// F%d computes a value.\nfunc F%d() int {\n\tx := %d\n", i, i, i)
		for line := 0; line < 62; line++ {
			fmt.Fprintf(&body, "\tx += %d\n", line+1)
		}
		body.WriteString("\treturn x\n}\n\n")
	}
	files["a/a.go"] = body.String()
	return files
}

func eligibleFuncIDs(t *testing.T, idx *index.Index) []string {
	t.Helper()
	var ids []string
	for _, sym := range idx.Summary.Symbols {
		if sym.Kind == "func" && !sym.IsTest {
			ids = append(ids, sym.ID)
		}
	}
	return ids
}

func upsertItems(t *testing.T, c *Cache, idx *index.Index, ids []string) []SummaryInput {
	t.Helper()
	items := make([]SummaryInput, 0, len(ids))
	for _, id := range ids {
		ctx, err := c.SummaryContext(context.Background(), id, idx)
		if err != nil {
			t.Fatalf("SummaryContext(%s): %v", id, err)
		}
		items = append(items, SummaryInput{
			SymbolID:         id,
			Summary:          []byte(`{"intent":"worktree test summary","side_effects":["none"],"invariants":[]}`),
			ExpectedSelfHash: ctx.SelfHash,
			ExpectedDepHash:  ctx.DepHash,
			ModelID:          "worktree-test",
		})
	}
	return items
}

// TestConcurrentSummaryUpsertsAcrossCheckouts simulates two servers on two
// checkouts of the same module (distinct working DBs, one shared summary
// DB) upserting in parallel: every write must land without lock errors,
// and each side must then read the other's summaries as synced.
func TestConcurrentSummaryUpsertsAcrossCheckouts(t *testing.T) {
	isolateCacheHome(t)
	rootA := t.TempDir()
	rootB := t.TempDir()
	files := worktreeModuleFiles()
	writeCacheModule(t, rootA, files)
	writeCacheModule(t, rootB, files)

	summaryPath, err := DefaultSummaryPathWithOptions(rootA, PathOptions{})
	if err != nil {
		t.Fatal(err)
	}
	summaryPathB, err := DefaultSummaryPathWithOptions(rootB, PathOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if summaryPath != summaryPathB {
		t.Fatalf("summary DBs differ across checkouts: %q != %q", summaryPath, summaryPathB)
	}
	workingA, err := ResolvePathWithOptions(rootA, "", PathOptions{})
	if err != nil {
		t.Fatal(err)
	}
	workingB, err := ResolvePathWithOptions(rootB, "", PathOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if workingA == workingB {
		t.Fatalf("working DBs collide across checkouts: %q", workingA)
	}

	cacheA, err := OpenSplitForRoot(workingA, summaryPath, rootA)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cacheA.Close() }()
	cacheB, err := OpenSplitForRoot(workingB, summaryPath, rootB)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cacheB.Close() }()

	idxA := buildSync(t, cacheA, rootA, nil)
	idxB := buildSync(t, cacheB, rootB, nil)

	ids := eligibleFuncIDs(t, idxA)
	if len(ids) < 8 {
		t.Fatalf("fixture has %d eligible funcs, want >= 8", len(ids))
	}
	var idsA, idsB []string
	for i, id := range ids {
		if i%2 == 0 {
			idsA = append(idsA, id)
		} else {
			idsB = append(idsB, id)
		}
	}
	preparedA := upsertItems(t, cacheA, idxA, idsA)
	preparedB := upsertItems(t, cacheB, idxB, idsB)

	var wg sync.WaitGroup
	errs := make(chan error, 2)
	upsert := func(c *Cache, items []SummaryInput) {
		defer wg.Done()
		for _, item := range items {
			results, err := c.UpsertSummaries(context.Background(), []SummaryInput{item})
			if err != nil {
				errs <- fmt.Errorf("upsert %s: %w", item.SymbolID, err)
				return
			}
			if len(results) != 1 || results[0].Status != "updated" {
				errs <- fmt.Errorf("upsert %s = %+v, want updated", item.SymbolID, results)
				return
			}
		}
	}
	wg.Add(2)
	go upsert(cacheA, preparedA)
	go upsert(cacheB, preparedB)
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}
	if t.Failed() {
		t.FailNow()
	}

	// Each side reads the other's summaries from the shared DB.
	for _, id := range idsA {
		ctxB, err := cacheB.SummaryContext(context.Background(), id, idxB)
		if err != nil {
			t.Fatal(err)
		}
		if len(ctxB.PreviousSummary) == 0 {
			t.Fatalf("checkout B cannot see A's summary for %s", id)
		}
	}
	for _, id := range idsB {
		ctxA, err := cacheA.SummaryContext(context.Background(), id, idxA)
		if err != nil {
			t.Fatal(err)
		}
		if len(ctxA.PreviousSummary) == 0 {
			t.Fatalf("checkout A cannot see B's summary for %s", id)
		}
	}
}

// waitForSummaryWriteLock polls a raw connection until another connection holds
// the shared summary write lock, so the test can start an import while an
// upsert transaction is active rather than relying on timing luck.
func waitForSummaryWriteLock(probe *sql.DB, upsertDone <-chan struct{}) error {
	deadline := time.Now().Add(5 * time.Second)
	for {
		select {
		case <-upsertDone:
			return errors.New("upsert completed before probe observed its write lock")
		default:
		}
		_, beginErr := probe.Exec("BEGIN IMMEDIATE")
		if beginErr != nil {
			message := strings.ToLower(beginErr.Error())
			if strings.Contains(message, "locked") || strings.Contains(message, "busy") {
				return nil
			}
			return fmt.Errorf("probe BEGIN IMMEDIATE: %w", beginErr)
		}
		if _, err := probe.Exec("ROLLBACK"); err != nil {
			return fmt.Errorf("probe ROLLBACK: %w", err)
		}
		if time.Now().After(deadline) {
			return errors.New("timed out waiting for summary write lock")
		}
	}
}

// TestConcurrentSummaryImportAndUpsertAcrossCheckouts simulates two servers on
// two checkouts of the same module (distinct working DBs, one shared summary
// DB) importing and upserting in parallel. The import starts while the upsert
// write transaction holds the summary lock, deterministically exercising the
// deferred read-to-write upgrade that used to fail immediately with
// SQLITE_BUSY. The import must wait for the lock, preserve the conflicting
// upserted row, and still insert its new record.
func TestConcurrentSummaryImportAndUpsertAcrossCheckouts(t *testing.T) {
	isolateCacheHome(t)
	rootA := t.TempDir()
	rootB := t.TempDir()
	files := worktreeModuleFiles()
	writeCacheModule(t, rootA, files)
	writeCacheModule(t, rootB, files)

	summaryPath, err := DefaultSummaryPathWithOptions(rootA, PathOptions{})
	if err != nil {
		t.Fatal(err)
	}
	summaryPathB, err := DefaultSummaryPathWithOptions(rootB, PathOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if summaryPath != summaryPathB {
		t.Fatalf("summary DBs differ across checkouts: %q != %q", summaryPath, summaryPathB)
	}
	workingA, err := ResolvePathWithOptions(rootA, "", PathOptions{})
	if err != nil {
		t.Fatal(err)
	}
	workingB, err := ResolvePathWithOptions(rootB, "", PathOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if workingA == workingB {
		t.Fatalf("working DBs collide across checkouts: %q", workingA)
	}

	cacheA, err := OpenSplitForRoot(workingA, summaryPath, rootA)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cacheA.Close() }()
	cacheB, err := OpenSplitForRoot(workingB, summaryPath, rootB)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cacheB.Close() }()

	idxA := buildSync(t, cacheA, rootA, nil)
	idxB := buildSync(t, cacheB, rootB, nil)

	ids := eligibleFuncIDs(t, idxA)
	if len(ids) < 8 {
		t.Fatalf("fixture has %d eligible funcs, want >= 8", len(ids))
	}
	var idsA, idsB []string
	for i, id := range ids {
		if i%2 == 0 {
			idsA = append(idsA, id)
		} else {
			idsB = append(idsB, id)
		}
	}
	preparedA := upsertItems(t, cacheA, idxA, idsA)

	// Seed rows that the imported conflict record must not overwrite.
	for _, id := range idsA {
		if result := upsertSummary(t, cacheA, idxA, id, testFuncSummary("seed")); result.Status != "updated" {
			t.Fatalf("seed %s: %+v", id, result)
		}
	}

	ctxA0, err := cacheA.SummaryContext(context.Background(), idsA[0], idxA)
	if err != nil {
		t.Fatal(err)
	}
	ctxB0, err := cacheB.SummaryContext(context.Background(), idsB[0], idxB)
	if err != nil {
		t.Fatal(err)
	}
	conflictRecord := SummaryRecord{
		SymbolID:      idsA[0],
		ContentHash:   ctxA0.ContentHash,
		SelfHash:      ctxA0.SelfHash,
		DepHash:       ctxA0.DepHash,
		Kind:          "func",
		PromptVersion: PromptVersion,
		ModelID:       "import-test",
		Summary:       json.RawMessage(`{"intent":"conflict","side_effects":["none"],"invariants":[]}`),
	}
	insertRecord := SummaryRecord{
		SymbolID:      idsB[0],
		ContentHash:   ctxB0.ContentHash,
		SelfHash:      ctxB0.SelfHash,
		DepHash:       ctxB0.DepHash,
		Kind:          "func",
		PromptVersion: PromptVersion,
		ModelID:       "import-test",
		Summary:       json.RawMessage(`{"intent":"inserted","side_effects":["none"],"invariants":[]}`),
	}
	payload := strings.Join([]string{
		encodeRecord(t, conflictRecord),
		encodeRecord(t, insertRecord),
	}, "\n") + "\n"

	const upsertCount = 500
	batch := make([]SummaryInput, 0, upsertCount)
	for i := 0; i < upsertCount; i++ {
		item := preparedA[i%len(preparedA)]
		item.Summary = []byte(fmt.Sprintf(`{"intent":"upsert-%d","side_effects":["none"],"invariants":[]}`, i))
		batch = append(batch, item)
	}

	probe, err := sql.Open("sqlite", dbURL(summaryPath, "mode=rw"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = probe.Close() }()
	probe.SetMaxOpenConns(1)
	probe.SetMaxIdleConns(1)
	if _, err := probe.Exec("PRAGMA busy_timeout = 0"); err != nil {
		t.Fatal(err)
	}

	var wg sync.WaitGroup
	upsertDone := make(chan struct{})
	var upsertResults []UpsertResult
	var upsertErr error
	wg.Add(1)
	go func() {
		defer wg.Done()
		defer close(upsertDone)
		upsertResults, upsertErr = cacheB.UpsertSummaries(context.Background(), batch)
	}()

	probeErr := waitForSummaryWriteLock(probe, upsertDone)
	var importSummary ImportSummary
	var importErr error
	if probeErr == nil {
		wg.Add(1)
		go func() {
			defer wg.Done()
			importSummary, importErr = cacheA.ImportSummaries(context.Background(), strings.NewReader(payload), ImportOptions{All: true})
		}()
	}
	wg.Wait()
	if probeErr != nil {
		t.Fatal(probeErr)
	}
	if upsertErr != nil {
		t.Fatalf("upsert: %v", upsertErr)
	}
	if len(upsertResults) != len(batch) {
		t.Fatalf("upsert results = %d, want %d", len(upsertResults), len(batch))
	}
	for i, result := range upsertResults {
		if result.Status != "updated" {
			t.Fatalf("upsert[%d] = %+v, want updated", i, result)
		}
	}
	if importErr != nil {
		t.Fatalf("import: %v", importErr)
	}
	if importSummary.Total != 2 || importSummary.Inserted != 1 || importSummary.Skipped != 1 ||
		importSummary.Unchanged != 0 || importSummary.Failed != 0 {
		t.Fatalf("import summary = %+v", importSummary)
	}
	if got := importSummary.Results[0].Status; got != "conflict" {
		t.Fatalf("conflict result status = %q, want conflict", got)
	}
	if got := importSummary.Results[1].Status; got != "inserted" {
		t.Fatalf("insert result status = %q, want inserted", got)
	}

	// The import must not overwrite the conflicting row upserted by checkout B.
	conflictCached, err := cacheA.lookupForTest(context.Background(), idsA[0])
	if err != nil {
		t.Fatal(err)
	}
	if conflictCached.State != StateSynced {
		t.Fatalf("conflict row state = %s, want synced", conflictCached.State)
	}
	if got := summaryIntent(t, conflictCached.Summary); got == "conflict" || !strings.HasPrefix(got, "upsert-") {
		t.Fatalf("conflict row summary intent = %q, want upserted summary", got)
	}
	insertedCached, err := cacheB.lookupForTest(context.Background(), idsB[0])
	if err != nil {
		t.Fatal(err)
	}
	if insertedCached.State != StateSynced {
		t.Fatalf("inserted row state = %s, want synced", insertedCached.State)
	}
	if got := summaryIntent(t, insertedCached.Summary); got != "inserted" {
		t.Fatalf("inserted row summary intent = %q, want inserted", got)
	}
}

// TestConcurrentSyncSameWorkingDB pins same-root multi-instance behavior:
// two caches on one working DB syncing in parallel must not surface lock
// errors (last-writer-wins snapshot replacement is transactional).
func TestConcurrentSyncSameWorkingDB(t *testing.T) {
	isolateCacheHome(t)
	root := t.TempDir()
	files := worktreeModuleFiles()
	writeCacheModule(t, root, files)
	working, err := ResolvePathWithOptions(root, "", PathOptions{})
	if err != nil {
		t.Fatal(err)
	}
	summary, err := DefaultSummaryPathWithOptions(root, PathOptions{})
	if err != nil {
		t.Fatal(err)
	}
	idx, err := index.BuildWithOptionsContext(context.Background(), root, index.BuildOptions{})
	if err != nil {
		t.Fatal(err)
	}
	caches := make([]*Cache, 2)
	for i := range caches {
		caches[i], err = OpenSplitForRoot(working, summary, root)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = caches[i].Close() }()
	}
	var wg sync.WaitGroup
	errs := make(chan error, 2)
	for _, c := range caches {
		wg.Add(1)
		go func(c *Cache) {
			defer wg.Done()
			for i := 0; i < 5; i++ {
				if err := c.Sync(context.Background(), idx); err != nil {
					errs <- err
					return
				}
			}
		}(c)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}
}

func gitWorktreeRun(t *testing.T, dir string, args ...string) string {
	t.Helper()
	full := append([]string{"-C", dir, "-c", "user.name=worktree-test", "-c", "user.email=worktree-test@example.com"}, args...)
	cmd := exec.Command("git", full...)
	cmd.Env = append(os.Environ(), "GIT_CONFIG_NOSYSTEM=1")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return strings.TrimSpace(string(out))
}

// TestPruneLifecycleWithRealGitWorktree exercises the full lifecycle with
// real git worktrees: index a linked checkout (real Sync-written
// canonical_root metadata), remove the worktree, prune removes only its
// working DB.
func TestPruneLifecycleWithRealGitWorktree(t *testing.T) {
	isolateCacheHome(t)
	main := t.TempDir()
	gitWorktreeRun(t, main, "init", "-q")
	writeCacheModule(t, main, worktreeModuleFiles())
	gitWorktreeRun(t, main, "add", "-A")
	gitWorktreeRun(t, main, "commit", "-q", "-m", "fixture")

	linked := filepath.Join(t.TempDir(), "linked")
	gitWorktreeRun(t, main, "worktree", "add", "-q", linked, "HEAD")
	t.Cleanup(func() {
		_ = exec.Command("git", "-C", main, "worktree", "remove", "--force", linked).Run()
	})

	linkedDB, err := ResolvePathWithOptions(linked, "", PathOptions{})
	if err != nil {
		t.Fatal(err)
	}
	mainDB, err := ResolvePathWithOptions(main, "", PathOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if linkedDB == mainDB {
		t.Fatalf("linked worktree shares main working DB: %q", linkedDB)
	}
	idx, err := index.BuildWithOptionsContext(context.Background(), linked, index.BuildOptions{})
	if err != nil {
		t.Fatal(err)
	}
	c, err := OpenSplitForRoot(linkedDB, mustSummaryPath(t, linked), linked)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Sync(context.Background(), idx); err != nil {
		t.Fatal(err)
	}
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	// Main checkout DB exists too (created by an empty sync via OpenSplit).
	mainCache, err := OpenSplitForRoot(mainDB, mustSummaryPath(t, main), main)
	if err != nil {
		t.Fatal(err)
	}
	if err := mainCache.Close(); err != nil {
		t.Fatal(err)
	}
	summaryPath := mustSummaryPath(t, linked)

	if _, err := os.Stat(linkedDB); err != nil {
		t.Fatalf("linked DB missing after sync: %v", err)
	}
	gitWorktreeRun(t, main, "worktree", "remove", "--force", linked)

	result, err := Prune(RemoveOptions{})
	if err != nil {
		t.Fatal(err)
	}
	removedPaths := make(map[string]bool)
	for _, f := range result.Removed {
		removedPaths[f.Path] = true
	}
	if !removedPaths[linkedDB] {
		t.Fatalf("linked DB not pruned: %+v (skipped: %+v)", result.Removed, result.Skipped)
	}
	if _, err := os.Stat(linkedDB); !os.IsNotExist(err) {
		t.Fatalf("linked DB still exists after prune: %v", err)
	}
	if _, err := os.Stat(mainDB); err != nil {
		t.Fatalf("main DB was pruned: %v", err)
	}
	if _, err := os.Stat(summaryPath); err != nil {
		t.Fatalf("summary DB was pruned: %v", err)
	}
}

func mustSummaryPath(t *testing.T, root string) string {
	t.Helper()
	path, err := DefaultSummaryPathWithOptions(root, PathOptions{})
	if err != nil {
		t.Fatal(err)
	}
	return path
}
