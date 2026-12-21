package main

import (
	"fmt"
	"io"
	"strings"
)

// completionCommand describes one goray subcommand for shell completion
// generation. Flags are long names without the leading dashes, in help
// order. Keep this table in sync with the FlagSets in the command files;
// TestCompletionScriptsCoverCommandsAndFlags guards the common cases.
type completionCommand struct {
	name  string
	flags []string
}

var completionCommands = []completionCommand{
	{name: "serve", flags: []string{
		"db", "log-level", "port", "port-range", "host", "port-file", "tags",
		"goos", "goarch", "summary-ttl", "summary-capacity", "mcp-http",
		"mcp-token", "mcp-http-non-loopback", "strict-port", "workspace",
		"no-watch", "retain-packages", "partial", "open", "report-switch",
		"read-only", "enable-tools", "disable-tools", "allowed-roots",
		"run-tests-max-timeout", "help",
	}},
	{name: "export", flags: []string{
		"o", "out", "db", "tags", "goos", "goarch", "timeout", "workspace",
		"module", "package", "open", "help",
	}},
	{name: "db", flags: []string{
		"db", "tags", "goos", "goarch", "workspace", "summaries", "all",
		"dry-run", "force", "ttl", "capacity", "o", "out", "help",
	}},
	{name: "index", flags: []string{
		"db", "tags", "goos", "goarch", "timeout", "workspace", "partial",
		"json", "help",
	}},
	{name: "diff", flags: []string{
		"format", "fail-on", "config", "tags", "goos", "goarch", "head",
		"o", "out", "timeout", "workspace", "partial", "help",
	}},
	{name: "rules", flags: []string{
		"config", "format", "tags", "goos", "goarch", "timeout", "workspace", "help",
	}},
	{name: "impact", flags: []string{
		"format", "files", "depth", "caller-limit", "limit", "offset",
		"tags", "workspace", "partial", "help",
	}},
	{name: "install", flags: []string{
		"client", "target", "scope", "name", "cwd", "args", "config",
		"format", "bin", "command", "dir", "mode", "source", "dry-run", "help",
	}},
	{name: "uninstall", flags: []string{
		"client", "target", "scope", "name", "cwd", "args", "config",
		"format", "bin", "command", "dir", "mode", "source", "dry-run", "help",
	}},
	{name: "version", flags: []string{"short", "json", "help"}},
	{name: "completion", flags: []string{"help"}},
	{name: "help", flags: []string{}},
}

func completionCommandNames() []string {
	names := make([]string, 0, len(completionCommands))
	for _, cmd := range completionCommands {
		names = append(names, cmd.name)
	}
	return names
}

func runCompletionCommand(args []string, stdout io.Writer) error {
	if wantsHelp(args, nil) {
		printCompletionHelp(stdout)
		return nil
	}
	return runCompletion(args, stdout)
}

func runCompletion(args []string, stdout io.Writer) error {
	if len(args) > 1 {
		return usagef("completion accepts exactly one shell: bash, zsh, or fish")
	}
	shell := ""
	if len(args) == 1 {
		shell = args[0]
	}
	switch shell {
	case "bash":
		_, err := io.WriteString(stdout, bashCompletionScript())
		return err
	case "zsh":
		_, err := io.WriteString(stdout, zshCompletionScript())
		return err
	case "fish":
		_, err := io.WriteString(stdout, fishCompletionScript())
		return err
	default:
		return usagef("completion requires a shell: bash, zsh, or fish")
	}
}

func bashCompletionScript() string {
	var b strings.Builder
	b.WriteString("# bash completion for goray\n")
	b.WriteString("_goray() {\n")
	b.WriteString("\tlocal cur commands\n")
	b.WriteString("\tcur=\"${COMP_WORDS[COMP_CWORD]}\"\n")
	fmt.Fprintf(&b, "\tcommands=\"%s\"\n", strings.Join(completionCommandNames(), " "))
	b.WriteString("\tif [[ $COMP_CWORD -eq 1 ]]; then\n")
	b.WriteString("\t\tCOMPREPLY=( $(compgen -W \"$commands\" -- \"$cur\") )\n")
	b.WriteString("\t\treturn\n")
	b.WriteString("\tfi\n")
	b.WriteString("\tcase \"${COMP_WORDS[1]}\" in\n")
	for _, cmd := range completionCommands {
		if cmd.name == "completion" {
			b.WriteString("\t\tcompletion) COMPREPLY=( $(compgen -W \"bash zsh fish\" -- \"$cur\") ) ;;\n")
			continue
		}
		if len(cmd.flags) == 0 {
			continue
		}
		flags := make([]string, 0, len(cmd.flags))
		for _, flag := range cmd.flags {
			flags = append(flags, "--"+flag)
		}
		fmt.Fprintf(&b, "\t\t%s) COMPREPLY=( $(compgen -W \"%s\" -- \"$cur\") ) ;;\n", cmd.name, strings.Join(flags, " "))
	}
	b.WriteString("\tesac\n}\n")
	b.WriteString("complete -F _goray goray\n")
	return b.String()
}

func zshCompletionScript() string {
	var b strings.Builder
	b.WriteString("#compdef goray\n")
	b.WriteString("# zsh completion for goray\n")
	b.WriteString("_goray() {\n")
	b.WriteString("\tlocal -a commands\n")
	b.WriteString("\tcommands=(\n")
	for _, cmd := range completionCommands {
		fmt.Fprintf(&b, "\t\t'%s:goray %s command'\n", cmd.name, cmd.name)
	}
	b.WriteString("\t)\n")
	b.WriteString("\tif (( CURRENT == 2 )); then\n")
	b.WriteString("\t\tcompadd -- \"${commands[@]%%:*}\"\n")
	b.WriteString("\t\treturn\n")
	b.WriteString("\tfi\n")
	b.WriteString("\tcase \"$words[2]\" in\n")
	for _, cmd := range completionCommands {
		if cmd.name == "completion" {
			b.WriteString("\t\tcompletion) compadd -- bash zsh fish ;;\n")
			continue
		}
		if len(cmd.flags) == 0 {
			continue
		}
		flags := make([]string, 0, len(cmd.flags))
		for _, flag := range cmd.flags {
			flags = append(flags, "--"+flag)
		}
		fmt.Fprintf(&b, "\t\t%s) compadd -- %s ;;\n", cmd.name, strings.Join(flags, " "))
	}
	b.WriteString("\tesac\n}\n")
	b.WriteString("_goray \"$@\"\n")
	return b.String()
}

func fishCompletionScript() string {
	var b strings.Builder
	b.WriteString("# fish completion for goray\n")
	b.WriteString("complete -c goray -f\n")
	for _, cmd := range completionCommands {
		fmt.Fprintf(&b, "complete -c goray -n \"__fish_use_subcommand\" -a %s -d \"goray %s command\"\n", cmd.name, cmd.name)
	}
	for _, cmd := range completionCommands {
		if cmd.name == "completion" {
			b.WriteString("complete -c goray -n \"__fish_seen_subcommand_from completion\" -a \"bash zsh fish\"\n")
			continue
		}
		for _, flag := range cmd.flags {
			fmt.Fprintf(&b, "complete -c goray -n \"__fish_seen_subcommand_from %s\" -l %s\n", cmd.name, flag)
		}
	}
	return b.String()
}

func printCompletionHelp(w io.Writer) {
	_, _ = fmt.Fprint(w, `Usage:
  goray completion <bash|zsh|fish>

Print a shell completion script for the named shell to stdout.

Examples:
  goray completion bash >> ~/.bash_completion
  goray completion zsh > "${fpath[1]}/_goray"
  goray completion fish > ~/.config/fish/completions/goray.fish
`)
}
