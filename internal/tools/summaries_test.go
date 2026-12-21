package tools

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/yanulabs/goray/internal/cache"
	"github.com/yanulabs/goray/internal/index"
	"github.com/yanulabs/goray/internal/render"
)

type batchIndexer struct{}

func (batchIndexer) Wait(context.Context) (*index.Index, error) { return &index.Index{}, nil }
func (batchIndexer) Status() index.Status {
	return index.Status{IndexState: index.StateReady}
}
func (batchIndexer) Diagnostics() []index.Diagnostic { return nil }
func (batchIndexer) Root() string                    { return "." }
func (batchIndexer) RebuildContext(context.Context) error {
	return nil
}

type batchSummaries struct{ sourceSize int }

func (batchSummaries) Enrich(context.Context, string) (json.RawMessage, cache.SyncState, bool, error) {
	return nil, cache.StateMissing, false, nil
}
func (batchSummaries) ListStale(context.Context, cache.StaleFilter) ([]cache.StaleSymbol, error) {
	return nil, nil
}
func (b batchSummaries) SummaryContext(_ context.Context, id string, _ *index.Index) (cache.SummaryContext, error) {
	return cache.SummaryContext{
		Symbol:    cache.WorkingSymbol{ID: id, Kind: "func"},
		SyncState: cache.StateMissing,
		Source:    strings.Repeat("x", b.sourceSize),
		Schema:    cache.SummarySchema("func"),
	}, nil
}
func (batchSummaries) UpsertSummaries(context.Context, []cache.SummaryInput) ([]cache.UpsertResult, error) {
	return nil, nil
}
func (batchSummaries) Coverage(context.Context, string) (cache.Coverage, error) {
	return cache.Coverage{}, nil
}
func (batchSummaries) Path() string        { return ":memory:" }
func (batchSummaries) SummaryPath() string { return ":memory:" }

func summaryContextTool(t *testing.T, summaries Summaries) toolFunc {
	t.Helper()
	for _, tool := range NewWithPolicy(batchIndexer{}, render.NewRegistry(), summaries, nil, Policy{}) {
		if tool.Name == "get_summary_context" {
			return toolFunc(tool.Run)
		}
	}
	t.Fatal("get_summary_context not found")
	return nil
}

type toolFunc func(context.Context, map[string]any) (string, bool)

func buildSummaryBatchFixture(t *testing.T) (*index.Index, *cache.Cache) {
	t.Helper()
	root := t.TempDir()
	files := map[string]string{
		"go.mod": "module example.com/summarybatch\n\ngo 1.23\n",
		"a/a.go": `package a

func Good() int { return 1 }

func AlsoGood() int { return 2 }

func Shared() int { return 3 }
`,
		"b/b.go": `package b

func Shared() int { return 4 }
`,
	}
	for name, body := range files {
		path := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	idx, err := index.BuildWithOptionsContext(context.Background(), root, index.BuildOptions{})
	if err != nil {
		t.Fatal(err)
	}
	store, err := cache.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	if err := store.Sync(context.Background(), idx); err != nil {
		t.Fatal(err)
	}
	return idx, store
}

func TestSummaryContextBatch(t *testing.T) {
	run := summaryContextTool(t, batchSummaries{sourceSize: 1000})

	text, failed := run(context.Background(), map[string]any{
		"symbol_ids": []any{"sym:a", "sym:b", "sym:c"},
		"max_chars":  float64(1),
	})
	if failed {
		t.Fatal(text)
	}
	var truncated struct {
		Contexts []struct {
			Symbol struct {
				ID string `json:"id"`
			} `json:"symbol"`
		} `json:"contexts"`
		TruncatedIDs []string `json:"truncated_ids"`
	}
	if err := json.Unmarshal([]byte(text), &truncated); err != nil {
		t.Fatal(err)
	}
	if len(truncated.Contexts) != 1 || truncated.Contexts[0].Symbol.ID != "sym:a" {
		t.Fatalf("contexts = %+v", truncated.Contexts)
	}
	if len(truncated.TruncatedIDs) != 2 || truncated.TruncatedIDs[0] != "sym:b" {
		t.Fatalf("truncated = %v", truncated.TruncatedIDs)
	}

	text, failed = run(context.Background(), map[string]any{
		"symbol_ids": []any{"sym:a", "sym:b", "sym:c"},
		"max_chars":  float64(100000),
	})
	if failed {
		t.Fatal(text)
	}
	var full struct {
		Contexts     []json.RawMessage `json:"contexts"`
		TruncatedIDs []string          `json:"truncated_ids"`
	}
	if err := json.Unmarshal([]byte(text), &full); err != nil {
		t.Fatal(err)
	}
	if len(full.Contexts) != 3 || len(full.TruncatedIDs) != 0 {
		t.Fatalf("full batch = %d contexts, truncated=%v", len(full.Contexts), full.TruncatedIDs)
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal([]byte(text), &raw); err != nil {
		t.Fatal(err)
	}
	if _, ok := raw["errors"]; ok {
		t.Fatalf("all-valid batch must omit errors: %s", text)
	}

	tooMany := make([]any, 26)
	for i := range tooMany {
		tooMany[i] = "sym:id"
	}
	text, failed = run(context.Background(), map[string]any{
		"symbol_ids": tooMany,
	})
	if !failed {
		t.Fatalf("26 IDs should fail: %s", text)
	}
}

func TestSummaryContextSingleBackwardCompatible(t *testing.T) {
	run := summaryContextTool(t, batchSummaries{sourceSize: 10})
	text, failed := run(context.Background(), map[string]any{"symbol_id": "sym:a"})
	if failed {
		t.Fatal(text)
	}
	var single map[string]any
	if err := json.Unmarshal([]byte(text), &single); err != nil {
		t.Fatal(err)
	}
	if _, ok := single["contexts"]; ok {
		t.Fatal("single-symbol mode must keep its original object shape")
	}
	if _, ok := single["errors"]; ok {
		t.Fatal("single-symbol mode must omit errors")
	}
	symbol, ok := single["symbol"].(map[string]any)
	if !ok || symbol["id"] != "sym:a" {
		t.Fatalf("single context = %v", single)
	}
}

func TestSummaryContextBatchReturnsPartialResults(t *testing.T) {
	idx, store := buildSummaryBatchFixture(t)
	tool := summaryTools(t, idx, store)["get_summary_context"]
	ctx := context.Background()
	good := canonicalName(t, idx, "Good")
	also := canonicalName(t, idx, "AlsoGood")

	type batchResponse struct {
		Contexts []struct {
			Symbol struct {
				ID string `json:"id"`
			} `json:"symbol"`
		} `json:"contexts"`
		Errors       []summaryContextFailure `json:"errors"`
		TruncatedIDs []string                `json:"truncated_ids"`
	}

	text, failed := tool.Run(ctx, map[string]any{
		"symbol_ids": []any{"MissingSymbol", good, "Shared", also},
		"max_chars":  float64(200000),
	})
	if failed {
		t.Fatal(text)
	}
	var out batchResponse
	if err := json.Unmarshal([]byte(text), &out); err != nil {
		t.Fatal(err)
	}
	if len(out.Contexts) != 2 || out.Contexts[0].Symbol.ID != good || out.Contexts[1].Symbol.ID != also {
		t.Fatalf("partial contexts = %+v", out.Contexts)
	}
	if len(out.Errors) != 2 {
		t.Fatalf("partial errors = %+v", out.Errors)
	}
	missing := out.Errors[0]
	if missing.Error != "symbol_not_found" || missing.SymbolID != "MissingSymbol" ||
		missing.Input != "MissingSymbol" || len(missing.ExpectedFormats) == 0 || missing.Hint == "" {
		t.Fatalf("missing failure = %+v", missing)
	}
	ambiguous := out.Errors[1]
	if ambiguous.Error != "ambiguous_symbol" || ambiguous.SymbolID != "Shared" ||
		ambiguous.Input != "Shared" || len(ambiguous.Candidates) != 2 || ambiguous.Hint == "" {
		t.Fatalf("ambiguous failure = %+v", ambiguous)
	}
	if len(out.TruncatedIDs) != 0 {
		t.Fatalf("truncated = %v", out.TruncatedIDs)
	}

	text, failed = tool.Run(ctx, map[string]any{
		"symbol_ids": []any{good, "MissingSymbol", also},
		"max_chars":  float64(1),
	})
	if failed {
		t.Fatal(text)
	}
	var budgeted batchResponse
	if err := json.Unmarshal([]byte(text), &budgeted); err != nil {
		t.Fatal(err)
	}
	if len(budgeted.Contexts) != 1 || budgeted.Contexts[0].Symbol.ID != good ||
		len(budgeted.Errors) != 1 || budgeted.Errors[0].SymbolID != "MissingSymbol" ||
		len(budgeted.TruncatedIDs) != 1 || budgeted.TruncatedIDs[0] != also {
		t.Fatalf("budgeted partial batch = %+v", budgeted)
	}

	text, failed = tool.Run(ctx, map[string]any{
		"symbol_ids": []any{"MissingOne", "Shared"},
	})
	if !failed {
		t.Fatalf("all-invalid batch should fail: %s", text)
	}
	var allInvalid batchResponse
	if err := json.Unmarshal([]byte(text), &allInvalid); err != nil {
		t.Fatal(err)
	}
	if len(allInvalid.Contexts) != 0 || len(allInvalid.Errors) != 2 {
		t.Fatalf("all-invalid batch = %+v", allInvalid)
	}
	if allInvalid.Errors[0].Error != "symbol_not_found" || allInvalid.Errors[1].Error != "ambiguous_symbol" {
		t.Fatalf("all-invalid errors = %+v", allInvalid.Errors)
	}
}

func TestSummaryContextRejectsConflictingSelectors(t *testing.T) {
	run := summaryContextTool(t, batchSummaries{sourceSize: 10})
	cases := []map[string]any{
		{"symbol_id": "sym:a", "symbol_ids": []any{"sym:b"}},
		{"symbol": "sym:a", "ids": []any{"sym:b"}},
		{"symbol_id": "sym:a", "symbol_ids": []any{}},
	}
	for _, args := range cases {
		text, failed := run(context.Background(), args)
		if !failed {
			t.Fatalf("conflicting selectors %v should fail: %s", args, text)
		}
		if text != "provide either 'symbol_id' or 'symbol_ids', not both" {
			t.Fatalf("conflict error = %q", text)
		}
	}
}

func TestSummaryContextExposesStaleReasons(t *testing.T) {
	root := t.TempDir()
	filler := "if true { if true { if true { if true { if true { if true { if true { if true { if true { if true { return nil } } } } } } } } } }"
	files := map[string]string{
		"go.mod": "module example.com/stalereasons\n\ngo 1.23\n",
		"a/a.go": `package a

func Leaf() error {
	` + filler + `
	return nil
}

func Caller() error {
	` + strings.Replace(filler, "return nil", "_ = Leaf(); return nil", 1) + `
	return nil
}
`,
	}
	writeFiles := func() {
		t.Helper()
		for name, body := range files {
			path := filepath.Join(root, filepath.FromSlash(name))
			if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
	writeFiles()
	idx, err := index.BuildWithOptionsContext(context.Background(), root, index.BuildOptions{})
	if err != nil {
		t.Fatal(err)
	}
	store, err := cache.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	ctx := context.Background()
	if err := store.Sync(ctx, idx); err != nil {
		t.Fatal(err)
	}
	callerID := "sym:example.com/stalereasons/a.Caller"
	leafID := "sym:example.com/stalereasons/a.Leaf"
	sc, err := store.SummaryContext(ctx, callerID, idx)
	if err != nil {
		t.Fatal(err)
	}
	results, err := store.UpsertSummaries(ctx, []cache.SummaryInput{{
		SymbolID: callerID, Summary: json.RawMessage(`{"intent":"caller","side_effects":["none"],"invariants":[]}`),
		ExpectedSelfHash: sc.SelfHash, ExpectedDepHash: sc.DepHash, ModelID: "test",
	}})
	if err != nil || len(results) != 1 || results[0].Status != "updated" {
		t.Fatalf("upsert = %+v (%v)", results, err)
	}

	files["a/a.go"] = `package a

import "os"

func Leaf() error {
	` + strings.Replace(filler, "return nil", `_ = os.WriteFile("x", nil, 0o644); return nil`, 1) + `
	return nil
}

func Caller() error {
	` + strings.Replace(filler, "return nil", "_ = Leaf(); return nil", 1) + `
	return nil
}
`
	writeFiles()
	idx, err = index.BuildWithOptionsContext(context.Background(), root, index.BuildOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Sync(ctx, idx); err != nil {
		t.Fatal(err)
	}
	tool := summaryTools(t, idx, store)["get_summary_context"]
	text, failed := tool.Run(ctx, map[string]any{"symbol_id": callerID})
	if failed {
		t.Fatalf("get_summary_context failed: %s", text)
	}
	var out struct {
		Symbol struct {
			ID string `json:"id"`
		} `json:"symbol"`
		SyncState           cache.SyncState     `json:"sync_state"`
		Reason              string              `json:"reason"`
		DepsChanged         bool                `json:"deps_changed"`
		StaleReasons        []cache.StaleReason `json:"stale_reasons"`
		ChangedDependencies []string            `json:"changed_dependencies"`
	}
	if err := json.Unmarshal([]byte(text), &out); err != nil {
		t.Fatal(err)
	}
	if out.Symbol.ID != callerID || out.SyncState != cache.StateSoftStale || out.Reason != cache.StaleReasonDepsChanged || !out.DepsChanged {
		t.Fatalf("context = %+v", out)
	}
	if !slices.Contains(out.ChangedDependencies, leafID) {
		t.Fatalf("changed_dependencies = %v", out.ChangedDependencies)
	}
	found := false
	for _, reason := range out.StaleReasons {
		if reason.Reason == cache.StaleReasonBehavior && reason.DependencyID == leafID &&
			reason.DependencyKind == "func" && reason.Severity == cache.StaleSeverityHigh {
			found = true
		}
	}
	if !found {
		t.Fatalf("stale_reasons = %+v", out.StaleReasons)
	}
}
