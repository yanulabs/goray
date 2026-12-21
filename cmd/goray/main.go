// Package main implements the goray command-line interface.
package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
)

func main() {
	os.Exit(runCLI(os.Args[1:], os.Stdout, os.Stderr, openBrowser))
}

func runCLI(args []string, stdout, stderr io.Writer, opener func(string) error) int {
	err := execute(args, stdout, stderr, opener)
	if err == nil {
		return 0
	}
	var usage *usageError
	if errors.As(err, &usage) {
		_, _ = fmt.Fprintf(stderr, "goray: %s\n", usage.Error())
		_, _ = fmt.Fprintln(stderr, "Run 'goray help <command>' for usage.")
		return 2
	}
	_, _ = fmt.Fprintf(stderr, "goray: %s\n", err)
	return 1
}

func execute(args []string, stdout, stderr io.Writer, opener func(string) error) error {
	if len(args) == 0 {
		printRootHelp(stdout)
		return nil
	}
	switch args[0] {
	case "-h", "--help", "-help":
		printRootHelp(stdout)
		return nil
	case "-v", "-V", "--version":
		if len(args) > 1 {
			return usagef("%s takes no arguments", args[0])
		}
		printVersion(stdout, versionOptions{})
		return nil
	case "version":
		return runVersionCommand(args[1:], stdout)
	case "help":
		return runHelp(args[1:], stdout)
	case "serve":
		if wantsHelp(args[1:], serveValueFlags) {
			printServeHelp(stdout)
			return nil
		}
		return runServe(args[1:], stderr, opener)
	case "export":
		if len(args) > 1 && wantsHelp(args[1:], exportValueFlags) {
			printExportHelp(stdout)
			return nil
		}
		return runExport(args[1:], stdout, stderr, opener)
	case "db":
		if len(args) > 1 && wantsHelp(args[1:], dbValueFlags) {
			printDBHelp(stdout)
			return nil
		}
		return runDB(args[1:], stdout, stderr)
	case "index":
		if len(args) > 1 && wantsHelp(args[1:], indexValueFlags) {
			printIndexHelp(stdout)
			return nil
		}
		return runIndex(args[1:], stdout, stderr)
	case "diff":
		if len(args) > 1 && wantsHelp(args[1:], diffValueFlags) {
			printDiffHelp(stdout)
			return nil
		}
		return runDiff(args[1:], stdout, stderr)
	case "completion":
		return runCompletionCommand(args[1:], stdout)
	case "rules":
		return runRules(args[1:], stdout, stderr)
	case "impact":
		if len(args) > 1 && wantsHelp(args[1:], impactValueFlags) {
			printImpactHelp(stdout)
			return nil
		}
		return runImpact(args[1:], stdout, stderr)
	case "install", "uninstall":
		return runInstallOrUninstall(args[0], args[1:], stdout, stderr)
	default:
		if strings.HasPrefix(args[0], "-") {
			return usagef("unknown flag %q", args[0])
		}
		return usagef("unknown command %q", args[0])
	}
}

func runVersionCommand(args []string, stdout io.Writer) error {
	if wantsHelp(args, nil) {
		printVersionHelp(stdout)
		return nil
	}
	opts, err := parseVersionArgs(args)
	if err != nil {
		return err
	}
	printVersion(stdout, opts)
	return nil
}

func runInstallOrUninstall(action string, args []string, stdout, stderr io.Writer) error {
	if action == "install" {
		return runInstall(args, stdout, stderr)
	}
	return runUninstall(args, stdout, stderr)
}

func envOr(key, fallback string) string {
	if value := os.Getenv(key); value != "" {
		return value
	}
	return fallback
}
