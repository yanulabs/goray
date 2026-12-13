package main

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func TestExportHTMLCLI(t *testing.T) {
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	repoRoot := filepath.Clean(filepath.Join(cwd, "..", ".."))
	project := filepath.Join(repoRoot, "internal", "index", "testdata", "standard")
	binary := buildTestCLI(t)
	env := cliEnv(t.TempDir(), map[string]string{"GORAY_DB": ":memory:"})

	output := filepath.Join(t.TempDir(), "report.html")
	stdout, stderr, err := runTestCLI(t, binary, cwd, env, "export", "html", project, "-o", output)
	if err != nil {
		t.Fatalf("export html: %v\nstdout=%s\nstderr=%s", err, stdout, stderr)
	}
	if stdout != "" {
		t.Fatalf("export html stdout = %q", stdout)
	}
	body, err := os.ReadFile(output)
	if err != nil {
		t.Fatal(err)
	}
	html := string(body)
	if len(html) < 10_000 {
		t.Fatalf("report too small: %d bytes", len(html))
	}
	if !strings.Contains(html, `id="goray-data"`) {
		t.Fatal("report data payload is missing")
	}
	for _, pattern := range []string{`<script[^>]+src\s*=`, `<link[^>]+href\s*=`, `@import\s`} {
		if regexp.MustCompile(pattern).MatchString(html) {
			t.Fatalf("report contains an external asset reference matching %q", pattern)
		}
	}
	if strings.Contains(html, "</script><img") {
		t.Fatal("report contains an unescaped script breakout")
	}
}

func TestExportJSONMermaidAndScoped(t *testing.T) {
	binary := buildTestCLI(t)
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	repoRoot := filepath.Clean(filepath.Join(cwd, "..", ".."))
	project := filepath.Join(repoRoot, "internal", "index", "testdata", "standard")
	env := cliEnv(t.TempDir(), map[string]string{"GORAY_DB": ":memory:"})
	run := func(args ...string) string {
		t.Helper()
		stdout, stderr, err := runTestCLI(t, binary, cwd, env, args...)
		if err != nil {
			t.Fatalf("%v: %v\nstdout=%s\nstderr=%s", args, err, stdout, stderr)
		}
		return stdout
	}

	jsonOut := run("export", "json", project)
	if !strings.HasPrefix(strings.TrimSpace(jsonOut), "{") || !strings.Contains(jsonOut, "internal/core") {
		t.Fatalf("export json = %.200q", jsonOut)
	}

	mermaid := run("export", "mermaid", "--package", "example.com/standard/cmd/app", project)
	if !strings.HasPrefix(mermaid, "graph TD") || !strings.Contains(mermaid, "-->") || !strings.Contains(mermaid, "internal/core") {
		t.Fatalf("export mermaid scoped = %.300q", mermaid)
	}

	dot := run("export", "dot", "--module", "internal/core", project)
	if !strings.Contains(dot, "digraph") || !strings.Contains(dot, "internal/core") || strings.Contains(dot, "cmd/app") {
		t.Fatalf("export dot scoped = %.300q", dot)
	}

	md := run("export", "md", "--module", "internal/core", project)
	if !strings.Contains(md, "# Module `internal/core`") {
		t.Fatalf("export md scoped = %.300q", md)
	}

	if _, _, err := runTestCLI(t, binary, cwd, env, "export", "html", "--module", "internal/core", project); err == nil {
		t.Fatal("export html --module succeeded, want usage error")
	}
}

func TestParseExportScopeValidation(t *testing.T) {
	for _, args := range [][]string{
		{"md", "--module", "a", "--package", "b", "."},
		{"html", "--package", "b", "."},
		{"bogus", "."},
	} {
		if _, err := parseExportArgs(args); err == nil {
			t.Fatalf("parseExportArgs(%v) succeeded, want error", args)
		}
	}
	opts, err := parseExportArgs([]string{"mermaid", "--package", "example.com/x", "."})
	if err != nil {
		t.Fatal(err)
	}
	if opts.format != "mermaid" || opts.pkg != "example.com/x" {
		t.Fatalf("opts = %+v", opts)
	}
}

func TestCLIProcessExitCodes(t *testing.T) {
	binary := buildTestCLI(t)
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	env := cliEnv(t.TempDir(), nil)

	stdout, stderr, err := runTestCLI(t, binary, cwd, env, "version")
	if err != nil || !strings.HasPrefix(stdout, "goray ") || stderr != "" {
		t.Fatalf("version: %v stdout=%q stderr=%q", err, stdout, stderr)
	}
	stdout, stderr, err = runTestCLI(t, binary, cwd, env, "--help")
	if err != nil || !strings.Contains(stdout, "Usage:") || stderr != "" {
		t.Fatalf("--help: %v stdout=%q stderr=%q", err, stdout, stderr)
	}
	stdout, stderr, err = runTestCLI(t, binary, cwd, env, "bogus")
	if err == nil {
		t.Fatal("unknown command should fail")
	}
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 2 {
		t.Fatalf("unknown command error = %v", err)
	}
	if stdout != "" || !strings.Contains(stderr, `unknown command "bogus"`) {
		t.Fatalf("unknown command stdout=%q stderr=%q", stdout, stderr)
	}
}
