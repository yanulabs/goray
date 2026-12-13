package tools

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/yanulabs/goray/internal/index"
	"github.com/yanulabs/goray/internal/mcp"
	"github.com/yanulabs/goray/internal/render"
)

type fakeSwitcher struct {
	project   Project
	projects  map[string]Project
	err       error
	path      string
	workspace bool
	releases  int
}

func (f *fakeSwitcher) SwitchProject(_ context.Context, path string, workspace bool) (Project, error) {
	f.path = path
	f.workspace = workspace
	if f.err != nil {
		return Project{}, f.err
	}
	return f.project, nil
}

func (f *fakeSwitcher) ResolveProject(_ context.Context, path string, workspace bool) (Project, func(), error) {
	f.path = path
	f.workspace = workspace
	if f.err != nil {
		return Project{}, nil, f.err
	}
	project, ok := f.projects[path]
	if f.projects != nil && !ok {
		return Project{}, nil, errors.New("unknown root: " + path)
	}
	if f.projects == nil {
		project = f.project
	}
	return project, func() { f.releases++ }, nil
}

func switchTool(t *testing.T, list []mcp.Tool) mcp.Tool {
	t.Helper()
	for _, tool := range list {
		if tool.Name == "switch_project" {
			return tool
		}
	}
	t.Fatal("switch_project is not registered")
	return mcp.Tool{}
}

func TestSwitchProjectUpdatesActiveProject(t *testing.T) {
	nextRoot := "/tmp/goray-next"
	switcher := &fakeSwitcher{project: Project{
		Indexer: staticIndexer{
			idx:    &index.Index{RootDir: nextRoot},
			status: index.Status{RootDir: nextRoot, IndexState: index.StateInitializing, Workspace: true},
		},
		Summaries: fakeSummaries{path: "/tmp/work.db", summaryPath: "/tmp/summary.db"},
	}}
	list := NewWithPolicy(fakeIndexer{}, render.NewRegistry(), fakeSummaries{path: "/tmp/old.db"}, switcher, Policy{})
	if len(list) != 32 {
		t.Fatalf("tools = %d, want 32", len(list))
	}

	tool := switchTool(t, list)
	text, failed := tool.Run(context.Background(), map[string]any{"root_dir": nextRoot, "workspace": true})
	if failed {
		t.Fatalf("switch_project failed: %s", text)
	}
	if switcher.path != nextRoot || !switcher.workspace {
		t.Fatalf("switch arguments = %q workspace=%v", switcher.path, switcher.workspace)
	}
	var switched struct {
		Status          string `json:"status"`
		RootDir         string `json:"root_dir"`
		PreviousRootDir string `json:"previous_root_dir"`
		IndexState      string `json:"index_state"`
		DBPath          string `json:"db_path"`
		SummaryDBPath   string `json:"summary_db_path"`
	}
	if err := json.Unmarshal([]byte(text), &switched); err != nil {
		t.Fatal(err)
	}
	if switched.Status != "switched" || switched.RootDir != nextRoot || switched.PreviousRootDir != "." {
		t.Fatalf("switch payload = %+v", switched)
	}
	if switched.IndexState != string(index.StateInitializing) {
		t.Fatalf("index_state = %q", switched.IndexState)
	}
	if switched.DBPath != "/tmp/work.db" || switched.SummaryDBPath != "/tmp/summary.db" {
		t.Fatalf("db paths = %q %q", switched.DBPath, switched.SummaryDBPath)
	}

	info := list[0]
	text, failed = info.Run(context.Background(), nil)
	if failed {
		t.Fatalf("project_info failed: %s", text)
	}
	var payload struct {
		RootDir string `json:"root_dir"`
		DBPath  string `json:"db_path"`
	}
	if err := json.Unmarshal([]byte(text), &payload); err != nil {
		t.Fatal(err)
	}
	if payload.RootDir != nextRoot || payload.DBPath != "/tmp/work.db" {
		t.Fatalf("project_info after switch = %+v", payload)
	}
}

func TestSwitchProjectFailureKeepsPreviousProject(t *testing.T) {
	switcher := &fakeSwitcher{err: errors.New("invalid root")}
	list := NewWithPolicy(fakeIndexer{}, render.NewRegistry(), fakeSummaries{path: "/tmp/old.db"}, switcher, Policy{})
	tool := switchTool(t, list)

	text, failed := tool.Run(context.Background(), map[string]any{"root_dir": "/tmp/missing"})
	if !failed {
		t.Fatalf("switch_project should fail: %s", text)
	}

	text, failed = list[0].Run(context.Background(), nil)
	if failed {
		t.Fatalf("project_info failed: %s", text)
	}
	var payload struct {
		RootDir string `json:"root_dir"`
		DBPath  string `json:"db_path"`
	}
	if err := json.Unmarshal([]byte(text), &payload); err != nil {
		t.Fatal(err)
	}
	if payload.RootDir != "." || payload.DBPath != "/tmp/old.db" {
		t.Fatalf("project changed after failed switch: %+v", payload)
	}
}

func TestRootOverrideRoutesCallAndKeepsDefault(t *testing.T) {
	altRoot := "/tmp/goray-alt"
	alt := staticIndexer{
		idx:    &index.Index{RootDir: altRoot},
		status: index.Status{RootDir: altRoot},
	}
	switcher := &fakeSwitcher{projects: map[string]Project{
		altRoot: {Indexer: alt, Summaries: fakeSummaries{path: "/tmp/alt.db"}},
	}}
	list := NewWithPolicy(fakeIndexer{}, render.NewRegistry(), fakeSummaries{path: "/tmp/default.db"}, switcher, Policy{})
	info := list[0]
	properties, _ := info.InputSchema["properties"].(map[string]any)
	if _, ok := properties["root_dir"]; !ok {
		t.Fatal("project_info schema is missing root_dir")
	}

	text, failed := info.Run(context.Background(), map[string]any{"root_dir": altRoot})
	if failed {
		t.Fatalf("project_info override failed: %s", text)
	}
	var payload struct {
		RootDir string `json:"root_dir"`
		DBPath  string `json:"db_path"`
	}
	if err := json.Unmarshal([]byte(text), &payload); err != nil {
		t.Fatal(err)
	}
	if payload.RootDir != altRoot || payload.DBPath != "/tmp/alt.db" {
		t.Fatalf("override payload = %+v", payload)
	}
	if switcher.path != altRoot || switcher.releases != 1 {
		t.Fatalf("resolver = %q releases=%d", switcher.path, switcher.releases)
	}

	text, failed = info.Run(context.Background(), nil)
	if failed {
		t.Fatalf("default project_info failed: %s", text)
	}
	if err := json.Unmarshal([]byte(text), &payload); err != nil {
		t.Fatal(err)
	}
	if payload.RootDir != "." || payload.DBPath != "/tmp/default.db" {
		t.Fatalf("default project changed: %+v", payload)
	}
	if switcher.releases != 1 {
		t.Fatalf("default call released an override: %d", switcher.releases)
	}
}

func TestWorkspaceOnlyOverrideTargetsActiveRoot(t *testing.T) {
	switcher := &fakeSwitcher{projects: map[string]Project{
		"": {Indexer: staticIndexer{idx: &index.Index{RootDir: "."}}, Summaries: fakeSummaries{path: "/tmp/workspace.db"}},
	}}
	list := NewWithPolicy(fakeIndexer{}, render.NewRegistry(), fakeSummaries{path: "/tmp/default.db"}, switcher, Policy{})

	text, failed := list[0].Run(context.Background(), map[string]any{"workspace": true})
	if failed {
		t.Fatalf("workspace override failed: %s", text)
	}
	if switcher.path != "" || !switcher.workspace {
		t.Fatalf("resolver path=%q workspace=%v", switcher.path, switcher.workspace)
	}
	if switcher.releases != 1 {
		t.Fatalf("releases = %d", switcher.releases)
	}
}
