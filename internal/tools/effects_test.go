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

func buildEffectsToolIndex(t *testing.T) *index.Index {
	t.Helper()
	dir := t.TempDir()
	files := map[string]string{
		"go.mod": "module example.com/tooleffects\n\ngo 1.23\n",
		"effects.go": `package tooleffects

import "os"

var Global int

func Write(name string) error {
	return os.WriteFile(name, []byte("x"), 0o644)
}

func Mid(name string) error { return Write(name) }

func Outer(name string) error { return Mid(name) }

func Pure(x int) int { return x + 1 }

func Spawn() { go Pure(1) }

func Mutate() { Global = 2 }
`,
	}
	for name, body := range files {
		path := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	idx, err := index.BuildWithOptionsContext(context.Background(), dir, index.BuildOptions{})
	if err != nil {
		t.Fatal(err)
	}
	return idx
}

type effectsPayload struct {
	SymbolID string `json:"symbol_id"`
	Direct   struct {
		Effects  []string               `json:"effects"`
		Evidence []index.EffectEvidence `json:"evidence"`
	} `json:"direct"`
	Transitive struct {
		Effects  []string               `json:"effects"`
		Evidence []index.EffectEvidence `json:"evidence"`
	} `json:"transitive"`
	Paths []struct {
		Effect   string `json:"effect"`
		Evidence struct {
			Detail string `json:"detail"`
			File   string `json:"file"`
			Line   int    `json:"line"`
		} `json:"evidence"`
		Nodes []struct {
			SymbolID string `json:"symbol_id"`
		} `json:"nodes"`
	} `json:"paths"`
	Signals              []index.EffectSignal `json:"signals"`
	SuggestedSideEffects []string             `json:"suggested_side_effects"`
	ConcurrencyHint      string               `json:"concurrency_hint"`
	MaxDepth             int                  `json:"max_depth"`
	Truncated            bool                 `json:"truncated"`
	Limit                int                  `json:"limit"`
	IndexState           string               `json:"index_state"`
}

func runEffectsTool(t *testing.T, idx *index.Index, args map[string]any) effectsPayload {
	t.Helper()
	tool := projectionTool(t, idx, "get_effects", nil)
	text, failed := tool.Run(context.Background(), args)
	if failed {
		t.Fatalf("get_effects failed: %s", text)
	}
	var out effectsPayload
	if err := json.Unmarshal([]byte(text), &out); err != nil {
		t.Fatalf("invalid JSON %q: %v", text, err)
	}
	return out
}

func TestGetEffectsTool(t *testing.T) {
	idx := buildEffectsToolIndex(t)
	out := runEffectsTool(t, idx, map[string]any{
		"symbol_id": "example.com/tooleffects.Outer",
		"depth":     float64(8),
		"limit":     float64(10),
	})
	if !slices.Equal(out.Direct.Effects, []string{index.EffectNone}) {
		t.Fatalf("direct effects = %v", out.Direct.Effects)
	}
	if !slices.Equal(out.Transitive.Effects, []string{index.EffectFSIO}) {
		t.Fatalf("transitive effects = %v", out.Transitive.Effects)
	}
	if len(out.Paths) != 1 || out.Paths[0].Evidence.Detail != "os.WriteFile" {
		t.Fatalf("paths = %+v", out.Paths)
	}
	wantIDs := []string{
		"example.com/tooleffects.Outer",
		"example.com/tooleffects.Mid",
		"example.com/tooleffects.Write",
	}
	gotIDs := make([]string, 0, len(out.Paths[0].Nodes))
	for _, node := range out.Paths[0].Nodes {
		gotIDs = append(gotIDs, node.SymbolID)
	}
	if !slices.Equal(gotIDs, wantIDs) {
		t.Fatalf("path nodes = %v, want %v", gotIDs, wantIDs)
	}
	if out.MaxDepth != 8 || out.Limit != 10 || out.IndexState != string(index.StateReady) {
		t.Fatalf("metadata = %+v", out)
	}

	pure := runEffectsTool(t, idx, map[string]any{"symbol_id": "Pure"})
	if !slices.Equal(pure.Transitive.Effects, []string{index.EffectNone}) || len(pure.Paths) != 0 {
		t.Fatalf("pure = %+v", pure)
	}

	shallow := runEffectsTool(t, idx, map[string]any{
		"symbol_id": "example.com/tooleffects.Outer",
		"depth":     float64(1),
	})
	if slices.Contains(shallow.Transitive.Effects, index.EffectFSIO) || !shallow.Truncated {
		t.Fatalf("shallow = %+v", shallow)
	}

	spawn := runEffectsTool(t, idx, map[string]any{"symbol_id": "Spawn"})
	if !strings.Contains(spawn.ConcurrencyHint, "spawns goroutines") {
		t.Fatalf("spawn hint = %q", spawn.ConcurrencyHint)
	}
	mutate := runEffectsTool(t, idx, map[string]any{"symbol_id": "Mutate"})
	if !slices.Contains(mutate.Transitive.Effects, index.EffectMutatesGlobal) {
		t.Fatalf("mutate effects = %v", mutate.Transitive.Effects)
	}
}

func TestFunctionBodyAndHotspotsIncludeEffects(t *testing.T) {
	idx := buildEffectsToolIndex(t)
	bodyTool := projectionTool(t, idx, "get_function_body", nil)
	text, failed := bodyTool.Run(context.Background(), map[string]any{"symbol_id": "Outer"})
	if failed {
		t.Fatalf("get_function_body failed: %s", text)
	}
	if !strings.Contains(text, "// effects: fs_io | direct: none") {
		t.Fatalf("single body effects missing:\n%s", text)
	}

	text, failed = bodyTool.Run(context.Background(), map[string]any{"symbol_ids": []any{"Outer"}})
	if failed {
		t.Fatalf("batch get_function_body failed: %s", text)
	}
	var batch struct {
		Bodies []struct {
			DirectEffects []string `json:"direct_effects"`
			Effects       []string `json:"effects"`
		} `json:"bodies"`
	}
	if err := json.Unmarshal([]byte(text), &batch); err != nil {
		t.Fatal(err)
	}
	if len(batch.Bodies) != 1 || !slices.Equal(batch.Bodies[0].Effects, []string{index.EffectFSIO}) {
		t.Fatalf("batch effects = %+v", batch.Bodies)
	}

	hotspotTool := projectionTool(t, idx, "get_hotspots", nil)
	text, failed = hotspotTool.Run(context.Background(), map[string]any{"limit": float64(50)})
	if failed {
		t.Fatalf("get_hotspots failed: %s", text)
	}
	var hotspots struct {
		Items []struct {
			ID      string   `json:"id"`
			Effects []string `json:"effects"`
		} `json:"items"`
	}
	if err := json.Unmarshal([]byte(text), &hotspots); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, item := range hotspots.Items {
		if item.ID == "example.com/tooleffects.Outer" {
			found = slices.Equal(item.Effects, []string{index.EffectFSIO})
		}
	}
	if !found {
		t.Fatalf("hotspot effects missing: %+v", hotspots.Items)
	}
}

func TestGetEffectsToolErrors(t *testing.T) {
	idx := buildEffectsToolIndex(t)
	tool := projectionTool(t, idx, "get_effects", nil)
	for _, args := range []map[string]any{
		nil,
		{"symbol_id": "Missing"},
		{"symbol_id": "example.com/tooleffects.Global"},
	} {
		text, failed := tool.Run(context.Background(), args)
		if !failed || text == "" {
			t.Fatalf("args %v did not fail: %s", args, text)
		}
	}
}

type effectSummaries struct {
	upserted []cache.SummaryInput
}

func (e *effectSummaries) Enrich(context.Context, string) (json.RawMessage, cache.SyncState, bool, error) {
	return nil, cache.StateMissing, false, nil
}
func (e *effectSummaries) ListStale(context.Context, cache.StaleFilter) ([]cache.StaleSymbol, error) {
	return nil, nil
}
func (e *effectSummaries) SummaryContext(context.Context, string, *index.Index) (cache.SummaryContext, error) {
	return cache.SummaryContext{}, nil
}
func (e *effectSummaries) UpsertSummaries(_ context.Context, items []cache.SummaryInput) ([]cache.UpsertResult, error) {
	e.upserted = append(e.upserted, items...)
	results := make([]cache.UpsertResult, len(items))
	for i, item := range items {
		results[i] = cache.UpsertResult{SymbolID: item.SymbolID, Status: "updated"}
	}
	return results, nil
}
func (e *effectSummaries) Coverage(context.Context, string) (cache.Coverage, error) {
	return cache.Coverage{}, nil
}
func (e *effectSummaries) Path() string        { return ":memory:" }
func (e *effectSummaries) SummaryPath() string { return ":memory:" }

func effectSummaryItem(symbolID string, effects []string) map[string]any {
	return map[string]any{
		"symbol_id": symbolID,
		"summary": map[string]any{
			"intent": "test", "side_effects": effects, "invariants": []any{},
		},
		"expected_self_hash": "self",
		"expected_dep_hash":  "dep",
	}
}

func TestUpsertSummariesEffectWarningsAndStrict(t *testing.T) {
	idx := buildEffectsToolIndex(t)
	const outer = "sym:example.com/tooleffects.Outer"
	summaries := &effectSummaries{}
	tool := projectionTool(t, idx, "upsert_summaries", summaries)

	text, failed := tool.Run(context.Background(), map[string]any{
		"items": []any{effectSummaryItem(outer, []string{index.EffectNone})},
	})
	if failed {
		t.Fatalf("warn upsert failed: %s", text)
	}
	var warned struct {
		Results []cache.UpsertResult `json:"results"`
	}
	if err := json.Unmarshal([]byte(text), &warned); err != nil {
		t.Fatal(err)
	}
	if len(warned.Results) != 1 || warned.Results[0].Status != "updated" {
		t.Fatalf("warn results = %+v", warned.Results)
	}
	if len(warned.Results[0].Warnings) == 0 || !strings.Contains(warned.Results[0].Warnings[0], index.EffectFSIO) {
		t.Fatalf("warnings = %+v", warned.Results[0].Warnings)
	}
	if !slices.Contains(warned.Results[0].InferredEffects, index.EffectFSIO) {
		t.Fatalf("inferred = %v", warned.Results[0].InferredEffects)
	}
	if len(summaries.upserted) != 1 {
		t.Fatalf("warned summary was not stored")
	}

	text, failed = tool.Run(context.Background(), map[string]any{
		"items":  []any{effectSummaryItem(outer, []string{index.EffectNone})},
		"strict": true,
	})
	if failed {
		t.Fatalf("strict upsert returned a tool error: %s", text)
	}
	var strict struct {
		Results []cache.UpsertResult `json:"results"`
	}
	if err := json.Unmarshal([]byte(text), &strict); err != nil {
		t.Fatal(err)
	}
	if len(strict.Results) != 1 || strict.Results[0].Status != "validation_error" {
		t.Fatalf("strict results = %+v", strict.Results)
	}
	if !strings.Contains(strict.Results[0].Error, "side_effects contradiction") || !strings.Contains(strict.Results[0].Error, index.EffectFSIO) {
		t.Fatalf("strict error = %q", strict.Results[0].Error)
	}
	if len(summaries.upserted) != 1 {
		t.Fatalf("strict contradiction was stored")
	}

	text, failed = tool.Run(context.Background(), map[string]any{
		"items":  []any{effectSummaryItem(outer, []string{index.EffectFSIO})},
		"strict": true,
	})
	if failed {
		t.Fatalf("complete strict upsert failed: %s", text)
	}
	if len(summaries.upserted) != 2 {
		t.Fatalf("complete summary was not stored")
	}

	pure := "sym:example.com/tooleffects.Pure"
	text, failed = tool.Run(context.Background(), map[string]any{
		"items":  []any{effectSummaryItem(pure, []string{index.EffectNone})},
		"strict": true,
	})
	if failed {
		t.Fatalf("pure strict upsert failed: %s", text)
	}
	if len(summaries.upserted) != 3 {
		t.Fatalf("pure summary was not stored")
	}
}

func TestSummaryContextToolEffectGuidance(t *testing.T) {
	idx := buildEffectsToolIndex(t)
	summaryContext := cache.SummaryContext{
		Symbol:               cache.WorkingSymbol{ID: "sym:example.com/tooleffects.Outer", Kind: "func"},
		SyncState:            cache.StateMissing,
		SuggestedSideEffects: []string{index.EffectFSIO},
		SuggestedConcurrency: "spawns goroutines",
	}
	summaries := &staticSummaryContext{context: summaryContext}
	run := func() toolFunc {
		for _, tool := range NewWithPolicy(staticIndexer{idx: idx}, render.NewRegistry(), summaries, nil, Policy{}) {
			if tool.Name == "get_summary_context" {
				return tool.Run
			}
		}
		t.Fatal("get_summary_context not found")
		return nil
	}()
	text, failed := run(context.Background(), map[string]any{"symbol_id": "Outer"})
	if failed {
		t.Fatalf("get_summary_context failed: %s", text)
	}
	var out struct {
		SuggestedSideEffects []string `json:"suggested_side_effects"`
		SuggestedConcurrency string   `json:"suggested_concurrency"`
	}
	if err := json.Unmarshal([]byte(text), &out); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(out.SuggestedSideEffects, []string{index.EffectFSIO}) || out.SuggestedConcurrency == "" {
		t.Fatalf("context guidance = %+v", out)
	}
}

type staticSummaryContext struct {
	context cache.SummaryContext
}

func (s *staticSummaryContext) Enrich(context.Context, string) (json.RawMessage, cache.SyncState, bool, error) {
	return nil, cache.StateMissing, false, nil
}
func (s *staticSummaryContext) ListStale(context.Context, cache.StaleFilter) ([]cache.StaleSymbol, error) {
	return nil, nil
}
func (s *staticSummaryContext) SummaryContext(context.Context, string, *index.Index) (cache.SummaryContext, error) {
	return s.context, nil
}
func (s *staticSummaryContext) UpsertSummaries(context.Context, []cache.SummaryInput) ([]cache.UpsertResult, error) {
	return nil, nil
}
func (s *staticSummaryContext) Coverage(context.Context, string) (cache.Coverage, error) {
	return cache.Coverage{}, nil
}
func (s *staticSummaryContext) Path() string        { return ":memory:" }
func (s *staticSummaryContext) SummaryPath() string { return ":memory:" }
