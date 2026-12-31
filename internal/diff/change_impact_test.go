package diff

import (
	"context"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestChangeImpactModifiedFunctionReportsOnlyRelatedWork(t *testing.T) {
	root := setupImpactRepo(t)
	writeImpactFile(t, root, "api/api.go", `package api

func Stable(x int) int { return x + 1 }

func Removed() {}

func RenamedOld() int { return 1 }

func Untouched() int { return 2 }
`)

	report := buildImpact(t, root, ChangeImpactOptions{})
	if report.BaseRef != "HEAD" || report.HeadRef != "working tree" {
		t.Fatalf("refs = %q/%q", report.BaseRef, report.HeadRef)
	}
	if report.BaseCommit == "" || report.Head == "" || report.BaseCommit != gitImpactRun(t, root, "rev-parse", "HEAD") {
		t.Fatalf("commits = %q/%q", report.BaseCommit, report.Head)
	}
	if report.Summary.ChangedSymbols != 1 || report.Summary.Modified != 1 {
		t.Fatalf("summary = %+v changes=%v", report.Summary, changeIDs(report))
	}
	if len(report.Changes) != 1 {
		t.Fatalf("changes = %v, want only Stable", changeIDs(report))
	}
	change := report.Changes[0]
	if change.ID != "example.com/impact/api.Stable" || change.Name != "Stable" || change.Change != ChangeModified {
		t.Fatalf("change = %+v", change)
	}
	if !change.ExportedAPI || change.BreakingAPI || change.APIChange != "" {
		t.Fatalf("body-only API flags = %+v", change)
	}
	if len(change.Impact.DirectReferences) == 0 {
		t.Fatalf("direct references missing: %+v", change.Impact)
	}
	direct := map[string]bool{}
	for _, ref := range change.Impact.DirectReferences {
		direct[ref.FromFuncID] = true
	}
	if !direct["example.com/impact/api.TestStable"] || !direct["example.com/impact/cmd/app.main"] {
		t.Fatalf("direct callers = %+v", change.Impact.DirectReferences)
	}
	if names := testNames(change.Tests); !reflect.DeepEqual(names, []string{"TestStable"}) {
		t.Fatalf("tests = %v", names)
	}
	if len(change.Impact.TestsToRun) != 1 || change.Impact.TestsToRun[0].Name != "TestStable" {
		t.Fatalf("impact tests_to_run = %+v", change.Impact.TestsToRun)
	}
	if change.Impact.TestsToRunTruncated {
		t.Fatal("unexpected impact tests_to_run truncation")
	}
	if !reflect.DeepEqual(report.TestPackages, []string{"./api"}) && !reflect.DeepEqual(report.TestPackages, []string{".", "./api"}) {
		t.Fatalf("test packages = %v", report.TestPackages)
	}
	if len(report.Tests) != 1 || report.Tests[0].Name != "TestStable" || report.Tests[0].Package != "./api" {
		t.Fatalf("aggregate tests = %+v", report.Tests)
	}
	if !reflect.DeepEqual(report.Tests[0].Symbols, []string{"example.com/impact/api.Stable"}) {
		t.Fatalf("test symbols = %v", report.Tests[0].Symbols)
	}
	if len(report.UntestedChanges) != 0 {
		t.Fatalf("untested = %v", report.UntestedChanges)
	}
	if len(report.ChangedFiles) != 1 || report.ChangedFiles[0].Path != "api/api.go" || report.ChangedFiles[0].Status != ChangeModified {
		t.Fatalf("changed files = %+v", report.ChangedFiles)
	}
	if !reflect.DeepEqual(report.ChangedFiles[0].Symbols, []string{"example.com/impact/api.Stable"}) {
		t.Fatalf("changed file symbols = %v", report.ChangedFiles[0].Symbols)
	}
	if !strings.Contains(report.Suggested, "TestStable") || !strings.Contains(report.Suggested, "./api") {
		t.Fatalf("suggested command = %q", report.Suggested)
	}
	if report.Truncated || report.Summary.Truncated || change.Truncated {
		t.Fatalf("unexpected truncation: %+v / %+v", report, change)
	}
	if list := gitImpactRun(t, root, "worktree", "list", "--porcelain"); strings.Contains(list, "goray-diff-") {
		t.Fatalf("leaked worktree:\n%s", list)
	}
}

func TestChangeImpactRemovedRenamedAndAPI(t *testing.T) {
	root := setupImpactRepo(t)
	writeImpactFile(t, root, "api/api.go", `package api

func Stable(x int64) int64 { return x }

func RenamedNew() int { return 1 }

func Untouched() int { return 2 }

func Added() {}
`)

	report := buildImpact(t, root, ChangeImpactOptions{})
	if report.Summary.ChangedSymbols != 4 {
		t.Fatalf("summary = %+v changes=%v", report.Summary, changeIDs(report))
	}
	if report.Summary.Added != 1 || report.Summary.Modified != 1 || report.Summary.Removed != 1 || report.Summary.Renamed != 1 {
		t.Fatalf("kinds = %+v", report.Summary)
	}

	stable := findChange(t, report, "example.com/impact/api.Stable")
	if stable.Change != ChangeModified || !stable.ExportedAPI || !stable.BreakingAPI || stable.APIChange != ChangeModified {
		t.Fatalf("Stable = %+v", stable)
	}
	if stable.Before == nil || stable.After == nil || stable.Before.Signature == stable.After.Signature {
		t.Fatalf("Stable signatures = %+v", stable)
	}

	removed := findChange(t, report, "example.com/impact/api.Removed")
	if removed.Change != ChangeRemoved || removed.After != nil || removed.Before == nil {
		t.Fatalf("Removed = %+v", removed)
	}
	if removed.Before.Name != "Removed" || removed.Before.Line != 5 || !removed.ExportedAPI || !removed.BreakingAPI || removed.APIChange != ChangeRemoved {
		t.Fatalf("Removed base metadata = %+v api=%q", removed.Before, removed.APIChange)
	}
	if !removed.Untested {
		t.Fatalf("Removed should be untested: %+v", removed)
	}

	renamed := findChange(t, report, "example.com/impact/api.RenamedNew")
	if renamed.Change != ChangeRenamed || renamed.Before == nil || renamed.After == nil {
		t.Fatalf("RenamedNew = %+v", renamed)
	}
	if renamed.Before.Name != "RenamedOld" || renamed.Before.Line != 7 {
		t.Fatalf("renamed base side = %+v", renamed.Before)
	}
	if renamed.After.Name != "RenamedNew" || renamed.After.Line != 5 {
		t.Fatalf("renamed head side = %+v", renamed.After)
	}
	if !renamed.ExportedAPI || !renamed.BreakingAPI || renamed.APIChange != ChangeRenamed {
		t.Fatalf("renamed API flags = %+v", renamed)
	}

	added := findChange(t, report, "example.com/impact/api.Added")
	if added.Change != ChangeAdded || added.Before != nil || added.After == nil {
		t.Fatalf("Added = %+v", added)
	}
	if !added.ExportedAPI || added.BreakingAPI || added.APIChange != ChangeAdded {
		t.Fatalf("Added API flags = %+v", added)
	}

	architecture, err := BuildContext(context.Background(), Options{BaseRef: "HEAD", Path: root})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(architecture.API, report.BreakingAPI) {
		t.Fatalf("breaking API differs from goray diff\nimpact: %+v\ndiff:   %+v", report.BreakingAPI, architecture.API)
	}
	untested := strings.Join(report.UntestedChanges, ",")
	if !strings.Contains(untested, "example.com/impact/api.Removed") || !strings.Contains(untested, "example.com/impact/api.Added") {
		t.Fatalf("untested = %v", report.UntestedChanges)
	}
}

func TestChangeImpactFilesFilter(t *testing.T) {
	root := setupImpactRepo(t)
	writeImpactFile(t, root, "api/api.go", `package api

func Stable(x int) int { return x + 1 }

func Removed() {}

func RenamedOld() int { return 1 }

func Untouched() int { return 2 }
`)
	writeImpactFile(t, root, "api/extra.go", `package api

func Extra() int { return 3 }
`)
	writeImpactFile(t, root, "cmd/app/main.go", `package main

import "example.com/impact/api"

func main() {
	_ = api.Stable(2)
}
`)

	all := buildImpact(t, root, ChangeImpactOptions{})
	if all.Summary.ChangedFiles < 3 {
		t.Fatalf("expected api, extra, and main changes: %+v", all.ChangedFiles)
	}
	if extra := findChange(t, all, "example.com/impact/api.Extra"); extra.Change != ChangeAdded {
		t.Fatalf("untracked file symbol = %+v", extra)
	}
	filtered := buildImpact(t, root, ChangeImpactOptions{Files: []string{"api/api.go"}})
	if len(filtered.ChangedFiles) != 1 || filtered.ChangedFiles[0].Path != "api/api.go" {
		t.Fatalf("filtered files = %+v", filtered.ChangedFiles)
	}
	if len(filtered.Changes) != 1 || filtered.Changes[0].ID != "example.com/impact/api.Stable" {
		t.Fatalf("filtered changes = %v", changeIDs(filtered))
	}
	moduleRelative := buildImpact(t, root, ChangeImpactOptions{Files: []string{"./api/api.go"}})
	if !reflect.DeepEqual(filtered.Changes, moduleRelative.Changes) {
		t.Fatalf("module-relative filter differs: %v vs %v", changeIDs(filtered), changeIDs(moduleRelative))
	}
}

func TestChangeImpactHunkHeaderLikeLinesDoNotCorruptFileRecord(t *testing.T) {
	root := t.TempDir()
	writeImpactFile(t, root, "go.mod", "module example.com/impact\n\ngo 1.23\n")
	writeImpactFile(t, root, "api/api.go", "package api\n\nfunc Stable(x int) int {\n\tscript := `\n-- something\n-- /dev/null\n`\n\t_ = script\n\treturn x\n}\n")
	commitImpactRepo(t, root)
	writeImpactFile(t, root, "api/api.go", "package api\n\nfunc Stable(x int) int {\n\tscript := `\n++ something\n++ /dev/null\n`\n\t_ = script\n\treturn x + 1\n}\n")

	rawDiff := gitImpactRun(t, root, "diff", "--unified=0", "--no-color", "HEAD", "--")
	for _, hunkLine := range []string{"\n--- something\n", "\n--- /dev/null\n", "\n+++ something\n", "\n+++ /dev/null\n"} {
		if !strings.Contains(rawDiff, hunkLine) {
			t.Fatalf("git diff missing %q:\n%s", hunkLine, rawDiff)
		}
	}

	report := buildImpact(t, root, ChangeImpactOptions{})
	if len(report.ChangedFiles) != 1 {
		t.Fatalf("changed files = %+v", report.ChangedFiles)
	}
	file := report.ChangedFiles[0]
	if file.Path != "api/api.go" || file.OldPath != "" || file.Status != ChangeModified {
		t.Fatalf("changed file = %+v", file)
	}
	if !reflect.DeepEqual(file.Symbols, []string{"example.com/impact/api.Stable"}) {
		t.Fatalf("changed file symbols = %v", file.Symbols)
	}
	if len(report.Changes) != 1 {
		t.Fatalf("changes = %v", changeIDs(report))
	}
	change := report.Changes[0]
	if change.ID != "example.com/impact/api.Stable" || change.Change != ChangeModified {
		t.Fatalf("change = %+v", change)
	}
}

func TestChangeImpactSubdirectoryAndBuildTags(t *testing.T) {
	root := t.TempDir()
	writeImpactFile(t, root, "README.md", "fixture\n")
	writeImpactFile(t, root, "sub/go.mod", "module example.com/sub\n\ngo 1.23\n")
	writeImpactFile(t, root, "sub/api/api.go", `package api

func Stable(x int) int { return x }
`)
	writeImpactFile(t, root, "sub/api/tagged.go", `//go:build integration

package api

func Tagged(x int) int { return x }
`)
	commitImpactRepo(t, root)
	writeImpactFile(t, root, "sub/api/api.go", `package api

func Stable(x int) int { return x + 1 }
`)
	writeImpactFile(t, root, "sub/api/tagged.go", `//go:build integration

package api

func Tagged(x int) int { return x + 2 }
`)

	report, err := BuildChangeImpactContext(context.Background(), Options{
		BaseRef: "HEAD", Path: filepath.Join(root, "sub"), Tags: []string{"integration"},
	}, ChangeImpactOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if report.Summary.ChangedSymbols != 2 {
		t.Fatalf("changes = %v", changeIDs(report))
	}
	if findChange(t, report, "example.com/sub/api.Stable").Name != "Stable" {
		t.Fatal("Stable missing")
	}
	if findChange(t, report, "example.com/sub/api.Tagged").Name != "Tagged" {
		t.Fatal("tagged symbol missing")
	}
	if len(report.ChangedFiles) != 2 || report.ChangedFiles[0].Path != "api/api.go" || report.ChangedFiles[1].Path != "api/tagged.go" {
		t.Fatalf("index-relative changed files = %+v", report.ChangedFiles)
	}

	filtered, err := BuildChangeImpactContext(context.Background(), Options{
		BaseRef: "HEAD", Path: filepath.Join(root, "sub"), Tags: []string{"integration"},
	}, ChangeImpactOptions{Files: []string{"sub/api/tagged.go"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(filtered.Changes) != 1 || filtered.Changes[0].ID != "example.com/sub/api.Tagged" {
		t.Fatalf("repo-relative filter changes = %v", changeIDs(filtered))
	}
}

func TestChangeImpactWorkspace(t *testing.T) {
	root := t.TempDir()
	writeImpactFile(t, root, "go.work", "go 1.23\n\nuse (\n\t./mods/a\n\t./mods/b\n)\n")
	writeImpactFile(t, root, "mods/a/go.mod", "module example.com/ws/a\n\ngo 1.23\n")
	writeImpactFile(t, root, "mods/a/a.go", `package a

func Stable(x int) int { return x }
`)
	writeImpactFile(t, root, "mods/a/a_test.go", `package a

import "testing"

func TestStable(t *testing.T) {
	if Stable(1) != 1 {
		t.Fatal("stable")
	}
}
`)
	writeImpactFile(t, root, "mods/b/go.mod", "module example.com/ws/b\n\ngo 1.23\n")
	writeImpactFile(t, root, "mods/b/b.go", `package b

import "example.com/ws/a"

func Use() int { return a.Stable(1) }
`)
	commitImpactRepo(t, root)
	writeImpactFile(t, root, "mods/a/a.go", `package a

func Stable(x int) int { return x + 1 }
`)

	report, err := BuildChangeImpactContext(context.Background(), Options{
		BaseRef: "HEAD", Path: root, Workspace: true,
	}, ChangeImpactOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Changes) != 1 {
		t.Fatalf("changes = %v", changeIDs(report))
	}
	change := report.Changes[0]
	if change.ID != "example.com/ws/a.Stable" {
		t.Fatalf("change = %+v", change)
	}
	if names := testNames(change.Tests); !reflect.DeepEqual(names, []string{"TestStable"}) {
		t.Fatalf("tests = %v", names)
	}
	direct := map[string]bool{}
	for _, ref := range change.Impact.DirectReferences {
		direct[ref.FromFuncID] = true
	}
	if !direct["example.com/ws/b.Use"] {
		t.Fatalf("cross-module caller missing: %+v", change.Impact.DirectReferences)
	}
}

func TestChangeImpactPaginationAndCallerLimit(t *testing.T) {
	root := setupImpactRepo(t)
	writeImpactFile(t, root, "api/api.go", `package api

func Stable(x int) int { return x + 1 }

func Removed() {}

func RenamedOld() int { return 1 }

func Untouched() int { return 2 + 1 }
`)
	report := buildImpact(t, root, ChangeImpactOptions{Limit: 1, CallerLimit: 1})
	if report.TotalChanges != 2 || report.Returned != 1 || !report.Truncated || report.NextOffset != 1 {
		t.Fatalf("pagination = total %d returned %d truncated %v next %d", report.TotalChanges, report.Returned, report.Truncated, report.NextOffset)
	}
	if report.Limit != 1 || report.Offset != 0 {
		t.Fatalf("limit/offset = %d/%d", report.Limit, report.Offset)
	}
	second := buildImpact(t, root, ChangeImpactOptions{Limit: 1, Offset: 1})
	if second.Returned != 1 || second.Truncated || second.NextOffset != 0 {
		t.Fatalf("second page = returned %d truncated %v next %d", second.Returned, second.Truncated, second.NextOffset)
	}
	if second.Changes[0].ID == report.Changes[0].ID {
		t.Fatalf("pages overlap: %v", changeIDs(second))
	}
	if report.Summary.Callers > 3 {
		t.Fatalf("caller summary was not deduplicated: %+v", report.Summary)
	}
	limited := buildImpact(t, root, ChangeImpactOptions{CallerLimit: 1})
	for _, change := range limited.Changes {
		if len(change.Impact.TransitiveCallers) > 1 {
			t.Fatalf("caller limit not applied: %+v", change)
		}
	}
	if !limited.Summary.Truncated {
		t.Fatalf("caller truncation not summarized: %+v", limited.Summary)
	}
}
