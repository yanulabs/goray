package diff

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/yanulabs/goray/internal/index"
)

func writeImpactFile(t *testing.T, root, name, body string) {
	t.Helper()
	file := filepath.Join(root, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func gitImpactRun(t *testing.T, root string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", root}, args...)...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return strings.TrimSpace(string(out))
}

func commitImpactRepo(t *testing.T, root string) {
	t.Helper()
	gitImpactRun(t, root, "init", "-q")
	gitImpactRun(t, root, "config", "user.email", "test@example.com")
	gitImpactRun(t, root, "config", "user.name", "Test")
	gitImpactRun(t, root, "add", ".")
	gitImpactRun(t, root, "commit", "-q", "-m", "base")
}

func setupImpactRepo(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	writeImpactFile(t, root, "go.mod", "module example.com/impact\n\ngo 1.23\n")
	writeImpactFile(t, root, "api/api.go", `package api

func Stable(x int) int { return x }

func Removed() {}

func RenamedOld() int { return 1 }

func Untouched() int { return 2 }
`)
	writeImpactFile(t, root, "api/api_test.go", `package api

import "testing"

func TestStable(t *testing.T) {
	if Stable(1) != 1 {
		t.Fatal("stable")
	}
}

func TestUntouched(t *testing.T) {
	if Untouched() != 2 {
		t.Fatal("untouched")
	}
}
`)
	writeImpactFile(t, root, "cmd/app/main.go", `package main

import "example.com/impact/api"

func main() {
	_ = api.Stable(1)
}
`)
	commitImpactRepo(t, root)
	return root
}

func buildImpact(t *testing.T, root string, opts ChangeImpactOptions) ChangeImpactReport {
	t.Helper()
	report, err := BuildChangeImpactContext(context.Background(), Options{BaseRef: "HEAD", Path: root}, opts)
	if err != nil {
		t.Fatalf("BuildChangeImpactContext: %v", err)
	}
	return report
}

func findChange(t *testing.T, report ChangeImpactReport, id string) ChangedSymbol {
	t.Helper()
	for _, change := range report.Changes {
		if change.ID == id {
			return change
		}
	}
	t.Fatalf("change %q not found in %+v", id, changeIDs(report))
	return ChangedSymbol{}
}

func changeIDs(report ChangeImpactReport) []string {
	ids := make([]string, 0, len(report.Changes))
	for _, change := range report.Changes {
		ids = append(ids, change.Change+":"+change.ID)
	}
	return ids
}

func testNames(tests []index.TestReach) []string {
	names := make([]string, 0, len(tests))
	for _, test := range tests {
		names = append(names, test.Name)
	}
	return names
}

func TestParseGitDiffHunksAndRenames(t *testing.T) {
	output := `diff --git a/api/api.go b/api/api.go
index 1111111..2222222 100644
--- a/api/api.go
+++ b/api/api.go
@@ -3 +3,2 @@
-func Stable(x int) int { return x }
+func Stable(x int64) int64 { return x }
+
diff --git a/old/name.go b/new/name.go
similarity index 90%
rename from old/name.go
rename to new/name.go
--- a/old/name.go
+++ b/new/name.go
@@ -1,0 +2,2 @@
+
+func Added() {}
diff --git a/deleted.go b/deleted.go
deleted file mode 100644
--- a/deleted.go
+++ /dev/null
@@ -1,2 +0,0 @@
-package deleted
-
`
	files := parseGitDiff(output)
	if len(files) != 3 {
		t.Fatalf("files = %+v", files)
	}
	byPath := map[string]changedFileDiff{}
	for _, file := range files {
		byPath[file.Path] = file
	}
	modified, ok := byPath["api/api.go"]
	if !ok || modified.Status != ChangeModified || len(modified.Hunks) != 1 {
		t.Fatalf("modified = %+v", modified)
	}
	hunk := modified.Hunks[0]
	if hunk.OldStart != 3 || hunk.OldLines != 1 || hunk.NewStart != 3 || hunk.NewLines != 2 {
		t.Fatalf("hunk = %+v", hunk)
	}
	renamed, ok := byPath["new/name.go"]
	if !ok || renamed.Status != ChangeRenamed || renamed.OldPath != "old/name.go" {
		t.Fatalf("rename = %+v", renamed)
	}
	deleted, ok := byPath["deleted.go"]
	if !ok || deleted.Status != ChangeRemoved || deleted.RemovedLines != 2 {
		t.Fatalf("delete = %+v", deleted)
	}
}

func TestParseGitDiffHunkBodyHeadersDoNotCorruptFile(t *testing.T) {
	output := `diff --git a/api/api.go b/api/api.go
index 1111111..2222222 100644
--- a/api/api.go
+++ b/api/api.go
@@ -3 +3,2 @@
--- something
+++ something
@@ -8 +9 @@
--- /dev/null
+++ /dev/null
new file mode 100644
deleted file mode 100644
rename from wrong.go
rename to wrong.go
`
	files := parseGitDiff(output)
	if len(files) != 1 {
		t.Fatalf("files = %+v", files)
	}
	file := files[0]
	if file.Path != "api/api.go" || file.OldPath != "api/api.go" || file.Status != ChangeModified {
		t.Fatalf("file = %+v", file)
	}
	if len(file.Hunks) != 2 || file.AddedLines != 3 || file.RemovedLines != 2 {
		t.Fatalf("hunks = %+v added=%d removed=%d", file.Hunks, file.AddedLines, file.RemovedLines)
	}
}

func TestParseGitDiffHandlesOversizedLines(t *testing.T) {
	hugeLine := "+" + strings.Repeat("x", 4*1024*1024+100)
	output := strings.Join([]string{
		"diff --git a/big.go b/big.go",
		"--- a/big.go",
		"+++ b/big.go",
		"@@ -1 +1 @@",
		"-old",
		hugeLine,
		"diff --git a/after.go b/after.go",
		"--- a/after.go",
		"+++ b/after.go",
		"@@ -1 +1 @@",
		"-before",
		"+after",
		"",
	}, "\n")
	files := parseGitDiff(output)
	if len(files) != 2 {
		t.Fatalf("files = %d, want 2", len(files))
	}
	if files[0].Path != "after.go" || files[1].Path != "big.go" {
		t.Fatalf("paths = %q, %q", files[0].Path, files[1].Path)
	}
	if files[1].AddedLines != 1 || files[1].RemovedLines != 1 {
		t.Fatalf("big.go = %+v", files[1])
	}
}
