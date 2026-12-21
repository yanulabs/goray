package install

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func mapEnv(goos, cwd string, values map[string]string) Env {
	return Env{
		GOOS: goos,
		Getenv: func(key string) string {
			return values[key]
		},
		Cwd: cwd,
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

func TestMCPConfigPathsUnix(t *testing.T) {
	home := t.TempDir()
	configHome := filepath.Join(home, ".config")
	project := t.TempDir()
	env := mapEnv("linux", project, map[string]string{
		"HOME":            home,
		"XDG_CONFIG_HOME": configHome,
	})
	cases := []struct {
		target string
		scope  string
		want   string
	}{
		{TargetOpenCode, "global", filepath.Join(configHome, "opencode", "opencode.json")},
		{TargetOpenCode, "project", filepath.Join(project, "opencode.json")},
		{TargetClaude, "global", filepath.Join(home, ".claude.json")},
		{TargetClaude, "project", filepath.Join(project, ".mcp.json")},
		{TargetCodex, "global", filepath.Join(home, ".codex", "config.toml")},
		{TargetCodex, "project", filepath.Join(project, ".codex", "config.toml")},
		{TargetCursor, "global", filepath.Join(home, ".cursor", "mcp.json")},
		{TargetCursor, "project", filepath.Join(project, ".cursor", "mcp.json")},
		{TargetGemini, "global", filepath.Join(home, ".gemini", "settings.json")},
		{TargetGemini, "project", filepath.Join(project, ".gemini", "settings.json")},
		{TargetAntigravity, "global", filepath.Join(home, ".gemini", "config", "mcp_config.json")},
		{TargetAntigravity, "project", filepath.Join(project, ".agents", "mcp_config.json")},
		{TargetAgents, "global", filepath.Join(home, ".agents", "mcp.json")},
		{TargetAgents, "project", filepath.Join(project, ".agents", "mcp.json")},
	}
	for _, tc := range cases {
		t.Run(tc.target+"/"+tc.scope, func(t *testing.T) {
			got, err := MCPConfigPath(tc.target, tc.scope, env)
			if err != nil {
				t.Fatal(err)
			}
			if got != tc.want {
				t.Fatalf("MCPConfigPath(%q, %q) = %q, want %q", tc.target, tc.scope, got, tc.want)
			}
		})
	}
}

func TestMCPConfigPathsWindowsAppData(t *testing.T) {
	project := `C:\work\repo`
	env := mapEnv("windows", project, map[string]string{
		"USERPROFILE": `C:\Users\Alice`,
		"HOME":        `C:\ignored-home`,
		"APPDATA":     `C:\Users\Alice\AppData\Roaming`,
	})
	cases := []struct {
		target string
		scope  string
		want   string
	}{
		{TargetOpenCode, "global", `C:\Users\Alice\AppData\Roaming\opencode\opencode.json`},
		{TargetOpenCode, "project", `C:\work\repo\opencode.json`},
		{TargetClaude, "global", `C:\Users\Alice\.claude.json`},
		{TargetClaude, "project", `C:\work\repo\.mcp.json`},
		{TargetCodex, "global", `C:\Users\Alice\.codex\config.toml`},
		{TargetCodex, "project", `C:\work\repo\.codex\config.toml`},
		{TargetCursor, "global", `C:\Users\Alice\.cursor\mcp.json`},
		{TargetCursor, "project", `C:\work\repo\.cursor\mcp.json`},
		{TargetGemini, "global", `C:\Users\Alice\.gemini\settings.json`},
		{TargetGemini, "project", `C:\work\repo\.gemini\settings.json`},
		{TargetAntigravity, "global", `C:\Users\Alice\.gemini\config\mcp_config.json`},
		{TargetAntigravity, "project", `C:\work\repo\.agents\mcp_config.json`},
		{TargetAgents, "global", `C:\Users\Alice\.agents\mcp.json`},
		{TargetAgents, "project", `C:\work\repo\.agents\mcp.json`},
	}
	for _, tc := range cases {
		t.Run(tc.target+"/"+tc.scope, func(t *testing.T) {
			got, err := MCPConfigPath(tc.target, tc.scope, env)
			if err != nil {
				t.Fatal(err)
			}
			if got != tc.want {
				t.Fatalf("MCPConfigPath(%q, %q) = %q, want %q", tc.target, tc.scope, got, tc.want)
			}
		})
	}
}

func TestMCPConfigPathsWindowsAppDataFallback(t *testing.T) {
	env := mapEnv("windows", `C:\work\repo`, map[string]string{
		"USERPROFILE": `C:\Users\Alice`,
	})
	got, err := MCPConfigPath(TargetOpenCode, "global", env)
	if err != nil {
		t.Fatal(err)
	}
	want := `C:\Users\Alice\AppData\Roaming\opencode\opencode.json`
	if got != want {
		t.Fatalf("fallback config path = %q, want %q", got, want)
	}
}

func TestMCPConfigPathEnvOverrides(t *testing.T) {
	home := t.TempDir()
	env := mapEnv("linux", t.TempDir(), map[string]string{
		"HOME":              home,
		"OPENCODE_CONFIG":   "~/custom-opencode.json",
		"CLAUDE_CONFIG_DIR": filepath.Join(home, "claude-config"),
		"CODEX_HOME":        filepath.Join(home, "codex-home"),
	})
	got, err := MCPConfigPath(TargetOpenCode, "global", env)
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(home, "custom-opencode.json"); got != want {
		t.Fatalf("OPENCODE_CONFIG path = %q, want %q", got, want)
	}
	got, err = MCPConfigPath(TargetClaude, "global", env)
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(home, "claude-config", ".claude.json"); got != want {
		t.Fatalf("CLAUDE_CONFIG_DIR path = %q, want %q", got, want)
	}
	got, err = MCPConfigPath(TargetCodex, "global", env)
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(home, "codex-home", "config.toml"); got != want {
		t.Fatalf("CODEX_HOME path = %q, want %q", got, want)
	}
}

func TestSkillDirsUnixAndWindows(t *testing.T) {
	home := t.TempDir()
	configHome := filepath.Join(home, "xdg")
	unixEnv := mapEnv("linux", t.TempDir(), map[string]string{
		"HOME":            home,
		"XDG_CONFIG_HOME": configHome,
	})
	unixCases := map[string]string{
		TargetOpenCode: filepath.Join(configHome, "opencode", "skills"),
		TargetClaude:   filepath.Join(home, ".claude", "skills"),
		TargetCodex:    filepath.Join(home, ".codex", "skills"),
		TargetCursor:   filepath.Join(home, ".cursor", "skills"),
		TargetGemini:   filepath.Join(home, ".gemini", "skills"),
		TargetAgents:   filepath.Join(home, ".agents", "skills"),
	}
	for target, want := range unixCases {
		got, err := SkillDir(target, unixEnv)
		if err != nil {
			t.Fatal(err)
		}
		if got != want {
			t.Fatalf("SkillDir(%q, unix) = %q, want %q", target, got, want)
		}
	}
	windowsEnv := mapEnv("windows", `C:\work\repo`, map[string]string{
		"USERPROFILE": `C:\Users\Alice`,
		"APPDATA":     `C:\Users\Alice\AppData\Roaming`,
	})
	windowsCases := map[string]string{
		TargetOpenCode: `C:\Users\Alice\AppData\Roaming\opencode\skills`,
		TargetClaude:   `C:\Users\Alice\.claude\skills`,
		TargetCodex:    `C:\Users\Alice\.codex\skills`,
		TargetCursor:   `C:\Users\Alice\.cursor\skills`,
		TargetGemini:   `C:\Users\Alice\.gemini\skills`,
		TargetAgents:   `C:\Users\Alice\.agents\skills`,
	}
	for target, want := range windowsCases {
		got, err := SkillDir(target, windowsEnv)
		if err != nil {
			t.Fatal(err)
		}
		if got != want {
			t.Fatalf("SkillDir(%q, windows) = %q, want %q", target, got, want)
		}
	}
}

func TestExpandPath(t *testing.T) {
	home := t.TempDir()
	cwd := t.TempDir()
	env := mapEnv("linux", cwd, map[string]string{"HOME": home})
	cases := []struct {
		raw  string
		want string
	}{
		{"~", home},
		{"~/skills/goray", filepath.Join(home, "skills", "goray")},
		{"./relative.json", filepath.Join(cwd, "relative.json")},
		{filepath.Join(cwd, "absolute.json"), filepath.Join(cwd, "absolute.json")},
	}
	for _, tc := range cases {
		got, err := ExpandPath(env, tc.raw)
		if err != nil {
			t.Fatal(err)
		}
		if got != tc.want {
			t.Fatalf("ExpandPath(%q) = %q, want %q", tc.raw, got, tc.want)
		}
	}
	windowsEnv := mapEnv("windows", `C:\work\repo`, map[string]string{"USERPROFILE": `C:\Users\Alice`})
	got, err := ExpandPath(windowsEnv, `~\custom.json`)
	if err != nil {
		t.Fatal(err)
	}
	if want := `C:\Users\Alice\custom.json`; got != want {
		t.Fatalf("ExpandPath windows = %q, want %q", got, want)
	}
	got, err = ExpandPath(windowsEnv, `C:\work\custom.json`)
	if err != nil {
		t.Fatal(err)
	}
	if want := `C:\work\custom.json`; got != want {
		t.Fatalf("ExpandPath windows absolute = %q, want %q", got, want)
	}
	rootEnv := mapEnv("windows", `C:\work\repo`, map[string]string{"USERPROFILE": `C:\Users\Alice`})
	got, err = ExpandPath(rootEnv, `C:\`)
	if err != nil {
		t.Fatal(err)
	}
	if want := `C:\`; got != want {
		t.Fatalf("ExpandPath windows drive root = %q, want %q", got, want)
	}
	uncEnv := mapEnv("windows", `\\server\share\repo`, map[string]string{"USERPROFILE": `\\server\share\Alice`})
	got, err = ExpandPath(uncEnv, `~`)
	if err != nil {
		t.Fatal(err)
	}
	if want := `\\server\share\Alice`; got != want {
		t.Fatalf("ExpandPath windows UNC = %q, want %q", got, want)
	}
}

func TestInferFormat(t *testing.T) {
	cases := map[string]string{
		filepath.Join("tmp", "opencode.json"):                   FormatOpenCode,
		filepath.Join("tmp", "opencode.jsonc"):                  FormatOpenCode,
		filepath.Join("tmp", "config.toml"):                     FormatCodex,
		filepath.Join("tmp", "mcp_config.json"):                 FormatAntigravity,
		filepath.Join("tmp", ".mcp.json"):                       FormatClaude,
		filepath.Join("tmp", ".claude.json"):                    FormatClaude,
		filepath.Join("tmp", ".cursor", "mcp.json"):             FormatCursor,
		filepath.Join("tmp", ".gemini", "settings.json"):        FormatGemini,
		filepath.Join("tmp", ".agents", "mcp.json"):             FormatAgents,
		filepath.Join("tmp", "custom.json"):                     FormatGeneric,
		`C:\Users\Alice\.cursor\mcp.json`:                       FormatCursor,
		`C:\Users\Alice\.gemini\settings.json`:                  FormatGemini,
		`C:\Users\Alice\.agents\mcp_config.json`:                FormatAntigravity,
		`C:\Users\Alice\AppData\Roaming\opencode\opencode.json`: FormatOpenCode,
	}
	for input, want := range cases {
		if got := InferFormat(input); got != want {
			t.Fatalf("InferFormat(%q) = %q, want %q", input, got, want)
		}
	}
}

func TestSelectionHelpers(t *testing.T) {
	got := SplitSelection("opencode, claude cursor")
	want := []string{"opencode", "claude", "cursor"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("SplitSelection = %v, want %v", got, want)
	}
	for _, token := range []string{"~", "~/skills", "/tmp/config.json", "./opencode.json", "../x.json", `C:\config.json`} {
		if !IsPathToken(token) {
			t.Fatalf("IsPathToken(%q) = false, want true", token)
		}
	}
	for _, token := range []string{"opencode", "claude", "all", "detected", "1"} {
		if IsPathToken(token) {
			t.Fatalf("IsPathToken(%q) = true, want false", token)
		}
	}
	if !IsSinglePathSelection("./custom.json") {
		t.Fatal("single path selection not detected")
	}
	if IsSinglePathSelection("./a.json,./b.json") {
		t.Fatal("comma path selection treated as single path")
	}
}

func TestDetectAndInstalledTargets(t *testing.T) {
	home := t.TempDir()
	configHome := filepath.Join(home, ".config")
	project := t.TempDir()
	env := mapEnv("linux", project, map[string]string{
		"HOME":            home,
		"XDG_CONFIG_HOME": configHome,
		"PATH":            "",
	})
	if err := os.MkdirAll(filepath.Join(home, ".cursor"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(home, ".agents"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(configHome, "opencode"), 0o755); err != nil {
		t.Fatal(err)
	}
	detected := DetectMCPTargets(env)
	for _, want := range []string{TargetOpenCode, TargetCursor, TargetAgents} {
		if !containsString(detected, want) {
			t.Fatalf("detected = %v, missing %q", detected, want)
		}
	}
	if containsString(detected, TargetCodex) {
		t.Fatalf("detected = %v, unexpected codex", detected)
	}
	skillDetected := DetectSkillTargets(env)
	for _, want := range []string{TargetOpenCode, TargetCursor, TargetAgents} {
		if !containsString(skillDetected, want) {
			t.Fatalf("skill detected = %v, missing %q", skillDetected, want)
		}
	}
	claudePath, err := MCPConfigPath(TargetClaude, "global", env)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := InstallMCP(MCPOptions{
		Path: claudePath, Format: FormatClaude, Name: "goray",
		Command: "/usr/local/bin/goray", Args: []string{"serve"},
	}); err != nil {
		t.Fatal(err)
	}
	installed := InstalledMCPTargets(env, "global", "goray")
	if !containsString(installed, TargetClaude) {
		t.Fatalf("installed = %v, missing claude", installed)
	}
	if containsString(installed, TargetCursor) {
		t.Fatalf("installed = %v, unexpected cursor", installed)
	}
}

func TestValidName(t *testing.T) {
	for _, name := range []string{"goray", "my-server_2", "A"} {
		if !ValidName(name) {
			t.Fatalf("ValidName(%q) = false", name)
		}
	}
	for _, name := range []string{"", "has space", "bad/name", "bad.name", "é"} {
		if ValidName(name) {
			t.Fatalf("ValidName(%q) = true", name)
		}
	}
}
