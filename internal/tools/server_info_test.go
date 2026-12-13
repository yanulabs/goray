package tools

import (
	"testing"

	"github.com/yanulabs/goray/internal/index"
	"github.com/yanulabs/goray/internal/render"
)

func TestProjectInfoReportsServerVersionAndRecoveredPanics(t *testing.T) {
	idx := &index.Index{
		RootDir:         "/repo",
		RecoveredPanics: []index.RecoveredPanic{{Site: "safeImplements", Target: "bool", Panic: "boom"}},
	}
	src := staticIndexer{
		idx:    idx,
		status: index.Status{IndexState: index.StateReady, Ready: true, RecoveredPanics: idx.RecoveredPanics},
	}
	list := NewWithPolicy(src, render.NewRegistry(), handlerSummaries{}, nil, Policy{
		ServerVersion: "v9.9.9",
		ServerCommit:  "abc1234",
		ServerBuiltAt: "2026-01-01T00:00:00Z",
	})
	payload := decodePayload(t, mustRunTool(t, toolByName(t, list, "project_info"), nil))
	if payload["server_version"] != "v9.9.9" || payload["server_commit"] != "abc1234" || payload["server_built_at"] != "2026-01-01T00:00:00Z" {
		t.Fatalf("server identity = version:%v commit:%v built:%v", payload["server_version"], payload["server_commit"], payload["server_built_at"])
	}
	panics, ok := payload["recovered_panics"].([]any)
	if !ok || len(panics) != 1 {
		t.Fatalf("recovered_panics = %+v", payload["recovered_panics"])
	}
	if panics[0].(map[string]any)["site"] != "safeImplements" {
		t.Fatalf("recovered panic entry = %+v", panics[0])
	}
}

func TestGetDiagnosticsReportsRecoveredPanics(t *testing.T) {
	idx := &index.Index{
		RootDir:  "/repo",
		Packages: map[string]*index.PkgInfo{},
		Symbols:  map[string]*index.Symbol{},
		RecoveredPanics: []index.RecoveredPanic{
			{Site: "typeMethodSet", Target: "int", Panic: "boom"},
		},
	}
	tools := toolMapForIndexer(t, staticIndexer{idx: idx})
	payload := decodePayload(t, mustRunTool(t, tools["get_diagnostics"], nil))
	panics, ok := payload["recovered_panics"].([]any)
	if !ok || len(panics) != 1 || panics[0].(map[string]any)["site"] != "typeMethodSet" {
		t.Fatalf("recovered_panics = %+v", payload["recovered_panics"])
	}
	counts := payload["counts_by_kind"].(map[string]any)
	if counts["panic"] != float64(1) {
		t.Fatalf("counts_by_kind = %+v, want panic=1", counts)
	}

	// A clean build reports an explicit empty list and a zero panic count.
	clean := toolMapForIndexer(t, staticIndexer{idx: &index.Index{RootDir: "/repo"}})
	cleanPayload := decodePayload(t, mustRunTool(t, clean["get_diagnostics"], nil))
	if got := cleanPayload["recovered_panics"].([]any); len(got) != 0 {
		t.Fatalf("clean recovered_panics = %+v, want empty", got)
	}
	if got := cleanPayload["counts_by_kind"].(map[string]any)["panic"]; got != float64(0) {
		t.Fatalf("clean panic count = %v, want 0", got)
	}
	// project_info defaults the server version for policy-less toolsets.
	info := decodePayload(t, mustRunTool(t, clean["project_info"], nil))
	if info["server_version"] != "dev" {
		t.Fatalf("default server_version = %v, want dev", info["server_version"])
	}
	if _, present := info["recovered_panics"]; present {
		t.Fatalf("clean project_info recovered_panics should be omitted, got %v", info["recovered_panics"])
	}
}
