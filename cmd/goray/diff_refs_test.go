package main

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/yanulabs/goray/internal/diff"
)

func commitDiffRepo(t *testing.T, root, message string) string {
	t.Helper()
	gitRun(t, root, "add", "-A")
	gitRun(t, root, "commit", "-q", "-m", message)
	return gitRun(t, root, "rev-parse", "HEAD")
}

func TestParseDiffArgsRangeHeadAndOutputFlags(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Chdir(dir)

	cases := []struct {
		args    []string
		base    string
		head    string
		path    string
		out     string
		timeout time.Duration
	}{
		{args: []string{"v0.3.0..v0.4.0"}, base: "v0.3.0", head: "v0.4.0", path: ".", timeout: defaultDiffTimeout},
		{args: []string{"v0.3.0..v0.4.0", "./sub"}, base: "v0.3.0", head: "v0.4.0", path: "./sub", timeout: defaultDiffTimeout},
		{args: []string{"..main"}, base: "HEAD", head: "main", path: ".", timeout: defaultDiffTimeout},
		{args: []string{"main.."}, base: "main", head: "HEAD", path: ".", timeout: defaultDiffTimeout},
		{args: []string{"--head", "main"}, base: "HEAD", head: "main", path: ".", timeout: defaultDiffTimeout},
		{args: []string{"--head", "main", "v1..v2"}, base: "v1", head: "main", path: ".", timeout: defaultDiffTimeout},
		{args: []string{"--head", "main", "HEAD", "sub"}, base: "HEAD", head: "main", path: "sub", timeout: defaultDiffTimeout},
		{args: []string{"--timeout", "30s"}, base: "HEAD", path: ".", timeout: 30 * time.Second},
		{args: []string{"--timeout", "0"}, base: "HEAD", path: ".", timeout: 0},
		{args: []string{"-o", "diff.md"}, base: "HEAD", path: ".", out: "diff.md", timeout: defaultDiffTimeout},
		{args: []string{"--out", "diff.json"}, base: "HEAD", path: ".", out: "diff.json", timeout: defaultDiffTimeout},
		// A path containing ".." is still a path, not a range.
		{args: []string{"../parent"}, base: "HEAD", path: "../parent", timeout: defaultDiffTimeout},
	}
	for _, tc := range cases {
		opts, err := parseDiffArgs(tc.args)
		if err != nil {
			t.Fatalf("parseDiffArgs(%v): %v", tc.args, err)
		}
		if opts.baseRef != tc.base || opts.headRef != tc.head || opts.path != tc.path || opts.out != tc.out || opts.timeout != tc.timeout {
			t.Fatalf("parseDiffArgs(%v) = base %q head %q path %q out %q timeout %s, want %q/%q/%q/%q/%s",
				tc.args, opts.baseRef, opts.headRef, opts.path, opts.out, opts.timeout,
				tc.base, tc.head, tc.path, tc.out, tc.timeout)
		}
	}

	for _, args := range [][]string{
		{"a...b"},
		{"--timeout", "-1s"},
		{"--timeout", "nope"},
		{"--format", "yaml"},
	} {
		if _, err := parseDiffArgs(args); err == nil {
			t.Fatalf("parseDiffArgs(%v) unexpectedly succeeded", args)
		}
	}

	opts, err := parseDiffArgs([]string{"--format", "sarif"})
	if err != nil {
		t.Fatal(err)
	}
	if opts.format != "sarif" {
		t.Fatalf("format = %q, want sarif", opts.format)
	}
}

func TestDiffFromLinkedWorktree(t *testing.T) {
	binary := buildTestCLI(t)
	root := setupDiffRepo(t)
	linked := filepath.Join(t.TempDir(), "linked")
	gitRun(t, root, "worktree", "add", linked, "HEAD")
	defer func() {
		_ = exec.Command("git", "-C", root, "worktree", "remove", "--force", linked).Run()
	}()
	// One visible change so the diff has content.
	writeDiffFile(t, linked, "api/api.go", `package api

type Removed struct{}

func Stable(x int64) int64 { return x }
`)
	countWorktrees := func() int {
		return strings.Count(gitRun(t, root, "worktree", "list", "--porcelain"), "\nworktree ") + 1
	}
	if got := countWorktrees(); got != 2 {
		t.Fatalf("worktrees before diff = %d, want 2 (main + linked)", got)
	}

	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	env := cliEnv(t.TempDir(), map[string]string{"GORAY_DB": ":memory:"})
	stdout, stderr, err := runTestCLI(t, binary, cwd, env, "diff", "HEAD", linked)
	if err != nil {
		t.Fatalf("diff from linked worktree: %v\nstdout=%s\nstderr=%s", err, stdout, stderr)
	}
	if !strings.Contains(stdout, "Stable") {
		t.Fatalf("diff output missing changed symbol:\n%s", stdout)
	}
	if got := countWorktrees(); got != 2 {
		t.Fatalf("worktrees after diff = %d, want 2 (temp worktree leaked)", got)
	}
}

func TestDiffTwoRefRangeAndExplicitHead(t *testing.T) {
	root := setupDiffRepo(t)
	baseCommit := gitRun(t, root, "rev-parse", "HEAD")
	gitRun(t, root, "tag", "v0.3.0")
	modifyDiffRepo(t, root)
	headCommit := commitDiffRepo(t, root, "head")
	gitRun(t, root, "tag", "v0.4.0")
	// This uncommitted file must not appear in either revision comparison.
	writeDiffFile(t, root, "api/uncommitted.go", "package api\n\nfunc Uncommitted() {}\n")

	cases := []struct {
		args     []string
		wantBase string
		wantHead string
	}{
		{args: []string{baseCommit + ".." + headCommit, root, "--format", "json"}, wantBase: baseCommit, wantHead: headCommit},
		{args: []string{"v0.3.0..v0.4.0", root, "--format", "json"}, wantBase: "v0.3.0", wantHead: "v0.4.0"},
		{args: []string{"--head", headCommit, baseCommit, root, "--format", "json"}, wantBase: baseCommit, wantHead: headCommit},
	}
	for _, tc := range cases {
		var stdout, stderr bytes.Buffer
		if err := runDiff(tc.args, &stdout, &stderr); err != nil {
			t.Fatalf("runDiff(%v): %v\nstderr=%s", tc.args, err, stderr.String())
		}
		var report diff.Report
		if err := json.Unmarshal(stdout.Bytes(), &report); err != nil {
			t.Fatalf("invalid JSON: %v\n%s", err, stdout.String())
		}
		if report.BaseRef != tc.wantBase || report.HeadRef != tc.wantHead {
			t.Fatalf("refs = %q/%q, want %q/%q", report.BaseRef, report.HeadRef, tc.wantBase, tc.wantHead)
		}
		if report.BaseCommit != baseCommit || report.Head != headCommit {
			t.Fatalf("commits = %q/%q, want %q/%q", report.BaseCommit, report.Head, baseCommit, headCommit)
		}
		if len(report.Cycles.New) == 0 || len(report.API.Modified) == 0 || len(report.Dead.New) == 0 {
			t.Fatalf("two-ref diff missed committed changes: %+v", report)
		}
		for _, added := range report.API.Added {
			if added.Name == "Uncommitted" {
				t.Fatalf("two-ref diff included uncommitted working-tree file")
			}
		}
		if !strings.Contains(stderr.String(), "-> "+tc.wantHead) {
			t.Fatalf("stderr missing resolved head: %q", stderr.String())
		}
	}

	var markdown, stderr bytes.Buffer
	if err := runDiff([]string{baseCommit + ".." + headCommit, root}, &markdown, &stderr); err != nil {
		t.Fatalf("markdown diff: %v", err)
	}
	for _, want := range []string{
		"# goray diff: `" + baseCommit + "` vs `" + headCommit + "`",
		"Base commit: `" + baseCommit + "`",
		"Head commit: `" + headCommit + "`",
	} {
		if !strings.Contains(markdown.String(), want) {
			t.Fatalf("markdown missing %q:\n%s", want, markdown.String())
		}
	}

	list := gitRun(t, root, "worktree", "list", "--porcelain")
	if strings.Count(list, "worktree ") != 1 || strings.Contains(list, "goray-diff-") {
		t.Fatalf("leaked worktrees:\n%s", list)
	}
	status := gitRun(t, root, "status", "--porcelain")
	if !strings.Contains(status, "?? api/uncommitted.go") {
		t.Fatalf("working tree was modified:\n%s", status)
	}
}

func TestDiffOutMatchesStdoutAndReplacesAtomically(t *testing.T) {
	root := setupDiffRepo(t)
	modifyDiffRepo(t, root)

	args := []string{"HEAD", root, "--format", "json"}
	var stdout bytes.Buffer
	if err := runDiff(args, &stdout, &bytes.Buffer{}); err != nil {
		t.Fatalf("runDiff stdout: %v", err)
	}

	outDir := filepath.Join(t.TempDir(), "nested")
	outPath := filepath.Join(outDir, "diff.json")
	argsWithOut := append(append([]string{}, args...), "-o", outPath)
	var fileStdout bytes.Buffer
	if err := runDiff(argsWithOut, &fileStdout, &bytes.Buffer{}); err != nil {
		t.Fatalf("runDiff --out: %v", err)
	}
	if fileStdout.Len() != 0 {
		t.Fatalf("--out wrote to stdout: %q", fileStdout.String())
	}
	written, err := os.ReadFile(outPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(written) != stdout.String() {
		t.Fatalf("file output differs from stdout\nfile:\n%s\nstdout:\n%s", written, stdout.String())
	}

	// A second run replaces the file through the same atomic path and leaves no
	// temp files behind.
	argsWithLongOut := append(append([]string{}, args...), "--out", outPath)
	if err := runDiff(argsWithLongOut, &bytes.Buffer{}, &bytes.Buffer{}); err != nil {
		t.Fatalf("runDiff --out replace: %v", err)
	}
	matches, err := filepath.Glob(filepath.Join(outDir, ".goray-diff-*"))
	if err != nil {
		t.Fatal(err)
	}
	if len(matches) != 0 {
		t.Fatalf("temp files left behind: %v", matches)
	}
}

func TestDiffTimeoutFailsAndCleansUp(t *testing.T) {
	root := setupDiffRepo(t)
	var stderr bytes.Buffer
	code := runCLI([]string{"diff", "HEAD", root, "--timeout", "1ns"}, &bytes.Buffer{}, &stderr, nil)
	if code == 0 {
		t.Fatalf("timed-out diff exited 0\nstderr=%s", stderr.String())
	}
	list := gitRun(t, root, "worktree", "list", "--porcelain")
	if strings.Count(list, "worktree ") != 1 || strings.Contains(list, "goray-diff-") {
		t.Fatalf("timed-out diff leaked worktrees:\n%s", list)
	}
}

func TestIndexAndExportTimeoutAndZero(t *testing.T) {
	isolateCLIEnv(t)
	root, _, _ := newTestModule(t)

	for _, args := range [][]string{
		{"index", root, "--db", ":memory:", "--timeout", "1ns"},
		{"export", "md", root, "--timeout", "1ns"},
	} {
		if code, stdout, stderr := runDirect(t, args...); code == 0 {
			t.Fatalf("%v exited 0 with an expired timeout\nstdout=%q stderr=%q", args, stdout, stderr)
		}
	}

	// Zero disables the timeout, so indexing completes normally.
	if code, _, stderr := runDirect(t, "index", root, "--db", ":memory:", "--timeout", "0"); code != 0 {
		t.Fatalf("index --timeout 0: code=%d stderr=%q", code, stderr)
	}
	if code, stdout, stderr := runDirect(t, "export", "dot", root, "--timeout", "0"); code != 0 || !strings.Contains(stdout, "digraph") {
		t.Fatalf("export --timeout 0: code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
}
