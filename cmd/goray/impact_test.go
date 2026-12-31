package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/yanulabs/goray/internal/diff"
)

func writeImpactCLIFile(t *testing.T, root, name, body string) {
	t.Helper()
	path := filepath.Join(root, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func setupImpactCLIRepo(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	writeImpactCLIFile(t, root, "go.mod", "module example.com/cliimpact\n\ngo 1.23\n")
	writeImpactCLIFile(t, root, "api/api.go", `package api

func Stable(x int) int { return x }

func Untouched() int { return 2 }
`)
	writeImpactCLIFile(t, root, "api/api_test.go", `package api

import "testing"

func TestStable(t *testing.T) {
	if Stable(1) != 1 {
		t.Fatal("stable")
	}
}
`)
	writeImpactCLIFile(t, root, "cmd/app/main.go", `package main

import "example.com/cliimpact/api"

func main() {
	_ = api.Stable(1)
}
`)
	gitRun(t, root, "init", "-q")
	gitRun(t, root, "config", "user.email", "test@example.com")
	gitRun(t, root, "config", "user.name", "Test")
	gitRun(t, root, "add", ".")
	gitRun(t, root, "commit", "-q", "-m", "base")
	return root
}

func TestImpactCLIJSONAndMarkdown(t *testing.T) {
	root := setupImpactCLIRepo(t)
	writeImpactCLIFile(t, root, "api/api.go", `package api

func Stable(x int) int { return x + 1 }

func Untouched() int { return 2 }
`)

	var stdout, stderr bytes.Buffer
	if err := runImpact([]string{"HEAD", root, "--format", "json"}, &stdout, &stderr); err != nil {
		t.Fatalf("runImpact: %v\nstderr=%s", err, stderr.String())
	}
	var report diff.ChangeImpactReport
	if err := json.Unmarshal(stdout.Bytes(), &report); err != nil {
		t.Fatalf("invalid JSON: %v\n%s", err, stdout.String())
	}
	if report.BaseRef != "HEAD" || report.Summary.ChangedSymbols != 1 {
		t.Fatalf("report = %+v", report.Summary)
	}
	if len(report.Changes) != 1 || report.Changes[0].Name != "Stable" || report.Changes[0].Change != diff.ChangeModified {
		t.Fatalf("changes = %+v", report.Changes)
	}
	if len(report.Tests) != 1 || report.Tests[0].Name != "TestStable" {
		t.Fatalf("tests = %+v", report.Tests)
	}
	if !strings.Contains(stderr.String(), "goray impact") {
		t.Fatalf("missing progress output: %q", stderr.String())
	}

	stdout.Reset()
	stderr.Reset()
	if err := runImpact([]string{"HEAD", root}, &stdout, &stderr); err != nil {
		t.Fatalf("markdown: %v", err)
	}
	md := stdout.String()
	for _, want := range []string{"# goray impact", "## Changed files", "## Changed symbols", "## Tests to run", "## Breaking API", "`Stable`", "TestStable"} {
		if !strings.Contains(md, want) {
			t.Fatalf("markdown missing %q:\n%s", want, md)
		}
	}
}

func TestImpactFlagsParity(t *testing.T) {
	t.Setenv("GORAY_GOOS", "linux")
	t.Setenv("GORAY_GOARCH", "arm64")
	opts, err := parseImpactArgs([]string{"HEAD", "--timeout", "30s", "-o", "impact.md"})
	if err != nil {
		t.Fatal(err)
	}
	if opts.goos != "linux" || opts.goarch != "arm64" {
		t.Fatalf("impact env target = %s/%s, want linux/arm64", opts.goos, opts.goarch)
	}
	if opts.timeout != 30*time.Second || opts.out != "impact.md" {
		t.Fatalf("impact timeout/out = %s/%q", opts.timeout, opts.out)
	}

	opts, err = parseImpactArgs([]string{"--goos", "windows", "--goarch", "amd64", "--out", "impact.json", "--partial"})
	if err != nil {
		t.Fatal(err)
	}
	if opts.goos != "windows" || opts.goarch != "amd64" || opts.out != "impact.json" || !opts.partial {
		t.Fatalf("impact flag options = %+v", opts)
	}
	opts, err = parseImpactArgs(nil)
	if err != nil {
		t.Fatal(err)
	}
	if opts.timeout != 2*time.Minute {
		t.Fatalf("default impact timeout = %s, want 2m", opts.timeout)
	}
	if _, err := parseImpactArgs([]string{"--timeout", "-1s"}); err == nil {
		t.Fatal("negative impact timeout should fail")
	}
}

func TestImpactOutputFile(t *testing.T) {
	root := setupImpactCLIRepo(t)
	writeImpactCLIFile(t, root, "api/api.go", `package api

func Stable(x int) int { return x + 1 }

func Untouched() int { return 2 }
`)
	outPath := filepath.Join(t.TempDir(), "impact.json")
	var stdout, stderr bytes.Buffer
	if err := runImpact([]string{"HEAD", root, "--format", "json", "--out", outPath}, &stdout, &stderr); err != nil {
		t.Fatalf("runImpact --out: %v\nstderr=%s", err, stderr.String())
	}
	if stdout.Len() != 0 {
		t.Fatalf("impact --out wrote to stdout: %q", stdout.String())
	}
	data, err := os.ReadFile(outPath)
	if err != nil {
		t.Fatal(err)
	}
	var report diff.ChangeImpactReport
	if err := json.Unmarshal(data, &report); err != nil {
		t.Fatalf("invalid impact output file: %v\n%s", err, data)
	}
	if len(report.Changes) != 1 || report.Changes[0].Name != "Stable" {
		t.Fatalf("impact output changes = %+v", report.Changes)
	}
}

func TestImpactHonorsGOOS(t *testing.T) {
	root := setupImpactCLIRepo(t)
	writeImpactCLIFile(t, root, "api/platform_linux.go", `package api

func LinuxOnly() int { return 1 }
`)

	readChanges := func(t *testing.T, args []string) []string {
		t.Helper()
		var stdout, stderr bytes.Buffer
		if err := runImpact(append(args, root, "--format", "json"), &stdout, &stderr); err != nil {
			t.Fatalf("runImpact %v: %v\nstderr=%s", args, err, stderr.String())
		}
		var report diff.ChangeImpactReport
		if err := json.Unmarshal(stdout.Bytes(), &report); err != nil {
			t.Fatalf("invalid JSON: %v\n%s", err, stdout.String())
		}
		var names []string
		for _, change := range report.Changes {
			names = append(names, change.Name)
		}
		return names
	}

	t.Setenv("GORAY_GOOS", "linux")
	// The flag wins over the environment; explicitly selecting linux must
	// include the platform-specific file.
	if names := readChanges(t, []string{"HEAD", "--goos", "linux"}); !containsString(names, "LinuxOnly") {
		t.Fatalf("impact --goos linux changes = %v, want LinuxOnly", names)
	}
	if names := readChanges(t, []string{"HEAD"}); !containsString(names, "LinuxOnly") {
		t.Fatalf("impact GORAY_GOOS=linux changes = %v, want LinuxOnly", names)
	}
	t.Setenv("GORAY_GOOS", "")
	if names := readChanges(t, []string{"HEAD", "--goos", "windows"}); containsString(names, "LinuxOnly") {
		t.Fatalf("impact --goos windows included LinuxOnly: %v", names)
	}
}

func TestImpactCLIFilesPositionalAndUsage(t *testing.T) {
	root := setupImpactCLIRepo(t)
	writeImpactCLIFile(t, root, "api/api.go", `package api

func Stable(x int) int { return x + 1 }

func Untouched() int { return 2 }
`)
	writeImpactCLIFile(t, root, "cmd/app/main.go", `package main

import "example.com/cliimpact/api"

func main() {
	_ = api.Stable(2)
}
`)

	var stdout, stderr bytes.Buffer
	if err := runImpact([]string{"HEAD", root, "--files", "api/api.go", "--format", "json"}, &stdout, &stderr); err != nil {
		t.Fatal(err)
	}
	var report diff.ChangeImpactReport
	if err := json.Unmarshal(stdout.Bytes(), &report); err != nil {
		t.Fatal(err)
	}
	if len(report.ChangedFiles) != 1 || report.ChangedFiles[0].Path != "api/api.go" {
		t.Fatalf("filtered files = %+v", report.ChangedFiles)
	}

	// A single path-like positional is a path, not a revision.
	stdout.Reset()
	if err := runImpact([]string{root, "--format", "json"}, &stdout, &stderr); err != nil {
		t.Fatalf("path-only positional: %v", err)
	}

	for _, args := range [][]string{
		{"HEAD", root, "--format", "nope"},
		{"HEAD", root, "extra"},
		{"--depth", "-1", root},
	} {
		if code := runCLI(append([]string{"impact"}, args...), &bytes.Buffer{}, &bytes.Buffer{}, nil); code != 2 {
			t.Fatalf("args %v exit = %d, want 2", args, code)
		}
	}
	if code := runCLI([]string{"impact", "does-not-exist", root}, &bytes.Buffer{}, &bytes.Buffer{}, nil); code != 2 {
		t.Fatalf("invalid base exit = %d", code)
	}
	t.Chdir(t.TempDir())
	if code := runCLI([]string{"impact"}, &bytes.Buffer{}, &bytes.Buffer{}, nil); code != 2 {
		t.Fatalf("non-git exit = %d", code)
	}
}
