package report

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/yanulabs/goray/internal/index"
)

func TestHTMLReportExecutedCoverageFields(t *testing.T) {
	dir := t.TempDir()
	files := map[string]string{
		"go.mod": "module example.com/reportcov\n\ngo 1.23\n",
		"a/a.go": "package a\n\nfunc Leaf() int {\n\treturn 1\n}\n",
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
	profile := filepath.Join(t.TempDir(), "cover.out")
	if err := os.WriteFile(profile, []byte("mode: set\nexample.com/reportcov/a/a.go:4.2,4.10 1 1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	idx, err := index.BuildWithOptionsContext(context.Background(), dir, index.BuildOptions{CoverProfile: profile})
	if err != nil {
		t.Fatal(err)
	}
	data, err := Build(context.Background(), idx, nil)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, row := range data.Symbols {
		if row.ID != "sym:example.com/reportcov/a.Leaf" {
			continue
		}
		found = true
		if row.Executed == nil || !*row.Executed || row.CoveragePct == nil || *row.CoveragePct != 100 {
			t.Fatalf("Leaf coverage fields = executed %v pct %v", row.Executed, row.CoveragePct)
		}
		if row.TestCovered == nil || *row.TestCovered {
			t.Fatalf("Leaf static test_covered = %v", row.TestCovered)
		}
	}
	if !found {
		t.Fatal("Leaf symbol missing from report")
	}
}
