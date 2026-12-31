package layering

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func writeConfigFile(t *testing.T, dir, name, body string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestConfigParsesRulesAndDiffSettingsTogether(t *testing.T) {
	root := t.TempDir()
	path := writeConfigFile(t, root, ".goray.yml", `rules:
  layers:
    a: ["a/**"]
    b: ["b/**"]
  deny:
    - name: no-b
      from: a
      to: b
diff:
  fail_on: [cycles, dead_code]
  hotspot_complexity: 7
ignore:
  - "./internal/generated/**"
  - " example.com/app/legacy/** "
baseline: " ./baselines/known.json "
`)
	cfg, loadedPath, found, err := Load(root, "")
	if err != nil || !found {
		t.Fatalf("Load = %+v %q %v %v", cfg, loadedPath, found, err)
	}
	if loadedPath != canonicalLayeringPath(t, path) {
		t.Fatalf("path = %q, want %q", loadedPath, canonicalLayeringPath(t, path))
	}
	if len(cfg.Rules.Layers) != 2 || len(cfg.Rules.Deny) != 1 || cfg.Rules.Deny[0].Name != "no-b" {
		t.Fatalf("rules changed: %+v", cfg.Rules)
	}
	if !reflect.DeepEqual([]string(cfg.Diff.FailOn), []string{"cycles", "dead_code"}) {
		t.Fatalf("diff.fail_on = %v", cfg.Diff.FailOn)
	}
	if cfg.Diff.HotspotComplexity == nil || *cfg.Diff.HotspotComplexity != 7 {
		t.Fatalf("diff.hotspot_complexity = %v", cfg.Diff.HotspotComplexity)
	}
	if !reflect.DeepEqual([]string(cfg.Ignore), []string{"internal/generated/**", "example.com/app/legacy/**"}) {
		t.Fatalf("ignore = %v", cfg.Ignore)
	}
	if cfg.Baseline != "baselines/known.json" {
		t.Fatalf("baseline = %q", cfg.Baseline)
	}
}

func TestConfigAcceptsScalarListsAndJSONFallback(t *testing.T) {
	root := t.TempDir()
	writeConfigFile(t, root, ".goray.json", `{
  "diff": {
    "fail_on": "cycles, breaking_api",
    "hotspot_complexity": 12
  },
  "ignore": "internal/generated/**",
  "baseline": "known.json"
}`)
	cfg, path, found, err := Load(root, "")
	if err != nil || !found {
		t.Fatalf("Load json = %+v %q %v %v", cfg, path, found, err)
	}
	if !strings.HasSuffix(path, DefaultJSONConfigFile) {
		t.Fatalf("path = %q, want .goray.json", path)
	}
	if !reflect.DeepEqual([]string(cfg.Diff.FailOn), []string{"cycles, breaking_api"}) {
		t.Fatalf("scalar fail_on = %v", cfg.Diff.FailOn)
	}
	if cfg.Diff.HotspotComplexity == nil || *cfg.Diff.HotspotComplexity != 12 {
		t.Fatalf("hotspot_complexity = %v", cfg.Diff.HotspotComplexity)
	}
	if !reflect.DeepEqual([]string(cfg.Ignore), []string{"internal/generated/**"}) {
		t.Fatalf("scalar ignore = %v", cfg.Ignore)
	}
	if cfg.Baseline != "known.json" {
		t.Fatalf("baseline = %q", cfg.Baseline)
	}

	// .goray.yml wins when both names exist in the same directory.
	writeConfigFile(t, root, ".goray.yml", "diff:\n  fail_on: [cycles]\n")
	_, path, found, err = Load(root, "")
	if err != nil || !found || !strings.HasSuffix(path, DefaultConfigFile) {
		t.Fatalf("precedence Load = %q %v %v", path, found, err)
	}
}

func TestConfigDiffOnlyAndRulesOnlyPreserveDefaults(t *testing.T) {
	root := t.TempDir()
	writeConfigFile(t, root, "diff-only.yml", "diff:\n  fail_on: [cycles]\n  hotspot_complexity: 5\n")
	cfg, err := LoadFile(filepath.Join(root, "diff-only.yml"))
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Rules.Layers) != 0 || cfg.Rules.Deny == nil || cfg.Rules.Allow == nil {
		t.Fatalf("diff-only rules defaults = %+v", cfg.Rules)
	}
	if len(cfg.Diff.FailOn) != 1 || cfg.Diff.HotspotComplexity == nil || *cfg.Diff.HotspotComplexity != 5 {
		t.Fatalf("diff-only config = %+v", cfg.Diff)
	}

	writeConfigFile(t, root, "rules-only.yml", "rules:\n  layers:\n    a: [\"a/**\"]\n")
	cfg, err = LoadFile(filepath.Join(root, "rules-only.yml"))
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Diff.FailOn) != 0 || cfg.Diff.HotspotComplexity != nil || len(cfg.Ignore) != 0 || cfg.Baseline != "" {
		t.Fatalf("rules-only diff defaults = %+v ignore=%v baseline=%q", cfg.Diff, cfg.Ignore, cfg.Baseline)
	}
}

func TestConfigValidationErrorsPointAtBadKey(t *testing.T) {
	cases := []struct {
		name string
		body string
		want []string
	}{
		{
			name: "unknown top-level key",
			body: "nope: true\n",
			want: []string{"nope"},
		},
		{
			name: "unknown diff key",
			body: "diff:\n  nope: true\n",
			want: []string{"nope"},
		},
		{
			name: "invalid fail_on gate",
			body: "diff:\n  fail_on: [cycles, nope]\n",
			want: []string{"diff.fail_on", "unknown fail_on gate", "nope"},
		},
		{
			name: "zero hotspot complexity",
			body: "diff:\n  hotspot_complexity: 0\n",
			want: []string{"diff.hotspot_complexity", ">= 1"},
		},
		{
			name: "negative hotspot complexity",
			body: "diff:\n  hotspot_complexity: -3\n",
			want: []string{"diff.hotspot_complexity", ">= 1"},
		},
		{
			name: "invalid ignore glob",
			body: "ignore: [\"[\"]\n",
			want: []string{"ignore[0]", "invalid glob"},
		},
		{
			name: "empty ignore glob",
			body: "ignore: [\"\"]\n",
			want: []string{"ignore[0]", "must not be empty"},
		},
		{
			name: "non-list fail_on",
			body: "diff:\n  fail_on:\n    nested: true\n",
			want: []string{"fail_on", "expected a string or a list of strings"},
		},
		{
			name: "absolute baseline",
			body: "baseline: /etc/baseline.json\n",
			want: []string{"baseline", "relative"},
		},
		{
			name: "drive-qualified baseline",
			body: `baseline: C:\baseline.json` + "\n",
			want: []string{"baseline", "relative"},
		},
		{
			name: "unc baseline",
			body: `baseline: \\server\share\baseline.json` + "\n",
			want: []string{"baseline", "relative"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path := writeConfigFile(t, t.TempDir(), "bad.yml", tc.body)
			_, err := LoadFile(path)
			if err == nil {
				t.Fatalf("LoadFile accepted invalid config")
			}
			for _, want := range tc.want {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("error %q missing %q", err.Error(), want)
				}
			}
		})
	}
}

func TestGlobMatcherPathAndPackageGlobs(t *testing.T) {
	matcher, err := NewGlobMatcher([]string{"internal/generated/**", "example.com/app/legacy/**", "cmd/*/tmp.go"})
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		values []string
		want   bool
	}{
		{values: []string{"internal/generated/gen.go"}, want: true},
		{values: []string{"internal/generated"}, want: true},
		{values: []string{"internal/generated/sub/gen.go"}, want: true},
		{values: []string{"example.com/app/legacy"}, want: true},
		{values: []string{"example.com/app/legacy/pkg"}, want: true},
		{values: []string{"cmd/app/tmp.go"}, want: true},
		{values: []string{"internal/other/gen.go"}, want: false},
		{values: []string{""}, want: false},
	}
	for _, tc := range cases {
		if got := matcher.Match(tc.values...); got != tc.want {
			t.Errorf("Match(%v) = %v, want %v", tc.values, got, tc.want)
		}
	}
	if _, err := NewGlobMatcher([]string{"["}); err == nil || !strings.Contains(err.Error(), "ignore[0]") {
		t.Fatalf("invalid glob error = %v", err)
	}
	if _, err := NewGlobMatcher([]string{""}); err == nil || !strings.Contains(err.Error(), "must not be empty") {
		t.Fatalf("empty glob error = %v", err)
	}
}
