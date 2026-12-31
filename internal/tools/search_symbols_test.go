package tools

import (
	"context"
	"encoding/json"
	"io"
	"reflect"
	"strings"
	"testing"

	"github.com/yanulabs/goray/internal/index"
	"github.com/yanulabs/goray/internal/mcp"
)

func searchSymbolsFixture() staticIndexer {
	idx := &index.Index{
		RootDir:    "/repo",
		ModulePath: "example.com/app",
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

func callSearchSymbolsMCP(t *testing.T, tool mcp.Tool, args map[string]any) (string, bool) {
	t.Helper()
	srv := mcp.NewServer(strings.NewReader(""), io.Discard, []mcp.Tool{tool})
	raw, err := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"id":      1,
		"method":  "tools/call",
		"params": map[string]any{
			"name":      "search_symbols",
			"arguments": args,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	responses := srv.HandleMessage(context.Background(), raw, "")
	if len(responses) != 1 {
		t.Fatalf("responses = %d, want 1", len(responses))
	}
	if responses[0].Error != nil {
		t.Fatalf("RPC error: %+v", responses[0].Error)
	}
	result, ok := responses[0].Result.(map[string]any)
	if !ok {
		t.Fatalf("result = %#v, want object", responses[0].Result)
	}
	failed, _ := result["isError"].(bool)
	content, _ := result["content"].([]any)
	if len(content) == 0 {
		t.Fatalf("result has no content: %#v", result)
	}
	first, _ := content[0].(map[string]any)
	text, _ := first["text"].(string)
	return text, failed
}

func TestSearchSymbolsMCPAcceptDocumentedQueryAliases(t *testing.T) {
	tool := toolMapForIndexer(t, searchSymbolsFixture())["search_symbols"]
	baseText, baseFailed := callSearchSymbolsMCP(t, tool, map[string]any{"query": "render"})
	if baseFailed {
		t.Fatalf("query call failed: %s", baseText)
	}
	baseline := decodePayload(t, baseText)
	for _, alias := range []string{"symbol_id", "symbol", "id"} {
		t.Run(alias, func(t *testing.T) {
			text, failed := callSearchSymbolsMCP(t, tool, map[string]any{alias: "render"})
			if failed {
				t.Fatalf("alias %q failed: %s", alias, text)
			}
			if got := decodePayload(t, text); !reflect.DeepEqual(got, baseline) {
				t.Fatalf("alias %q payload = %#v, want %#v", alias, got, baseline)
			}
		})
	}
}

func TestSearchSymbolsToolResolvesModuleAndPackageFilters(t *testing.T) {
	tool := toolMapForIndexer(t, searchSymbolsFixture())["search_symbols"]
	valid := []struct {
		name string
		args map[string]any
	}{
		{name: "module", args: map[string]any{"query": "render", "module": "pkg"}},
		{name: "module shorthand value", args: map[string]any{"query": "render", "module": "mod:pkg"}},
		{name: "module alias", args: map[string]any{"query": "render", "mod": "pkg"}},
		{name: "package", args: map[string]any{"query": "render", "package": "example.com/app/pkg"}},
		{name: "package shorthand value", args: map[string]any{"query": "render", "package": "pkg:example.com/app/pkg"}},
		{name: "package alias pkg", args: map[string]any{"query": "render", "pkg": "pkg"}},
		{name: "package alias pkg_path", args: map[string]any{"query": "render", "pkg_path": "pkg"}},
	}
	for _, tc := range valid {
		t.Run(tc.name, func(t *testing.T) {
			text, failed := callSearchSymbolsMCP(t, tool, tc.args)
			if failed {
				t.Fatalf("valid filter failed: %s", text)
			}
			payload := decodePayload(t, text)
			if payload["total"] != float64(3) {
				t.Fatalf("total = %v, want 3 (%+v)", payload["total"], payload["results"])
			}
		})
	}

	invalid := []struct {
		name string
		args map[string]any
		want []string
	}{
		{
			name: "unknown module",
			args: map[string]any{"query": "render", "module": "missing"},
			want: []string{`module "missing" not found`, "available:", "pkg"},
		},
		{
			name: "unknown package",
			args: map[string]any{"query": "render", "package": "missing"},
			want: []string{"package not found: missing", "available:", "pkg"},
		},
	}
	for _, tc := range invalid {
		t.Run(tc.name, func(t *testing.T) {
			text, failed := callSearchSymbolsMCP(t, tool, tc.args)
			if !failed {
				t.Fatalf("invalid filter succeeded: %s", text)
			}
			for _, want := range tc.want {
				if !strings.Contains(text, want) {
					t.Fatalf("error %q does not contain %q", text, want)
				}
			}
		})
	}
}
