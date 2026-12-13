package index

import (
	"math"
	"strings"
)

// DocCoverage reports documentation coverage for exported API symbols.
// Generated files and test files are excluded unless includeGenerated is
// requested by the caller. CoveragePercent is rounded to one decimal place and
// is zero when there are no exported symbols.
type DocCoverage struct {
	Exported        int     `json:"exported"`
	Documented      int     `json:"documented"`
	Undocumented    int     `json:"undocumented"`
	CoveragePercent float64 `json:"coverage_percent"`
}

// Documented reports whether the symbol has a non-empty leading doc comment.
func (s *Symbol) Documented() bool {
	return s != nil && strings.TrimSpace(s.Doc) != ""
}

// TotalDocCoverage aggregates documentation coverage across the index.
func (idx *Index) TotalDocCoverage(includeGenerated bool) DocCoverage {
	return idx.docCoverage(nil, includeGenerated)
}

// PackageDocCoverage aggregates documentation coverage for one package.
func (idx *Index) PackageDocCoverage(pkgPath string, includeGenerated bool) DocCoverage {
	return idx.docCoverage(func(sym *Symbol) bool { return sym.PkgPath == pkgPath }, includeGenerated)
}

// ModuleDocCoverage aggregates documentation coverage for one module.
func (idx *Index) ModuleDocCoverage(module string, includeGenerated bool) DocCoverage {
	return idx.docCoverage(func(sym *Symbol) bool { return sym.ModuleArea == module }, includeGenerated)
}

func (idx *Index) docCoverage(match func(*Symbol) bool, includeGenerated bool) DocCoverage {
	var out DocCoverage
	if idx == nil {
		return out
	}
	for _, sym := range idx.Symbols {
		if sym == nil || !sym.Exported || sym.IsTest {
			continue
		}
		if sym.Generated && !includeGenerated {
			continue
		}
		if match != nil && !match(sym) {
			continue
		}
		out.Exported++
		if sym.Documented() {
			out.Documented++
		} else {
			out.Undocumented++
		}
	}
	out.finalize()
	return out
}

func (coverage *DocCoverage) add(documented bool) {
	coverage.Exported++
	if documented {
		coverage.Documented++
	} else {
		coverage.Undocumented++
	}
}

func (coverage *DocCoverage) finalize() {
	if coverage.Exported > 0 {
		coverage.CoveragePercent = math.Round(float64(coverage.Documented)/float64(coverage.Exported)*1000) / 10
	}
}

// computeDocCoverage refreshes the persisted package and module rollups after a
// build or a tracked-only projection removes symbols.
func (idx *Index) computeDocCoverage() {
	if idx == nil {
		return
	}
	for _, pkg := range idx.Packages {
		pkg.DocCoverage = DocCoverage{}
	}
	for _, mod := range idx.Modules {
		mod.DocCoverage = DocCoverage{}
	}
	for _, sym := range idx.Symbols {
		if sym == nil || !sym.Exported || sym.IsTest || sym.Generated {
			continue
		}
		documented := sym.Documented()
		if pkg := idx.Packages[sym.PkgPath]; pkg != nil {
			pkg.DocCoverage.add(documented)
		}
		if mod := idx.Modules[sym.ModuleArea]; mod != nil {
			mod.DocCoverage.add(documented)
		}
	}
	for _, pkg := range idx.Packages {
		pkg.DocCoverage.finalize()
	}
	for _, mod := range idx.Modules {
		mod.DocCoverage.finalize()
	}
}
