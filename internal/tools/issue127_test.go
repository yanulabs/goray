package tools

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/yanulabs/goray/internal/cache"
	"github.com/yanulabs/goray/internal/index"
	"github.com/yanulabs/goray/internal/render"
)

func TestSummaryToolsReportUnavailableCacheWhileAnalysisWorks(t *testing.T) {
	idx := buildToolFixture(t)
	src := staticIndexer{
		idx: idx,
		status: index.Status{
			RootDir: idx.RootDir, IndexState: index.StateReady,
			CacheError:    "open summary database /cache/summary.db: permission denied",
			CacheFailures: 1,
		},
	}
	list := NewWithPolicy(src, render.NewRegistry(), nil, nil, Policy{})
	byName := map[string]int{}
	for i, tool := range list {
		byName[tool.Name] = i
	}

	summaryTool := list[byName["get_summary_coverage"]]
	text, failed := summaryTool.Run(context.Background(), nil)
	if !failed {
		t.Fatalf("summary tool unexpectedly succeeded: %s", text)
	}
	for _, want := range []string{"summary cache is unavailable", "permission denied", "analysis tools are unaffected"} {
		if !strings.Contains(text, want) {
			t.Fatalf("summary error missing %q: %s", want, text)
		}
	}

	info := list[byName["project_info"]]
	text, failed = info.Run(context.Background(), nil)
	if failed {
		t.Fatalf("project_info failed: %s", text)
	}
	var payload map[string]any
	if err := json.Unmarshal([]byte(text), &payload); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(stringValue(payload["cache_error"]), "permission denied") {
		t.Fatalf("cache_error = %v", payload["cache_error"])
	}
	if failures, ok := payload["cache_failures"].(float64); !ok || failures != 1 {
		t.Fatalf("cache_failures = %v", payload["cache_failures"])
	}

	analysis := list[byName["get_codebase_map"]]
	text, failed = analysis.Run(context.Background(), map[string]any{"format": "json"})
	if failed {
		t.Fatalf("analysis tool failed while cache unavailable: %s", text)
	}
	if !json.Valid([]byte(text)) {
		t.Fatalf("analysis output is not JSON: %s", text)
	}
}

func stringValue(value any) string {
	text, _ := value.(string)
	return text
}

type quarantiningSummaries struct {
	fakeSummaries
}

func (quarantiningSummaries) Quarantined() []cache.QuarantineEvent {
	return []cache.QuarantineEvent{{
		Database: "summary", Path: "/tmp/summary.db",
		QuarantinedPath: "/tmp/summary.db.corrupt-20261212T000000Z",
		Reason:          "file is not a database (26)",
	}}
}

func TestProjectInfoReportsQuarantinedCache(t *testing.T) {
	idx := buildToolFixture(t)
	list := NewWithPolicy(staticIndexer{idx: idx, status: index.Status{RootDir: idx.RootDir, IndexState: index.StateReady}},
		render.NewRegistry(), quarantiningSummaries{fakeSummaries{path: "/tmp/work.db", summaryPath: "/tmp/summary.db"}}, nil, Policy{})
	info := list[0]
	for _, tool := range list {
		if tool.Name == "project_info" {
			info = tool
			break
		}
	}
	text, failed := info.Run(context.Background(), nil)
	if failed {
		t.Fatalf("project_info failed: %s", text)
	}
	var payload struct {
		CacheQuarantined []cache.QuarantineEvent `json:"cache_quarantined"`
	}
	if err := json.Unmarshal([]byte(text), &payload); err != nil {
		t.Fatal(err)
	}
	if len(payload.CacheQuarantined) != 1 || payload.CacheQuarantined[0].Database != "summary" {
		t.Fatalf("cache_quarantined = %+v", payload.CacheQuarantined)
	}
}
