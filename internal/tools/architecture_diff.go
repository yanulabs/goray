package tools

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/yanulabs/goray/internal/diff"
	"github.com/yanulabs/goray/internal/mcp"
	"github.com/yanulabs/goray/internal/render"
)

func (t *toolset) architectureDiff() mcp.Tool {
	return mcp.Tool{
		Name:        "get_architecture_diff",
		Annotations: readOnlyAnnotations(),
		Description: "Deterministic architecture diff between a git base ref and either the live working-tree snapshot or an optional head_ref commit: new module cycles, breaking exported API, new undocumented exports, newly dead code, untested complexity regressions, and new .goray.yml layering violations. Pass coverprofile (or configure serve --coverprofile) to evaluate the untested_hotspots gate with executed statement coverage instead of static test reachability. Without head_ref only the base ref is indexed and the working tree reuses the in-memory index; with head_ref both revisions are indexed in temporary worktrees. JSON matches 'goray diff --format json'; format=sarif returns SARIF 2.1.0 instead. Triggered fail_on gates are returned in failed_gates on a successful query, not as a tool error.",
		InputSchema: object(map[string]any{
			"base_ref":     propString("Git revision to compare against (default: HEAD)"),
			"head_ref":     propString("Optional git revision for the head side (two-commit diff); omit to compare against the live working tree"),
			"fail_on":      propStringOrArray("Optional gate(s): " + strings.Join(diff.GateNames, ", ")),
			"config":       propString("Optional architecture rules config path relative to the project root (default: .goray.yml)"),
			"format":       propEnum("Output format (default: json)", "json", "sarif"),
			"coverprofile": propStringOrArray("Optional Go cover profile path(s) for executed coverage; overrides serve --coverprofile for this call"),
		}),
		Run: func(ctx context.Context, args map[string]any) (string, bool) {
			t := t.forCall(ctx)
			gates, err := failOnArg(args)
			if err != nil {
				return err.Error(), true
			}
			profiles, profileProvided, err := coverProfileArg(args)
			if err != nil {
				return err.Error(), true
			}
			if !profileProvided {
				profiles = t.coverProfiles
			}
			head, err := t.src.Wait(ctx)
			if err != nil {
				if text, ok := indexingPayload(err); ok {
					return text, false
				}
				return err.Error(), true
			}
			if profileProvided {
				root := head.RootDir
				if root == "" {
					root = t.src.Root()
				}
				profiles, err = t.resolveRequestCoverProfiles(profiles, root)
				if err != nil {
					return err.Error(), true
				}
			}
			report, err := diff.BuildWithHeadContext(ctx, diff.Options{
				BaseRef:       strArg(args, "base_ref", diff.DefaultBaseRef),
				HeadRef:       strArg(args, "head_ref", ""),
				Path:          t.src.Root(),
				Tags:          head.BuildTags,
				GOOS:          head.GOOS,
				GOARCH:        head.GOARCH,
				Workspace:     head.Workspace,
				FailOn:        gates,
				ConfigPath:    strArg(args, "config", ""),
				CoverProfiles: profiles,
			}, head)
			if err != nil {
				return render.JSON(map[string]any{
					"error":   "architecture_diff_failed",
					"message": err.Error(),
				}), true
			}
			switch format := strArg(args, "format", "json"); format {
			case "json", "":
				return render.JSON(report), false
			case "sarif":
				data, err := diff.MarshalSARIF(report)
				if err != nil {
					return err.Error(), true
				}
				return string(data), false
			default:
				return fmt.Sprintf("unknown format %q (use json or sarif)", format), true
			}
		},
	}
}

// failOnArg accepts the CLI's comma-separated string form and the MCP-friendly
// array form, validates every gate, and collapses duplicates.
func failOnArg(args map[string]any) ([]string, error) {
	switch value := args["fail_on"].(type) {
	case nil:
		return nil, nil
	case string:
		return diff.NormalizeGates([]string{value})
	case []string:
		return diff.NormalizeGates(value)
	case []any:
		values := make([]string, 0, len(value))
		for i, item := range value {
			text, ok := item.(string)
			if !ok || text == "" {
				return nil, fmt.Errorf("fail_on[%d] must be a non-empty string", i)
			}
			values = append(values, text)
		}
		return diff.NormalizeGates(values)
	default:
		return nil, errors.New("fail_on must be a string or an array of strings")
	}
}
