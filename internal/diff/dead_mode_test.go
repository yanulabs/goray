package diff

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/yanulabs/goray/internal/index"
)

func buildDeadModeIndex(t *testing.T, files map[string]string) *index.Index {
	t.Helper()
	dir := t.TempDir()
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
	return idx
}

func TestDeadCodeUnreachableGateMode(t *testing.T) {
	base := buildDeadModeIndex(t, map[string]string{
		"go.mod":              "module example.com/deadmode\n\ngo 1.23\n",
		"internal/lib/lib.go": "package lib\n\nfunc Used() {}\n",
		"cmd/app/main.go":     "package main\n\nimport \"example.com/deadmode/internal/lib\"\n\nfunc main() { lib.Used() }\n",
	})
	head := buildDeadModeIndex(t, map[string]string{
		"go.mod": "module example.com/deadmode\n\ngo 1.23\n",
		"internal/lib/lib.go": `package lib

func Used() {}

func MutualA() { MutualB() }

func MutualB() { MutualA() }
`,
		"cmd/app/main.go": "package main\n\nimport \"example.com/deadmode/internal/lib\"\n\nfunc main() { lib.Used() }\n",
	})

	unreferenced := compareDeadCode(base, head, "")
	for _, item := range unreferenced.New {
		if item.Name == "MutualA" || item.Name == "MutualB" {
			t.Fatalf("mutual cluster in unreferenced dead.New: %+v", unreferenced.New)
		}
	}

	unreachable := compareDeadCode(base, head, index.DeadCodeUnreachable)
	found := map[string]bool{}
	for _, item := range unreachable.New {
		found[item.Name] = true
	}
	if !found["MutualA"] || !found["MutualB"] {
		t.Fatalf("mutual cluster missing from unreachable dead.New: %+v", unreachable.New)
	}
	if !GateTriggered(Report{Dead: unreachable}, GateDeadCodeUnreachable) {
		t.Fatal("dead_code_unreachable gate not triggered by unreachable findings")
	}
	if !GateTriggered(Report{Dead: unreachable}, GateDeadCode) {
		t.Fatal("dead_code gate alias not triggered by unreachable findings")
	}

	gates, err := NormalizeGates([]string{"dead_code_unreachable"})
	if err != nil || len(gates) != 1 || gates[0] != GateDeadCodeUnreachable {
		t.Fatalf("NormalizeGates = %v, %v", gates, err)
	}
}
