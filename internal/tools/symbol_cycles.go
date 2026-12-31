package tools

import (
	"context"
	"strings"

	"github.com/yanulabs/goray/internal/index"
	"github.com/yanulabs/goray/internal/mcp"
	"github.com/yanulabs/goray/internal/render"
)

func (t *toolset) symbolCycles() mcp.Tool {
	return mcp.Tool{
		Name:        "get_symbol_cycles",
		Annotations: readOnlyAnnotations(),
		Description: "Symbol-level strongly connected components within packages (mutually dependent types/functions that package-level cycle detection cannot see, since Go forbids import cycles), plus per-package cohesion rollups (symbol/file edges). Deterministic and bounded; test/generated symbols excluded by default.",
		InputSchema: object(map[string]any{
			"package_prefix":    propString("Optional relative package prefix filter"),
			"module":            propString("Restrict results to one module group"),
			"min_size":          propIntMin("Minimum component size (default: 2; 1 also reports self-recursive symbols)", 1),
			"include_tests":     propBool("Include *_test.go symbols as nodes (default: false)"),
			"include_generated": propBool("Include generated symbols as nodes (default: false)"),
			"limit":             propIntRange("Max components returned (default: 50, max: 200)", 200),
		}),
		Run: t.indexedCtx(func(t *toolset, _ context.Context, idx *index.Index, args map[string]any) (string, bool) {
			module, err := resolveModuleFilter(idx, moduleArg(args))
			if err != nil {
				return err.Error(), true
			}
			opts := index.SymbolCycleOptions{
				PkgPrefix:        strings.TrimPrefix(firstStringArg(args, "package_prefix", "package", "pkg_path", "pkg", "root"), "./"),
				Module:           module,
				MinSize:          intArg(args, "min_size", 2),
				IncludeTests:     boolArg(args, "include_tests", false),
				IncludeGenerated: boolArg(args, "include_generated", false),
			}
			report := idx.SymbolCycleReport(opts)
			components := report.Components
			cohesion := report.Cohesion

			limit := intArg(args, "limit", 50)
			if limit > 200 {
				limit = 200
			}
			total := len(components)
			truncated := false
			if len(components) > limit {
				components = components[:limit]
				truncated = true
			}
			if len(cohesion) > 50 {
				cohesion = cohesion[:50]
			}

			type cycleSymbol struct {
				ID          string `json:"id"`
				CanonicalID string `json:"canonical_id,omitempty"`
				Name        string `json:"name"`
				Kind        string `json:"kind"`
				File        string `json:"file"`
				Line        int    `json:"line"`
			}
			type cycleEntry struct {
				Package string        `json:"package"`
				PkgPath string        `json:"pkg_path"`
				Size    int           `json:"size"`
				Symbols []cycleSymbol `json:"symbols"`
			}
			entries := make([]cycleEntry, 0, len(components))
			for _, comp := range components {
				entry := cycleEntry{Package: comp.Package, PkgPath: comp.PkgPath, Size: len(comp.Symbols)}
				for _, id := range comp.Symbols {
					sym := idx.Symbols[id]
					if sym == nil {
						continue
					}
					entry.Symbols = append(entry.Symbols, cycleSymbol{
						ID: sym.ID, CanonicalID: sym.CanonicalID(), Name: sym.Name,
						Kind: sym.Kind, File: sym.File, Line: sym.Line,
					})
				}
				entries = append(entries, entry)
			}

			partial, excluded := t.partialIndexInfo(idx)
			return render.JSON(map[string]any{
				"components":        entries,
				"total_components":  total,
				"truncated":         truncated,
				"packages":          cohesion,
				"index_state":       t.src.Status().IndexState,
				"partial":           partial,
				"excluded_packages": excluded,
			}), false
		}),
	}
}
