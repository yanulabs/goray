package tools

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/yanulabs/goray/internal/cache"
	"github.com/yanulabs/goray/internal/index"
	"github.com/yanulabs/goray/internal/render"
)

type fakeIndexer struct{}

func (fakeIndexer) Wait(context.Context) (*index.Index, error) {
	return nil, errors.New("not ready")
}
func (fakeIndexer) Status() index.Status                 { return index.Status{RootDir: "."} }
func (fakeIndexer) Diagnostics() []index.Diagnostic      { return nil }
func (fakeIndexer) Root() string                         { return "." }
func (fakeIndexer) RebuildContext(context.Context) error { return nil }

func TestRegistry(t *testing.T) {
	list := NewWithPolicy(fakeIndexer{}, render.NewRegistry(), nil, nil, Policy{})
	if len(list) != 32 {
		t.Fatalf("tools = %d, want 32", len(list))
	}

	// 28 of the 32 registered tools are strictly read-only queries.
	// upsert_summaries, run_tests, run_lint, and reindex mutate state or
	// execute local commands; reindex writes derived cache state.
	readOnly := map[string]bool{
		"project_info": true, "get_codebase_map": true, "get_module_overview": true,
		"get_dependency_graph": true, "explain_dependency": true, "lookup_symbol": true,
		"search_symbols": true, "get_symbol_cycles": true,
		"get_external_dependencies": true,
		"inspect_type":              true,
		"get_api_surface":           true, "get_references": true, "get_call_graph": true,
		"find_call_path":       true,
		"get_effects":          true,
		"find_implementations": true, "get_impact_analysis": true,
		"get_tests_for": true, "get_dead_code": true,
		"get_hotspots": true, "get_function_body": true, "list_stale_summaries": true,
		"get_summary_context": true, "get_summary_coverage": true,
		"get_diagnostics": true, "get_architecture_diff": true, "get_architecture_rules": true,
		"get_change_impact": true,
	}
	exec := map[string]bool{"run_tests": true, "run_lint": true}

	seen := map[string]bool{}
	for _, tool := range list {
		if tool.Name == "" || tool.Description == "" || tool.Run == nil {
			t.Fatalf("incomplete tool: %+v", tool)
		}
		if seen[tool.Name] {
			t.Fatalf("duplicate tool %q", tool.Name)
		}
		seen[tool.Name] = true
		if tool.InputSchema["type"] != "object" {
			t.Fatalf("%s has invalid schema: %v", tool.Name, tool.InputSchema)
		}
		annotations := tool.Annotations
		if annotations == nil {
			t.Fatalf("%s has no annotations", tool.Name)
		}
		if annotations.OpenWorldHint {
			t.Fatalf("%s opened the world", tool.Name)
		}
		if annotations.DestructiveHint {
			t.Fatalf("%s unexpectedly claims destructive behavior", tool.Name)
		}
		if annotations.ReadOnlyHint != readOnly[tool.Name] {
			t.Fatalf("%s readOnlyHint = %v", tool.Name, annotations.ReadOnlyHint)
		}
		if annotations.IdempotentHint == exec[tool.Name] {
			t.Fatalf("%s idempotentHint = %v", tool.Name, annotations.IdempotentHint)
		}
	}
	if len(readOnly)+len(exec)+2 != len(list) {
		t.Fatalf("annotation coverage = %d read-only, %d exec", len(readOnly), len(exec))
	}

	text, failed := list[0].Run(context.Background(), nil)
	if failed {
		t.Fatalf("project_info failed: %s", text)
	}
	var info struct {
		Tools int `json:"tools"`
	}
	if err := json.Unmarshal([]byte(text), &info); err != nil || info.Tools != len(list) {
		t.Fatalf("project_info = %s (%v)", text, err)
	}
}

func TestProjectInfoReportsWatchStatus(t *testing.T) {
	src := staticIndexer{
		idx: &index.Index{RootDir: "."},
		status: index.Status{
			RootDir:       ".",
			Watching:      false,
			WatchError:    "file watcher unavailable: inotify watch limit reached",
			WatchSkipped:  []string{"/private/locked: permission denied"},
			LastRebuildAt: "2026-12-13T01:02:03Z",
		},
	}
	list := NewWithPolicy(src, render.NewRegistry(), nil, nil, Policy{})
	text, failed := list[0].Run(context.Background(), nil)
	if failed {
		t.Fatalf("project_info failed: %s", text)
	}
	var payload map[string]any
	if err := json.Unmarshal([]byte(text), &payload); err != nil {
		t.Fatal(err)
	}
	if payload["watching"] != false {
		t.Fatalf("watching = %v", payload["watching"])
	}
	if payload["watch_error"] != "file watcher unavailable: inotify watch limit reached" {
		t.Fatalf("watch_error = %v", payload["watch_error"])
	}
	if payload["last_rebuild_at"] != "2026-12-13T01:02:03Z" {
		t.Fatalf("last_rebuild_at = %v", payload["last_rebuild_at"])
	}
	skipped, ok := payload["watch_skipped"].([]any)
	if !ok || len(skipped) != 1 || skipped[0] != "/private/locked: permission denied" {
		t.Fatalf("watch_skipped = %v", payload["watch_skipped"])
	}
}

func TestSkillDocCoversAllRegisteredTools(t *testing.T) {
	path := filepath.Join("..", "..", ".opencode", "skills", "goray", "SKILL.md")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	doc := string(data)
	list := NewWithPolicy(fakeIndexer{}, render.NewRegistry(), nil, &fakeSwitcher{project: Project{Indexer: fakeIndexer{}}}, Policy{})
	for _, tool := range list {
		if !strings.Contains(doc, "`"+tool.Name+"`") {
			t.Errorf("SKILL.md does not document registered tool %q", tool.Name)
		}
	}
	// The documentation must name every critical parameter used by the
	// dependency and hotspot tools; silent schema drift caused real failures.
	for _, required := range []string{
		"`package`", "`direction`", "`depth`", "`format`",
		"`include_tests`", "`from`", "`to`",
		"`include_interface_dispatch`", "`via_interface`",
		"`test_only`", "`untested_only`", "`sort_by`",
		"`symbol_id`", "`detail`", "`summary_only`", "`top_modules`",
		"`include_generated`", "`offset`", "`generated_omitted`",
		"`documented`", "`doc_coverage`",
		"`returned`", "`next_offset`", "`symbol_ids`", "`include_doc`",
		"`root_dir`", "`tests_to_run`", "`coverprofile`", "`coverage_pct`",
		"`executed`", "`executed_only`", "`unexecuted_only`",
	} {
		if !strings.Contains(doc, required) {
			t.Errorf("SKILL.md is missing critical parameter %s", required)
		}
	}
}

type fakeSummaries struct {
	path        string
	summaryPath string
	lastGC      *cache.GCResult
}

func (f fakeSummaries) LastGC(context.Context) (*cache.GCResult, error) {
	return f.lastGC, nil
}

func (f fakeSummaries) Enrich(context.Context, string) (json.RawMessage, cache.SyncState, bool, error) {
	return nil, "", false, nil
}

func (f fakeSummaries) ListStale(context.Context, cache.StaleFilter) ([]cache.StaleSymbol, error) {
	return nil, nil
}

func (f fakeSummaries) SummaryContext(context.Context, string, *index.Index) (cache.SummaryContext, error) {
	return cache.SummaryContext{}, nil
}

func (f fakeSummaries) UpsertSummaries(context.Context, []cache.SummaryInput) ([]cache.UpsertResult, error) {
	return nil, nil
}

func (f fakeSummaries) Coverage(context.Context, string) (cache.Coverage, error) {
	return cache.Coverage{}, nil
}

func (f fakeSummaries) Path() string { return f.path }

func (f fakeSummaries) SummaryPath() string {
	if f.summaryPath != "" {
		return f.summaryPath
	}
	return f.path
}

func TestProjectInfoIncludesDBPath(t *testing.T) {
	list := NewWithPolicy(fakeIndexer{}, render.NewRegistry(), fakeSummaries{path: ":memory:"}, nil, Policy{})
	text, failed := list[0].Run(context.Background(), nil)
	if failed {
		t.Fatalf("project_info failed: %s", text)
	}
	var info struct {
		DBPath        string `json:"db_path"`
		SummaryDBPath string `json:"summary_db_path"`
	}
	if err := json.Unmarshal([]byte(text), &info); err != nil {
		t.Fatal(err)
	}
	if info.DBPath != ":memory:" {
		t.Fatalf("db_path = %q", info.DBPath)
	}
	if info.SummaryDBPath != ":memory:" {
		t.Fatalf("summary_db_path = %q", info.SummaryDBPath)
	}
}

func TestProjectInfoIncludesSplitSummaryDBPath(t *testing.T) {
	list := NewWithPolicy(fakeIndexer{}, render.NewRegistry(), fakeSummaries{path: "/tmp/work.db", summaryPath: "/tmp/summary.db"}, nil, Policy{})
	text, failed := list[0].Run(context.Background(), nil)
	if failed {
		t.Fatalf("project_info failed: %s", text)
	}
	var info struct {
		DBPath        string `json:"db_path"`
		SummaryDBPath string `json:"summary_db_path"`
	}
	if err := json.Unmarshal([]byte(text), &info); err != nil {
		t.Fatal(err)
	}
	if info.DBPath != "/tmp/work.db" || info.SummaryDBPath != "/tmp/summary.db" {
		t.Fatalf("paths = %+v", info)
	}
}

func TestProjectInfoIncludesLastGC(t *testing.T) {
	list := NewWithPolicy(fakeIndexer{}, render.NewRegistry(), fakeSummaries{
		path:        "/tmp/work.db",
		summaryPath: "/tmp/summary.db",
		lastGC:      &cache.GCResult{CollectedAt: "2026-12-12T00:00:00Z", RemovedSummaries: 3, RemovedBytes: 512},
	}, nil, Policy{})
	text, failed := list[0].Run(context.Background(), nil)
	if failed {
		t.Fatalf("project_info failed: %s", text)
	}
	var info struct {
		LastGC *cache.GCResult `json:"last_gc"`
	}
	if err := json.Unmarshal([]byte(text), &info); err != nil {
		t.Fatal(err)
	}
	if info.LastGC == nil || info.LastGC.RemovedSummaries != 3 || info.LastGC.RemovedBytes != 512 {
		t.Fatalf("last_gc = %+v", info.LastGC)
	}
}
