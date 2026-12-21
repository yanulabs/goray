package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"sort"
	"strings"
)

// completionCommand describes one goray subcommand for shell completion
// generation. Flag names come directly from the command's FlagSet.
type completionCommand struct {
	name  string
	flags []string
}

var completionCommands = buildCompletionCommands()

func completionFlagNames(fs *flag.FlagSet) []string {
	return mergedCompletionFlagNames(fs)
}

func mergedCompletionFlagNames(sets ...*flag.FlagSet) []string {
	seen := map[string]bool{"help": true}
	names := []string{"help"}
	for _, fs := range sets {
		fs.VisitAll(func(f *flag.Flag) {
			if !seen[f.Name] {
				seen[f.Name] = true
				names = append(names, f.Name)
			}
		})
	}
	sort.Strings(names)
	return names
}

func newCompletionFlagSet() *flag.FlagSet {
	fs := flag.NewFlagSet("completion", flag.ContinueOnError)
	quietFlagSet(fs)
	return fs
}

func buildCompletionCommands() []completionCommand {
	var serveOpts serveOptions
	var exportOpts exportOptions
	var indexOpts indexOptions
	var diffOpts diffOptions
	var rulesOpts rulesOptions
	var impactOpts impactOptions
	var versionOpts versionOptions

	dbFlags := make([]string, 0)
	seen := map[string]bool{}
	for _, subcommand := range dbSubcommands {
		var opts dbOptions
		var tags string
		fs := newDBFlagSet(subcommand, &opts, &tags)
		fs.VisitAll(func(f *flag.Flag) {
			if !seen[f.Name] {
				seen[f.Name] = true
				dbFlags = append(dbFlags, f.Name)
			}
		})
	}
	sort.Strings(dbFlags)
	dbFlags = append(dbFlags, "help")

	var mcpOpts mcpCLIOptions
	var skillOpts skillCLIOptions
	installFlags := mergedCompletionFlagNames(
		newMCPFlagSet("install", &mcpOpts),
		newSkillFlagSet("install", &skillOpts),
	)

	return []completionCommand{
		{name: "serve", flags: completionFlagNames(newServeFlagSet(&serveOpts))},
		{name: "export", flags: completionFlagNames(newExportFlagSet("html", &exportOpts))},
		{name: "db", flags: dbFlags},
		{name: "index", flags: completionFlagNames(newIndexFlagSet(&indexOpts))},
		{name: "diff", flags: completionFlagNames(newDiffFlagSet(&diffOpts))},
		{name: "rules", flags: completionFlagNames(newRulesFlagSet(&rulesOpts))},
		{name: "impact", flags: completionFlagNames(newImpactFlagSet(&impactOpts))},
		{name: "install", flags: installFlags},
		{name: "uninstall", flags: installFlags},
		{name: "version", flags: completionFlagNames(newVersionFlagSet(&versionOpts))},
		{name: "completion", flags: completionFlagNames(newCompletionFlagSet())},
		{name: "help", flags: []string{}},
	}
}

func completionCommandNames() []string {
	names := make([]string, 0, len(completionCommands))
	for _, cmd := range completionCommands {
		names = append(names, cmd.name)
	}
	return names
}

func runCompletionCommand(args []string, stdout io.Writer) error {
	fs := newCompletionFlagSet()
	positionals, err := parseFlagSet(fs, args)
	if errors.Is(err, flag.ErrHelp) {
		printCompletionHelp(stdout)
		return nil
	}
	if err != nil {
		return err
	}
	return runCompletion(positionals, stdout)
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
			flags = append(flags, completionFlagDisplay(flag))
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
			flags = append(flags, completionFlagDisplay(flag))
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
			if len(flag) == 1 {
				fmt.Fprintf(&b, "complete -c goray -n \"__fish_seen_subcommand_from %s\" -s %s\n", cmd.name, flag)
			} else {
				fmt.Fprintf(&b, "complete -c goray -n \"__fish_seen_subcommand_from %s\" -l %s\n", cmd.name, flag)
			}
		}
	}
	return b.String()
}

func completionFlagDisplay(flag string) string {
	if len(flag) == 1 {
		return "-" + flag
	}
	return "--" + flag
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
