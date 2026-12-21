package tools

import (
	"github.com/yanulabs/goray/internal/index"
	"github.com/yanulabs/goray/internal/layering"
	"github.com/yanulabs/goray/internal/mcp"
	"github.com/yanulabs/goray/internal/render"
)

func (t *toolset) architectureRules() mcp.Tool {
	return mcp.Tool{
		Name:        "get_architecture_rules",
		Annotations: readOnlyAnnotations(),
		Description: "Evaluate declarative architecture layering rules from .goray.yml (or .goray.json): named layers (package/module globs), deny/allow dependency edges, and optional rejection of production imports of test-only packages. Returns the validated rules and every current violation with exact importing file:line. Pass config to select another file; relative paths resolve against the project root. Invalid rules return architecture_rules_failed.",
		InputSchema: object(map[string]any{
			"config": propString("Optional config path relative to the project root (default: search .goray.yml, then .goray.json, from the root upward)"),
			"format": propEnum("Output format (default: markdown)", "markdown", "json"),
		}),
		Run: t.indexed(func(_ *toolset, idx *index.Index, args map[string]any) (string, bool) {
			format := strArg(args, "format", "markdown")
			cfg, configPath, configured, err := layering.Load(idx.RootDir, strArg(args, "config", ""))
			if err != nil {
				return rulesError("invalid architecture rules config", err), true
			}
			analyzer, err := layering.New(cfg, configPath, configured)
			if err != nil {
				return rulesError("invalid architecture rules config", err), true
			}
			report, err := analyzer.Evaluate(idx, true)
			if err != nil {
				return rulesError("architecture rules evaluation failed", err), true
			}
			if format == "json" {
				return render.JSON(report), false
			}
			if format != "markdown" {
				return "unsupported format: " + format, true
			}
			return layering.Markdown(report), false
		}),
	}
}

func rulesError(kind string, err error) string {
	return render.JSON(map[string]any{
		"error":   "architecture_rules_failed",
		"kind":    kind,
		"message": err.Error(),
	})
}
