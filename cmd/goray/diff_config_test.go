package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/yanulabs/goray/internal/diff"
)

func runDiffJSONCLI(t *testing.T, args ...string) (diff.Report, int, string, string) {
	t.Helper()
	full := append([]string{"diff"}, args...)
	full = append(full, "--format", "json")
	var stdout, stderr bytes.Buffer
	code := runCLI(full, &stdout, &stderr, nil)
	var report diff.Report
	if stdout.Len() > 0 {
		if err := json.Unmarshal(stdout.Bytes(), &report); err != nil {
			t.Fatalf("invalid JSON (exit %d): %v\nstdout=%s\nstderr=%s", code, err, stdout.String(), stderr.String())
		}
	}
	return report, code, stdout.String(), stderr.String()
}

func TestParseDiffArgsConfigFlags(t *testing.T) {
	opts, err := parseDiffArgs([]string{
		"--hotspot-complexity", "15",
		"--ignore", "internal/generated/**, example.com/app/legacy/**",
		"--baseline", "baselines/known.json",
		"--write-baseline",
		"--fail-on", "cycles,breaking_api",
	})
	if err != nil {
		t.Fatal(err)
	}
	if opts.hotspotComplexity != 15 {
		t.Fatalf("hotspotComplexity = %d", opts.hotspotComplexity)
	}
	if !opts.ignoreSet || strings.Join(opts.ignore, "|") != "internal/generated/**|example.com/app/legacy/**" {
		t.Fatalf("ignore = %v set=%v", opts.ignore, opts.ignoreSet)
	}
	if !opts.baselineSet || opts.baselinePath != "baselines/known.json" || !opts.writeBaseline {
		t.Fatalf("baseline opts = %q set=%v write=%v", opts.baselinePath, opts.baselineSet, opts.writeBaseline)
	}
	if !opts.failOnSet || strings.Join(opts.failOn, ",") != "cycles,breaking_api" {
		t.Fatalf("failOn = %v set=%v", opts.failOn, opts.failOnSet)
	}

	empty, err := parseDiffArgs([]string{"--fail-on", "", "--ignore", ""})
	if err != nil {
		t.Fatal(err)
	}
	if !empty.failOnSet || len(empty.failOn) != 0 || !empty.ignoreSet || len(empty.ignore) != 0 {
		t.Fatalf("explicit empty overrides = %+v", empty)
	}

	for _, args := range [][]string{
		{"--hotspot-complexity", "0"},
		{"--hotspot-complexity", "-2"},
		{"--write-baseline", "--head", "main"},
		{"--write-baseline", "HEAD..main"},
	} {
		if _, err := parseDiffArgs(args); err == nil {
			t.Fatalf("parseDiffArgs(%v) unexpectedly succeeded", args)
		}
	}
}

func TestDiffConfigGatesThresholdAndCLIOverrides(t *testing.T) {
	root := setupDiffRepo(t)
	modifyDiffRepo(t, root)
	writeRulesConfig(t, root, `diff:
  fail_on: [cycles, untested_hotspots]
  hotspot_complexity: 20
`)

	report, code, _, stderr := runDiffJSONCLI(t, "HEAD", root)
	if code != 1 {
		t.Fatalf("config gate exit = %d, want 1\nstderr=%s", code, stderr)
	}
	if len(report.Failed) != 1 || report.Failed[0] != diff.GateCycles {
		t.Fatalf("config failed gates = %v, want [cycles]", report.Failed)
	}
	if len(report.Hotspots.New) != 0 {
		t.Fatalf("threshold 20 should suppress hotspots: %+v", report.Hotspots.New)
	}

	// Explicit --fail-on replaces config fail_on, while config threshold stays.
	report, code, _, _ = runDiffJSONCLI(t, "HEAD", root, "--fail-on", "untested_hotspots")
	if code != 0 || len(report.Failed) != 0 {
		t.Fatalf("--fail-on override = exit %d failed %v", code, report.Failed)
	}
	if len(report.Hotspots.New) != 0 {
		t.Fatalf("config threshold not honored with fail_on override: %+v", report.Hotspots.New)
	}

	// Explicit --hotspot-complexity overrides config threshold; config gates stay.
	report, code, _, _ = runDiffJSONCLI(t, "HEAD", root, "--hotspot-complexity", "5")
	if code != 1 {
		t.Fatalf("threshold override exit = %d, want 1", code)
	}
	if len(report.Failed) != 2 || report.Failed[0] != diff.GateCycles || report.Failed[1] != diff.GateUntestedHotspots {
		t.Fatalf("threshold override failed gates = %v", report.Failed)
	}
	if len(report.Hotspots.New) == 0 || report.Hotspots.New[0].Name != "Complex" {
		t.Fatalf("threshold override hotspots = %+v", report.Hotspots.New)
	}

	// An explicit empty --fail-on clears config gates.
	report, code, _, _ = runDiffJSONCLI(t, "HEAD", root, "--fail-on", "")
	if code != 0 || len(report.Failed) != 0 {
		t.Fatalf("empty --fail-on = exit %d failed %v", code, report.Failed)
	}

	// Without a config file, flags and defaults behave as before.
	if err := os.Remove(filepath.Join(root, ".goray.yml")); err != nil {
		t.Fatal(err)
	}
	report, code, _, _ = runDiffJSONCLI(t, "HEAD", root)
	if code != 0 || len(report.Failed) != 0 || len(report.Hotspots.New) == 0 {
		t.Fatalf("no-config behavior = exit %d failed %v hotspots %+v", code, report.Failed, report.Hotspots.New)
	}
}

func TestDiffConfigIgnoreAndBaselineWorkflow(t *testing.T) {
	root := setupDiffRepo(t)
	modifyDiffRepo(t, root)
	writeRulesConfig(t, root, `diff:
  fail_on: [cycles, dead_code, breaking_api, untested_hotspots]
ignore:
  - "internal/dead/**"
`)

	report, code, _, stderr := runDiffJSONCLI(t, "HEAD", root)
	if code != 1 {
		t.Fatalf("ignore-only gate exit = %d, want 1\nstderr=%s", code, stderr)
	}
	if report.IgnoredFindings == 0 {
		t.Fatalf("ignored findings count = 0")
	}
	if len(report.Dead.New) != 0 {
		t.Fatalf("ignored dead finding still reported: %+v", report.Dead.New)
	}
	if len(report.Failed) != 3 || report.Failed[0] != diff.GateCycles || report.Failed[1] != diff.GateBreakingAPI || report.Failed[2] != diff.GateUntestedHotspots {
		t.Fatalf("ignored dead code still triggered gate: %v", report.Failed)
	}

	// Snapshot current (post-ignore) findings into the configured baseline.
	writeRulesConfig(t, root, `diff:
  fail_on: [cycles, dead_code, breaking_api, untested_hotspots]
ignore:
  - "internal/dead/**"
baseline: baselines/known.json
`)
	report, code, _, stderr = runDiffJSONCLI(t, "HEAD", root, "--write-baseline")
	if code != 0 {
		t.Fatalf("--write-baseline exit = %d, want 0\nstderr=%s", code, stderr)
	}
	if report.BaselinePath != "baselines/known.json" || len(report.Failed) != 0 {
		t.Fatalf("write-baseline report = path %q failed %v", report.BaselinePath, report.Failed)
	}
	baselinePath := filepath.Join(root, "baselines", "known.json")
	data, err := os.ReadFile(baselinePath)
	if err != nil {
		t.Fatalf("baseline not written: %v", err)
	}
	if !strings.Contains(string(data), `"version": 1`) || strings.Contains(string(data), `"dead_code.new"`) {
		t.Fatalf("baseline content unexpected:\n%s", data)
	}
	if !strings.Contains(filepath.ToSlash(stderr), "wrote baseline baselines/known.json") {
		t.Fatalf("stderr missing baseline write note: %q", stderr)
	}

	// Applying the baseline suppresses accepted findings and passes gates.
	report, code, _, stderr = runDiffJSONCLI(t, "HEAD", root)
	if code != 0 || len(report.Failed) != 0 {
		t.Fatalf("baseline apply exit = %d failed %v\nstderr=%s", code, report.Failed, stderr)
	}
	if report.BaselinePath != "baselines/known.json" || report.BaselinedFindings == 0 {
		t.Fatalf("baseline metadata = path %q count %d", report.BaselinePath, report.BaselinedFindings)
	}
	if len(report.Cycles.New) != 0 || len(report.API.Removed) != 0 || len(report.API.Modified) != 0 || len(report.Hotspots.New) != 0 {
		t.Fatalf("baselined findings still reported: %+v", report)
	}

	// SARIF stays compatible and contains no baselined results.
	var sarifOut, sarifErr bytes.Buffer
	if code := runCLI([]string{"diff", "HEAD", root, "--format", "sarif"}, &sarifOut, &sarifErr, nil); code != 0 {
		t.Fatalf("sarif baseline exit = %d\nstderr=%s", code, sarifErr.String())
	}
	var sarif struct {
		Runs []struct {
			Results []any `json:"results"`
		} `json:"runs"`
	}
	if err := json.Unmarshal(sarifOut.Bytes(), &sarif); err != nil {
		t.Fatalf("invalid SARIF: %v\n%s", err, sarifOut.String())
	}
	if len(sarif.Runs) != 1 || len(sarif.Runs[0].Results) != 0 {
		t.Fatalf("baselined SARIF results = %+v", sarif)
	}

	// Markdown surfaces the baseline metadata.
	var mdOut, mdErr bytes.Buffer
	if code := runCLI([]string{"diff", "HEAD", root}, &mdOut, &mdErr, nil); code != 0 {
		t.Fatalf("markdown baseline exit = %d\nstderr=%s", code, mdErr.String())
	}
	mdSlash := filepath.ToSlash(mdOut.String())
	if !strings.Contains(mdSlash, "## Configuration") || !strings.Contains(mdSlash, "Baselined findings:") || !strings.Contains(mdSlash, "baselines/known.json") {
		t.Fatalf("markdown missing baseline metadata:\n%s", mdOut.String())
	}

	// A new finding outside ignore/baseline still fails the gate.
	writeDiffFile(t, root, "internal/fresh/fresh.go", "package fresh\n\nfunc Unused() {}\n")
	report, code, _, _ = runDiffJSONCLI(t, "HEAD", root)
	if code != 1 {
		t.Fatalf("new finding exit = %d, want 1", code)
	}
	if len(report.Failed) != 1 || report.Failed[0] != diff.GateDeadCode {
		t.Fatalf("new finding failed gates = %v, want [dead_code]", report.Failed)
	}
	if len(report.Dead.New) != 1 || report.Dead.New[0].Name != "Unused" {
		t.Fatalf("new dead finding = %+v", report.Dead.New)
	}

	// --baseline "" disables the configured baseline.
	report, code, _, _ = runDiffJSONCLI(t, "HEAD", root, "--baseline", "")
	if code != 1 || report.BaselinedFindings != 0 || report.BaselinePath != "" {
		t.Fatalf("baseline disable = exit %d baselined %d path %q", code, report.BaselinedFindings, report.BaselinePath)
	}

	// --baseline overrides the configured path for both read and write.
	otherPath := filepath.Join(root, "other.json")
	report, code, _, _ = runDiffJSONCLI(t, "HEAD", root, "--baseline", "other.json", "--write-baseline")
	if code != 0 || report.BaselinePath != "other.json" {
		t.Fatalf("baseline override write = exit %d path %q", code, report.BaselinePath)
	}
	if _, err := os.Stat(otherPath); err != nil {
		t.Fatalf("override baseline not written: %v", err)
	}

	// Malformed and missing configured baseline files exit 2 with the path.
	if err := os.WriteFile(baselinePath, []byte("{"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, code, _, stderr = runDiffJSONCLI(t, "HEAD", root)
	stderrSlash := filepath.ToSlash(stderr)
	if code != 2 || !strings.Contains(stderrSlash, "invalid baseline") || !strings.Contains(stderrSlash, "baselines/known.json") {
		t.Fatalf("malformed baseline = exit %d stderr %q", code, stderr)
	}
	if err := os.Remove(baselinePath); err != nil {
		t.Fatal(err)
	}
	_, code, _, stderr = runDiffJSONCLI(t, "HEAD", root)
	stderrSlash = filepath.ToSlash(stderr)
	if code != 2 || !strings.Contains(stderrSlash, "cannot read baseline") || !strings.Contains(stderrSlash, "baselines/known.json") {
		t.Fatalf("missing baseline = exit %d stderr %q", code, stderr)
	}
}

func TestDiffInvalidConfigExits2WithBadKey(t *testing.T) {
	root := setupDiffRepo(t)
	cases := []struct {
		name string
		body string
		want []string
	}{
		{
			name: "unknown diff key",
			body: "diff:\n  nope: true\n",
			want: []string{"nope"},
		},
		{
			name: "invalid fail_on gate",
			body: "diff:\n  fail_on: [cycles, nope]\n",
			want: []string{"diff.fail_on", "nope"},
		},
		{
			name: "invalid hotspot complexity",
			body: "diff:\n  hotspot_complexity: 0\n",
			want: []string{"diff.hotspot_complexity"},
		},
		{
			name: "invalid ignore glob",
			body: "ignore: [\"[\"]\n",
			want: []string{"ignore[0]", "invalid glob"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			writeRulesConfig(t, root, tc.body)
			var stdout, stderr bytes.Buffer
			code := runCLI([]string{"diff", "HEAD", root, "--format", "json"}, &stdout, &stderr, nil)
			if code != 2 {
				t.Fatalf("exit = %d, want 2\nstdout=%s\nstderr=%s", code, stdout.String(), stderr.String())
			}
			for _, want := range tc.want {
				if !strings.Contains(stderr.String(), want) {
					t.Errorf("stderr %q missing %q", stderr.String(), want)
				}
			}
		})
	}
}

func TestDiffWriteBaselineDefaultPathWithoutConfig(t *testing.T) {
	root := setupDiffRepo(t)
	modifyDiffRepo(t, root)

	report, code, _, stderr := runDiffJSONCLI(t, "HEAD", root, "--write-baseline")
	if code != 0 || report.BaselinePath != diff.DefaultBaselineFile {
		t.Fatalf("default baseline write = exit %d path %q\nstderr=%s", code, report.BaselinePath, stderr)
	}
	baselinePath := filepath.Join(root, diff.DefaultBaselineFile)
	if _, err := os.Stat(baselinePath); err != nil {
		t.Fatalf("default baseline not written: %v", err)
	}

	report, code, _, _ = runDiffJSONCLI(t, "HEAD", root, "--fail-on", "cycles,breaking_api,dead_code,untested_hotspots")
	if code != 0 || len(report.Failed) != 0 || report.BaselinedFindings == 0 || report.BaselinePath != diff.DefaultBaselineFile {
		t.Fatalf("default baseline apply = exit %d failed %v baselined %d path %q", code, report.Failed, report.BaselinedFindings, report.BaselinePath)
	}

	writeDiffFile(t, root, "internal/fresh/fresh.go", "package fresh\n\nfunc Unused() {}\n")
	report, code, _, _ = runDiffJSONCLI(t, "HEAD", root, "--fail-on", "dead_code")
	if code != 1 || len(report.Failed) != 1 || report.Failed[0] != diff.GateDeadCode || len(report.Dead.New) != 1 {
		t.Fatalf("default baseline new finding = exit %d failed %v dead %+v", code, report.Failed, report.Dead.New)
	}
}

func TestDiffConfigJSONFile(t *testing.T) {
	root := setupDiffRepo(t)
	modifyDiffRepo(t, root)
	writeDiffFile(t, root, ".goray.json", `{
  "diff": {"fail_on": ["cycles"]},
  "ignore": ["internal/dead/**"]
}`)
	report, code, _, stderr := runDiffJSONCLI(t, "HEAD", root)
	if code != 1 || len(report.Failed) != 1 || report.Failed[0] != diff.GateCycles {
		t.Fatalf(".goray.json config = exit %d failed %v\nstderr=%s", code, report.Failed, stderr)
	}
	if len(report.Dead.New) != 0 || report.IgnoredFindings == 0 {
		t.Fatalf(".goray.json ignore = dead %+v ignored %d", report.Dead.New, report.IgnoredFindings)
	}
}

func TestDiffConfigRefDiffHonorsThresholdIgnoreAndBaseline(t *testing.T) {
	root := setupDiffRepo(t)
	baseCommit := gitRun(t, root, "rev-parse", "HEAD")
	modifyDiffRepo(t, root)
	writeRulesConfig(t, root, `diff:
  fail_on: [cycles, dead_code, breaking_api, untested_hotspots]
  hotspot_complexity: 20
ignore:
  - "internal/dead/**"
baseline: baselines/known.json
`)

	// Snapshot findings against baseCommit from the working tree.
	report, code, _, stderr := runDiffJSONCLI(t, baseCommit, root, "--write-baseline")
	if code != 0 || report.BaselinePath != "baselines/known.json" {
		t.Fatalf("working-tree baseline write = exit %d path %q\nstderr=%s", code, report.BaselinePath, stderr)
	}
	headCommit := commitDiffRepo(t, root, "head with config and baseline")

	// Ref diff loads config and baseline from the head commit worktree.
	report, code, _, stderr = runDiffJSONCLI(t, baseCommit+".."+headCommit, root)
	if code != 0 || len(report.Failed) != 0 {
		t.Fatalf("ref diff baseline apply = exit %d failed %v\nstderr=%s", code, report.Failed, stderr)
	}
	if report.HeadRef != headCommit || report.Head != headCommit || report.BaseCommit != baseCommit {
		t.Fatalf("ref diff commits = %q/%q base %q", report.BaseRef, report.HeadRef, report.BaseCommit)
	}
	if report.BaselinePath != "baselines/known.json" || report.BaselinedFindings == 0 || report.IgnoredFindings == 0 {
		t.Fatalf("ref diff config metadata = baseline %q baselined %d ignored %d", report.BaselinePath, report.BaselinedFindings, report.IgnoredFindings)
	}
	if len(report.Hotspots.New) != 0 || len(report.Dead.New) != 0 {
		t.Fatalf("ref diff threshold/ignore not honored: hotspots=%+v dead=%+v", report.Hotspots.New, report.Dead.New)
	}

	// CLI threshold override applies to ref diffs too: lowering the threshold
	// surfaces a hotspot absent from the baseline, which still triggers.
	report, code, _, _ = runDiffJSONCLI(t, baseCommit+".."+headCommit, root, "--hotspot-complexity", "5")
	if code != 1 || len(report.Failed) != 1 || report.Failed[0] != diff.GateUntestedHotspots {
		t.Fatalf("ref diff threshold override = exit %d failed %v", code, report.Failed)
	}
	if len(report.Hotspots.New) != 1 || report.Hotspots.New[0].Name != "Complex" {
		t.Fatalf("ref diff threshold override hotspots = %+v", report.Hotspots.New)
	}

	// A new finding committed after the baseline still triggers the gate.
	writeDiffFile(t, root, "internal/fresh/fresh.go", "package fresh\n\nfunc Unused() {}\n")
	head2 := commitDiffRepo(t, root, "new finding")
	report, code, _, _ = runDiffJSONCLI(t, baseCommit+".."+head2, root)
	if code != 1 || len(report.Failed) != 1 || report.Failed[0] != diff.GateDeadCode {
		t.Fatalf("ref diff new finding = exit %d failed %v", code, report.Failed)
	}
	if len(report.Dead.New) != 1 || report.Dead.New[0].Name != "Unused" {
		t.Fatalf("ref diff new dead finding = %+v", report.Dead.New)
	}

	// --write-baseline requires a working-tree diff.
	var stdout, stderrBuf bytes.Buffer
	if code := runCLI([]string{"diff", baseCommit + ".." + head2, root, "--write-baseline"}, &stdout, &stderrBuf, nil); code != 2 {
		t.Fatalf("ref diff write-baseline exit = %d, want 2\nstderr=%s", code, stderrBuf.String())
	}
	if !strings.Contains(stderrBuf.String(), "--write-baseline requires a working-tree diff") {
		t.Fatalf("ref diff write-baseline stderr = %q", stderrBuf.String())
	}
}

func TestDiffConfigRejectsEscapingBaselineForReadAndWrite(t *testing.T) {
	root := setupDiffRepo(t)
	modifyDiffRepo(t, root)

	t.Run("absolute baseline", func(t *testing.T) {
		outside := filepath.Join(t.TempDir(), "outside-baseline.json")
		writeRulesConfig(t, root, fmt.Sprintf("baseline: %q\n", filepath.ToSlash(outside)))
		for _, args := range [][]string{
			{"HEAD", root},
			{"HEAD", root, "--write-baseline"},
		} {
			_, code, _, stderr := runDiffJSONCLI(t, args...)
			if code != 2 || !strings.Contains(stderr, "baseline") || !strings.Contains(stderr, "relative") {
				t.Fatalf("args %v = exit %d stderr %q, want exit 2 relative-baseline error", args, code, stderr)
			}
			if _, err := os.Stat(outside); !os.IsNotExist(err) {
				t.Fatalf("outside baseline %s was touched: err=%v", outside, err)
			}
		}
	})

	t.Run("parent traversal", func(t *testing.T) {
		outsideName := filepath.Base(root) + "-escape-baseline.json"
		outside := filepath.Join(filepath.Dir(root), outsideName)
		t.Cleanup(func() { _ = os.Remove(outside) })
		writeRulesConfig(t, root, "baseline: ../"+outsideName+"\n")
		for _, args := range [][]string{
			{"HEAD", root},
			{"HEAD", root, "--write-baseline"},
		} {
			_, code, _, stderr := runDiffJSONCLI(t, args...)
			if code != 2 || !strings.Contains(stderr, "baseline") || !strings.Contains(stderr, "outside") {
				t.Fatalf("args %v = exit %d stderr %q, want exit 2 outside-root error", args, code, stderr)
			}
			if _, err := os.Stat(outside); !os.IsNotExist(err) {
				t.Fatalf("escaped baseline %s was created: err=%v", outside, err)
			}
		}
	})

	t.Run("symlink escape", func(t *testing.T) {
		outside := filepath.Join(t.TempDir(), "symlink-target.json")
		const sentinel = `{"version":1,"findings":[]}`
		if err := os.WriteFile(outside, []byte(sentinel), 0o600); err != nil {
			t.Fatal(err)
		}
		link := filepath.Join(root, "escape-baseline.json")
		if err := os.Symlink(outside, link); err != nil {
			t.Skipf("symlinks unavailable: %v", err)
		}
		t.Cleanup(func() { _ = os.Remove(link) })
		writeRulesConfig(t, root, "baseline: escape-baseline.json\n")
		for _, args := range [][]string{
			{"HEAD", root},
			{"HEAD", root, "--write-baseline"},
		} {
			_, code, _, stderr := runDiffJSONCLI(t, args...)
			if code != 2 || !strings.Contains(stderr, "baseline") || !strings.Contains(stderr, "outside") {
				t.Fatalf("args %v = exit %d stderr %q, want exit 2 outside-root error", args, code, stderr)
			}
			data, err := os.ReadFile(outside)
			if err != nil || string(data) != sentinel {
				t.Fatalf("symlink target %s changed: err=%v data=%q", outside, err, data)
			}
		}
	})

	t.Run("explicit override stays unrestricted", func(t *testing.T) {
		outside := filepath.Join(t.TempDir(), "explicit-baseline.json")
		writeRulesConfig(t, root, "baseline: ../unused-escape.json\n")
		report, code, _, stderr := runDiffJSONCLI(t, "HEAD", root, "--baseline", outside, "--write-baseline")
		if code != 0 {
			t.Fatalf("explicit --baseline exit = %d, want 0\nstderr=%s", code, stderr)
		}
		if report.BaselinePath == "" {
			t.Fatal("explicit --baseline metadata missing")
		}
		if _, err := os.Stat(outside); err != nil {
			t.Fatalf("explicit --baseline was not written: %v", err)
		}
	})
}
