package tools

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/yanulabs/goray/internal/index"
)

func buildExternalToolFixture(t *testing.T) *index.Index {
	t.Helper()
	root := t.TempDir()
	files := map[string]string{
		"go.mod": `module example.com/toolapp

go 1.23

require example.com/toolapi v1.2.0

replace example.com/toolapi => ./third_party/toolapi
`,
		"app.go": `package app

import (
	"fmt"

	"example.com/toolapi/api"
)

func Run() error {
	if err := api.Do(); err != nil {
		return fmt.Errorf("run: %w", err)
	}
	return nil
}
`,
		"third_party/toolapi/go.mod": "module example.com/toolapi\n\ngo 1.23\n",
		"third_party/toolapi/api/api.go": `package api

import "errors"

func Do() error { return errors.New("no") }
`,
	}
	for name, body := range files {
		path := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	idx, err := index.BuildWithOptionsContext(context.Background(), root, index.BuildOptions{})
	if err != nil {
		t.Fatal(err)
	}
	return idx
}

func TestExternalDependenciesTool(t *testing.T) {
	idx := buildExternalToolFixture(t)
	tools := toolMap(t, idx)
	tool, ok := tools["get_external_dependencies"]
	if !ok {
		t.Fatal("get_external_dependencies is not registered")
	}

	text, failed := tool.Run(context.Background(), map[string]any{})
	if failed {
		t.Fatalf("tool failed: %s", text)
	}
	var report index.ExternalDependencyReport
	if err := json.Unmarshal([]byte(text), &report); err != nil {
		t.Fatalf("decode report: %v\n%s", err, text)
	}
	if len(report.Requirements) != 1 || report.Requirements[0].Module != "example.com/toolapi" || !report.Requirements[0].Used {
		t.Fatalf("requirements = %+v", report.Requirements)
	}
	if len(report.Imports) != 1 || report.Imports[0].Package != "example.com/toolapi/api" {
		t.Fatalf("imports = %+v", report.Imports)
	}
	if !slices.ContainsFunc(report.Symbols, func(use index.ExternalSymbolUsage) bool {
		return use.Symbol == "example.com/toolapi/api.Do" && use.FromFunc == "Run"
	}) {
		t.Fatalf("symbols = %+v", report.Symbols)
	}
	if slices.ContainsFunc(report.Symbols, func(use index.ExternalSymbolUsage) bool { return use.Stdlib }) {
		t.Fatalf("stdlib leaked into default report: %+v", report.Symbols)
	}

	text, failed = tool.Run(context.Background(), map[string]any{
		"include_stdlib":     true,
		"vulnerable_symbols": []any{"example.com/toolapi/api.Do"},
	})
	if failed {
		t.Fatalf("tool failed: %s", text)
	}
	var stdlib index.ExternalDependencyReport
	if err := json.Unmarshal([]byte(text), &stdlib); err != nil {
		t.Fatalf("decode report: %v\n%s", err, text)
	}
	if !slices.ContainsFunc(stdlib.Symbols, func(use index.ExternalSymbolUsage) bool { return use.Symbol == "fmt.Errorf" }) {
		t.Fatalf("include_stdlib did not include fmt.Errorf: %+v", stdlib.Symbols)
	}
	if len(stdlib.Vulnerable) != 1 || !stdlib.Vulnerable[0].Found || !stdlib.Vulnerable[0].Reachable {
		t.Fatalf("vulnerable = %+v", stdlib.Vulnerable)
	}
}

func TestExternalDependenciesToolBoundsSymbols(t *testing.T) {
	idx := buildExternalToolFixture(t)
	tool := toolMap(t, idx)["get_external_dependencies"]
	symbols := make([]any, maxVulnerableSymbols+1)
	for i := range symbols {
		symbols[i] = "example.com/toolapi/api.Do"
	}
	text, failed := tool.Run(context.Background(), map[string]any{"vulnerable_symbols": symbols})
	if !failed || text == "" {
		t.Fatalf("expected validation error, got failed=%v text=%s", failed, text)
	}
}
