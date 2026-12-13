package index

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

const sampleFixtureDir = "testdata/sample"

func BenchmarkBuildSampleIndex(b *testing.B) {
	ctx := context.Background()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := BuildWithOptionsContext(ctx, sampleFixtureDir, BuildOptions{}); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkBuildIncrementalSample(b *testing.B) {
	// Synthetic module with 11 independent packages: changing one file
	// keeps the affected closure well below the full-rebuild threshold.
	root := b.TempDir()
	files := map[string]string{
		"go.mod": "module example.com/incrbench\n\ngo 1.23\n",
	}
	for i := 0; i < 11; i++ {
		pkg := fmt.Sprintf("pkg%d", i)
		files[pkg+"/"+pkg+".go"] = fmt.Sprintf("package %s\n\nfunc V%d() int { return %d }\n", pkg, i, i)
	}
	for name, body := range files {
		path := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			b.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			b.Fatal(err)
		}
	}
	ctx := context.Background()
	prev, err := BuildWithOptionsContext(ctx, root, BuildOptions{})
	if err != nil {
		b.Fatal(err)
	}
	changed := []string{"pkg0/pkg0.go"}
	if _, used, _, err := BuildIncrementalContext(ctx, root, BuildOptions{}, prev, changed); err != nil || !used {
		b.Fatalf("incremental warmup: used=%v err=%v", used, err)
	}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, _, _, err := BuildIncrementalContext(ctx, root, BuildOptions{}, prev, changed); err != nil {
			b.Fatal(err)
		}
	}
}
