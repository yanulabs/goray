package cache

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/yanulabs/goray/internal/index"
)

const stalenessFiller = "if true { if true { if true { if true { if true { if true { if true { if true { if true { if true { return nil } } } } } } } } } }"

func behaviorFixture() map[string]string {
	return map[string]string{
		"a/a.go": `package a

func Leaf() error {
	` + stalenessFiller + `
	return nil
}

func Caller() error {
	` + strings.Replace(stalenessFiller, "return nil", "_ = Leaf(); return nil", 1) + `
	return nil
}

func Other() error {
	` + stalenessFiller + `
	return nil
}
`,
	}
}

func behaviorChangedFixture() map[string]string {
	return map[string]string{
		"a/a.go": `package a

import "os"

func Leaf() error {
	` + strings.Replace(stalenessFiller, "return nil", `_ = os.WriteFile("x", []byte("x"), 0o644); return nil`, 1) + `
	return nil
}

func Caller() error {
	` + strings.Replace(stalenessFiller, "return nil", "_ = Leaf(); return nil", 1) + `
	return nil
}

func Other() error {
	` + stalenessFiller + `
	return nil
}
`,
	}
}

func interfaceDispatchFixture() map[string]string {
	return map[string]string{
		"ports/ports.go": `package ports

type Greeter interface { Greet() string }
`,
		"checkout/checkout.go": `package checkout

import "example.com/cachetest/ports"

func Call(g ports.Greeter) string {
	` + strings.Replace(stalenessFiller, "return nil", "return g.Greet()", 1) + `
	return ""
}
`,
		"impl1/impl1.go": `package impl1

type One struct{}

func (One) Greet() string { return "one" }
`,
	}
}

func secondInterfaceImplementationFiles() map[string]string {
	return map[string]string{
		"impl2/impl2.go": `package impl2

type Two struct{}

func (Two) Greet() string { return "two" }
`,
	}
}

func staleReasonByKey(reasons []StaleReason, reason, depID string) (StaleReason, bool) {
	for _, item := range reasons {
		if item.Reason == reason && item.DependencyID == depID {
			return item, true
		}
	}
	return StaleReason{}, false
}

func TestBehaviorChangeMarksCallersSoftStaleWithReason(t *testing.T) {
	dir := t.TempDir()
	files := behaviorFixture()
	c := openTestCache(t)
	idx := buildSync(t, c, dir, files)
	ctx := context.Background()
	leafID := "sym:" + testModule + "/a.Leaf"
	callerID := "sym:" + testModule + "/a.Caller"
	otherID := "sym:" + testModule + "/a.Other"
	for _, id := range []string{leafID, callerID, otherID} {
		if result := upsertSummary(t, c, idx, id, testFuncSummary("cached")); result.Status != "updated" {
			t.Fatalf("%s: %+v", id, result)
		}
	}
	callerBefore := summaryOfID(t, idx, callerID)
	leafBefore := summaryOfID(t, idx, leafID)

	idx = buildSync(t, c, dir, behaviorChangedFixture())
	callerAfter := summaryOfID(t, idx, callerID)
	leafAfter := summaryOfID(t, idx, leafID)
	if leafAfter.SigHash != leafBefore.SigHash {
		t.Fatal("fixture changed Leaf signature")
	}
	if callerAfter.SelfHash != callerBefore.SelfHash || callerAfter.DepHash == callerBefore.DepHash {
		t.Fatalf("caller hashes = self %s->%s dep %s->%s", callerBefore.SelfHash, callerAfter.SelfHash, callerBefore.DepHash, callerAfter.DepHash)
	}

	callerCtx, err := c.SummaryContext(ctx, callerID, idx)
	if err != nil {
		t.Fatal(err)
	}
	if callerCtx.SyncState != StateSoftStale || !callerCtx.DepsChanged || callerCtx.Reason != StaleReasonDepsChanged {
		t.Fatalf("caller context = state %s deps=%v reason=%q", callerCtx.SyncState, callerCtx.DepsChanged, callerCtx.Reason)
	}
	if len(callerCtx.PreviousSummary) == 0 || !slices.Contains(callerCtx.ChangedDependencies, leafID) {
		t.Fatalf("caller baseline/deps = %q %v", callerCtx.PreviousSummary, callerCtx.ChangedDependencies)
	}
	reason, ok := staleReasonByKey(callerCtx.StaleReasons, StaleReasonBehavior, leafID)
	if !ok || reason.Severity != StaleSeverityHigh || reason.DependencyKind != "func" || reason.EdgeKind != "direct" {
		t.Fatalf("caller stale_reasons = %+v", callerCtx.StaleReasons)
	}
	if !strings.Contains(reason.Detail, index.EffectFSIO) {
		t.Fatalf("behavior detail = %q", reason.Detail)
	}
	if _, ok := staleReasonByKey(callerCtx.StaleReasons, StaleReasonSignature, leafID); ok {
		t.Fatalf("behavior-only change reported signature reason: %+v", callerCtx.StaleReasons)
	}

	leafCtx, err := c.SummaryContext(ctx, leafID, idx)
	if err != nil {
		t.Fatal(err)
	}
	if leafCtx.SyncState != StateHardStale {
		t.Fatalf("leaf state = %s", leafCtx.SyncState)
	}
	if reason, ok := staleReasonByKey(leafCtx.StaleReasons, StaleReasonSelfChanged, leafID); !ok || reason.Severity != StaleSeverityHigh {
		t.Fatalf("leaf stale_reasons = %+v", leafCtx.StaleReasons)
	}

	otherCtx, err := c.SummaryContext(ctx, otherID, idx)
	if err != nil {
		t.Fatal(err)
	}
	if otherCtx.SyncState != StateSynced || len(otherCtx.StaleReasons) != 0 {
		t.Fatalf("unrelated symbol context = state %s reasons %+v", otherCtx.SyncState, otherCtx.StaleReasons)
	}
}

func TestBothSelfAndDepsChangedWithoutManifestReportsBothReasons(t *testing.T) {
	dir := t.TempDir()
	c := openTestCache(t)
	ctx := context.Background()
	idx := buildSync(t, c, dir, behaviorFixture())
	callerID := "sym:" + testModule + "/a.Caller"
	if result := upsertSummary(t, c, idx, callerID, testFuncSummary("cached")); result.Status != "updated" {
		t.Fatalf("upsert caller: %+v", result)
	}
	if _, err := c.db.ExecContext(ctx,
		"UPDATE "+c.summaryTable("symbol_history")+" SET last_dep_manifest = '' WHERE symbol_id = ? AND prompt_version = ?",
		callerID, PromptVersion); err != nil {
		t.Fatal(err)
	}
	before := summaryOfID(t, idx, callerID)
	changed := behaviorChangedFixture()
	changed["a/a.go"] = strings.Replace(changed["a/a.go"],
		"_ = Leaf(); return nil", "_ = 1; _ = Leaf(); return nil", 1)
	idx = buildSync(t, c, dir, changed)
	after := summaryOfID(t, idx, callerID)
	if after.SelfHash == before.SelfHash || after.DepHash == before.DepHash {
		t.Fatalf("fixture did not change both hashes: self %s->%s dep %s->%s",
			before.SelfHash, after.SelfHash, before.DepHash, after.DepHash)
	}

	callerCtx, err := c.SummaryContext(ctx, callerID, idx)
	if err != nil {
		t.Fatal(err)
	}
	if callerCtx.SyncState != StateHardStale || !callerCtx.DepsChanged || callerCtx.Reason != StaleReasonSelfChanged {
		t.Fatalf("caller context = state %s deps=%v reason %q", callerCtx.SyncState, callerCtx.DepsChanged, callerCtx.Reason)
	}
	if reason, ok := staleReasonByKey(callerCtx.StaleReasons, StaleReasonSelfChanged, callerID); !ok || reason.Severity != StaleSeverityHigh {
		t.Fatalf("self stale reason missing: %+v", callerCtx.StaleReasons)
	}
	if reason, ok := staleReasonByKey(callerCtx.StaleReasons, StaleReasonDepsChanged, ""); !ok || reason.Severity != StaleSeverityHigh {
		t.Fatalf("deps_changed fallback missing: %+v", callerCtx.StaleReasons)
	}
}

func TestSoftStaleFallbackWhenOnlyLowAdvisoryReasonPresent(t *testing.T) {
	dir := t.TempDir()
	c := openTestCache(t)
	ctx := context.Background()
	idx := buildSync(t, c, dir, interfaceDispatchFixture())
	callerID := "sym:" + testModule + "/checkout.Call"
	ifaceID := "sym:" + testModule + "/ports.Greeter"
	if result := upsertSummary(t, c, idx, callerID, testFuncSummary("cached")); result.Status != "updated" {
		t.Fatalf("upsert caller: %+v", result)
	}
	writeCacheModule(t, dir, secondInterfaceImplementationFiles())
	buildSync(t, c, dir, nil)
	sym, err := c.workingSymbol(ctx, callerID)
	if err != nil {
		t.Fatal(err)
	}
	_, depsFlag, reasons := c.staleDetails(ctx, sym, StateSoftStale)
	if depsFlag {
		t.Fatalf("depsFlag = true without a dep hash change")
	}
	if reason, ok := staleReasonByKey(reasons, StaleReasonImplementationSet, ifaceID); !ok || reason.Severity != StaleSeverityLow {
		t.Fatalf("low implementation_set reason missing: %+v", reasons)
	}
	if reason, ok := staleReasonByKey(reasons, StaleReasonDepsChanged, ""); !ok || reason.Severity != StaleSeverityHigh {
		t.Fatalf("high deps_changed fallback missing with only low reasons: %+v", reasons)
	}
}

func TestAdvisoryReasonsIgnoreHistoryFromOtherSnapshot(t *testing.T) {
	dir := t.TempDir()
	c := openTestCache(t)
	ctx := context.Background()
	idx := buildSync(t, c, dir, interfaceDispatchFixture())
	callerID := "sym:" + testModule + "/checkout.Call"
	if result := upsertSummary(t, c, idx, callerID, testFuncSummary("cached")); result.Status != "updated" {
		t.Fatalf("upsert caller: %+v", result)
	}
	writeCacheModule(t, dir, secondInterfaceImplementationFiles())
	idx = buildSync(t, c, dir, nil)

	before, err := c.SummaryContext(ctx, callerID, idx)
	if err != nil {
		t.Fatal(err)
	}
	if before.SyncState != StateSynced || len(before.StaleReasons) != 1 ||
		before.StaleReasons[0].Reason != StaleReasonImplementationSet {
		t.Fatalf("baseline context = state %s reasons %+v", before.SyncState, before.StaleReasons)
	}

	if _, err := c.db.ExecContext(ctx,
		"UPDATE "+c.summaryTable("symbol_history")+" SET last_self_hash = ?, last_dep_hash = ? WHERE symbol_id = ? AND prompt_version = ?",
		"other-branch-self", "other-branch-dep", callerID, PromptVersion); err != nil {
		t.Fatal(err)
	}
	after, err := c.SummaryContext(ctx, callerID, idx)
	if err != nil {
		t.Fatal(err)
	}
	if after.SyncState != StateSynced || len(after.StaleReasons) != 0 {
		t.Fatalf("other-snapshot context = state %s reasons %+v", after.SyncState, after.StaleReasons)
	}
}

func TestSignatureChangeStaleReason(t *testing.T) {
	dir := t.TempDir()
	files := map[string]string{"a/a.go": `package a

func Leaf() int {
	` + strings.Replace(stalenessFiller, "return nil", "return 1", 1) + `
	return 0
}

func Caller() {
	` + strings.Replace(stalenessFiller, "return nil", "_ = Leaf()", 1) + `
}
`}
	c := openTestCache(t)
	idx := buildSync(t, c, dir, files)
	ctx := context.Background()
	callerID := "sym:" + testModule + "/a.Caller"
	leafID := "sym:" + testModule + "/a.Leaf"
	if result := upsertSummary(t, c, idx, callerID, testFuncSummary("cached")); result.Status != "updated" {
		t.Fatalf("%+v", result)
	}
	files["a/a.go"] = strings.Replace(files["a/a.go"], "func Leaf() int {", "func Leaf() string {", 1)
	files["a/a.go"] = strings.Replace(files["a/a.go"], "return 1", `return "one"`, 1)
	files["a/a.go"] = strings.Replace(files["a/a.go"], "return 0", `return ""`, 1)
	idx = buildSync(t, c, dir, files)
	callerCtx, err := c.SummaryContext(ctx, callerID, idx)
	if err != nil {
		t.Fatal(err)
	}
	if callerCtx.SyncState != StateSoftStale || callerCtx.Reason != StaleReasonDepsChanged {
		t.Fatalf("caller context = state %s reason %q", callerCtx.SyncState, callerCtx.Reason)
	}
	if reason, ok := staleReasonByKey(callerCtx.StaleReasons, StaleReasonSignature, leafID); !ok || reason.Severity != StaleSeverityHigh {
		t.Fatalf("signature stale_reasons = %+v", callerCtx.StaleReasons)
	}
	if _, ok := staleReasonByKey(callerCtx.StaleReasons, StaleReasonBehavior, leafID); ok {
		t.Fatalf("signature-only change reported behavior reason: %+v", callerCtx.StaleReasons)
	}
}

func TestInterfaceImplementationChangeReportsLowSeverityWithoutStaleness(t *testing.T) {
	dir := t.TempDir()
	base := map[string]string{
		"ports/ports.go": `package ports

type Greeter interface { Greet() string }
`,
		"checkout/checkout.go": `package checkout

import "example.com/cachetest/ports"

func Call(g ports.Greeter) string {
	` + strings.Replace(stalenessFiller, "return nil", "return g.Greet()", 1) + `
	return ""
}
`,
		"impl1/impl1.go": `package impl1

type One struct{}

func (One) Greet() string { return "one" }
`,
	}
	c := openTestCache(t)
	idx := buildSync(t, c, dir, base)
	ctx := context.Background()
	callerID := "sym:" + testModule + "/checkout.Call"
	ifaceID := "sym:" + testModule + "/ports.Greeter"
	if result := upsertSummary(t, c, idx, callerID, testFuncSummary("cached")); result.Status != "updated" {
		t.Fatalf("%+v", result)
	}
	before := summaryOfID(t, idx, callerID)

	writeCacheModule(t, dir, map[string]string{
		"impl2/impl2.go": `package impl2

type Two struct{}

func (Two) Greet() string { return "two" }
`,
	})
	idx = buildSync(t, c, dir, nil)
	afterAdd := summaryOfID(t, idx, callerID)
	if afterAdd.DepHash != before.DepHash || afterAdd.ContentHash != before.ContentHash {
		t.Fatal("adding an implementation changed the caller hash")
	}
	callerCtx, err := c.SummaryContext(ctx, callerID, idx)
	if err != nil {
		t.Fatal(err)
	}
	if callerCtx.SyncState != StateSynced || callerCtx.DepsChanged {
		t.Fatalf("caller state = %s deps_changed=%v", callerCtx.SyncState, callerCtx.DepsChanged)
	}
	if len(callerCtx.StaleReasons) != 1 {
		t.Fatalf("stale_reasons = %+v", callerCtx.StaleReasons)
	}
	reason := callerCtx.StaleReasons[0]
	if reason.Reason != StaleReasonImplementationSet || reason.Severity != StaleSeverityLow ||
		reason.DependencyID != ifaceID || reason.DependencyKind != "interface" ||
		reason.EdgeKind != "interface_dispatch" || reason.Member != "Greet" {
		t.Fatalf("implementation reason = %+v", reason)
	}

	// Re-upserting at the unchanged hashes snapshots the new implementation set.
	if result := upsertSummary(t, c, idx, callerID, testFuncSummary("cached")); result.Status != "updated" {
		t.Fatalf("%+v", result)
	}
	if err := os.Remove(filepath.Join(dir, "impl2", "impl2.go")); err != nil {
		t.Fatal(err)
	}
	idx = buildSync(t, c, dir, nil)
	callerCtx, err = c.SummaryContext(ctx, callerID, idx)
	if err != nil {
		t.Fatal(err)
	}
	if callerCtx.SyncState != StateSynced || len(callerCtx.StaleReasons) != 1 {
		t.Fatalf("removed impl context = state %s reasons %+v", callerCtx.SyncState, callerCtx.StaleReasons)
	}
	reason = callerCtx.StaleReasons[0]
	if reason.Reason != StaleReasonImplementationSet || reason.Severity != StaleSeverityLow || reason.DependencyID != ifaceID {
		t.Fatalf("removal reason = %+v", reason)
	}
}

func TestLegacyManifestFallsBackToGenericStaleReason(t *testing.T) {
	dir := t.TempDir()
	c := openTestCache(t)
	idx := buildSync(t, c, dir, behaviorFixture())
	ctx := context.Background()
	callerID := "sym:" + testModule + "/a.Caller"
	if result := upsertSummary(t, c, idx, callerID, testFuncSummary("cached")); result.Status != "updated" {
		t.Fatalf("%+v", result)
	}
	if _, err := c.db.ExecContext(ctx,
		"UPDATE "+c.summaryTable("symbol_history")+" SET last_dep_manifest = '' WHERE symbol_id = ? AND prompt_version = ?",
		callerID, PromptVersion); err != nil {
		t.Fatal(err)
	}
	idx = buildSync(t, c, dir, behaviorChangedFixture())
	callerCtx, err := c.SummaryContext(ctx, callerID, idx)
	if err != nil {
		t.Fatal(err)
	}
	if callerCtx.SyncState != StateSoftStale || len(callerCtx.StaleReasons) != 1 {
		t.Fatalf("legacy context = state %s reasons %+v", callerCtx.SyncState, callerCtx.StaleReasons)
	}
	if callerCtx.StaleReasons[0].Reason != StaleReasonDepsChanged || callerCtx.StaleReasons[0].Severity != StaleSeverityHigh {
		t.Fatalf("legacy reason = %+v", callerCtx.StaleReasons[0])
	}
}

func TestExportImportPreservesManifestForStaleReasons(t *testing.T) {
	dir := t.TempDir()
	files := behaviorFixture()
	source := openTestCache(t)
	idx := buildSync(t, source, dir, files)
	ctx := context.Background()
	callerID := "sym:" + testModule + "/a.Caller"
	if result := upsertSummary(t, source, idx, callerID, testFuncSummary("cached")); result.Status != "updated" {
		t.Fatalf("%+v", result)
	}
	var exported bytes.Buffer
	if _, err := source.ExportSummaries(ctx, &exported); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(exported.String(), `"dep_manifest"`) {
		t.Fatalf("export missing dep_manifest:\n%s", exported.String())
	}

	target := openTestCache(t)
	buildSync(t, target, dir, files)
	summary, err := target.ImportSummaries(ctx, bytes.NewReader(exported.Bytes()), ImportOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if summary.Inserted != 1 || summary.Failed != 0 || summary.Skipped != 0 {
		t.Fatalf("import summary = %+v", summary)
	}
	idx = buildSync(t, target, dir, behaviorChangedFixture())
	callerCtx, err := target.SummaryContext(ctx, callerID, idx)
	if err != nil {
		t.Fatal(err)
	}
	if callerCtx.SyncState != StateSoftStale {
		t.Fatalf("imported caller state = %s", callerCtx.SyncState)
	}
	if reason, ok := staleReasonByKey(callerCtx.StaleReasons, StaleReasonBehavior, "sym:"+testModule+"/a.Leaf"); !ok || reason.Severity != StaleSeverityHigh {
		t.Fatalf("imported stale_reasons = %+v", callerCtx.StaleReasons)
	}
}

func TestPromptVersionBumpIgnoresLegacyCacheRows(t *testing.T) {
	if PromptVersion != "v3" {
		t.Fatalf("PromptVersion = %q, want v3 for behavior/dispatch hashing", PromptVersion)
	}
	dir := t.TempDir()
	c := openTestCache(t)
	idx := buildSync(t, c, dir, behaviorFixture())
	ctx := context.Background()
	callerID := "sym:" + testModule + "/a.Caller"
	sym := summaryOfID(t, idx, callerID)
	legacySummary := `{"intent":"legacy","side_effects":["none"],"invariants":[]}`
	now := "2026-01-01T00:00:00Z"
	if _, err := c.db.ExecContext(ctx, `
INSERT INTO summary_cache (content_hash, prompt_version, self_hash, dep_hash, kind, model_id, summary_json, created_at, last_accessed_at)
VALUES (?, 'v2', ?, ?, 'func', 'legacy-model', ?, ?, ?)`,
		sym.ContentHash, sym.SelfHash, sym.DepHash, legacySummary, now, now); err != nil {
		t.Fatal(err)
	}
	if _, err := c.db.ExecContext(ctx, `
INSERT INTO symbol_history (symbol_id, prompt_version, last_content_hash, last_self_hash, last_dep_hash, last_dep_manifest, updated_at)
VALUES (?, 'v2', ?, ?, ?, ?, ?)`,
		callerID, sym.ContentHash, sym.SelfHash, sym.DepHash, sym.DepManifest, now); err != nil {
		t.Fatal(err)
	}
	state, err := c.stateOfForTest(ctx, callerID)
	if err != nil {
		t.Fatal(err)
	}
	if state != StateMissing {
		t.Fatalf("legacy v2 row classified as %s, want missing", state)
	}
	cached, err := c.lookupForTest(ctx, callerID)
	if err != nil {
		t.Fatal(err)
	}
	if cached.State != StateMissing || len(cached.Summary) != 0 {
		t.Fatalf("legacy v2 summary reused: %+v", cached)
	}

	var exported bytes.Buffer
	if _, err := c.ExportSummaries(ctx, &exported); err != nil {
		t.Fatal(err)
	}
	record := decodeRecord(t, strings.TrimSpace(exported.String()))
	if record.PromptVersion != "v2" {
		t.Fatalf("exported legacy record prompt = %q", record.PromptVersion)
	}
	fresh := openTestCache(t)
	result, err := fresh.ImportSummaries(ctx, strings.NewReader(encodeRecord(t, record)), ImportOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if result.Skipped != 1 || result.Results[0].Status != "prompt_version_mismatch" {
		t.Fatalf("legacy import result = %+v", result)
	}
}

func TestManifestColumnsExistAndAreValidJSON(t *testing.T) {
	dir := t.TempDir()
	c := openTestCache(t)
	idx := buildSync(t, c, dir, behaviorFixture())
	_ = idx
	var manifest sql.NullString
	if err := c.db.QueryRow("SELECT dep_manifest FROM working_symbols WHERE id = ?",
		"sym:"+testModule+"/a.Caller").Scan(&manifest); err != nil {
		t.Fatal(err)
	}
	if !manifest.Valid || manifest.String == "" {
		t.Fatalf("new working row manifest = %+v", manifest)
	}
	var column string
	if err := c.db.QueryRow("SELECT name FROM pragma_table_info('symbol_history') WHERE name = 'last_dep_manifest'").Scan(&column); err != nil {
		t.Fatal(err)
	}
	if column != "last_dep_manifest" {
		t.Fatalf("history manifest column = %q", column)
	}
	var jsonValid int
	if err := c.db.QueryRow("SELECT json_valid(dep_manifest) FROM working_symbols WHERE id = ?",
		"sym:"+testModule+"/a.Caller").Scan(&jsonValid); err != nil {
		t.Fatal(err)
	}
	if jsonValid != 1 {
		t.Fatal("working symbol dep_manifest is not valid JSON")
	}
	var payload []index.SummaryDependency
	if err := json.Unmarshal([]byte(manifest.String), &payload); err != nil {
		t.Fatal(err)
	}
}
