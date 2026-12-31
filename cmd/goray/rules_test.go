package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/yanulabs/goray/internal/diff"
	"github.com/yanulabs/goray/internal/layering"
)

func writeRulesConfig(t *testing.T, root, body string) {
	t.Helper()
	writeDiffFile(t, root, ".goray.yml", body)
}

func TestRulesPartialFlag(t *testing.T) {
	opts, err := parseRulesArgs([]string{"."})
	if err != nil {
		t.Fatal(err)
	}
	if opts.partial {
		t.Fatal("rules must default to strict indexing")
	}
	opts, err = parseRulesArgs([]string{"--partial", "."})
	if err != nil {
		t.Fatal(err)
	}
	if !opts.partial {
		t.Fatal("rules --partial was not parsed")
	}
	if code, stdout, stderr := runDirect(t, "rules", "--help"); code != 0 || stderr != "" || !strings.Contains(stdout, "--partial") {
		t.Fatalf("rules --help code=%d stderr=%q\n%s", code, stderr, stdout)
	}

	root := t.TempDir()
	writeTestFile(t, filepath.Join(root, "go.mod"), "module example.com/partialrules\n\ngo 1.23\n")
	writeTestFile(t, filepath.Join(root, "good", "good.go"), "package good\n\nfunc Good() int { return 1 }\n")
	writeTestFile(t, filepath.Join(root, "broken", "broken.go"), "package broken\n\nfunc Broken() int { return missing }\n")
	if code := runCLI([]string{"rules", root}, &bytes.Buffer{}, &bytes.Buffer{}, nil); code != 1 {
		t.Fatalf("strict rules over broken package exit = %d, want 1", code)
	}
	var stdout bytes.Buffer
	if code := runCLI([]string{"rules", root, "--partial"}, &stdout, &bytes.Buffer{}, nil); code != 0 {
		t.Fatalf("partial rules over broken package exit = %d\n%s", code, stdout.String())
	}
}

func TestRulesCommandReportsViolationsAndInvalidConfig(t *testing.T) {
	root := setupDiffRepo(t)
	writeRulesConfig(t, root, `rules:
  layers:
    cmd: ["cmd/**"]
    api: ["api/**"]
  deny:
    - name: cmd-no-api
      from: cmd
      to: api
      message: command wiring must not import the stable API
`)

	var stdout, stderr bytes.Buffer
	if err := runRules([]string{root, "--format", "json"}, &stdout, &stderr); err != nil {
		t.Fatalf("runRules: %v\nstderr=%s", err, stderr.String())
	}
	var report layering.Report
	if err := json.Unmarshal(stdout.Bytes(), &report); err != nil {
		t.Fatalf("invalid JSON: %v\n%s", err, stdout.String())
	}
	if !report.Configured || report.Total != 1 || len(report.Violations) != 1 {
		t.Fatalf("rules report = %+v", report)
	}
	violation := report.Violations[0]
	if violation.Rule != "cmd-no-api" || violation.File != "cmd/app/main.go" || violation.Line != 4 {
		t.Fatalf("violation = %+v", violation)
	}
	if !strings.Contains(stderr.String(), "1 violation") {
		t.Fatalf("stderr = %q", stderr.String())
	}

	stdout.Reset()
	stderr.Reset()
	if err := runRules([]string{root}, &stdout, &stderr); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"# Architecture Rules", "cmd-no-api", "cmd/app/main.go:4"} {
		if !strings.Contains(stdout.String(), want) {
			t.Fatalf("markdown missing %q:\n%s", want, stdout.String())
		}
	}

	writeRulesConfig(t, root, "rules:\n  layers:\n    cmd: [\"cmd/**\"]\n  deny:\n    - name: broken\n      from: cmd\n      to: missing\n")
	if code := runCLI([]string{"rules", root}, &bytes.Buffer{}, &bytes.Buffer{}, nil); code != 2 {
		t.Fatalf("invalid config exit = %d", code)
	}
	var errOut bytes.Buffer
	if code := runCLI([]string{"rules", root, "--config", "missing.yml"}, &bytes.Buffer{}, &errOut, nil); code != 2 {
		t.Fatalf("missing explicit config exit = %d", code)
	}
	if !strings.Contains(errOut.String(), "missing.yml") {
		t.Fatalf("missing config stderr = %q", errOut.String())
	}

	if err := os.Remove(filepath.Join(root, ".goray.yml")); err != nil {
		t.Fatal(err)
	}
	stdout.Reset()
	if err := runRules([]string{root, "--format", "json"}, &stdout, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(stdout.String(), `"configured": false`) {
		t.Fatalf("no-config report = %s", stdout.String())
	}
}

func TestDiffLayeringGateOnlyFailsNewViolations(t *testing.T) {
	root := setupDiffRepo(t)
	writeRulesConfig(t, root, `rules:
  layers:
    cmd: ["cmd/**"]
    api: ["api/**"]
    alpha: ["modules/alpha/**"]
    beta: ["modules/beta/**"]
  deny:
    - name: cmd-no-api
      from: cmd
      to: api
    - name: beta-no-alpha
      from: beta
      to: alpha
`)
	modifyDiffRepo(t, root)

	var stdout, stderr bytes.Buffer
	err := runDiff([]string{"HEAD", root, "--format", "json"}, &stdout, &stderr)
	if err != nil {
		t.Fatalf("runDiff: %v\nstderr=%s", err, stderr.String())
	}
	var report diff.Report
	if err := json.Unmarshal(stdout.Bytes(), &report); err != nil {
		t.Fatalf("invalid JSON: %v\n%s", err, stdout.String())
	}
	if !report.Layering.Configured || len(report.Layering.New) != 1 {
		t.Fatalf("layering delta = %+v", report.Layering)
	}
	if report.Layering.New[0].Rule != "beta-no-alpha" || report.Layering.New[0].File != "modules/beta/two/two.go" {
		t.Fatalf("new violation = %+v", report.Layering.New[0])
	}
	if code := runCLI([]string{"diff", "HEAD", root, "--fail-on", "layering"}, &bytes.Buffer{}, &bytes.Buffer{}, nil); code != 1 {
		t.Fatalf("layering gate exit = %d", code)
	}

	writeRulesConfig(t, root, `rules:
  layers:
    cmd: ["cmd/**"]
    api: ["api/**"]
  deny:
    - name: cmd-no-api
      from: cmd
      to: api
`)
	if code := runCLI([]string{"diff", "HEAD", root, "--fail-on", "layering"}, &bytes.Buffer{}, &bytes.Buffer{}, nil); code != 0 {
		t.Fatalf("preexisting violation gate exit = %d", code)
	}

	writeRulesConfig(t, root, "rules:\n  layers:\n    cmd: [\"cmd/**\"]\n  deny:\n    - name: broken\n      from: cmd\n      to: missing\n")
	if code := runCLI([]string{"diff", "HEAD", root, "--fail-on", "layering"}, &bytes.Buffer{}, &bytes.Buffer{}, nil); code != 2 {
		t.Fatalf("invalid config diff exit = %d", code)
	}
}
