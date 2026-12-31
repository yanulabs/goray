package tools

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/yanulabs/goray/internal/index"
)

func TestGetCallGraphRejectsNonCallableSymbols(t *testing.T) {
	idx := buildCallPathToolIndex(t)
	tool := projectionTool(t, idx, "get_call_graph", nil)

	for _, test := range []struct {
		name  string
		query string
		kind  string
	}{
		{name: "struct", query: "example.com/toolpath/app.DB", kind: "struct"},
		{name: "interface", query: "example.com/toolpath/app.Store", kind: "interface"},
	} {
		t.Run(test.name, func(t *testing.T) {
			text, failed := tool.Run(context.Background(), map[string]any{"symbol_id": test.query})
			if !failed {
				t.Fatalf("get_call_graph(%s) succeeded: %s", test.query, text)
			}
			var payload struct {
				Error string `json:"error"`
				Input string `json:"input"`
				Kind  string `json:"kind"`
				Hint  string `json:"hint"`
			}
			if err := json.Unmarshal([]byte(text), &payload); err != nil {
				t.Fatalf("invalid error payload %q: %v", text, err)
			}
			if payload.Error != "not_callable_symbol" {
				t.Fatalf("error = %q, want not_callable_symbol", payload.Error)
			}
			if payload.Kind != test.kind {
				t.Fatalf("kind = %q, want %q", payload.Kind, test.kind)
			}
			if payload.Input == "" || !strings.Contains(payload.Hint, "get_references") {
				t.Fatalf("payload = %+v", payload)
			}
		})
	}

	text, failed := tool.Run(context.Background(), map[string]any{
		"symbol_id": "example.com/toolpath/app.Entry",
	})
	if failed {
		t.Fatalf("get_call_graph(func) failed: %s", text)
	}
	var graph struct {
		Root  string `json:"root"`
		Nodes int    `json:"nodes"`
	}
	if err := json.Unmarshal([]byte(text), &graph); err != nil {
		t.Fatalf("invalid graph payload %q: %v", text, err)
	}
	if graph.Root == "" || graph.Nodes == 0 {
		t.Fatalf("graph = %+v", graph)
	}
}

func buildImplementationKindFixture(t *testing.T) *index.Index {
	t.Helper()
	root := t.TempDir()
	writeArchFile(t, root, "go.mod", "module example.com/toolimpl\n\ngo 1.23\n")
	writeArchFile(t, root, "sample/sample.go", `package sample

type I interface{ M() }
type S struct{ Field int }
type Number int

func (S) M() {}
func F()     {}
var V int
const C = 1
`)
	idx, err := index.BuildWithOptionsContext(context.Background(), root, index.BuildOptions{})
	if err != nil {
		t.Fatal(err)
	}
	return idx
}

func TestFindImplementationsRejectsNonTypeSymbols(t *testing.T) {
	idx := buildImplementationKindFixture(t)
	tool := projectionTool(t, idx, "find_implementations", nil)
	cases := []struct {
		name     string
		symbolID string
		kind     string
	}{
		{name: "func", symbolID: "example.com/toolimpl/sample.F", kind: "func"},
		{name: "method", symbolID: "example.com/toolimpl/sample.S.M", kind: "method"},
		{name: "var", symbolID: "example.com/toolimpl/sample.V", kind: "var"},
		{name: "const", symbolID: "example.com/toolimpl/sample.C", kind: "const"},
		{name: "field", symbolID: "example.com/toolimpl/sample.S.Field", kind: "field"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			text, failed := tool.Run(context.Background(), map[string]any{"symbol_id": tc.symbolID})
			if !failed {
				t.Fatalf("find_implementations(%s) succeeded: %s", tc.symbolID, text)
			}
			var payload struct {
				Error string `json:"error"`
				Input string `json:"input"`
				Kind  string `json:"kind"`
				Hint  string `json:"hint"`
			}
			if err := json.Unmarshal([]byte(text), &payload); err != nil {
				t.Fatalf("invalid error payload %q: %v", text, err)
			}
			if payload.Error != "not_type_symbol" || payload.Input != tc.symbolID || payload.Kind != tc.kind {
				t.Fatalf("payload = %+v, want symbol kind %q", payload, tc.kind)
			}
			for _, want := range []string{"get_call_graph", "get_references"} {
				if !strings.Contains(payload.Hint, want) {
					t.Fatalf("hint %q does not mention %q", payload.Hint, want)
				}
			}
		})
	}

	for _, test := range []struct {
		name     string
		symbolID string
		key      string
	}{
		{name: "interface", symbolID: "example.com/toolimpl/sample.I", key: "implementations"},
		{name: "struct", symbolID: "example.com/toolimpl/sample.S", key: "interfaces"},
		{name: "type", symbolID: "example.com/toolimpl/sample.Number", key: "interfaces"},
	} {
		t.Run("accept/"+test.name, func(t *testing.T) {
			text, failed := tool.Run(context.Background(), map[string]any{"symbol_id": test.symbolID})
			if failed {
				t.Fatalf("find_implementations(%s) failed: %s", test.symbolID, text)
			}
			var payload map[string]any
			if err := json.Unmarshal([]byte(text), &payload); err != nil {
				t.Fatalf("invalid payload %q: %v", text, err)
			}
			if _, ok := payload[test.key]; !ok {
				t.Fatalf("payload missing %q: %s", test.key, text)
			}
		})
	}
}

func TestGetAPISurfaceEmptyPackageIsActionable(t *testing.T) {
	idx := buildProjectionFixture(t)
	tool := projectionTool(t, idx, "get_api_surface", nil)

	text, failed := tool.Run(context.Background(), nil)
	if !failed {
		t.Fatalf("get_api_surface(nil) succeeded: %s", text)
	}
	var payload struct {
		Error             string   `json:"error"`
		AvailablePackages []string `json:"available_packages"`
		TotalPackages     int      `json:"total_packages"`
		Hint              string   `json:"hint"`
	}
	if err := json.Unmarshal([]byte(text), &payload); err != nil {
		t.Fatalf("invalid error payload %q: %v", text, err)
	}
	if payload.Error != "package_required" {
		t.Fatalf("error = %q, want package_required", payload.Error)
	}
	if payload.TotalPackages < 2 || len(payload.AvailablePackages) < 2 {
		t.Fatalf("payload = %+v", payload)
	}
	joined := strings.Join(payload.AvailablePackages, "\n")
	if !strings.Contains(joined, "example.com/proj/modules/alpha") || !strings.Contains(joined, "example.com/proj/modules/beta") {
		t.Fatalf("available packages = %v", payload.AvailablePackages)
	}
	if payload.Hint == "" {
		t.Fatal("missing hint")
	}
}
