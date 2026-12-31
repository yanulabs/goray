package index

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func writeExternalFiles(t *testing.T, root string, files map[string]string) {
	t.Helper()
	for name, body := range files {
		path := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func externalFixtureFiles() map[string]string {
	return map[string]string{
		"go.mod": `module example.com/app

go 1.23

require (
	example.com/ext v1.1.0
	example.com/indirect v1.0.0 // indirect
	example.com/indirectunused v1.0.0 // indirect
	example.com/tagged v1.0.0
	example.com/transitive v1.0.0 // indirect
	example.com/unused v1.0.0
)

replace example.com/ext => ./third_party/ext
replace example.com/indirect => ./third_party/indirect
replace example.com/indirectunused => ./third_party/indirectunused
replace example.com/tagged => ./third_party/tagged
replace example.com/transitive => ./third_party/transitive
replace example.com/unused => ./third_party/unused
`,
		"app.go": `package app

import (
	"fmt"

	"example.com/ext/yaml"
	"example.com/indirect/indirect"
)

func Parse(data []byte) (map[string]any, error) {
	var out map[string]any
	if err := yaml.Unmarshal(data, &out); err != nil {
		return nil, fmt.Errorf("parse: %w", err)
	}
	indirect.Touch(out)
	return out, nil
}

func Decode(data []byte) error {
	var decoder yaml.Decoder
	return decoder.Decode(data, nil)
}
`,
		"tagged.go": `//go:build extratag

package app

import "example.com/tagged"

func Tagged() int { return tagged.Value() }
`,
		"app_test.go": `package app

import (
	"testing"

	"example.com/ext/yaml"
)

func TestParse(t *testing.T) {
	if err := yaml.Unmarshal([]byte("{}"), &map[string]any{}); err != nil {
		t.Fatal(err)
	}
}
`,
		"third_party/ext/go.mod": "module example.com/ext\n\ngo 1.23\nrequire example.com/transitive v1.0.0\nreplace example.com/transitive => ../transitive\n",
		"third_party/ext/yaml/yaml.go": `package yaml

import (
	"errors"

	"example.com/transitive/deep"
)

func Unmarshal(data []byte, out any) error {
	deep.Touch(out)
	return errors.New("not implemented")
}

type Decoder struct{}

func (*Decoder) Decode(data []byte, out any) error { return nil }
`,
		"third_party/indirect/go.mod": "module example.com/indirect\n\ngo 1.23\n",
		"third_party/indirect/indirect/indirect.go": `package indirect

func Touch(any) {}
`,
		"third_party/indirectunused/go.mod": "module example.com/indirectunused\n\ngo 1.23\n",
		"third_party/indirectunused/unused.go": `package indirectunused

func Never() {}
`,
		"third_party/tagged/go.mod": "module example.com/tagged\n\ngo 1.23\n",
		"third_party/tagged/tagged.go": `package tagged

func Value() int { return 2 }
`,
		"third_party/transitive/go.mod": "module example.com/transitive\n\ngo 1.23\n",
		"third_party/transitive/deep/deep.go": `package deep

func Touch(any) {}
`,
		"third_party/unused/go.mod": "module example.com/unused\n\ngo 1.23\n",
		"third_party/unused/unused.go": `package unused

func Never() {}
`,
	}
}

func buildExternalFixture(t *testing.T) *Index {
	t.Helper()
	root := t.TempDir()
	writeExternalFiles(t, root, externalFixtureFiles())
	idx, err := BuildWithOptionsContext(context.Background(), root, BuildOptions{})
	if err != nil {
		t.Fatal(err)
	}
	return idx
}

func findRequirement(reqs []ExternalRequirement, module string) *ExternalRequirement {
	for i := range reqs {
		if reqs[i].Module == module {
			return &reqs[i]
		}
	}
	return nil
}

func TestExternalRequirementsImportsAndSymbols(t *testing.T) {
	idx := buildExternalFixture(t)
	if idx.ExternalDependencies == nil {
		t.Fatal("external dependency index is nil")
	}

	report := idx.ExternalDependencyReport(ExternalDependencyOptions{
		IncludeIndirect: true, IncludeUnused: true, IncludeTests: true,
	})
	ext := findRequirement(report.Requirements, "example.com/ext")
	if ext == nil {
		t.Fatalf("requirements = %+v", report.Requirements)
	}
	if !ext.Direct || ext.Indirect || !ext.Used || ext.Unused || ext.ImportSites != 2 || ext.ImportedPackages != 1 || ext.FanIn != 1 || ext.Files != 2 {
		t.Fatalf("ext requirement = %+v", ext)
	}
	if len(ext.Importers) != 1 || ext.Importers[0] != "example.com/app" {
		t.Fatalf("ext importers = %+v", ext.Importers)
	}
	if !slices.Contains(ext.DeclaredIn, "go.mod") {
		t.Fatalf("declared_in = %+v", ext.DeclaredIn)
	}
	if ext.ReplacedBy != "./third_party/ext" {
		t.Fatalf("replaced_by = %q", ext.ReplacedBy)
	}

	indirect := findRequirement(report.Requirements, "example.com/indirect")
	if indirect == nil || !indirect.Indirect || !indirect.Used || !indirect.IndirectDirect {
		t.Fatalf("indirect requirement = %+v", indirect)
	}
	if len(report.IndirectDirect) != 1 || report.IndirectDirect[0].Module != "example.com/indirect" {
		t.Fatalf("indirect_direct = %+v", report.IndirectDirect)
	}

	unused := findRequirement(report.Requirements, "example.com/unused")
	if unused == nil || unused.Used || !unused.Unused || len(report.Unused) == 0 {
		t.Fatalf("unused requirement = %+v unused list = %+v", unused, report.Unused)
	}
	indirectUnused := findRequirement(report.Requirements, "example.com/indirectunused")
	if indirectUnused == nil || indirectUnused.Used || !indirectUnused.Unused {
		t.Fatalf("indirect unused requirement should be unused: %+v", indirectUnused)
	}
	if !slices.ContainsFunc(report.Unused, func(req ExternalRequirement) bool { return req.Module == "example.com/indirectunused" }) {
		t.Fatalf("indirect unused requirement missing from unused list: %+v", report.Unused)
	}
	transitive := findRequirement(report.Requirements, "example.com/transitive")
	if transitive == nil || transitive.Used || !transitive.UsedTransitively || transitive.Unused {
		t.Fatalf("transitively used requirement = %+v", transitive)
	}
	if slices.ContainsFunc(report.Unused, func(req ExternalRequirement) bool { return req.Module == "example.com/transitive" }) {
		t.Fatalf("transitively used requirement flagged unused: %+v", report.Unused)
	}

	// A test file import is the only direct import of ext/yaml besides app.go;
	// both are expected.
	var extImports int
	for _, site := range report.Imports {
		if site.Module == "example.com/ext" && site.Package == "example.com/ext/yaml" {
			extImports++
			if site.File == "app.go" && (site.Line != 6 || site.FromPkg != "example.com/app" || site.Test) {
				t.Fatalf("ext/yaml production import site = %+v", site)
			}
		}
	}
	if extImports != 2 {
		t.Fatalf("ext/yaml import sites = %d, report = %+v", extImports, report.Imports)
	}

	wantSymbols := []string{
		"example.com/ext/yaml.Unmarshal",
		"example.com/ext/yaml.Decoder",
		"example.com/ext/yaml.(*Decoder).Decode",
	}
	for _, want := range wantSymbols {
		found := slices.ContainsFunc(report.Symbols, func(use ExternalSymbolUsage) bool { return use.Symbol == want })
		if !found {
			t.Errorf("symbol %q missing from %+v", want, report.Symbols)
		}
	}
	usage, ok := findExternalUsage(report.Symbols, "example.com/ext/yaml.Unmarshal", false)
	if !ok {
		t.Fatalf("no production Unmarshal usage: %+v", report.Symbols)
	}
	if usage.FromFuncID != "example.com/app.Parse" || usage.FromFunc != "Parse" || usage.File != "app.go" || usage.Line != 12 {
		t.Fatalf("Unmarshal usage = %+v", usage)
	}
	if usage.Test {
		t.Fatalf("production usage is marked test: %+v", usage)
	}
	if !slices.ContainsFunc(report.Symbols, func(use ExternalSymbolUsage) bool { return use.Test && use.Symbol == "example.com/ext/yaml.Unmarshal" }) {
		t.Fatalf("test usage missing: %+v", report.Symbols)
	}

	summary := report.Summary
	if summary.Requirements == 0 || summary.Direct < 2 || summary.Indirect < 2 || summary.Unused < 2 || summary.SymbolUsages == 0 {
		t.Fatalf("summary = %+v", summary)
	}
	if report.ImportTotal != report.ImportsReturned || report.SymbolTotal != report.SymbolsReturned {
		t.Fatalf("unexpected truncation: %+v", report)
	}
}

func findExternalUsage(usages []ExternalSymbolUsage, symbol string, test bool) (ExternalSymbolUsage, bool) {
	for _, use := range usages {
		if use.Symbol == symbol && use.Test == test {
			return use, true
		}
	}
	return ExternalSymbolUsage{}, false
}

func TestExternalStdlibToggle(t *testing.T) {
	idx := buildExternalFixture(t)

	excluded := idx.ExternalDependencyReport(ExternalDependencyOptions{
		IncludeIndirect: true, IncludeUnused: true, IncludeTests: true,
	})
	if slices.ContainsFunc(excluded.Imports, func(site ExternalImport) bool { return site.Stdlib }) {
		t.Fatalf("stdlib import leaked into default report: %+v", excluded.Imports)
	}
	if slices.ContainsFunc(excluded.Symbols, func(use ExternalSymbolUsage) bool { return use.Stdlib }) {
		t.Fatalf("stdlib symbol leaked into default report: %+v", excluded.Symbols)
	}
	if findRequirement(excluded.Requirements, stdlibModule) != nil {
		t.Fatalf("stdlib requirement leaked into default report")
	}

	included := idx.ExternalDependencyReport(ExternalDependencyOptions{
		IncludeStdlib: true, IncludeIndirect: true, IncludeUnused: true, IncludeTests: true,
	})
	if !slices.ContainsFunc(included.Imports, func(site ExternalImport) bool {
		return site.Stdlib && site.Package == "fmt"
	}) {
		t.Fatalf("stdlib import missing with include_stdlib: %+v", included.Imports)
	}
	if !slices.ContainsFunc(included.Symbols, func(use ExternalSymbolUsage) bool {
		return use.Stdlib && use.Symbol == "fmt.Errorf"
	}) {
		t.Fatalf("stdlib symbol missing with include_stdlib: %+v", included.Symbols)
	}
	if findRequirement(included.Requirements, stdlibModule) == nil {
		t.Fatalf("stdlib requirement missing with include_stdlib: %+v", included.Requirements)
	}
}

func TestExternalFiltersAndPagination(t *testing.T) {
	idx := buildExternalFixture(t)

	unusedOnly := idx.ExternalDependencyReport(ExternalDependencyOptions{
		IncludeIndirect: true, IncludeUnused: true, IncludeTests: true,
		Module: "example.com/unused",
	})
	if len(unusedOnly.Requirements) != 1 || unusedOnly.Requirements[0].Module != "example.com/unused" {
		t.Fatalf("module filter = %+v", unusedOnly.Requirements)
	}
	if len(unusedOnly.Imports) != 0 || len(unusedOnly.Symbols) != 0 {
		t.Fatalf("unused module filter returned details = %+v %+v", unusedOnly.Imports, unusedOnly.Symbols)
	}

	pkg := idx.ExternalDependencyReport(ExternalDependencyOptions{
		IncludeIndirect: true, IncludeUnused: true, IncludeTests: true,
		Package: "example.com/ext/yaml",
	})
	if len(pkg.Imports) == 0 || !slices.ContainsFunc(pkg.Imports, func(site ExternalImport) bool { return site.Package == "example.com/ext/yaml" }) {
		t.Fatalf("package filter imports = %+v", pkg.Imports)
	}
	for _, use := range pkg.Symbols {
		if use.Package != "example.com/ext/yaml" {
			t.Fatalf("package filter symbol = %+v", use)
		}
	}

	symbol := idx.ExternalDependencyReport(ExternalDependencyOptions{
		IncludeIndirect: true, IncludeUnused: true, IncludeTests: true,
		Symbol: "example.com/ext/yaml.Unmarshal",
	})
	if len(symbol.Symbols) != 2 {
		t.Fatalf("symbol filter = %+v", symbol.Symbols)
	}
	for _, use := range symbol.Symbols {
		if use.Symbol != "example.com/ext/yaml.Unmarshal" {
			t.Fatalf("symbol filter leaked = %+v", use)
		}
	}

	productionOnly := idx.ExternalDependencyReport(ExternalDependencyOptions{
		IncludeIndirect: true, IncludeUnused: true, IncludeTests: false,
		Symbol: "example.com/ext/yaml.Unmarshal",
	})
	if len(productionOnly.Symbols) != 1 || productionOnly.Symbols[0].Test {
		t.Fatalf("include_tests=false symbols = %+v", productionOnly.Symbols)
	}

	first := idx.ExternalDependencyReport(ExternalDependencyOptions{
		IncludeIndirect: true, IncludeUnused: true, IncludeTests: true,
		Limit: 1,
	})
	if !first.Truncated || first.ImportsReturned != 1 || first.SymbolsReturned != 1 || first.NextOffset != 1 {
		t.Fatalf("first page = %+v", first)
	}
	second := idx.ExternalDependencyReport(ExternalDependencyOptions{
		IncludeIndirect: true, IncludeUnused: true, IncludeTests: true,
		Limit: 1, Offset: 1,
	})
	if second.ImportsReturned != 1 || second.SymbolsReturned != 1 {
		t.Fatalf("second page = %+v", second)
	}
	if first.Imports[0].Package == second.Imports[0].Package && first.Imports[0].File == second.Imports[0].File && first.Imports[0].Line == second.Imports[0].Line {
		t.Fatalf("pagination repeated an import: %+v", first.Imports[0])
	}
}

func TestExternalPaginationTerminates(t *testing.T) {
	idx := buildExternalFixture(t)
	opts := ExternalDependencyOptions{
		IncludeIndirect: true, IncludeUnused: true, IncludeTests: true,
	}
	full := idx.ExternalDependencyReport(opts)
	if full.ImportTotal < 2 || full.SymbolTotal < 2 {
		t.Fatalf("fixture too small for pagination: imports=%d symbols=%d", full.ImportTotal, full.SymbolTotal)
	}
	if full.Truncated || full.NextOffset != 0 {
		t.Fatalf("single page should not truncate: truncated=%v next=%d", full.Truncated, full.NextOffset)
	}
	if full.ImportsReturned != full.ImportTotal || full.SymbolsReturned != full.SymbolTotal {
		t.Fatalf("single page returned %d/%d imports and %d/%d symbols",
			full.ImportsReturned, full.ImportTotal, full.SymbolsReturned, full.SymbolTotal)
	}

	for _, tc := range []struct {
		name  string
		limit int
	}{
		{name: "limit 1", limit: 1},
		{name: "limit 2", limit: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pageOpts := opts
			pageOpts.Limit = tc.limit
			offset := 0
			pages := 0
			importsSeen := 0
			symbolsSeen := 0
			maxPages := full.ImportTotal + full.SymbolTotal + 2
			for {
				pageOpts.Offset = offset
				page := idx.ExternalDependencyReport(pageOpts)
				pages++
				if pages > maxPages {
					t.Fatalf("pagination did not terminate after %d pages at offset %d (truncated=%v next=%d)",
						pages, offset, page.Truncated, page.NextOffset)
				}
				if page.ImportsReturned > tc.limit || page.SymbolsReturned > tc.limit {
					t.Fatalf("page exceeded limit %d: imports=%d symbols=%d",
						tc.limit, page.ImportsReturned, page.SymbolsReturned)
				}
				importsSeen += page.ImportsReturned
				symbolsSeen += page.SymbolsReturned
				if !page.Truncated {
					if page.NextOffset != 0 {
						t.Fatalf("final page at offset %d has next_offset %d, want 0", offset, page.NextOffset)
					}
					break
				}
				if page.NextOffset <= offset {
					t.Fatalf("truncated page at offset %d did not advance: next_offset=%d", offset, page.NextOffset)
				}
				offset = page.NextOffset
			}
			if importsSeen != full.ImportTotal || symbolsSeen != full.SymbolTotal {
				t.Fatalf("paginated %d/%d imports and %d/%d symbols",
					importsSeen, full.ImportTotal, symbolsSeen, full.SymbolTotal)
			}
		})
	}

	maxTotal := full.ImportTotal
	if full.SymbolTotal > maxTotal {
		maxTotal = full.SymbolTotal
	}
	for _, tc := range []struct {
		name   string
		offset int
	}{
		{name: "last page", offset: maxTotal - 1},
		{name: "offset at total", offset: maxTotal},
		{name: "offset beyond total", offset: maxTotal + 10},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pageOpts := opts
			pageOpts.Limit = 1
			pageOpts.Offset = tc.offset
			page := idx.ExternalDependencyReport(pageOpts)
			if page.Truncated || page.NextOffset != 0 {
				t.Fatalf("offset %d: truncated=%v next_offset=%d", tc.offset, page.Truncated, page.NextOffset)
			}
			if tc.offset >= maxTotal && (page.ImportsReturned != 0 || page.SymbolsReturned != 0) {
				t.Fatalf("offset %d returned imports=%d symbols=%d", tc.offset, page.ImportsReturned, page.SymbolsReturned)
			}
		})
	}
}

func TestExternalBuildTagsAndIndirectFilter(t *testing.T) {
	root := t.TempDir()
	writeExternalFiles(t, root, externalFixtureFiles())
	untagged, err := BuildWithOptionsContext(context.Background(), root, BuildOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defaultReport := untagged.ExternalDependencyReport(ExternalDependencyOptions{
		IncludeIndirect: true, IncludeUnused: true, IncludeTests: true,
	})
	tagged := findRequirement(defaultReport.Requirements, "example.com/tagged")
	if tagged == nil || tagged.Used {
		t.Fatalf("tagged requirement without tag = %+v", tagged)
	}

	taggedIdx, err := BuildWithOptionsContext(context.Background(), root, BuildOptions{Tags: []string{"extratag"}})
	if err != nil {
		t.Fatal(err)
	}
	taggedReport := taggedIdx.ExternalDependencyReport(ExternalDependencyOptions{
		IncludeIndirect: true, IncludeUnused: true, IncludeTests: true,
	})
	tagged = findRequirement(taggedReport.Requirements, "example.com/tagged")
	if tagged == nil || !tagged.Used {
		t.Fatalf("tagged requirement with tag = %+v", tagged)
	}
	if !slices.ContainsFunc(taggedReport.Symbols, func(use ExternalSymbolUsage) bool {
		return use.Symbol == "example.com/tagged.Value" && use.FromFunc == "Tagged"
	}) {
		t.Fatalf("tagged symbol missing = %+v", taggedReport.Symbols)
	}

	withoutIndirect := taggedIdx.ExternalDependencyReport(ExternalDependencyOptions{
		IncludeIndirect: false, IncludeUnused: true, IncludeTests: true,
	})
	if findRequirement(withoutIndirect.Requirements, "example.com/indirectunused") != nil {
		t.Fatalf("indirect-only requirement leaked: %+v", withoutIndirect.Requirements)
	}
	if findRequirement(withoutIndirect.Requirements, "example.com/indirect") == nil {
		t.Fatalf("indirect requirement imported directly was dropped: %+v", withoutIndirect.Requirements)
	}
	withoutUnused := taggedIdx.ExternalDependencyReport(ExternalDependencyOptions{
		IncludeIndirect: true, IncludeUnused: false, IncludeTests: true,
	})
	if findRequirement(withoutUnused.Requirements, "example.com/unused") != nil {
		t.Fatalf("unused requirement leaked with include_unused=false: %+v", withoutUnused.Requirements)
	}
	if findRequirement(withoutUnused.Requirements, "example.com/transitive") == nil {
		t.Fatalf("transitively used requirement dropped with include_unused=false: %+v", withoutUnused.Requirements)
	}
}

func TestExternalVulnerableReachability(t *testing.T) {
	idx := buildExternalFixture(t)
	report := idx.ExternalDependencyReport(ExternalDependencyOptions{
		IncludeIndirect: true, IncludeUnused: true, IncludeTests: true,
		Vulnerable: []string{
			"example.com/ext/yaml.Unmarshal",
			"example.com/ext/yaml.(*Decoder).Decode",
			"example.com/ext/yaml.Missing",
		},
	})
	if len(report.Vulnerable) != 3 {
		t.Fatalf("vulnerable reports = %+v", report.Vulnerable)
	}
	unmarshal := report.Vulnerable[0]
	if !unmarshal.Found || !unmarshal.Reachable || !unmarshal.Production || unmarshal.TestOnly {
		t.Fatalf("Unmarshal report = %+v", unmarshal)
	}
	if len(unmarshal.Entrypoints) == 0 || unmarshal.Entrypoints[0].Symbol != "Parse" {
		t.Fatalf("Unmarshal entrypoints = %+v", unmarshal.Entrypoints)
	}
	decode := report.Vulnerable[1]
	if !decode.Found || !decode.Reachable {
		t.Fatalf("Decode report = %+v", decode)
	}
	if report.Vulnerable[2].Found || report.Vulnerable[2].Reachable {
		t.Fatalf("missing symbol report = %+v", report.Vulnerable[2])
	}
}

func TestExternalWorkspaceRequirements(t *testing.T) {
	root := t.TempDir()
	writeExternalFiles(t, root, map[string]string{
		"go.work": `go 1.23

use (
	./app
	./lib
)
`,
		"app/go.mod": `module example.com/wsapp

go 1.23

require example.com/ext v1.1.0

replace example.com/ext => ../third_party/ext
`,
		"app/app.go": `package app

import "example.com/ext/yaml"

func Parse(data []byte) error { return yaml.Unmarshal(data, &map[string]any{}) }
`,
		"lib/go.mod": `module example.com/wslib

go 1.23

require (
	example.com/ext v1.1.0
	example.com/unused v1.0.0
)

replace example.com/ext => ../third_party/ext
replace example.com/unused => ../third_party/unused
`,
		"lib/lib.go": `package lib

import (
	"example.com/ext/yaml"
	"example.com/unused"
)

func Use(data []byte) error {
	unused.Never()
	return yaml.Unmarshal(data, &map[string]any{})
}
`,
		"third_party/ext/go.mod": "module example.com/ext\n\ngo 1.23\n",
		"third_party/ext/yaml/yaml.go": `package yaml

func Unmarshal(data []byte, out any) error { return nil }
`,
		"third_party/unused/go.mod": "module example.com/unused\n\ngo 1.23\n",
		"third_party/unused/unused.go": `package unused

func Never() {}
`,
	})
	idx, err := BuildWithOptionsContext(context.Background(), root, BuildOptions{Workspace: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(idx.ModulePaths) != 2 {
		t.Fatalf("module paths = %+v", idx.ModulePaths)
	}
	report := idx.ExternalDependencyReport(ExternalDependencyOptions{
		IncludeIndirect: true, IncludeUnused: true, IncludeTests: true,
	})
	ext := findRequirement(report.Requirements, "example.com/ext")
	if ext == nil || !ext.Used || ext.FanIn != 2 {
		t.Fatalf("workspace ext requirement = %+v", ext)
	}
	if !slices.Equal(ext.DeclaredIn, []string{"app/go.mod", "lib/go.mod"}) {
		t.Fatalf("workspace declared_in = %+v", ext.DeclaredIn)
	}
	var importers []string
	for _, site := range report.Imports {
		if site.Module == "example.com/ext" {
			importers = append(importers, site.FromPkg)
		}
	}
	slices.Sort(importers)
	if !slices.Equal(importers, []string{"example.com/wsapp", "example.com/wslib"}) {
		t.Fatalf("workspace ext importers = %+v", importers)
	}
	if unused := findRequirement(report.Requirements, "example.com/unused"); unused == nil || !unused.Used {
		t.Fatalf("workspace unused requirement = %+v", unused)
	}
}

func TestExternalReleaseArtifactsRetainsReport(t *testing.T) {
	root := t.TempDir()
	writeExternalFiles(t, root, externalFixtureFiles())
	idx, err := BuildWithOptionsContext(context.Background(), root, BuildOptions{ReleaseArtifacts: true})
	if err != nil {
		t.Fatal(err)
	}
	if idx.ExternalDependencies == nil || len(idx.ExternalDependencies.Requirements) == 0 {
		t.Fatalf("external snapshot was dropped with ReleaseArtifacts: %+v", idx.ExternalDependencies)
	}
	report := idx.ExternalDependencyReport(ExternalDependencyOptions{
		IncludeIndirect: true, IncludeUnused: true, IncludeTests: true,
	})
	if report.SymbolTotal == 0 || report.ImportTotal == 0 {
		t.Fatalf("released report is empty: %+v", report)
	}
}

func TestExternalSymbolMatchingLeafAndPointer(t *testing.T) {
	if !externalSymbolMatches("Decode", ExternalSymbolUsage{Symbol: "example.com/ext/yaml.(*Decoder).Decode"}) {
		t.Fatal("leaf method filter did not match")
	}
	if !externalSymbolMatches("(*Decoder).Decode", ExternalSymbolUsage{Symbol: "example.com/ext/yaml.(*Decoder).Decode"}) {
		t.Fatal("pointer method filter did not match")
	}
	if externalSymbolMatches("Unmarshal", ExternalSymbolUsage{Symbol: "example.com/ext/yaml.Decoder"}) {
		t.Fatal("unrelated filter matched")
	}
}
