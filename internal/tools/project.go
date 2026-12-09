package tools

import (
	"context"

	"github.com/yanulabs/goray/internal/mcp"
	"github.com/yanulabs/goray/internal/render"
)

func (t *toolset) switchProject() mcp.Tool {
	return mcp.Tool{
		Name:        "switch_project",
		Annotations: mutatingAnnotations(),
		Description: "Switch the active project root for this server. Opens the target module or go.work workspace, starts indexing in the background, and points every subsequent tool call and the local report UI at the new root.",
		Exclusive:   true,
		InputSchema: object(map[string]any{
			"root_dir":  propString("Project path to activate: a module directory, a subdirectory inside it, or a go.work root. Absolute paths are recommended."),
			"workspace": propBool("Index every module in the active go.work instead of a single module (default: false)"),
		}, "root_dir"),
		Run: func(ctx context.Context, args map[string]any) (string, bool) {
			path := strArg(args, "root_dir", "")
			if path == "" {
				return "root_dir is required", true
			}
			if t.switcher == nil {
				return "project switching is unavailable in this server", true
			}
			workspace := boolArg(args, "workspace", false)

			t.mu.Lock()
			defer t.mu.Unlock()

			previous := t.src.Status().RootDir
			project, err := t.switcher.SwitchProject(ctx, path, workspace)
			if err != nil {
				return "switch_project failed: " + err.Error(), true
			}
			t.src = project.Indexer
			t.summaries = project.Summaries

			status := t.src.Status()
			payload := map[string]any{
				"status":            "switched",
				"root_dir":          status.RootDir,
				"previous_root_dir": previous,
				"workspace":         status.Workspace,
				"index_state":       status.IndexState,
				"hint":              "All tools now target this root. Indexing continues in the background; call project_info to check readiness.",
			}
			if t.summaries != nil {
				payload["db_path"] = t.summaries.Path()
				payload["summary_db_path"] = t.summaries.SummaryPath()
			}
			return render.JSON(payload), false
		},
	}
}
