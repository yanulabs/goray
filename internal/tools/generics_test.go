package tools

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/yanulabs/goray/internal/index"
)

func buildGenericsToolFixture(t *testing.T) *index.Index {
	t.Helper()
	root := t.TempDir()
	files := map[string]string{
		"go.mod": "module example.com/toolgenerics\n\ngo 1.23\n",
		"ports/ports.go": `package ports

type Charger interface{ Charge(int) error }

type Reader[T any] interface{ Read() T }
`,
		"impls/impls.go": `package impls

type Box[T any] struct{ Value T }

func (b Box[T]) Charge(int) error { return nil }
func (b Box[T]) Read() T          { return b.Value }

type File struct{}

func (File) Read() []byte { return nil }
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

func TestFindImplementationsResolvesGenericInterface(t *testing.T) {
	idx := buildGenericsToolFixture(t)
	tool := projectionTool(t, idx, "find_implementations", nil)

	out := runToolJSON(t, tool, map[string]any{
		"symbol_id": "example.com/toolgenerics/ports.Reader",
	})
	raw, _ := out["implementations"].([]any)
	if len(raw) == 0 {
		t.Fatalf("generic interface returned no implementations: %v", out)
	}
	var typeIDs []string
	for _, item := range raw {
		match, _ := item.(map[string]any)
		typeID, _ := match["type_id"].(string)
		typeIDs = append(typeIDs, typeID)
	}
	for _, want := range []string{
		"example.com/toolgenerics/impls.Box",
		"example.com/toolgenerics/impls.File",
	} {
		if !slices.Contains(typeIDs, want) {
			t.Fatalf("find_implementations missed %s: %v", want, typeIDs)
		}
	}

	out = runToolJSON(t, tool, map[string]any{
		"symbol_id": "example.com/toolgenerics/impls.Box",
	})
	raw, _ = out["interfaces"].([]any)
	if len(raw) == 0 {
		t.Fatalf("generic type returned no interfaces: %v", out)
	}
	var ifaceIDs []string
	for _, item := range raw {
		match, _ := item.(map[string]any)
		ifaceID, _ := match["iface_id"].(string)
		ifaceIDs = append(ifaceIDs, ifaceID)
	}
	for _, want := range []string{
		"example.com/toolgenerics/ports.Charger",
		"example.com/toolgenerics/ports.Reader",
	} {
		if !slices.Contains(ifaceIDs, want) {
			t.Fatalf("find_implementations missed %s for Box: %v", want, ifaceIDs)
		}
	}
}
