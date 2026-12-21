package tools

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/yanulabs/goray/internal/index"
	"github.com/yanulabs/goray/internal/mcp"
	"github.com/yanulabs/goray/internal/render"
)

func hotspotToolIndex() *index.Index {
	return &index.Index{
		RootDir: ".",
		Symbols: map[string]*index.Symbol{
			"m.A": {ID: "m.A", Name: "A", Kind: "func", Cyclomatic: 9, LOC: 30, ModuleArea: "a", File: "a.go", Line: 1},
			"m.B": {ID: "m.B", Name: "B", Kind: "method", RecvType: "T", Cyclomatic: 2, LOC: 10, ModuleArea: "b", File: "b.go", Line: 1, Untracked: true},
			"m.G": {ID: "m.G", Name: "G", Kind: "func", Cyclomatic: 20, LOC: 40, ModuleArea: "a", File: "gen.go", Line: 1, Generated: true},
			"m.T": {ID: "m.T", Name: "T", Kind: "struct", Fields: 4, LOC: 6, ModuleArea: "a", File: "a.go", Line: 1},
		},
		Callers:        map[string][]string{"m.A": {"x", "y"}},
		TestCovered:    map[string]bool{"m.A": true},
		UntrackedFiles: map[string]bool{"b.go": true},
	}
}

func hotspotsTool(t *testing.T) mcp.Tool {
	t.Helper()
	for _, tool := range NewWithPolicy(staticIndexer{idx: hotspotToolIndex()}, render.NewRegistry(), nil, nil, Policy{}) {
		if tool.Name == "get_hotspots" {
			return tool
		}
	}
	t.Fatal("get_hotspots not registered")
	return mcp.Tool{}
}

func hotspotItems(t *testing.T, args map[string]any) (map[string]any, []map[string]any) {
	t.Helper()
	text, failed := hotspotsTool(t).Run(context.Background(), args)
	if failed {
		t.Fatalf("get_hotspots failed: %s", text)
	}
	var out map[string]any
	if err := json.Unmarshal([]byte(text), &out); err != nil {
		t.Fatal(err)
	}
	rawItems, _ := out["items"].([]any)
	items := make([]map[string]any, 0, len(rawItems))
	for _, raw := range rawItems {
		item, _ := raw.(map[string]any)
		items = append(items, item)
	}
	return out, items
}

func TestHotspotsTool(t *testing.T) {
	out, items := hotspotItems(t, nil)
	if out["total"] != float64(2) || out["target"] != "func" || out["sort_by"] != "risk" {
		t.Fatalf("default response = %v", out)
	}
	if items[0]["name"] != "A" || items[0]["test_covered"] != true {
		t.Fatalf("top hotspot = %v", items[0])
	}
	if items[1]["name"] != "B" || items[1]["test_covered"] != false {
		t.Fatalf("second hotspot = %v", items[1])
	}
	for _, key := range []string{"canonical_id", "name", "file", "line", "module", "loc", "complexity", "fan_in", "risk_score", "test_covered"} {
		if _, ok := items[0][key]; !ok {
			t.Fatalf("item missing %s: %v", key, items[0])
		}
	}

	_, items = hotspotItems(t, map[string]any{"untested_only": true})
	if len(items) != 1 || items[0]["name"] != "B" {
		t.Fatalf("untested_only = %v", items)
	}

	_, items = hotspotItems(t, map[string]any{"include_generated": true})
	if len(items) != 3 || items[0]["name"] != "A" || items[1]["name"] != "G" {
		t.Fatalf("include_generated = %v", items)
	}

	_, items = hotspotItems(t, map[string]any{"tracked_only": true})
	if len(items) != 1 || items[0]["name"] != "A" {
		t.Fatalf("tracked_only = %v", items)
	}

	_, items = hotspotItems(t, map[string]any{"module": "b"})
	if len(items) != 1 || items[0]["name"] != "B" {
		t.Fatalf("module filter = %v", items)
	}
	_, items = hotspotItems(t, map[string]any{"exclude_modules": []any{"a"}})
	if len(items) != 1 || items[0]["name"] != "B" {
		t.Fatalf("exclude_modules = %v", items)
	}

	out, items = hotspotItems(t, map[string]any{"target": "type", "sort_by": "complexity"})
	if out["target"] != "type" || len(items) != 1 || items[0]["fields"] != float64(4) {
		t.Fatalf("type target = %v", items)
	}
	_, items = hotspotItems(t, map[string]any{"target": "file"})
	if len(items) == 0 || items[0]["kind"] != "file" {
		t.Fatalf("file target = %v", items)
	}

	out, _ = hotspotItems(t, map[string]any{"limit": float64(500)})
	if out["limit"] != float64(100) {
		t.Fatalf("limit clamp = %v", out["limit"])
	}

	for _, bad := range []map[string]any{
		{"target": "bad"},
		{"sort_by": "bad"},
		{"target": "file", "untested_only": true},
	} {
		if _, failed := hotspotsTool(t).Run(context.Background(), bad); !failed {
			t.Fatalf("invalid args should fail: %v", bad)
		}
	}
}

func writeToolCoverProfile(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "cover.out")
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestHotspotsToolExecutedCoverage(t *testing.T) {
	profile := writeToolCoverProfile(t,
		"mode: set\n"+
			"a.go:1.1,1.5 1 0\n"+
			"b.go:1.1,1.5 1 1\n")

	out, items := hotspotItems(t, map[string]any{"coverprofile": profile})
	if out["coverage_mode"] != "set" {
		t.Fatalf("coverage metadata = %v", out)
	}
	if _, ok := out["coverage_profiles"]; !ok {
		t.Fatalf("coverage_profiles missing: %v", out)
	}
	if len(items) != 2 {
		t.Fatalf("items = %v", items)
	}
	byName := map[string]map[string]any{}
	for _, item := range items {
		byName[item["name"].(string)] = item
	}
	if byName["A"]["test_covered"] != true || byName["A"]["executed"] != false || byName["A"]["coverage_pct"] != float64(0) {
		t.Fatalf("statically covered but unexecuted A = %v", byName["A"])
	}
	if byName["B"]["test_covered"] != false || byName["B"]["executed"] != true || byName["B"]["coverage_pct"] != float64(100) {
		t.Fatalf("executed B = %v", byName["B"])
	}

	_, items = hotspotItems(t, map[string]any{"coverprofile": profile, "unexecuted_only": true})
	if len(items) != 1 || items[0]["name"] != "A" {
		t.Fatalf("unexecuted_only = %v", items)
	}
	_, items = hotspotItems(t, map[string]any{"coverprofile": profile, "executed_only": true})
	if len(items) != 1 || items[0]["name"] != "B" {
		t.Fatalf("executed_only = %v", items)
	}
	_, items = hotspotItems(t, map[string]any{"coverprofile": profile, "executed": false})
	if len(items) != 1 || items[0]["name"] != "A" {
		t.Fatalf("executed=false = %v", items)
	}
	_, items = hotspotItems(t, map[string]any{"coverprofile": profile, "executed": true})
	if len(items) != 1 || items[0]["name"] != "B" {
		t.Fatalf("executed=true = %v", items)
	}
	// untested_only keeps its historical static test-reachability meaning.
	_, items = hotspotItems(t, map[string]any{"coverprofile": profile, "untested_only": true})
	if len(items) != 1 || items[0]["name"] != "B" {
		t.Fatalf("untested_only changed semantics = %v", items)
	}
	_, items = hotspotItems(t, map[string]any{"coverprofile": profile, "sort_by": "coverage"})
	if len(items) != 2 || items[0]["name"] != "A" || items[1]["name"] != "B" {
		t.Fatalf("sort_by coverage = %v", items)
	}
	// Array-form coverprofile and absolute paths are accepted.
	explicit, failed := hotspotsTool(t).Run(context.Background(), map[string]any{"coverprofile": []any{profile}})
	if failed {
		t.Fatalf("explicit tool call failed: %v", explicit)
	}
	if !strings.Contains(explicit, `"coverage_pct": 100`) {
		t.Fatalf("array coverprofile output missing coverage: %s", explicit)
	}
}

func TestHotspotsToolCoverageWarningsAndErrors(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "missing.out")
	out, items := hotspotItems(t, map[string]any{"coverprofile": missing})
	if len(items) != 2 {
		t.Fatalf("missing profile should keep static items: %v", items)
	}
	if _, ok := items[0]["coverage_pct"]; ok {
		t.Fatalf("missing profile should omit coverage fields: %v", items[0])
	}
	warnings, _ := out["coverage_warnings"].([]any)
	if len(warnings) == 0 || !strings.Contains(warnings[0].(string), "missing.out") {
		t.Fatalf("coverage_warnings = %v", out["coverage_warnings"])
	}

	text, failed := hotspotsTool(t).Run(context.Background(), map[string]any{
		"coverprofile":    missing,
		"unexecuted_only": true,
	})
	if !failed || !strings.Contains(text, "require a cover profile") || !strings.Contains(text, "missing.out") {
		t.Fatalf("coverage filter with missing profile = %q failed=%v", text, failed)
	}

	for _, bad := range []map[string]any{
		{"coverprofile": 123},
		{"executed_only": true, "unexecuted_only": true},
		{"executed": false, "executed_only": true},
		{"target": "file", "sort_by": "coverage"},
		{"target": "type", "executed_only": true},
	} {
		if _, failed := hotspotsTool(t).Run(context.Background(), bad); !failed {
			t.Fatalf("invalid args should fail: %v", bad)
		}
	}
}

func TestHotspotsToolSchemaDocumentsCoverageArgs(t *testing.T) {
	tool := hotspotsTool(t)
	props, ok := tool.InputSchema["properties"].(map[string]any)
	if !ok {
		t.Fatalf("schema = %+v", tool.InputSchema)
	}
	for _, key := range []string{"coverprofile", "sort_by", "executed", "executed_only", "unexecuted_only"} {
		if _, ok := props[key]; !ok {
			t.Fatalf("schema missing %q: %+v", key, props)
		}
	}
	sortBy, _ := props["sort_by"].(map[string]any)
	enum, _ := sortBy["enum"].([]string)
	if !hasEnumValue(enum, "coverage") || !hasEnumValue(enum, "coverage_pct") {
		t.Fatalf("sort_by enum = %v", sortBy)
	}
	for _, args := range []map[string]any{
		{"coverprofile": "cover.out"},
		{"coverprofile": []any{"a.out", "b.out"}},
		{"sort_by": "coverage", "executed": false, "coverprofile": "cover.out"},
	} {
		if err := mcp.ValidateArguments(tool.InputSchema, args); err != nil {
			t.Fatalf("schema rejected %v: %v", args, err)
		}
	}
	if err := mcp.ValidateArguments(tool.InputSchema, map[string]any{"coverprofile": float64(1)}); err == nil {
		t.Fatal("schema accepted numeric coverprofile")
	}
}

func TestProjectionToolsAcceptCoverProfile(t *testing.T) {
	profile := writeToolCoverProfile(t,
		"mode: set\n"+
			"a.go:1.1,1.5 1 0\n"+
			"b.go:1.1,1.5 1 1\n")
	list := NewWithPolicy(staticIndexer{idx: hotspotToolIndex()}, render.NewRegistry(), nil, nil, Policy{})
	toolsByName := map[string]mcp.Tool{}
	for _, tool := range list {
		toolsByName[tool.Name] = tool
	}
	for _, name := range []string{"get_codebase_map", "get_module_overview"} {
		tool := toolsByName[name]
		props, _ := tool.InputSchema["properties"].(map[string]any)
		if _, ok := props["coverprofile"]; !ok {
			t.Fatalf("%s schema missing coverprofile: %+v", name, props)
		}
	}
	text := mustRunTool(t, toolsByName["get_codebase_map"], map[string]any{
		"format": "json", "detail": "compact", "coverprofile": profile,
	})
	var out map[string]any
	if err := json.Unmarshal([]byte(text), &out); err != nil {
		t.Fatal(err)
	}
	if out["coverage_mode"] != "set" || out["coverage_warnings"] != nil {
		t.Fatalf("coverage metadata = %v", out)
	}
	hotspots, _ := out["top_hotspots"].([]any)
	if len(hotspots) == 0 {
		t.Fatalf("top_hotspots = %v", out["top_hotspots"])
	}
	if _, ok := hotspots[0].(map[string]any)["coverage_pct"]; !ok {
		t.Fatalf("top_hotspots missing coverage_pct: %v", hotspots[0])
	}
}

func hasEnumValue(values []string, target string) bool {
	for _, value := range values {
		if value == target {
			return true
		}
	}
	return false
}
