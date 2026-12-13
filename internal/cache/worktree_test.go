package cache

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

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
