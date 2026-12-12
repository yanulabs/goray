package tools

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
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
