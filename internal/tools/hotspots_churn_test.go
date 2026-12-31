package tools

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/yanulabs/goray/internal/index"
	"github.com/yanulabs/goray/internal/mcp"
	"github.com/yanulabs/goray/internal/render"
)

func hotspotToolForIndex(t *testing.T, idx *index.Index) mcp.Tool {
	t.Helper()
	for _, tool := range NewWithPolicy(staticIndexer{idx: idx}, render.NewRegistry(), nil, nil, Policy{}) {
		if tool.Name == "get_hotspots" {
			return tool
		}
	}
	t.Fatal("get_hotspots not registered")
	return mcp.Tool{}
}

func runHotspotTool(t *testing.T, tool mcp.Tool, args map[string]any) (map[string]any, []map[string]any) {
	t.Helper()
	text, failed := tool.Run(context.Background(), args)
	if failed {
		t.Fatalf("get_hotspots(%v) failed: %s", args, text)
	}
	var out map[string]any
	if err := json.Unmarshal([]byte(text), &out); err != nil {
		t.Fatal(err)
	}
	rawItems, _ := out["items"].([]any)
	items := make([]map[string]any, 0, len(rawItems))
	for _, raw := range rawItems {
		item, _ := raw.(map[string]any)
		items = append(items, item)
	}
	return out, items
}

func toolChurnGit(t *testing.T, dir string, env []string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	cmd.Env = append(os.Environ(), env...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func writeToolChurnFile(t *testing.T, root, rel, body string) {
	t.Helper()
	path := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func toolChurnCommit(t *testing.T, root, author, email, date, message string, files map[string]string) {
	t.Helper()
	paths := make([]string, 0, len(files))
	for rel, body := range files {
		writeToolChurnFile(t, root, rel, body)
		paths = append(paths, rel)
	}
	sort.Strings(paths)
	env := []string{
		"GIT_AUTHOR_NAME=" + author,
		"GIT_AUTHOR_EMAIL=" + email,
		"GIT_COMMITTER_NAME=" + author,
		"GIT_COMMITTER_EMAIL=" + email,
		"GIT_AUTHOR_DATE=" + date,
		"GIT_COMMITTER_DATE=" + date,
	}
	toolChurnGit(t, root, env, append([]string{"add", "--"}, paths...)...)
	toolChurnGit(t, root, env, "commit", "-q", "-m", message)
}

func toolChurnRepo(t *testing.T) string {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	root := t.TempDir()
	toolChurnGit(t, root, nil, "init", "-q")
	toolChurnGit(t, root, nil, "config", "user.email", "test@example.com")
	toolChurnGit(t, root, nil, "config", "user.name", "Test")
	hot := `package pkg

func Hot() int {
	if true { return 1 }
	if true { return 2 }
	if true { return 3 }
	return 0
}
`
	stable := `package pkg

func Stable() int {
	if true { return 1 }
	if true { return 2 }
	if true { return 3 }
	if true { return 4 }
	if true { return 5 }
	return 0
}
`
	old := `package pkg

func Old() int {
	if true { return 1 }
	if true { return 2 }
	return 0
}
`
	toolChurnCommit(t, root, "Dave", "dave@example.com", "2020-01-15T12:00:00Z", "old", map[string]string{
		"go.mod":     "module example.com/toolchurn\n\ngo 1.23\n",
		"pkg/old.go": old,
	})
	toolChurnCommit(t, root, "Alice", "alice@example.com", "2020-05-20T12:00:00Z", "hot", map[string]string{
		"pkg/hot.go": hot,
	})
	toolChurnCommit(t, root, "Carol", "carol@example.com", "2020-05-22T12:00:00Z", "stable", map[string]string{
		"pkg/stable.go": stable,
	})
	toolChurnCommit(t, root, "Bob", "bob@example.com", "2020-05-25T12:00:00Z", "hot2", map[string]string{
		"pkg/hot.go": hot + "\n// commit 2\n",
	})
	toolChurnCommit(t, root, "Alice", "alice@example.com", "2020-05-30T12:00:00Z", "hot3", map[string]string{
		"pkg/hot.go": hot + "\n// commit 2\n// commit 3\n",
	})
	toolChurnCommit(t, root, "Alice", "alice@example.com", "2020-06-01T12:00:00Z", "head", map[string]string{
		"README.md": "tool churn fixture\n",
	})
	return root
}

func TestHotspotsToolChurnAndSince(t *testing.T) {
	root := toolChurnRepo(t)
	idx, err := index.BuildWithOptionsContext(context.Background(), root, index.BuildOptions{})
	if err != nil {
		t.Fatal(err)
	}
	tool := hotspotToolForIndex(t, idx)

	out, items := runHotspotTool(t, tool, map[string]any{
		"target": "file", "sort_by": "churn_risk",
	})
	if out["sort_by"] != "churn_risk" {
		t.Fatalf("sort_by = %v", out["sort_by"])
	}
	if _, ok := out["warning"]; ok {
		t.Fatalf("unexpected warning in git repo: %v", out["warning"])
	}
	if len(items) < 2 || items[0]["name"] != "pkg/hot.go" {
		t.Fatalf("churn_risk file order = %v", items)
	}
	if items[0]["churn"] != float64(5) || items[0]["commits"] != float64(3) ||
		items[0]["authors"] != float64(2) || items[0]["churn_risk"] != float64(20) {
		t.Fatalf("hot.go fields = %v", items[0])
	}

	out, items = runHotspotTool(t, tool, map[string]any{
		"target": "file", "since": "150d",
	})
	if out["since"] != "150d" {
		t.Fatalf("since echo = %v", out["since"])
	}
	var old map[string]any
	for _, item := range items {
		if item["name"] == "pkg/old.go" {
			old = item
		}
	}
	if old == nil || old["churn"] != float64(2) || old["commits"] != float64(1) || old["churn_risk"] != float64(6) {
		t.Fatalf("old.go with since=150d = %v", old)
	}

	_, items = runHotspotTool(t, tool, map[string]any{
		"target": "file", "since": "5d",
	})
	var hot map[string]any
	for _, item := range items {
		if item["name"] == "pkg/hot.go" {
			hot = item
		}
	}
	if hot == nil || hot["commits"] != float64(1) || hot["churn"] != float64(2) {
		t.Fatalf("hot.go with since=5d = %v", hot)
	}

	if _, failed := tool.Run(context.Background(), map[string]any{"since": "bogus"}); !failed {
		t.Fatal("invalid since should fail")
	}
}

func TestHotspotsToolChurnUnavailableOutsideGit(t *testing.T) {
	dir := t.TempDir()
	writeToolChurnFile(t, dir, "go.mod", "module example.com/toolnogit\n\ngo 1.23\n")
	writeToolChurnFile(t, dir, "pkg/stable.go", `package pkg

func Stable() int {
	if true { return 1 }
	if true { return 2 }
	if true { return 3 }
	if true { return 4 }
	if true { return 5 }
	return 0
}
`)
	writeToolChurnFile(t, dir, "pkg/hot.go", `package pkg

func Hot() int {
	if true { return 1 }
	if true { return 2 }
	if true { return 3 }
	return 0
}
`)
	idx, err := index.BuildWithOptionsContext(context.Background(), dir, index.BuildOptions{})
	if err != nil {
		t.Fatal(err)
	}
	tool := hotspotToolForIndex(t, idx)

	out, items := runHotspotTool(t, tool, map[string]any{"target": "func"})
	warning, _ := out["warning"].(string)
	if warning == "" {
		t.Fatalf("outside git response missing warning: %v", out)
	}
	if len(items) < 2 || items[0]["name"] != "Stable" {
		t.Fatalf("outside git default order = %v", items)
	}
	for _, item := range items {
		for _, key := range []string{"churn", "commits", "authors", "churn_risk", "warning"} {
			if _, ok := item[key]; ok {
				t.Fatalf("outside git item has %s: %v", key, item)
			}
		}
	}
	fallbackOut, fallback := runHotspotTool(t, tool, map[string]any{"target": "func", "sort_by": "churn_risk"})
	if fallbackOut["warning"] != warning {
		t.Fatalf("warning changed across calls: %v vs %v", fallbackOut["warning"], warning)
	}
	if len(fallback) < 2 || fallback[0]["name"] != "Stable" {
		t.Fatalf("outside git churn_risk fallback = %v", fallback)
	}
}
