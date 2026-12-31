package tools

import (
	"github.com/yanulabs/goray/internal/index"
	"github.com/yanulabs/goray/internal/mcp"
	"github.com/yanulabs/goray/internal/render"
)

const (
	maxVulnerableSymbols           = 100
	externalDependencyDefaultLimit = 100
	externalDependencyMaxLimit     = 500
)

func (t *toolset) externalDependencies() mcp.Tool {
	return mcp.Tool{
		Name:        "get_external_dependencies",
		Annotations: readOnlyAnnotations(),
		Description: "Third-party module and package usage: go.mod/go.work direct and indirect requirements, import sites with file:line, exact external symbols with enclosing callers, declared-but-unused requirements (not imported directly or transitively), indirect requirements imported directly, and optional vulnerable-symbol reachability. Standard library is excluded by default.",
		InputSchema: object(map[string]any{
			"module":             propString("Optional external module path filter, such as golang.org/x/mod"),
			"package":            propString("Optional external package import path filter"),
			"symbol":             propString("Optional external symbol filter: full import/path.Symbol, Type.Method, or a leaf name"),
			"include_stdlib":     propBool("Include standard-library imports and symbol uses under the synthetic 'std' module (default: false)"),
			"include_indirect":   propBool("Include requirements declared only indirectly (default: true); indirect requirements imported directly are always kept"),
			"include_unused":     propBool("Include declared requirements with no indexed importer and report them under unused (default: true)"),
			"include_tests":      propBool("Include *_test.go import sites and symbol usages (default: true)"),
			"vulnerable_symbols": propStringOrArray("Optional govulncheck-style symbols (import/path.Symbol) to test for static reference and call-graph reachability"),
			"limit":              propIntRange("Max import sites and symbol usages per page (default: 100, max: 500)", externalDependencyMaxLimit),
			"offset":             propIntMin("Pagination offset applied to both imports and symbols (default: 0)", 0),
		}),
		Run: t.indexed(func(t *toolset, idx *index.Index, args map[string]any) (string, bool) {
			vulnerable := strListArg(args, "vulnerable_symbols")
			if len(vulnerable) == 0 {
				if symbol := strArg(args, "vulnerable_symbols", ""); symbol != "" {
					vulnerable = []string{symbol}
				}
			}
			if len(vulnerable) > maxVulnerableSymbols {
				return "vulnerable_symbols accepts at most 100 symbols", true
			}
			report := idx.ExternalDependencyReport(index.ExternalDependencyOptions{
				Module:          strArg(args, "module", ""),
				Package:         strArg(args, "package", ""),
				Symbol:          strArg(args, "symbol", ""),
				IncludeStdlib:   boolArg(args, "include_stdlib", false),
				IncludeIndirect: boolArg(args, "include_indirect", true),
				IncludeUnused:   boolArg(args, "include_unused", true),
				IncludeTests:    boolArg(args, "include_tests", true),
				Limit:           intArg(args, "limit", externalDependencyDefaultLimit),
				Offset:          intArg(args, "offset", 0),
				Vulnerable:      vulnerable,
			})
			out := struct {
				index.ExternalDependencyReport
				IndexState index.State `json:"index_state"`
			}{ExternalDependencyReport: report, IndexState: t.src.Status().IndexState}
			return render.JSON(out), false
		}),
	}
}
