package diff

import (
	"os"
	"path/filepath"
	"testing"
)

func TestResolveDiffCoverProfilesRejectsRelativeTraversal(t *testing.T) {
	parent := t.TempDir()
	base := filepath.Join(parent, "project")
	if err := os.MkdirAll(filepath.Join(base, "pkg"), 0o755); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(parent, "outside.out")
	if err := os.WriteFile(outside, []byte("mode: set\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	local := filepath.Join(base, "pkg", "cover.out")
	if err := os.WriteFile(local, []byte("mode: set\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	got := resolveDiffCoverProfiles(base, []string{
		"../outside.out",
		"pkg/../../outside.out",
		"pkg/cover.out",
	})
	if len(got) != 3 {
		t.Fatalf("resolved profiles = %v", got)
	}
	for i, traversal := range []string{"../outside.out", "pkg/../../outside.out"} {
		if got[i] != traversal {
			t.Fatalf("traversal %q resolved to %q, want untouched", traversal, got[i])
		}
		if filepath.IsAbs(got[i]) {
			t.Fatalf("traversal %q resolved to absolute path %q", traversal, got[i])
		}
	}
	if got[2] != local || !filepath.IsAbs(got[2]) {
		t.Fatalf("local profile resolved to %q, want %q", got[2], local)
	}
}
