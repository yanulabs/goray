package tools

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/yanulabs/goray/internal/diff"
)

func setupChangeImpactRepo(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	writeArchFile(t, root, "go.mod", "module example.com/toolimpact\n\ngo 1.23\n")
	writeArchFile(t, root, "api/api.go", `package api

func Stable(x int) int { return x }

func Untouched() int { return 2 }
`)
	writeArchFile(t, root, "api/api_test.go", `package api

import "testing"

func TestStable(t *testing.T) {
	if Stable(1) != 1 {
		t.Fatal("stable")
	}
}

func TestUntouched(t *testing.T) {
	if Untouched() != 2 {
		t.Fatal("untouched")
	}
}
`)
	writeArchFile(t, root, "cmd/app/main.go", `package main

import "example.com/toolimpact/api"

func main() {
	_ = api.Stable(1)
}
`)
	commitArchRepo(t, root)
	return root
}

func TestGetChangeImpactMatchesCLIAndReportsTests(t *testing.T) {
	root := setupChangeImpactRepo(t)
	writeArchFile(t, root, "api/api.go", `package api

func Stable(x int) int { return x + 1 }

func Untouched() int { return 2 }
`)
	live := buildArchIndex(t, root)

	cliReport, err := diff.BuildChangeImpactContext(context.Background(), diff.Options{BaseRef: "HEAD", Path: root}, diff.ChangeImpactOptions{})
	if err != nil {
		t.Fatal(err)
	}
	tool := toolMap(t, live)["get_change_impact"]
	text := mustRunTool(t, tool, map[string]any{"base_ref": "HEAD"})
	var toolReport diff.ChangeImpactReport
	if err := json.Unmarshal([]byte(text), &toolReport); err != nil {
		t.Fatalf("decode: %v\n%s", err, text)
	}
	cliJSON, _ := json.Marshal(cliReport)
	toolJSON, _ := json.Marshal(toolReport)
	var cliView, toolView map[string]any
	if err := json.Unmarshal(cliJSON, &cliView); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(toolJSON, &toolView); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(cliView, toolView) {
		t.Fatalf("tool JSON differs from CLI JSON\nCLI:  %s\nTool: %s", cliJSON, toolJSON)
	}
	if len(toolReport.Changes) != 1 || toolReport.Changes[0].Name != "Stable" {
		t.Fatalf("changes = %+v", toolReport.Changes)
	}
	if len(toolReport.Tests) != 1 || toolReport.Tests[0].Name != "TestStable" {
		t.Fatalf("tests = %+v", toolReport.Tests)
	}
	if len(toolReport.UntestedChanges) != 0 {
		t.Fatalf("untested = %v", toolReport.UntestedChanges)
	}
	assertNoLeakedWorktrees(t, root)
}

func TestGetChangeImpactFilesFilterAndErrors(t *testing.T) {
	root := setupChangeImpactRepo(t)
	writeArchFile(t, root, "api/api.go", `package api

func Stable(x int) int { return x + 1 }

func Untouched() int { return 2 }
`)
	writeArchFile(t, root, "cmd/app/main.go", `package main

import "example.com/toolimpact/api"

func main() {
	_ = api.Stable(2)
}
`)
	live := buildArchIndex(t, root)
	tool := toolMap(t, live)["get_change_impact"]
	text := mustRunTool(t, tool, map[string]any{
		"base_ref": "HEAD",
		"files":    []any{"api/api.go"},
	})
	var report diff.ChangeImpactReport
	if err := json.Unmarshal([]byte(text), &report); err != nil {
		t.Fatal(err)
	}
	if len(report.ChangedFiles) != 1 || report.ChangedFiles[0].Path != "api/api.go" {
		t.Fatalf("changed files = %+v", report.ChangedFiles)
	}
	if len(report.Changes) != 1 || report.Changes[0].Name != "Stable" {
		t.Fatalf("changes = %+v", report.Changes)
	}

	bad, failed := tool.Run(context.Background(), map[string]any{"base_ref": "does-not-exist"})
	if !failed || !strings.Contains(bad, "change_impact_failed") {
		t.Fatalf("invalid base = %q failed=%v", bad, failed)
	}
	invalid, failed := tool.Run(context.Background(), map[string]any{"files": []any{1}})
	if !failed || !strings.Contains(invalid, "files[0]") {
		t.Fatalf("invalid files = %q failed=%v", invalid, failed)
	}
	assertNoLeakedWorktrees(t, root)
}

func TestFilesArgForms(t *testing.T) {
	files, err := filesArg(map[string]any{"files": "api/api.go, cmd/app/main.go"})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(files, []string{"api/api.go", "cmd/app/main.go"}) {
		t.Fatalf("string files = %v", files)
	}
	files, err = filesArg(map[string]any{"files": []any{"api/api.go", "./cmd"}})
	if err != nil || !reflect.DeepEqual(files, []string{"api/api.go", "./cmd"}) {
		t.Fatalf("array files = %v (%v)", files, err)
	}
	if _, err := filesArg(map[string]any{"files": []any{""}}); err == nil {
		t.Fatal("empty file did not fail")
	}
	if _, err := filesArg(map[string]any{"files": 1}); err == nil {
		t.Fatal("invalid files type did not fail")
	}
}
