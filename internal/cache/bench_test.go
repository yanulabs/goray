package cache

import (
	"context"
	"fmt"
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

type benchSyncFixture struct {
	root *index.Index
	alt  *index.Index
	a    *index.Index
	b    *index.Index
}

func writeBenchModule(b *testing.B, root string, size int) string {
	b.Helper()
	write := func(name, body string) {
		path := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			b.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			b.Fatal(err)
		}
	}
	write("go.mod", "module example.com/syncbench\n\ngo 1.23\n")
	leafFile := ""
	for i := 0; i < size; i++ {
		pkg := fmt.Sprintf("p%03d", i)
		imports := ""
		usePrev := ""
		if i > 0 {
			imports = fmt.Sprintf("import prev \"example.com/syncbench/p%03d\"\n\n", i-1)
			usePrev = "func UsePrev() int { return prev.Alpha() }\n\n"
		}
		body := fmt.Sprintf("package %s\n\n%s%sfunc Alpha() int { return %d }\n\nfunc Beta() int { return Alpha() + 1 }\n\nfunc Gamma() int { return Beta() + 1 }\n",
			pkg, imports, usePrev, 1)
		name := pkg + "/" + pkg + ".go"
		write(name, body)
		if i == size-1 {
			leafFile = filepath.Join(root, filepath.FromSlash(name))
		}
	}
	return leafFile
}

func newBenchSyncFixture(b *testing.B, size int) benchSyncFixture {
	b.Helper()
	dir := b.TempDir()
	leafFile := writeBenchModule(b, dir, size)
	prev, err := index.BuildWithOptionsContext(context.Background(), dir, index.BuildOptions{})
	if err != nil {
		b.Fatal(err)
	}
	leafPkg := fmt.Sprintf("p%03d", size-1)
	leafBody := func(value int) string {
		return fmt.Sprintf("package %s\n\nimport prev \"example.com/syncbench/p%03d\"\n\nfunc UsePrev() int { return prev.Alpha() }\n\nfunc Alpha() int { return %d }\n\nfunc Beta() int { return Alpha() + 1 }\n\nfunc Gamma() int { return Beta() + 1 }\n",
			leafPkg, size-2, value)
	}
	writeLeaf := func(value int) *index.Index {
		if err := os.WriteFile(leafFile, []byte(leafBody(value)), 0o644); err != nil {
			b.Fatal(err)
		}
		next, used, _, err := index.BuildIncrementalContext(context.Background(), dir, index.BuildOptions{}, prev, []string{leafFile})
		if err != nil {
			b.Fatal(err)
		}
		if !used {
			b.Fatalf("expected incremental rebuild for %s", leafFile)
		}
		return next
	}
	idxA := writeLeaf(2)
	idxB := writeLeaf(3)
	alt, err := index.BuildWithOptionsContext(context.Background(), dir, index.BuildOptions{})
	if err != nil {
		b.Fatal(err)
	}
	return benchSyncFixture{root: prev, alt: alt, a: idxA, b: idxB}
}

func openBenchSyncCache(b *testing.B, idx *index.Index) *Cache {
	b.Helper()
	c, err := Open(filepath.Join(b.TempDir(), "bench.db"))
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() { _ = c.Close() })
	if err := c.Sync(context.Background(), idx); err != nil {
		b.Fatal(err)
	}
	return c
}

func BenchmarkCacheSyncSizes(b *testing.B) {
	for _, size := range []int{10, 100, 500} {
		b.Run(fmt.Sprintf("packages-%d", size), func(b *testing.B) {
			fixture := newBenchSyncFixture(b, size)
			ctx := context.Background()
			b.Run("full", func(b *testing.B) {
				c := openBenchSyncCache(b, fixture.root)
				b.ResetTimer()
				for i := 0; i < b.N; i++ {
					// Alternate distinct full snapshots so the same-snapshot
					// no-op fast path does not mask full sync cost.
					next := fixture.alt
					if i%2 == 1 {
						next = fixture.root
					}
					if err := c.Sync(ctx, next); err != nil {
						b.Fatal(err)
					}
				}
			})
			b.Run("incremental", func(b *testing.B) {
				c := openBenchSyncCache(b, fixture.root)
				b.ResetTimer()
				for i := 0; i < b.N; i++ {
					// a and b are siblings built from root. Restore root
					// outside the timed section so each incremental sync's
					// base matches the persisted working snapshot.
					b.StopTimer()
					if err := c.Sync(ctx, fixture.root); err != nil {
						b.Fatal(err)
					}
					b.StartTimer()
					next := fixture.a
					if i%2 == 1 {
						next = fixture.b
					}
					if err := c.Sync(ctx, next); err != nil {
						b.Fatal(err)
					}
				}
			})
		})
	}
}
