// Package install implements cross-platform installation and removal of goray
// MCP client configuration and the embedded agent skill.
package install

import (
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"strings"
	"unicode"
)

// Env captures the environment used to resolve configuration and skill paths.
// Tests inject a GOOS, environment lookup, and working directory so path
// resolution can be exercised on every platform.
type Env struct {
	GOOS   string
	Getenv func(string) string
	Cwd    string
}

// OSEnv returns an Env backed by the current process.
func OSEnv() Env {
	cwd, _ := os.Getwd()
	return Env{GOOS: runtime.GOOS, Getenv: os.Getenv, Cwd: cwd}
}

func (e Env) lookup(key string) string {
	if e.Getenv == nil {
		return ""
	}
	return e.Getenv(key)
}

// MCPTargets lists supported MCP client targets in canonical order.
var MCPTargets = []string{
	TargetOpenCode,
	TargetClaude,
	TargetCodex,
	TargetCursor,
	TargetGemini,
	TargetAntigravity,
	TargetAgents,
}

// MCPFormats lists supported configuration formats in canonical order.
var MCPFormats = []string{
	FormatOpenCode,
	FormatClaude,
	FormatCodex,
	FormatCursor,
	FormatGemini,
	FormatAntigravity,
	FormatAgents,
	FormatGeneric,
}

// SkillTargets lists supported skill installation targets in canonical order.
var SkillTargets = []string{
	TargetOpenCode,
	TargetClaude,
	TargetCodex,
	TargetCursor,
	TargetGemini,
	TargetAgents,
}

// Target and format names shared by MCP and skill installers.
const (
	TargetOpenCode    = "opencode"
	TargetClaude      = "claude"
	TargetCodex       = "codex"
	TargetCursor      = "cursor"
	TargetGemini      = "gemini"
	TargetAntigravity = "antigravity"
	TargetAgents      = "agents"
	FormatOpenCode    = "opencode"
	FormatClaude      = "claude"
	FormatCodex       = "codex"
	FormatCursor      = "cursor"
	FormatGemini      = "gemini"
	FormatAntigravity = "antigravity"
	FormatAgents      = "agents"
	FormatGeneric     = "generic"
)

// IsMCPTarget reports whether name is a supported MCP client target.
func IsMCPTarget(name string) bool {
	for _, target := range MCPTargets {
		if name == target {
			return true
		}
	}
	return false
}

// IsSkillTarget reports whether name is a supported skill target.
func IsSkillTarget(name string) bool {
	for _, target := range SkillTargets {
		if name == target {
			return true
		}
	}
	return false
}

// IsFormat reports whether name is a supported configuration format.
func IsFormat(name string) bool {
	for _, format := range MCPFormats {
		if name == format {
			return true
		}
	}
	return false
}

// ValidName reports whether name is a safe MCP server or skill name.
func ValidName(name string) bool {
	if name == "" {
		return false
	}
	for _, r := range name {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' || r == '-' {
			continue
		}
		return false
	}
	return true
}

func joinPath(goos, base string, elem ...string) string {
	if goos == "windows" && strings.Contains(base, `\`) && !strings.Contains(base, "/") {
		parts := append([]string{strings.TrimRight(base, `\`)}, elem...)
		return strings.Join(parts, `\`)
	}
	parts := append([]string{base}, elem...)
	return filepath.Join(parts...)
}

func isAbsPath(goos, p string) bool {
	if filepath.IsAbs(p) {
		return true
	}
	if goos != "windows" {
		return false
	}
	if len(p) >= 3 && isASCIIAlpha(p[0]) && p[1] == ':' && (p[2] == '\\' || p[2] == '/') {
		return true
	}
	return strings.HasPrefix(p, `\\`)
}

func isASCIIAlpha(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z')
}

func cleanPath(goos, p string) string {
	if goos != "windows" || !strings.Contains(p, `\`) {
		return filepath.Clean(p)
	}
	unc := strings.HasPrefix(p, `\\`)
	slashed := strings.ReplaceAll(p, `\`, "/")
	driveRoot := len(slashed) >= 3 && isASCIIAlpha(slashed[0]) && slashed[1] == ':' && slashed[2] == '/'
	cleaned := path.Clean(slashed)
	if driveRoot && len(cleaned) == 2 && cleaned[1] == ':' {
		cleaned += "/"
	}
	out := strings.ReplaceAll(cleaned, "/", `\`)
	if unc && !strings.HasPrefix(out, `\\`) {
		out = `\` + out
	}
	return out
}

func cleanBase(env Env, raw string) string {
	cleaned := cleanPath(env.GOOS, raw)
	if !isAbsPath(env.GOOS, cleaned) && env.Cwd != "" {
		return joinPath(env.GOOS, env.Cwd, cleaned)
	}
	return cleaned
}

// HomeDir resolves the user's home directory using the platform's conventional
// environment variables (HOME on Unix, USERPROFILE on Windows).
func HomeDir(env Env) (string, error) {
	if env.GOOS == "windows" {
		if home := env.lookup("USERPROFILE"); home != "" {
			return cleanBase(env, home), nil
		}
		if home := env.lookup("HOME"); home != "" {
			return cleanBase(env, home), nil
		}
	} else {
		if home := env.lookup("HOME"); home != "" {
			return cleanBase(env, home), nil
		}
		if home := env.lookup("USERPROFILE"); home != "" {
			return cleanBase(env, home), nil
		}
	}
	return "", errors.New("cannot determine home directory (set HOME or USERPROFILE)")
}

// ConfigHome resolves the user configuration directory. OpenCode uses
// XDG_CONFIG_HOME (or ~/.config) on Unix and %APPDATA% on Windows.
func ConfigHome(env Env) (string, error) {
	if env.GOOS == "windows" {
		if appData := env.lookup("APPDATA"); appData != "" {
			return cleanBase(env, appData), nil
		}
		if xdg := env.lookup("XDG_CONFIG_HOME"); xdg != "" {
			return cleanBase(env, xdg), nil
		}
		home, err := HomeDir(env)
		if err != nil {
			return "", err
		}
		return joinPath(env.GOOS, home, "AppData", "Roaming"), nil
	}
	if xdg := env.lookup("XDG_CONFIG_HOME"); xdg != "" {
		return cleanBase(env, xdg), nil
	}
	home, err := HomeDir(env)
	if err != nil {
		return "", err
	}
	return joinPath(env.GOOS, home, ".config"), nil
}

func claudeConfigDir(env Env) (string, error) {
	if dir := env.lookup("CLAUDE_CONFIG_DIR"); dir != "" {
		return cleanBase(env, dir), nil
	}
	home, err := HomeDir(env)
	if err != nil {
		return "", err
	}
	return joinPath(env.GOOS, home, ".claude"), nil
}

func claudeStatePath(env Env) (string, error) {
	if dir := env.lookup("CLAUDE_CONFIG_DIR"); dir != "" {
		return joinPath(env.GOOS, cleanBase(env, dir), ".claude.json"), nil
	}
	home, err := HomeDir(env)
	if err != nil {
		return "", err
	}
	return joinPath(env.GOOS, home, ".claude.json"), nil
}

func codexHome(env Env) (string, error) {
	if dir := env.lookup("CODEX_HOME"); dir != "" {
		return cleanBase(env, dir), nil
	}
	home, err := HomeDir(env)
	if err != nil {
		return "", err
	}
	return joinPath(env.GOOS, home, ".codex"), nil
}

func expandTilde(env Env, raw string) (string, error) {
	if raw == "~" {
		return HomeDir(env)
	}
	if strings.HasPrefix(raw, "~/") || strings.HasPrefix(raw, `~\`) {
		home, err := HomeDir(env)
		if err != nil {
			return "", err
		}
		return joinPath(env.GOOS, home, raw[2:]), nil
	}
	return raw, nil
}

// ExpandPath expands a leading tilde and resolves a relative path against the
// environment's working directory.
func ExpandPath(env Env, raw string) (string, error) {
	if raw == "" {
		return "", nil
	}
	expanded, err := expandTilde(env, raw)
	if err != nil {
		return "", err
	}
	if isAbsPath(env.GOOS, expanded) {
		return cleanPath(env.GOOS, expanded), nil
	}
	if env.Cwd == "" {
		return cleanPath(env.GOOS, expanded), nil
	}
	return cleanPath(env.GOOS, joinPath(env.GOOS, env.Cwd, expanded)), nil
}

func projectBase(env Env) string {
	if env.Cwd == "" {
		return "."
	}
	return env.Cwd
}

// MCPConfigPath resolves the configuration file for an MCP target and scope.
func MCPConfigPath(target, scope string, env Env) (string, error) {
	if scope != "global" && scope != "project" {
		return "", fmt.Errorf("invalid scope %q (use global or project)", scope)
	}
	switch target {
	case TargetOpenCode:
		if override := env.lookup("OPENCODE_CONFIG"); override != "" {
			return ExpandPath(env, override)
		}
		if scope == "project" {
			return joinPath(env.GOOS, projectBase(env), "opencode.json"), nil
		}
		configHome, err := ConfigHome(env)
		if err != nil {
			return "", err
		}
		return joinPath(env.GOOS, configHome, "opencode", "opencode.json"), nil
	case TargetClaude:
		if scope == "project" {
			return joinPath(env.GOOS, projectBase(env), ".mcp.json"), nil
		}
		return claudeStatePath(env)
	case TargetCodex:
		if scope == "project" {
			return joinPath(env.GOOS, projectBase(env), ".codex", "config.toml"), nil
		}
		home, err := codexHome(env)
		if err != nil {
			return "", err
		}
		return joinPath(env.GOOS, home, "config.toml"), nil
	case TargetCursor:
		if scope == "project" {
			return joinPath(env.GOOS, projectBase(env), ".cursor", "mcp.json"), nil
		}
		home, err := HomeDir(env)
		if err != nil {
			return "", err
		}
		return joinPath(env.GOOS, home, ".cursor", "mcp.json"), nil
	case TargetGemini:
		if scope == "project" {
			return joinPath(env.GOOS, projectBase(env), ".gemini", "settings.json"), nil
		}
		home, err := HomeDir(env)
		if err != nil {
			return "", err
		}
		return joinPath(env.GOOS, home, ".gemini", "settings.json"), nil
	case TargetAntigravity:
		if scope == "project" {
			return joinPath(env.GOOS, projectBase(env), ".agents", "mcp_config.json"), nil
		}
		home, err := HomeDir(env)
		if err != nil {
			return "", err
		}
		return joinPath(env.GOOS, home, ".gemini", "config", "mcp_config.json"), nil
	case TargetAgents:
		if scope == "project" {
			return joinPath(env.GOOS, projectBase(env), ".agents", "mcp.json"), nil
		}
		home, err := HomeDir(env)
		if err != nil {
			return "", err
		}
		return joinPath(env.GOOS, home, ".agents", "mcp.json"), nil
	default:
		return "", fmt.Errorf("unknown MCP target %q", target)
	}
}

// SkillDir resolves the base directory that receives the skill directory for
// a target. The installed skill lives at <base>/<name>.
func SkillDir(target string, env Env) (string, error) {
	switch target {
	case TargetOpenCode:
		configHome, err := ConfigHome(env)
		if err != nil {
			return "", err
		}
		return joinPath(env.GOOS, configHome, "opencode", "skills"), nil
	case TargetClaude:
		dir, err := claudeConfigDir(env)
		if err != nil {
			return "", err
		}
		return joinPath(env.GOOS, dir, "skills"), nil
	case TargetCodex:
		home, err := codexHome(env)
		if err != nil {
			return "", err
		}
		return joinPath(env.GOOS, home, "skills"), nil
	case TargetCursor:
		home, err := HomeDir(env)
		if err != nil {
			return "", err
		}
		return joinPath(env.GOOS, home, ".cursor", "skills"), nil
	case TargetGemini:
		home, err := HomeDir(env)
		if err != nil {
			return "", err
		}
		return joinPath(env.GOOS, home, ".gemini", "skills"), nil
	case TargetAgents:
		home, err := HomeDir(env)
		if err != nil {
			return "", err
		}
		return joinPath(env.GOOS, home, ".agents", "skills"), nil
	default:
		return "", fmt.Errorf("unknown skill target %q", target)
	}
}

// InferFormat guesses a config format from a file path using the same rules
// as the historical Makefile installer.
func InferFormat(configPath string) string {
	normalized := filepath.ToSlash(configPath)
	normalized = strings.ReplaceAll(normalized, `\`, "/")
	switch {
	case strings.HasSuffix(normalized, "opencode.json"), strings.HasSuffix(normalized, "opencode.jsonc"):
		return FormatOpenCode
	case strings.HasSuffix(normalized, "config.toml"):
		return FormatCodex
	case strings.HasSuffix(normalized, "mcp_config.json"):
		return FormatAntigravity
	case strings.HasSuffix(normalized, ".mcp.json"), strings.HasSuffix(normalized, "claude.json"):
		return FormatClaude
	case strings.Contains(normalized, "/.cursor/"):
		return FormatCursor
	case strings.Contains(normalized, "/.gemini/"):
		return FormatGemini
	case strings.Contains(normalized, "/.agents/"):
		return FormatAgents
	default:
		return FormatGeneric
	}
}

// IsPathToken reports whether a selection token looks like a filesystem path
// rather than a target name.
func IsPathToken(token string) bool {
	if token == "~" || strings.HasPrefix(token, "~/") || strings.HasPrefix(token, `~\`) {
		return true
	}
	if strings.HasPrefix(token, "/") || strings.HasPrefix(token, "./") || strings.HasPrefix(token, "../") ||
		strings.HasPrefix(token, `.\`) || strings.HasPrefix(token, `..\`) {
		return true
	}
	if len(token) >= 3 && isASCIIAlpha(token[0]) && token[1] == ':' && (token[2] == '\\' || token[2] == '/') {
		return true
	}
	return filepath.IsAbs(token)
}

func pathExistsDir(p string) bool {
	info, err := os.Stat(p)
	return err == nil && info.IsDir()
}

func pathExistsFile(p string) bool {
	info, err := os.Stat(p)
	return err == nil && !info.IsDir()
}

func pathExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

func hasCommand(env Env, name string) bool {
	pathEnv := env.lookup("PATH")
	if pathEnv == "" {
		return false
	}
	sep := ":"
	if env.GOOS == "windows" {
		sep = ";"
	}
	exts := []string{""}
	if env.GOOS == "windows" {
		exts = []string{".exe", ".cmd", ".bat", ".com", ""}
	}
	for _, dir := range strings.Split(pathEnv, sep) {
		if dir == "" {
			continue
		}
		for _, ext := range exts {
			candidate := joinPath(env.GOOS, dir, name+ext)
			info, err := os.Stat(candidate)
			if err == nil && !info.IsDir() {
				return true
			}
		}
	}
	return false
}

type detectPaths struct {
	cwd         string
	configHome  string
	home        string
	claudeDir   string
	claudeState string
	codexDir    string
}

func detectOpenCode(env Env, p detectPaths) bool {
	return (p.configHome != "" && pathExistsDir(joinPath(env.GOOS, p.configHome, "opencode"))) ||
		pathExistsFile(joinPath(env.GOOS, p.cwd, "opencode.json")) ||
		pathExistsFile(joinPath(env.GOOS, p.cwd, "opencode.jsonc")) ||
		pathExistsDir(joinPath(env.GOOS, p.cwd, ".opencode")) ||
		hasCommand(env, "opencode")
}

func detectClaude(env Env, p detectPaths) bool {
	return (p.claudeDir != "" && pathExistsDir(p.claudeDir)) ||
		(p.claudeState != "" && pathExistsFile(p.claudeState)) ||
		pathExistsFile(joinPath(env.GOOS, p.cwd, ".mcp.json")) ||
		pathExistsDir(joinPath(env.GOOS, p.cwd, ".claude")) ||
		hasCommand(env, "claude")
}

func detectCodex(env Env, p detectPaths) bool {
	return (p.codexDir != "" && pathExistsDir(p.codexDir)) ||
		pathExistsDir(joinPath(env.GOOS, p.cwd, ".codex")) ||
		hasCommand(env, "codex")
}

func detectCursor(env Env, p detectPaths) bool {
	return (p.home != "" && pathExistsDir(joinPath(env.GOOS, p.home, ".cursor"))) ||
		pathExistsDir(joinPath(env.GOOS, p.cwd, ".cursor")) ||
		pathExistsDir("/Applications/Cursor.app")
}

func detectGemini(env Env, p detectPaths) bool {
	return (p.home != "" && pathExistsDir(joinPath(env.GOOS, p.home, ".gemini"))) ||
		pathExistsDir(joinPath(env.GOOS, p.cwd, ".gemini")) ||
		hasCommand(env, "gemini")
}

func detectAntigravity(env Env, p detectPaths) bool {
	return (p.home != "" && (pathExistsDir(joinPath(env.GOOS, p.home, ".gemini", "antigravity")) ||
		pathExistsDir(joinPath(env.GOOS, p.home, ".gemini", "antigravity-cli")) ||
		pathExistsFile(joinPath(env.GOOS, p.home, ".gemini", "config", "mcp_config.json")))) ||
		pathExistsFile(joinPath(env.GOOS, p.cwd, ".agents", "mcp_config.json")) ||
		pathExistsDir("/Applications/Antigravity.app") ||
		hasCommand(env, "antigravity")
}

func detectAgents(env Env, p detectPaths) bool {
	return (p.home != "" && pathExistsDir(joinPath(env.GOOS, p.home, ".agents"))) ||
		pathExistsDir(joinPath(env.GOOS, p.cwd, ".agents"))
}

func mcpTargetDetected(target string, env Env, p detectPaths) bool {
	switch target {
	case TargetOpenCode:
		return detectOpenCode(env, p)
	case TargetClaude:
		return detectClaude(env, p)
	case TargetCodex:
		return detectCodex(env, p)
	case TargetCursor:
		return detectCursor(env, p)
	case TargetGemini:
		return detectGemini(env, p)
	case TargetAntigravity:
		return detectAntigravity(env, p)
	case TargetAgents:
		return detectAgents(env, p)
	default:
		return false
	}
}

// DetectMCPTargets returns the MCP targets whose client or config appears to
// be installed in the environment or working directory.
func DetectMCPTargets(env Env) []string {
	p := detectPaths{cwd: projectBase(env)}
	p.configHome, _ = ConfigHome(env)
	p.home, _ = HomeDir(env)
	p.claudeDir, _ = claudeConfigDir(env)
	p.claudeState, _ = claudeStatePath(env)
	p.codexDir, _ = codexHome(env)
	var detected []string
	for _, target := range MCPTargets {
		if mcpTargetDetected(target, env, p) {
			detected = append(detected, target)
		}
	}
	return detected
}

// DetectSkillTargets returns the skill targets whose client config directory
// exists in the environment.
func DetectSkillTargets(env Env) []string {
	var detected []string
	for _, target := range SkillTargets {
		dir, err := SkillDir(target, env)
		if err != nil {
			continue
		}
		if pathExistsDir(filepath.Dir(dir)) {
			detected = append(detected, target)
		}
	}
	return detected
}

// SkillInstallStatus reports the installed state of a skill directory:
// "installed", "symlink", "broken symlink", or "" when absent.
func SkillInstallStatus(dest string) string {
	info, err := os.Lstat(dest)
	if err != nil {
		return ""
	}
	if info.Mode()&os.ModeSymlink != 0 {
		if pathExists(dest) {
			return "symlink"
		}
		return "broken symlink"
	}
	return "installed"
}

// InstalledMCPTargets returns the MCP targets whose config already contains
// the named server entry for the given scope. Unreadable or invalid configs
// are treated as not installed, matching the historical installer detection.
func InstalledMCPTargets(env Env, scope, name string) []string {
	var installed []string
	for _, target := range MCPTargets {
		configPath, err := MCPConfigPath(target, scope, env)
		if err != nil {
			continue
		}
		ok, statusErr := StatusMCP(configPath, target, name)
		if statusErr == nil && ok {
			installed = append(installed, target)
		}
	}
	return installed
}

// InstalledSkillTargets returns the skill targets where the named skill is
// already installed.
func InstalledSkillTargets(env Env, name string) []string {
	var installed []string
	for _, target := range SkillTargets {
		dir, err := SkillDir(target, env)
		if err != nil {
			continue
		}
		if SkillInstallStatus(joinPath(env.GOOS, dir, name)) != "" {
			installed = append(installed, target)
		}
	}
	return installed
}

func splitSelection(selection string) []string {
	return strings.FieldsFunc(selection, func(r rune) bool {
		return r == ',' || unicode.IsSpace(r)
	})
}

// SplitSelection splits a comma- or space-separated selection string.
func SplitSelection(selection string) []string {
	return splitSelection(selection)
}

func isSinglePathSelection(selection string) bool {
	trimmed := strings.TrimSpace(selection)
	if trimmed == "" || strings.Contains(trimmed, ",") {
		return false
	}
	return IsPathToken(trimmed)
}

// IsSinglePathSelection reports whether a selection string is a single custom
// path (without comma-separated alternatives).
func IsSinglePathSelection(selection string) bool {
	return isSinglePathSelection(selection)
}
