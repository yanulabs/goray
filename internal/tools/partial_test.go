package tools

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/yanulabs/goray/internal/index"
)

func buildPartialToolFixture(t *testing.T) *index.Index {
	t.Helper()
	root := t.TempDir()
	files := map[string]string{
		"go.mod":           "module example.com/partialtools\n\ngo 1.23\n",
		"good/good.go":     "package good\n\nfunc Good() int { return 1 }\n",
		"broken/broken.go": "package broken\n\nfunc Broken() int { return \"not an int\" }\n",
		"use/use.go": `package use

import "example.com/partialtools/broken"

func Use() int { return broken.Broken() }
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
	idx, err := index.BuildWithOptionsContext(context.Background(), root, index.BuildOptions{Partial: true})
	if err != nil {
		t.Fatal(err)
	}
	return idx
}

func partialStatus(idx *index.Index) index.Status {
	return index.Status{
		RootDir: idx.RootDir, IndexState: index.StatePartial, Partial: true, Ready: true,
		Packages: len(idx.Packages), Symbols: len(idx.Symbols),
		ExcludedPackages: idx.ExcludedPackages,
	}
}

func TestAnalysisToolsFlagPartialIndexes(t *testing.T) {
	idx := buildPartialToolFixture(t)
	if !idx.Partial || len(idx.ExcludedPackages) == 0 {
		t.Fatalf("fixture is not partial: %+v", idx.ExcludedPackages)
	}
	tools := toolMapForIndexer(t, staticIndexer{idx: idx, status: partialStatus(idx)})
	cases := []struct {
		name string
		args map[string]any
	}{
		{name: "get_dead_code"},
		{name: "get_hotspots"},
		{name: "get_impact_analysis", args: map[string]any{"package": "good"}},
		{name: "get_codebase_map", args: map[string]any{"format": "json"}},
		{name: "project_info"},
		{name: "get_diagnostics"},
	}
	for _, test := range cases {
		tool, ok := tools[test.name]
		if !ok {
			t.Fatalf("%s is not registered", test.name)
		}
		payload := decodePayload(t, mustRunTool(t, tool, test.args))
		if payload["partial"] != true {
			t.Fatalf("%s partial = %v: %+v", test.name, payload["partial"], payload)
		}
		excluded, ok := payload["excluded_packages"].([]any)
		if !ok || len(excluded) != len(idx.ExcludedPackages) {
			t.Fatalf("%s excluded_packages = %v, want %v", test.name, payload["excluded_packages"], idx.ExcludedPackages)
		}
		if test.name == "project_info" && payload["index_state"] != string(index.StatePartial) {
			t.Fatalf("project_info index_state = %v", payload["index_state"])
		}
	}
}
