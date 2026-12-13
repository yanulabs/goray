package tools

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/yanulabs/goray/internal/layering"
)

func TestArchitectureRulesToolReportsViolations(t *testing.T) {
	idx := handlerIndex(t)
	writeArchFile(t, idx.RootDir, ".goray.yml", `rules:
  layers:
    alpha: ["modules/alpha/**"]
    beta: ["modules/beta/**"]
  deny:
    - name: beta-no-alpha
      from: beta
      to: alpha
      message: beta must not depend on alpha
`)
	tool := toolMap(t, idx)["get_architecture_rules"]
	text, failed := tool.Run(context.Background(), map[string]any{"format": "json"})
	if failed {
		t.Fatalf("get_architecture_rules failed: %s", text)
	}
	var report layering.Report
	if err := json.Unmarshal([]byte(text), &report); err != nil {
		t.Fatalf("invalid JSON: %v\n%s", err, text)
	}
	if !report.Configured || report.ConfigPath == "" {
		t.Fatalf("report metadata = %+v", report)
	}
	if report.Total != 1 || len(report.Violations) != 1 {
		t.Fatalf("violations = %+v", report)
	}
	violation := report.Violations[0]
	if violation.Rule != "beta-no-alpha" || violation.FromLayer != "beta" || violation.ToLayer != "alpha" {
		t.Fatalf("violation = %+v", violation)
	}
	if violation.File != "modules/beta/beta.go" || violation.Line != 3 {
		t.Fatalf("violation location = %s:%d", violation.File, violation.Line)
	}
	if violation.Message != "beta must not depend on alpha" {
		t.Fatalf("violation message = %q", violation.Message)
	}

	markdown, failed := tool.Run(context.Background(), nil)
	if failed || !strings.Contains(markdown, "Architecture Rules") || !strings.Contains(markdown, "beta-no-alpha") {
		t.Fatalf("markdown = %q, failed=%v", markdown, failed)
	}
}

func TestArchitectureRulesToolRejectsInvalidConfig(t *testing.T) {
	idx := handlerIndex(t)
	writeArchFile(t, idx.RootDir, ".goray.yml", `rules:
  layers:
    alpha: ["modules/alpha/**"]
  deny:
    - name: broken
      from: alpha
      to: missing
`)
	tool := toolMap(t, idx)["get_architecture_rules"]
	text, failed := tool.Run(context.Background(), map[string]any{"format": "json"})
	if !failed || !strings.Contains(text, "architecture_rules_failed") || !strings.Contains(text, "unknown to layer") {
		t.Fatalf("invalid config = %q, failed=%v", text, failed)
	}
}
