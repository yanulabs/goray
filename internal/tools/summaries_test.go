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
	symbol, ok := single["symbol"].(map[string]any)
	if !ok || symbol["id"] != "sym:a" {
		t.Fatalf("single context = %v", single)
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
