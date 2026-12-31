package install

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"unicode"

	toml "github.com/pelletier/go-toml/v2"
)

const openCodeSchema = "https://opencode.ai/config.json"

// FileResult describes a configuration file edit, including the full resulting
// content so callers can print an exact dry-run preview.
type FileResult struct {
	Path    string
	Existed bool
	Changed bool
	Content string
}

// MCPOptions configures an MCP configuration install.
type MCPOptions struct {
	Path           string
	Format         string
	Name           string
	Command        string
	Args           []string
	Cwd            string
	DryRun         bool
	ExplicitConfig bool
}

type fileState struct {
	resolved string
	existed  bool
	mode     fs.FileMode
	text     string
}

func checkEditable(path string) error {
	if strings.EqualFold(filepath.Ext(path), ".jsonc") {
		return fmt.Errorf("%s is JSONC; goray edits JSON only; use the client's own MCP command or convert the file to JSON", path)
	}
	return nil
}

func checkOpenCodeSibling(path string) error {
	if pathExists(path) {
		return nil
	}
	if !strings.HasSuffix(strings.ToLower(path), ".json") {
		return nil
	}
	sibling := path[:len(path)-len(".json")] + ".jsonc"
	if pathExistsFile(sibling) {
		return fmt.Errorf("found %s; refusing to create %s beside it; add the server manually, or pass --config %s", sibling, path, path)
	}
	return nil
}

// resolveWritable follows a final symlink so atomic replacement preserves
// dotfile-manager links instead of replacing them with a regular file.
func resolveWritable(path string) (string, error) {
	info, err := os.Lstat(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return path, nil
		}
		return "", fmt.Errorf("%s: %w", path, err)
	}
	if info.Mode()&os.ModeSymlink == 0 {
		return path, nil
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", fmt.Errorf("%s: broken symlink: %w", path, err)
	}
	return resolved, nil
}

func loadFile(path string) (fileState, error) {
	resolved, err := resolveWritable(path)
	if err != nil {
		return fileState{}, err
	}
	data, err := os.ReadFile(resolved)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return fileState{resolved: resolved}, nil
		}
		return fileState{}, fmt.Errorf("%s: %w", resolved, err)
	}
	info, err := os.Stat(resolved)
	if err != nil {
		return fileState{}, fmt.Errorf("%s: %w", resolved, err)
	}
	text := strings.TrimPrefix(string(data), "\ufeff")
	return fileState{resolved: resolved, existed: true, mode: info.Mode().Perm(), text: text}, nil
}

func writeFileAtomic(path, text string, mode fs.FileMode, existed bool) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	tmp, err := os.CreateTemp(dir, "."+filepath.Base(path)+".*")
	if err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	tmpName := tmp.Name()
	defer func() { _ = os.Remove(tmpName) }()
	if _, err := tmp.WriteString(text); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("%s: %w", path, err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	perm := mode.Perm()
	if !existed || perm == 0 {
		if perm == 0 {
			perm = 0o600
		}
	}
	if err := os.Chmod(tmpName, perm); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	if err := os.Rename(tmpName, path); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	return nil
}

func decodeJSONObject(path, text string) (map[string]any, error) {
	if strings.TrimSpace(text) == "" {
		return map[string]any{}, nil
	}
	decoder := json.NewDecoder(strings.NewReader(text))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		return nil, fmt.Errorf("%s: invalid JSON: %w", path, err)
	}
	var trailing any
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		if err == nil {
			return nil, fmt.Errorf("%s: invalid JSON: unexpected trailing value", path)
		}
		return nil, fmt.Errorf("%s: invalid JSON: %w", path, err)
	}
	object, ok := value.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("%s: root must be a JSON object", path)
	}
	return object, nil
}

func marshalJSON(data map[string]any) (string, error) {
	var buffer bytes.Buffer
	encoder := json.NewEncoder(&buffer)
	encoder.SetEscapeHTML(false)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(data); err != nil {
		return "", err
	}
	return buffer.String(), nil
}

func objectChild(parent map[string]any, key string) (map[string]any, error) {
	value, ok := parent[key]
	if !ok || value == nil {
		child := map[string]any{}
		parent[key] = child
		return child, nil
	}
	child, ok := value.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("%q must be a JSON object", key)
	}
	return child, nil
}

func jsonEntry(format, command string, args []string, cwd string) map[string]any {
	cleanArgs := append([]string{}, args...)
	switch format {
	case FormatOpenCode:
		cmd := append([]string{command}, cleanArgs...)
		return map[string]any{"type": "local", "command": cmd}
	case FormatClaude, FormatAgents:
		return map[string]any{"type": "stdio", "command": command, "args": cleanArgs}
	case FormatAntigravity:
		// Antigravity spawns stdio servers with cwd "/" and does not send MCP
		// roots. Prefer an explicit cwd; only fall back to the positional
		// ${workspaceFolder} argument when no cwd was requested, because a
		// literal ${workspaceFolder} would override cwd.
		if cwd == "" && slices.Equal(cleanArgs, []string{"serve"}) {
			cleanArgs = []string{"serve", "${workspaceFolder}"}
		}
		entry := map[string]any{"command": command, "args": cleanArgs, "disabled": false}
		if cwd != "" {
			entry["cwd"] = cwd
		}
		return entry
	default:
		return map[string]any{"command": command, "args": cleanArgs}
	}
}

func jsonInstall(data map[string]any, format, name, command string, args []string, cwd string) error {
	if format == FormatOpenCode {
		mcp, err := objectChild(data, "mcp")
		if err != nil {
			return err
		}
		servers, err := objectChild(mcp, "servers")
		if err != nil {
			return err
		}
		// Remove the pre-V2 layout so the same server is not configured twice.
		delete(mcp, name)
		servers[name] = jsonEntry(format, command, args, cwd)
		if _, ok := data["$schema"]; !ok {
			data["$schema"] = openCodeSchema
		}
		return nil
	}
	servers, err := objectChild(data, "mcpServers")
	if err != nil {
		return err
	}
	servers[name] = jsonEntry(format, command, args, cwd)
	return nil
}

func jsonUninstall(data map[string]any, format, name string) bool {
	removed := false
	if format == FormatOpenCode {
		if mcp, ok := data["mcp"].(map[string]any); ok {
			if servers, ok := mcp["servers"].(map[string]any); ok {
				if _, ok := servers[name]; ok {
					delete(servers, name)
					removed = true
					if len(servers) == 0 {
						delete(mcp, "servers")
					}
				}
			}
			if _, ok := mcp[name]; ok {
				delete(mcp, name)
				removed = true
			}
			if len(mcp) == 0 {
				delete(data, "mcp")
			}
		}
		return removed
	}
	if servers, ok := data["mcpServers"].(map[string]any); ok {
		if _, ok := servers[name]; ok {
			delete(servers, name)
			removed = true
			if len(servers) == 0 {
				delete(data, "mcpServers")
			}
		}
	}
	return removed
}

func jsonStatus(data map[string]any, format, name string) bool {
	if format == FormatOpenCode {
		mcp, ok := data["mcp"].(map[string]any)
		if !ok {
			return false
		}
		if servers, ok := mcp["servers"].(map[string]any); ok {
			if _, ok := servers[name]; ok {
				return true
			}
		}
		_, ok = mcp[name]
		return ok
	}
	servers, ok := data["mcpServers"].(map[string]any)
	if !ok {
		return false
	}
	_, ok = servers[name]
	return ok
}

// InstallMCP registers the named server in a JSON or TOML client config.
func InstallMCP(opts MCPOptions) (FileResult, error) {
	if !IsFormat(opts.Format) {
		return FileResult{}, fmt.Errorf("unknown config format %q", opts.Format)
	}
	if !ValidName(opts.Name) {
		return FileResult{}, fmt.Errorf("invalid MCP server name %q (use letters, digits, _ or -)", opts.Name)
	}
	if err := checkEditable(opts.Path); err != nil {
		return FileResult{}, err
	}
	if opts.Format == FormatOpenCode && !opts.ExplicitConfig {
		if err := checkOpenCodeSibling(opts.Path); err != nil {
			return FileResult{}, err
		}
	}
	if opts.Format == FormatCodex {
		return codexInstallFile(opts)
	}
	state, err := loadFile(opts.Path)
	if err != nil {
		return FileResult{}, err
	}
	data, err := decodeJSONObject(state.resolved, state.text)
	if err != nil {
		return FileResult{}, err
	}
	if err := jsonInstall(data, opts.Format, opts.Name, opts.Command, opts.Args, opts.Cwd); err != nil {
		return FileResult{}, fmt.Errorf("%s: %w", state.resolved, err)
	}
	updated, err := marshalJSON(data)
	if err != nil {
		return FileResult{}, fmt.Errorf("%s: %w", state.resolved, err)
	}
	result := FileResult{
		Path:    opts.Path,
		Existed: state.existed,
		Changed: updated != state.text,
		Content: updated,
	}
	if !opts.DryRun && result.Changed {
		if err := writeFileAtomic(state.resolved, updated, state.mode, state.existed); err != nil {
			return FileResult{}, err
		}
	}
	return result, nil
}

// UninstallMCP removes only the named server entry from a JSON or TOML client
// config, cleaning up empty containers left behind by the removal.
func UninstallMCP(path, format, name string, dryRun bool) (FileResult, error) {
	if !IsFormat(format) {
		return FileResult{}, fmt.Errorf("unknown config format %q", format)
	}
	if !ValidName(name) {
		return FileResult{}, fmt.Errorf("invalid MCP server name %q (use letters, digits, _ or -)", name)
	}
	if err := checkEditable(path); err != nil {
		return FileResult{}, err
	}
	if format == FormatCodex {
		return codexUninstallFile(path, name, dryRun)
	}
	state, err := loadFile(path)
	if err != nil {
		return FileResult{}, err
	}
	if !state.existed {
		return FileResult{Path: path}, nil
	}
	data, err := decodeJSONObject(state.resolved, state.text)
	if err != nil {
		return FileResult{}, err
	}
	if !jsonUninstall(data, format, name) {
		return FileResult{Path: path, Existed: true, Content: state.text}, nil
	}
	updated, err := marshalJSON(data)
	if err != nil {
		return FileResult{}, fmt.Errorf("%s: %w", state.resolved, err)
	}
	result := FileResult{Path: path, Existed: true, Changed: true, Content: updated}
	if !dryRun {
		if err := writeFileAtomic(state.resolved, updated, state.mode, state.existed); err != nil {
			return FileResult{}, err
		}
	}
	return result, nil
}

// StatusMCP reports whether the named server is present in a client config.
func StatusMCP(path, format, name string) (bool, error) {
	if !IsFormat(format) {
		return false, fmt.Errorf("unknown config format %q", format)
	}
	if format == FormatCodex {
		return codexStatusFile(path, name)
	}
	state, err := loadFile(path)
	if err != nil {
		return false, err
	}
	if !state.existed || strings.TrimSpace(state.text) == "" {
		return false, nil
	}
	data, err := decodeJSONObject(state.resolved, state.text)
	if err != nil {
		return false, err
	}
	return jsonStatus(data, format, name), nil
}

var (
	tomlHeaderPattern = regexp.MustCompile(`^\s*\[\[?\s*([^\]]+?)\s*\]\]?\s*(?:#.*)?$`)
	inlineMCPPattern  = regexp.MustCompile(`^\s*mcp_servers\s*=`)
)

func splitTOMLKey(raw string) []string {
	var parts []string
	var buf strings.Builder
	var quote rune
	escaped := false
	for _, char := range strings.TrimSpace(raw) {
		switch {
		case quote != 0:
			switch {
			case escaped:
				buf.WriteRune(char)
				escaped = false
			case char == '\\' && quote == '"':
				escaped = true
			case char == quote:
				quote = 0
			default:
				buf.WriteRune(char)
			}
		case char == '\'' || char == '"':
			quote = char
		case char == '.':
			parts = append(parts, strings.TrimSpace(buf.String()))
			buf.Reset()
		case unicode.IsSpace(char):
		default:
			buf.WriteRune(char)
		}
	}
	parts = append(parts, strings.TrimSpace(buf.String()))
	return parts
}

func tomlHeaderPath(line string) []string {
	stripped := strings.TrimLeftFunc(line, unicode.IsSpace)
	if strings.HasPrefix(stripped, `["`) || strings.HasPrefix(stripped, `['`) {
		return nil
	}
	match := tomlHeaderPattern.FindStringSubmatch(line)
	if match == nil {
		return nil
	}
	return splitTOMLKey(match[1])
}

func codexMatch(header []string, name string) bool {
	return len(header) >= 2 && header[0] == "mcp_servers" && header[1] == name
}

func codexBlocks(lines []string, name string) [][2]int {
	var ranges [][2]int
	index := 0
	for index < len(lines) {
		header := tomlHeaderPath(lines[index])
		if header == nil || !codexMatch(header, name) {
			index++
			continue
		}
		end := index + 1
		for end < len(lines) && tomlHeaderPath(lines[end]) == nil {
			end++
		}
		ranges = append(ranges, [2]int{index, end})
		index = end
	}
	return ranges
}

func splitLines(text string) []string {
	if text == "" {
		return nil
	}
	var lines []string
	start := 0
	for index := 0; index < len(text); index++ {
		switch text[index] {
		case '\n':
			lines = append(lines, strings.TrimSuffix(text[start:index], "\r"))
			start = index + 1
		case '\r':
			lines = append(lines, text[start:index])
			if index+1 < len(text) && text[index+1] == '\n' {
				index++
			}
			start = index + 1
		}
	}
	if start < len(text) {
		lines = append(lines, text[start:])
	}
	return lines
}

func codexRemove(text, name string) string {
	lines := splitLines(text)
	ranges := codexBlocks(lines, name)
	for index := len(ranges) - 1; index >= 0; index-- {
		start, end := ranges[index][0], ranges[index][1]
		lines = append(lines[:start], lines[end:]...)
	}
	return strings.Join(lines, "\n")
}

func codexStatusFromText(path, text, name string) (bool, error) {
	if strings.TrimSpace(text) == "" {
		return false, nil
	}
	var document map[string]any
	if err := toml.Unmarshal([]byte(text), &document); err != nil {
		return false, fmt.Errorf("%s: invalid TOML: %w", path, err)
	}
	servers, ok := document["mcp_servers"].(map[string]any)
	if !ok {
		return false, nil
	}
	_, ok = servers[name]
	return ok, nil
}

func codexStatusFile(path, name string) (bool, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		return false, fmt.Errorf("%s: %w", path, err)
	}
	text := strings.TrimPrefix(string(data), "\ufeff")
	return codexStatusFromText(path, text, name)
}

func codexValidate(path, text, name string) error {
	var document map[string]any
	if err := toml.Unmarshal([]byte(text), &document); err != nil {
		return fmt.Errorf("%s: invalid TOML: %w", path, err)
	}
	servers, ok := document["mcp_servers"].(map[string]any)
	if !ok {
		return fmt.Errorf("%s: generated TOML is missing mcp_servers.%s", path, name)
	}
	if _, ok := servers[name]; !ok {
		return fmt.Errorf("%s: generated TOML is missing mcp_servers.%s", path, name)
	}
	return nil
}

func tomlString(value string) string {
	var out strings.Builder
	out.WriteByte('"')
	for _, char := range value {
		switch char {
		case '\\':
			out.WriteString(`\\`)
		case '"':
			out.WriteString(`\"`)
		case '\b':
			out.WriteString(`\b`)
		case '\t':
			out.WriteString(`\t`)
		case '\n':
			out.WriteString(`\n`)
		case '\f':
			out.WriteString(`\f`)
		case '\r':
			out.WriteString(`\r`)
		default:
			if char < 0x20 {
				fmt.Fprintf(&out, `\u%04x`, char)
			} else {
				out.WriteRune(char)
			}
		}
	}
	out.WriteByte('"')
	return out.String()
}

func codexRender(name, command string, args []string) string {
	lines := []string{
		"[mcp_servers." + tomlString(name) + "]",
		"command = " + tomlString(command),
	}
	if len(args) > 0 {
		rendered := make([]string, 0, len(args))
		for _, arg := range args {
			rendered = append(rendered, tomlString(arg))
		}
		lines = append(lines, fmt.Sprintf("args = [%s]", strings.Join(rendered, ", ")))
	}
	return strings.Join(lines, "\n")
}

func codexHasDottedKey(text, name string) bool {
	quoted := regexp.QuoteMeta(name)
	pattern := regexp.MustCompile(`^\s*(?:"` + quoted + `"|'` + quoted + `'|` + quoted + `)\s*(?:=|\.)`)
	topLevel := regexp.MustCompile(`^\s*mcp_servers\s*\.\s*(?:"` + quoted + `"|'` + quoted + `'|` + quoted + `)\s*(?:=|\.)`)
	var current []string
	for _, line := range splitLines(text) {
		if header := tomlHeaderPath(line); header != nil {
			current = header
			continue
		}
		if len(current) == 0 && topLevel.MatchString(line) {
			return true
		}
		if len(current) == 1 && current[0] == "mcp_servers" && pattern.MatchString(line) {
			return true
		}
	}
	return false
}

func codexInstallFile(opts MCPOptions) (FileResult, error) {
	state, err := loadFile(opts.Path)
	if err != nil {
		return FileResult{}, err
	}
	for _, line := range splitLines(state.text) {
		if inlineMCPPattern.MatchString(line) {
			return FileResult{}, fmt.Errorf("%s: mcp_servers is defined as an inline table; edit it manually", state.resolved)
		}
	}
	if codexHasDottedKey(state.text, opts.Name) {
		return FileResult{}, fmt.Errorf("%s: mcp_servers.%s is defined as a dotted key; edit it manually", state.resolved, opts.Name)
	}
	text := strings.TrimRightFunc(codexRemove(state.text, opts.Name), unicode.IsSpace)
	block := codexRender(opts.Name, opts.Command, opts.Args)
	updated := block + "\n"
	if text != "" {
		updated = text + "\n\n" + block + "\n"
	}
	if err := codexValidate(state.resolved, updated, opts.Name); err != nil {
		return FileResult{}, err
	}
	result := FileResult{
		Path:    opts.Path,
		Existed: state.existed,
		Changed: updated != state.text,
		Content: updated,
	}
	if !opts.DryRun && result.Changed {
		if err := writeFileAtomic(state.resolved, updated, state.mode, state.existed); err != nil {
			return FileResult{}, err
		}
	}
	return result, nil
}

func codexUninstallFile(path, name string, dryRun bool) (FileResult, error) {
	state, err := loadFile(path)
	if err != nil {
		return FileResult{}, err
	}
	if !state.existed {
		return FileResult{Path: path}, nil
	}
	status, err := codexStatusFromText(state.resolved, state.text, name)
	if err != nil {
		return FileResult{}, err
	}
	if !status {
		return FileResult{Path: path, Existed: true, Content: state.text}, nil
	}
	if len(codexBlocks(splitLines(state.text), name)) == 0 {
		return FileResult{}, fmt.Errorf("%s: mcp_servers.%s is not defined as a table; edit it manually", state.resolved, name)
	}
	updated := strings.TrimRightFunc(codexRemove(state.text, name), unicode.IsSpace)
	if updated != "" {
		updated += "\n"
		var document map[string]any
		if err := toml.Unmarshal([]byte(updated), &document); err != nil {
			return FileResult{}, fmt.Errorf("%s: invalid TOML: %w", state.resolved, err)
		}
	}
	result := FileResult{Path: path, Existed: true, Changed: true, Content: updated}
	if !dryRun {
		if err := writeFileAtomic(state.resolved, updated, state.mode, state.existed); err != nil {
			return FileResult{}, err
		}
	}
	return result, nil
}
