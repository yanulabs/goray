package tools

import (
	"context"
	"encoding/json"
	"reflect"
	"testing"

	"github.com/yanulabs/goray/internal/mcp"
	"github.com/yanulabs/goray/internal/render"
)

func toolByName(t *testing.T, list []mcp.Tool, name string) mcp.Tool {
	t.Helper()
	for _, tool := range list {
		if tool.Name == name {
			return tool
		}
	}
	t.Fatalf("tool %q is not registered", name)
	return mcp.Tool{}
}

func toolNames(list []mcp.Tool) []string {
	names := make([]string, len(list))
	for i, tool := range list {
		names[i] = tool.Name
	}
	return names
}

func TestPolicyReadOnlyFiltersAndReportsRestrictions(t *testing.T) {
	list := NewWithPolicy(fakeIndexer{}, render.NewRegistry(), nil,
		&fakeSwitcher{project: Project{Indexer: fakeIndexer{}}},
		Policy{ReadOnly: true, AllowedRoots: []string{"/tmp/allowed"}})

	names := make(map[string]bool)
	for _, name := range toolNames(list) {
		names[name] = true
	}
	for _, name := range ReadOnlyTools() {
		if names[name] {
			t.Fatalf("read-only registry still contains %q", name)
		}
	}
	if names["switch_project"] {
		t.Fatal("read-only registry still contains switch_project")
	}
	if len(list) != 28 {
		t.Fatalf("tools = %d, want 28", len(list))
	}

	info := toolByName(t, list, "project_info")
	text, failed := info.Run(context.Background(), nil)
	if failed {
		t.Fatalf("project_info failed: %s", text)
	}
	var payload struct {
		Tools         int      `json:"tools"`
		ReadOnly      bool     `json:"read_only"`
		EnabledTools  []string `json:"enabled_tools"`
		DisabledTools []string `json:"disabled_tools"`
		AllowedRoots  []string `json:"allowed_roots"`
	}
	if err := json.Unmarshal([]byte(text), &payload); err != nil {
		t.Fatal(err)
	}
	if !payload.ReadOnly || payload.Tools != len(list) {
		t.Fatalf("project_info = %+v", payload)
	}
	if len(payload.EnabledTools) != 0 {
		t.Fatalf("enabled_tools = %v, want omitted for a denylist policy", payload.EnabledTools)
	}
	if !reflect.DeepEqual(payload.AllowedRoots, []string{"/tmp/allowed"}) {
		t.Fatalf("allowed_roots = %v", payload.AllowedRoots)
	}
	for _, name := range ReadOnlyTools() {
		if !containsString(payload.DisabledTools, name) {
			t.Fatalf("disabled_tools = %v, missing %q", payload.DisabledTools, name)
		}
	}
}

func TestPolicyToolAllowlistAndDenylist(t *testing.T) {
	allow := NewWithPolicy(fakeIndexer{}, render.NewRegistry(), nil,
		&fakeSwitcher{project: Project{Indexer: fakeIndexer{}}},
		Policy{EnabledTools: []string{"project_info", "lookup_symbol"}})
	if got := toolNames(allow); !reflect.DeepEqual(got, []string{"project_info", "lookup_symbol"}) {
		t.Fatalf("allowlist = %v", got)
	}
	text, failed := toolByName(t, allow, "project_info").Run(context.Background(), nil)
	if failed {
		t.Fatalf("project_info failed: %s", text)
	}
	var payload struct {
		EnabledTools  []string `json:"enabled_tools"`
		DisabledTools []string `json:"disabled_tools"`
	}
	if err := json.Unmarshal([]byte(text), &payload); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(payload.EnabledTools, []string{"project_info", "lookup_symbol"}) {
		t.Fatalf("enabled_tools = %v", payload.EnabledTools)
	}
	if !containsString(payload.DisabledTools, "run_tests") || !containsString(payload.DisabledTools, "switch_project") {
		t.Fatalf("disabled_tools = %v", payload.DisabledTools)
	}

	deny := NewWithPolicy(fakeIndexer{}, render.NewRegistry(), nil, nil,
		Policy{DisabledTools: []string{"run_tests"}})
	if got := toolNames(deny); containsString(got, "run_tests") {
		t.Fatalf("denylist still registered run_tests: %v", got)
	}
	if len(deny) != len(NewWithPolicy(fakeIndexer{}, render.NewRegistry(), nil, nil, Policy{}))-1 {
		t.Fatalf("denylist tools = %d", len(deny))
	}
}

func TestPolicyReadOnlyComposesWithAllowlist(t *testing.T) {
	list := NewWithPolicy(fakeIndexer{}, render.NewRegistry(), nil, nil,
		Policy{ReadOnly: true, EnabledTools: []string{"project_info", "get_dead_code", "reindex"}})
	if got := toolNames(list); !reflect.DeepEqual(got, []string{"project_info", "get_dead_code"}) {
		t.Fatalf("read-only allowlist = %v", got)
	}
}

func TestKnownAndDisabledToolNames(t *testing.T) {
	known := KnownToolNames()
	if len(known) != 33 || !containsString(known, "switch_project") {
		t.Fatalf("known tools = %v", known)
	}
	registered := NewWithPolicy(fakeIndexer{}, render.NewRegistry(), nil, nil, Policy{})
	disabled := DisabledToolNames(registered)
	if !reflect.DeepEqual(disabled, []string{"switch_project"}) {
		t.Fatalf("disabled = %v", disabled)
	}
	readOnly := NewWithPolicy(fakeIndexer{}, render.NewRegistry(), nil, nil, Policy{ReadOnly: true})
	disabled = DisabledToolNames(readOnly)
	for _, name := range ReadOnlyTools() {
		if !containsString(disabled, name) {
			t.Fatalf("disabled = %v, missing %q", disabled, name)
		}
	}
}

func TestPolicyDefaultsLeaveProjectInfoUnrestricted(t *testing.T) {
	text, failed := toolByName(t, NewWithPolicy(fakeIndexer{}, render.NewRegistry(), nil, nil, Policy{}), "project_info").Run(context.Background(), nil)
	if failed {
		t.Fatalf("project_info failed: %s", text)
	}
	var payload map[string]any
	if err := json.Unmarshal([]byte(text), &payload); err != nil {
		t.Fatal(err)
	}
	if payload["read_only"] != false {
		t.Fatalf("read_only = %v", payload["read_only"])
	}
	for _, key := range []string{"enabled_tools", "disabled_tools", "allowed_roots"} {
		if _, exists := payload[key]; exists {
			t.Fatalf("default project_info contains %q: %v", key, payload[key])
		}
	}
}

func containsString(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}
