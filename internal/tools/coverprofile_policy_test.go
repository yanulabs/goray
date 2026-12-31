package tools

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/yanulabs/goray/internal/index"
	"github.com/yanulabs/goray/internal/mcp"
	"github.com/yanulabs/goray/internal/render"
)

func toolWithPolicy(t *testing.T, idx *index.Index, name string, policy Policy) mcp.Tool {
	t.Helper()
	for _, tool := range NewWithPolicy(staticIndexer{idx: idx}, render.NewRegistry(), nil, nil, policy) {
		if tool.Name == name {
			return tool
		}
	}
	t.Fatalf("tool %q not registered", name)
	return mcp.Tool{}
}

func TestReadOnlyCoverageToolsRejectProfilesOutsideAllowedRoots(t *testing.T) {
	idx := buildToolFixture(t)
	policy := Policy{AllowedRoots: []string{idx.RootDir}}
	outsideProfile := filepath.Join(t.TempDir(), "outside.out")
	if err := os.WriteFile(outsideProfile, []byte("mode: set\npkg.go:1.1,1.5 1 1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	module := idx.SortedModuleNames()[0]
	cases := []struct {
		name string
		args map[string]any
	}{
		{name: "get_hotspots", args: map[string]any{"coverprofile": outsideProfile}},
		{name: "get_codebase_map", args: map[string]any{"format": "json", "coverprofile": outsideProfile}},
		{name: "get_module_overview", args: map[string]any{"module": module, "format": "json", "coverprofile": outsideProfile}},
		{name: "get_architecture_diff", args: map[string]any{"base_ref": "HEAD", "coverprofile": outsideProfile}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tool := toolWithPolicy(t, idx, tc.name, policy)
			text, failed := tool.Run(context.Background(), tc.args)
			if !failed || !strings.Contains(text, "outside --allowed-roots") {
				t.Fatalf("%s outside profile = %q failed=%v", tc.name, text, failed)
			}
		})
	}
}

func TestCoverProfileAllowedRootsRejectsSymlinkEscape(t *testing.T) {
	idx := buildToolFixture(t)
	outsideProfile := filepath.Join(t.TempDir(), "outside.out")
	if err := os.WriteFile(outsideProfile, []byte("mode: set\npkg.go:1.1,1.5 1 1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(idx.RootDir, "link.out")
	if err := os.Symlink(outsideProfile, link); err != nil {
		t.Fatal(err)
	}
	tool := toolWithPolicy(t, idx, "get_hotspots", Policy{AllowedRoots: []string{idx.RootDir}})
	text, failed := tool.Run(context.Background(), map[string]any{"coverprofile": link})
	if !failed || !strings.Contains(text, "outside --allowed-roots") {
		t.Fatalf("symlink profile = %q failed=%v", text, failed)
	}
}

func TestCoverProfileAllowedRootsDoesNotFallbackToCwdOutsideRoots(t *testing.T) {
	idx := buildToolFixture(t)
	outsideDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(outsideDir, "fallback.out"), []byte("mode: set\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Chdir(outsideDir)
	tool := toolWithPolicy(t, idx, "get_hotspots", Policy{AllowedRoots: []string{idx.RootDir}})
	text, failed := tool.Run(context.Background(), map[string]any{"coverprofile": "fallback.out"})
	if !failed || !strings.Contains(text, "outside --allowed-roots") {
		t.Fatalf("relative cwd fallback = %q failed=%v", text, failed)
	}
}

func TestCoverProfileAllowedRootsAcceptsRelativePathInProjectRoot(t *testing.T) {
	idx := buildToolFixture(t)
	rootProfile := filepath.Join(idx.RootDir, "cover.out")
	if err := os.WriteFile(rootProfile, []byte("mode: set\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	outsideDir := t.TempDir()
	const secret = "OUTSIDE_SECRET_COVER_CONTENT"
	if err := os.WriteFile(filepath.Join(outsideDir, "cover.out"), []byte(secret+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Chdir(outsideDir)
	tool := toolWithPolicy(t, idx, "get_hotspots", Policy{AllowedRoots: []string{idx.RootDir}})
	text, failed := tool.Run(context.Background(), map[string]any{"coverprofile": "cover.out"})
	if failed {
		t.Fatalf("root profile failed: %s", text)
	}
	if strings.Contains(text, secret) {
		t.Fatalf("profile resolution fell back to cwd outside allowed roots: %s", text)
	}
	if !strings.Contains(text, `"coverage_mode":"set"`) && !strings.Contains(text, `"coverage_mode": "set"`) {
		t.Fatalf("root profile was not loaded: %s", text)
	}
}

func TestCoverageWarningsDoNotLeakProfileContent(t *testing.T) {
	idx := buildToolFixture(t)
	const secret = "TOP_SECRET_TOOL_COVER_CONTENT_123456"
	profile := filepath.Join(idx.RootDir, "bad.out")
	if err := os.WriteFile(profile, []byte(secret+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	tool := toolWithPolicy(t, idx, "get_hotspots", Policy{AllowedRoots: []string{idx.RootDir}})
	text, failed := tool.Run(context.Background(), map[string]any{"coverprofile": profile})
	if failed {
		t.Fatalf("malformed profile should warn, not fail: %s", text)
	}
	if strings.Contains(text, secret) {
		t.Fatalf("coverage_warnings leaked file content: %s", text)
	}
	if !strings.Contains(text, "malformed mode header") {
		t.Fatalf("missing malformed header warning: %s", text)
	}
}
