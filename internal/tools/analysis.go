package tools

import (
	"strings"

	"github.com/yanulabs/goray/internal/index"
	"github.com/yanulabs/goray/internal/mcp"
	"github.com/yanulabs/goray/internal/render"
)

func (t *toolset) impactAnalysis() mcp.Tool {
	return mcp.Tool{
		Name:        "get_impact_analysis",
		Annotations: readOnlyAnnotations(),
		Description: "Blast-radius analysis for a symbol or package: impacted callers, files, modules, test packages, and concrete tests_to_run that can be passed to go test -run. Prefers symbol_id; set package for package-scoped impact. Partial indexes add partial and excluded_packages because excluded callers can truncate the radius.",
		InputSchema: object(map[string]any{
			"symbol_id": propString("Target symbol ID, full Go identifier, or repository-relative shorthand"),
			"package":   propString("Target relative package path (used if symbol_id is empty)"),
			"depth":     propIntMin("Max traversal depth (default: 3)", 1),
		}),
		Run: t.indexed(func(t *toolset, idx *index.Index, args map[string]any) (string, bool) {
			depth := intArg(args, "depth", 3)
			symArg := symbolArg(args)
			pkgArg := strings.TrimPrefix(packageArg(args), "./")

			switch {
			case symArg != "":
				sym, err := idx.SingleSymbol(symArg)
				if err != nil {
					return symbolErrorPayload(err), true
				}
				partial, excluded := t.partialIndexInfo(idx)
				out := struct {
					index.Impact
					IndexState       index.State `json:"index_state"`
					Partial          bool        `json:"partial"`
					ExcludedPackages []string    `json:"excluded_packages"`
				}{Impact: idx.ImpactBySymbol(sym, depth), IndexState: t.src.Status().IndexState,
					Partial: partial, ExcludedPackages: excluded}
				return render.JSON(out), false
			case pkgArg != "":
				pkg, err := resolvePackageFilter(idx, pkgArg)
				if err != nil {
					return err.Error(), true
				}
				partial, excluded := t.partialIndexInfo(idx)
				out := struct {
					index.Impact
					IndexState       index.State `json:"index_state"`
					Partial          bool        `json:"partial"`
					ExcludedPackages []string    `json:"excluded_packages"`
				}{Impact: idx.ImpactByPackage(pkg, depth), IndexState: t.src.Status().IndexState,
					Partial: partial, ExcludedPackages: excluded}
				return render.JSON(out), false
			default:
				return "specify 'symbol_id' or 'package'", true
			}
		}),
	}
}
