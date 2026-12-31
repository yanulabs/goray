package install

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func writeTestFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func readTestJSON(t *testing.T, path string) map[string]any {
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

func readTestText(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestInstallUninstallJSONFormats(t *testing.T) {
	formats := []string{FormatClaude, FormatCursor, FormatGemini, FormatAgents, FormatGeneric}
	for _, format := range formats {
		t.Run(format, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "config.json")
			opts := MCPOptions{
				Path: path, Format: format, Name: "goray",
				Command: "/usr/local/bin/goray", Args: []string{"serve", "/repo"},
			}
			result, err := InstallMCP(opts)
			if err != nil {
				t.Fatal(err)
			}
			if !result.Changed || result.Existed {
				t.Fatalf("first install result = %+v", result)
			}
			if got := readTestText(t, path); got != result.Content {
				t.Fatalf("file content differs from result:\n%s\nwant:\n%s", got, result.Content)
			}
			data := readTestJSON(t, path)
			servers, ok := data["mcpServers"].(map[string]any)
			if !ok {
				t.Fatalf("missing mcpServers: %v", data)
			}
			entry, ok := servers["goray"].(map[string]any)
			if !ok {
				t.Fatalf("missing goray entry: %v", servers)
			}
			if entry["command"] != "/usr/local/bin/goray" {
				t.Fatalf("command = %v", entry["command"])
			}
			args, ok := entry["args"].([]any)
			if !ok || len(args) != 2 || args[0] != "serve" || args[1] != "/repo" {
				t.Fatalf("args = %v", entry["args"])
			}
			if format == FormatClaude || format == FormatAgents {
				if entry["type"] != "stdio" {
					t.Fatalf("type = %v, want stdio", entry["type"])
				}
			} else if _, ok := entry["type"]; ok {
				t.Fatalf("unexpected type field for %s: %v", format, entry)
			}

			second, err := InstallMCP(opts)
			if err != nil {
				t.Fatal(err)
			}
			if second.Changed {
				t.Fatalf("second install changed file:\n%s", second.Content)
			}
			if got := readTestText(t, path); got != result.Content {
				t.Fatalf("second install modified file:\n%s", got)
			}

			uninstalled, err := UninstallMCP(path, format, "goray", false)
			if err != nil {
				t.Fatal(err)
			}
			if !uninstalled.Changed {
				t.Fatalf("uninstall result = %+v", uninstalled)
			}
			data = readTestJSON(t, path)
			if _, ok := data["mcpServers"]; ok {
				t.Fatalf("empty mcpServers container was not removed: %v", data)
			}
			again, err := UninstallMCP(path, format, "goray", false)
			if err != nil {
				t.Fatal(err)
			}
			if again.Changed {
				t.Fatalf("second uninstall changed file: %+v", again)
			}
		})
	}
}

func TestJSONUninstallPreservesOtherServers(t *testing.T) {
	path := filepath.Join(t.TempDir(), ".mcp.json")
	writeTestFile(t, path, `{
  "mcpServers": {
    "other": {"command": "other", "args": []}
  }
}
`)
	if _, err := InstallMCP(MCPOptions{
		Path: path, Format: FormatClaude, Name: "goray",
		Command: "/usr/local/bin/goray", Args: []string{"serve"},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := UninstallMCP(path, FormatClaude, "goray", false); err != nil {
		t.Fatal(err)
	}
	data := readTestJSON(t, path)
	servers := data["mcpServers"].(map[string]any)
	if _, ok := servers["goray"]; ok {
		t.Fatalf("goray entry still present: %v", servers)
	}
	if _, ok := servers["other"]; !ok {
		t.Fatalf("other server removed: %v", servers)
	}
}

func TestOpenCodeConfigV2CleanupAndSchema(t *testing.T) {
	path := filepath.Join(t.TempDir(), "opencode.json")
	writeTestFile(t, path, `{
  "theme": "dark",
  "mcp": {
    "goray": {"type": "local", "command": ["old"]},
    "other": {"type": "local", "command": ["other"]}
  }
}
`)
	result, err := InstallMCP(MCPOptions{
		Path: path, Format: FormatOpenCode, Name: "goray",
		Command: "/usr/local/bin/goray", Args: []string{"serve"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(result.Content, "{\n  \"$schema\": \"https://opencode.ai/config.json\",") {
		t.Fatalf("$schema is not first:\n%s", result.Content)
	}
	data := readTestJSON(t, path)
	mcp := data["mcp"].(map[string]any)
	if _, ok := mcp["goray"]; ok {
		t.Fatalf("legacy mcp.goray was not removed: %v", mcp)
	}
	servers := mcp["servers"].(map[string]any)
	entry := servers["goray"].(map[string]any)
	if entry["type"] != "local" {
		t.Fatalf("entry type = %v", entry["type"])
	}
	command := entry["command"].([]any)
	if len(command) != 2 || command[0] != "/usr/local/bin/goray" || command[1] != "serve" {
		t.Fatalf("command = %v", command)
	}
	if _, ok := mcp["other"]; !ok {
		t.Fatalf("unrelated legacy server removed: %v", mcp)
	}
	if data["theme"] != "dark" {
		t.Fatalf("theme changed: %v", data)
	}
	second, err := InstallMCP(MCPOptions{
		Path: path, Format: FormatOpenCode, Name: "goray",
		Command: "/usr/local/bin/goray", Args: []string{"serve"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if second.Changed {
		t.Fatalf("repeated opencode install changed file:\n%s", second.Content)
	}
	uninstalled, err := UninstallMCP(path, FormatOpenCode, "goray", false)
	if err != nil {
		t.Fatal(err)
	}
	if !uninstalled.Changed {
		t.Fatalf("uninstall result = %+v", uninstalled)
	}
	data = readTestJSON(t, path)
	mcp = data["mcp"].(map[string]any)
	if _, ok := mcp["servers"]; ok {
		t.Fatalf("empty servers container was not removed: %v", mcp)
	}
	if _, ok := mcp["other"]; !ok {
		t.Fatalf("unrelated legacy server removed: %v", mcp)
	}
}

func TestOpenCodeUninstallCleansLegacyAndEmptyContainers(t *testing.T) {
	path := filepath.Join(t.TempDir(), "opencode.json")
	writeTestFile(t, path, `{
  "mcp": {
    "servers": {"goray": {"type": "local", "command": ["goray", "serve"]}},
    "goray": {"type": "local", "command": ["goray", "serve"]}
  }
}
`)
	result, err := UninstallMCP(path, FormatOpenCode, "goray", false)
	if err != nil {
		t.Fatal(err)
	}
	if !result.Changed {
		t.Fatalf("uninstall result = %+v", result)
	}
	if got := strings.TrimSpace(readTestText(t, path)); got != "{}" {
		t.Fatalf("expected empty object after cleanup, got %q", got)
	}
}

func TestAntigravityConfigHonorsMCPCWD(t *testing.T) {
	cases := []struct {
		name     string
		cwd      string
		wantArgs []string
		wantCWD  string
	}{
		{
			name:     "without cwd uses workspace argument",
			wantArgs: []string{"serve", "${workspaceFolder}"},
		},
		{
			name:     "with cwd omits literal workspace argument",
			cwd:      filepath.Join(t.TempDir(), "goray-workspace"),
			wantArgs: []string{"serve"},
		},
	}
	cases[1].wantCWD = cases[1].cwd
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			configPath := filepath.Join(t.TempDir(), "mcp_config.json")
			if _, err := InstallMCP(MCPOptions{
				Path: configPath, Format: FormatAntigravity, Name: "goray",
				Command: "/usr/local/bin/goray", Args: []string{"serve"}, Cwd: tc.cwd,
			}); err != nil {
				t.Fatal(err)
			}
			data := readTestJSON(t, configPath)
			servers := data["mcpServers"].(map[string]any)
			entry := servers["goray"].(map[string]any)
			args := make([]string, 0)
			for _, value := range entry["args"].([]any) {
				args = append(args, value.(string))
			}
			if !reflect.DeepEqual(args, tc.wantArgs) {
				t.Fatalf("args = %v, want %v", args, tc.wantArgs)
			}
			cwd, _ := entry["cwd"].(string)
			if cwd != tc.wantCWD {
				t.Fatalf("cwd = %q, want %q", cwd, tc.wantCWD)
			}
			if entry["disabled"] != false {
				t.Fatalf("disabled = %v, want false", entry["disabled"])
			}
		})
	}
}

func TestJSONDryRunDoesNotWrite(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	result, err := InstallMCP(MCPOptions{
		Path: path, Format: FormatClaude, Name: "goray",
		Command: "/usr/local/bin/goray", Args: []string{"serve"}, DryRun: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !result.Changed || !strings.Contains(result.Content, `"goray"`) {
		t.Fatalf("dry-run result = %+v", result)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("dry-run created %s: %v", path, err)
	}
	actual, err := InstallMCP(MCPOptions{
		Path: path, Format: FormatClaude, Name: "goray",
		Command: "/usr/local/bin/goray", Args: []string{"serve"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if actual.Content != result.Content {
		t.Fatalf("dry-run content differs from actual write:\n%s\nwant:\n%s", result.Content, actual.Content)
	}
	uninstall, err := UninstallMCP(path, FormatClaude, "goray", true)
	if err != nil {
		t.Fatal(err)
	}
	if !uninstall.Changed || uninstall.Content != "{}\n" {
		t.Fatalf("dry-run uninstall result = %+v", uninstall)
	}
	if got := readTestText(t, path); got != actual.Content {
		t.Fatalf("dry-run uninstall modified file: %q", got)
	}
}

func TestJSONErrorsAndJSONCRefusal(t *testing.T) {
	dir := t.TempDir()
	invalid := filepath.Join(dir, "invalid.json")
	writeTestFile(t, invalid, "{not json")
	if _, err := InstallMCP(MCPOptions{
		Path: invalid, Format: FormatClaude, Name: "goray", Command: "goray",
	}); err == nil || !strings.Contains(err.Error(), "invalid JSON") {
		t.Fatalf("invalid JSON error = %v", err)
	}
	array := filepath.Join(dir, "array.json")
	writeTestFile(t, array, "[]\n")
	if _, err := InstallMCP(MCPOptions{
		Path: array, Format: FormatClaude, Name: "goray", Command: "goray",
	}); err == nil || !strings.Contains(err.Error(), "root must be a JSON object") {
		t.Fatalf("array root error = %v", err)
	}
	badMCP := filepath.Join(dir, "bad-mcp.json")
	writeTestFile(t, badMCP, `{"mcp": []}`+"\n")
	if _, err := InstallMCP(MCPOptions{
		Path: badMCP, Format: FormatOpenCode, Name: "goray", Command: "goray",
	}); err == nil || !strings.Contains(err.Error(), `"mcp" must be a JSON object`) {
		t.Fatalf("bad mcp error = %v", err)
	}
	jsonc := filepath.Join(dir, "opencode.jsonc")
	writeTestFile(t, jsonc, "{\n  // comment\n}\n")
	if _, err := InstallMCP(MCPOptions{
		Path: jsonc, Format: FormatOpenCode, Name: "goray", Command: "goray",
	}); err == nil || !strings.Contains(err.Error(), "JSONC") {
		t.Fatalf("JSONC install error = %v", err)
	}
	if _, err := UninstallMCP(jsonc, FormatOpenCode, "goray", false); err == nil || !strings.Contains(err.Error(), "JSONC") {
		t.Fatalf("JSONC uninstall error = %v", err)
	}
	// OpenCode refuses to create opencode.json beside an existing opencode.jsonc.
	siblingDir := t.TempDir()
	writeTestFile(t, filepath.Join(siblingDir, "opencode.jsonc"), "{}\n")
	target := filepath.Join(siblingDir, "opencode.json")
	if _, err := InstallMCP(MCPOptions{
		Path: target, Format: FormatOpenCode, Name: "goray", Command: "goray",
	}); err == nil || !strings.Contains(err.Error(), "refusing to create") {
		t.Fatalf("opencode sibling error = %v", err)
	}
	if _, err := os.Stat(target); !os.IsNotExist(err) {
		t.Fatalf("opencode.json was created beside opencode.jsonc: %v", err)
	}
	if _, err := InstallMCP(MCPOptions{
		Path: target, Format: FormatOpenCode, Name: "goray", Command: "goray", ExplicitConfig: true,
	}); err != nil {
		t.Fatalf("explicit config beside JSONC failed: %v", err)
	}
	if data := readTestJSON(t, target); data["mcp"] == nil {
		t.Fatalf("explicit config missing mcp entry: %v", data)
	}
}

func TestSymlinkFollowing(t *testing.T) {
	dir := t.TempDir()
	realPath := filepath.Join(dir, "real.json")
	writeTestFile(t, realPath, `{"mcpServers":{"other":{"command":"other","args":[]}}}`+"\n")
	linkPath := filepath.Join(dir, "link.json")
	if err := os.Symlink(realPath, linkPath); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if _, err := InstallMCP(MCPOptions{
		Path: linkPath, Format: FormatClaude, Name: "goray",
		Command: "/usr/local/bin/goray", Args: []string{"serve"},
	}); err != nil {
		t.Fatal(err)
	}
	info, err := os.Lstat(linkPath)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("install replaced symlink %s with a regular file", linkPath)
	}
	data := readTestJSON(t, realPath)
	servers := data["mcpServers"].(map[string]any)
	if _, ok := servers["goray"]; !ok {
		t.Fatalf("target file missing goray entry: %v", data)
	}
	if _, err := UninstallMCP(linkPath, FormatClaude, "goray", false); err != nil {
		t.Fatal(err)
	}
	info, err = os.Lstat(linkPath)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("uninstall replaced symlink %s with a regular file", linkPath)
	}
	data = readTestJSON(t, realPath)
	if _, ok := data["mcpServers"].(map[string]any)["goray"]; ok {
		t.Fatalf("goray still present in target: %v", data)
	}
}

func TestCodexInstallUninstallIdempotency(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	writeTestFile(t, path, `[other]
key = "value"

[mcp_servers."old"]
command = "old"
`)
	opts := MCPOptions{
		Path: path, Format: FormatCodex, Name: "goray",
		Command: `/opt/goray/goray`, Args: []string{"serve", "/repo with spaces"},
	}
	result, err := InstallMCP(opts)
	if err != nil {
		t.Fatal(err)
	}
	if !result.Changed {
		t.Fatalf("first install result = %+v", result)
	}
	want := "[other]\nkey = \"value\"\n\n[mcp_servers.\"old\"]\ncommand = \"old\"\n\n[mcp_servers.\"goray\"]\ncommand = \"/opt/goray/goray\"\nargs = [\"serve\", \"/repo with spaces\"]\n"
	if got := readTestText(t, path); got != want {
		t.Fatalf("codex config:\n%s\nwant:\n%s", got, want)
	}
	second, err := InstallMCP(opts)
	if err != nil {
		t.Fatal(err)
	}
	if second.Changed {
		t.Fatalf("second codex install changed file:\n%s", second.Content)
	}
	// Replacing an existing block removes the old one first.
	opts.Args = []string{"serve", "/new"}
	if _, err := InstallMCP(opts); err != nil {
		t.Fatal(err)
	}
	got := readTestText(t, path)
	if strings.Count(got, "[mcp_servers.\"goray\"]") != 1 {
		t.Fatalf("duplicate codex block:\n%s", got)
	}
	if !strings.Contains(got, `args = ["serve", "/new"]`) {
		t.Fatalf("codex args not updated:\n%s", got)
	}
	uninstalled, err := UninstallMCP(path, FormatCodex, "goray", false)
	if err != nil {
		t.Fatal(err)
	}
	if !uninstalled.Changed {
		t.Fatalf("uninstall result = %+v", uninstalled)
	}
	if got := readTestText(t, path); got != "[other]\nkey = \"value\"\n\n[mcp_servers.\"old\"]\ncommand = \"old\"\n" {
		t.Fatalf("codex config after uninstall = %q", got)
	}
	if ok, err := StatusMCP(path, FormatCodex, "goray"); err != nil || ok {
		t.Fatalf("status after uninstall = %v, %v", ok, err)
	}
	again, err := UninstallMCP(path, FormatCodex, "goray", false)
	if err != nil {
		t.Fatal(err)
	}
	if again.Changed {
		t.Fatalf("second uninstall changed file: %+v", again)
	}
}

func TestCodexEscapesAndStatus(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	command := `C:\Program Files\goray.exe`
	if _, err := InstallMCP(MCPOptions{
		Path: path, Format: FormatCodex, Name: "goray",
		Command: command, Args: []string{"serve", `say "hi"`},
	}); err != nil {
		t.Fatal(err)
	}
	text := readTestText(t, path)
	if !strings.Contains(text, `command = "C:\\Program Files\\goray.exe"`) {
		t.Fatalf("command not escaped:\n%s", text)
	}
	if !strings.Contains(text, `args = ["serve", "say \"hi\""]`) {
		t.Fatalf("args not escaped:\n%s", text)
	}
	ok, err := StatusMCP(path, FormatCodex, "goray")
	if err != nil || !ok {
		t.Fatalf("status = %v, %v", ok, err)
	}
	if _, err := InstallMCP(MCPOptions{
		Path: path, Format: FormatCodex, Name: "goray", Command: command,
	}); err != nil {
		t.Fatal(err)
	}
	// Reinstalling with no args removes the old args line.
	if strings.Contains(readTestText(t, path), "args =") {
		t.Fatalf("args line was not removed:\n%s", readTestText(t, path))
	}
	uninstalled, err := UninstallMCP(path, FormatCodex, "goray", false)
	if err != nil {
		t.Fatal(err)
	}
	if !uninstalled.Changed || readTestText(t, path) != "" {
		t.Fatalf("uninstall empty result = %+v, file=%q", uninstalled, readTestText(t, path))
	}
}

func TestCodexRefusesInlineAndDottedTables(t *testing.T) {
	dir := t.TempDir()
	inline := filepath.Join(dir, "inline.toml")
	writeTestFile(t, inline, "mcp_servers = { other = { command = \"x\" } }\n")
	if _, err := InstallMCP(MCPOptions{
		Path: inline, Format: FormatCodex, Name: "goray", Command: "goray",
	}); err == nil || !strings.Contains(err.Error(), "inline table") {
		t.Fatalf("inline table error = %v", err)
	}
	dotted := filepath.Join(dir, "dotted.toml")
	writeTestFile(t, dotted, "[mcp_servers]\ngoray.command = \"x\"\n")
	if _, err := InstallMCP(MCPOptions{
		Path: dotted, Format: FormatCodex, Name: "goray", Command: "goray",
	}); err == nil || !strings.Contains(err.Error(), "dotted key") || !strings.Contains(err.Error(), "edit it manually") {
		t.Fatalf("dotted key error = %v", err)
	}
	topLevelDotted := filepath.Join(dir, "top-level-dotted.toml")
	writeTestFile(t, topLevelDotted, "mcp_servers.goray.command = \"x\"\n")
	if _, err := InstallMCP(MCPOptions{
		Path: topLevelDotted, Format: FormatCodex, Name: "goray", Command: "goray",
	}); err == nil || !strings.Contains(err.Error(), "dotted key") || !strings.Contains(err.Error(), "edit it manually") {
		t.Fatalf("top-level dotted key error = %v", err)
	}
	invalid := filepath.Join(dir, "invalid.toml")
	writeTestFile(t, invalid, "[mcp_servers\n")
	if _, err := StatusMCP(invalid, FormatCodex, "goray"); err == nil || !strings.Contains(err.Error(), "invalid TOML") {
		t.Fatalf("invalid TOML status error = %v", err)
	}
}

func TestCodexDryRunAndUninstallDryRun(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	result, err := InstallMCP(MCPOptions{
		Path: path, Format: FormatCodex, Name: "goray",
		Command: "goray", Args: []string{"serve"}, DryRun: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !result.Changed || !strings.Contains(result.Content, `[mcp_servers."goray"]`) {
		t.Fatalf("dry-run result = %+v", result)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("dry-run created %s: %v", path, err)
	}
	if _, err := InstallMCP(MCPOptions{
		Path: path, Format: FormatCodex, Name: "goray", Command: "goray",
	}); err != nil {
		t.Fatal(err)
	}
	before := readTestText(t, path)
	uninstalled, err := UninstallMCP(path, FormatCodex, "goray", true)
	if err != nil {
		t.Fatal(err)
	}
	if !uninstalled.Changed || uninstalled.Content != "" {
		t.Fatalf("dry-run uninstall result = %+v", uninstalled)
	}
	if got := readTestText(t, path); got != before {
		t.Fatalf("dry-run uninstall modified file: %q", got)
	}
}

func TestJSONBOMAndEmptyFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, []byte("\ufeff"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := InstallMCP(MCPOptions{
		Path: path, Format: FormatClaude, Name: "goray", Command: "goray",
	}); err != nil {
		t.Fatal(err)
	}
	if data := readTestJSON(t, path); data["mcpServers"] == nil {
		t.Fatalf("missing mcpServers after BOM empty file: %v", data)
	}
}
