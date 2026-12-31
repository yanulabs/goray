package cache

import (
	"bytes"
	"context"
	"encoding/json"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/yanulabs/goray/internal/index"
)

type transferFixture struct {
	rootPath    string
	workPath    string
	summaryPath string
	exported    []byte
	ids         []string
	lookups     map[string]Cached
	coverage    Coverage
}

func newTransferFixture(t *testing.T) *transferFixture {
	t.Helper()
	root := t.TempDir()
	stable := strings.ReplaceAll(bigFunc("Stable", "int"), "return 0", "return 3")
	writeCacheModule(t, root, map[string]string{
		"a/a.go": "package a\n\n" + bigFunc("Work", "int") + "\n" +
			bigCaller("Caller") + "\n" + stable,
	})
	dir := t.TempDir()
	workPath := filepath.Join(dir, "working.db")
	summaryPath := filepath.Join(dir, "summary.db")
	store, err := OpenSplit(workPath, summaryPath)
	if err != nil {
		t.Fatal(err)
	}
	idx, err := index.BuildWithOptionsContext(context.Background(), root, index.BuildOptions{})
	if err != nil {
		_ = store.Close()
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := store.Sync(ctx, idx); err != nil {
		_ = store.Close()
		t.Fatal(err)
	}
	ids := []string{
		"mod:a",
		"pkg:" + testModule + "/a",
		"sym:" + testModule + "/a.Work",
		"sym:" + testModule + "/a.Caller",
		"sym:" + testModule + "/a.Stable",
	}
	for _, id := range ids {
		var summary any = testFuncSummary("summary for " + id)
		if strings.HasPrefix(id, "mod:") || strings.HasPrefix(id, "pkg:") {
			summary = testArchSummary("summary for " + id)
		}
		if result := upsertSummary(t, store, idx, id, summary); result.Status != "updated" {
			_ = store.Close()
			t.Fatalf("upsert %s: %+v", id, result)
		}
	}

	var exported bytes.Buffer
	if _, err := store.ExportSummaries(ctx, &exported); err != nil {
		_ = store.Close()
		t.Fatal(err)
	}
	lookups := make(map[string]Cached, len(ids))
	for _, id := range ids {
		cached, err := store.lookupForTest(ctx, id)
		if err != nil {
			_ = store.Close()
			t.Fatal(err)
		}
		lookups[id] = cached
	}
	coverage, err := store.Coverage(ctx, "")
	if err != nil {
		_ = store.Close()
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	return &transferFixture{
		rootPath: root, workPath: workPath, summaryPath: summaryPath,
		exported: exported.Bytes(), ids: ids, lookups: lookups, coverage: coverage,
	}
}

func decodeRecord(t *testing.T, line string) SummaryRecord {
	t.Helper()
	var record SummaryRecord
	if err := json.Unmarshal([]byte(line), &record); err != nil {
		t.Fatal(err)
	}
	return record
}

func encodeRecord(t *testing.T, record SummaryRecord) string {
	t.Helper()
	raw, err := json.Marshal(record)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func TestExportImportRoundTrip(t *testing.T) {
	fixture := newTransferFixture(t)
	ctx := context.Background()

	lines := strings.Split(strings.TrimSpace(string(fixture.exported)), "\n")
	if len(lines) != len(fixture.ids) {
		t.Fatalf("exported lines = %d, want %d\n%s", len(lines), len(fixture.ids), fixture.exported)
	}
	previous := ""
	for _, line := range lines {
		var record SummaryRecord
		if err := json.Unmarshal([]byte(line), &record); err != nil {
			t.Fatalf("decode export line: %v\n%s", err, line)
		}
		if strings.Contains(line, "created_at") || strings.Contains(line, "last_accessed_at") {
			t.Fatalf("export contains timestamp metadata: %s", line)
		}
		if record.SymbolID < previous {
			t.Fatalf("export is not sorted: %q before %q", record.SymbolID, previous)
		}
		previous = record.SymbolID
	}

	store, err := OpenSplit(fixture.workPath, filepath.Join(t.TempDir(), "imported.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()
	summary, err := store.ImportSummaries(ctx, bytes.NewReader(fixture.exported), ImportOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if summary.Total != len(fixture.ids) || summary.Inserted != len(fixture.ids) || summary.Failed != 0 || summary.Skipped != 0 {
		t.Fatalf("import summary = %+v", summary)
	}
	for _, id := range fixture.ids {
		got, err := store.lookupForTest(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(got, fixture.lookups[id]) {
			t.Fatalf("%s lookup = %+v, want %+v", id, got, fixture.lookups[id])
		}
	}
	coverage, err := store.Coverage(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(coverage, fixture.coverage) {
		t.Fatalf("coverage = %+v, want %+v", coverage, fixture.coverage)
	}

	var reexported bytes.Buffer
	if _, err := store.ExportSummaries(ctx, &reexported); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(reexported.Bytes(), fixture.exported) {
		t.Fatalf("re-export differs:\n-- got --\n%s\n-- want --\n%s", reexported.Bytes(), fixture.exported)
	}
}

func TestImportSkipsStaleHashesUnlessAll(t *testing.T) {
	fixture := newTransferFixture(t)
	ctx := context.Background()

	// Change a leaf function with no callees so only its own content hash and
	// the package/module rollups change.
	stable := strings.ReplaceAll(bigFunc("Stable", "int"), "return 0", "return 2")
	writeCacheModule(t, fixture.rootPath, map[string]string{
		"a/a.go": "package a\n\n" + bigFunc("Work", "int") + "\n" +
			bigCaller("Caller") + "\n" + stable,
	})
	idx, err := index.BuildWithOptionsContext(context.Background(), fixture.rootPath, index.BuildOptions{})
	if err != nil {
		t.Fatal(err)
	}
	current, err := OpenSplit(fixture.workPath, filepath.Join(t.TempDir(), "current.db"))
	if err != nil {
		t.Fatal(err)
	}
	if err := current.Sync(ctx, idx); err != nil {
		_ = current.Close()
		t.Fatal(err)
	}
	if err := current.Close(); err != nil {
		t.Fatal(err)
	}

	store, err := OpenSplit(fixture.workPath, filepath.Join(t.TempDir(), "stale.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()
	summary, err := store.ImportSummaries(ctx, bytes.NewReader(fixture.exported), ImportOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if summary.Inserted != 2 || summary.Skipped != 3 || summary.Failed != 0 {
		t.Fatalf("default import summary = %+v", summary)
	}
	stableID := "sym:" + testModule + "/a.Stable"
	cached, err := store.lookupForTest(ctx, stableID)
	if err != nil {
		t.Fatal(err)
	}
	if cached.State != StateMissing || cached.Summary != nil {
		t.Fatalf("stale Stable imported without --all: %+v", cached)
	}
	workCached, err := store.lookupForTest(ctx, "sym:"+testModule+"/a.Work")
	if err != nil {
		t.Fatal(err)
	}
	if workCached.State != StateSynced {
		t.Fatalf("unchanged Work state = %s", workCached.State)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}

	allStore, err := OpenSplit(fixture.workPath, filepath.Join(t.TempDir(), "all.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = allStore.Close() }()
	allSummary, err := allStore.ImportSummaries(ctx, bytes.NewReader(fixture.exported), ImportOptions{All: true})
	if err != nil {
		t.Fatal(err)
	}
	if allSummary.Inserted != len(fixture.ids) || allSummary.Skipped != 0 || allSummary.Failed != 0 {
		t.Fatalf("--all import summary = %+v", allSummary)
	}
	staleCached, err := allStore.lookupForTest(ctx, stableID)
	if err != nil {
		t.Fatal(err)
	}
	if staleCached.State != StateHardStale || len(staleCached.Summary) == 0 {
		t.Fatalf("--all Stable lookup = state %s summary %s", staleCached.State, staleCached.Summary)
	}
}

func TestImportClearsStaleDepManifestWhenDepHashChanges(t *testing.T) {
	dir := t.TempDir()
	c := openTestCache(t)
	ctx := context.Background()
	idx := buildSync(t, c, dir, behaviorFixture())
	callerID := "sym:" + testModule + "/a.Caller"
	if result := upsertSummary(t, c, idx, callerID, testFuncSummary("cached")); result.Status != "updated" {
		t.Fatalf("upsert caller: %+v", result)
	}
	sym := summaryOfID(t, idx, callerID)
	var oldDepHash, oldManifest string
	if err := c.db.QueryRowContext(ctx,
		"SELECT last_dep_hash, last_dep_manifest FROM "+c.summaryTable("symbol_history")+" WHERE symbol_id = ? AND prompt_version = ?",
		callerID, PromptVersion).Scan(&oldDepHash, &oldManifest); err != nil {
		t.Fatal(err)
	}
	if oldDepHash != sym.DepHash || strings.TrimSpace(oldManifest) == "" {
		t.Fatalf("initial history = dep %q manifest %q, want dep %q and non-empty manifest", oldDepHash, oldManifest, sym.DepHash)
	}
	summaryJSON, err := json.Marshal(testFuncSummary("imported"))
	if err != nil {
		t.Fatal(err)
	}
	recordLine := func(contentHash, depHash string, manifest json.RawMessage) string {
		return encodeRecord(t, SummaryRecord{
			SymbolID: callerID, ContentHash: contentHash, SelfHash: sym.SelfHash, DepHash: depHash,
			DepManifest: manifest, Kind: "func", PromptVersion: PromptVersion, ModelID: "test",
			Summary: json.RawMessage(summaryJSON),
		})
	}
	importOne := func(line string) {
		t.Helper()
		result, err := c.ImportSummaries(ctx, strings.NewReader(line), ImportOptions{All: true})
		if err != nil {
			t.Fatal(err)
		}
		if result.Inserted != 1 || result.Skipped != 0 || result.Failed != 0 {
			t.Fatalf("import result = %+v", result)
		}
	}
	history := func() (string, string) {
		t.Helper()
		var depHash, manifest string
		if err := c.db.QueryRowContext(ctx,
			"SELECT last_dep_hash, last_dep_manifest FROM "+c.summaryTable("symbol_history")+" WHERE symbol_id = ? AND prompt_version = ?",
			callerID, PromptVersion).Scan(&depHash, &manifest); err != nil {
			t.Fatal(err)
		}
		return depHash, manifest
	}

	// A manifest-less record with the same dep hash keeps the prior manifest.
	importOne(recordLine("import-same-dep", oldDepHash, nil))
	if depHash, manifest := history(); depHash != oldDepHash || manifest != oldManifest {
		t.Fatalf("same-dep history = dep %q manifest %q, want dep %q manifest %q", depHash, manifest, oldDepHash, oldManifest)
	}

	// A manifest-less record with a new dep hash must not inherit the old manifest.
	importOne(recordLine("import-new-dep", "different-dep", nil))
	if depHash, manifest := history(); depHash != "different-dep" || manifest != "" {
		t.Fatalf("new-dep history = dep %q manifest %q, want dep %q manifest empty", depHash, manifest, "different-dep")
	}

	// A non-empty incoming manifest still replaces the stored one.
	importOne(recordLine("import-new-manifest", "third-dep", json.RawMessage(`[]`)))
	if depHash, manifest := history(); depHash != "third-dep" || manifest != "[]" {
		t.Fatalf("new-manifest history = dep %q manifest %q, want dep %q manifest []", depHash, manifest, "third-dep")
	}
}

func TestImportReportsInvalidLinesAndContinues(t *testing.T) {
	fixture := newTransferFixture(t)
	ctx := context.Background()
	lines := strings.Split(strings.TrimSpace(string(fixture.exported)), "\n")

	hashMismatch := decodeRecord(t, lines[1])
	hashMismatch.SelfHash = "wrong"
	promptMismatch := decodeRecord(t, lines[2])
	promptMismatch.PromptVersion = "v1"
	invalidSummary := decodeRecord(t, lines[3])
	invalidSummary.Summary = json.RawMessage(`{"side_effects":["none"],"invariants":[]}`)

	input := strings.Join([]string{
		lines[0],
		"not-json",
		encodeRecord(t, hashMismatch),
		encodeRecord(t, promptMismatch),
		encodeRecord(t, invalidSummary),
		"{}",
	}, "\n") + "\n"

	store, err := OpenSplit(fixture.workPath, filepath.Join(t.TempDir(), "invalid.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()
	summary, err := store.ImportSummaries(ctx, strings.NewReader(input), ImportOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if summary.Total != 6 || summary.Inserted != 1 || summary.Skipped != 2 || summary.Failed != 3 {
		t.Fatalf("import summary = %+v", summary)
	}
	wantStatuses := []string{"inserted", "invalid_json", "hash_mismatch", "prompt_version_mismatch", "validation_error", "validation_error"}
	for i, want := range wantStatuses {
		result := summary.Results[i]
		if result.Status != want {
			t.Fatalf("line %d status = %q, want %q (%+v)", result.Line, result.Status, want, result)
		}
		if result.Line != i+1 {
			t.Fatalf("result %d line = %d", i, result.Line)
		}
		if want != "inserted" && result.Error == "" {
			t.Fatalf("line %d missing error: %+v", result.Line, result)
		}
	}

	// A second pass is idempotent for the valid record.
	again, err := store.ImportSummaries(ctx, strings.NewReader(input), ImportOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if again.Inserted != 0 || again.Unchanged != 1 || again.Skipped != 2 || again.Failed != 3 {
		t.Fatalf("second import summary = %+v", again)
	}
}

func TestImportSkipsConflictingSummary(t *testing.T) {
	fixture := newTransferFixture(t)
	ctx := context.Background()
	store, err := OpenSplit(fixture.workPath, filepath.Join(t.TempDir(), "conflict.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()
	if _, err := store.ImportSummaries(ctx, bytes.NewReader(fixture.exported), ImportOptions{}); err != nil {
		t.Fatal(err)
	}

	lines := strings.Split(strings.TrimSpace(string(fixture.exported)), "\n")
	record := decodeRecord(t, lines[0])
	raw, err := json.Marshal(testArchSummary("different payload"))
	if err != nil {
		t.Fatal(err)
	}
	record.Summary = raw
	summary, err := store.ImportSummaries(ctx, strings.NewReader(encodeRecord(t, record)), ImportOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if summary.Total != 1 || summary.Skipped != 1 || summary.Inserted != 0 {
		t.Fatalf("conflict summary = %+v", summary)
	}
	if summary.Results[0].Status != "conflict" || summary.Results[0].Error == "" {
		t.Fatalf("conflict result = %+v", summary.Results[0])
	}
}

func TestImportRequiresAllForUnboundRecords(t *testing.T) {
	c := openTestCache(t)
	ctx := context.Background()
	record := SummaryRecord{
		ContentHash: "orphan-content", SelfHash: "orphan-self", DepHash: "orphan-dep",
		Kind: "func", PromptVersion: PromptVersion, ModelID: "test",
		Summary: json.RawMessage(`{"intent":"orphan","side_effects":["none"],"invariants":[]}`),
	}
	input := encodeRecord(t, record)
	summary, err := c.ImportSummaries(ctx, strings.NewReader(input), ImportOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if summary.Skipped != 1 || summary.Results[0].Status != "unbound" {
		t.Fatalf("default unbound import = %+v", summary)
	}
	allSummary, err := c.ImportSummaries(ctx, strings.NewReader(input), ImportOptions{All: true})
	if err != nil {
		t.Fatal(err)
	}
	if allSummary.Inserted != 1 || allSummary.Failed != 0 {
		t.Fatalf("--all unbound import = %+v", allSummary)
	}
}

func TestSummaryValidationAllowsAdditiveSchema(t *testing.T) {
	dir := t.TempDir()
	files := map[string]string{"a/a.go": "package a\n\n" + bigFunc("Work", "int")}
	c := openTestCache(t)
	idx := buildSync(t, c, dir, files)
	ctx := context.Background()
	id := "sym:" + testModule + "/a.Work"
	sc, err := c.SummaryContext(ctx, id, idx)
	if err != nil {
		t.Fatal(err)
	}

	originalValues := sideEffectValues
	sideEffectValues = append(append([]string{}, originalValues...), "future_effect")
	sideEffectEnum["future_effect"] = true
	t.Cleanup(func() {
		sideEffectValues = originalValues
		delete(sideEffectEnum, "future_effect")
	})

	raw := json.RawMessage(`{"intent":"additive","side_effects":["future_effect"],"invariants":[],"future_optional":{"note":"ignored"}}`)
	results, err := c.UpsertSummaries(ctx, []SummaryInput{{
		SymbolID: id, Summary: raw,
		ExpectedSelfHash: sc.SelfHash, ExpectedDepHash: sc.DepHash,
	}})
	if err != nil || results[0].Status != "updated" {
		t.Fatalf("additive summary upsert = %+v (%v)", results, err)
	}
	cached, err := c.lookupForTest(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(cached.Summary), `"future_optional"`) {
		t.Fatalf("optional field was not preserved: %s", cached.Summary)
	}

	schema := SummarySchema("func")
	properties := schema["properties"].(map[string]any)
	sideEffects := properties["side_effects"].(map[string]any)
	items := sideEffects["items"].(map[string]any)
	enum := items["enum"].([]string)
	if !reflect.DeepEqual(enum, sideEffectValues) {
		t.Fatalf("schema enum = %v, registry = %v", enum, sideEffectValues)
	}
}
