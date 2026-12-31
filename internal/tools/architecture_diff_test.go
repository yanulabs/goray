package tools

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/yanulabs/goray/internal/diff"
	"github.com/yanulabs/goray/internal/index"
)

func writeArchFile(t *testing.T, root, name, body string) {
	t.Helper()
	path := filepath.Join(root, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func gitArchRun(t *testing.T, root string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", root}, args...)...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return strings.TrimSpace(string(out))
}

func commitArchRepo(t *testing.T, root string) {
	t.Helper()
	gitArchRun(t, root, "init", "-q")
	gitArchRun(t, root, "config", "user.email", "test@example.com")
	gitArchRun(t, root, "config", "user.name", "Test")
	gitArchRun(t, root, "add", ".")
	gitArchRun(t, root, "commit", "-q", "-m", "base")
}

func setupArchRepo(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	writeArchFile(t, root, "go.mod", "module example.com/arch\n\ngo 1.23\n")
	writeArchFile(t, root, "cmd/app/main.go", `package main

import (
	"example.com/arch/api"
	"example.com/arch/modules/alpha/one"
)

func main() {
	_ = one.Use()
	_ = api.Stable(1)
}
`)
	writeArchFile(t, root, "api/api.go", `package api

type Removed struct{}

func Stable(x int) int { return x }
`)
	writeArchFile(t, root, "modules/alpha/one/one.go", `package one

import "example.com/arch/modules/beta/one"

func Use() int { return one.Value() }
`)
	writeArchFile(t, root, "modules/alpha/two/two.go", "package two\n\nfunc Value() int { return 2 }\n")
	writeArchFile(t, root, "modules/beta/one/one.go", "package one\n\nfunc Value() int { return 1 }\n")
	writeArchFile(t, root, "internal/dead/dead.go", "package dead\n\nfunc UsedByNothing() {}\n")
	commitArchRepo(t, root)
	return root
}

func modifyArchRepo(t *testing.T, root string) {
	t.Helper()
	writeArchFile(t, root, "modules/beta/two/two.go", `package two

import "example.com/arch/modules/alpha/two"

func Value() int { return two.Value() }
`)
	writeArchFile(t, root, "api/api.go", `package api

func Stable(x int64) int64 { return x }
`)
	writeArchFile(t, root, "internal/dead/dead.go", `package dead

func UsedByNothing() {}

func newDeadHelper() {}
`)
	writeArchFile(t, root, "modules/alpha/one/hotspot.go", `package one

func Complex(x int) int {
	total := 0
	if x > 1 {
		total++
	}
	if x > 2 {
		total++
	}
	if x > 3 {
		total++
	}
	if x > 4 {
		total++
	}
	if x > 5 {
		total++
	}
	if x > 6 {
		total++
	}
	if x > 7 {
		total++
	}
	if x > 8 {
		total++
	}
	if x > 9 {
		total++
	}
	if x > 10 && total > 2 {
		total++
	}
	return total
}
`)
}

func buildArchIndex(t *testing.T, root string) *index.Index {
	t.Helper()
	idx, err := index.BuildWithOptionsContext(context.Background(), root, index.BuildOptions{})
	if err != nil {
		t.Fatal(err)
	}
	return idx
}

func decodeArchReport(t *testing.T, text string) diff.Report {
	t.Helper()
	var report diff.Report
	if err := json.Unmarshal([]byte(text), &report); err != nil {
		t.Fatalf("decode report: %v\n%s", err, text)
	}
	return report
}

func assertNoLeakedWorktrees(t *testing.T, root string) {
	t.Helper()
	list := gitArchRun(t, root, "worktree", "list", "--porcelain")
	if strings.Count(list, "worktree ") != 1 || strings.Contains(list, "goray-diff-") {
		t.Fatalf("leaked worktrees:\n%s", list)
	}
}

func TestGetArchitectureDiffMatchesCLIJSON(t *testing.T) {
	root := setupArchRepo(t)
	modifyArchRepo(t, root)
	live := buildArchIndex(t, root)
	gates := []string{diff.GateCycles, diff.GateDeadCode, diff.GateBreakingAPI, diff.GateUntestedHotspots}

	cliReport, err := diff.BuildContext(context.Background(), diff.Options{
		BaseRef: "HEAD",
		Path:    root,
		FailOn:  gates,
	})
	if err != nil {
		t.Fatalf("CLI report: %v", err)
	}
	tool := toolMap(t, live)["get_architecture_diff"]
	text := mustRunTool(t, tool, map[string]any{
		"base_ref": "HEAD",
		"fail_on":  []any{"cycles", "dead_code", "breaking_api", "untested_hotspots"},
	})
	toolReport := decodeArchReport(t, text)

	cliJSON, err := json.Marshal(cliReport)
	if err != nil {
		t.Fatal(err)
	}
	toolJSON, err := json.Marshal(toolReport)
	if err != nil {
		t.Fatal(err)
	}
	var cliView, toolView map[string]any
	if err := json.Unmarshal(cliJSON, &cliView); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(toolJSON, &toolView); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(cliView, toolView) {
		t.Fatalf("tool JSON differs from CLI JSON\nCLI:  %s\nTool: %s", cliJSON, toolJSON)
	}

	if len(toolReport.Cycles.New) == 0 || len(toolReport.API.Removed) == 0 || len(toolReport.API.Modified) == 0 || len(toolReport.Dead.New) == 0 || len(toolReport.Hotspots.New) == 0 {
		t.Fatalf("fixture did not exercise every diff section: %+v", toolReport)
	}
	if !reflect.DeepEqual(toolReport.Failed, gates) {
		// Gate failures are successful query results; mustRunTool already
		// asserted failed=false.
		t.Fatalf("failed gates = %v, want %v", toolReport.Failed, gates)
	}
	assertNoLeakedWorktrees(t, root)
}

func TestGetArchitectureDiffReusesLiveSnapshot(t *testing.T) {
	root := setupArchRepo(t)
	live := buildArchIndex(t, root)
	// Breaking the working tree after the snapshot was built would fail a
	// working-tree re-index. The tool must serve the in-memory head snapshot.
	writeArchFile(t, root, "api/api.go", "package api\n\nfunc Broken() int { return \"x\" }\n")

	tool := toolMap(t, live)["get_architecture_diff"]
	text := mustRunTool(t, tool, map[string]any{"base_ref": "HEAD"})
	report := decodeArchReport(t, text)
	if len(report.API.Added)+len(report.API.Modified)+len(report.API.Removed) != 0 {
		t.Fatalf("stale working tree should compare clean against HEAD: %+v", report.API)
	}
	if report.Summary.Symbols != report.Summary.SymbolsBase {
		t.Fatalf("summary reused a different head snapshot: %+v", report.Summary)
	}
	assertNoLeakedWorktrees(t, root)
}

func TestGetArchitectureDiffUndocumentedGateReportsNewExports(t *testing.T) {
	root := setupArchRepo(t)
	writeArchFile(t, root, "api/new.go", `package api

func FreshUndocumented() {}

// FreshDocumented is documented.
func FreshDocumented() {}
`)
	live := buildArchIndex(t, root)
	tool := toolMap(t, live)["get_architecture_diff"]
	text := mustRunTool(t, tool, map[string]any{
		"base_ref": "HEAD",
		"fail_on":  "undocumented_api",
	})
	report := decodeArchReport(t, text)
	if len(report.UndocumentedAPI) != 1 || report.UndocumentedAPI[0].Name != "FreshUndocumented" {
		t.Fatalf("undocumented_api = %+v, want only FreshUndocumented", report.UndocumentedAPI)
	}
	if !reflect.DeepEqual(report.Failed, []string{diff.GateUndocumentedAPI}) {
		t.Fatalf("failed gates = %v, want [undocumented_api]", report.Failed)
	}
}

func TestGetArchitectureDiffAdditiveChangePassesBreakingGate(t *testing.T) {
	root := setupArchRepo(t)
	writeArchFile(t, root, "api/api.go", `package api

type Removed struct{}

func Stable(x int) int { return x }

func Added() {}
`)
	live := buildArchIndex(t, root)
	tool := toolMap(t, live)["get_architecture_diff"]
	text := mustRunTool(t, tool, map[string]any{"base_ref": "HEAD", "fail_on": "breaking_api"})
	report := decodeArchReport(t, text)
	if len(report.API.Added) == 0 {
		t.Fatalf("added API missing: %+v", report.API)
	}
	if len(report.API.Removed) != 0 || len(report.API.Modified) != 0 {
		t.Fatalf("additive change marked breaking: %+v", report.API)
	}
	if len(report.Failed) != 0 {
		t.Fatalf("additive change failed breaking_api gate: %v", report.Failed)
	}
	assertNoLeakedWorktrees(t, root)
}

func TestGetArchitectureDiffCleansWorktreeWhenBaseBuildFails(t *testing.T) {
	root := t.TempDir()
	writeArchFile(t, root, "go.mod", "module example.com/brokenbase\n\ngo 1.23\n")
	writeArchFile(t, root, "a/a.go", "package a\n\nfunc Broken() int { return \"x\" }\n")
	commitArchRepo(t, root)

	live := &index.Index{
		RootDir:  root,
		Packages: map[string]*index.PkgInfo{},
		Symbols:  map[string]*index.Symbol{},
	}
	tool := toolMap(t, live)["get_architecture_diff"]
	text, failed := tool.Run(context.Background(), map[string]any{"base_ref": "HEAD"})
	if !failed {
		t.Fatalf("broken base ref unexpectedly succeeded: %s", text)
	}
	if !strings.Contains(text, "index base ref") {
		t.Fatalf("unexpected error: %s", text)
	}
	assertNoLeakedWorktrees(t, root)
}

func TestGetArchitectureDiffHeadRefMatchesCLIJSON(t *testing.T) {
	root := setupArchRepo(t)
	baseCommit := gitArchRun(t, root, "rev-parse", "HEAD")
	modifyArchRepo(t, root)
	gitArchRun(t, root, "add", "-A")
	gitArchRun(t, root, "commit", "-q", "-m", "head")
	headCommit := gitArchRun(t, root, "rev-parse", "HEAD")

	live := buildArchIndex(t, root)
	// The head_ref comparison must ignore later uncommitted changes.
	writeArchFile(t, root, "api/uncommitted.go", "package api\n\nfunc Uncommitted() {}\n")

	tool := toolMap(t, live)["get_architecture_diff"]
	props, ok := tool.InputSchema["properties"].(map[string]any)
	if !ok {
		t.Fatalf("schema properties = %+v", tool.InputSchema["properties"])
	}
	if _, ok := props["head_ref"]; !ok {
		t.Fatalf("head_ref missing from schema: %+v", props)
	}
	text := mustRunTool(t, tool, map[string]any{
		"base_ref": baseCommit,
		"head_ref": headCommit,
	})
	toolReport := decodeArchReport(t, text)

	if toolReport.BaseRef != baseCommit || toolReport.HeadRef != headCommit {
		t.Fatalf("refs = %q/%q, want %q/%q", toolReport.BaseRef, toolReport.HeadRef, baseCommit, headCommit)
	}
	if toolReport.BaseCommit != baseCommit || toolReport.Head != headCommit {
		t.Fatalf("commits = %q/%q, want %q/%q", toolReport.BaseCommit, toolReport.Head, baseCommit, headCommit)
	}
	if len(toolReport.Cycles.New) == 0 || len(toolReport.API.Removed) == 0 || len(toolReport.API.Modified) == 0 || len(toolReport.Dead.New) == 0 || len(toolReport.Hotspots.New) == 0 {
		t.Fatalf("two-ref fixture did not exercise every diff section: %+v", toolReport)
	}
	for _, added := range toolReport.API.Added {
		if added.Name == "Uncommitted" {
			t.Fatalf("head_ref diff included uncommitted working-tree file")
		}
	}

	cliReport, err := diff.BuildContext(context.Background(), diff.Options{
		BaseRef: baseCommit,
		HeadRef: headCommit,
		Path:    root,
	})
	if err != nil {
		t.Fatalf("CLI report: %v", err)
	}
	cliJSON, err := json.Marshal(cliReport)
	if err != nil {
		t.Fatal(err)
	}
	toolJSON, err := json.Marshal(toolReport)
	if err != nil {
		t.Fatal(err)
	}
	var cliView, toolView map[string]any
	if err := json.Unmarshal(cliJSON, &cliView); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(toolJSON, &toolView); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(cliView, toolView) {
		t.Fatalf("tool JSON differs from CLI JSON\nCLI:  %s\nTool: %s", cliJSON, toolJSON)
	}
	assertNoLeakedWorktrees(t, root)
}

func TestGetArchitectureDiffHeadRefWorkspace(t *testing.T) {
	root := t.TempDir()
	writeArchFile(t, root, "go.work", "go 1.23\n\nuse (\n\t./a\n\t./b\n)\n")
	writeArchFile(t, root, "a/go.mod", "module example.com/ws/a\n\ngo 1.23\n")
	writeArchFile(t, root, "a/a.go", "package a\n\nfunc Stable(x int) int { return x }\n")
	writeArchFile(t, root, "b/go.mod", "module example.com/ws/b\n\ngo 1.23\n")
	writeArchFile(t, root, "b/b.go", "package b\n\nimport \"example.com/ws/a\"\n\nfunc Use() { _ = a.Stable(1) }\n")
	commitArchRepo(t, root)
	baseCommit := gitArchRun(t, root, "rev-parse", "HEAD")

	writeArchFile(t, root, "a/a.go", "package a\n\nfunc Stable(x int64) int64 { return x }\n")
	gitArchRun(t, root, "add", "-A")
	gitArchRun(t, root, "commit", "-q", "-m", "head")
	headCommit := gitArchRun(t, root, "rev-parse", "HEAD")

	live, err := index.BuildWithOptionsContext(context.Background(), root, index.BuildOptions{Workspace: true})
	if err != nil {
		t.Fatal(err)
	}
	tool := toolMap(t, live)["get_architecture_diff"]
	text := mustRunTool(t, tool, map[string]any{
		"base_ref": baseCommit,
		"head_ref": headCommit,
	})
	report := decodeArchReport(t, text)
	if report.HeadRef != headCommit || report.Head != headCommit || report.BaseCommit != baseCommit {
		t.Fatalf("workspace refs = %+v", report)
	}
	if len(report.API.Modified) == 0 || report.API.Modified[0].Name != "Stable" {
		t.Fatalf("workspace modified API = %+v", report.API.Modified)
	}
	assertNoLeakedWorktrees(t, root)
}

func TestGetArchitectureDiffRejectsUnknownHeadRef(t *testing.T) {
	root := setupArchRepo(t)
	tool := toolMap(t, buildArchIndex(t, root))["get_architecture_diff"]
	text, failed := tool.Run(context.Background(), map[string]any{
		"base_ref": "HEAD",
		"head_ref": "does-not-exist",
	})
	if !failed || !strings.Contains(text, "head ref") {
		t.Fatalf("head ref validation = %q, failed=%v", text, failed)
	}
	assertNoLeakedWorktrees(t, root)
}

func TestGetArchitectureDiffFailOnSchemaListsEveryGate(t *testing.T) {
	tool := projectionTool(t, &index.Index{}, "get_architecture_diff", nil)
	properties, _ := tool.InputSchema["properties"].(map[string]any)
	failOn, _ := properties["fail_on"].(map[string]any)
	description, _ := failOn["description"].(string)
	for _, gate := range diff.GateNames {
		if !diff.ValidGate(gate) {
			t.Fatalf("GateNames contains invalid gate %q", gate)
		}
		if !strings.Contains(description, gate) {
			t.Fatalf("fail_on description %q does not list valid gate %q", description, gate)
		}
	}
}

func TestGetArchitectureDiffRejectsUnknownGate(t *testing.T) {
	root := setupArchRepo(t)
	tool := toolMap(t, buildArchIndex(t, root))["get_architecture_diff"]
	text, failed := tool.Run(context.Background(), map[string]any{"fail_on": "cycles,nope"})
	if !failed || !strings.Contains(text, "unknown") {
		t.Fatalf("gate validation = %q, failed=%v", text, failed)
	}
}

func TestGetArchitectureDiffHonorsConfigGatesThresholdAndOverrides(t *testing.T) {
	root := setupArchRepo(t)
	modifyArchRepo(t, root)
	writeArchFile(t, root, ".goray.yml", `diff:
  fail_on: [cycles, untested_hotspots]
  hotspot_complexity: 20
`)
	live := buildArchIndex(t, root)
	tool := toolMap(t, live)["get_architecture_diff"]

	report := decodeArchReport(t, mustRunTool(t, tool, map[string]any{"base_ref": "HEAD"}))
	if len(report.Failed) != 1 || report.Failed[0] != diff.GateCycles {
		t.Fatalf("config gates = %v, want [cycles]", report.Failed)
	}
	if len(report.Hotspots.New) != 0 {
		t.Fatalf("config threshold 20 not honored: %+v", report.Hotspots.New)
	}

	// Explicit fail_on overrides config gates but keeps the config threshold.
	report = decodeArchReport(t, mustRunTool(t, tool, map[string]any{
		"base_ref": "HEAD",
		"fail_on":  "untested_hotspots",
	}))
	if len(report.Failed) != 0 || len(report.Hotspots.New) != 0 {
		t.Fatalf("fail_on override = failed %v hotspots %+v", report.Failed, report.Hotspots.New)
	}

	// Explicit empty fail_on clears config gates too.
	report = decodeArchReport(t, mustRunTool(t, tool, map[string]any{
		"base_ref": "HEAD",
		"fail_on":  []any{},
	}))
	if len(report.Failed) != 0 {
		t.Fatalf("empty fail_on override = %v", report.Failed)
	}
}

func TestGetArchitectureDiffConfigWithLayeringRulesAndDiffSettings(t *testing.T) {
	root := setupArchRepo(t)
	modifyArchRepo(t, root)
	writeArchFile(t, root, ".goray.yml", `rules:
  layers:
    alpha: ["modules/alpha/**"]
    beta: ["modules/beta/**"]
  deny:
    - name: beta-no-alpha
      from: beta
      to: alpha
diff:
  fail_on: [layering]
`)
	live := buildArchIndex(t, root)
	tool := toolMap(t, live)["get_architecture_diff"]
	report := decodeArchReport(t, mustRunTool(t, tool, map[string]any{"base_ref": "HEAD"}))
	if !report.Layering.Configured {
		t.Fatalf("layering rules not loaded from combined config: %+v", report.Layering)
	}
	if len(report.Failed) != 1 || report.Failed[0] != diff.GateLayering {
		t.Fatalf("combined config failed gates = %v, want [layering]", report.Failed)
	}
	if len(report.Layering.New) != 1 || report.Layering.New[0].Rule != "beta-no-alpha" {
		t.Fatalf("layering new violations = %+v", report.Layering.New)
	}
}

func TestGetArchitectureDiffConfigIgnoreAndBaseline(t *testing.T) {
	root := setupArchRepo(t)
	modifyArchRepo(t, root)
	writeArchFile(t, root, ".goray.yml", `diff:
  fail_on: [cycles, dead_code, breaking_api, untested_hotspots]
ignore:
  - "internal/dead/**"
baseline: baselines/known.json
`)
	if _, err := diff.BuildContext(context.Background(), diff.Options{
		BaseRef:       "HEAD",
		Path:          root,
		WriteBaseline: true,
	}); err != nil {
		t.Fatalf("write baseline: %v", err)
	}
	live := buildArchIndex(t, root)
	tool := toolMap(t, live)["get_architecture_diff"]
	report := decodeArchReport(t, mustRunTool(t, tool, map[string]any{"base_ref": "HEAD"}))
	if len(report.Failed) != 0 {
		t.Fatalf("baselined/ignored findings triggered gates: %v", report.Failed)
	}
	if report.BaselinePath != "baselines/known.json" || report.BaselinedFindings == 0 || report.IgnoredFindings == 0 {
		t.Fatalf("baseline metadata = path %q baselined %d ignored %d", report.BaselinePath, report.BaselinedFindings, report.IgnoredFindings)
	}
	if len(report.Dead.New) != 0 || len(report.Cycles.New) != 0 || len(report.API.Removed) != 0 || len(report.Hotspots.New) != 0 {
		t.Fatalf("baselined/ignored findings still reported: %+v", report)
	}

	// New findings outside ignore/baseline still trigger gates over MCP.
	writeArchFile(t, root, "internal/fresh/fresh.go", "package fresh\n\nfunc Unused() {}\n")
	live = buildArchIndex(t, root)
	tool = toolMap(t, live)["get_architecture_diff"]
	report = decodeArchReport(t, mustRunTool(t, tool, map[string]any{"base_ref": "HEAD"}))
	if len(report.Failed) != 1 || report.Failed[0] != diff.GateDeadCode {
		t.Fatalf("new finding failed gates = %v, want [dead_code]", report.Failed)
	}
	if len(report.Dead.New) != 1 || report.Dead.New[0].Name != "Unused" {
		t.Fatalf("new dead finding = %+v", report.Dead.New)
	}
}

func TestGetArchitectureDiffHeadRefHonorsConfig(t *testing.T) {
	root := setupArchRepo(t)
	baseCommit := gitArchRun(t, root, "rev-parse", "HEAD")
	modifyArchRepo(t, root)
	writeArchFile(t, root, ".goray.yml", `diff:
  fail_on: [cycles, untested_hotspots]
  hotspot_complexity: 20
ignore:
  - "internal/dead/**"
`)
	gitArchRun(t, root, "add", "-A")
	gitArchRun(t, root, "commit", "-q", "-m", "head with config")
	headCommit := gitArchRun(t, root, "rev-parse", "HEAD")
	live := buildArchIndex(t, root)
	tool := toolMap(t, live)["get_architecture_diff"]
	report := decodeArchReport(t, mustRunTool(t, tool, map[string]any{
		"base_ref": baseCommit,
		"head_ref": headCommit,
	}))
	if len(report.Failed) != 1 || report.Failed[0] != diff.GateCycles {
		t.Fatalf("ref config failed gates = %v, want [cycles]", report.Failed)
	}
	if len(report.Hotspots.New) != 0 || len(report.Dead.New) != 0 || report.IgnoredFindings == 0 {
		t.Fatalf("ref config threshold/ignore = hotspots %+v dead %+v ignored %d", report.Hotspots.New, report.Dead.New, report.IgnoredFindings)
	}
	assertNoLeakedWorktrees(t, root)
}

func TestGetArchitectureDiffRejectsInvalidConfigWithBadKey(t *testing.T) {
	root := setupArchRepo(t)
	writeArchFile(t, root, ".goray.yml", "diff:\n  fail_on: [cycles, nope]\n")
	tool := toolMap(t, buildArchIndex(t, root))["get_architecture_diff"]
	text, failed := tool.Run(context.Background(), map[string]any{"base_ref": "HEAD"})
	if !failed || !strings.Contains(text, "architecture_diff_failed") || !strings.Contains(text, "diff.fail_on") || !strings.Contains(text, "nope") {
		t.Fatalf("invalid config result = %q, failed=%v", text, failed)
	}
}
