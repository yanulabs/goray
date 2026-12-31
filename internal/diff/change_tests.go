package diff

import (
	"regexp"
	"sort"
	"strings"

	"github.com/yanulabs/goray/internal/index"
)

func aggregateChangeTests(changes []ChangedSymbol) ([]TestToRun, []string) {
	byID := map[string]*TestToRun{}
	for _, change := range changes {
		for _, test := range change.Tests {
			entry, ok := byID[test.ID]
			if !ok {
				entry = &TestToRun{
					ID: test.ID, Name: test.Name, Package: test.Package,
					PkgPath: test.PkgPath, PkgRel: test.PkgRel, File: test.File, Line: test.Line,
				}
				byID[test.ID] = entry
			}
			if !containsString(entry.Symbols, change.ID) {
				entry.Symbols = append(entry.Symbols, change.ID)
			}
		}
	}
	tests := make([]TestToRun, 0, len(byID))
	pkgSet := map[string]struct{}{}
	for _, test := range byID {
		sort.Strings(test.Symbols)
		tests = append(tests, *test)
	}
	for _, change := range changes {
		for _, pkg := range change.Impact.TestPackagesToRun {
			pkgSet[pkg] = struct{}{}
		}
	}
	for _, test := range tests {
		pkgSet[test.Package] = struct{}{}
	}
	pkgs := make([]string, 0, len(pkgSet))
	for pkg := range pkgSet {
		pkgs = append(pkgs, pkg)
	}
	sort.Strings(pkgs)
	sort.Slice(tests, func(i, j int) bool {
		if tests[i].Package != tests[j].Package {
			return tests[i].Package < tests[j].Package
		}
		if tests[i].File != tests[j].File {
			return tests[i].File < tests[j].File
		}
		if tests[i].Line != tests[j].Line {
			return tests[i].Line < tests[j].Line
		}
		return tests[i].Name < tests[j].Name
	})
	return tests, pkgs
}

func suggestedTestCommand(tests []TestToRun) string {
	if len(tests) == 0 {
		return ""
	}
	names := make([]string, 0, len(tests))
	pkgSet := map[string]struct{}{}
	for _, test := range tests {
		names = append(names, test.Name)
		pkgSet[test.Package] = struct{}{}
	}
	sort.Strings(names)
	names = uniqueStrings(names)
	pkgs := make([]string, 0, len(pkgSet))
	for pkg := range pkgSet {
		pkgs = append(pkgs, pkg)
	}
	sort.Strings(pkgs)
	quoted := make([]string, 0, len(names))
	for _, name := range names {
		quoted = append(quoted, regexp.QuoteMeta(name))
	}
	return "go test -race -count=1 -run '^(" + strings.Join(quoted, "|") + ")$' " + strings.Join(pkgs, " ")
}

func uniqueStrings(values []string) []string {
	if len(values) < 2 {
		return values
	}
	out := values[:1]
	for _, value := range values[1:] {
		if value != out[len(out)-1] {
			out = append(out, value)
		}
	}
	return out
}

func containsString(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}

func nonNilStrings(values []string) []string {
	if values == nil {
		return []string{}
	}
	return values
}

func nonNilTests(values []index.TestReach) []index.TestReach {
	if values == nil {
		return []index.TestReach{}
	}
	return values
}

func nonNilFiles(values []ChangedFile) []ChangedFile {
	if values == nil {
		return []ChangedFile{}
	}
	return values
}

func nonNilChanges(values []ChangedSymbol) []ChangedSymbol {
	if values == nil {
		return []ChangedSymbol{}
	}
	return values
}
