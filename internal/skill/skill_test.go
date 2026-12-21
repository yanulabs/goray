package skill

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

func TestEmbeddedSkillMatchesRepositoryCopy(t *testing.T) {
	t.Parallel()
	repoPath := filepath.Join("..", "..", ".opencode", "skills", "goray", "SKILL.md")
	want, err := os.ReadFile(repoPath)
	if err != nil {
		t.Fatalf("read repository skill: %v", err)
	}
	got := Content()
	if !bytes.Equal(got, want) {
		t.Fatalf("embedded SKILL.md differs from %s (embedded %d bytes, repository %d bytes)", repoPath, len(got), len(want))
	}
	if len(got) == 0 {
		t.Fatal("embedded skill is empty")
	}
}

func TestContentReturnsCopy(t *testing.T) {
	t.Parallel()
	first := Content()
	if len(first) == 0 {
		t.Fatal("embedded skill is empty")
	}
	original := first[0]
	first[0] = 'X'
	if Content()[0] != original {
		t.Fatal("mutating Content() result changed the embedded content")
	}
}
