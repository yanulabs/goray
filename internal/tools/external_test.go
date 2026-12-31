package tools

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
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

func RunAgain() error {
	if err := api.Do(); err != nil {
		return err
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

func TestExternalDependenciesToolLimitValidation(t *testing.T) {
	idx := buildExternalToolFixture(t)
	tool := toolMap(t, idx)["get_external_dependencies"]

	for _, tc := range []struct {
		name       string
		limit      float64
		wantDetail string
	}{
		{name: "zero", limit: 0, wantDetail: ">= 1"},
		{name: "negative", limit: -1, wantDetail: ">= 1"},
		{name: "above maximum", limit: 501, wantDetail: "<= 500"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			text, failed := runValidatedTool(tool, map[string]any{"limit": tc.limit})
			if !failed {
				t.Fatalf("limit %v accepted: %s", tc.limit, text)
			}
			if !strings.Contains(text, `"limit"`) || !strings.Contains(text, tc.wantDetail) {
				t.Fatalf("limit %v error = %q, want %q and %q", tc.limit, text, `"limit"`, tc.wantDetail)
			}
		})
	}
}

func TestExternalDependenciesToolPaginationTerminates(t *testing.T) {
	idx := buildExternalToolFixture(t)
	tool := toolMap(t, idx)["get_external_dependencies"]

	for _, tc := range []struct {
		name  string
		limit float64
	}{
		{name: "limit 1", limit: 1},
		{name: "limit 2", limit: 2},
		{name: "max limit", limit: 500},
	} {
		t.Run(tc.name, func(t *testing.T) {
			offset := 0
			pages := 0
			importsSeen := 0
			symbolsSeen := 0
			for {
				text, failed := runValidatedTool(tool, map[string]any{
					"limit":  tc.limit,
					"offset": float64(offset),
				})
				if failed {
					t.Fatalf("page at offset %d failed: %s", offset, text)
				}
				var report index.ExternalDependencyReport
				if err := json.Unmarshal([]byte(text), &report); err != nil {
					t.Fatalf("decode page: %v\n%s", err, text)
				}
				pages++
				if pages > 10 {
					t.Fatalf("pagination did not terminate after %d pages", pages)
				}
				if report.ImportsReturned > int(tc.limit) || report.SymbolsReturned > int(tc.limit) {
					t.Fatalf("page exceeded limit %v: imports=%d symbols=%d",
						tc.limit, report.ImportsReturned, report.SymbolsReturned)
				}
				importsSeen += report.ImportsReturned
				symbolsSeen += report.SymbolsReturned
				if !report.Truncated {
					if report.NextOffset != 0 {
						t.Fatalf("final page at offset %d has next_offset %d", offset, report.NextOffset)
					}
					break
				}
				if report.NextOffset <= offset {
					t.Fatalf("truncated page at offset %d did not advance: next_offset=%d", offset, report.NextOffset)
				}
				offset = report.NextOffset
			}
			if importsSeen != 1 || symbolsSeen < 2 {
				t.Fatalf("paginated imports=%d symbols=%d, want imports=1 symbols>=2", importsSeen, symbolsSeen)
			}
		})
	}

	text, failed := runValidatedTool(tool, map[string]any{"limit": float64(1), "offset": float64(100)})
	if failed {
		t.Fatalf("offset beyond total failed: %s", text)
	}
	var offscreen index.ExternalDependencyReport
	if err := json.Unmarshal([]byte(text), &offscreen); err != nil {
		t.Fatalf("decode offscreen page: %v\n%s", err, text)
	}
	if offscreen.Truncated || offscreen.NextOffset != 0 || offscreen.ImportsReturned != 0 || offscreen.SymbolsReturned != 0 {
		t.Fatalf("offset beyond total = %+v", offscreen)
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
