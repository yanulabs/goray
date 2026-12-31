package main

import (
	"bufio"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"unicode"

	"github.com/mattn/go-isatty"

	"github.com/yanulabs/goray/internal/install"
)

type mcpCLIOptions struct {
	action  string
	client  string
	scope   string
	name    string
	cwd     string
	argsRaw string
	config  string
	format  string
	bin     string
	dryRun  bool
}

type skillCLIOptions struct {
	action string
	target string
	dir    string
	mode   string
	name   string
	source string
	dryRun bool
}

type mcpPlan struct {
	target         string
	path           string
	format         string
	explicitConfig bool
}

func stdinIsTerminal() bool {
	return isatty.IsTerminal(os.Stdin.Fd()) || isatty.IsCygwinTerminal(os.Stdin.Fd())
}

func runInstall(args []string, stdout, stderr io.Writer) error {
	if len(args) == 0 {
		return usagef("install requires a subcommand: mcp or skill")
	}
	switch args[0] {
	case "-h", "--help", "-help", "help":
		printInstallHelp(stdout)
		return nil
	case "mcp":
		err := runMCP(args[1:], "install", stdout, stderr)
		if errors.Is(err, flag.ErrHelp) {
			printInstallMCPHelp(stdout)
			return nil
		}
		return err
	case "skill":
		err := runSkill(args[1:], "install", stdout, stderr)
		if errors.Is(err, flag.ErrHelp) {
			printInstallSkillHelp(stdout)
			return nil
		}
		return err
	default:
		return usagef("unknown install subcommand %q (use mcp or skill)", args[0])
	}
}

func runUninstall(args []string, stdout, stderr io.Writer) error {
	if len(args) == 0 {
		return usagef("uninstall requires a subcommand: mcp or skill")
	}
	switch args[0] {
	case "-h", "--help", "-help", "help":
		printUninstallHelp(stdout)
		return nil
	case "mcp":
		err := runMCP(args[1:], "uninstall", stdout, stderr)
		if errors.Is(err, flag.ErrHelp) {
			printUninstallMCPHelp(stdout)
			return nil
		}
		return err
	case "skill":
		err := runSkill(args[1:], "uninstall", stdout, stderr)
		if errors.Is(err, flag.ErrHelp) {
			printUninstallSkillHelp(stdout)
			return nil
		}
		return err
	default:
		return usagef("unknown uninstall subcommand %q (use mcp or skill)", args[0])
	}
}

func newMCPFlagSet(action string, opts *mcpCLIOptions) *flag.FlagSet {
	fs := flag.NewFlagSet(action+" mcp", flag.ContinueOnError)
	quietFlagSet(fs)
	defaultClient := os.Getenv("MCP_TARGET")
	defaultScope := envOr("MCP_SCOPE", "global")
	defaultName := envOr("MCP_NAME", "goray")
	defaultArgs := envOr("MCP_ARGS", "serve")
	defaultCwd := os.Getenv("MCP_CWD")
	defaultConfig := os.Getenv("MCP_CONFIG")
	defaultFormat := os.Getenv("MCP_FORMAT")
	defaultBin := os.Getenv("MCP_BIN")
	fs.StringVar(&opts.client, "client", defaultClient, "MCP client target")
	fs.StringVar(&opts.client, "target", defaultClient, "alias for --client")
	fs.StringVar(&opts.scope, "scope", defaultScope, "global or project scope")
	fs.StringVar(&opts.name, "name", defaultName, "MCP server key")
	fs.StringVar(&opts.cwd, "cwd", defaultCwd, "working directory for Antigravity")
	fs.StringVar(&opts.argsRaw, "args", defaultArgs, "arguments passed to the MCP server")
	fs.StringVar(&opts.config, "config", defaultConfig, "explicit config file")
	fs.StringVar(&opts.format, "format", defaultFormat, "config format")
	fs.StringVar(&opts.bin, "bin", defaultBin, "binary path to register")
	fs.StringVar(&opts.bin, "command", defaultBin, "alias for --bin")
	fs.BoolVar(&opts.dryRun, "dry-run", false, "print edits without writing")
	return fs
}

func parseMCPArgs(args []string, action string) (mcpCLIOptions, error) {
	opts := mcpCLIOptions{action: action}
	positionals, err := parseFlagSet(newMCPFlagSet(action, &opts), args)
	if err != nil {
		return mcpCLIOptions{}, err
	}
	if len(positionals) != 0 {
		return mcpCLIOptions{}, usagef("unexpected argument %q: %s mcp accepts no positional arguments", positionals[0], action)
	}
	return opts, nil
}

func newSkillFlagSet(action string, opts *skillCLIOptions) *flag.FlagSet {
	fs := flag.NewFlagSet(action+" skill", flag.ContinueOnError)
	quietFlagSet(fs)
	defaultMode := envOr("SKILL_MODE", "copy")
	fs.StringVar(&opts.target, "target", os.Getenv("SKILL_TARGET"), "skill target(s)")
	fs.StringVar(&opts.dir, "dir", os.Getenv("SKILL_DIR"), "explicit destination base directory")
	fs.StringVar(&opts.mode, "mode", defaultMode, "copy or link")
	fs.StringVar(&opts.name, "name", envOr("SKILL_NAME", "goray"), "skill directory name")
	fs.StringVar(&opts.source, "source", os.Getenv("GORAY_SKILL_SOURCE"), "source skill directory (default: embedded)")
	fs.BoolVar(&opts.dryRun, "dry-run", false, "print edits without writing")
	return fs
}

func parseSkillArgs(args []string, action string) (skillCLIOptions, error) {
	opts := skillCLIOptions{action: action}
	positionals, err := parseFlagSet(newSkillFlagSet(action, &opts), args)
	if err != nil {
		return skillCLIOptions{}, err
	}
	if len(positionals) != 0 {
		return skillCLIOptions{}, usagef("unexpected argument %q: %s skill accepts no positional arguments", positionals[0], action)
	}
	return opts, nil
}

func validateMCPOptions(opts mcpCLIOptions) error {
	if !install.ValidName(opts.name) {
		return usagef("invalid MCP server name %q (use letters, digits, _ or -)", opts.name)
	}
	if opts.scope != "global" && opts.scope != "project" {
		return usagef("invalid scope %q (use global or project)", opts.scope)
	}
	if opts.format != "" && !install.IsFormat(opts.format) {
		return usagef("invalid MCP format %q (use %s)", opts.format, strings.Join(install.MCPFormats, ", "))
	}
	return nil
}

func prepareMCPInstall(opts mcpCLIOptions, env install.Env) (string, []string, error) {
	if opts.action != "install" {
		return "", nil, nil
	}
	args, err := shellSplit(opts.argsRaw)
	if err != nil {
		return "", nil, usagef("invalid --args: %v", err)
	}
	command, err := resolveMCPCommand(opts.bin, env)
	if err != nil {
		return "", nil, err
	}
	return command, args, nil
}

func runMCP(args []string, action string, stdout, stderr io.Writer) error {
	opts, err := parseMCPArgs(args, action)
	if err != nil {
		return err
	}
	if err := validateMCPOptions(opts); err != nil {
		return err
	}
	env := install.OSEnv()
	command, parsedArgs, err := prepareMCPInstall(opts, env)
	if err != nil {
		return err
	}
	if opts.config != "" {
		return runMCPExplicitConfig(opts, env, parsedArgs, command, stdout)
	}
	if override := os.Getenv("OPENCODE_CONFIG"); override != "" && (strings.TrimSpace(opts.client) == "" || strings.EqualFold(strings.TrimSpace(opts.client), install.TargetOpenCode)) {
		return runMCPConfigPath(override, install.FormatOpenCode, opts, env, parsedArgs, command, stdout)
	}
	selection := strings.TrimSpace(opts.client)
	detected := install.DetectMCPTargets(env)
	installed := install.InstalledMCPTargets(env, opts.scope, opts.name)
	if selection == "" {
		var done bool
		var resolveErr error
		selection, done, resolveErr = resolveEmptyMCPSelection(opts, env, detected, installed, stdout, stderr)
		if resolveErr != nil || done {
			return resolveErr
		}
	}
	if install.IsSinglePathSelection(selection) {
		format := install.InferFormat(selection)
		if opts.format != "" {
			format = opts.format
		}
		return runMCPConfigPath(selection, format, opts, env, parsedArgs, command, stdout)
	}
	if opts.format != "" {
		return usagef("--format requires --config or a custom config path")
	}
	plans, done, err := expandMCPSelection(selection, opts, env, detected, installed, stdout)
	if err != nil || done {
		return err
	}
	return applyMCPPlans(plans, opts, parsedArgs, command, stdout)
}

func runMCPExplicitConfig(opts mcpCLIOptions, env install.Env, args []string, command string, stdout io.Writer) error {
	configPath, err := install.ExpandPath(env, opts.config)
	if err != nil {
		return err
	}
	format := opts.format
	if format == "" {
		clientFormat := strings.ToLower(opts.client)
		if install.IsFormat(clientFormat) {
			format = clientFormat
		} else {
			format = install.InferFormat(configPath)
		}
	}
	if !install.IsFormat(format) {
		return usagef("invalid MCP format %q (use %s)", format, strings.Join(install.MCPFormats, ", "))
	}
	_, err = applyMCPPlan(mcpPlan{path: configPath, format: format, explicitConfig: true}, opts, args, command, stdout)
	return err
}

func runMCPConfigPath(rawPath, format string, opts mcpCLIOptions, env install.Env, args []string, command string, stdout io.Writer) error {
	configPath, err := install.ExpandPath(env, rawPath)
	if err != nil {
		return err
	}
	if !install.IsFormat(format) {
		return usagef("invalid MCP format %q (use %s)", format, strings.Join(install.MCPFormats, ", "))
	}
	_, err = applyMCPPlan(mcpPlan{path: configPath, format: format}, opts, args, command, stdout)
	return err
}

func resolveEmptyMCPSelection(opts mcpCLIOptions, env install.Env, detected, installed []string, stdout, stderr io.Writer) (string, bool, error) {
	if !stdinIsTerminal() {
		switch opts.action {
		case "install":
			_, _ = fmt.Fprintln(stderr, "non-interactive input; defaulting to MCP_TARGET/--client opencode")
			return install.TargetOpenCode, false, nil
		default:
			if len(installed) > 0 {
				return "installed", false, nil
			}
			_, _ = fmt.Fprintf(stdout, "no installed %q MCP server found in known targets\n", opts.name)
			return "", true, nil
		}
	}
	selection, err := promptMCPSelection(opts, env, detected, installed, stdout, stderr)
	if err != nil {
		return "", true, err
	}
	if selection == "" {
		return "", true, nil
	}
	return selection, false, nil
}

func resolveMCPCommand(bin string, env install.Env) (string, error) {
	if bin == "" {
		executable, err := os.Executable()
		if err != nil {
			return "", fmt.Errorf("resolve goray executable: %w", err)
		}
		if absolute, absErr := filepath.Abs(executable); absErr == nil {
			executable = absolute
		}
		return executable, nil
	}
	return install.ExpandPath(env, bin)
}

func expandMCPSelection(selection string, opts mcpCLIOptions, env install.Env, detected, installed []string, stdout io.Writer) ([]mcpPlan, bool, error) {
	var expanded []string
	for _, token := range install.SplitSelection(selection) {
		switch token {
		case "all":
			expanded = append(expanded, install.MCPTargets...)
		case "detected":
			if len(detected) == 0 {
				if opts.action == "uninstall" {
					_, _ = fmt.Fprintln(stdout, "no existing tool config directories detected; nothing to uninstall")
					return nil, true, nil
				}
				return nil, false, errors.New("no existing tool config directories detected; specify a target explicitly")
			}
			expanded = append(expanded, detected...)
		case "installed":
			if len(installed) == 0 {
				if opts.action == "uninstall" {
					_, _ = fmt.Fprintf(stdout, "no installed %q MCP servers found\n", opts.name)
					return nil, true, nil
				}
				return nil, false, fmt.Errorf("no installed %q MCP servers found; specify a target explicitly", opts.name)
			}
			expanded = append(expanded, installed...)
		default:
			target, ok := mcpTargetByToken(token)
			if !ok {
				return nil, false, usagef("unknown target %q", token)
			}
			expanded = append(expanded, target)
		}
	}
	plans := make([]mcpPlan, 0, len(expanded))
	seen := map[string]bool{}
	for _, target := range expanded {
		configPath, err := install.MCPConfigPath(target, opts.scope, env)
		if err != nil {
			return nil, false, err
		}
		if seen[configPath] {
			continue
		}
		seen[configPath] = true
		plans = append(plans, mcpPlan{target: target, path: configPath, format: target})
	}
	return plans, false, nil
}

func applyMCPPlans(plans []mcpPlan, opts mcpCLIOptions, args []string, command string, stdout io.Writer) error {
	var errs []error
	applied := 0
	codexProject := false
	for _, plan := range plans {
		if opts.action == "install" && opts.scope == "project" && plan.format == install.FormatCodex {
			codexProject = true
		}
		changed, err := applyMCPPlan(plan, opts, args, command, stdout)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if changed {
			applied++
		}
	}
	if len(errs) > 0 {
		return errors.Join(errs...)
	}
	if opts.action == "install" && codexProject {
		_, _ = fmt.Fprintln(stdout, "note: Codex loads project-scoped .codex/config.toml only for trusted projects; trust this project in Codex if the server does not appear.")
	}
	if !opts.dryRun && applied > 0 {
		_, _ = fmt.Fprintln(stdout, "restart the client(s) to pick up the change")
	}
	return nil
}

func applyMCPPlan(plan mcpPlan, opts mcpCLIOptions, args []string, command string, stdout io.Writer) (bool, error) {
	if opts.action == "install" {
		result, err := install.InstallMCP(install.MCPOptions{
			Path: plan.path, Format: plan.format, Name: opts.name,
			Command: command, Args: args, Cwd: opts.cwd, DryRun: opts.dryRun,
			ExplicitConfig: plan.explicitConfig,
		})
		if err != nil {
			return false, err
		}
		if opts.dryRun {
			printFileEdit(stdout, result)
		} else {
			_, _ = fmt.Fprintf(stdout, "configured MCP server %q -> %s %s in %s\n", opts.name, command, displayMCPArgs(plan.format, opts.argsRaw, opts.cwd), result.Path)
		}
		return true, nil
	}
	result, err := install.UninstallMCP(plan.path, plan.format, opts.name, opts.dryRun)
	if err != nil {
		return false, err
	}
	if opts.dryRun {
		if result.Changed {
			printFileEdit(stdout, result)
		} else {
			_, _ = fmt.Fprintf(stdout, "not configured: %s in %s\n", opts.name, result.Path)
		}
		return result.Changed, nil
	}
	if result.Changed {
		_, _ = fmt.Fprintf(stdout, "removed MCP server %q from %s\n", opts.name, result.Path)
		return true, nil
	}
	_, _ = fmt.Fprintf(stdout, "not configured: %s in %s\n", opts.name, result.Path)
	return false, nil
}

func printFileEdit(stdout io.Writer, result install.FileResult) {
	if !result.Changed {
		_, _ = fmt.Fprintf(stdout, "unchanged %s\n", result.Path)
		return
	}
	_, _ = fmt.Fprintf(stdout, "would write %s:\n%s", result.Path, result.Content)
	if !strings.HasSuffix(result.Content, "\n") {
		_, _ = fmt.Fprintln(stdout)
	}
}

func displayMCPArgs(format, argsRaw, cwd string) string {
	display := argsRaw
	if format == install.FormatAntigravity && strings.TrimSpace(display) == "serve" && cwd == "" {
		display = "serve ${workspaceFolder}"
	}
	if cwd != "" {
		display += " (cwd " + cwd + ")"
	}
	return display
}

func mcpTargetByToken(token string) (string, bool) {
	switch token {
	case "1":
		return install.MCPTargets[0], true
	case "2":
		return install.MCPTargets[1], true
	case "3":
		return install.MCPTargets[2], true
	case "4":
		return install.MCPTargets[3], true
	case "5":
		return install.MCPTargets[4], true
	case "6":
		return install.MCPTargets[5], true
	case "7":
		return install.MCPTargets[6], true
	default:
		lower := strings.ToLower(token)
		if install.IsMCPTarget(lower) {
			return lower, true
		}
		return "", false
	}
}

func skillTargetByToken(token string) (string, bool) {
	switch token {
	case "1":
		return install.SkillTargets[0], true
	case "2":
		return install.SkillTargets[1], true
	case "3":
		return install.SkillTargets[2], true
	case "4":
		return install.SkillTargets[3], true
	case "5":
		return install.SkillTargets[4], true
	case "6":
		return install.SkillTargets[5], true
	default:
		lower := strings.ToLower(token)
		if install.IsSkillTarget(lower) {
			return lower, true
		}
		return "", false
	}
}

func displayConfigPath(env install.Env, configPath string) string {
	home, err := install.HomeDir(env)
	if err != nil || home == "" {
		return configPath
	}
	if configPath == home {
		return "~"
	}
	if strings.HasPrefix(configPath, home) {
		rest := configPath[len(home):]
		if len(rest) > 0 && (rest[0] == '/' || rest[0] == '\\') {
			return "~" + rest
		}
	}
	return configPath
}

func containsTarget(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}

func promptMCPSelection(opts mcpCLIOptions, env install.Env, detected, installed []string, stdout, stderr io.Writer) (string, error) {
	if opts.action == "install" {
		_, _ = fmt.Fprintf(stdout, "Install MCP server %q (scope: %s). Targets:\n", opts.name, opts.scope)
	} else {
		_, _ = fmt.Fprintf(stdout, "Uninstall MCP server %q (scope: %s). Targets:\n", opts.name, opts.scope)
	}
	for index, target := range install.MCPTargets {
		configPath, err := install.MCPConfigPath(target, opts.scope, env)
		if err != nil {
			configPath = ""
		}
		mark := ""
		isDetected := containsTarget(detected, target)
		isInstalled := containsTarget(installed, target)
		switch {
		case isDetected && isInstalled:
			mark = " [detected, installed]"
		case isDetected:
			mark = " [detected]"
		case isInstalled:
			mark = " [installed]"
		}
		_, _ = fmt.Fprintf(stdout, "  %d) %-12s %s%s\n", index+1, target, displayConfigPath(env, configPath), mark)
	}
	defaultSelection := "opencode"
	if opts.action == "uninstall" {
		defaultSelection = "installed"
		if len(installed) == 0 {
			defaultSelection = "q"
		}
	} else if len(detected) > 0 {
		defaultSelection = "detected"
	}
	_, _ = fmt.Fprintf(stdout, "Select target(s) [numbers/names, comma/space-separated, \"detected\", \"installed\", \"all\", custom path, or q] (%s): ", defaultSelection)
	reader := bufio.NewReader(os.Stdin)
	line, err := reader.ReadString('\n')
	if err != nil && line == "" {
		_, _ = fmt.Fprintln(stderr, "aborted.")
		return "", errors.New("aborted")
	}
	selection := strings.TrimRight(line, "\r\n")
	if strings.TrimSpace(selection) == "" {
		selection = defaultSelection
	}
	switch selection {
	case "q", "Q", "quit":
		_, _ = fmt.Fprintln(stdout, "aborted.")
		return "", nil
	}
	return selection, nil
}

func validateSkillOptions(opts skillCLIOptions) error {
	if !install.ValidName(opts.name) {
		return usagef("invalid skill name %q (use letters, digits, _ or -)", opts.name)
	}
	if opts.action == "install" && opts.mode != "copy" && opts.mode != "link" {
		return usagef("invalid skill mode %q (use copy or link)", opts.mode)
	}
	return nil
}

func resolveEmptySkillSelection(opts skillCLIOptions, env install.Env, detected, installed []string, stdout, stderr io.Writer) (string, bool, error) {
	if !stdinIsTerminal() {
		if opts.action == "install" {
			return "", true, usagef("non-interactive input; set SKILL_TARGET/--target to opencode|claude|codex|cursor|gemini|agents|detected|installed|all or SKILL_DIR/--dir <path>")
		}
		return "", true, usagef("non-interactive input; set SKILL_TARGET/--target to opencode|claude|codex|cursor|gemini|agents|installed|all or SKILL_DIR/--dir <path>")
	}
	selection, err := promptSkillSelection(opts, env, detected, installed, stdout, stderr)
	if err != nil {
		return "", true, err
	}
	if selection == "" {
		return "", true, nil
	}
	return selection, false, nil
}

func addSkillTargets(targets []string, env install.Env, addDir func(string) error) error {
	for _, target := range targets {
		dir, err := install.SkillDir(target, env)
		if err != nil {
			return err
		}
		if err := addDir(dir); err != nil {
			return err
		}
	}
	return nil
}

func expandSkillSelection(selection string, opts skillCLIOptions, env install.Env, detected, installed []string, stdout io.Writer) ([]string, bool, error) {
	var baseDirs []string
	seen := map[string]bool{}
	addDir := func(raw string) error {
		dir, err := install.ExpandPath(env, raw)
		if err != nil {
			return err
		}
		if !seen[dir] {
			seen[dir] = true
			baseDirs = append(baseDirs, dir)
		}
		return nil
	}
	for _, token := range install.SplitSelection(selection) {
		switch token {
		case "all":
			if err := addSkillTargets(install.SkillTargets, env, addDir); err != nil {
				return nil, false, err
			}
		case "detected":
			if len(detected) == 0 {
				if opts.action == "uninstall" {
					_, _ = fmt.Fprintln(stdout, "no existing tool config directories detected; nothing to uninstall")
					return nil, true, nil
				}
				return nil, false, errors.New("no existing tool config directories detected; specify a target explicitly")
			}
			if err := addSkillTargets(detected, env, addDir); err != nil {
				return nil, false, err
			}
		case "installed":
			if len(installed) == 0 {
				if opts.action == "uninstall" {
					_, _ = fmt.Fprintf(stdout, "no installed %q skills found in known targets\n", opts.name)
					return nil, true, nil
				}
				return nil, false, fmt.Errorf("no installed %q skills found; specify a target explicitly", opts.name)
			}
			if err := addSkillTargets(installed, env, addDir); err != nil {
				return nil, false, err
			}
		default:
			if install.IsPathToken(token) {
				if err := addDir(token); err != nil {
					return nil, false, err
				}
				continue
			}
			target, ok := skillTargetByToken(token)
			if !ok {
				return nil, false, usagef("unknown target %q", token)
			}
			if err := addSkillTargets([]string{target}, env, addDir); err != nil {
				return nil, false, err
			}
		}
	}
	return baseDirs, false, nil
}

func runSkill(args []string, action string, stdout, stderr io.Writer) error {
	opts, err := parseSkillArgs(args, action)
	if err != nil {
		return err
	}
	if err := validateSkillOptions(opts); err != nil {
		return err
	}
	env := install.OSEnv()
	if opts.dir != "" {
		return applySkillBaseDirs([]string{opts.dir}, opts, env, stdout)
	}
	selection := strings.TrimSpace(opts.target)
	detected := install.DetectSkillTargets(env)
	installed := install.InstalledSkillTargets(env, opts.name)
	if selection == "" {
		var done bool
		var resolveErr error
		selection, done, resolveErr = resolveEmptySkillSelection(opts, env, detected, installed, stdout, stderr)
		if resolveErr != nil || done {
			return resolveErr
		}
	}
	if install.IsSinglePathSelection(selection) {
		return applySkillBaseDirs([]string{selection}, opts, env, stdout)
	}
	baseDirs, done, err := expandSkillSelection(selection, opts, env, detected, installed, stdout)
	if err != nil || done {
		return err
	}
	return applySkillBaseDirs(baseDirs, opts, env, stdout)
}

func applySkillBaseDirs(baseDirs []string, opts skillCLIOptions, env install.Env, stdout io.Writer) error {
	var errs []error
	for _, baseDir := range baseDirs {
		if err := applySkillBaseDir(baseDir, opts, env, stdout); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func applySkillBaseDir(baseDir string, opts skillCLIOptions, env install.Env, stdout io.Writer) error {
	skillOpts := install.SkillOptions{
		BaseDir: baseDir, Name: opts.name, Mode: opts.mode,
		SourceDir: opts.source, DryRun: opts.dryRun,
	}
	if opts.action == "install" {
		result, err := install.InstallSkill(skillOpts, env)
		if err != nil {
			return err
		}
		if result.Skipped {
			_, _ = fmt.Fprintf(stdout, "skipped %s (source directory)\n", result.Path)
			return nil
		}
		if opts.dryRun {
			printSkillInstallDryRun(stdout, result)
			return nil
		}
		if result.Mode == "copy" {
			_, _ = fmt.Fprintf(stdout, "installed skill (copy): %s\n", result.Path)
		} else {
			_, _ = fmt.Fprintf(stdout, "installed skill (symlink): %s -> %s\n", result.Path, result.Source)
		}
		return nil
	}
	result, err := install.UninstallSkill(skillOpts, env)
	if err != nil {
		return err
	}
	if result.Skipped {
		_, _ = fmt.Fprintf(stdout, "skipped %s (source directory)\n", result.Path)
		return nil
	}
	if !result.Existed {
		_, _ = fmt.Fprintf(stdout, "not installed: %s\n", result.Path)
		return nil
	}
	verb := "removed"
	if opts.dryRun {
		verb = "would remove"
	}
	if result.Symlink {
		_, _ = fmt.Fprintf(stdout, "%s skill (symlink): %s\n", verb, result.Path)
	} else {
		_, _ = fmt.Fprintf(stdout, "%s skill: %s\n", verb, result.Path)
	}
	return nil
}

func printSkillInstallDryRun(stdout io.Writer, result install.SkillResult) {
	if result.ManagedSource != nil && result.ManagedSource.Changed {
		printFileEdit(stdout, *result.ManagedSource)
	}
	if result.Mode == "copy" {
		if !result.Changed {
			_, _ = fmt.Fprintf(stdout, "unchanged %s\n", result.Path)
			return
		}
		_, _ = fmt.Fprintf(stdout, "would write %s:\n%s", filepath.Join(result.Path, "SKILL.md"), result.Content)
		if !strings.HasSuffix(result.Content, "\n") {
			_, _ = fmt.Fprintln(stdout)
		}
		return
	}
	if result.DestChanged {
		_, _ = fmt.Fprintf(stdout, "would link %s -> %s\n", result.Path, result.Source)
		return
	}
	if result.ManagedSource == nil || !result.ManagedSource.Changed {
		_, _ = fmt.Fprintf(stdout, "unchanged %s\n", result.Path)
	}
}

func promptSkillSelection(opts skillCLIOptions, env install.Env, detected, installed []string, stdout, stderr io.Writer) (string, error) {
	if opts.action == "install" {
		_, _ = fmt.Fprintf(stdout, "Install skill %q (mode: %s). Available targets:\n", opts.name, opts.mode)
	} else {
		_, _ = fmt.Fprintf(stdout, "Uninstall skill %q. Targets:\n", opts.name)
	}
	for index, target := range install.SkillTargets {
		dir, err := install.SkillDir(target, env)
		if err != nil {
			dir = ""
		}
		status := ""
		if dir != "" {
			status = install.SkillInstallStatus(joinSkillDest(env, dir, opts.name))
		}
		isDetected := containsTarget(detected, target)
		mark := ""
		if opts.action == "install" {
			switch {
			case isDetected && status != "":
				mark = " [detected, " + status + "]"
			case isDetected:
				mark = " [detected]"
			case status != "":
				mark = " [" + status + "]"
			}
		} else if status != "" {
			mark = " [" + status + "]"
		}
		_, _ = fmt.Fprintf(stdout, "  %d) %-9s %s%s\n", index+1, target, displayConfigPath(env, dir), mark)
	}
	defaultSelection := "opencode"
	if opts.action == "uninstall" {
		defaultSelection = "q"
		if len(installed) > 0 {
			defaultSelection = "installed"
		}
	} else if len(detected) > 0 {
		defaultSelection = "detected"
	}
	_, _ = fmt.Fprintf(stdout, "Select target(s) [numbers/names, comma/space-separated, \"detected\", \"installed\", \"all\", custom path, or q] (%s): ", defaultSelection)
	reader := bufio.NewReader(os.Stdin)
	line, err := reader.ReadString('\n')
	if err != nil && line == "" {
		_, _ = fmt.Fprintln(stderr, "aborted.")
		return "", errors.New("aborted")
	}
	selection := strings.TrimRight(line, "\r\n")
	if strings.TrimSpace(selection) == "" {
		selection = defaultSelection
	}
	switch selection {
	case "q", "Q", "quit":
		_, _ = fmt.Fprintln(stdout, "aborted.")
		return "", nil
	}
	return selection, nil
}

func joinSkillDest(env install.Env, dir, name string) string {
	if env.GOOS == "windows" && strings.Contains(dir, `\`) && !strings.Contains(dir, "/") {
		return strings.TrimRight(dir, `\`) + `\` + name
	}
	return filepath.Join(dir, name)
}

func shellSplit(input string) ([]string, error) {
	return shellSplitForGOOS(input, runtime.GOOS)
}

func shellSplitForGOOS(input, goos string) ([]string, error) {
	windows := goos == "windows"
	var args []string
	var current strings.Builder
	inToken := false
	const (
		stateNormal = iota
		stateSingle
		stateDouble
	)
	state := stateNormal
	runes := []rune(input)
	for index := 0; index < len(runes); index++ {
		char := runes[index]
		switch state {
		case stateNormal:
			switch {
			case unicode.IsSpace(char):
				if inToken {
					args = append(args, current.String())
					current.Reset()
					inToken = false
				}
			case char == '\'':
				state = stateSingle
				inToken = true
			case char == '"':
				state = stateDouble
				inToken = true
			case char == '\\':
				if windows {
					current.WriteRune(char)
					inToken = true
					break
				}
				if index+1 >= len(runes) {
					return nil, errors.New("no escaped character")
				}
				index++
				current.WriteRune(runes[index])
				inToken = true
			default:
				current.WriteRune(char)
				inToken = true
			}
		case stateSingle:
			if char == '\'' {
				state = stateNormal
			} else {
				current.WriteRune(char)
			}
		case stateDouble:
			switch {
			case char == '"':
				state = stateNormal
			case char == '\\' && index+1 < len(runes):
				next := runes[index+1]
				if windows {
					if next == '"' {
						index++
						current.WriteRune(next)
					} else {
						current.WriteRune(char)
					}
					break
				}
				if next == '"' || next == '\\' || next == '$' || next == '`' {
					index++
					current.WriteRune(next)
				} else {
					current.WriteRune(char)
				}
			default:
				current.WriteRune(char)
			}
		}
	}
	if state != stateNormal {
		return nil, errors.New("unterminated quote")
	}
	if inToken {
		args = append(args, current.String())
	}
	return args, nil
}
