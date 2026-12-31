package tools

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/yanulabs/goray/internal/diff"
	"github.com/yanulabs/goray/internal/index"
	"github.com/yanulabs/goray/internal/mcp"
	"github.com/yanulabs/goray/internal/render"
)

func (t *toolset) changeImpact() mcp.Tool {
	return mcp.Tool{
		Name:        "get_change_impact",
		Annotations: readOnlyAnnotations(),
		Description: "Change-impact analysis for a git ref or the working tree: maps changed line ranges to added, modified, removed, and renamed symbols using the live index and a base-ref index, then reports direct references, bounded transitive callers, affected implementations, exported/breaking API flags, and the concrete tests that statically reach each changed symbol. Only the base ref is indexed; output matches 'goray impact --format json'.",
		InputSchema: object(map[string]any{
			"base_ref":     propString("Git revision to compare against (default: HEAD); working-tree changes are included"),
			"files":        propStringOrArray("Optional repository- or module-relative changed paths to restrict the analysis"),
			"depth":        propIntMin("Max reverse call-graph depth for transitive callers (default: 3)", 1),
			"caller_limit": propIntMin("Max transitive callers per changed symbol (default: 100)", 1),
			"limit":        propIntMin("Max changed symbols to return (default: 100)", 1),
			"offset":       propIntMin("Changed-symbol offset for pagination (default: 0)", 0),
		}),
		Run: t.indexedCtx(func(t *toolset, ctx context.Context, head *index.Index, args map[string]any) (string, bool) {
			files, err := filesArg(args)
			if err != nil {
				return err.Error(), true
			}
			report, err := diff.BuildChangeImpactWithHeadContext(ctx, diff.Options{
				BaseRef:   strArg(args, "base_ref", diff.DefaultBaseRef),
				Path:      t.src.Root(),
				Tags:      head.BuildTags,
				GOOS:      head.GOOS,
				GOARCH:    head.GOARCH,
				Workspace: head.Workspace,
			}, diff.ChangeImpactOptions{
				Files:       files,
				Depth:       intArg(args, "depth", diff.DefaultChangeDepth),
				CallerLimit: intArg(args, "caller_limit", diff.DefaultChangeCallerLimit),
				Limit:       intArg(args, "limit", diff.DefaultChangeLimit),
				Offset:      intArg(args, "offset", 0),
			}, head)
			if err != nil {
				return render.JSON(map[string]any{
					"error":   "change_impact_failed",
					"message": err.Error(),
				}), true
			}
			return render.JSON(report), false
		}),
	}
}

// filesArg accepts a comma/whitespace string or an array of paths.
func filesArg(args map[string]any) ([]string, error) {
	switch value := args["files"].(type) {
	case nil:
		return nil, nil
	case string:
		return splitFileArgs([]string{value}), nil
	case []string:
		return splitFileArgs(value), nil
	case []any:
		out := make([]string, 0, len(value))
		for i, item := range value {
			text, ok := item.(string)
			if !ok || strings.TrimSpace(text) == "" {
				return nil, fmt.Errorf("files[%d] must be a non-empty string", i)
			}
			out = append(out, text)
		}
		return splitFileArgs(out), nil
	default:
		return nil, errors.New("files must be a string or an array of strings")
	}
}

func splitFileArgs(values []string) []string {
	var out []string
	for _, value := range values {
		for _, file := range strings.FieldsFunc(value, func(r rune) bool {
			return r == ',' || r == '\n'
		}) {
			file = strings.TrimSpace(file)
			if file != "" {
				out = append(out, file)
			}
		}
	}
	return out
}
