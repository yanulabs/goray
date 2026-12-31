package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	toml "github.com/pelletier/go-toml/v2"

	"github.com/yanulabs/goray/internal/skill"
)

func isolateInstallEnv(t *testing.T) (string, string) {
	t.Helper()
	home := t.TempDir()
	configHome := filepath.Join(home, "config")
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("XDG_CONFIG_HOME", configHome)
	t.Setenv("APPDATA", configHome)
	for _, key := range []string{
		"CLAUDE_CONFIG_DIR", "CODEX_HOME", "OPENCODE_CONFIG",
		"MCP_TARGET", "MCP_SCOPE", "MCP_NAME", "MCP_ARGS", "MCP_CWD",
		"MCP_CONFIG", "MCP_FORMAT", "MCP_BIN",
		"SKILL_TARGET", "SKILL_DIR", "SKILL_MODE", "SKILL_NAME", "GORAY_SKILL_SOURCE",
	} {
		t.Setenv(key, "")
	}
	t.Setenv("PATH", "")
	return home, configHome
}

func testBinPath(t *testing.T) string {
	t.Helper()
	name := "goray"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	return filepath.Join(t.TempDir(), name)
}

func readJSONFile(t *testing.T, path string) map[string]any {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var decoded map[string]any
	if err := json.Unmarshal(data, &decoded); err != nil {
		t.Fatalf("invalid JSON in %s: %v\n%s", path, err, data)
	}
	return decoded
}

func readFileText(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestInstallMCPClaudeLifecycle(t *testing.T) {
	binPath := testBinPath(t)
	home, _ := isolateInstallEnv(t)
	configPath := filepath.Join(home, ".claude.json")
	code, stdout, stderr := runDirect(t, "install", "mcp", "--client", "claude", "--bin", binPath)
	if code != 0 {
		t.Fatalf("install exit=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	if !strings.Contains(stdout, `configured MCP server "goray"`) || !strings.Contains(stdout, configPath) {
		t.Fatalf("install output = %q", stdout)
	}
	data := readJSONFile(t, configPath)
	servers := data["mcpServers"].(map[string]any)
	entry := servers["goray"].(map[string]any)
	if entry["type"] != "stdio" || entry["command"] != binPath {
		t.Fatalf("entry = %v", entry)
	}
	first := readFileText(t, configPath)
	code, _, stderr = runDirect(t, "install", "mcp", "--client", "claude", "--bin", binPath)
	if code != 0 {
		t.Fatalf("second install exit=%d stderr=%q", code, stderr)
	}
	if got := readFileText(t, configPath); got != first {
		t.Fatalf("second install changed file:\n%s\nwant:\n%s", got, first)
	}
	code, stdout, stderr = runDirect(t, "uninstall", "mcp", "--client", "claude")
	if code != 0 || !strings.Contains(stdout, `removed MCP server "goray"`) {
		t.Fatalf("uninstall exit=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	data = readJSONFile(t, configPath)
	if _, ok := data["mcpServers"]; ok {
		t.Fatalf("mcpServers not removed: %v", data)
	}
	code, stdout, stderr = runDirect(t, "uninstall", "mcp", "--client", "claude")
	if code != 0 || !strings.Contains(stdout, "not configured: goray") {
		t.Fatalf("second uninstall exit=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
}

func TestInstallMCPDryRunMatchesWrite(t *testing.T) {
	binPath := testBinPath(t)
	home, _ := isolateInstallEnv(t)
	configPath := filepath.Join(home, ".claude.json")
	code, stdout, stderr := runDirect(t, "install", "mcp", "--client", "claude", "--bin", binPath, "--dry-run")
	if code != 0 {
		t.Fatalf("dry-run exit=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	if !strings.Contains(stdout, "would write "+configPath+":") || !strings.Contains(stdout, `"mcpServers"`) || !strings.Contains(stdout, `"goray"`) {
		t.Fatalf("dry-run output = %q", stdout)
	}
	if _, err := os.Stat(configPath); !os.IsNotExist(err) {
		t.Fatalf("dry-run created %s: %v", configPath, err)
	}
	code, _, stderr = runDirect(t, "install", "mcp", "--client", "claude", "--bin", binPath)
	if code != 0 {
		t.Fatalf("install exit=%d stderr=%q", code, stderr)
	}
	actual := readFileText(t, configPath)
	if !strings.Contains(stdout, actual) {
		t.Fatalf("dry-run output did not contain exact resulting content:\n%s\nwant:\n%s", stdout, actual)
	}
	code, stdout, stderr = runDirect(t, "uninstall", "mcp", "--client", "claude", "--dry-run")
	if code != 0 {
		t.Fatalf("uninstall dry-run exit=%d stderr=%q", code, stderr)
	}
	if !strings.Contains(stdout, "would write "+configPath+":") || !strings.Contains(stdout, "{}\n") {
		t.Fatalf("uninstall dry-run output = %q", stdout)
	}
	if got := readFileText(t, configPath); got != actual {
		t.Fatalf("uninstall dry-run modified file: %q", got)
	}
}

func TestInstallMCPProjectOpenCode(t *testing.T) {
	binPath := testBinPath(t)
	_, _ = isolateInstallEnv(t)
	project := t.TempDir()
	t.Chdir(project)
	configPath := filepath.Join(project, "opencode.json")
	code, stdout, stderr := runDirect(t, "install", "mcp", "--client", "opencode", "--scope", "project", "--bin", binPath, "--dry-run")
	if code != 0 {
		t.Fatalf("dry-run exit=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	if !strings.Contains(stdout, configPath) || !strings.Contains(stdout, `"$schema"`) {
		t.Fatalf("dry-run output = %q", stdout)
	}
	if _, err := os.Stat(configPath); !os.IsNotExist(err) {
		t.Fatalf("dry-run created project config: %v", err)
	}
	code, _, stderr = runDirect(t, "install", "mcp", "--client", "opencode", "--scope", "project", "--bin", binPath)
	if code != 0 {
		t.Fatalf("install exit=%d stderr=%q", code, stderr)
	}
	raw := readFileText(t, configPath)
	if !strings.HasPrefix(raw, "{\n  \"$schema\": \"https://opencode.ai/config.json\",") {
		t.Fatalf("$schema not first:\n%s", raw)
	}
	data := readJSONFile(t, configPath)
	mcp := data["mcp"].(map[string]any)
	servers := mcp["servers"].(map[string]any)
	entry := servers["goray"].(map[string]any)
	if entry["type"] != "local" {
		t.Fatalf("entry = %v", entry)
	}
	command := entry["command"].([]any)
	if len(command) != 2 || command[0] != binPath || command[1] != "serve" {
		t.Fatalf("command = %v", command)
	}
	code, _, stderr = runDirect(t, "uninstall", "mcp", "--client", "opencode", "--scope", "project")
	if code != 0 {
		t.Fatalf("uninstall exit=%d stderr=%q", code, stderr)
	}
	data = readJSONFile(t, configPath)
	if _, ok := data["mcp"]; ok {
		t.Fatalf("empty mcp container not removed: %v", data)
	}
	if data["$schema"] == nil {
		t.Fatalf("$schema was removed: %v", data)
	}
}

func TestInstallMCPConfigAndFormatAliases(t *testing.T) {
	binPath := testBinPath(t)
	_, _ = isolateInstallEnv(t)
	dir := t.TempDir()
	custom := filepath.Join(dir, "custom.json")
	code, stdout, stderr := runDirect(t, "install", "mcp", "--config", custom, "--format", "claude", "--bin", binPath)
	if code != 0 {
		t.Fatalf("config install exit=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	data := readJSONFile(t, custom)
	entry := data["mcpServers"].(map[string]any)["goray"].(map[string]any)
	if entry["type"] != "stdio" {
		t.Fatalf("entry = %v", entry)
	}
	inferred := filepath.Join(dir, ".mcp.json")
	code, _, stderr = runDirect(t, "install", "mcp", "--config", inferred, "--bin", binPath)
	if code != 0 {
		t.Fatalf("inferred config install exit=%d stderr=%q", code, stderr)
	}
	data = readJSONFile(t, inferred)
	entry = data["mcpServers"].(map[string]any)["goray"].(map[string]any)
	if entry["type"] != "stdio" {
		t.Fatalf("inferred claude entry = %v", entry)
	}
	pathTarget := filepath.Join(dir, "cursor-path.json")
	code, _, stderr = runDirect(t, "install", "mcp", "--client", pathTarget, "--format", "cursor", "--bin", binPath)
	if code != 0 {
		t.Fatalf("path target install exit=%d stderr=%q", code, stderr)
	}
	data = readJSONFile(t, pathTarget)
	entry = data["mcpServers"].(map[string]any)["goray"].(map[string]any)
	if _, ok := entry["type"]; ok {
		t.Fatalf("cursor entry unexpectedly has type: %v", entry)
	}
}

func TestInstallMCPAntigravityCLI(t *testing.T) {
	binPath := testBinPath(t)
	home, _ := isolateInstallEnv(t)
	configPath := filepath.Join(home, ".gemini", "config", "mcp_config.json")
	code, stdout, stderr := runDirect(t, "install", "mcp", "--client", "antigravity", "--bin", binPath)
	if code != 0 {
		t.Fatalf("install exit=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	if !strings.Contains(stdout, "serve ${workspaceFolder}") {
		t.Fatalf("display args = %q", stdout)
	}
	data := readJSONFile(t, configPath)
	entry := data["mcpServers"].(map[string]any)["goray"].(map[string]any)
	args := entry["args"].([]any)
	if len(args) != 2 || args[0] != "serve" || args[1] != "${workspaceFolder}" {
		t.Fatalf("args = %v", args)
	}
	if _, ok := entry["cwd"]; ok {
		t.Fatalf("unexpected cwd: %v", entry)
	}
	cwd := filepath.Join(t.TempDir(), "repo")
	code, _, stderr = runDirect(t, "install", "mcp", "--client", "antigravity", "--bin", binPath, "--cwd", cwd)
	if code != 0 {
		t.Fatalf("install with cwd exit=%d stderr=%q", code, stderr)
	}
	data = readJSONFile(t, configPath)
	entry = data["mcpServers"].(map[string]any)["goray"].(map[string]any)
	args = entry["args"].([]any)
	if len(args) != 1 || args[0] != "serve" {
		t.Fatalf("args with cwd = %v", args)
	}
	if entry["cwd"] != cwd {
		t.Fatalf("cwd = %v, want %q", entry["cwd"], cwd)
	}
}

func TestInstallMCPCodexProjectTrust(t *testing.T) {
	binPath := testBinPath(t)
	_, _ = isolateInstallEnv(t)
	project := t.TempDir()
	t.Chdir(project)
	configPath := filepath.Join(project, ".codex", "config.toml")
	code, stdout, stderr := runDirect(t, "install", "mcp", "--client", "codex", "--scope", "project", "--bin", binPath, "--dry-run")
	if code != 0 {
		t.Fatalf("dry-run exit=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	if !strings.Contains(stdout, "trust") || !strings.Contains(stdout, `[mcp_servers."goray"]`) {
		t.Fatalf("dry-run output = %q", stdout)
	}
	if _, err := os.Stat(configPath); !os.IsNotExist(err) {
		t.Fatalf("dry-run created codex config: %v", err)
	}
	code, stdout, stderr = runDirect(t, "install", "mcp", "--client", "codex", "--scope", "project", "--bin", binPath)
	if code != 0 || !strings.Contains(stdout, "trust") {
		t.Fatalf("install exit=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	text := readFileText(t, configPath)
	if !strings.Contains(text, `[mcp_servers."goray"]`) {
		t.Fatalf("codex config missing table:\n%s", text)
	}
	var decoded struct {
		MCPServers map[string]struct {
			Command string `toml:"command"`
		} `toml:"mcp_servers"`
	}
	if err := toml.Unmarshal([]byte(text), &decoded); err != nil {
		t.Fatalf("invalid codex TOML: %v\n%s", err, text)
	}
	if got := decoded.MCPServers["goray"].Command; got != binPath {
		t.Fatalf("codex command = %q, want %q", got, binPath)
	}
	code, _, stderr = runDirect(t, "uninstall", "mcp", "--client", "codex", "--scope", "project")
	if code != 0 {
		t.Fatalf("uninstall exit=%d stderr=%q", code, stderr)
	}
	if got := readFileText(t, configPath); got != "" {
		t.Fatalf("codex config after uninstall = %q", got)
	}
}

func TestInstallMCPDetectedAndAll(t *testing.T) {
	binPath := testBinPath(t)
	home, configHome := isolateInstallEnv(t)
	if err := os.MkdirAll(filepath.Join(home, ".cursor"), 0o755); err != nil {
		t.Fatal(err)
	}
	code, stdout, stderr := runDirect(t, "install", "mcp", "--client", "detected", "--bin", binPath)
	if code != 0 {
		t.Fatalf("detected install exit=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	if _, err := os.Stat(filepath.Join(home, ".cursor", "mcp.json")); err != nil {
		t.Fatalf("cursor config missing: %v", err)
	}
	if _, err := os.Stat(filepath.Join(home, ".claude.json")); !os.IsNotExist(err) {
		t.Fatalf("undetected claude config was created: %v", err)
	}
	code, stdout, stderr = runDirect(t, "install", "mcp", "--client", "all", "--bin", binPath)
	if code != 0 {
		t.Fatalf("all install exit=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	paths := []string{
		filepath.Join(configHome, "opencode", "opencode.json"),
		filepath.Join(home, ".claude.json"),
		filepath.Join(home, ".codex", "config.toml"),
		filepath.Join(home, ".cursor", "mcp.json"),
		filepath.Join(home, ".gemini", "settings.json"),
		filepath.Join(home, ".gemini", "config", "mcp_config.json"),
		filepath.Join(home, ".agents", "mcp.json"),
	}
	for _, path := range paths {
		if _, err := os.Stat(path); err != nil {
			t.Fatalf("all target config missing %s: %v", path, err)
		}
	}
}

func TestInstallMCPJSONCRefusalCLI(t *testing.T) {
	binPath := testBinPath(t)
	_, _ = isolateInstallEnv(t)
	project := t.TempDir()
	t.Chdir(project)
	if err := os.WriteFile(filepath.Join(project, "opencode.jsonc"), []byte("{}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(project, "opencode.json")
	code, stdout, stderr := runDirect(t, "install", "mcp", "--client", "opencode", "--scope", "project", "--bin", binPath)
	if code == 0 {
		t.Fatalf("install beside JSONC succeeded: stdout=%q stderr=%q", stdout, stderr)
	}
	if !strings.Contains(stderr, "refusing to create") {
		t.Fatalf("stderr = %q", stderr)
	}
	if _, err := os.Stat(target); !os.IsNotExist(err) {
		t.Fatalf("opencode.json created beside JSONC: %v", err)
	}
	// An explicit --config path is intentional and may live beside opencode.jsonc.
	code, stdout, stderr = runDirect(t, "install", "mcp", "--config", target, "--bin", binPath)
	if code != 0 {
		t.Fatalf("explicit --config beside JSONC failed: stdout=%q stderr=%q", stdout, stderr)
	}
	data := readJSONFile(t, target)
	servers := data["mcp"].(map[string]any)["servers"].(map[string]any)
	if _, ok := servers["goray"]; !ok {
		t.Fatalf("explicit config missing goray entry: %v", data)
	}
}

func TestShellSplitForGOOSWindowsPaths(t *testing.T) {
	cases := []struct {
		name    string
		goos    string
		input   string
		want    []string
		wantErr string
	}{
		{
			name:  "windows drive path unquoted",
			goos:  "windows",
			input: `serve C:\work\repo`,
			want:  []string{"serve", `C:\work\repo`},
		},
		{
			name:  "windows drive path quoted",
			goos:  "windows",
			input: `serve "C:\Program Files\goray"`,
			want:  []string{"serve", `C:\Program Files\goray`},
		},
		{
			name:  "windows UNC path unquoted",
			goos:  "windows",
			input: `serve \\server\share\repo`,
			want:  []string{"serve", `\\server\share\repo`},
		},
		{
			name:  "windows UNC path quoted",
			goos:  "windows",
			input: `serve "\\server\share\repo"`,
			want:  []string{"serve", `\\server\share\repo`},
		},
		{
			name:  "windows escapes only double quote in double quotes",
			goos:  "windows",
			input: `serve "C:\work\\repo" "say \"hi\""`,
			want:  []string{"serve", `C:\work\\repo`, `say "hi"`},
		},
		{
			name:  "windows trailing backslash literal",
			goos:  "windows",
			input: `serve C:\work\`,
			want:  []string{"serve", `C:\work\`},
		},
		{
			name:    "windows unterminated escaped quote",
			goos:    "windows",
			input:   `serve "C:\work\"`,
			wantErr: "unterminated quote",
		},
		{
			name:  "linux drive path keeps POSIX escaping",
			goos:  "linux",
			input: `serve C:\work`,
			want:  []string{"serve", `C:work`},
		},
		{
			name:  "linux quoted spaces",
			goos:  "linux",
			input: `serve "/repo with spaces"`,
			want:  []string{"serve", "/repo with spaces"},
		},
		{
			name:  "linux backslash escapes space",
			goos:  "linux",
			input: `serve /repo\ with\ spaces`,
			want:  []string{"serve", "/repo with spaces"},
		},
		{
			name:  "linux double quote escapes backslash",
			goos:  "linux",
			input: `serve "a\\b" "a\$b"`,
			want:  []string{"serve", `a\b`, "a$b"},
		},
		{
			name:  "linux single quotes preserve backslash",
			goos:  "linux",
			input: `serve 'C:\work\repo'`,
			want:  []string{"serve", `C:\work\repo`},
		},
		{
			name:    "linux trailing backslash error",
			goos:    "linux",
			input:   `serve foo\`,
			wantErr: "no escaped character",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := shellSplitForGOOS(tc.input, tc.goos)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("shellSplitForGOOS(%q, %q) error = %v, want %q", tc.input, tc.goos, err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("shellSplitForGOOS(%q, %q) error = %v", tc.input, tc.goos, err)
			}
			if !slices.Equal(got, tc.want) {
				t.Fatalf("shellSplitForGOOS(%q, %q) = %#v, want %#v", tc.input, tc.goos, got, tc.want)
			}
		})
	}
}

func TestInstallMCPArgsEnvAndOverrides(t *testing.T) {
	binPath := testBinPath(t)
	home, _ := isolateInstallEnv(t)
	custom := filepath.Join(home, "custom-opencode.json")
	t.Setenv("OPENCODE_CONFIG", custom)
	code, _, stderr := runDirect(t, "install", "mcp", "--client", "opencode", "--bin", binPath, "--args", `serve "/repo with spaces"`)
	if code != 0 {
		t.Fatalf("install exit=%d stderr=%q", code, stderr)
	}
	data := readJSONFile(t, custom)
	command := data["mcp"].(map[string]any)["servers"].(map[string]any)["goray"].(map[string]any)["command"].([]any)
	if len(command) != 3 || command[1] != "serve" || command[2] != "/repo with spaces" {
		t.Fatalf("command = %v", command)
	}
	codexHome := filepath.Join(home, "codex-home")
	t.Setenv("CODEX_HOME", codexHome)
	code, _, stderr = runDirect(t, "install", "mcp", "--client", "codex", "--bin", binPath)
	if code != 0 {
		t.Fatalf("codex install exit=%d stderr=%q", code, stderr)
	}
	if _, err := os.Stat(filepath.Join(codexHome, "config.toml")); err != nil {
		t.Fatalf("CODEX_HOME config missing: %v", err)
	}
	claudeDir := filepath.Join(home, "claude-home")
	t.Setenv("CLAUDE_CONFIG_DIR", claudeDir)
	code, _, stderr = runDirect(t, "install", "mcp", "--client", "claude", "--bin", binPath)
	if code != 0 {
		t.Fatalf("claude install exit=%d stderr=%q", code, stderr)
	}
	if _, err := os.Stat(filepath.Join(claudeDir, ".claude.json")); err != nil {
		t.Fatalf("CLAUDE_CONFIG_DIR config missing: %v", err)
	}
	// Makefile-compatible environment selection.
	t.Setenv("MCP_TARGET", "cursor")
	t.Setenv("MCP_ARGS", "serve /pinned")
	code, _, stderr = runDirect(t, "install", "mcp", "--bin", binPath)
	if code != 0 {
		t.Fatalf("env target install exit=%d stderr=%q", code, stderr)
	}
	data = readJSONFile(t, filepath.Join(home, ".cursor", "mcp.json"))
	args := data["mcpServers"].(map[string]any)["goray"].(map[string]any)["args"].([]any)
	if len(args) != 2 || args[1] != "/pinned" {
		t.Fatalf("env args = %v", args)
	}
}

func TestInstallMCPNonInteractiveDefaults(t *testing.T) {
	binPath := testBinPath(t)
	_, configHome := isolateInstallEnv(t)
	opencodePath := filepath.Join(configHome, "opencode", "opencode.json")
	code, stdout, stderr := runDirect(t, "install", "mcp", "--bin", binPath)
	if code != 0 {
		t.Fatalf("default install exit=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	if !strings.Contains(stderr, "non-interactive") || !strings.Contains(stderr, "opencode") {
		t.Fatalf("stderr = %q", stderr)
	}
	if _, err := os.Stat(opencodePath); err != nil {
		t.Fatalf("default opencode config missing: %v", err)
	}
	code, stdout, stderr = runDirect(t, "uninstall", "mcp")
	if code != 0 {
		t.Fatalf("default uninstall exit=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	if _, err := os.Stat(opencodePath); err != nil {
		t.Fatalf("default opencode config missing after uninstall: %v", err)
	}
	data := readJSONFile(t, opencodePath)
	if _, ok := data["mcp"]; ok {
		t.Fatalf("default uninstall did not remove opencode entry: %v", data)
	}
	code, stdout, stderr = runDirect(t, "uninstall", "mcp")
	if code != 0 || !strings.Contains(stdout, "no installed \"goray\" MCP server") {
		t.Fatalf("empty uninstall exit=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
}

func TestInstallSkillCopyAndUninstallCLI(t *testing.T) {
	_, configHome := isolateInstallEnv(t)
	dest := filepath.Join(configHome, "opencode", "skills", "goray")
	code, stdout, stderr := runDirect(t, "install", "skill", "--target", "opencode", "--dry-run")
	if code != 0 {
		t.Fatalf("dry-run exit=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	if !strings.Contains(stdout, "would write "+filepath.Join(dest, "SKILL.md")+":") {
		t.Fatalf("dry-run output = %q", stdout)
	}
	if _, err := os.Stat(dest); !os.IsNotExist(err) {
		t.Fatalf("dry-run created skill: %v", err)
	}
	code, stdout, stderr = runDirect(t, "install", "skill", "--target", "opencode")
	if code != 0 {
		t.Fatalf("install exit=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	if !strings.Contains(stdout, "installed skill (copy): "+dest) {
		t.Fatalf("install output = %q", stdout)
	}
	if got := readFileText(t, filepath.Join(dest, "SKILL.md")); got != string(skill.Content()) {
		t.Fatalf("installed skill content differs from embedded content")
	}
	code, stdout, stderr = runDirect(t, "install", "skill", "--target", "opencode", "--dry-run")
	if code != 0 || !strings.Contains(stdout, "unchanged "+dest) {
		t.Fatalf("repeat dry-run exit=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	code, stdout, stderr = runDirect(t, "uninstall", "skill", "--target", "opencode", "--dry-run")
	if code != 0 || !strings.Contains(stdout, "would remove skill: "+dest) {
		t.Fatalf("uninstall dry-run exit=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	if _, err := os.Stat(dest); err != nil {
		t.Fatalf("uninstall dry-run removed skill: %v", err)
	}
	code, stdout, stderr = runDirect(t, "uninstall", "skill", "--target", "opencode")
	if code != 0 || !strings.Contains(stdout, "removed skill: "+dest) {
		t.Fatalf("uninstall exit=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	if _, err := os.Stat(dest); !os.IsNotExist(err) {
		t.Fatalf("skill still exists after uninstall: %v", err)
	}
	code, stdout, stderr = runDirect(t, "uninstall", "skill", "--target", "opencode")
	if code != 0 || !strings.Contains(stdout, "not installed: "+dest) {
		t.Fatalf("second uninstall exit=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
}

func TestInstallSkillAllAndDirAndLink(t *testing.T) {
	home, configHome := isolateInstallEnv(t)
	code, _, stderr := runDirect(t, "install", "skill", "--target", "all")
	if code != 0 {
		t.Fatalf("all install exit=%d stderr=%q", code, stderr)
	}
	paths := []string{
		filepath.Join(configHome, "opencode", "skills", "goray", "SKILL.md"),
		filepath.Join(home, ".claude", "skills", "goray", "SKILL.md"),
		filepath.Join(home, ".codex", "skills", "goray", "SKILL.md"),
		filepath.Join(home, ".cursor", "skills", "goray", "SKILL.md"),
		filepath.Join(home, ".gemini", "skills", "goray", "SKILL.md"),
		filepath.Join(home, ".agents", "skills", "goray", "SKILL.md"),
	}
	for _, path := range paths {
		if _, err := os.Stat(path); err != nil {
			t.Fatalf("all skill missing %s: %v", path, err)
		}
	}
	baseDir := filepath.Join(t.TempDir(), "custom-skills")
	code, _, stderr = runDirect(t, "install", "skill", "--dir", baseDir)
	if code != 0 {
		t.Fatalf("dir install exit=%d stderr=%q", code, stderr)
	}
	if _, err := os.Stat(filepath.Join(baseDir, "goray", "SKILL.md")); err != nil {
		t.Fatalf("--dir skill missing: %v", err)
	}
	code, _, stderr = runDirect(t, "uninstall", "skill", "--dir", baseDir)
	if code != 0 {
		t.Fatalf("dir uninstall exit=%d stderr=%q", code, stderr)
	}
	if _, err := os.Stat(filepath.Join(baseDir, "goray")); !os.IsNotExist(err) {
		t.Fatalf("--dir skill still exists: %v", err)
	}
	linkBase := filepath.Join(t.TempDir(), "linked-skills")
	code, stdout, stderr := runDirect(t, "install", "skill", "--target", linkBase, "--mode", "link")
	if code != 0 {
		if runtime.GOOS == "windows" {
			t.Skipf("symlinks unavailable: %s %s", stdout, stderr)
		}
		t.Fatalf("link install exit=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	linkPath := filepath.Join(linkBase, "goray")
	info, err := os.Lstat(linkPath)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("%s is not a symlink", linkPath)
	}
	code, stdout, stderr = runDirect(t, "install", "skill", "--target", linkBase, "--mode", "link", "--dry-run")
	if code != 0 || !strings.Contains(stdout, "unchanged "+linkPath) {
		t.Fatalf("link repeat dry-run exit=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	code, stdout, stderr = runDirect(t, "uninstall", "skill", "--target", linkBase, "--dry-run")
	if code != 0 || !strings.Contains(stdout, "would remove skill (symlink): "+linkPath) {
		t.Fatalf("link uninstall dry-run exit=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	code, stdout, stderr = runDirect(t, "uninstall", "skill", "--target", linkBase)
	if code != 0 || !strings.Contains(stdout, "removed skill (symlink): "+linkPath) {
		t.Fatalf("link uninstall exit=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
}

func TestInstallSkillEnvSelection(t *testing.T) {
	home, configHome := isolateInstallEnv(t)
	t.Setenv("SKILL_TARGET", "opencode")
	code, _, stderr := runDirect(t, "install", "skill")
	if code != 0 {
		t.Fatalf("env skill install exit=%d stderr=%q", code, stderr)
	}
	if _, err := os.Stat(filepath.Join(configHome, "opencode", "skills", "goray", "SKILL.md")); err != nil {
		t.Fatalf("env target skill missing: %v", err)
	}
	dir := filepath.Join(home, "skill-dir")
	t.Setenv("SKILL_DIR", dir)
	code, _, stderr = runDirect(t, "install", "skill")
	if code != 0 {
		t.Fatalf("env skill dir install exit=%d stderr=%q", code, stderr)
	}
	if _, err := os.Stat(filepath.Join(dir, "goray", "SKILL.md")); err != nil {
		t.Fatalf("env dir skill missing: %v", err)
	}
}

func TestInstallUsageAndHelp(t *testing.T) {
	binPath := testBinPath(t)
	_, _ = isolateInstallEnv(t)
	cases := []struct {
		args []string
		code int
		want string
	}{
		{args: []string{"install"}, code: 2, want: "install requires a subcommand"},
		{args: []string{"install", "nope"}, code: 2, want: "unknown install subcommand"},
		{args: []string{"uninstall"}, code: 2, want: "uninstall requires a subcommand"},
		{args: []string{"uninstall", "nope"}, code: 2, want: "unknown uninstall subcommand"},
		{args: []string{"install", "mcp", "--client", "nope", "--bin", "x"}, code: 2, want: "unknown target"},
		{args: []string{"install", "mcp", "--scope", "bad"}, code: 2, want: "invalid scope"},
		{args: []string{"install", "mcp", "--name", "bad/name"}, code: 2, want: "invalid MCP server name"},
		{args: []string{"install", "mcp", "--client", "claude", "--format", "bad", "--config", "x"}, code: 2, want: "invalid MCP format"},
		{args: []string{"install", "mcp", "--client", "claude", "--format", "claude"}, code: 2, want: "--format requires"},
		{args: []string{"install", "mcp", "extra"}, code: 2, want: "unexpected argument"},
		{args: []string{"install", "mcp", "--args", `"unterminated`}, code: 2, want: "invalid --args"},
		{args: []string{"install", "skill", "--target", "opencode", "--mode", "bad"}, code: 2, want: "invalid skill mode"},
		{args: []string{"install", "skill"}, code: 2, want: "non-interactive"},
		{args: []string{"uninstall", "skill"}, code: 2, want: "non-interactive"},
		{args: []string{"install", "mcp", "--client", "claude", "--bin", binPath, "--dry-run", "--help"}, code: 0, want: "Usage:"},
		{args: []string{"install", "--help"}, code: 0, want: "Usage:"},
		{args: []string{"uninstall", "--help"}, code: 0, want: "Usage:"},
		{args: []string{"help", "install"}, code: 0, want: "Usage:"},
		{args: []string{"help", "uninstall"}, code: 0, want: "Usage:"},
		{args: []string{"install", "skill", "--help"}, code: 0, want: "Usage:"},
		{args: []string{"uninstall", "skill", "--help"}, code: 0, want: "Usage:"},
		{args: []string{"install", "mcp", "--help"}, code: 0, want: "Clients:"},
		{args: []string{"uninstall", "mcp", "--help"}, code: 0, want: "Usage:"},
	}
	for _, tc := range cases {
		code, stdout, stderr := runDirect(t, tc.args...)
		if code != tc.code {
			t.Fatalf("%v: exit=%d, want %d (stdout=%q stderr=%q)", tc.args, code, tc.code, stdout, stderr)
		}
		combined := stdout + stderr
		if !strings.Contains(combined, tc.want) {
			t.Fatalf("%v: output=%q, want %q", tc.args, combined, tc.want)
		}
	}
}
