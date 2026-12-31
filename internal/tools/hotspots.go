package tools

import (
	"errors"
	"fmt"
	"strings"

	"github.com/yanulabs/goray/internal/index"
	"github.com/yanulabs/goray/internal/mcp"
	"github.com/yanulabs/goray/internal/render"
)

func (t *toolset) withRequestCoverage(idx *index.Index, args map[string]any) (*index.Index, error) {
	profiles, provided, err := coverProfileArg(args)
	if err != nil {
		return nil, err
	}
	if provided {
		root := idx.RootDir
		if strings.TrimSpace(root) == "" {
			root = t.src.Root()
		}
		profiles, err = t.resolveRequestCoverProfiles(profiles, root)
		if err != nil {
			return nil, err
		}
		return idx.WithCoverProfiles(profiles), nil
	}
	if !idx.HasCoverage() && len(idx.CoverageWarnings) == 0 && len(t.coverProfiles) > 0 {
		return idx.WithCoverProfiles(t.coverProfiles), nil
	}
	return idx, nil
}

func (t *toolset) hotspots() mcp.Tool {
	return mcp.Tool{
		Name:        "get_hotspots",
		Annotations: readOnlyAnnotations(),
		Description: "Rank functions, files, or types by risk, complexity, LOC, fan-in, or lowest executed coverage with module/generated/untracked filters and static test reachability. Pass coverprofile (or configure serve --coverprofile) to add per-function coverage_pct and executed fields, executed_only/unexecuted_only/executed filters, and coverage sorting. Partial indexes add partial and excluded_packages because test reachability can be undercounted.",
		InputSchema: object(map[string]any{
			"target":            propEnum("Ranking target: func, file, or type (default: func)", "func", "file", "type"),
			"sort_by":           propEnum("Sort key: risk, complexity, loc, fan_in, or coverage (lowest executed coverage first; coverage_pct accepted)", "risk", "complexity", "loc", "fan_in", "coverage", "coverage_pct"),
			"limit":             propIntRange("Max items (default: 20, max: 100)", 100),
			"module":            propString("Restrict to one module group"),
			"exclude_modules":   map[string]any{"type": "array", "items": propString("Module group to exclude"), "description": "Module groups to exclude"},
			"min_complexity":    propIntMin("Minimum cyclomatic complexity", 0),
			"min_loc":           propIntMin("Minimum lines of code", 0),
			"include_generated": propBool("Include generated files/symbols (default: false)"),
			"tracked_only":      propBool("Exclude git-untracked files/symbols (default: false)"),
			"untested_only":     propBool("Only production functions unreachable from tests via static call-graph analysis (target: func only)"),
			"executed_only":     propBool("Only production functions executed at least once in the cover profile (target: func only; requires coverage)"),
			"unexecuted_only":   propBool("Only production functions never executed in the cover profile, including statically test-reachable functions (target: func only; requires coverage)"),
			"executed":          propBool("Filter by executed coverage: true only executed functions, false only unexecuted functions (target: func only; requires coverage)"),
			"coverprofile":      propStringOrArray("Optional Go cover profile path(s) overriding serve --coverprofile for this call"),
		}),
		Run: t.indexed(func(t *toolset, idx *index.Index, args map[string]any) (string, bool) {
			target := strArg(args, "target", "func")
			switch target {
			case "func", "file", "type":
			default:
				return "invalid target: " + target, true
			}
			sortBy := strArg(args, "sort_by", "risk")
			switch sortBy {
			case "risk", "complexity", "loc", "fan_in", "coverage", "coverage_pct":
			default:
				return "invalid sort_by: " + sortBy, true
			}
			untestedOnly := boolArg(args, "untested_only", false)
			if untestedOnly && target != "func" {
				return "untested_only is valid only for target: func", true
			}

			executedFilter, err := executedFilterArg(args)
			if err != nil {
				return err.Error(), true
			}
			coverageSort := sortBy == "coverage" || sortBy == "coverage_pct"
			if (executedFilter != nil || coverageSort) && target != "func" {
				return "executed coverage filters and coverage sorting are valid only for target: func", true
			}

			idx, err = t.withRequestCoverage(idx, args)
			if err != nil {
				return err.Error(), true
			}
			if (executedFilter != nil || coverageSort) && !idx.HasCoverage() {
				message := "executed coverage filters and sorting require a cover profile (pass coverprofile or configure serve --coverprofile)"
				if len(idx.CoverageWarnings) > 0 {
					message += ": " + strings.Join(idx.CoverageWarnings, "; ")
				}
				return message, true
			}

			limit := intArg(args, "limit", 20)
			if limit > 100 {
				limit = 100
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
			opts := index.HotspotOptions{
				Target: target, SortBy: sortBy, Limit: limit,
				Module:           module,
				ExcludeModules:   excludeModules,
				MinComplexity:    intArg(args, "min_complexity", 0),
				MinLoc:           intArg(args, "min_loc", 0),
				IncludeGenerated: boolArg(args, "include_generated", false),
				TrackedOnly:      boolArg(args, "tracked_only", false),
				UntestedOnly:     untestedOnly,
				Executed:         executedFilter,
			}
			items, total := idx.Hotspots(opts)
			partial, excluded := t.partialIndexInfo(idx)
			payload := map[string]any{
				"target": target, "sort_by": sortBy, "limit": limit,
				"module": opts.Module, "exclude_modules": nonNil(opts.ExcludeModules),
				"min_complexity": opts.MinComplexity, "min_loc": opts.MinLoc,
				"include_generated": opts.IncludeGenerated, "tracked_only": opts.TrackedOnly,
				"untested_only": opts.UntestedOnly,
				"total":         total, "items": nonNil(items),
				"index_state": t.src.Status().IndexState,
				"partial":     partial, "excluded_packages": excluded,
			}
			if idx.HasCoverage() {
				payload["coverage_mode"] = idx.Coverage.Mode
				payload["coverage_profiles"] = nonNil(idx.Coverage.Profiles)
			}
			if len(idx.CoverageWarnings) > 0 {
				payload["coverage_warnings"] = idx.CoverageWarnings
			}
			return render.JSON(payload), false
		}),
	}
}

func executedFilterArg(args map[string]any) (*bool, error) {
	filter := (*bool)(nil)
	if value, ok := optionalBoolArg(args, "executed"); ok {
		copied := value
		filter = &copied
	}
	executedOnly := boolArg(args, "executed_only", false)
	unexecutedOnly := boolArg(args, "unexecuted_only", false)
	if executedOnly && unexecutedOnly {
		return nil, errors.New("executed_only and unexecuted_only are mutually exclusive")
	}
	if filter != nil && executedOnly && !*filter {
		return nil, errors.New("executed=false conflicts with executed_only")
	}
	if filter != nil && unexecutedOnly && *filter {
		return nil, errors.New("executed=true conflicts with unexecuted_only")
	}
	if executedOnly {
		value := true
		filter = &value
	}
	if unexecutedOnly {
		value := false
		filter = &value
	}
	return filter, nil
}
