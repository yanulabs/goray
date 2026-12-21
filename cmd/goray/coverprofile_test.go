package main

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

const coverCLISource = `package pkg

func Covered() int {
	return 1
}

func Unexecuted() int {
	return 2
}
`

func coverCLILine(t *testing.T, source, needle string) int {
	t.Helper()
	for i, line := range strings.Split(source, "\n") {
		if strings.Contains(line, needle) {
			return i + 1
		}
	}
	t.Fatalf("line %q not found", needle)
	return 0
}

func setupCoverCLI(t *testing.T) (root, profile string) {
	t.Helper()
	isolateCLIEnv(t)
	root = filepath.Join(t.TempDir(), "repo")
	writeTestModule(t, root, "example.com/covercli")
	writeTestFile(t, filepath.Join(root, "pkg", "pkg.go"), coverCLISource)
	line := coverCLILine(t, coverCLISource, "return 1")
	profile = filepath.Join(t.TempDir(), "cover.out")
	body := "mode: set\n" +
		"example.com/covercli/pkg/pkg.go:" + strconv.Itoa(line) + ".2," + strconv.Itoa(line) + ".10 1 1\n"
	if err := os.WriteFile(profile, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return root, profile
}

func TestCoverProfileCLIFlagsAndEnv(t *testing.T) {
	t.Setenv("GORAY_COVERPROFILE", "/env/cover.out")
	serveOpts, err := parseServeArgs(nil)
	if err != nil || serveOpts.coverProfile != "/env/cover.out" {
		t.Fatalf("serve env coverprofile = %+v err=%v", serveOpts, err)
	}
	serveOpts, err = parseServeArgs([]string{"--coverprofile", "/flag/cover.out"})
	if err != nil || serveOpts.coverProfile != "/flag/cover.out" {
		t.Fatalf("serve flag coverprofile = %+v err=%v", serveOpts, err)
	}
	indexOpts, err := parseIndexArgs(nil)
	if err != nil || indexOpts.coverProfile != "/env/cover.out" {
		t.Fatalf("index env coverprofile = %+v err=%v", indexOpts, err)
	}
	indexOpts, err = parseIndexArgs([]string{"--coverprofile", "/flag/index.out", "."})
	if err != nil || indexOpts.coverProfile != "/flag/index.out" {
		t.Fatalf("index flag coverprofile = %+v err=%v", indexOpts, err)
	}
	exportOpts, err := parseExportArgs([]string{"json", "--coverprofile", "/flag/export.out"})
	if err != nil || exportOpts.coverProfile != "/flag/export.out" {
		t.Fatalf("export flag coverprofile = %+v err=%v", exportOpts, err)
	}
	diffOpts, err := parseDiffArgs([]string{"--coverprofile", "/flag/diff.out", "HEAD"})
	if err != nil || diffOpts.coverProfile != "/flag/diff.out" {
		t.Fatalf("diff flag coverprofile = %+v err=%v", diffOpts, err)
	}
	for _, cmdName := range []string{"serve", "index", "export", "diff"} {
		found := false
		for _, cmd := range completionCommands {
			if cmd.name != cmdName {
				continue
			}
			for _, flag := range cmd.flags {
				if flag == "coverprofile" {
					found = true
				}
			}
		}
		if !found {
			t.Fatalf("%s completion missing coverprofile", cmdName)
		}
	}
}

func TestCoverProfileCLIIndexAndExport(t *testing.T) {
	root, profile := setupCoverCLI(t)
	dbPath := filepath.Join(t.TempDir(), "index.db")

	code, stdout, stderr := runDirect(t, "index", root, "--json", "--db", dbPath, "--coverprofile", profile)
	if code != 0 {
		t.Fatalf("index with coverprofile: code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	var result indexResult
	if err := json.Unmarshal([]byte(stdout), &result); err != nil {
		t.Fatalf("index JSON: %v\n%s", err, stdout)
	}
	if result.CoverageProfile != profile || result.CoverageMode != "set" || result.Warnings != 0 || len(result.CoverageWarnings) != 0 {
		t.Fatalf("index coverage result = %+v", result)
	}

	missing := filepath.Join(t.TempDir(), "missing.out")
	code, stdout, stderr = runDirect(t, "index", root, "--json", "--db", dbPath, "--coverprofile", missing)
	if code != 0 {
		t.Fatalf("index with missing profile should still succeed: code=%d stderr=%q", code, stderr)
	}
	if err := json.Unmarshal([]byte(stdout), &result); err != nil {
		t.Fatalf("index JSON: %v\n%s", err, stdout)
	}
	if result.Warnings == 0 || len(result.CoverageWarnings) == 0 || !strings.Contains(strings.Join(result.CoverageWarnings, " "), "missing.out") {
		t.Fatalf("index missing profile warnings = %+v", result)
	}
	if !strings.Contains(stderr, "warning:") || !strings.Contains(stderr, "missing.out") {
		t.Fatalf("index stderr = %q", stderr)
	}

	code, plainJSON, stderr := runDirect(t, "export", "json", root)
	if code != 0 {
		t.Fatalf("export plain json: code=%d stderr=%q", code, stderr)
	}
	if strings.Contains(plainJSON, "coverage_pct") || strings.Contains(plainJSON, "coverage_mode") || strings.Contains(plainJSON, `"executed":`) || strings.Contains(plainJSON, `"test_covered"`) {
		t.Fatalf("no-profile export output changed:\n%s", plainJSON)
	}

	code, coveredJSON, stderr := runDirect(t, "export", "json", root, "--coverprofile", profile)
	if code != 0 {
		t.Fatalf("export covered json: code=%d stderr=%q", code, stderr)
	}
	var covered map[string]any
	if err := json.Unmarshal([]byte(coveredJSON), &covered); err != nil {
		t.Fatalf("export JSON: %v\n%s", err, coveredJSON)
	}
	if covered["coverage_mode"] != "set" {
		t.Fatalf("coverage metadata = %v", covered)
	}
	hotspots, _ := covered["top_hotspots"].([]any)
	foundCovered := false
	foundUnexecuted := false
	for _, raw := range hotspots {
		item, _ := raw.(map[string]any)
		switch item["name"] {
		case "Covered":
			foundCovered = true
			if item["executed"] != true || item["coverage_pct"] != float64(100) || item["test_covered"] != false {
				t.Fatalf("Covered hotspot = %v", item)
			}
		case "Unexecuted":
			foundUnexecuted = true
			if item["executed"] != false || item["coverage_pct"] != float64(0) {
				t.Fatalf("Unexecuted hotspot = %v", item)
			}
		}
	}
	if !foundCovered || !foundUnexecuted {
		t.Fatalf("export hotspots = %v", hotspots)
	}

	code, _, stderr = runDirect(t, "export", "json", root, "--coverprofile", missing)
	if code != 0 || !strings.Contains(stderr, "warning:") || !strings.Contains(stderr, "missing.out") {
		t.Fatalf("export missing profile: code=%d stderr=%q", code, stderr)
	}
}

func TestCoverProfileCLIDiffGate(t *testing.T) {
	root := setupDiffRepo(t)
	modifyDiffRepo(t, root)
	profile := filepath.Join(t.TempDir(), "cover.out")
	if err := os.WriteFile(profile, []byte("mode: set\nexample.com/diff/modules/alpha/one/hotspot.go:4.1,4.10 1 1\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	var stdout, stderr bytes.Buffer
	err := runDiff([]string{"HEAD", root, "--format", "json", "--fail-on", "untested_hotspots"}, &stdout, &stderr)
	if err == nil || !strings.Contains(err.Error(), "untested_hotspots") {
		t.Fatalf("static diff gate should fail: err=%v stderr=%q", err, stderr.String())
	}

	stdout.Reset()
	stderr.Reset()
	err = runDiff([]string{"HEAD", root, "--format", "json", "--fail-on", "untested_hotspots", "--coverprofile", profile}, &stdout, &stderr)
	if err != nil {
		t.Fatalf("executed coverage should pass untested_hotspots: %v\nstderr=%s", err, stderr.String())
	}
	var report diffReportView
	if err := json.Unmarshal(stdout.Bytes(), &report); err != nil {
		t.Fatalf("diff JSON: %v\n%s", err, stdout.String())
	}
	if len(report.Hotspots.New) != 0 || len(report.Failed) != 0 {
		t.Fatalf("diff report = %s", stdout.String())
	}

	missing := filepath.Join(t.TempDir(), "missing.out")
	stdout.Reset()
	stderr.Reset()
	err = runDiff([]string{"HEAD", root, "--format", "json", "--fail-on", "untested_hotspots", "--coverprofile", missing}, &stdout, &stderr)
	if err == nil || !strings.Contains(stderr.String(), "missing.out") {
		t.Fatalf("missing profile diff: err=%v stderr=%q", err, stderr.String())
	}
	if !strings.Contains(stdout.String(), "coverage_warnings") {
		t.Fatalf("missing profile warnings absent from report:\n%s", stdout.String())
	}
}

// diffReportView is a minimal JSON view for CLI checks without importing test
// internals into the production diff package.
type diffReportView struct {
	Hotspots struct {
		New []map[string]any `json:"new"`
	} `json:"hotspots"`
	Failed           []string `json:"failed_gates"`
	CoverageWarnings []string `json:"coverage_warnings"`
}

func TestServeCoverProfileLoadsCoverageIntoStore(t *testing.T) {
	root, profile := setupCoverCLI(t)
	opts := serveOptions{
		path: root, dbPath: ":memory:", logLevel: "off", port: 0, noWatch: true,
		coverProfile: profile,
	}
	projects, err := newServeProjects(context.Background(), opts, nil, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(projects.Close)
	session := projects.Current()
	if _, err := session.store.Wait(context.Background()); err != nil {
		t.Fatal(err)
	}
	status := session.store.Status()
	if !status.CoverageLoaded || status.CoverageMode != "set" || len(status.CoverageWarnings) != 0 {
		t.Fatalf("serve coverprofile status = %+v", status)
	}
	if len(status.CoverageProfiles) != 1 || status.CoverageProfiles[0] != profile {
		t.Fatalf("coverage_profiles = %v", status.CoverageProfiles)
	}
}
