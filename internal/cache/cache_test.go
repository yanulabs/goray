package cache

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/yanulabs/goray/internal/index"
)

const testModule = "example.com/cachetest"

func writeCacheModule(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	files["go.mod"] = "module " + testModule + "\n\ngo 1.23\n"
	for name, body := range files {
		path := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func openTestCache(t *testing.T) *Cache {
	t.Helper()
	c, err := Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return c
}

func buildSync(t *testing.T, c *Cache, dir string, files map[string]string) *index.Index {
	t.Helper()
	if files != nil {
		writeCacheModule(t, dir, files)
	}
	idx, err := index.BuildWithOptionsContext(context.Background(), dir, index.BuildOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Sync(context.Background(), idx); err != nil {
		t.Fatal(err)
	}
	return idx
}

func testFuncSummary(intent string) map[string]any {
	return map[string]any{
		"intent":       intent,
		"side_effects": []string{"none"},
		"invariants":   []string{},
	}
}

func testArchSummary(intent string) map[string]any {
	return map[string]any{
		"intent":         intent,
		"key_invariants": []string{},
		"boundaries":     []string{},
	}
}

func upsertSummary(t *testing.T, c *Cache, idx *index.Index, id string, summary any) UpsertResult {
	t.Helper()
	ctx := context.Background()
	sc, err := c.SummaryContext(ctx, id, idx)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(summary)
	if err != nil {
		t.Fatal(err)
	}
	results, err := c.UpsertSummaries(ctx, []SummaryInput{{
		SymbolID: id, Summary: raw,
		ExpectedSelfHash: sc.SelfHash, ExpectedDepHash: sc.DepHash,
		ModelID: "test",
	}})
	if err != nil {
		t.Fatal(err)
	}
	if len(results) != 1 {
		t.Fatalf("results = %d", len(results))
	}
	return results[0]
}

func TestSyncAndCoverage(t *testing.T) {
	dir := t.TempDir()
	files := map[string]string{"a/a.go": `package a

type OrderID int64

func Leaf() OrderID {
	if true { if true { if true { if true { if true { if true { if true { if true { if true { if true { return 1 } } } } } } } } } }
	return 0
}

func Caller() {
	_ = Leaf()
}

func trivial() {}
`}
	c := openTestCache(t)
	idx := buildSync(t, c, dir, files)

	var count int
	if err := c.db.QueryRow("SELECT COUNT(*) FROM working_symbols").Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count < 7 {
		t.Fatalf("working symbols = %d", count)
	}
	if err := c.db.QueryRow("SELECT COUNT(*) FROM working_edges WHERE kind='calls'").Scan(&count); err != nil || count == 0 {
		t.Fatalf("call edges = %d (%v)", count, err)
	}

	leafID := "sym:" + testModule + "/a.Leaf"
	state, err := c.stateOfForTest(context.Background(), leafID)
	if err != nil || state != StateMissing {
		t.Fatalf("leaf state = %s (%v)", state, err)
	}
	trivialID := "sym:" + testModule + "/a.trivial"
	sc, err := c.SummaryContext(context.Background(), trivialID, idx)
	if err != nil {
		t.Fatal(err)
	}
	if sc.SyncState != StateNotEligible || sc.Source == "" || sc.Note == "" {
		t.Fatalf("trivial context = %+v", sc)
	}
	rawInvalid, _ := json.Marshal(testFuncSummary("trivial"))
	results, err := c.UpsertSummaries(context.Background(), []SummaryInput{{
		SymbolID: trivialID, Summary: rawInvalid,
		ExpectedSelfHash: sc.SelfHash, ExpectedDepHash: sc.DepHash,
	}})
	if err != nil || results[0].Status != "validation_error" {
		t.Fatalf("not eligible upsert = %+v (%v)", results, err)
	}

	result := upsertSummary(t, c, idx, leafID, testFuncSummary("leaf"))
	if result.Status != "updated" {
		t.Fatalf("upsert = %+v", result)
	}
	state, _ = c.stateOfForTest(context.Background(), leafID)
	if state != StateSynced {
		t.Fatalf("state = %s", state)
	}
	coverage, err := c.Coverage(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	if coverage.Totals.Synced != 1 || coverage.Totals.Eligible == 0 {
		t.Fatalf("coverage = %+v", coverage.Totals)
	}

	stale, err := c.ListStale(context.Background(), StaleFilter{Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	for _, item := range stale {
		if item.ID == leafID || item.ID == trivialID {
			t.Fatalf("unexpected stale item %s", item.ID)
		}
	}
}

func TestStalenessAndRollup(t *testing.T) {
	dir := t.TempDir()
	files := map[string]string{
		"a/a.go": `package a

func Leaf() OrderID {
	if true { if true { if true { if true { if true { if true { if true { if true { if true { if true { return 1 } } } } } } } } } }
	return 0
}

func Caller() {
	if true { if true { if true { if true { if true { if true { if true { if true { if true { if true { _ = Leaf() } } } } } } } } } }
}
`,
		"a/types.go":   "package a\ntype OrderID int64\n",
		"a/sub/sub.go": "package sub\n\nfunc Helper() {}\n",
	}
	c := openTestCache(t)
	idx := buildSync(t, c, dir, files)
	ctx := context.Background()
	leafID := "sym:" + testModule + "/a.Leaf"
	callerID := "sym:" + testModule + "/a.Caller"
	fileID := "file:a/a.go"
	pkgID := "pkg:" + testModule + "/a"
	modID := "mod:a"

	for _, item := range []struct {
		id      string
		summary any
	}{
		{leafID, testFuncSummary("leaf")},
		{callerID, testFuncSummary("caller")},
		{pkgID, testArchSummary("package")},
		{modID, testArchSummary("module")},
	} {
		if result := upsertSummary(t, c, idx, item.id, item.summary); result.Status != "updated" {
			t.Fatalf("%s: %+v", item.id, result)
		}
	}

	files["a/a.go"] = `package a

func Leaf() OrderID {
	if false { if false { if false { if false { if false { if false { if false { if false { if false { if false { return 2 } } } } } } } } } }
	return 1
}

func Caller() {
	if true { if true { if true { if true { if true { if true { if true { if true { if true { if true { _ = Leaf() } } } } } } } } } }
}
`
	idx = buildSync(t, c, dir, files)
	states := map[string]SyncState{}
	for _, id := range []string{leafID, callerID, pkgID, modID} {
		sc, err := c.SummaryContext(ctx, id, idx)
		if err != nil {
			t.Fatal(err)
		}
		states[id] = sc.SyncState
		if sc.SyncState == StateHardStale || sc.SyncState == StateSoftStale {
			if len(sc.PreviousSummary) == 0 {
				t.Fatalf("%s missing baseline summary", id)
			}
		}
	}
	if states[leafID] != StateHardStale {
		t.Fatalf("leaf state = %s", states[leafID])
	}
	if states[callerID] != StateSynced {
		t.Fatalf("caller body edit should not cascade: %s", states[callerID])
	}
	for _, id := range []string{pkgID, modID} {
		if states[id] != StateSoftStale {
			t.Fatalf("%s state = %s", id, states[id])
		}
	}
	if fileCtx, err := c.SummaryContext(ctx, fileID, idx); err != nil || fileCtx.SyncState != StateNotEligible {
		t.Fatalf("file state = %+v (%v)", fileCtx.SyncState, err)
	}

	// Signature-affecting type change makes the direct caller soft stale.
	files["a/types.go"] = "package a\ntype OrderID string\n"
	files["a/a.go"] = `package a

func Leaf() OrderID {
	if false { if false { if false { if false { if false { if false { if false { if false { if false { if false { return "x" } } } } } } } } } }
	return ""
}

func Caller() {
	if true { if true { if true { if true { if true { if true { if true { if true { if true { if true { _ = Leaf() } } } } } } } } } }
}
`
	idx = buildSync(t, c, dir, files)
	callerCtx, err := c.SummaryContext(ctx, callerID, idx)
	if err != nil {
		t.Fatal(err)
	}
	if callerCtx.SyncState != StateSoftStale || !callerCtx.DepsChanged {
		t.Fatalf("caller should be soft stale: %+v", callerCtx)
	}
	if !slices.Contains(callerCtx.ChangedDependencies, leafID) {
		t.Fatalf("caller changed deps = %v", callerCtx.ChangedDependencies)
	}
}

func TestUpsertValidationAndConcurrency(t *testing.T) {
	dir := t.TempDir()
	files := map[string]string{"a/a.go": `package a

func Leaf() int {
	if true { if true { if true { if true { if true { if true { if true { if true { if true { if true { return 1 } } } } } } } } } }
	return 0
}
`}
	c := openTestCache(t)
	idx := buildSync(t, c, dir, files)
	ctx := context.Background()
	id := "sym:" + testModule + "/a.Leaf"
	sc, err := c.SummaryContext(ctx, id, idx)
	if err != nil {
		t.Fatal(err)
	}

	bad := []string{
		`{}`,
		`{"intent":"","side_effects":["none"],"invariants":[]}`,
		`{"intent":"x","side_effects":["bogus"],"invariants":[]}`,
		`{"intent":"x","side_effects":["none","db_read"],"invariants":[]}`,
	}
	for _, raw := range bad {
		results, err := c.UpsertSummaries(ctx, []SummaryInput{{
			SymbolID: id, Summary: json.RawMessage(raw),
			ExpectedSelfHash: sc.SelfHash, ExpectedDepHash: sc.DepHash,
		}})
		if err != nil {
			t.Fatal(err)
		}
		if results[0].Status != "validation_error" || results[0].Error == "" {
			t.Fatalf("raw %s: %+v", raw, results[0])
		}
	}

	results, err := c.UpsertSummaries(ctx, []SummaryInput{{
		SymbolID: id, Summary: json.RawMessage(`{"intent":"x","side_effects":["none"],"invariants":[]}`),
		ExpectedSelfHash: "wrong", ExpectedDepHash: sc.DepHash,
	}})
	if err != nil {
		t.Fatal(err)
	}
	if results[0].Status != "hash_mismatch" {
		t.Fatalf("mismatch = %+v", results[0])
	}

	results, err = c.UpsertSummaries(ctx, []SummaryInput{{
		SymbolID: "missing", Summary: json.RawMessage(`{}`),
	}})
	if err != nil || results[0].Status != "not_found" {
		t.Fatalf("missing = %+v (%v)", results[0], err)
	}
}

func TestUpsertOverwritesSameContentHash(t *testing.T) {
	dir := t.TempDir()
	files := map[string]string{"a/a.go": `package a

func Leaf() int {
	if true { if true { if true { if true { if true { if true { if true { if true { if true { if true { return 1 } } } } } } } } } }
	return 0
}
`}
	c := openTestCache(t)
	idx := buildSync(t, c, dir, files)
	ctx := context.Background()

	for _, tc := range []struct {
		name string
		id   string
	}{
		{"module", "mod:a"},
		{"package", "pkg:" + testModule + "/a"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sc, err := c.SummaryContext(ctx, tc.id, idx)
			if err != nil {
				t.Fatal(err)
			}
			if sc.ContentHash == "" || sc.DepHash == "" {
				t.Fatalf("context hashes = %+v", sc)
			}

			summaryA := testArchSummary("payload-a")
			rawA, err := json.Marshal(summaryA)
			if err != nil {
				t.Fatal(err)
			}
			results, err := c.UpsertSummaries(ctx, []SummaryInput{{
				SymbolID: tc.id, Summary: rawA,
				ExpectedSelfHash: sc.SelfHash, ExpectedDepHash: sc.DepHash,
				ModelID: "model-v1",
			}})
			if err != nil || len(results) != 1 || results[0].Status != "updated" {
				t.Fatalf("first upsert = %+v (%v)", results, err)
			}

			var oldJSON, oldModel, oldCreated string
			if err := c.db.QueryRowContext(ctx,
				"SELECT summary_json, model_id, created_at FROM summary_cache WHERE content_hash = ? AND prompt_version = ?",
				sc.ContentHash, PromptVersion).Scan(&oldJSON, &oldModel, &oldCreated); err != nil {
				t.Fatal(err)
			}
			if oldModel != "model-v1" {
				t.Fatalf("old model = %q", oldModel)
			}

			// Same source, same hashes: only the payload and model change.
			time.Sleep(2 * time.Millisecond)
			summaryB := testArchSummary("payload-b")
			rawB, err := json.Marshal(summaryB)
			if err != nil {
				t.Fatal(err)
			}
			results, err = c.UpsertSummaries(ctx, []SummaryInput{{
				SymbolID: tc.id, Summary: rawB,
				ExpectedSelfHash: sc.SelfHash, ExpectedDepHash: sc.DepHash,
				ModelID: "model-v2",
			}})
			if err != nil || len(results) != 1 || results[0].Status != "updated" {
				t.Fatalf("second upsert = %+v (%v)", results, err)
			}

			var newJSON, newModel, newCreated string
			if err := c.db.QueryRowContext(ctx,
				"SELECT summary_json, model_id, created_at FROM summary_cache WHERE content_hash = ? AND prompt_version = ?",
				sc.ContentHash, PromptVersion).Scan(&newJSON, &newModel, &newCreated); err != nil {
				t.Fatal(err)
			}
			if newJSON == oldJSON || newJSON != string(rawB) {
				t.Fatalf("payload not replaced:\nold=%s\nnew=%s\nwant=%s", oldJSON, newJSON, rawB)
			}
			if newModel != "model-v2" {
				t.Fatalf("new model = %q", newModel)
			}
			if newCreated == oldCreated {
				t.Fatalf("created_at not refreshed: %q", newCreated)
			}
			var rowCount int
			if err := c.db.QueryRowContext(ctx,
				"SELECT COUNT(*) FROM summary_cache WHERE content_hash = ? AND prompt_version = ?",
				sc.ContentHash, PromptVersion).Scan(&rowCount); err != nil {
				t.Fatal(err)
			}
			if rowCount != 1 {
				t.Fatalf("summary_cache rows = %d", rowCount)
			}

			readBack, err := c.lookupForTest(ctx, tc.id)
			if err != nil {
				t.Fatal(err)
			}
			if readBack.State != StateSynced || string(readBack.Summary) != string(rawB) || readBack.ModelID != "model-v2" {
				t.Fatalf("read back = state %s model %s summary %s", readBack.State, readBack.ModelID, readBack.Summary)
			}
			enriched, state, _, err := c.Enrich(ctx, tc.id)
			if err != nil || state != StateSynced || string(enriched) != string(rawB) {
				t.Fatalf("enriched = state %s summary %s (%v)", state, enriched, err)
			}
		})
	}
}

func TestBranchSwitchAndRenameResilience(t *testing.T) {
	dir := t.TempDir()
	base := `package a

func Standalone() int {
	if true { if true { if true { if true { if true { if true { if true { if true { if true { if true { return 1 } } } } } } } } } }
	return 0
}

func Keep() int { return 1 }
`
	c := openTestCache(t)
	idx := buildSync(t, c, dir, map[string]string{"a/a.go": base})
	ctx := context.Background()
	id := "sym:" + testModule + "/a.Standalone"
	if result := upsertSummary(t, c, idx, id, testFuncSummary("standalone")); result.Status != "updated" {
		t.Fatalf("%+v", result)
	}

	buildSync(t, c, dir, map[string]string{"a/a.go": "package a\n\nfunc Keep() int { return 1 }\n"})
	if _, err := c.stateOfForTest(ctx, id); err == nil {
		t.Fatal("removed symbol should be absent from working state")
	}
	idx = buildSync(t, c, dir, map[string]string{"a/a.go": base})
	state, err := c.stateOfForTest(ctx, id)
	if err != nil || state != StateSynced {
		t.Fatalf("restored state = %s (%v)", state, err)
	}
	if _, err := c.stateOfForTest(ctx, id); err != nil {
		t.Fatal(err)
	}
	_ = idx
}

func TestGCAndTouch(t *testing.T) {
	dir := t.TempDir()
	files := map[string]string{"a/a.go": `package a

func Leaf() int {
	if true { if true { if true { if true { if true { if true { if true { if true { if true { if true { return 1 } } } } } } } } } }
	return 0
}
`}
	c := openTestCache(t)
	idx := buildSync(t, c, dir, files)
	ctx := context.Background()
	id := "sym:" + testModule + "/a.Leaf"
	if result := upsertSummary(t, c, idx, id, testFuncSummary("leaf")); result.Status != "updated" {
		t.Fatalf("%+v", result)
	}

	var oldAccess string
	if err := c.db.QueryRow("SELECT last_accessed_at FROM summary_cache").Scan(&oldAccess); err != nil {
		t.Fatal(err)
	}
	time.Sleep(time.Millisecond)
	if _, _, _, err := c.Enrich(ctx, id); err != nil {
		t.Fatal(err)
	}
	if err := c.FlushTouches(ctx); err != nil {
		t.Fatal(err)
	}
	var newAccess string
	if err := c.db.QueryRow("SELECT last_accessed_at FROM summary_cache").Scan(&newAccess); err != nil {
		t.Fatal(err)
	}
	if newAccess == oldAccess {
		t.Fatal("touch did not update last_accessed_at")
	}

	// Editing the body leaves the old content-addressed summary unreferenced.
	files["a/a.go"] = `package a

func Leaf() int {
	if false { if false { if false { if false { if false { if false { if false { if false { if false { if false { return 2 } } } } } } } } } }
	return 1
}
`
	buildSync(t, c, dir, files)
	if err := c.runGCForTest(ctx, time.Now().UTC().Add(time.Hour), 0, 0); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := c.db.QueryRow("SELECT COUNT(*) FROM summary_cache").Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("cache rows after GC = %d", count)
	}
	if err := c.db.QueryRow("SELECT COUNT(*) FROM symbol_history").Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("history rows after GC = %d", count)
	}

	// A referenced entry survives.
	if result := upsertSummary(t, c, idx, id, testFuncSummary("replacement")); result.Status != "updated" {
		// The old index snapshot is intentionally stale; use a fresh context.
		idx2, err := index.BuildWithOptionsContext(context.Background(), dir, index.BuildOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if err := c.Sync(ctx, idx2); err != nil {
			t.Fatal(err)
		}
		if result := upsertSummary(t, c, idx2, id, testFuncSummary("replacement")); result.Status != "updated" {
			t.Fatalf("%+v", result)
		}
	}
	if err := c.runGCForTest(ctx, time.Now().UTC().Add(2*time.Hour), 0, 0); err != nil {
		t.Fatal(err)
	}
	if err := c.db.QueryRow("SELECT COUNT(*) FROM summary_cache").Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("referenced cache rows = %d", count)
	}
}

func TestResolvePath(t *testing.T) {
	isolateCacheHome(t)
	project := t.TempDir()
	writeCacheModule(t, project, map[string]string{})
	path, err := ResolvePathWithOptions(project, "", PathOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if !filepath.IsAbs(path) || filepath.Ext(path) != ".db" {
		t.Fatalf("default path = %q", path)
	}

	t.Setenv("GORAY_DB", ":memory:")
	if path, err := ResolvePathWithOptions(project, "", PathOptions{}); err != nil || path != ":memory:" {
		t.Fatalf("env path = %q (%v)", path, err)
	}
	flagPath := filepath.Join(t.TempDir(), "custom.db")
	if path, err := ResolvePathWithOptions(project, flagPath, PathOptions{}); err != nil || path != flagPath {
		t.Fatalf("flag path = %q (%v), want %q", path, err, flagPath)
	}
}

func TestSchemaPragmas(t *testing.T) {
	c := openTestCache(t)
	for _, tc := range []struct {
		pragma string
		want   int
	}{
		{"PRAGMA foreign_keys", 1},
		{"PRAGMA busy_timeout", 5000},
		{"PRAGMA auto_vacuum", 2},
	} {
		var got int
		if err := c.db.QueryRow(tc.pragma).Scan(&got); err != nil {
			t.Fatal(err)
		}
		if got != tc.want {
			t.Fatalf("%s = %d, want %d", tc.pragma, got, tc.want)
		}
	}
	for _, table := range []string{"working_symbols", "working_edges", "summary_cache", "symbol_history"} {
		var name string
		if err := c.db.QueryRow("SELECT name FROM sqlite_master WHERE type='table' AND name=?", table).Scan(&name); err != nil {
			t.Fatalf("table %s: %v", table, err)
		}
	}
}

func TestRenameAndMoveKeepsCacheHit(t *testing.T) {
	dir := t.TempDir()
	body := `func Standalone() int {
	if true { if true { if true { if true { if true { if true { if true { if true { if true { if true { return 1 } } } } } } } } } }
	return 0
}
`
	c := openTestCache(t)
	idx := buildSync(t, c, dir, map[string]string{"a/a.go": "package a\n\n" + body})
	ctx := context.Background()
	id := "sym:" + testModule + "/a.Standalone"
	if result := upsertSummary(t, c, idx, id, testFuncSummary("standalone")); result.Status != "updated" {
		t.Fatalf("%+v", result)
	}

	buildSync(t, c, dir, map[string]string{
		"a/a.go": "package a\n\nfunc Keep() int { return 1 }\n",
		"b/b.go": "package a\n\n" + strings.Replace(body, "Standalone", "Renamed", 1),
	})
	newID := "sym:" + testModule + "/b.Renamed"
	state, err := c.stateOfForTest(ctx, newID)
	if err != nil || state != StateSynced {
		t.Fatalf("renamed state = %s (%v)", state, err)
	}
}

func TestFilePragmasPersist(t *testing.T) {
	path := filepath.Join(t.TempDir(), "cache.db")
	c, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	var autoVacuum int
	var journal string
	if err := c.db.QueryRow("PRAGMA auto_vacuum").Scan(&autoVacuum); err != nil {
		t.Fatal(err)
	}
	if err := c.db.QueryRow("PRAGMA journal_mode").Scan(&journal); err != nil {
		t.Fatal(err)
	}
	if autoVacuum != 2 || journal != "wal" {
		t.Fatalf("auto_vacuum=%d journal=%s", autoVacuum, journal)
	}
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	c, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	if err := c.db.QueryRow("PRAGMA auto_vacuum").Scan(&autoVacuum); err != nil {
		t.Fatal(err)
	}
	if autoVacuum != 2 {
		t.Fatalf("auto_vacuum after reopen = %d", autoVacuum)
	}
}

func TestLoadErrorsKeepHealthySnapshotAndCache(t *testing.T) {
	dir := t.TempDir()
	files := map[string]string{"a/a.go": `package a

func Leaf() int {
	if true { if true { if true { if true { if true { if true { if true { if true { if true { if true { return 1 } } } } } } } } } }
	return 0
}
`}
	writeCacheModule(t, dir, files)
	c := openTestCache(t)
	store := index.NewStoreWithOptions(dir, nil, index.BuildOptions{})
	ctx := context.Background()
	store.SetBuildHook(func(idx *index.Index) error { return c.Sync(ctx, idx) })
	store.StartContext(context.Background())
	idx, err := store.Wait(ctx)
	if err != nil {
		t.Fatal(err)
	}
	upsertSummary(t, c, idx, "sym:"+testModule+"/a.Leaf", testFuncSummary("leaf"))

	var workingBefore, cacheBefore int
	if err := c.db.QueryRow("SELECT COUNT(*) FROM working_symbols").Scan(&workingBefore); err != nil {
		t.Fatal(err)
	}
	if err := c.db.QueryRow("SELECT COUNT(*) FROM summary_cache").Scan(&cacheBefore); err != nil {
		t.Fatal(err)
	}

	writeCacheModule(t, dir, map[string]string{"a/a.go": "package a\n\nfunc Leaf() int { if\n"})
	if err := store.RebuildContext(context.Background()); err == nil {
		t.Fatal("syntax error rebuild should fail")
	}
	if store.State() != index.StateError {
		t.Fatalf("state = %s", store.State())
	}
	status := store.Status()
	if status.LoadErrors == 0 || len(status.LoadErrorDetails) == 0 {
		t.Fatalf("load errors not reported: %+v", status)
	}
	if _, err := store.Wait(ctx); err != nil {
		t.Fatalf("healthy snapshot was lost: %v", err)
	}
	var workingAfter, cacheAfter int
	if err := c.db.QueryRow("SELECT COUNT(*) FROM working_symbols").Scan(&workingAfter); err != nil {
		t.Fatal(err)
	}
	if err := c.db.QueryRow("SELECT COUNT(*) FROM summary_cache").Scan(&cacheAfter); err != nil {
		t.Fatal(err)
	}
	if workingAfter != workingBefore || cacheAfter != cacheBefore {
		t.Fatalf("state changed on failed rebuild: working %d->%d cache %d->%d", workingBefore, workingAfter, cacheBefore, cacheAfter)
	}

	writeCacheModule(t, dir, files)
	if err := store.RebuildContext(context.Background()); err != nil {
		t.Fatal(err)
	}
	if store.State() != index.StateReady {
		t.Fatalf("recovered state = %s", store.State())
	}
	if err := c.db.QueryRow("SELECT COUNT(*) FROM summary_cache").Scan(&cacheAfter); err != nil {
		t.Fatal(err)
	}
	if cacheAfter != cacheBefore {
		t.Fatalf("cache changed on recovery: %d -> %d", cacheBefore, cacheAfter)
	}
}

func TestGeneratedAndTestFilesExcludedFromStaleAndCoverage(t *testing.T) {
	dir := t.TempDir()
	big := `func %s() int {
	if true { if true { if true { if true { if true { if true { if true { if true { if true { if true { return 1 } } } } } } } } } }
	return 0
}
`
	files := map[string]string{
		"a/a.go":         "package a\n\n" + strings.Replace(big, "%s", "Real", 1),
		"a/generated.go": "// Code generated by tool. DO NOT EDIT.\n\npackage a\n\n" + strings.Replace(big, "%s", "GeneratedBig", 1),
		"a/a_test.go":    "package a\n\n" + strings.Replace(big, "%s", "TestBig", 1),
	}
	c := openTestCache(t)
	buildSync(t, c, dir, files)
	ctx := context.Background()

	stale, err := c.ListStale(ctx, StaleFilter{Limit: 200})
	if err != nil {
		t.Fatal(err)
	}
	for _, item := range stale {
		if strings.HasSuffix(item.ID, ".GeneratedBig") || strings.HasSuffix(item.ID, ".TestBig") {
			t.Fatalf("ineligible symbol in stale list: %s", item.ID)
		}
	}
	coverage, err := c.Coverage(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, group := range coverage.Groups {
		if group.Kind == "func" {
			if group.Eligible != 1 || group.NotEligible != 2 {
				t.Fatalf("func coverage = %+v", group.CoverageCounts)
			}
			return
		}
	}
	t.Fatal("func coverage group not found")
}

func TestSignatureChangeSoftStalesCaller(t *testing.T) {
	dir := t.TempDir()
	files := map[string]string{"a/a.go": `package a

func Leaf() int {
	if true { if true { if true { if true { if true { if true { if true { if true { if true { if true { return 1 } } } } } } } } } }
	return 0
}

func Caller() {
	if true { if true { if true { if true { if true { if true { if true { if true { if true { if true { _ = Leaf() } } } } } } } } } }
}
`}
	c := openTestCache(t)
	idx := buildSync(t, c, dir, files)
	ctx := context.Background()
	leafID := "sym:" + testModule + "/a.Leaf"
	callerID := "sym:" + testModule + "/a.Caller"
	for _, id := range []string{leafID, callerID} {
		if result := upsertSummary(t, c, idx, id, testFuncSummary("cached")); result.Status != "updated" {
			t.Fatalf("%s: %+v", id, result)
		}
	}

	files["a/a.go"] = `package a

func Leaf() string {
	if true { if true { if true { if true { if true { if true { if true { if true { if true { if true { return "x" } } } } } } } } } }
	return ""
}

func Caller() {
	if true { if true { if true { if true { if true { if true { if true { if true { if true { if true { _ = Leaf() } } } } } } } } } }
}
`
	idx = buildSync(t, c, dir, files)
	leafCtx, err := c.SummaryContext(ctx, leafID, idx)
	if err != nil {
		t.Fatal(err)
	}
	callerCtx, err := c.SummaryContext(ctx, callerID, idx)
	if err != nil {
		t.Fatal(err)
	}
	if leafCtx.SyncState != StateHardStale {
		t.Fatalf("leaf state = %s", leafCtx.SyncState)
	}
	if callerCtx.SyncState != StateSoftStale || !callerCtx.DepsChanged {
		t.Fatalf("caller state = %s deps_changed=%v", callerCtx.SyncState, callerCtx.DepsChanged)
	}
	if len(callerCtx.PreviousSummary) == 0 || !slices.Contains(callerCtx.ChangedDependencies, leafID) {
		t.Fatalf("caller baseline/deps = %q %v", callerCtx.PreviousSummary, callerCtx.ChangedDependencies)
	}
}

func TestCrossFileNamedTypeEditInvalidatesPay(t *testing.T) {
	dir := t.TempDir()
	files := map[string]string{
		"a/types.go": "package a\ntype OrderID int64\n",
		"a/pay.go": `package a

func Pay(id OrderID) {
	if true { if true { if true { if true { if true { if true { if true { if true { if true { if true { _ = id } } } } } } } } } }
}
`,
	}
	c := openTestCache(t)
	idx := buildSync(t, c, dir, files)
	ctx := context.Background()
	id := "sym:" + testModule + "/a.Pay"
	if result := upsertSummary(t, c, idx, id, testFuncSummary("pay")); result.Status != "updated" {
		t.Fatalf("%+v", result)
	}
	before := summaryOfID(t, idx, id)

	files["a/types.go"] = "package a\ntype OrderID string\n"
	idx = buildSync(t, c, dir, files)
	after := summaryOfID(t, idx, id)
	if after.ContentHash == before.ContentHash {
		t.Fatal("cross-file named type edit did not invalidate Pay")
	}
	state, err := c.stateOfForTest(ctx, id)
	if err != nil || state != StateHardStale {
		t.Fatalf("Pay state = %s (%v)", state, err)
	}
}

func summaryOfID(t *testing.T, idx *index.Index, id string) *index.SummarySymbol {
	t.Helper()
	sym := idx.Summary.Get(id)
	if sym == nil {
		t.Fatalf("missing summary %s", id)
	}
	return sym
}

func TestStats(t *testing.T) {
	dir := t.TempDir()
	files := map[string]string{"a/a.go": `package a

func Leaf() int {
	if true { if true { if true { if true { if true { if true { if true { if true { if true { if true { return 1 } } } } } } } } } }
	return 0
}
`}
	c := openTestCache(t)
	idx := buildSync(t, c, dir, files)
	id := "sym:" + testModule + "/a.Leaf"
	if result := upsertSummary(t, c, idx, id, testFuncSummary("leaf")); result.Status != "updated" {
		t.Fatalf("%+v", result)
	}
	stats, err := c.Stats(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if stats.CachedSummaries != 1 || stats.RecentSummaries[0].SummaryJSON == "" {
		t.Fatalf("cached summaries = %+v", stats.RecentSummaries)
	}
	if stats.Tables["working_symbols"] == 0 || stats.Tables["symbol_history"] != 1 {
		t.Fatalf("tables = %+v", stats.Tables)
	}
	if stats.SummaryStates["synced"] != 1 {
		t.Fatalf("states = %+v", stats.SummaryStates)
	}
	if stats.CachedSummariesByKind["func"] != 1 {
		t.Fatalf("cached by kind = %+v", stats.CachedSummariesByKind)
	}
}

func TestDefaultPathResolvesSymlinks(t *testing.T) {
	root := t.TempDir()
	realDir := filepath.Join(root, "real")
	if err := os.MkdirAll(realDir, 0o755); err != nil {
		t.Fatal(err)
	}
	writeCacheModule(t, realDir, map[string]string{})
	link := filepath.Join(root, "link")
	if err := os.Symlink(realDir, link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	realPath, err := DefaultPathWithOptions(realDir, PathOptions{})
	if err != nil {
		t.Fatal(err)
	}
	linkPath, err := DefaultPathWithOptions(link, PathOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if realPath != linkPath {
		t.Fatalf("symlink path differs: %s != %s", realPath, linkPath)
	}
	if _, err := DefaultPathWithOptions(filepath.Join(root, "not-created-yet"), PathOptions{}); err == nil {
		t.Fatal("non-existent path should fail instead of falling back")
	}
}

func TestDefaultPathReadableName(t *testing.T) {
	isolateCacheHome(t)

	root := filepath.Join(t.TempDir(), "My Repo_v1.2!!!")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	writeCacheModule(t, root, map[string]string{})

	path, err := DefaultPathWithOptions(root, PathOptions{})
	if err != nil {
		t.Fatal(err)
	}
	name := filepath.Base(path)
	cut := strings.LastIndex(name, "-")
	if cut < 0 || name[:cut] != "my-repo_v1.2" {
		t.Fatalf("cache name = %q", name)
	}
	hashPart := strings.TrimSuffix(name[cut+1:], ".db")
	if len(hashPart) != 12 || !isLowerHex(hashPart) {
		t.Fatalf("hash suffix = %q", hashPart)
	}
	if filepath.Base(filepath.Dir(path)) != "worktrees" {
		t.Fatalf("cache directory = %q", filepath.Dir(path))
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("DefaultPath created a file: %v", err)
	}

	summaryPath, err := DefaultSummaryPathWithOptions(root, PathOptions{})
	if err != nil {
		t.Fatal(err)
	}
	summaryName := filepath.Base(summaryPath)
	cut = strings.LastIndex(summaryName, "-")
	if cut < 0 || summaryName[:cut] != "cachetest" {
		t.Fatalf("summary cache name = %q", summaryName)
	}
	if filepath.Base(filepath.Dir(summaryPath)) != "summaries" {
		t.Fatalf("summary directory = %q", filepath.Dir(summaryPath))
	}
	if _, err := os.Stat(summaryPath); !os.IsNotExist(err) {
		t.Fatalf("DefaultSummaryPath created a file: %v", err)
	}
}

func TestRepoSlug(t *testing.T) {
	long := strings.Repeat("a", 40)
	cases := map[string]string{
		"Simple":           "simple",
		"My Repo":          "my-repo",
		"a  b!!c":          "a-b-c",
		"---":              "module",
		"Repo_Under.Score": "repo_under.score",
		long:               long[:32],
		"Ünicode":          "nicode",
	}
	for input, want := range cases {
		if got := RepoSlug(filepath.Join("/tmp", input)); got != want {
			t.Fatalf("repoSlug(%q) = %q, want %q", input, got, want)
		}
	}
}

func isLowerHex(s string) bool {
	for _, r := range s {
		if (r < '0' || r > '9') && (r < 'a' || r > 'f') {
			return false
		}
	}
	return s != ""
}

func TestEditingTestFileKeepsPackageSynced(t *testing.T) {
	dir := t.TempDir()
	big := "func Leaf() int {\n\tif true { if true { if true { if true { if true { if true { if true { if true { if true { if true { return 1 } } } } } } } } } }\n\treturn 0\n}\n"
	files := map[string]string{
		"a/a.go":      "package a\n\n" + big,
		"a/a_test.go": "package a\n\nfunc TestHelper() int { return 1 }\n",
	}
	c := openTestCache(t)
	idx := buildSync(t, c, dir, files)
	ctx := context.Background()
	pkgID := "pkg:" + testModule + "/a"
	before := summaryOfID(t, idx, pkgID)
	if result := upsertSummary(t, c, idx, pkgID, testArchSummary("package")); result.Status != "updated" {
		t.Fatalf("%+v", result)
	}

	files["a/a_test.go"] = "package a\n\nfunc TestHelper() int { return 2 }\n\nfunc AnotherHelper() {}\n"
	idx = buildSync(t, c, dir, files)
	after := summaryOfID(t, idx, pkgID)
	if after.ContentHash != before.ContentHash {
		t.Fatal("test edit changed production package content hash")
	}
	state, err := c.stateOfForTest(ctx, pkgID)
	if err != nil || state != StateSynced {
		t.Fatalf("package state = %s (%v)", state, err)
	}
}

func TestTestFileLoadErrorsDoNotAbortProduction(t *testing.T) {
	dir := t.TempDir()
	big := "func Leaf() int {\n\tif true { if true { if true { if true { if true { if true { if true { if true { if true { if true { return 1 } } } } } } } } } }\n\treturn 0\n}\n"
	files := map[string]string{
		"a/a.go":      "package a\n\n" + big,
		"a/a_test.go": "package a\n\nfunc TestHelper() int { return 1 }\n",
	}
	writeCacheModule(t, dir, files)
	c := openTestCache(t)
	store := index.NewStoreWithOptions(dir, nil, index.BuildOptions{})
	ctx := context.Background()
	store.SetBuildHook(func(idx *index.Index) error { return c.Sync(ctx, idx) })
	store.StartContext(context.Background())
	if _, err := store.Wait(ctx); err != nil {
		t.Fatal(err)
	}

	// Break only the test package and add a production symbol at the same time.
	files["a/a.go"] = "package a\n\n" + big + "\nfunc Added() int { return 7 }\n"
	files["a/a_test.go"] = "package a\n\nfunc TestBroken() { missingName() }\n"
	writeCacheModule(t, dir, files)
	if err := store.RebuildContext(context.Background()); err != nil {
		t.Fatalf("production rebuild should survive test errors: %v", err)
	}
	if store.State() != index.StateReady {
		t.Fatalf("state = %s", store.State())
	}
	idx, err := store.Wait(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if idx.Symbols["example.com/cachetest/a.Added"] == nil {
		t.Fatal("production symbol update was not published")
	}
	status := store.Status()
	if status.TestLoadErrors == 0 || len(status.TestLoadErrorDetails) == 0 {
		t.Fatalf("test load errors not reported: %+v", status)
	}
	if status.LoadErrors != 0 {
		t.Fatalf("production load errors should be zero: %+v", status)
	}
}

func TestDefaultPathUsesResolvedModuleRoot(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "repo")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	writeCacheModule(t, root, map[string]string{})
	deep := filepath.Join(root, "internal", "cache")
	if err := os.MkdirAll(deep, 0o755); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(deep, "summary.go")
	if err := os.WriteFile(file, []byte("package cache\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	fromRoot, err := DefaultPathWithOptions(root, PathOptions{})
	if err != nil {
		t.Fatal(err)
	}
	for _, input := range []string{deep, file} {
		got, err := DefaultPathWithOptions(input, PathOptions{})
		if err != nil {
			t.Fatalf("DefaultPathWithOptions(%q, PathOptions{}): %v", input, err)
		}
		if got != fromRoot {
			t.Fatalf("DefaultPathWithOptions(%q, PathOptions{}) = %q, want %q", input, got, fromRoot)
		}
	}

	rootLink := filepath.Join(base, "root-link")
	if err := os.Symlink(root, rootLink); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	deepLink := filepath.Join(base, "deep-link")
	if err := os.Symlink(deep, deepLink); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	for _, input := range []string{rootLink, deepLink} {
		got, err := DefaultPathWithOptions(input, PathOptions{})
		if err != nil {
			t.Fatalf("DefaultPathWithOptions(%q, PathOptions{}): %v", input, err)
		}
		if got != fromRoot {
			t.Fatalf("DefaultPathWithOptions(%q, PathOptions{}) = %q, want %q", input, got, fromRoot)
		}
	}
}

func TestDefaultPathNestedModule(t *testing.T) {
	parent := t.TempDir()
	writeCacheModule(t, parent, map[string]string{})
	sub := filepath.Join(parent, "sub")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	writeCacheModule(t, sub, map[string]string{})
	deep := filepath.Join(sub, "internal", "deep")
	if err := os.MkdirAll(deep, 0o755); err != nil {
		t.Fatal(err)
	}

	parentPath, err := DefaultPathWithOptions(parent, PathOptions{})
	if err != nil {
		t.Fatal(err)
	}
	subPath, err := DefaultPathWithOptions(deep, PathOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if parentPath == subPath {
		t.Fatalf("nested module reused parent path: %q", parentPath)
	}
	if !strings.HasPrefix(filepath.Base(subPath), "sub-") {
		t.Fatalf("nested module cache name = %q", filepath.Base(subPath))
	}
}

func TestLookupAllMatchesLookupAndUsesOneQuery(t *testing.T) {
	dir := t.TempDir()
	files := map[string]string{"a/a.go": `package a

type T struct{ A int }

func Caller() int {
	var t T
	if t.A == 1 { return 1 }
	if t.A == 2 { return 2 }
	if t.A == 3 { return 3 }
	if t.A == 4 { return 4 }
	if t.A == 5 { return 5 }
	if t.A == 6 { return 6 }
	if t.A == 7 { return 7 }
	if t.A == 8 { return 8 }
	if t.A == 9 { return 9 }
	if t.A == 10 { return 10 }
	if t.A == 11 { return 11 }
	return 0
}

func Leaf() int {
	if true { if true { if true { if true { if true { if true { if true { if true { if true { if true { return 1 } } } } } } } } } }
	return 0
}
`}
	c := openTestCache(t)
	idx := buildSync(t, c, dir, files)
	ctx := context.Background()
	for _, id := range []string{"sym:" + testModule + "/a.Caller", "sym:" + testModule + "/a.Leaf"} {
		if result := upsertSummary(t, c, idx, id, testFuncSummary("summary for "+id)); result.Status != "updated" {
			t.Fatalf("%s: %+v", id, result)
		}
	}

	// Change T's shape and Leaf's body: T and Leaf become hard-stale while
	// Caller's unchanged self hash makes it soft-stale through its type ref.
	buildSync(t, c, dir, map[string]string{"a/a.go": `package a

type T struct{ A int; B int }

func Caller() int {
	var t T
	if t.A == 1 { return 1 }
	if t.A == 2 { return 2 }
	if t.A == 3 { return 3 }
	if t.A == 4 { return 4 }
	if t.A == 5 { return 5 }
	if t.A == 6 { return 6 }
	if t.A == 7 { return 7 }
	if t.A == 8 { return 8 }
	if t.A == 9 { return 9 }
	if t.A == 10 { return 10 }
	if t.A == 11 { return 11 }
	return 0
}

func Leaf() int {
	if true { if true { if true { if true { if true { if true { if true { if true { if true { if true { return 2 } } } } } } } } } }
	return 0
}
`})

	before := c.QueryCount()
	all, err := c.LookupAll(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if delta := c.QueryCount() - before; delta != 1 {
		t.Fatalf("LookupAll queries = %d, want 1", delta)
	}
	states := map[SyncState]int{}
	for _, sym := range idx.Summary.Symbols {
		want, err := c.lookupForTest(ctx, sym.ID)
		if err != nil {
			t.Fatal(err)
		}
		got, ok := all[sym.ID]
		if !ok {
			t.Fatalf("%s missing from LookupAll", sym.ID)
		}
		if got.State != want.State || got.DepsChanged != want.DepsChanged || got.ModelID != want.ModelID || string(got.Summary) != string(want.Summary) {
			t.Fatalf("%s: LookupAll = %+v, Lookup = %+v", sym.ID, got, want)
		}
		states[got.State]++
	}
	if states[StateSoftStale] == 0 || states[StateHardStale] == 0 || states[StateMissing] == 0 {
		t.Fatalf("fixture states = %v", states)
	}

	before = c.QueryCount()
	for _, sym := range idx.Summary.Symbols {
		if _, err := c.lookupForTest(ctx, sym.ID); err != nil {
			t.Fatal(err)
		}
	}
	if delta := c.QueryCount() - before; delta <= uint64(len(idx.Summary.Symbols)) {
		t.Fatalf("per-symbol queries = %d, want > %d", delta, len(idx.Summary.Symbols))
	}
}
