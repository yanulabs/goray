package diff

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/yanulabs/goray/internal/index"
)

func writeDiffRefFile(t *testing.T, root, name, body string) {
	t.Helper()
	path := filepath.Join(root, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func gitDiffRef(t *testing.T, root string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", root}, args...)...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return strings.TrimSpace(string(out))
}

func commitDiffRef(t *testing.T, root, message string) string {
	t.Helper()
	gitDiffRef(t, root, "add", "-A")
	gitDiffRef(t, root, "commit", "-q", "-m", message)
	return gitDiffRef(t, root, "rev-parse", "HEAD")
}

func setupDiffRefRepo(t *testing.T) (root, baseCommit string) {
	t.Helper()
	root = t.TempDir()
	writeDiffRefFile(t, root, "go.mod", "module example.com/refdiff\n\ngo 1.23\n")
	writeDiffRefFile(t, root, "cmd/app/main.go", `package main

import (
	"example.com/refdiff/api"
	"example.com/refdiff/modules/alpha/one"
)

func main() {
	_ = one.Use()
	_ = api.Stable(1)
}
`)
	writeDiffRefFile(t, root, "api/api.go", `package api

type Removed struct{}

func Stable(x int) int { return x }
`)
	writeDiffRefFile(t, root, "modules/alpha/one/one.go", `package one

import "example.com/refdiff/modules/beta/one"

func Use() int { return one.Value() }
`)
	writeDiffRefFile(t, root, "modules/alpha/two/two.go", "package two\n\nfunc Value() int { return 2 }\n")
	writeDiffRefFile(t, root, "modules/beta/one/one.go", "package one\n\nfunc Value() int { return 1 }\n")
	writeDiffRefFile(t, root, "internal/dead/dead.go", "package dead\n\nfunc UsedByNothing() {}\n")

	gitDiffRef(t, root, "init", "-q")
	gitDiffRef(t, root, "config", "user.email", "test@example.com")
	gitDiffRef(t, root, "config", "user.name", "Test")
	baseCommit = commitDiffRef(t, root, "base")
	return root, baseCommit
}

func commitDiffRefHead(t *testing.T, root string) string {
	t.Helper()
	writeDiffRefFile(t, root, "api/api.go", `package api

func Stable(x int64) int64 { return x }
`)
	writeDiffRefFile(t, root, "modules/beta/two/two.go", `package two

import "example.com/refdiff/modules/alpha/two"

func Value() int { return two.Value() }
`)
	writeDiffRefFile(t, root, "internal/dead/dead.go", `package dead

func UsedByNothing() {}

func newDeadHelper() {}
`)
	return commitDiffRef(t, root, "head")
}

func assertDiffRefWorktrees(t *testing.T, root string) {
	t.Helper()
	list := gitDiffRef(t, root, "worktree", "list", "--porcelain")
	if strings.Count(list, "worktree ") != 1 || strings.Contains(list, "goray-diff-") {
		t.Fatalf("leaked worktrees:\n%s", list)
	}
}

func TestBuildContextTwoRefsUsesCommitsAndCleansUp(t *testing.T) {
	root, baseCommit := setupDiffRefRepo(t)
	headCommit := commitDiffRefHead(t, root)
	writeDiffRefFile(t, root, "api/uncommitted.go", "package api\n\nfunc Uncommitted() {}\n")

	report, err := BuildContext(context.Background(), Options{
		BaseRef: baseCommit,
		HeadRef: headCommit,
		Path:    root,
	})
	if err != nil {
		t.Fatalf("BuildContext: %v", err)
	}
	if report.BaseRef != baseCommit || report.HeadRef != headCommit {
		t.Fatalf("refs = %q/%q, want %q/%q", report.BaseRef, report.HeadRef, baseCommit, headCommit)
	}
	if report.BaseCommit != baseCommit || report.Head != headCommit {
		t.Fatalf("commits = %q/%q, want %q/%q", report.BaseCommit, report.Head, baseCommit, headCommit)
	}
	if len(report.Cycles.New) == 0 {
		t.Fatalf("new cycles missing: %+v", report.Cycles)
	}
	if len(report.API.Removed) == 0 || report.API.Removed[0].Name != "Removed" {
		t.Fatalf("removed API = %+v", report.API.Removed)
	}
	if len(report.API.Modified) == 0 || report.API.Modified[0].Name != "Stable" {
		t.Fatalf("modified API = %+v", report.API.Modified)
	}
	if len(report.Dead.New) == 0 || report.Dead.New[0].Name != "newDeadHelper" {
		t.Fatalf("new dead code = %+v", report.Dead.New)
	}
	for _, added := range report.API.Added {
		if added.Name == "Uncommitted" {
			t.Fatalf("two-ref diff included uncommitted working-tree file: %+v", added)
		}
	}
	for _, removed := range report.API.Removed {
		if removed.Name == "Uncommitted" {
			t.Fatalf("two-ref diff used the working tree as head: %+v", removed)
		}
	}

	status := gitDiffRef(t, root, "status", "--porcelain")
	if !strings.Contains(status, "?? api/uncommitted.go") {
		t.Fatalf("working tree was modified:\n%s", status)
	}
	if head := gitDiffRef(t, root, "rev-parse", "HEAD"); head != headCommit {
		t.Fatalf("HEAD moved to %s, want %s", head, headCommit)
	}
	assertDiffRefWorktrees(t, root)
}

func TestBuildContextTwoRefsCleansBothWorktreesOnHeadFailure(t *testing.T) {
	root := t.TempDir()
	writeDiffRefFile(t, root, "go.mod", "module example.com/brokenhead\n\ngo 1.23\n")
	writeDiffRefFile(t, root, "a/a.go", "package a\n\nfunc Fine() int { return 1 }\n")
	gitDiffRef(t, root, "init", "-q")
	gitDiffRef(t, root, "config", "user.email", "test@example.com")
	gitDiffRef(t, root, "config", "user.name", "Test")
	baseCommit := commitDiffRef(t, root, "base")

	writeDiffRefFile(t, root, "a/a.go", "package a\n\nfunc Broken() int { return \"x\" }\n")
	headCommit := commitDiffRef(t, root, "broken head")

	_, err := BuildContext(context.Background(), Options{
		BaseRef: baseCommit,
		HeadRef: headCommit,
		Path:    root,
	})
	if err == nil || !strings.Contains(err.Error(), "index head ref") {
		t.Fatalf("BuildContext error = %v, want index head ref failure", err)
	}
	assertDiffRefWorktrees(t, root)
}

func TestBuildContextRejectsUnknownHeadRef(t *testing.T) {
	root, baseCommit := setupDiffRefRepo(t)
	_, err := BuildContext(context.Background(), Options{
		BaseRef: baseCommit,
		HeadRef: "does-not-exist",
		Path:    root,
	})
	var usage *UsageError
	if !errors.As(err, &usage) || !strings.Contains(usage.Message, "head ref") {
		t.Fatalf("error = %v, want head ref usage error", err)
	}
	assertDiffRefWorktrees(t, root)
}

func TestBuildWithHeadContextHonorsHeadRef(t *testing.T) {
	root, baseCommit := setupDiffRefRepo(t)
	headCommit := commitDiffRefHead(t, root)
	// The live snapshot is built before more working-tree changes appear; the
	// head_ref comparison must still use the committed head.
	live, err := index.BuildWithOptionsContext(context.Background(), root, index.BuildOptions{})
	if err != nil {
		t.Fatal(err)
	}
	writeDiffRefFile(t, root, "api/uncommitted.go", "package api\n\nfunc Uncommitted() {}\n")

	report, err := BuildWithHeadContext(context.Background(), Options{
		BaseRef: baseCommit,
		HeadRef: headCommit,
		Path:    root,
	}, live)
	if err != nil {
		t.Fatalf("BuildWithHeadContext: %v", err)
	}
	if report.HeadRef != headCommit || report.Head != headCommit || report.BaseCommit != baseCommit {
		t.Fatalf("refs = %+v, want base %s head %s", report, baseCommit, headCommit)
	}
	if len(report.API.Modified) == 0 || report.API.Modified[0].Name != "Stable" {
		t.Fatalf("modified API = %+v", report.API.Modified)
	}
	assertDiffRefWorktrees(t, root)
}
