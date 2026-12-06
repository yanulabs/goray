package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"
)

func TestServeContextSwitchProject(t *testing.T) {
	first, _, _ := newTestModule(t)
	second := filepath.Join(t.TempDir(), "Second Repo")
	writeTestModule(t, second, "example.com/second")
	writeTestFile(t, filepath.Join(second, "second.go"), "package second\n\nfunc Value() int { return 2 }\n")
	wantRoot := canonicalTestRoot(t, second)

	inputReader, inputWriter := io.Pipe()
	outputReader, outputWriter := io.Pipe()
	var stderr bytes.Buffer
	opts := serveOptions{
		path: first, dbPath: ":memory:", logLevel: "off", port: 0, noWatch: true,
	}
	done := make(chan error, 1)
	go func() {
		done <- serveContext(context.Background(), opts, inputReader, outputWriter, &stderr, nil)
	}()
	t.Cleanup(func() {
		_ = inputWriter.Close()
		_ = outputReader.Close()
	})

	scanner := bufio.NewScanner(outputReader)
	send := func(id int, name string, args map[string]any) {
		t.Helper()
		request := map[string]any{
			"jsonrpc": "2.0", "id": id, "method": "tools/call",
			"params": map[string]any{"name": name, "arguments": args},
		}
		body, err := json.Marshal(request)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := inputWriter.Write(append(body, '\n')); err != nil {
			t.Fatal(err)
		}
	}
	receive := func() map[string]any {
		t.Helper()
		if !scanner.Scan() {
			t.Fatalf("no response: %v\nstderr:\n%s", scanner.Err(), stderr.String())
		}
		var response map[string]any
		if err := json.Unmarshal(scanner.Bytes(), &response); err != nil {
			t.Fatalf("decode response %q: %v", scanner.Text(), err)
		}
		return response
	}

	send(1, "switch_project", map[string]any{"root_dir": second})
	switched := decodeToolResult(t, receive())
	if switched["root_dir"] != wantRoot {
		t.Fatalf("switch root = %v, want %s", switched["root_dir"], wantRoot)
	}
	if switched["status"] != "switched" {
		t.Fatalf("switch status = %v", switched["status"])
	}

	// get_codebase_map waits for the initial build, so the following
	// project_info observes a fully populated status for the new root.
	send(2, "get_codebase_map", map[string]any{"format": "json"})
	_ = decodeToolResult(t, receive())

	send(3, "project_info", nil)
	info := decodeToolResult(t, receive())
	if info["root_dir"] != wantRoot {
		t.Fatalf("project_info root = %v, want %s", info["root_dir"], wantRoot)
	}
	if info["module_path"] != "example.com/second" {
		t.Fatalf("module_path = %v", info["module_path"])
	}

	if _, err := inputWriter.Write([]byte(`{"jsonrpc":"2.0","id":4,"method":"shutdown"}` + "\n")); err != nil {
		t.Fatal(err)
	}
	_ = receive()
	if err := <-done; err != nil {
		t.Fatalf("serveContext = %v\nstderr:\n%s", err, stderr.String())
	}
}

func TestSwitchProjectRejectsPinnedDatabaseFile(t *testing.T) {
	first, _, _ := newTestModule(t)
	second := filepath.Join(t.TempDir(), "Second")
	writeTestModule(t, second, "example.com/second")
	opts := serveOptions{
		path: first, dbPath: filepath.Join(t.TempDir(), "fixed.db"),
		logLevel: "off", port: 0, noWatch: true,
	}
	logger := slog.New(slog.DiscardHandler)
	projects, err := newServeProjects(context.Background(), opts, nil, logger)
	if err != nil {
		t.Fatal(err)
	}
	defer projects.Close()

	_, err = projects.SwitchProject(context.Background(), second, false)
	if err == nil || !strings.Contains(err.Error(), "pins a single database file") {
		t.Fatalf("SwitchProject error = %v", err)
	}
}

func decodeToolResult(t *testing.T, response map[string]any) map[string]any {
	t.Helper()
	result, ok := response["result"].(map[string]any)
	if !ok {
		t.Fatalf("response has no result: %v", response)
	}
	if failed, _ := result["isError"].(bool); failed {
		t.Fatalf("tool failed: %v", result)
	}
	content, ok := result["content"].([]any)
	if !ok || len(content) == 0 {
		t.Fatalf("response has no content: %v", result)
	}
	first, ok := content[0].(map[string]any)
	if !ok {
		t.Fatalf("content item = %T", content[0])
	}
	text, ok := first["text"].(string)
	if !ok {
		t.Fatalf("content text = %T", first["text"])
	}
	var payload map[string]any
	if err := json.Unmarshal([]byte(text), &payload); err != nil {
		t.Fatalf("decode tool payload %q: %v", text, err)
	}
	return payload
}

func canonicalTestRoot(t *testing.T, path string) string {
	t.Helper()
	abs, err := filepath.Abs(path)
	if err != nil {
		t.Fatal(err)
	}
	resolved, err := filepath.EvalSymlinks(abs)
	if err != nil {
		t.Fatal(err)
	}
	return resolved
}
