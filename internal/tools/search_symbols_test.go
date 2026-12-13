package tools

import (
	"strings"
	"testing"

	"github.com/yanulabs/goray/internal/index"
)

func searchSymbolsFixture() staticIndexer {
	idx := &index.Index{
		RootDir: "/repo",
		Packages: map[string]*index.PkgInfo{
			"example.com/app/pkg": {RelPath: "pkg", ModuleArea: "pkg"},
		},
		Symbols: map[string]*index.Symbol{
			"example.com/app/pkg.Render":       {ID: "example.com/app/pkg.Render", Name: "Render", Kind: "func", PkgPath: "example.com/app/pkg", PkgRel: "pkg", ModuleArea: "pkg", File: "pkg/a.go", Line: 3, Exported: true},
			"example.com/app/pkg.RenderWidget": {ID: "example.com/app/pkg.RenderWidget", Name: "RenderWidget", Kind: "func", PkgPath: "example.com/app/pkg", PkgRel: "pkg", ModuleArea: "pkg", File: "pkg/a.go", Line: 7, Exported: true},
			"example.com/app/pkg.renderHelper": {ID: "example.com/app/pkg.renderHelper", Name: "renderHelper", Kind: "func", PkgPath: "example.com/app/pkg", PkgRel: "pkg", ModuleArea: "pkg", File: "pkg/a.go", Line: 11},
			"example.com/app/pkg.Worker":       {ID: "example.com/app/pkg.Worker", Name: "Worker", Kind: "type", PkgPath: "example.com/app/pkg", PkgRel: "pkg", ModuleArea: "pkg", File: "pkg/b.go", Line: 2, Exported: true},
		},
		SymbolsByName:    map[string][]*index.Symbol{},
		CanonicalSymbols: map[string]*index.Symbol{},
		XRefs:            map[string][]index.XRef{},
	}
	for _, sym := range idx.Symbols {
		key := strings.ToLower(sym.Name)
		idx.SymbolsByName[key] = append(idx.SymbolsByName[key], sym)
		if canonical := sym.CanonicalID(); canonical != "" {
			idx.CanonicalSymbols[canonical] = sym
		}
	}
	idx.XRefs["example.com/app/pkg.RenderWidget"] = []index.XRef{{TargetID: "example.com/app/pkg.RenderWidget"}, {TargetID: "example.com/app/pkg.RenderWidget"}}
	return staticIndexer{idx: idx, status: index.Status{IndexState: index.StateReady, Ready: true}}
}

func TestSearchSymbolsToolPaginatesAndFilters(t *testing.T) {
	tools := toolMapForIndexer(t, searchSymbolsFixture())
	tool := tools["search_symbols"]
	if tool.Name == "" {
		t.Fatal("search_symbols tool not registered")
	}

	payload := decodePayload(t, mustRunTool(t, tool, map[string]any{"query": "render", "limit": float64(2)}))
	if payload["total"] != float64(3) || payload["returned"] != float64(2) || payload["truncated"] != true {
		t.Fatalf("first page = %+v", payload)
	}
	if payload["next_offset"] != float64(2) {
		t.Fatalf("next_offset = %v, want 2", payload["next_offset"])
	}
	results := payload["results"].([]any)
	first := results[0].(map[string]any)
	if first["name"] != "Render" || first["canonical_id"] == nil || first["file"] != "pkg/a.go" {
		t.Fatalf("first hit = %+v", first)
	}

	payload = decodePayload(t, mustRunTool(t, tool, map[string]any{"query": "render", "limit": float64(2), "offset": float64(2)}))
	if payload["returned"] != float64(1) || payload["truncated"] != false {
		t.Fatalf("second page = %+v", payload)
	}
	if _, present := payload["next_offset"]; present {
		t.Fatalf("last page must omit next_offset: %+v", payload)
	}

	payload = decodePayload(t, mustRunTool(t, tool, map[string]any{"query": "render", "exported_only": true}))
	if payload["total"] != float64(2) {
		t.Fatalf("exported_only total = %v, want 2 (%+v)", payload["total"], payload["results"])
	}

	payload = decodePayload(t, mustRunTool(t, tool, map[string]any{"query": "Render", "kind": "type"}))
	if payload["total"] != float64(0) {
		t.Fatalf("kind filter total = %v, want 0", payload["total"])
	}
}

func TestSearchSymbolsToolRejectsEmptyQuery(t *testing.T) {
	tools := toolMapForIndexer(t, searchSymbolsFixture())
	_, failed := tools["search_symbols"].Run(t.Context(), map[string]any{"query": "  "})
	if !failed {
		t.Fatal("empty query succeeded, want failure")
	}
}
