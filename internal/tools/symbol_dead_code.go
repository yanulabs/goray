package tools

import (
	"fmt"
	"sort"
	"strings"

	"github.com/yanulabs/goray/internal/index"
	"github.com/yanulabs/goray/internal/mcp"
	"github.com/yanulabs/goray/internal/render"
)

type deadEntry struct {
	ID          string `json:"id"`
	CanonicalID string `json:"canonical_id,omitempty"`
	Name        string `json:"name"`
	Kind        string `json:"kind"`
	PkgRel      string `json:"pkg_rel"`
	Module      string `json:"module"`
	File        string `json:"file"`
	Line        int    `json:"line"`
	Exported    bool   `json:"exported"`
	Generated   bool   `json:"generated"`
	Untracked   bool   `json:"untracked,omitempty"`
}

var deadKindNames = map[string]bool{
	"func": true, "method": true, "type": true, "struct": true,
	"interface": true, "var": true, "const": true, "field": true,
}

// deadKindsArg parses the kinds filter (array or comma-separated string),
// rejecting unknown kinds so typos fail loudly instead of matching nothing.
func deadKindsArg(args map[string]any) ([]string, error) {
	raw := strListArg(args, "kinds")
	if len(raw) == 0 {
		if text, ok := args["kinds"].(string); ok && strings.TrimSpace(text) != "" {
			raw = strings.FieldsFunc(text, func(r rune) bool {
				return r == ',' || r == ' ' || r == '\t' || r == '\n'
			})
		}
	}
	out := make([]string, 0, len(raw))
	for _, kind := range raw {
		kind = strings.TrimSpace(kind)
		if kind == "" {
			continue
		}
		if !deadKindNames[kind] {
			return nil, fmt.Errorf("invalid kind %q (use func, method, type, struct, interface, var, const, or field)", kind)
		}
		out = append(out, kind)
	}
	return out, nil
}

func newDeadEntry(sym *index.Symbol) deadEntry {
	return deadEntry{
		ID:          sym.ID,
		CanonicalID: sym.CanonicalID(),
		Name:        sym.Name,
		Kind:        sym.Kind,
		PkgRel:      sym.PkgRel,
		Module:      sym.ModuleArea,
		File:        sym.File,
		Line:        sym.Line,
		Exported:    sym.Exported,
		Generated:   sym.Generated,
		Untracked:   sym.Untracked,
	}
}

func (t *toolset) deadCode() mcp.Tool {
	return mcp.Tool{
		Name:        "get_dead_code",
		Annotations: readOnlyAnnotations(),
		Description: "Dead symbols with closed-world and interface-satisfaction filtering. mode=unreferenced (default) reports symbols with no references, so mutually-recursive clusters stay live; mode=unreachable reports symbols not reachable from entry points, initializers, tests, or exported open-world API, catching such clusters. kinds restricts candidate kinds (default func/method). Supports generated/exported/module filters and grouped summaries. Partial indexes add partial and excluded_packages because missing importers can inflate liveness gaps.",
		InputSchema: object(map[string]any{
			"package_prefix":    propString("Optional relative package prefix"),
			"include_exported":  propBool("Include exported symbols in public packages (default: false; internal/ and cmd/ always audited)"),
			"include_generated": propBool("Include symbols from generated files (default: false)"),
			"ignore_test_refs":  propBool("Ignore references from *_test.go files so production helpers used only by tests are reported (default: false)"),
			"mode":              propEnum("Liveness mode: unreferenced (default) or unreachable (reachability walk from roots)", "unreferenced", "unreachable"),
			"kinds":             map[string]any{"type": []string{"string", "array"}, "items": propString("Candidate kind: func, method, type, struct, interface, var, const, or field"), "description": "Candidate symbol kinds (default: func, method; comma-separated string or array)"},
			"module":            propString("Restrict results to one module group"),
			"exclude_modules":   map[string]any{"type": "array", "items": propString("Module group to exclude"), "description": "Module groups to exclude"},
			"group_by":          propEnum("Group results: none, module, or package (default: none)", "none", "module", "package"),
			"limit":             propIntMin("Max results (or groups when grouped; default: 100)", 1),
		}),
		Run: t.indexed(func(t *toolset, idx *index.Index, args map[string]any) (string, bool) {
			groupBy := strArg(args, "group_by", "none")
			switch groupBy {
			case "none", "module", "package":
			default:
				return "invalid group_by: " + groupBy, true
			}
			module, err := resolveModuleFilter(idx, moduleArg(args))
			if err != nil {
				return err.Error(), true
			}
			excludeModules := strListArg(args, "exclude_modules")
			for i, excluded := range excludeModules {
				resolved, err := resolveModuleFilter(idx, excluded)
				if err != nil {
					return fmt.Sprintf("exclude_modules[%d]: %v", i, err), true
				}
				excludeModules[i] = resolved
			}
			mode := strArg(args, "mode", "")
			switch mode {
			case "", "unreferenced", "unreachable":
			default:
				return "invalid mode: " + mode, true
			}
			kinds, err := deadKindsArg(args)
			if err != nil {
				return err.Error(), true
			}
			dead := idx.DeadCode(index.DeadCodeOptions{
				PkgPrefix:        strings.TrimPrefix(firstStringArg(args, "package_prefix", "package", "pkg_path", "pkg", "root"), "./"),
				Module:           module,
				ExcludeModules:   excludeModules,
				IncludeExported:  boolArg(args, "include_exported", false),
				IncludeGenerated: boolArg(args, "include_generated", false),
				IgnoreTestRefs:   boolArg(args, "ignore_test_refs", false),
				Mode:             mode,
				Kinds:            kinds,
			})
			total := len(dead)
			limit := intArg(args, "limit", 100)
			partial, excluded := t.partialIndexInfo(idx)
			out := map[string]any{
				"total_candidates":  total,
				"group_by":          groupBy,
				"index_state":       t.src.Status().IndexState,
				"partial":           partial,
				"excluded_packages": excluded,
			}
			if groupBy == "none" {
				if limit > 0 && len(dead) > limit {
					dead = dead[:limit]
				}
				items := make([]deadEntry, 0, len(dead))
				for _, sym := range dead {
					items = append(items, newDeadEntry(sym))
				}
				out["candidates"] = items
				return render.JSON(out), false
			}

			groups := index.GroupSymbolsBy(dead, groupBy)
			names := make([]string, 0, len(groups))
			for name := range groups {
				names = append(names, name)
			}
			sort.Slice(names, func(i, j int) bool {
				if len(groups[names[i]]) != len(groups[names[j]]) {
					return len(groups[names[i]]) > len(groups[names[j]])
				}
				return names[i] < names[j]
			})
			if limit > 0 && len(names) > limit {
				names = names[:limit]
			}
			summaries := make([]map[string]any, 0, len(names))
			for _, name := range names {
				items := groups[name]
				top := items
				if len(top) > 10 {
					top = top[:10]
				}
				entries := make([]deadEntry, 0, len(top))
				for _, sym := range top {
					entries = append(entries, newDeadEntry(sym))
				}
				summaries = append(summaries, map[string]any{
					"group": name,
					"count": len(items),
					"top":   entries,
				})
			}
			out["groups"] = summaries
			return render.JSON(out), false
		}),
	}
}
