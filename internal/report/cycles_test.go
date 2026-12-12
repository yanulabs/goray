package report

import (
	"context"
	"fmt"
	"testing"

	"github.com/yanulabs/goray/internal/index"
)

func fullyConnectedReportModules(n int) map[string]*index.ModSummary {
	names := make([]string, n)
	for i := range names {
		names[i] = fmt.Sprintf("m%02d", i)
	}
	modules := make(map[string]*index.ModSummary, n)
	for i, name := range names {
		out := make(map[string][]string, n-1)
		in := make(map[string][]string, n-1)
		for j, other := range names {
			if i == j {
				continue
			}
			out[other] = nil
			in[other] = nil
		}
		modules[name] = &index.ModSummary{Name: name, OutModules: out, InModules: in}
	}
	return modules
}

func TestBuildReportsBoundedCycleTruncation(t *testing.T) {
	idx := &index.Index{
		ModulePath: "example.com/cycles",
		Modules:    fullyConnectedReportModules(14),
		Summary:    &index.SummaryData{},
	}
	data, err := Build(context.Background(), idx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !data.Truncated {
		t.Fatal("report did not surface cycle truncation")
	}
	if data.TotalSCCSize != 14 {
		t.Fatalf("total_scc_size = %d", data.TotalSCCSize)
	}
	if len(data.ModuleCycles) == 0 || len(data.ModuleCycles) > index.MaxModuleCycles {
		t.Fatalf("module cycles = %d", len(data.ModuleCycles))
	}
	if len(data.ModuleCycleComponents) != 1 || len(data.ModuleCycleComponents[0].Members) != 14 {
		t.Fatalf("cycle components = %+v", data.ModuleCycleComponents)
	}

	again, err := Build(context.Background(), idx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(again.ModuleCycles) != len(data.ModuleCycles) || again.TotalSCCSize != data.TotalSCCSize {
		t.Fatalf("second report differs: first=%+v again=%+v", data, again)
	}
	for i := range data.ModuleCycles {
		if len(again.ModuleCycles[i]) != len(data.ModuleCycles[i]) {
			t.Fatalf("cycle %d changed between report builds", i)
		}
	}
}
