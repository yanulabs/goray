package diff

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/yanulabs/goray/internal/index"
	"github.com/yanulabs/goray/internal/layering"
)

func sampleDiffReport() Report {
	return Report{
		Summary: Counters{Packages: 3, Symbols: 9},
		Cycles: Cycles{
			New:         []string{"alpha -> beta -> alpha", "legacy -> api -> legacy"},
			Resolved:    []string{"old -> older -> old"},
			NewSCCEdges: []string{"alpha -> beta", "legacy -> api"},
		},
		API: API{
			Removed: []APIChange{{
				ID: "sym:example.com/app/legacy.Removed", Name: "Removed", Kind: "func",
				File: "legacy/removed.go", Line: 1,
			}},
			Modified: []APIChange{{
				ID: "sym:example.com/app/api.Stable", Name: "Stable", Kind: "func",
				File: "api/api.go", Line: 2,
				Before: "func Stable(x int) int", After: "func Stable(x int64) int64",
			}},
			Added: []APIChange{{
				ID: "sym:example.com/app/api.Added", Name: "Added", Kind: "func",
				File: "api/api.go", Line: 3, Before: "func Added()",
			}},
		},
		UndocumentedAPI: []APIChange{{
			ID: "sym:example.com/app/api.Fresh", Name: "Fresh", Kind: "func",
			File: "api/fresh.go", Line: 4,
		}},
		Hotspots: Hotspots{
			New: []Hotspot{{
				ID: "example.com/app/legacy.Complex", Name: "Complex", File: "legacy/complex.go",
				Line: 5, Module: "legacy", AfterCC: 12, AfterLOC: 20,
			}},
			TopDelta: []Hotspot{{
				ID: "example.com/app/api.Changed", Name: "Changed", File: "api/api.go",
				Line: 6, Module: "api", BeforeCC: 10, AfterCC: 12, BeforeLOC: 10, AfterLOC: 15,
				DeltaCC: 2, DeltaLOC: 5,
			}},
		},
		Dead: DeadCode{
			New: []DeadItem{{
				ID: "example.com/app/legacy.Dead", Name: "Dead", Kind: "func",
				Module: "legacy", File: "legacy/dead.go", Line: 7,
			}},
			Removed: []DeadItem{{
				ID: "example.com/app/api.Old", Name: "Old", Kind: "func",
				Module: "api", File: "api/old.go", Line: 8,
			}},
		},
		Layering: layering.Report{
			Configured: true,
			ConfigPath: ".goray.yml",
			Violations: []layering.Violation{
				{Rule: "r", From: "example.com/app/legacy", To: "example.com/app/api", File: "legacy/viol.go", Line: 9, Message: "m"},
				{Rule: "r", From: "example.com/app/api", To: "example.com/app/legacy", File: "api/viol.go", Line: 10, Message: "m"},
			},
			New: []layering.Violation{
				{Rule: "r", From: "example.com/app/legacy", To: "example.com/app/api", File: "legacy/viol.go", Line: 9, Message: "m"},
			},
			Resolved: []layering.Violation{
				{Rule: "r", From: "example.com/app/api", To: "example.com/app/legacy", File: "api/viol.go", Line: 10, Message: "m"},
			},
			Total: 2,
		},
	}
}

func TestResolveDiffSettingsPrecedence(t *testing.T) {
	root := t.TempDir()
	configDir := filepath.Join(root, "config")
	configPath := filepath.Join(configDir, ".goray.yml")
	cfg := layering.Config{
		Diff: layering.DiffConfig{
			FailOn:            layering.StringList{"cycles", "dead_code"},
			HotspotComplexity: intPtr(7),
		},
		Ignore:   layering.StringList{"legacy/**"},
		Baseline: "known.json",
	}
	cases := []struct {
		name          string
		opts          Options
		cfg           layering.Config
		configured    bool
		wantFailOn    []string
		wantThreshold int
		wantIgnore    string
		wantBaseline  string
		wantDisplay   string
	}{
		{
			name:          "defaults without config",
			wantThreshold: DefaultHotspotComplexity,
		},
		{
			name:          "config values",
			cfg:           cfg,
			configured:    true,
			wantFailOn:    []string{GateCycles, GateDeadCode},
			wantThreshold: 7,
			wantIgnore:    "legacy/**",
			wantBaseline:  filepath.Join(configDir, "known.json"),
			wantDisplay:   "known.json",
		},
		{
			name:       "explicit fail_on overrides config",
			opts:       Options{FailOn: []string{GateBreakingAPI}, FailOnSet: true},
			cfg:        cfg,
			configured: true,
			// Remaining config values still apply.
			wantFailOn:    []string{GateBreakingAPI},
			wantThreshold: 7,
			wantIgnore:    "legacy/**",
			wantBaseline:  filepath.Join(configDir, "known.json"),
			wantDisplay:   "known.json",
		},
		{
			name:          "explicit empty fail_on clears config gates",
			opts:          Options{FailOnSet: true},
			cfg:           cfg,
			configured:    true,
			wantThreshold: 7,
			wantIgnore:    "legacy/**",
			wantBaseline:  filepath.Join(configDir, "known.json"),
			wantDisplay:   "known.json",
		},
		{
			name:          "hotspot flag overrides config",
			opts:          Options{HotspotComplexity: 20},
			cfg:           cfg,
			configured:    true,
			wantFailOn:    []string{GateCycles, GateDeadCode},
			wantThreshold: 20,
			wantIgnore:    "legacy/**",
			wantBaseline:  filepath.Join(configDir, "known.json"),
			wantDisplay:   "known.json",
		},
		{
			name:          "ignore override replaces config",
			opts:          Options{Ignore: []string{"api/**"}, IgnoreSet: true},
			cfg:           cfg,
			configured:    true,
			wantFailOn:    []string{GateCycles, GateDeadCode},
			wantThreshold: 7,
			wantIgnore:    "api/**",
			wantBaseline:  filepath.Join(configDir, "known.json"),
			wantDisplay:   "known.json",
		},
		{
			name:          "empty ignore override disables config ignore",
			opts:          Options{IgnoreSet: true},
			cfg:           cfg,
			configured:    true,
			wantFailOn:    []string{GateCycles, GateDeadCode},
			wantThreshold: 7,
			wantBaseline:  filepath.Join(configDir, "known.json"),
			wantDisplay:   "known.json",
		},
		{
			name:          "baseline override relative to indexed root",
			opts:          Options{BaselinePath: "other/base.json", BaselinePathSet: true},
			cfg:           cfg,
			configured:    true,
			wantFailOn:    []string{GateCycles, GateDeadCode},
			wantThreshold: 7,
			wantIgnore:    "legacy/**",
			wantBaseline:  filepath.Join(root, "other", "base.json"),
			wantDisplay:   "other/base.json",
		},
		{
			name:          "empty baseline override disables config baseline",
			opts:          Options{BaselinePathSet: true},
			cfg:           cfg,
			configured:    true,
			wantFailOn:    []string{GateCycles, GateDeadCode},
			wantThreshold: 7,
			wantIgnore:    "legacy/**",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			settings, err := resolveDiffSettings(tc.opts, tc.cfg, configPath, tc.configured, root)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(settings.failOn, tc.wantFailOn) {
				t.Errorf("failOn = %v, want %v", settings.failOn, tc.wantFailOn)
			}
			if settings.hotspotComplexity != tc.wantThreshold {
				t.Errorf("hotspotComplexity = %d, want %d", settings.hotspotComplexity, tc.wantThreshold)
			}
			if tc.wantIgnore == "" {
				if settings.ignore != nil && settings.ignore.Len() > 0 {
					t.Errorf("ignore unexpectedly configured")
				}
			} else if settings.ignore == nil || !settings.ignore.Match(tc.wantIgnore) {
				t.Errorf("ignore matcher does not match %q", tc.wantIgnore)
			}
			if settings.baselinePath != tc.wantBaseline {
				t.Errorf("baselinePath = %q, want %q", settings.baselinePath, tc.wantBaseline)
			}
			if settings.baselineDisplay != tc.wantDisplay {
				t.Errorf("baselineDisplay = %q, want %q", settings.baselineDisplay, tc.wantDisplay)
			}
		})
	}
}

func TestResolveDiffSettingsValidationErrors(t *testing.T) {
	root := t.TempDir()
	cases := []struct {
		name       string
		opts       Options
		cfg        layering.Config
		configured bool
		want       string
	}{
		{
			name: "negative threshold option",
			opts: Options{HotspotComplexity: -1},
			want: "hotspot complexity",
		},
		{
			name:       "invalid config threshold",
			cfg:        layering.Config{Diff: layering.DiffConfig{HotspotComplexity: intPtr(0)}},
			configured: true,
			want:       "diff.hotspot_complexity",
		},
		{
			name:       "invalid config gate",
			cfg:        layering.Config{Diff: layering.DiffConfig{FailOn: layering.StringList{"nope"}}},
			configured: true,
			want:       "diff.fail_on",
		},
		{
			name: "invalid ignore glob option",
			opts: Options{Ignore: []string{"["}, IgnoreSet: true},
			want: "ignore[0]",
		},
		{
			name: "write baseline without path",
			opts: Options{WriteBaseline: true, BaselinePathSet: true},
			want: "--write-baseline requires a baseline path",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := resolveDiffSettings(tc.opts, tc.cfg, filepath.Join(root, ".goray.yml"), tc.configured, root)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %v, want substring %q", err, tc.want)
			}
			var usage *UsageError
			if !errors.As(err, &usage) {
				t.Fatalf("error type = %T, want *UsageError", err)
			}
		})
	}
}

func TestFilterReportIgnoredExcludesFindingsAndGates(t *testing.T) {
	matcher, err := layering.NewGlobMatcher([]string{"legacy/**"})
	if err != nil {
		t.Fatal(err)
	}
	report := sampleDiffReport()
	removed := filterReportIgnored(&report, matcher, nil, nil)
	if removed != 6 {
		t.Fatalf("removed = %d, want 6", removed)
	}
	if !reflect.DeepEqual(report.Cycles.New, []string{"alpha -> beta -> alpha"}) {
		t.Fatalf("cycles.new = %v", report.Cycles.New)
	}
	if !reflect.DeepEqual(report.Cycles.NewSCCEdges, []string{"alpha -> beta"}) {
		t.Fatalf("cycles.new_scc_edges = %v", report.Cycles.NewSCCEdges)
	}
	if !reflect.DeepEqual(report.Cycles.Resolved, []string{"old -> older -> old"}) {
		t.Fatalf("cycles.resolved = %v", report.Cycles.Resolved)
	}
	if len(report.API.Removed) != 0 || len(report.API.Modified) != 1 || len(report.API.Added) != 1 {
		t.Fatalf("api after ignore = %+v", report.API)
	}
	if len(report.UndocumentedAPI) != 1 {
		t.Fatalf("undocumented after ignore = %+v", report.UndocumentedAPI)
	}
	if len(report.Hotspots.New) != 0 || len(report.Hotspots.TopDelta) != 1 {
		t.Fatalf("hotspots after ignore = %+v", report.Hotspots)
	}
	if len(report.Dead.New) != 0 || len(report.Dead.Removed) != 1 {
		t.Fatalf("dead after ignore = %+v", report.Dead)
	}
	if len(report.Layering.New) != 0 || len(report.Layering.Resolved) != 1 {
		t.Fatalf("layering delta after ignore = %+v", report.Layering)
	}
	if len(report.Layering.Violations) != 1 || report.Layering.Violations[0].File != "api/viol.go" || report.Layering.Total != 1 {
		t.Fatalf("layering current after ignore = %+v", report.Layering)
	}
	if report.Summary.Packages != 3 || report.Summary.Symbols != 9 {
		t.Fatalf("summary changed by ignore: %+v", report.Summary)
	}
	if GateTriggered(report, GateDeadCode) || GateTriggered(report, GateLayering) {
		t.Fatalf("ignored findings still trigger gates: dead=%v layering=%v",
			GateTriggered(report, GateDeadCode), GateTriggered(report, GateLayering))
	}
	if !GateTriggered(report, GateCycles) {
		t.Fatal("remaining new cycle should still trigger cycles gate")
	}
}

func TestFilterReportIgnoredMatchesPackageGlobsViaIndex(t *testing.T) {
	idx := &index.Index{
		Packages: map[string]*index.PkgInfo{
			"example.com/app/legacy": {PkgPath: "example.com/app/legacy", RelPath: "legacy", ModuleArea: "legacy"},
			"example.com/app/other":  {PkgPath: "example.com/app/other", RelPath: "other", ModuleArea: "other"},
		},
		Symbols: map[string]*index.Symbol{
			"example.com/app/legacy.Func": {
				ID: "example.com/app/legacy.Func", Name: "Func", Kind: "func",
				PkgPath: "example.com/app/legacy", PkgRel: "legacy", ModuleArea: "legacy",
				File: "custom/location.go", Line: 1, Exported: true,
			},
		},
	}
	cases := []struct {
		name string
		glob string
		want bool
	}{
		{name: "full import path", glob: "example.com/app/legacy/**", want: true},
		{name: "module relative package", glob: "legacy/**", want: true},
		{name: "module area", glob: "legacy", want: true},
		{name: "file path", glob: "custom/location.go", want: true},
		{name: "unrelated package", glob: "other/**", want: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			matcher, err := layering.NewGlobMatcher([]string{tc.glob})
			if err != nil {
				t.Fatal(err)
			}
			report := Report{API: API{Added: []APIChange{{
				ID: "sym:example.com/app/legacy.Func", Name: "Func", Kind: "func",
				File: "custom/location.go", Line: 1, Before: "func Func()",
			}}}}
			removed := filterReportIgnored(&report, matcher, nil, idx)
			if got := removed == 1; got != tc.want {
				t.Fatalf("removed=%d (len=%d), want removed=%v", removed, len(report.API.Added), tc.want)
			}
		})
	}
}

func TestBaselineSnapshotSuppressesAcceptedButNotNewFindings(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "baseline.json")
	original := sampleDiffReport()
	if err := writeBaseline(path, collectBaselineFindings(original)); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var doc baselineDocument
	if err := json.Unmarshal(data, &doc); err != nil {
		t.Fatalf("baseline JSON invalid: %v\n%s", err, data)
	}
	if doc.Version != baselineVersion || len(doc.Findings) != 15 {
		t.Fatalf("baseline document = version %d findings %d", doc.Version, len(doc.Findings))
	}
	for i := 1; i < len(doc.Findings); i++ {
		if compareStringSlices(doc.Findings[i-1].Key, doc.Findings[i].Key) > 0 && doc.Findings[i-1].Kind == doc.Findings[i].Kind {
			t.Fatalf("baseline findings not sorted: %+v", doc.Findings)
		}
	}

	// Writing the same snapshot twice is byte-for-byte deterministic.
	pathAgain := filepath.Join(root, "baseline-again.json")
	if err := writeBaseline(pathAgain, collectBaselineFindings(sampleDiffReport())); err != nil {
		t.Fatal(err)
	}
	again, err := os.ReadFile(pathAgain)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != string(again) {
		t.Fatalf("baseline output is not deterministic:\n%s\nvs\n%s", data, again)
	}

	loaded, err := loadBaseline(path, true)
	if err != nil {
		t.Fatal(err)
	}
	suppressed := sampleDiffReport()
	removed := filterReportBaselined(&suppressed, loaded)
	if removed != 15 {
		t.Fatalf("baselined removed = %d, want 15", removed)
	}
	allGates := []string{
		GateCycles, GateDeadCode, GateDeadCodeUnreachable, GateBreakingAPI,
		GateUndocumentedAPI, GateUntestedHotspots, GateLayering,
	}
	if failed := FailedGates(suppressed, allGates); len(failed) != 0 {
		t.Fatalf("baselined findings triggered gates: %v", failed)
	}
	if len(suppressed.API.Removed) != 0 || len(suppressed.Hotspots.New) != 0 || len(suppressed.Layering.New) != 0 {
		t.Fatalf("baselined findings still reported: %+v", suppressed)
	}

	withNew := sampleDiffReport()
	withNew.Dead.New = append(withNew.Dead.New, DeadItem{
		ID: "example.com/app/api.NewDead", Name: "NewDead", Kind: "func",
		Module: "api", File: "api/new.go", Line: 11,
	})
	withNew.API.Modified = append(withNew.API.Modified, APIChange{
		ID: "sym:example.com/app/api.Other", Name: "Other", Kind: "func",
		File: "api/api.go", Line: 12, Before: "func Other(int)", After: "func Other(string)",
	})
	removed = filterReportBaselined(&withNew, loaded)
	if removed != 15 {
		t.Fatalf("baselined removed with new findings = %d, want 15", removed)
	}
	if len(withNew.Dead.New) != 1 || withNew.Dead.New[0].ID != "example.com/app/api.NewDead" {
		t.Fatalf("new dead finding not reported: %+v", withNew.Dead.New)
	}
	if len(withNew.API.Modified) != 1 || withNew.API.Modified[0].ID != "sym:example.com/app/api.Other" {
		t.Fatalf("new modified API not reported: %+v", withNew.API.Modified)
	}
	if failed := FailedGates(withNew, allGates); !reflect.DeepEqual(failed, []string{GateDeadCode, GateDeadCodeUnreachable, GateBreakingAPI}) {
		t.Fatalf("new findings failed gates = %v", failed)
	}

	// Line moves do not invalidate layering baseline entries, but signature
	// changes do invalidate modified API entries.
	lineMoved := sampleDiffReport()
	lineMoved.Layering.New[0].Line = 99
	lineMoved.API.Modified[0].After = "func Stable(x string) string"
	removed = filterReportBaselined(&lineMoved, loaded)
	if len(lineMoved.Layering.New) != 0 {
		t.Fatalf("line move invalidated layering baseline: %+v", lineMoved.Layering.New)
	}
	if len(lineMoved.API.Modified) != 1 {
		t.Fatalf("signature change was suppressed by baseline: %+v", lineMoved.API.Modified)
	}
	if removed != 14 {
		t.Fatalf("removed with changed API = %d, want 14", removed)
	}
}

func TestFinalizeReportWritesAndAppliesBaseline(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "baseline.json")
	writeSettings := diffSettings{
		failOn:            []string{GateCycles, GateDeadCode},
		hotspotComplexity: DefaultHotspotComplexity,
		baselinePath:      path,
		baselineDisplay:   "baseline.json",
		baselineRequired:  true,
		writeBaseline:     true,
	}
	report := sampleDiffReport()
	if err := finalizeReport(&report, writeSettings, nil, nil); err != nil {
		t.Fatal(err)
	}
	if report.BaselinePath != "baseline.json" || len(report.Failed) != 0 {
		t.Fatalf("write baseline report metadata = path %q failed %v", report.BaselinePath, report.Failed)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("baseline file not written: %v", err)
	}

	applySettings := writeSettings
	applySettings.writeBaseline = false
	report = sampleDiffReport()
	if err := finalizeReport(&report, applySettings, nil, nil); err != nil {
		t.Fatal(err)
	}
	if report.BaselinedFindings != 15 || len(report.Failed) != 0 {
		t.Fatalf("apply baseline = baselined %d failed %v", report.BaselinedFindings, report.Failed)
	}

	report = sampleDiffReport()
	report.Dead.New = append(report.Dead.New, DeadItem{ID: "example.com/app/api.NewDead", Name: "NewDead", Kind: "func", Module: "api", File: "api/new.go", Line: 11})
	if err := finalizeReport(&report, applySettings, nil, nil); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(report.Failed, []string{GateDeadCode}) {
		t.Fatalf("new finding failed gates = %v, want [dead_code]", report.Failed)
	}
}

func TestBaselineErrorsAndDefaultLookup(t *testing.T) {
	root := t.TempDir()
	missingExplicit := filepath.Join(root, "missing.json")
	if _, err := loadBaseline(missingExplicit, true); err == nil {
		t.Fatal("missing explicit baseline accepted")
	} else {
		var usage *UsageError
		if !errors.As(err, &usage) || !strings.Contains(err.Error(), missingExplicit) {
			t.Fatalf("missing baseline error = %v", err)
		}
	}
	if doc, err := loadBaseline(missingExplicit, false); err != nil || doc != nil {
		t.Fatalf("missing optional baseline = %+v %v", doc, err)
	}

	badJSON := filepath.Join(root, "bad.json")
	if err := os.WriteFile(badJSON, []byte("{"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := loadBaseline(badJSON, true); err == nil || !strings.Contains(err.Error(), "invalid baseline") {
		t.Fatalf("malformed baseline error = %v", err)
	}

	badVersion := filepath.Join(root, "version.json")
	if err := os.WriteFile(badVersion, []byte(`{"version": 2, "findings": []}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := loadBaseline(badVersion, true); err == nil || !strings.Contains(err.Error(), "unsupported version 2") {
		t.Fatalf("version error = %v", err)
	}

	// A default .goray-baseline.json is detected only when present.
	settings, err := resolveDiffSettings(Options{}, layering.Config{}, "", false, root)
	if err != nil {
		t.Fatal(err)
	}
	if settings.baselinePath != "" {
		t.Fatalf("unexpected default baseline path %q", settings.baselinePath)
	}
	if err := os.WriteFile(filepath.Join(root, DefaultBaselineFile), []byte(`{"version": 1, "findings": []}`), 0o644); err != nil {
		t.Fatal(err)
	}
	settings, err = resolveDiffSettings(Options{}, layering.Config{}, "", false, root)
	if err != nil {
		t.Fatal(err)
	}
	if settings.baselinePath != filepath.Join(root, DefaultBaselineFile) || settings.baselineDisplay != DefaultBaselineFile {
		t.Fatalf("default baseline settings = %+v", settings)
	}
}

func TestCompareHotspotsHonorsComplexityThreshold(t *testing.T) {
	base := &index.Index{Symbols: map[string]*index.Symbol{}}
	head := &index.Index{
		Symbols: map[string]*index.Symbol{
			"low":  {ID: "low", Name: "low", Kind: "func", Cyclomatic: 8, LOC: 10},
			"mid":  {ID: "mid", Name: "mid", Kind: "func", Cyclomatic: 10, LOC: 10},
			"high": {ID: "high", Name: "high", Kind: "func", Cyclomatic: 14, LOC: 10},
		},
		TestCovered: map[string]bool{},
	}
	cases := []struct {
		threshold int
		wantIDs   []string
	}{
		{threshold: 5, wantIDs: []string{"high", "mid", "low"}},
		{threshold: 10, wantIDs: []string{"high", "mid"}},
		{threshold: 12, wantIDs: []string{"high"}},
		{threshold: 0, wantIDs: []string{"high", "mid"}},
	}
	for _, tc := range cases {
		got := compareHotspots(base, head, tc.threshold)
		var ids []string
		for _, item := range got.New {
			ids = append(ids, item.ID)
		}
		if !reflect.DeepEqual(ids, tc.wantIDs) {
			t.Errorf("threshold %d hotspots = %v, want %v", tc.threshold, ids, tc.wantIDs)
		}
		if count := untestedHotspotCount(head, tc.threshold); count != len(tc.wantIDs) {
			t.Errorf("threshold %d untested count = %d, want %d", tc.threshold, count, len(tc.wantIDs))
		}
	}
	report, err := CompareWithOptions(base, head, layering.Config{}, "", false, CompareOptions{HotspotComplexity: 12})
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Hotspots.New) != 1 || report.Hotspots.New[0].ID != "high" || report.Summary.UntestedHotspots != 1 {
		t.Fatalf("CompareWithOptions threshold report = hotspots %+v summary %+v", report.Hotspots.New, report.Summary)
	}
}

func TestResolveDiffSettingsRejectsConfigBaselineEscapes(t *testing.T) {
	cases := []struct {
		name      string
		configure func(t *testing.T, repo, outside, outsideFile string) string
	}{
		{
			name: "absolute path",
			configure: func(_ *testing.T, _, _, outsideFile string) string {
				return outsideFile
			},
		},
		{
			name: "parent traversal",
			configure: func(_ *testing.T, _, _, _ string) string {
				return "../outside/secret.json"
			},
		},
		{
			name: "symlink file escape",
			configure: func(t *testing.T, repo, _, outsideFile string) string {
				link := filepath.Join(repo, "link.json")
				if err := os.Symlink(outsideFile, link); err != nil {
					t.Skipf("symlinks unavailable: %v", err)
				}
				return "link.json"
			},
		},
		{
			name: "symlink directory escape",
			configure: func(t *testing.T, repo, outside, _ string) string {
				linkDir := filepath.Join(repo, "linkdir")
				if err := os.Symlink(outside, linkDir); err != nil {
					t.Skipf("symlinks unavailable: %v", err)
				}
				return "linkdir/secret.json"
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			base := t.TempDir()
			repo := filepath.Join(base, "repo")
			if err := os.MkdirAll(filepath.Join(repo, ".git"), 0o755); err != nil {
				t.Fatal(err)
			}
			outside := filepath.Join(base, "outside")
			if err := os.MkdirAll(outside, 0o755); err != nil {
				t.Fatal(err)
			}
			outsideFile := filepath.Join(outside, "secret.json")
			if err := os.WriteFile(outsideFile, []byte(`{"version":1,"findings":[]}`), 0o600); err != nil {
				t.Fatal(err)
			}
			baseline := tc.configure(t, repo, outside, outsideFile)
			cfg := layering.Config{Baseline: baseline}
			configPath := filepath.Join(repo, ".goray.yml")
			_, err := resolveDiffSettings(Options{}, cfg, configPath, true, repo)
			if err == nil {
				t.Fatalf("baseline %q unexpectedly accepted", baseline)
			}
			var usage *UsageError
			if !errors.As(err, &usage) {
				t.Fatalf("error type = %T, want *UsageError", err)
			}
			if !strings.Contains(err.Error(), "baseline") {
				t.Fatalf("error %q does not mention baseline", err)
			}
		})
	}
}

func TestResolveDiffSettingsBaselineContainmentAndCLIOverride(t *testing.T) {
	base := t.TempDir()
	repo := filepath.Join(base, "repo")
	if err := os.MkdirAll(filepath.Join(repo, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	sub := filepath.Join(repo, "sub")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	configPath := filepath.Join(repo, ".goray.yml")
	cfg := layering.Config{Baseline: "baselines/known.json"}
	settings, err := resolveDiffSettings(Options{}, cfg, configPath, true, sub)
	if err != nil {
		t.Fatal(err)
	}
	wantPath := filepath.Join(repo, "baselines", "known.json")
	if settings.baselinePath != wantPath || settings.baselineDisplay != "baselines/known.json" {
		t.Fatalf("config baseline = path %q display %q, want %q / baselines/known.json",
			settings.baselinePath, settings.baselineDisplay, wantPath)
	}

	outsideFile := filepath.Join(base, "outside", "cli-baseline.json")
	if err := os.MkdirAll(filepath.Dir(outsideFile), 0o755); err != nil {
		t.Fatal(err)
	}
	settings, err = resolveDiffSettings(Options{
		BaselinePath:    outsideFile,
		BaselinePathSet: true,
	}, cfg, configPath, true, sub)
	if err != nil {
		t.Fatalf("explicit --baseline override rejected: %v", err)
	}
	if settings.baselinePath != filepath.Clean(outsideFile) || settings.baselineDisplay != filepath.ToSlash(outsideFile) {
		t.Fatalf("explicit baseline = path %q display %q", settings.baselinePath, settings.baselineDisplay)
	}
}

func TestFilterReportIgnoredCycleRequiresWholeModuleMatch(t *testing.T) {
	idx := &index.Index{Packages: map[string]*index.PkgInfo{
		"example.com/app/legacy/gen":  {PkgPath: "example.com/app/legacy/gen", RelPath: "legacy/gen", ModuleArea: "legacy"},
		"example.com/app/legacy/real": {PkgPath: "example.com/app/legacy/real", RelPath: "legacy/real", ModuleArea: "legacy"},
		"example.com/app/mod/gena":    {PkgPath: "example.com/app/mod/gena", RelPath: "generated/a", ModuleArea: "mod"},
		"example.com/app/mod/genb":    {PkgPath: "example.com/app/mod/genb", RelPath: "generated/b", ModuleArea: "mod"},
		"example.com/app/other":       {PkgPath: "example.com/app/other", RelPath: "other", ModuleArea: "other"},
	}}
	matcher, err := layering.NewGlobMatcher([]string{"legacy/gen/**", "generated/**"})
	if err != nil {
		t.Fatal(err)
	}
	report := Report{Cycles: Cycles{
		New:         []string{"legacy -> other -> legacy", "mod -> other -> mod"},
		NewSCCEdges: []string{"legacy -> other", "mod -> other"},
	}}
	removed := filterReportIgnored(&report, matcher, nil, idx)
	if removed != 2 {
		t.Fatalf("removed = %d, want 2", removed)
	}
	if !reflect.DeepEqual(report.Cycles.New, []string{"legacy -> other -> legacy"}) {
		t.Fatalf("cycles.new = %v, want real cycle in legacy module to remain", report.Cycles.New)
	}
	if !reflect.DeepEqual(report.Cycles.NewSCCEdges, []string{"legacy -> other"}) {
		t.Fatalf("cycles.new_scc_edges = %v", report.Cycles.NewSCCEdges)
	}
}

func TestFinalizeReportCapsHotspotDeltasAfterFiltering(t *testing.T) {
	makeIndexes := func() (*index.Index, *index.Index) {
		base := &index.Index{Symbols: map[string]*index.Symbol{}}
		head := &index.Index{Symbols: map[string]*index.Symbol{}, TestCovered: map[string]bool{}}
		add := func(id, file string, baseLOC, headLOC int) {
			base.Symbols[id] = &index.Symbol{ID: id, Name: id, Kind: "func", File: file, Cyclomatic: 10, LOC: baseLOC}
			head.Symbols[id] = &index.Symbol{ID: id, Name: id, Kind: "func", File: file, Cyclomatic: 10, LOC: headLOC}
		}
		for i := range 11 {
			add(fmt.Sprintf("example.com/app/generated.Fn%02d", i), fmt.Sprintf("generated/fn%02d.go", i), 10, 110+i)
		}
		add("example.com/app/api.Real", "api/real.go", 10, 11)
		return base, head
	}

	t.Run("ignore", func(t *testing.T) {
		base, head := makeIndexes()
		report, err := CompareWithOptions(base, head, layering.Config{}, "", false, CompareOptions{HotspotComplexity: DefaultHotspotComplexity})
		if err != nil {
			t.Fatal(err)
		}
		if len(report.Hotspots.TopDelta) != 12 {
			t.Fatalf("comparison deltas = %d, want 12 uncapped", len(report.Hotspots.TopDelta))
		}
		matcher, err := layering.NewGlobMatcher([]string{"generated/**"})
		if err != nil {
			t.Fatal(err)
		}
		settings := diffSettings{
			ignore:            matcher,
			hotspotComplexity: DefaultHotspotComplexity,
			failOn:            []string{GateUntestedHotspots},
		}
		if err := finalizeReport(&report, settings, nil, nil); err != nil {
			t.Fatal(err)
		}
		if len(report.Hotspots.TopDelta) != 1 || report.Hotspots.TopDelta[0].ID != "example.com/app/api.Real" {
			t.Fatalf("top deltas after ignore = %+v, want real regression", report.Hotspots.TopDelta)
		}
		if !reflect.DeepEqual(report.Failed, []string{GateUntestedHotspots}) {
			t.Fatalf("failed gates = %v, want [untested_hotspots]", report.Failed)
		}
	})

	t.Run("baseline", func(t *testing.T) {
		base, head := makeIndexes()
		report, err := CompareWithOptions(base, head, layering.Config{}, "", false, CompareOptions{HotspotComplexity: DefaultHotspotComplexity})
		if err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(t.TempDir(), "baseline.json")
		var findings []baselineFinding
		for i := range 11 {
			id := fmt.Sprintf("example.com/app/generated.Fn%02d", i)
			findings = append(findings, baselineFinding{Kind: findingHotspotDelta, Key: []string{id, "false"}})
		}
		if err := writeBaseline(path, findings); err != nil {
			t.Fatal(err)
		}
		settings := diffSettings{
			baselinePath:      path,
			baselineDisplay:   "baseline.json",
			baselineRequired:  true,
			hotspotComplexity: DefaultHotspotComplexity,
			failOn:            []string{GateUntestedHotspots},
		}
		if err := finalizeReport(&report, settings, nil, nil); err != nil {
			t.Fatal(err)
		}
		if len(report.Hotspots.TopDelta) != 1 || report.Hotspots.TopDelta[0].ID != "example.com/app/api.Real" {
			t.Fatalf("top deltas after baseline = %+v, want real regression", report.Hotspots.TopDelta)
		}
		if report.BaselinedFindings != 11 {
			t.Fatalf("baselined findings = %d, want 11", report.BaselinedFindings)
		}
		if !reflect.DeepEqual(report.Failed, []string{GateUntestedHotspots}) {
			t.Fatalf("failed gates = %v, want [untested_hotspots]", report.Failed)
		}
	})

	t.Run("cap without filters", func(t *testing.T) {
		base, head := makeIndexes()
		report, err := CompareWithOptions(base, head, layering.Config{}, "", false, CompareOptions{HotspotComplexity: DefaultHotspotComplexity})
		if err != nil {
			t.Fatal(err)
		}
		settings := diffSettings{hotspotComplexity: DefaultHotspotComplexity}
		if err := finalizeReport(&report, settings, nil, nil); err != nil {
			t.Fatal(err)
		}
		if len(report.Hotspots.TopDelta) != maxDiffHotspotDeltas {
			t.Fatalf("top deltas = %d, want %d", len(report.Hotspots.TopDelta), maxDiffHotspotDeltas)
		}
	})
}

func TestFilterReportBaselinedKeepsReintroducedLayeringViolation(t *testing.T) {
	violation := layering.Violation{
		Rule: "no-b", From: "example.com/app/a", To: "example.com/app/b",
		File: "a/a.go", Line: 3, Message: "forbidden",
	}
	doc := &baselineDocument{
		Version: baselineVersion,
		Findings: []baselineFinding{{
			Kind: findingLayeringResolved,
			Key:  layeringViolationKey(violation),
		}},
	}
	report := Report{Layering: layering.Report{
		Configured: true,
		Violations: []layering.Violation{violation},
		New:        []layering.Violation{violation},
		Total:      1,
	}}
	removed := filterReportBaselined(&report, doc)
	if removed != 0 {
		t.Fatalf("removed = %d, want 0", removed)
	}
	if len(report.Layering.Violations) != 1 || report.Layering.Violations[0] != violation {
		t.Fatalf("reintroduced violation dropped from current violations: %+v", report.Layering.Violations)
	}
	if len(report.Layering.New) != 1 {
		t.Fatalf("reintroduced violation dropped from new: %+v", report.Layering.New)
	}
	if !GateTriggered(report, GateLayering) {
		t.Fatal("reintroduced violation did not trigger layering gate")
	}
}

func TestFilterLayeringPreservesTruncatedAndNormalizesEmptyViolations(t *testing.T) {
	v1 := layering.Violation{Rule: "r", From: "a", To: "b", File: "legacy/viol.go", Line: 1, Message: "m"}
	v2 := layering.Violation{Rule: "r", From: "b", To: "a", File: "api/viol.go", Line: 2, Message: "m"}

	t.Run("baseline preserves truncated", func(t *testing.T) {
		doc := &baselineDocument{
			Version: baselineVersion,
			Findings: []baselineFinding{{
				Kind: findingLayeringNew,
				Key:  layeringViolationKey(v1),
			}},
		}
		report := Report{Layering: layering.Report{
			Configured: true,
			Violations: []layering.Violation{v1, v2},
			New:        []layering.Violation{v1},
			Total:      2,
			Truncated:  true,
		}}
		filterReportBaselined(&report, doc)
		if !report.Layering.Truncated {
			t.Fatal("baseline filtering cleared Truncated")
		}
		if len(report.Layering.Violations) != 1 || report.Layering.Violations[0] != v2 {
			t.Fatalf("violations = %+v, want only %+v", report.Layering.Violations, v2)
		}
	})

	t.Run("ignore preserves truncated", func(t *testing.T) {
		matcher, err := layering.NewGlobMatcher([]string{"legacy/**"})
		if err != nil {
			t.Fatal(err)
		}
		report := Report{Layering: layering.Report{
			Configured: true,
			Violations: []layering.Violation{v1, v2},
			New:        []layering.Violation{v1},
			Total:      2,
			Truncated:  true,
		}}
		filterReportIgnored(&report, matcher, nil, nil)
		if !report.Layering.Truncated {
			t.Fatal("ignore filtering cleared Truncated")
		}
	})

	t.Run("all violations removed produce empty JSON array", func(t *testing.T) {
		doc := &baselineDocument{
			Version: baselineVersion,
			Findings: []baselineFinding{{
				Kind: findingLayeringNew,
				Key:  layeringViolationKey(v1),
			}},
		}
		report := Report{Layering: layering.Report{
			Configured: true,
			Violations: []layering.Violation{v1},
			New:        []layering.Violation{v1},
			Total:      1,
		}}
		filterReportBaselined(&report, doc)
		if report.Layering.Violations == nil || len(report.Layering.Violations) != 0 {
			t.Fatalf("violations = %#v, want non-nil empty slice", report.Layering.Violations)
		}
		data, err := json.Marshal(report.Layering)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(data), `"violations":[]`) || strings.Contains(string(data), `"violations":null`) {
			t.Fatalf("layering JSON = %s, want empty array", data)
		}
	})

	t.Run("direct nil violations normalized", func(t *testing.T) {
		var lr layering.Report
		filterLayeringViolations(&lr, func(layering.Violation) bool { return false })
		if lr.Violations == nil || len(lr.Violations) != 0 {
			t.Fatalf("violations = %#v, want non-nil empty slice", lr.Violations)
		}
		data, err := json.Marshal(lr)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(data), `"violations":[]`) {
			t.Fatalf("layering JSON = %s, want empty array", data)
		}
	})
}

func intPtr(value int) *int { return &value }
