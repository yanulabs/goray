package cache

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/yanulabs/goray/internal/index"
)

func benchCacheIndex(b *testing.B) (*Cache, *index.Index) {
	b.Helper()
	dir := b.TempDir()
	files := map[string]string{
		"go.mod": "module example.com/bench\n\ngo 1.23\n",
		"a/a.go": "package a\n\nfunc A() int { return 1 }\n\nfunc B() int { return A() }\n",
		"b/b.go": "package b\n\nimport \"example.com/bench/a\"\n\nfunc C() int { return a.A() }\n",
	}
	for name, body := range files {
		path := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			b.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			b.Fatal(err)
		}
	}
	idx, err := index.BuildWithOptionsContext(context.Background(), dir, index.BuildOptions{})
	if err != nil {
		b.Fatal(err)
	}
	c, err := Open(":memory:")
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() { _ = c.Close() })
	if err := c.Sync(context.Background(), idx); err != nil {
		b.Fatal(err)
	}
	return c, idx
}

func BenchmarkCacheSync(b *testing.B) {
	c, idx := benchCacheIndex(b)
	ctx := context.Background()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if err := c.Sync(ctx, idx); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkCacheStats(b *testing.B) {
	c, _ := benchCacheIndex(b)
	ctx := context.Background()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := c.Stats(ctx); err != nil {
			b.Fatal(err)
		}
	}
}
