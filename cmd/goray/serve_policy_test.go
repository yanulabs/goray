package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/yanulabs/goray/internal/tools"
)

func TestParseServePolicyDefaults(t *testing.T) {
	t.Setenv("GORAY_READ_ONLY", "")
	opts, err := parseServeArgs(nil)
	if err != nil {
		t.Fatal(err)
	}
	if opts.readOnly || len(opts.enableTools) != 0 || len(opts.disableTools) != 0 || len(opts.allowedRoots) != 0 {
		t.Fatalf("default policy = %+v", opts)
	}
}

func TestParseServePolicyFlags(t *testing.T) {
	allowed := canonicalTestRoot(t, t.TempDir())
	opts, err := parseServeArgs([]string{
		"--read-only",
		"--enable-tools", "project_info lookup_symbol,get_dead_code",
		"--allowed-roots", allowed,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !opts.readOnly {
		t.Fatal("--read-only was not parsed")
	}
	if got := strings.Join(opts.enableTools, ","); got != "project_info,lookup_symbol,get_dead_code" {
		t.Fatalf("enable tools = %v", opts.enableTools)
	}
	if len(opts.allowedRoots) != 1 || opts.allowedRoots[0] != allowed {
		t.Fatalf("allowed roots = %v, want %s", opts.allowedRoots, allowed)
	}

	opts, err = parseServeArgs([]string{"--disable-tools", "run_tests,run_lint"})
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(opts.disableTools, ","); got != "run_tests,run_lint" {
		t.Fatalf("disable tools = %v", opts.disableTools)
	}

	t.Setenv("GORAY_READ_ONLY", "true")
	opts, err = parseServeArgs(nil)
	if err != nil {
		t.Fatal(err)
	}
	if !opts.readOnly {
		t.Fatal("GORAY_READ_ONLY was not honored")
	}

	opts, err = parseServeArgs([]string{"--run-tests-max-timeout", "900"})
	if err != nil {
		t.Fatal(err)
	}
	if opts.runTestsMaxTimeout != 900 {
		t.Fatalf("run tests max timeout = %d, want 900", opts.runTestsMaxTimeout)
	}

	t.Setenv("GORAY_RUN_TESTS_MAX_TIMEOUT", "77")
	opts, err = parseServeArgs(nil)
	if err != nil {
		t.Fatal(err)
	}
	if opts.runTestsMaxTimeout != 77 {
		t.Fatalf("env run tests max timeout = %d, want 77", opts.runTestsMaxTimeout)
	}

	t.Setenv("GORAY_GOOS", "")
	t.Setenv("GORAY_GOARCH", "")
	opts, err = parseServeArgs([]string{"--goos", "windows", "--goarch=arm64"})
	if err != nil {
		t.Fatal(err)
	}
	if opts.goos != "windows" || opts.goarch != "arm64" {
		t.Fatalf("target = %s/%s, want windows/arm64", opts.goos, opts.goarch)
	}

	t.Setenv("GORAY_GOOS", "linux")
	t.Setenv("GORAY_GOARCH", "amd64")
	opts, err = parseServeArgs(nil)
	if err != nil {
		t.Fatal(err)
	}
	if opts.goos != "linux" || opts.goarch != "amd64" {
		t.Fatalf("env target = %s/%s, want linux/amd64", opts.goos, opts.goarch)
	}
}

func TestParseServePolicyCanonicalizesAllowedRoots(t *testing.T) {
	realDir := t.TempDir()
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(realDir, link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	opts, err := parseServeArgs([]string{"--allowed-roots", link + "," + link})
	if err != nil {
		t.Fatal(err)
	}
	if len(opts.allowedRoots) != 1 {
		t.Fatalf("allowed roots = %v, want one canonical entry", opts.allowedRoots)
	}
	want := canonicalTestRoot(t, realDir)
	if opts.allowedRoots[0] != want {
		t.Fatalf("allowed root = %q, want %q", opts.allowedRoots[0], want)
	}
}

func TestParseServePolicyRejections(t *testing.T) {
	file := filepath.Join(t.TempDir(), "file.txt")
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name string
		args []string
		want string
	}{
		{"enable and disable", []string{"--enable-tools", "project_info", "--disable-tools", "run_tests"}, "mutually exclusive"},
		{"unknown enable", []string{"--enable-tools", "project_info,nope"}, "unknown tool"},
		{"unknown disable", []string{"--disable-tools", "nope"}, "unknown tool"},
		{"read-only enable executing", []string{"--read-only", "--enable-tools", "run_tests"}, "--read-only cannot enable"},
		{"read-only enable switch", []string{"--read-only", "--enable-tools", "switch_project"}, "--read-only cannot enable"},
		{"negative run tests timeout", []string{"--run-tests-max-timeout=-5"}, "--run-tests-max-timeout must not be negative"},
		{"missing root", []string{"--allowed-roots", filepath.Join(t.TempDir(), "missing")}, "--allowed-roots"},
		{"file root", []string{"--allowed-roots", file}, "not a directory"},
	} {
		t.Run(test.name, func(t *testing.T) {
			_, err := parseServeArgs(test.args)
			if err == nil {
				t.Fatal("parseServeArgs succeeded")
			}
			var usage *usageError
			if !errors.As(err, &usage) {
				t.Fatalf("error = %T %v, want usage error", err, err)
			}
			if !strings.Contains(err.Error(), test.want) {
				t.Fatalf("error = %q, want substring %q", err, test.want)
			}
		})
	}

	var stdout, stderr syncBuffer
	code := runCLI([]string{"serve", "--disable-tools", "not-a-tool"}, &stdout, &stderr, nil)
	if code != 2 {
		t.Fatalf("exit code = %d, want 2 (stderr=%s)", code, stderr.String())
	}
	if !strings.Contains(stderr.String(), "available tools:") {
		t.Fatalf("stderr = %q", stderr.String())
	}
}

func TestServePolicyAllowsRootsAndRejectsOthers(t *testing.T) {
	allowedParent := canonicalTestRoot(t, t.TempDir())
	first := filepath.Join(allowedParent, "First")
	writeTestModule(t, first, "example.com/first")
	writeTestFile(t, filepath.Join(first, "first.go"), "package first\n\nfunc Value() int { return 1 }\n")
	second := filepath.Join(allowedParent, "Second")
	writeTestModule(t, second, "example.com/second")
	writeTestFile(t, filepath.Join(second, "second.go"), "package second\n\nfunc Value() int { return 2 }\n")
	outside := filepath.Join(t.TempDir(), "Outside")
	writeTestModule(t, outside, "example.com/outside")
	writeTestFile(t, filepath.Join(outside, "outside.go"), "package outside\n\nfunc Value() int { return 3 }\n")

	opts := serveOptions{
		path: first, dbPath: ":memory:", logLevel: "off", port: 0, noWatch: true,
		allowedRoots: []string{allowedParent},
	}
	projects, err := newServeProjects(context.Background(), opts, nil, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(projects.Close)
	active := projects.Current()

	project, release, err := projects.ResolveProject(context.Background(), second, false)
	if err != nil {
		t.Fatal(err)
	}
	if root := project.Indexer.Root(); root != canonicalTestRoot(t, second) {
		t.Fatalf("inside root = %q", root)
	}
	release()
	if projects.Current() != active {
		t.Fatal("root override changed the active project")
	}

	_, _, err = projects.ResolveProject(context.Background(), outside, false)
	if err == nil || !strings.Contains(err.Error(), "outside --allowed-roots") {
		t.Fatalf("outside resolve error = %v", err)
	}
	if _, err := projects.SwitchProject(context.Background(), outside, false); err == nil ||
		!strings.Contains(err.Error(), "outside --allowed-roots") {
		t.Fatalf("outside switch error = %v", err)
	}
	if projects.Current() != active {
		t.Fatal("rejected switch changed the active project")
	}

	switched, err := projects.SwitchProject(context.Background(), second, false)
	if err != nil {
		t.Fatal(err)
	}
	if root := switched.Indexer.Root(); root != canonicalTestRoot(t, second) {
		t.Fatalf("switched root = %q", root)
	}

	link := filepath.Join(allowedParent, "linked-outside")
	if err := os.Symlink(outside, link); err == nil {
		if _, _, err := projects.ResolveProject(context.Background(), link, false); err == nil ||
			!strings.Contains(err.Error(), "outside --allowed-roots") {
			t.Fatalf("symlink outside error = %v", err)
		}
	}

	if _, err := newServeProjects(context.Background(), serveOptions{
		path: outside, dbPath: ":memory:", logLevel: "off", port: 0, noWatch: true,
		allowedRoots: []string{allowedParent},
	}, nil, slog.New(slog.DiscardHandler)); err == nil || !strings.Contains(err.Error(), "outside --allowed-roots") {
		t.Fatalf("initial outside root error = %v", err)
	}
}

func TestReportSwitchEnforcesAllowedRoots(t *testing.T) {
	allowedParent := canonicalTestRoot(t, t.TempDir())
	first := filepath.Join(allowedParent, "First")
	writeTestModule(t, first, "example.com/first")
	writeTestFile(t, filepath.Join(first, "first.go"), "package first\n\nfunc Value() int { return 1 }\n")
	second := filepath.Join(allowedParent, "Second")
	writeTestModule(t, second, "example.com/second")
	writeTestFile(t, filepath.Join(second, "second.go"), "package second\n\nfunc Value() int { return 2 }\n")
	outside := filepath.Join(t.TempDir(), "Outside")
	writeTestModule(t, outside, "example.com/outside")
	writeTestFile(t, filepath.Join(outside, "outside.go"), "package outside\n\nfunc Value() int { return 3 }\n")

	projects, err := newServeProjects(context.Background(), serveOptions{
		path: first, dbPath: ":memory:", logLevel: "off", port: 0, noWatch: true,
		allowedRoots: []string{allowedParent},
	}, nil, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(projects.Close)
	handler := reportHandlerFromSource(projects, slog.New(slog.DiscardHandler), reportHandlerOptions{switchEnabled: true})
	post := func(root string) *httptest.ResponseRecorder {
		body, err := json.Marshal(projectSwitchRequest{RootDir: root})
		if err != nil {
			t.Fatal(err)
		}
		request := httptest.NewRequest(http.MethodPost, "/api/project/switch", bytes.NewReader(body))
		request.Header.Set("Content-Type", "application/json")
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, request)
		return recorder
	}

	before := projects.Current()
	recorder := post(outside)
	if recorder.Code != http.StatusBadRequest {
		t.Fatalf("outside status = %d body=%s", recorder.Code, recorder.Body.String())
	}
	if !strings.Contains(recorder.Body.String(), "outside --allowed-roots") {
		t.Fatalf("outside body = %s", recorder.Body.String())
	}
	if projects.Current() != before {
		t.Fatal("rejected report switch changed the active project")
	}

	recorder = post(second)
	if recorder.Code != http.StatusOK {
		t.Fatalf("inside status = %d body=%s", recorder.Code, recorder.Body.String())
	}
	state := decodeProjectState(t, recorder)
	if state.RootDir != canonicalTestRoot(t, second) {
		t.Fatalf("switched root = %q", state.RootDir)
	}
}

func TestServeContextAppliesReadOnlyAndAllowedRoots(t *testing.T) {
	allowedParent := canonicalTestRoot(t, t.TempDir())
	first := filepath.Join(allowedParent, "First")
	writeTestModule(t, first, "example.com/first")
	writeTestFile(t, filepath.Join(first, "first.go"), "package first\n\nfunc Value() int { return 1 }\n")
	outside := filepath.Join(t.TempDir(), "Outside")
	writeTestModule(t, outside, "example.com/outside")
	writeTestFile(t, filepath.Join(outside, "outside.go"), "package outside\n\nfunc Value() int { return 3 }\n")

	outsideJSON, err := json.Marshal(outside)
	if err != nil {
		t.Fatal(err)
	}
	input := strings.Join([]string{
		`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"run_tests","arguments":{}}}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"switch_project","arguments":{"root_dir":` + string(outsideJSON) + `}}}`,
		`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"get_codebase_map","arguments":{"root_dir":` + string(outsideJSON) + `}}}`,
		`{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"project_info","arguments":{}}}`,
		`{"jsonrpc":"2.0","id":6,"method":"shutdown"}`,
	}, "\n") + "\n"

	var stdout, stderr syncBuffer
	opts := serveOptions{
		path: first, dbPath: ":memory:", logLevel: "off", port: 0, noWatch: true,
		readOnly: true, allowedRoots: []string{allowedParent},
	}
	if err := serveContext(context.Background(), opts, strings.NewReader(input), &stdout, &stderr, nil); err != nil {
		t.Fatalf("serveContext = %v\nstderr:\n%s", err, stderr.String())
	}
	responses := decodeMCPResponses(t, stdout.String())

	list := resultMap(t, responses["1"])
	registered := make(map[string]bool)
	for _, entry := range list["tools"].([]any) {
		registered[entry.(map[string]any)["name"].(string)] = true
	}
	for _, name := range tools.ReadOnlyTools() {
		if registered[name] {
			t.Fatalf("read-only tools/list contains %q", name)
		}
	}
	if len(registered) != 28 {
		t.Fatalf("tools = %d, want 28", len(registered))
	}

	for _, id := range []string{"2", "3"} {
		if _, ok := responses[id]["result"]; !ok {
			t.Fatalf("response %s = %v\nstdout:\n%s", id, responses[id], stdout.String())
		}
		text, failed := resultText(t, responses[id])
		if !failed || !strings.Contains(text, "disabled by server policy") {
			t.Fatalf("response %s = %q failed=%v", id, text, failed)
		}
	}
	text, failed := resultText(t, responses["4"])
	if !failed || !strings.Contains(text, "outside --allowed-roots") {
		t.Fatalf("root_dir outside = %q failed=%v", text, failed)
	}
	text, failed = resultText(t, responses["5"])
	if failed {
		t.Fatalf("project_info failed: %s", text)
	}
	var info struct {
		ReadOnly      bool     `json:"read_only"`
		EnabledTools  []string `json:"enabled_tools"`
		DisabledTools []string `json:"disabled_tools"`
		AllowedRoots  []string `json:"allowed_roots"`
	}
	if err := json.Unmarshal([]byte(text), &info); err != nil {
		t.Fatal(err)
	}
	if !info.ReadOnly || len(info.EnabledTools) != 0 {
		t.Fatalf("project_info policy = %+v", info)
	}
	for _, name := range tools.ReadOnlyTools() {
		if !containsString(info.DisabledTools, name) {
			t.Fatalf("disabled_tools = %v, missing %q", info.DisabledTools, name)
		}
	}
	if len(info.AllowedRoots) != 1 || info.AllowedRoots[0] != allowedParent {
		t.Fatalf("allowed_roots = %v, want %s", info.AllowedRoots, allowedParent)
	}
}

func decodeMCPResponses(t *testing.T, output string) map[string]map[string]any {
	t.Helper()
	out := make(map[string]map[string]any)
	for _, line := range strings.Split(strings.TrimSpace(output), "\n") {
		if line == "" {
			continue
		}
		var raw map[string]json.RawMessage
		if err := json.Unmarshal([]byte(line), &raw); err != nil {
			t.Fatalf("decode response %q: %v", line, err)
		}
		id := strings.Trim(string(raw["id"]), `"`)
		var response map[string]any
		if err := json.Unmarshal([]byte(line), &response); err != nil {
			t.Fatalf("decode response %q: %v", line, err)
		}
		out[id] = response
	}
	return out
}

func resultMap(t *testing.T, response map[string]any) map[string]any {
	t.Helper()
	result, ok := response["result"].(map[string]any)
	if !ok {
		t.Fatalf("response has no result: %v", response)
	}
	return result
}

func resultText(t *testing.T, response map[string]any) (string, bool) {
	t.Helper()
	result := resultMap(t, response)
	failed, _ := result["isError"].(bool)
	content, ok := result["content"].([]any)
	if !ok || len(content) == 0 {
		t.Fatalf("response has no content: %v", result)
	}
	text, ok := content[0].(map[string]any)["text"].(string)
	if !ok {
		t.Fatalf("content text = %T", content[0])
	}
	return text, failed
}

func containsString(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}
