package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/yanulabs/goray/internal/index"
)

func fullyConnectedToolModules(n int) map[string]*index.ModSummary {
	names := make([]string, n)
	for i := range names {
		names[i] = fmt.Sprintf("m%02d", i)
	}
	modules := make(map[string]*index.ModSummary, n)
	for i, name := range names {
		out := make(map[string][]string, n-1)
		for j, other := range names {
			if i != j {
				out[other] = nil
			}
		}
		modules[name] = &index.ModSummary{Name: name, OutModules: out}
	}
	return modules
}

func TestCodebaseMapReportsBoundedCycleTruncation(t *testing.T) {
	idx := &index.Index{ModulePath: "example.com/cycles", Modules: fullyConnectedToolModules(14)}
	tool := projectionTool(t, idx, "get_codebase_map", nil)

	text, failed := tool.Run(context.Background(), map[string]any{"format": "json"})
	if failed {
		t.Fatal(text)
	}
	var out struct {
		ModuleCycles          []string                     `json:"module_cycles"`
		ModuleCycleComponents []index.ModuleCycleComponent `json:"module_cycle_components"`
		ModuleCyclesTruncated bool                         `json:"module_cycles_truncated"`
		Truncated             bool                         `json:"truncated"`
		TotalSCCSize          int                          `json:"total_scc_size"`
		Hint                  string                       `json:"hint"`
	}
	if err := json.Unmarshal([]byte(text), &out); err != nil {
		t.Fatal(err)
	}
	if !out.Truncated || !out.ModuleCyclesTruncated {
		t.Fatalf("truncation metadata = %+v", out)
	}
	if out.TotalSCCSize != 14 {
		t.Fatalf("total_scc_size = %d", out.TotalSCCSize)
	}
	if len(out.ModuleCycles) == 0 || len(out.ModuleCycles) > index.MaxModuleCycles {
		t.Fatalf("module cycles = %d", len(out.ModuleCycles))
	}
	if len(out.ModuleCycleComponents) != 1 || len(out.ModuleCycleComponents[0].FeedbackEdges) == 0 {
		t.Fatalf("cycle components = %+v", out.ModuleCycleComponents)
	}
	if !strings.Contains(out.Hint, "cycle enumeration truncated") {
		t.Fatalf("hint = %q", out.Hint)
	}

	again, failed := tool.Run(context.Background(), map[string]any{"format": "json"})
	if failed {
		t.Fatal(again)
	}
	if again != text {
		t.Fatal("codebase map cycle output is not deterministic")
	}

	markdown, failed := tool.Run(context.Background(), map[string]any{"format": "markdown"})
	if failed {
		t.Fatal(markdown)
	}
	for _, want := range []string{
		"Modules in strongly connected components: 14",
		"Cycle list truncated",
		"### Strongly Connected Components",
	} {
		if !strings.Contains(markdown, want) {
			t.Fatalf("markdown missing %q:\n%s", want, markdown)
		}
	}
}
