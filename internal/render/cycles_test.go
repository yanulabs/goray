package render

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/yanulabs/goray/internal/index"
)

func fullyConnectedRenderModules(n int) map[string]*index.ModSummary {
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
	idx := &index.Index{
		ModulePath: "example.com/cycles",
		Modules:    fullyConnectedRenderModules(14),
	}
	registry := NewRegistry()

	jsonMap, ok := registry.RenderCodebaseMap("json", idx)
	if !ok {
		t.Fatal("json render failed")
	}
	var view struct {
		ModuleCycles          []string                     `json:"module_cycles"`
		ModuleCycleComponents []index.ModuleCycleComponent `json:"module_cycle_components"`
		Truncated             bool                         `json:"truncated"`
		TotalSCCSize          int                          `json:"total_scc_size"`
	}
	if err := json.Unmarshal([]byte(jsonMap), &view); err != nil {
		t.Fatal(err)
	}
	if !view.Truncated || view.TotalSCCSize != 14 {
		t.Fatalf("cycle metadata = %+v", view)
	}
	if len(view.ModuleCycles) == 0 || len(view.ModuleCycles) > index.MaxModuleCycles {
		t.Fatalf("module cycles = %d", len(view.ModuleCycles))
	}
	if len(view.ModuleCycleComponents) != 1 || len(view.ModuleCycleComponents[0].FeedbackEdges) == 0 {
		t.Fatalf("cycle components = %+v", view.ModuleCycleComponents)
	}

	markdown, ok := registry.RenderCodebaseMap("markdown", idx)
	if !ok {
		t.Fatal("markdown render failed")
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

func TestHTMLReportSerializesCycleTruncation(t *testing.T) {
	idx := &index.Index{Modules: fullyConnectedRenderModules(14)}
	cycleReport := idx.ModuleCycleReport()
	report := HTMLReport{
		Repo: "example.com/cycles", ModulePath: "example.com/cycles", GeneratedAt: "2026-01-01T00:00:00Z",
		ModuleCycles:          cycleReport.Cycles,
		Truncated:             cycleReport.Truncated,
		TotalSCCSize:          cycleReport.TotalSCCSize,
		ModuleCycleComponents: cycleReport.Components,
	}
	html, err := RenderHTML(report)
	if err != nil {
		t.Fatal(err)
	}
	var decoded HTMLReport
	if err := json.Unmarshal([]byte(htmlPayload(t, html)), &decoded); err != nil {
		t.Fatal(err)
	}
	if !decoded.Truncated || decoded.TotalSCCSize != 14 {
		t.Fatalf("cycle metadata = %+v", decoded)
	}
	if len(decoded.ModuleCycles) == 0 || len(decoded.ModuleCycles) > index.MaxModuleCycles {
		t.Fatalf("module cycles = %d", len(decoded.ModuleCycles))
	}
	if len(decoded.ModuleCycleComponents) != 1 {
		t.Fatalf("cycle components = %+v", decoded.ModuleCycleComponents)
	}
}
