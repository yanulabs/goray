package diff

import (
	"errors"
	"testing"

	"github.com/yanulabs/goray/internal/index"
	"github.com/yanulabs/goray/internal/layering"
)

func layeringTestIndex(sites ...index.ImportSite) *index.Index {
	return &index.Index{
		Packages: map[string]*index.PkgInfo{
			"example.com/layers/render": {PkgPath: "example.com/layers/render", RelPath: "render"},
			"example.com/layers/cache":  {PkgPath: "example.com/layers/cache", RelPath: "cache"},
		},
		ImportSites: sites,
	}
}

func layeringTestConfig() layering.Config {
	return layering.Config{Rules: layering.Rules{
		Layers: map[string][]string{
			"render": {"render", "render/**"},
			"cache":  {"cache", "cache/**"},
		},
		Deny: []layering.Rule{{Name: "render-no-cache", From: "render", To: "cache"}},
	}}
}

func TestCompareWithLayeringGatesOnlyNewViolations(t *testing.T) {
	baseSite := index.ImportSite{
		FromPkg: "example.com/layers/render", ToPkg: "example.com/layers/cache",
		File: "render/old.go", Line: 4,
	}
	newSite := index.ImportSite{
		FromPkg: "example.com/layers/render", ToPkg: "example.com/layers/cache",
		File: "render/new.go", Line: 6,
	}
	base := layeringTestIndex(baseSite)
	head := layeringTestIndex(baseSite, newSite)

	report, err := CompareWithLayeringMode(base, head, layeringTestConfig(), ".goray.yml", true, "")
	if err != nil {
		t.Fatal(err)
	}
	if !report.Layering.Configured || report.Layering.Total != 2 {
		t.Fatalf("layering report = %+v", report.Layering)
	}
	if len(report.Layering.New) != 1 || report.Layering.New[0].File != "render/new.go" || report.Layering.New[0].Line != 6 {
		t.Fatalf("new violations = %+v", report.Layering.New)
	}
	if len(report.Layering.Resolved) != 0 {
		t.Fatalf("resolved violations = %+v", report.Layering.Resolved)
	}
	if failed := FailedGates(report, []string{GateLayering}); len(failed) != 1 || failed[0] != GateLayering {
		t.Fatalf("failed gates = %v", failed)
	}
}

func TestCompareWithLayeringWithoutNewViolationsPassesGate(t *testing.T) {
	site := index.ImportSite{
		FromPkg: "example.com/layers/render", ToPkg: "example.com/layers/cache",
		File: "render/old.go", Line: 4,
	}
	report, err := CompareWithLayeringMode(
		layeringTestIndex(site), layeringTestIndex(site),
		layeringTestConfig(), ".goray.yml", true, "",
	)
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Layering.Violations) != 1 || len(report.Layering.New) != 0 {
		t.Fatalf("layering report = %+v", report.Layering)
	}
	if failed := FailedGates(report, []string{GateLayering}); len(failed) != 0 {
		t.Fatalf("preexisting violation triggered the gate: %v", failed)
	}
}

func TestCompareWithLayeringAllowedEdgeAndInvalidConfig(t *testing.T) {
	allowed := layeringTestIndex(index.ImportSite{
		FromPkg: "example.com/layers/cache", ToPkg: "example.com/layers/render",
		File: "cache/cache.go", Line: 3,
	})
	report, err := CompareWithLayeringMode(allowed, allowed, layeringTestConfig(), "", true, "")
	if err != nil {
		t.Fatal(err)
	}
	if report.Layering.Total != 0 {
		t.Fatalf("allowed edge produced violations: %+v", report.Layering)
	}

	cfg := layeringTestConfig()
	cfg.Rules.Deny[0].To = "missing"
	_, err = CompareWithLayeringMode(allowed, allowed, cfg, ".goray.yml", true, "")
	var configErr *layering.ConfigError
	if !errors.As(err, &configErr) {
		t.Fatalf("invalid config error = %v", err)
	}

	incomplete := &index.Index{
		Packages: map[string]*index.PkgInfo{
			"example.com/layers/render": {PkgPath: "example.com/layers/render", RelPath: "render"},
		},
	}
	if _, err := CompareWithLayeringMode(incomplete, incomplete, layeringTestConfig(), ".goray.yml", true, ""); !errors.As(err, &configErr) {
		t.Fatalf("layer with no matching package error = %v", err)
	}
}
