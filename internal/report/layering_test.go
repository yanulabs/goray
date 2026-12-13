package report

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/yanulabs/goray/internal/index"
)

func TestReportIncludesLayeringViolations(t *testing.T) {
	dir := t.TempDir()
	files := map[string]string{
		"go.mod": "module example.com/reportlayers\n\ngo 1.23\n",
		"api/api.go": `package api

func Value() int { return 1 }
`,
		"cmd/app/main.go": `package main

import "example.com/reportlayers/api"

func main() { _ = api.Value() }
`,
		".goray.yml": `rules:
  layers:
    cmd: ["cmd/**"]
    api: ["api/**"]
  deny:
    - name: cmd-no-api
      from: cmd
      to: api
`,
	}
	for name, body := range files {
		path := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	idx, err := index.BuildWithOptionsContext(context.Background(), dir, index.BuildOptions{})
	if err != nil {
		t.Fatal(err)
	}
	data, err := Build(context.Background(), idx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !data.Layering.Configured || data.Layering.Total != 1 || len(data.Layering.Violations) != 1 {
		t.Fatalf("layering payload = %+v", data.Layering)
	}
	violation := data.Layering.Violations[0]
	if violation.Rule != "cmd-no-api" || violation.File != "cmd/app/main.go" || violation.Line != 3 {
		t.Fatalf("violation = %+v", violation)
	}

	section, err := MarkdownSummaries(context.Background(), idx, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"## Architecture Rules", "cmd-no-api", "cmd/app/main.go:3"} {
		if !strings.Contains(section, want) {
			t.Fatalf("markdown missing %q:\n%s", want, section)
		}
	}
}
